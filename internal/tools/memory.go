package tools

import (
	"agy/internal/cascade"
	"agy/internal/security"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

var slug = regexp.MustCompile(`^(MEMORY\.md|preferences\.md|topics/[a-z0-9]+(-[a-z0-9]+)*\.md)$`)

func ValidateScopeAndPath(scope, path string) error {
	if scope != "" && scope != "project" && scope != "global" || !slug.MatchString(path) {
		return errors.New("invalid memory scope or path")
	}
	return nil
}

var boundaryTag = regexp.MustCompile(`(?i)<\s*/?\s*(rules?|system|assistant|developer|user|tool|instructions?|memory|prompt)(\b|_)|\[/?INST\]|<\|[^>]+\|>|-----BEGIN .*PRIVATE KEY|sk-[a-zA-Z0-9_-]{16,}`)

func ValidateContentSafety(content string) error {
	if boundaryTag.MatchString(content) || security.Redact(content) != content {
		return errors.New("unsafe memory content")
	}
	for _, c := range content {
		if unicode.Is(unicode.Cf, c) || unicode.IsControl(c) && c != '\n' && c != '\r' && c != '\t' {
			return errors.New("control character in memory")
		}
	}
	return nil
}
func (r *Runtime) memory(name string, a Args) (Result, error) {
	if a.Scope == "" {
		a.Scope = "project"
	}
	base := filepath.Join(r.State, "memory", a.Scope)
	if name == "memory_search" {
		if e := ValidateScopeAndPath(a.Scope, "MEMORY.md"); e != nil {
			return Result{}, e
		}
		if a.Limit <= 0 {
			a.Limit = 8
		}
		a.Limit = min(a.Limit, 20)
		if strings.TrimSpace(a.Query) == "" {
			return Result{}, errors.New("missing query")
		}
		hits := []map[string]string{}
		e := filepath.WalkDir(base, func(path string, d fs.DirEntry, e error) error {
			if os.IsNotExist(e) {
				return nil
			}
			if e != nil {
				return e
			}
			if d.IsDir() || d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			rel, _ := filepath.Rel(base, path)
			rel = filepath.ToSlash(rel)
			if ValidateScopeAndPath(a.Scope, rel) != nil || a.Type != "" && !strings.HasPrefix(strings.ToLower(rel), strings.ToLower(a.Type)) {
				return nil
			}
			b, e := os.ReadFile(path)
			if e != nil {
				return e
			}
			for line := range strings.SplitSeq(string(b), "\n") {
				if strings.Contains(strings.ToLower(line), strings.ToLower(a.Query)) {
					hits = append(hits, map[string]string{"path": rel, "snippet": line})
					if len(hits) >= a.Limit {
						return fs.SkipAll
					}
					break
				}
			}
			return nil
		})
		if e != nil {
			return Result{}, e
		}
		return r.limit(encode(hits))
	}
	if e := ValidateScopeAndPath(a.Scope, a.Path); e != nil {
		return Result{}, e
	}
	path, e := security.Resolve([]string{base}, a.Path, name != "memory_read")
	if e != nil {
		return Result{}, e
	}
	switch name {
	case "memory_write":
		if e := ValidateContentSafety(a.Content); e != nil {
			return Result{}, e
		}
		return text("saved"), cascade.Atomic(path, []byte(a.Content))
	case "memory_delete":
		return text("deleted"), os.Remove(path)
	default:
		b, e := os.ReadFile(path)
		if e != nil {
			return Result{}, e
		}
		return r.limit(string(b))
	}
}
