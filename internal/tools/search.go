package tools

import (
	"agy/internal/overlay"
	"agy/internal/security"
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
	"strings"
)

// Enumerate allowed paths once for both engines. Passing a whole directory to
// rg would let it read files excluded by the runtime's file policy.
func (r *Runtime) searchFiles(ctx context.Context, base, query string) ([]string, error) {
	var files []string
	matches := map[string][]string{}
	err := filepath.WalkDir(base, func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if e = ctx.Err(); e != nil {
			return e
		}
		if _, e = security.Resolve(r.Roots, path, false); e != nil || strings.EqualFold(d.Name(), ".git") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if strings.Contains(d.Name(), query) {
			files = append(files, path)
			matches[path] = []string{path}
			return nil
		}
		info, e := d.Info()
		if e != nil || info.Size() > 4<<20 || !info.Mode().IsRegular() {
			return nil
		}
		files = append(files, path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	var content []string
	for _, path := range files {
		if matches[path] == nil {
			content = append(content, path)
		}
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
			hits, rgErr = rgSearch(ctx, rg, query, content)
			if rgErr == nil {
				for path, lines := range hits {
					matches[path] = lines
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
				for i, line := range strings.Split(string(b), "\n") {
					if strings.Contains(line, query) {
						matches[path] = append(matches[path], fmt.Sprintf("%s:%d %s", path, i+1, strings.TrimRight(line, "\r")))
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
		result = append(result, matches[path]...)
	}
	return result, nil
}

func rgSearch(ctx context.Context, exe, query string, paths []string) (map[string][]string, error) {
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
		args := []string{"--no-config", "--text", "--fixed-strings", "--encoding", "none", "--json", "-e", query, "--"}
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
			if event.Type != "match" {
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
