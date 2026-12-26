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

// These inline assignments can change the program or configuration used by
// an otherwise familiar command. Only an exact saved grant can authorize it.
var launcherEnv = regexp.MustCompile(`(?i)(?:^|[\s;&|])(?:\$env:)?(?:HGMERGE|HG|CHGHG|HGEDITOR|HGRCPATH|P4MERGE|P4EDITOR|P4PAGER|P4CONFIG|P4DIFF|P4ENVIRO|DIFF|MERGE|PWD|PYTHONUSERBASE|PYTHONEXECUTABLE|PYTHONBREAKPOINT|PYTHONPATH|PYTHONHOME|PYTHONSTARTUP|RUNFILES_DIR|RUNFILES_MANIFEST_FILE|JAVA_RUNFILES|JAVABIN|JVM_FLAGS|JAVA_TOOL_OPTIONS|JAVA_HOME|JDK_JAVA_OPTIONS|PATH|LD_PRELOAD|GIT_SSH_COMMAND|GIT_CONFIG(?:_GLOBAL)?|BASH_ENV)\s*=`)

func (r *Resource) Normalize() {
	shell := strings.ToLower(CommandSuggestion(filepath.Base(strings.ReplaceAll(r.Shell, `\`, "/"))))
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
	if commandAction(g.Action) && strings.HasPrefix(strings.ToLower(g.Target), "regex:") {
		if g.Access == Allow && r.RequireExactMatch {
			return false
		}
		ok, err := regexp.MatchString(g.Target[6:], r.Target)
		return err == nil && ok
	}
	if g.Target == "*" || g.Target == r.Target || commandAction(g.Action) && strings.TrimSpace(g.Target) == strings.TrimSpace(r.Target) {
		return true
	}
	if r.Action != "command" && r.Action != "unsandboxed" {
		v, e := filepath.Match(g.Target, r.Target)
		return e == nil && v
	}
	if r.RequireExactMatch {
		return g.Access != Allow && CommandSuggestion(g.Target) == CommandSuggestion(r.Target)
	}
	parts, e := splitPowerShell(r.Target)
	if e != nil || len(parts) == 0 {
		return false
	}
	for _, p := range parts {
		hit := p == g.Target || strings.HasPrefix(p, g.Target+" ")
		if g.Access != Allow && (hit || CommandSuggestion(p) == CommandSuggestion(g.Target) || strings.HasPrefix(CommandSuggestion(p), CommandSuggestion(g.Target)+" ")) {
			return true
		}
		if !hit && g.Access == Allow {
			return false
		}
	}
	return g.Access == Allow
}
func containsExact(list []string, target string) bool {
	for _, s := range list {
		if s == target && ValidateGrant(Grant{Allow, "command", s}, Resource{Action: "command", Target: target, RequireExactMatch: true}) == nil {
			return true
		}
	}
	return false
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
	if commandAction(r.Action) && launcherEnv.MatchString(r.Target) {
		r.RequireExactMatch = true
	}
	exact := r.RequireExactMatch
	r.Normalize()
	result := s.decideOne(r, fallback, exact)
	if commandAction(r.Action) && strings.Contains(r.Target, `\`) {
		if alt := unescapedCommand(r.Target); alt != r.Target {
			r.Target = alt
			r.Normalize()
			result = min(result, s.decideOne(r, fallback, exact))
		}
	}
	return result
}
func (s *PermissionGrantStore) decideOne(r Resource, fallback Access, exact bool) Access {
	s.mu.RLock()
	defer s.mu.RUnlock()
	access, matched := s.CheckCommandLists(r)
	if exact && matched && access == Allow && !containsExact(s.CommandAllow, r.Target) {
		matched = false
	}
	for _, g := range s.Effective {
		if exact && g.Access == Allow && (ValidateGrant(g, r) != nil || g.Target != r.Target) {
			continue
		}
		if matches(g, r) && (!matched || g.Access < access) {
			access, matched = g.Access, true
		}
	}
	if matched {
		return access
	}
	for _, g := range s.DefaultGrants {
		if exact && g.Access == Allow && ValidateGrant(g, r) != nil {
			continue
		}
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
	path = ExpandHome(path)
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

// Expand only the current user's home. In particular, ~backup is literal.
func ExpandHome(s string) string {
	if s != "~" && !strings.HasPrefix(s, "~/") && !strings.HasPrefix(s, `~\`) {
		return s
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return s
	}
	if len(s) == 1 {
		return home
	}
	return filepath.Join(home, strings.ReplaceAll(s[2:], `\`, "/"))
}

// CustomizationPath permits links to rules and skills within a trusted
// discovery root. Ordinary file tools retain the stricter no-link policy.
func CustomizationPath(base, rel string) (string, error) {
	if !PathAllowed(rel, false) {
		return "", errors.New("invalid customization path")
	}
	root, err := PhysicalPath(base)
	if err != nil {
		return "", err
	}
	path, err := PhysicalPath(filepath.Join(root, rel))
	if err != nil {
		return "", err
	}
	return Resolve([]string{root}, path, false)
}
