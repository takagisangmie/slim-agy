package security

import (
	"errors"
	"net/url"
	"path"
	"regexp"
	"strings"
	"unicode"
)

func commandAction(action string) bool {
	return action == "command" || action == "unsandboxed" || action == "run_command"
}

// Suggest the executable without Windows launcher extensions. Never rewrite
// the string that is executed or used to bind an exact approval.
func CommandSuggestion(line string) string {
	s := strings.TrimSpace(line)
	i := strings.IndexAny(s, " \t\r\n")
	if len(s) > 0 && (s[0] == '"' || s[0] == '\'') {
		if n := strings.IndexByte(s[1:], s[0]); n >= 0 {
			i = n + 2
		}
	}
	if i < 0 {
		i = len(s)
	}
	head := s[:i]
	suffix := ""
	if len(head) > 1 && (head[0] == '"' || head[0] == '\'') && head[len(head)-1] == head[0] {
		suffix = head[len(head)-1:]
		head = head[:len(head)-1]
	}
	for _, ext := range []string{".exe", ".cmd", ".bat", ".com"} {
		if strings.HasSuffix(strings.ToLower(head), ext) {
			head = head[:len(head)-len(ext)]
			break
		}
	}
	return head + suffix + s[i:]
}

var drivePrefix = regexp.MustCompile(`(?i)^[a-z](?:\||:)`)
var uriPrefix = regexp.MustCompile(`(?i)^[a-z][a-z0-9+.-]*:`)

func rootGrant(raw string) bool {
	s := strings.Trim(strings.TrimSpace(raw), `"'`)
	for range 3 {
		next, err := url.PathUnescape(s)
		if err != nil || next == s {
			break
		}
		s = next
	}
	s = strings.ReplaceAll(s, `\`, "/")
	if uriPrefix.MatchString(s) && !drivePrefix.MatchString(s) {
		u, err := url.Parse(s)
		if err != nil {
			return true
		}
		s = u.Path
		if u.Host != "" && !strings.EqualFold(u.Host, "localhost") && !drivePrefix.MatchString(u.Host) {
			s = "//" + u.Host + s
		}
		if u.Opaque != "" {
			s = u.Opaque
		}
	}
	for _, prefix := range []string{"//?/", "//./", "/??/"} {
		s = strings.TrimPrefix(s, prefix)
	}
	if strings.HasPrefix(strings.ToUpper(s), "UNC/") {
		s = "//" + s[4:]
	}
	if strings.HasPrefix(s, "//") && !strings.HasPrefix(s, "///") {
		parts := strings.Split(strings.Trim(path.Clean(s), "/"), "/")
		if len(parts) <= 2 {
			return true
		}
	}
	s = strings.TrimLeft(s, "/")
	if drivePrefix.MatchString(s) {
		s = s[2:]
	}
	if path.Clean("/"+s) == "/" {
		return true
	}
	s = strings.TrimRight(s, ". /")
	return s == "" || s == "~" || path.Clean("/"+s) == "/"
}

// Rules entered from a prompt cannot broaden its action or target.
// A read-only substitution is saved separately and does not approve the write.
func ValidateGrant(g Grant, request Resource) error {
	if g.Access != Allow {
		return nil
	}
	target := strings.TrimSpace(g.Target)
	if target == "" || strings.IndexFunc(target, func(r rune) bool {
		return (unicode.IsControl(r) && !(commandAction(g.Action) && !request.RequireExactMatch && strings.ContainsRune("\r\n\t", r))) || unicode.Is(unicode.Cf, r)
	}) >= 0 {
		return errors.New("empty or unsafe approval target")
	}
	if commandAction(g.Action) {
		if strings.HasPrefix(strings.ToLower(target), "regex:") || strings.ContainsAny(target, "*?[") {
			return errors.New("wildcard or regex command approval is too broad")
		}
	} else if g.Action == "write_file" || g.Action == "edit_file" || g.Action == "read_file" || g.Action == "list_directory" || g.Action == "search_files" {
		if rootGrant(target) || request.RequireExactMatch && strings.ContainsAny(target, "*?[") {
			return errors.New("root or wildcard file approval is too broad")
		}
	}
	if request.RequireExactMatch {
		readOnly := request.Action == "write_file" && g.Action == "read_file"
		if (!readOnly && g.Action != request.Action) || g.Target != request.Target {
			return errors.New("approval must match the requested action and target")
		}
	}
	return nil
}

// Backslashes may delimit Windows path components or escape shell characters.
// Evaluate both interpretations so that neither can weaken a deny/ask rule.
func unescapedCommand(line string) string {
	var out strings.Builder
	escaped := false
	for _, r := range line {
		if !escaped && r == '\\' {
			escaped = true
			continue
		}
		escaped = false
		out.WriteRune(r)
	}
	if escaped {
		out.WriteByte('\\')
	}
	return out.String()
}
