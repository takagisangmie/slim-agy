package security

import (
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

type Access int

const (
	Deny Access = iota
	Ask
	Allow
)

type Grant struct {
	Access         Access
	Action, Target string
}
type Resource struct {
	Action, Target, Shell                                                        string
	Internal, OrganizationBlocked, FileBlocked, DisabledSkill, RequireExactMatch bool
}
type PermissionGrantStore struct {
	mu                        sync.RWMutex
	Effective, DefaultGrants  []Grant
	CommandDeny, CommandAllow []string
}

var syntax = regexp.MustCompile(`^([^(]+)\(((?s:.*))\)$`)

func ParseGrant(a Access, raw string) (Grant, error) {
	m := syntax.FindStringSubmatch(raw)
	if m == nil {
		return Grant{}, errors.New("invalid permission grant")
	}
	return Grant{a, m[1], m[2]}, nil
}
func (s *PermissionGrantStore) AddGrants(gs ...Grant) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Effective = append(s.Effective, gs...)
	sort.SliceStable(s.Effective, func(i, j int) bool { return s.Effective[i].Access < s.Effective[j].Access })
}
func splitPowerShell(line string) ([]string, error) {
	quote := byte(0)
	var out []string
	start := 0
	push := func(end int) {
		if t := strings.TrimSpace(line[start:end]); t != "" {
			out = append(out, t)
		}
	}
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c == 96 && quote != '\'' {
			i++
			if i == len(line) {
				return nil, errors.New("trailing escape")
			}
			continue
		}
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
		case ';', '\n', '\r', '|', '&':
			push(i)
			start = i + 1
		}
	}
	if quote != 0 {
		return nil, errors.New("unterminated quote")
	}
	push(len(line))
	return out, nil
}
func (r *Resource) Normalize() {
	shell := strings.TrimSuffix(strings.ToLower(filepath.Base(r.Shell)), ".exe")
	if shell == "bash" || shell == "sh" || shell == "cmd" || shell == "pwsh" || shell == "powershell" {
		r.RequireExactMatch = true
	}
	if _, e := splitPowerShell(r.Target); e != nil {
		r.RequireExactMatch = true
	}
}
func matches(g Grant, r Resource) bool {
	if g.Action != r.Action && !(r.Action == "read_url" && g.Action == "url") {
		return false
	}
	if g.Target == "*" || strings.TrimSpace(g.Target) == strings.TrimSpace(r.Target) {
		return true
	}
	if r.Action != "command" && r.Action != "unsandboxed" {
		v, e := filepath.Match(g.Target, r.Target)
		return e == nil && v
	}
	if r.RequireExactMatch {
		return false
	}
	parts, e := splitPowerShell(r.Target)
	if e != nil || len(parts) == 0 {
		return false
	}
	for _, p := range parts {
		if p != g.Target && !strings.HasPrefix(p, g.Target+" ") {
			return false
		}
	}
	return true
}
func (s *PermissionGrantStore) CheckCommandLists(r Resource) (Access, bool) {
	if r.Action == "command" || r.Action == "unsandboxed" {
		for _, p := range []struct {
			a    Access
			list []string
		}{{Deny, s.CommandDeny}, {Allow, s.CommandAllow}} {
			for _, t := range p.list {
				if matches(Grant{p.a, r.Action, t}, r) {
					return p.a, true
				}
			}
		}
	}
	return Ask, false
}
func InternalURL(raw string) bool {
	u, e := url.Parse(raw)
	if e != nil || u.Hostname() == "" {
		return true
	}
	h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	ip := net.ParseIP(h)
	return h == "localhost" || strings.HasSuffix(h, ".internal") || strings.HasSuffix(h, ".local") || ip != nil && (ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified())
}
func (s *PermissionGrantStore) Decide(r Resource) Access {
	return s.DecideWithFallback(r, Ask)
}

// A typed terminal command carries user intent, but explicit policy still wins.
func (s *PermissionGrantStore) DecideWithFallback(r Resource, fallback Access) Access {
	if r.Internal || r.OrganizationBlocked || r.DisabledSkill || r.FileBlocked || (r.Action == "url" || r.Action == "read_url") && InternalURL(r.Target) {
		return Deny
	}
	r.Normalize()
	s.mu.RLock()
	defer s.mu.RUnlock()
	access, matched := s.CheckCommandLists(r)
	for _, g := range s.Effective {
		if matches(g, r) && (!matched || g.Access < access) {
			access, matched = g.Access, true
		}
	}
	if matched {
		return access
	}
	for _, g := range s.DefaultGrants {
		if matches(g, r) {
			return g.Access
		}
	}
	return fallback
}

var DefaultDeny = []string{".aws", ".config", ".docker", ".env", ".gitcookies", ".gnupg", ".kube", ".netrc", ".ssh", "Desktop", "Documents", "Downloads", "_netrc"}

func PathAllowed(rel string, write bool) bool {
	if !filepath.IsLocal(rel) || strings.ContainsAny(rel, ":\x00") {
		return false
	}
	parts := strings.Split(filepath.ToSlash(filepath.Clean(rel)), "/")
	for i, part := range parts {
		if part == "." {
			continue
		}
		if strings.TrimRight(part, " .") != part || strings.EqualFold(part, ".agy-clone") || write && strings.EqualFold(part, ".git") {
			return false
		}
		if i > 0 && strings.EqualFold(parts[i-1], "AppData") && strings.EqualFold(part, "Roaming") {
			return false
		}
		for _, bad := range DefaultDeny {
			if strings.EqualFold(part, bad) {
				return false
			}
		}
	}
	return true
}

// Reject links in protected subtrees as well as links crossing root boundaries.
func Resolve(roots []string, path string, write bool) (string, error) {
	if len(roots) == 0 || path == "" {
		return "", errors.New("empty workspace or path")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(roots[0], path)
	}
	path = filepath.Clean(path)
	for _, root := range roots {
		rel, e := filepath.Rel(root, path)
		if e != nil || !PathAllowed(rel, write) {
			continue
		}
		cur := root
		for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
			cur = filepath.Join(cur, part)
			st, e := os.Lstat(cur)
			if os.IsNotExist(e) {
				break
			}
			if e != nil || st.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
				return "", errors.New("blocked file link")
			}
		}
		return path, nil
	}
	return "", errors.New("permission denied outside permitted paths")
}
