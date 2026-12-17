package tools

import (
	"agy/internal/security"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type pathPattern struct {
	re          *regexp.Regexp
	base        string
	negate, dir bool
}

// Compile portable slash-separated globs. A bare name matches any depth.
// A slash anchors a pattern to the directory containing its .gitignore.
func pattern(base, glob string) (pathPattern, error) {
	p := pathPattern{base: base}
	glob = filepath.ToSlash(glob)
	p.negate = strings.HasPrefix(glob, "!")
	glob = strings.TrimPrefix(glob, "!")
	p.dir = strings.HasSuffix(glob, "/")
	glob = strings.TrimSuffix(glob, "/")
	var b strings.Builder
	if strings.Contains(glob, "/") {
		b.WriteString("^")
	} else {
		b.WriteString("(^|/)")
	}
	glob = strings.TrimPrefix(glob, "/")
	for len(glob) > 0 {
		switch {
		case strings.HasPrefix(glob, "**/"):
			b.WriteString("(.*/)?")
			glob = glob[3:]
		case strings.HasPrefix(glob, "**"):
			b.WriteString(".*")
			glob = glob[2:]
		case glob[0] == '*':
			b.WriteString("[^/]*")
			glob = glob[1:]
		case glob[0] == '?':
			b.WriteString("[^/]")
			glob = glob[1:]
		case glob[0] == '[' && strings.IndexByte(glob, ']') > 1:
			i := strings.IndexByte(glob, ']')
			b.WriteString(strings.Replace(glob[:i+1], "[!", "[^", 1))
			glob = glob[i+1:]
		default:
			i := strings.IndexAny(glob[1:], "*?[") + 1
			if i == 0 {
				i = len(glob)
			}
			b.WriteString(regexp.QuoteMeta(glob[:i]))
			glob = glob[i:]
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	p.re = re
	return p, err
}
func matchesPath(patterns []pathPattern, path string, dir bool) bool {
	match := false
	for _, p := range patterns {
		if p.dir && !dir {
			continue
		}
		rel, err := filepath.Rel(p.base, path)
		if err == nil && filepath.IsLocal(rel) && p.re.MatchString(filepath.ToSlash(rel)) {
			match = !p.negate
		}
	}
	return match
}
func filters(base string, globs []string) ([]pathPattern, error) {
	var out []pathPattern
	for _, g := range globs {
		p, err := pattern(base, g)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}
func (r *Runtime) ignore(dir string) []pathPattern {
	path, err := security.Resolve(r.Roots, filepath.Join(dir, ".gitignore"), false)
	if err != nil {
		return nil
	}
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []pathPattern
	for _, g := range strings.Split(string(b), "\n") {
		g = strings.TrimSpace(g)
		if g == "" || strings.HasPrefix(g, "#") {
			continue
		}
		if p, err := pattern(dir, g); err == nil {
			out = append(out, p)
		}
	}
	return out
}
