package tools

import (
	"agy/internal/cascade"
	"agy/internal/provider"
	"agy/internal/security"
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

const ToolLimit = 8192
const ReadLimit = 46080
const PreviewLimit = ReadLimit

func Preview(s string) string { return s[:boundary(s, min(len(s), PreviewLimit))] }

type Result struct {
	Image          *provider.ImageSource `json:"-"`
	Text           string
	Review, Finish bool
}

func text(s string) Result { return Result{Text: s} }
func encode(x any) string  { b, _ := json.Marshal(x); return string(b) }

// Preserve the short continuation path without creating workspace files.
// Only a single generated filename in this session may be resolved.
func (r *Runtime) outputPath(name string) (string, error) {
	file, ok := strings.CutPrefix(filepath.ToSlash(name), ".agy-output/")
	id, txt := strings.CutSuffix(file, ".txt")
	if !ok || !txt || !cascade.ValidID(id) {
		return "", errors.New("invalid output reference")
	}
	return r.private(filepath.Join("outputs", r.ID, file))
}

func (r *Runtime) limit(s string) (Result, error) {
	return r.limitBytes(s, ReadLimit)
}
func (r *Runtime) limitBytes(s string, limit int) (Result, error) {
	if len(s) <= limit {
		return text(s), nil
	}
	name := ".agy-output/" + cascade.ID() + ".txt"
	p, e := r.outputPath(name)
	if e != nil {
		return Result{}, e
	}
	if e = cascade.Atomic(p, []byte(s)); e != nil {
		return Result{}, e
	}
	n := boundary(s, limit)
	msg := s[:n] + fmt.Sprintf("\n[truncated %d bytes total, read_file Path=%s ByteOffset=%d]", len(s), filepath.ToSlash(name), n)
	if limit == ToolLimit {
		msg += tailPreview(s, n)
	}
	return text(msg), nil
}
func tailPreview(s string, headEnd int) string {
	const tailMax = 512
	if len(s) <= headEnd+tailMax {
		return ""
	}
	start := len(s) - tailMax
	if start < headEnd {
		start = headEnd
	}
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	if start >= len(s) {
		return ""
	}
	return "\n[tail]\n" + s[start:]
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
	return readPage(path, filepath.ToSlash(path), start, end, offset)
}
func readPage(path, display string, start, end, offset int) (string, error) {
	if start == 0 {
		start = 1
	}
	if start < 1 || end < 0 || end > 0 && end < start || offset < 0 {
		return "", errors.New("invalid line range or offset")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	// Keep one page plus one byte for continuation detection even on long lines.
	rd := bufio.NewReader(f)
	var page []byte
	skip := offset
	line := 1
	for end == 0 || line <= end {
		piece, readErr := rd.ReadSlice('\n')
		if readErr != nil && readErr != io.EOF && readErr != bufio.ErrBufferFull {
			return "", readErr
		}
		if line >= start {
			n := min(skip, len(piece))
			skip -= n
			piece = piece[n:]
			page = append(page, piece[:min(len(piece), ReadLimit+1-len(page))]...)
			if len(page) > ReadLimit {
				break
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr == nil {
			line++
		}
	}
	if line < start {
		return "", errors.New("line outside file")
	}
	if skip > 0 {
		return "", errors.New("offset outside range")
	}
	s := string(page)
	if len(s) > ReadLimit {
		n := boundary(s, ReadLimit)
		s = s[:n] + fmt.Sprintf("\n[continue read_file Path=%s same range ByteOffset=%d]", display, offset+n)
	}
	return s, nil
}

type Hunk struct {
	Target, Replacement string
	AllowMultiple       bool
}

// An explicit empty replacement is deletion. A missing or null one is a
// malformed request. Check the original JSON before zero values erase this distinction.
func checkReplacements(raw []byte, a Args) error {
	var input struct {
		Replacement *string
		Edits       []struct{ Replacement *string }
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	var missing []string
	if a.Target != "" && input.Replacement == nil {
		missing = append(missing, "Target")
	}
	for i, h := range input.Edits {
		if h.Replacement == nil {
			missing = append(missing, fmt.Sprintf("edit %d", i+1))
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing Replacement for %s, use an explicit empty string to delete", strings.Join(missing, ", "))
	}
	return nil
}

func lineEnding(src string) string {
	if !strings.Contains(src, "\n") {
		return ""
	}
	n := strings.Count(src, "\r\n")
	total := strings.Count(src, "\n")
	if n > 0 && n != total {
		return ""
	}
	if n > 0 {
		return "\r\n"
	}
	return "\n"
}
func preserveEOL(eol, content string) string {
	if eol == "" {
		return content
	}
	content = strings.ReplaceAll(content, "\r\n", "\n")
	if eol == "\r\n" {
		content = strings.ReplaceAll(content, "\n", "\r\n")
	}
	return content
}

func EditFile(path string, edits []Hunk) error {
	before, err := readImage(path)
	if err != nil {
		return err
	}
	if !before.exists {
		return os.ErrNotExist
	}
	out, _, err := applyHunks(string(before.data), edits)
	if err != nil {
		return err
	}
	return (image{out, before.mode, true}).restore(path)
}

func applyHunks(src string, edits []Hunk) ([]byte, string, error) {
	if len(edits) == 0 {
		return nil, "", errors.New("no edits")
	}
	type span struct {
		start, end, index int
		replacement       string
	}
	var all []span
	problems := make([]string, len(edits))
	eol := lineEnding(src)
	hasCRLF := strings.Contains(src, "\r\n")
	for k, h := range edits {
		if h.Target == "" {
			problems[k] = "empty target"
			continue
		}
		target, replacement := h.Target, h.Replacement
		if hasCRLF && !strings.Contains(target, "\r\n") && strings.Contains(target, "\n") && !strings.Contains(src, target) {
			crlfTarget := strings.ReplaceAll(target, "\n", "\r\n")
			if strings.Contains(src, crlfTarget) {
				target = crlfTarget
				if !strings.Contains(replacement, "\r\n") {
					replacement = strings.ReplaceAll(replacement, "\n", "\r\n")
				}
			}
		}
		replacement = preserveEOL(eol, replacement)
		first := len(all)
		for pos := 0; pos < len(src); {
			i := strings.Index(src[pos:], target)
			if i < 0 {
				break
			}
			i += pos
			if len(all) > first && !h.AllowMultiple {
				problems[k] = "ambiguous target"
				all = all[:first]
				break
			}
			all = append(all, span{i, i + len(target), k, replacement})
			pos = i + 1
		}
		if first == len(all) && problems[k] == "" {
			problems[k] = "target not found"
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].start < all[j].start })
	var furthest span
	for _, s := range all {
		if s.start < furthest.end {
			problems[s.index] = "overlapping edits"
			problems[furthest.index] = "overlapping edits"
		}
		if s.end > furthest.end {
			furthest = s
		}
	}
	var failures []string
	for i, p := range problems {
		if p != "" {
			failures = append(failures, fmt.Sprintf("edit %d: %s", i+1, p))
		}
	}
	if len(failures) > 0 {
		return nil, "", errors.New(strings.Join(failures, ", "))
	}
	var out strings.Builder
	last := 0
	for _, s := range all {
		out.WriteString(src[last:s.start])
		out.WriteString(s.replacement)
		last = s.end
	}
	out.WriteString(src[last:])
	return []byte(out.String()), diffSummary(src, out.String()), nil
}

// Count lines added and removed, accounting for unchanged lines between hunks.
func diffSummary(old, next string) string {
	a, b := strings.SplitAfter(old, "\n"), strings.SplitAfter(next, "\n")
	counts := map[string]int{}
	for _, s := range a {
		if s != "" {
			counts[s]++
		}
	}
	plus, minus := 0, 0
	for _, s := range b {
		if s != "" {
			if counts[s] > 0 {
				counts[s]--
			} else {
				plus++
			}
		}
	}
	for _, n := range counts {
		minus += n
	}
	return fmt.Sprintf("+%d/-%d", plus, minus)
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
		if before, err := os.ReadFile(path); err == nil {
			content = preserveEOL(string(before), content)
		} else if !os.IsNotExist(err) {
			return err
		}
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

const maxImage = 5 << 20

var imageTypes = map[string]string{".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp"}

func loadImage(path, mime string) (Result, error) {
	f, err := os.Open(path)
	if err != nil {
		return Result{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return Result{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxImage {
		return Result{}, errors.New("expected an image file up to 5 MiB")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxImage+1))
	if err != nil {
		return Result{}, err
	}
	if len(data) > maxImage || http.DetectContentType(data) != mime {
		return Result{}, errors.New("image signature does not match extension or exceeds 5 MiB")
	}
	return Result{Text: fmt.Sprintf("[image %s, %d bytes, %s]", mime, len(data), filepath.Base(path)), Image: &provider.ImageSource{Type: "base64", MediaType: mime, Data: base64.StdEncoding.EncodeToString(data)}}, nil
}
func (r *Runtime) file(name string, a Args) (Result, error) {
	if strings.HasPrefix(filepath.ToSlash(a.Path), ".agy-output/") {
		if name != "read_file" {
			return Result{}, errors.New("task output is read-only")
		}
		path, err := r.outputPath(a.Path)
		if err != nil {
			return Result{}, err
		}
		v, err := readPage(path, filepath.ToSlash(a.Path), a.StartLine, a.EndLine, a.ByteOffset)
		return text(v), err
	}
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
		if mime := imageTypes[strings.ToLower(filepath.Ext(path))]; mime != "" {
			return loadImage(path, mime)
		}
		if documentType(path) {
			v, err := documentText(path, a.SpreadsheetOptions)
			if err != nil {
				return Result{}, err
			}
			return r.limit(v)
		}
		v, e := ReadFile(path, a.StartLine, a.EndLine, a.ByteOffset)
		if e == nil && a.IncludeLineNumbers {
			var out strings.Builder
			n := max(1, a.StartLine)
			for line := range strings.SplitAfterSeq(v, "\n") {
				if line != "" {
					fmt.Fprintf(&out, "%d:%s", n, line)
					n++
				}
			}
			return r.limit(out.String())
		}
		return text(v), e
	}
	before, err := readImage(path)
	if err != nil {
		return Result{}, err
	}
	var after []byte
	var diff string
	if name == "write_file" {
		if a.Append && a.Overwrite {
			return Result{}, errors.New("append conflicts with overwrite")
		}
		if before.exists && !a.Append && !a.Overwrite {
			return Result{}, os.ErrExist
		}
		after = []byte(preserveEOL(lineEnding(string(before.data)), a.Content))
		if a.Append {
			after = append(bytes.Clone(before.data), after...)
		}
		diff = diffSummary(string(before.data), string(after))
	} else {
		if !before.exists {
			return Result{}, os.ErrNotExist
		}
		if a.Target != "" {
			a.Edits = append([]Hunk{{a.Target, a.Replacement, a.AllowMultiple}}, a.Edits...)
		}
		after, diff, err = applyHunks(string(before.data), a.Edits)
		if err != nil {
			return Result{}, err
		}
	}
	if err = r.commit(path, a.Path, false, before, after, diff); err != nil {
		return Result{}, err
	}
	res := text("updated " + a.Path + " " + diff)
	if a.ArtifactMetadata != nil {
		res.Review = a.ArtifactMetadata.RequestFeedback
		res.Text += " " + encode(a.ArtifactMetadata)
		if r.Record != nil {
			err = r.Record("artifact", map[string]any{"path": a.Path, "metadata": a.ArtifactMetadata})
		}
	}
	return res, err
}
