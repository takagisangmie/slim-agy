package tools

import (
	"agy/internal/cascade"
	"agy/internal/security"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

const ToolLimit = 8192
const PreviewLimit = 46080

func Preview(s string) string { return s[:min(len(s), PreviewLimit)] }

type Result struct {
	Text           string
	Review, Finish bool
}

func text(s string) Result { return Result{Text: s} }
func encode(x any) string  { b, _ := json.Marshal(x); return string(b) }
func (r *Runtime) limit(s string) (Result, error) {
	if len(s) <= ToolLimit {
		return text(s), nil
	}
	name := filepath.Join(".agy-output", cascade.ID()+".txt")
	p, e := security.Resolve(r.Roots, name, true)
	if e != nil {
		return Result{}, e
	}
	if e = cascade.Atomic(p, []byte(s)); e != nil {
		return Result{}, e
	}
	n := boundary(s, ToolLimit)
	return text(s[:n] + fmt.Sprintf("\n[truncated %d bytes total, read_file Path=%s ByteOffset=%d]", len(s), filepath.ToSlash(name), n)), nil
}
func boundary(s string, n int) int {
	for n > 0 && n < len(s) && !utf8.RuneStart(s[n]) {
		n--
	}
	if n == 0 {
		return min(ToolLimit, len(s))
	}
	return n
}
func ReadFile(path string, start, end, offset int) (string, error) {
	if start == 0 {
		start = 1
	}
	if start < 1 || end < 0 || end > 0 && end < start || offset < 0 {
		return "", errors.New("invalid line range or offset")
	}
	b, e := os.ReadFile(path)
	if e != nil {
		return "", e
	}
	lo, hi := 0, len(b)
	for line := 1; line < start; line++ {
		i := bytes.IndexByte(b[lo:], '\n')
		if i < 0 {
			return "", errors.New("line outside file")
		}
		lo += i + 1
	}
	if end > 0 {
		hi = lo
		for line := start; line <= end && hi < len(b); line++ {
			i := bytes.IndexByte(b[hi:], '\n')
			if i < 0 {
				hi = len(b)
				break
			}
			hi += i + 1
		}
	}
	if offset > hi-lo {
		return "", errors.New("offset outside range")
	}
	s := string(b[lo+offset : hi])
	if len(s) > ToolLimit {
		n := boundary(s, ToolLimit)
		s = s[:n] + fmt.Sprintf("\n[continue read_file same range ByteOffset=%d]", offset+n)
	}
	return s, nil
}

type Hunk struct {
	Target, Replacement string
	AllowMultiple       bool
}

func EditFile(path string, edits []Hunk) error {
	if len(edits) == 0 {
		return errors.New("no edits")
	}
	b, e := os.ReadFile(path)
	if e != nil {
		return e
	}
	src := string(b)
	type span struct {
		start, end int
		value      string
	}
	var all []span
	for _, edit := range edits {
		if edit.Target == "" {
			return errors.New("empty target")
		}
		found := 0
		for pos := 0; pos < len(src); {
			i := strings.Index(src[pos:], edit.Target)
			if i < 0 {
				break
			}
			i += pos
			found++
			if found > 1 && !edit.AllowMultiple {
				return errors.New("ambiguous target")
			}
			all = append(all, span{i, i + len(edit.Target), edit.Replacement})
			pos = i + 1
		}
		if found == 0 {
			return errors.New("target not found")
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].start < all[j].start })
	var out strings.Builder
	last := 0
	for _, s := range all {
		if s.start < last {
			return errors.New("overlapping edits")
		}
		out.WriteString(src[last:s.start])
		out.WriteString(s.value)
		last = s.end
	}
	out.WriteString(src[last:])
	return cascade.Atomic(path, []byte(out.String()))
}

type ArtifactMetadata struct {
	Summary                     string
	UserFacing, RequestFeedback bool
}

func WriteFile(path, content string, overwrite, appendMode bool) error {
	if appendMode && overwrite {
		return errors.New("append conflicts with overwrite")
	}
	if overwrite {
		return cascade.Atomic(path, []byte(content))
	}
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	flags := os.O_CREATE | os.O_WRONLY
	if appendMode {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_EXCL
	}
	f, e := os.OpenFile(path, flags, 0600)
	if e != nil {
		return e
	}
	_, e = f.WriteString(content)
	ce := f.Close()
	if e != nil {
		return e
	}
	return ce
}
func (r *Runtime) file(name string, a Args) (Result, error) {
	write := name == "write_file" || name == "edit_file"
	path, e := security.Resolve(r.Roots, a.Path, write)
	if e != nil && name == "read_file" {
		for _, skill := range r.Skills {
			if a.Path == skill.Path {
				path, e = skill.Resolve()
				break
			}
		}
	}
	if e != nil {
		return Result{}, e
	}
	if !write {
		if _, e := security.Resolve(r.Roots[:1], path, false); e != nil {
			r.Gate.ObserveExternal()
		}
	}
	switch name {
	case "list_directory":
		entries, e := os.ReadDir(path)
		if e != nil {
			return Result{}, e
		}
		var list []string
		for _, ent := range entries {
			if security.PathAllowed(ent.Name(), false) {
				list = append(list, ent.Name())
			}
		}
		return r.limit(encode(list))
	case "read_file", "computer_sandbox_read":
		v, e := ReadFile(path, a.StartLine, a.EndLine, a.ByteOffset)
		return text(v), e
	case "write_file":
		e = WriteFile(path, a.Content, a.Overwrite, a.Append)
	case "edit_file":
		if a.Target != "" {
			a.Edits = append([]Hunk{{a.Target, a.Replacement, a.AllowMultiple}}, a.Edits...)
		}
		e = EditFile(path, a.Edits)
	}
	if e != nil {
		return Result{}, e
	}
	res := text("updated " + a.Path)
	if a.ArtifactMetadata != nil {
		res.Review = a.ArtifactMetadata.RequestFeedback
		res.Text += " " + encode(a.ArtifactMetadata)
		if r.Record != nil {
			e = r.Record("artifact", a)
		}
	}
	if e == nil && r.Record != nil {
		e = r.Record("file_change", a)
	}
	return res, e
}
