package tools

import (
	"agy/internal/overlay"
	"agy/internal/security"
	"agy/internal/security/sensitivity"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Enumerate allowed paths once for both engines. Passing a whole directory to
// rg would let it read files excluded by the runtime's file policy.
func (r *Runtime) searchFiles(ctx context.Context, base string, a Args, regex bool) ([]string, error) {
	mode := a.OutputMode
	if mode == "" {
		mode = "content"
	}
	if mode != "content" && mode != "files_only" && mode != "count" {
		return nil, errors.New("invalid output_mode")
	}
	n := max(a.Context, a.ContextLines)
	if n > 1000 || a.Context < 0 || a.ContextLines < 0 {
		return nil, errors.New("invalid context size")
	}
	if mode != "content" {
		n = 0
	}
	query := a.Query
	var re *regexp.Regexp
	var err error
	if regex {
		pattern := query
		if a.CaseInsensitive {
			pattern = "(?i)" + pattern
		}
		re, err = regexp.Compile(pattern)
		if err != nil {
			return nil, err
		}
	}
	queryLower := strings.ToLower(query)
	include, err := filters(base, a.Includes)
	if err != nil {
		return nil, err
	}
	exclude, err := filters(base, a.Excludes)
	if err != nil {
		return nil, err
	}
	var files, content []string
	matches := map[string][]string{}
	ignored := map[string][]pathPattern{}
	for _, root := range r.Roots {
		rel, err := filepath.Rel(root, base)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		dir := root
		if rel != "." {
			for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
				rules := append(ignored[filepath.Dir(dir)], r.ignore(dir)...)
				ignored[dir] = rules
				dir = filepath.Join(dir, seg)
				st, _ := os.Stat(dir)
				if rejectDirectory(seg) || matchesPath(rules, dir, st != nil && st.IsDir()) {
					return nil, nil
				}
			}
		}
		break
	}
	err = filepath.WalkDir(base, func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if e = ctx.Err(); e != nil {
			return e
		}
		parent := ignored[filepath.Dir(path)]
		_, blocked := security.Resolve(r.Roots, path, false)
		if blocked != nil || rejectDirectory(d.Name()) || sensitivity.IsSensitive(path) || matchesPath(parent, path, d.IsDir()) || matchesPath(exclude, path, d.IsDir()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if a.MaxDepth > 0 && path != base {
				if rel, rErr := filepath.Rel(base, path); rErr == nil {
					if strings.Count(filepath.ToSlash(rel), "/")+1 >= a.MaxDepth {
						return fs.SkipDir
					}
				}
			}
			ignored[path] = append(append([]pathPattern{}, parent...), r.ignore(path)...)
			return nil
		}
		if len(include) > 0 && !matchesPath(include, path, false) {
			return nil
		}
		info, e := d.Info()
		if e != nil || info.Size() > 4<<20 || !info.Mode().IsRegular() {
			return nil
		}
		files = append(files, path)
		if !regex && strings.Contains(d.Name(), query) && mode != "count" {
			matches[path] = []string{path}
			return nil
		}
		content = append(content, path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(content) > 0 {
		rg, rgErr := overlay.ExtractBinary("rg", "")
		engine := "embedded-rg"
		if errors.Is(rgErr, overlay.ErrUnavailable) {
			rg, rgErr = exec.LookPath("rg")
			engine = "system-rg"
		}
		if rgErr == nil {
			var hits map[string][]string
			hits, rgErr = rgSearch(ctx, rg, query, content, regex, n, a.CaseInsensitive)
			if rgErr == nil {
				for p, lines := range hits {
					matches[p] = lines
				}
			}
		}
		if rgErr != nil {
			engine = "go"
			for _, path := range content {
				if e := ctx.Err(); e != nil {
					return nil, e
				}
				b, e := os.ReadFile(path)
				if e != nil {
					return nil, e
				}
				lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
				last := -1
				for i, line := range lines {
					hit := false
					if regex {
						hit = re.MatchString(line)
					} else if a.CaseInsensitive {
						hit = strings.Contains(strings.ToLower(line), queryLower)
					} else {
						hit = strings.Contains(line, query)
					}
					if !hit {
						continue
					}
					for j := max(0, i-n, last+1); j <= min(len(lines)-1, i+n); j++ {
						matches[path] = append(matches[path], fmt.Sprintf("%s:%d %s", path, j+1, strings.TrimSuffix(lines[j], "\r")))
						last = j
					}
				}
			}
		}
		if r.Record != nil {
			if e := r.Record("search_engine", engine); e != nil {
				return nil, e
			}
		}
	}
	var result []string
	for _, path := range files {
		lines := matches[path]
		if len(lines) == 0 {
			continue
		}
		switch mode {
		case "files_only":
			result = append(result, path)
		case "count":
			result = append(result, fmt.Sprintf("%s:%d", path, len(lines)))
		default:
			result = append(result, lines...)
		}
	}
	return result, nil
}

func rejectDirectory(name string) bool {
	switch strings.ToLower(name) {
	case ".git", "node_modules", ".agy-output", ".agy-clone":
		return true
	}
	return false
}

func rgSearch(ctx context.Context, exe, query string, paths []string, regex bool, contextLines int, caseInsensitive bool) (map[string][]string, error) {
	if strings.ContainsAny(query, "\r\n") {
		return nil, errors.New("literal multiline query")
	}
	out := map[string][]string{}
	for len(paths) > 0 {
		// Keep batches well below the Windows UTF-16 command line limit.
		n := 1
		size := len(paths[0]) + len(query) + len(exe)
		for n < len(paths) && size+len(paths[n])+4 < 24000 {
			size += len(paths[n]) + 4
			n++
		}
		args := []string{"--no-config", "--text", "--encoding", "none", "--json", "-C", strconv.Itoa(contextLines)}
		if caseInsensitive {
			args = append(args, "-i")
		}
		if !regex {
			args = append(args, "--fixed-strings")
		}
		args = append(args, "-e", query, "--")
		cmd := exec.CommandContext(ctx, exe, append(args, paths[:n]...)...)
		cmd.Env = CommandEnv()
		raw, err := cmd.Output()
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				return nil, err
			}
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		for {
			var event struct {
				Type string `json:"type"`
				Data struct {
					Path  struct{ Text string }  `json:"path"`
					Lines struct{ Text *string } `json:"lines"`
					Line  int                    `json:"line_number"`
				} `json:"data"`
			}
			if err = dec.Decode(&event); err == io.EOF {
				break
			} else if err != nil {
				return nil, err
			}
			if event.Type != "match" && event.Type != "context" {
				continue
			}
			data := event.Data
			if data.Lines.Text == nil || data.Path.Text == "" {
				return nil, errors.New("non-UTF-8 match")
			}
			p := filepath.Clean(data.Path.Text)
			line := strings.TrimRight(*data.Lines.Text, "\r\n")
			out[p] = append(out[p], fmt.Sprintf("%s:%d %s", p, data.Line, line))
		}
		paths = paths[n:]
	}
	return out, nil
}
