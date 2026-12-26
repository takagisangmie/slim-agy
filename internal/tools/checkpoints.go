package tools

import (
	"agy/internal/cascade"
	"agy/internal/security"
	"agy/internal/security/sensitivity"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// Store preimages privately, never in a model prompt or transcript.
type change struct {
	Path     string      `json:"path"`
	Session  string      `json:"session"`
	Snapshot string      `json:"snapshot"`
	Before   string      `json:"before"`
	After    string      `json:"after"`
	Mode     os.FileMode `json:"mode"`
	Diff     string      `json:"diff,omitempty"`
	Artifact bool        `json:"artifact,omitempty"`
}
type image struct {
	data   []byte
	mode   os.FileMode
	exists bool
}

func (i image) digest() string {
	if !i.exists {
		return "absent"
	}
	return fmt.Sprintf("%x", sha256.Sum256(i.data))
}
func readImage(path string) (image, error) {
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return image{}, nil
	}
	if err != nil {
		return image{}, err
	}
	if !st.Mode().IsRegular() {
		return image{}, errors.New("expected regular file")
	}
	b, err := os.ReadFile(path)
	return image{b, st.Mode().Perm(), true}, err
}
func (i image) restore(path string) error {
	if !i.exists {
		err := os.Remove(path)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if err := cascade.Atomic(path, i.data); err != nil {
		return err
	}
	return os.Chmod(path, i.mode)
}

func (r *Runtime) private(rel string) (string, error) {
	if !cascade.ValidID(r.ID) || r.State == "" {
		return "", errors.New("invalid session storage")
	}
	if st, err := os.Lstat(r.State); err == nil && (!st.IsDir() || st.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0) {
		return "", errors.New("invalid session directory")
	}
	return security.Resolve([]string{r.State}, rel, true)
}
func (r *Runtime) snapshot(id string) (string, error) {
	if !cascade.ValidID(id) {
		return "", errors.New("invalid snapshot")
	}
	return r.private(filepath.Join("checkpoints", r.ID, id))
}
func (r *Runtime) commit(path, label string, artifact bool, before image, after []byte, diff string) error {
	mode := os.FileMode(0600)
	if before.exists {
		mode = before.mode
	}
	next := image{after, mode, true}
	c := change{label, r.ID, cascade.ID(), before.digest(), next.digest(), before.mode, diff, artifact}
	if r.Record != nil && before.exists {
		p, err := r.snapshot(c.Snapshot)
		if err != nil {
			return err
		}
		if err = cascade.Atomic(p, before.data); err != nil {
			return err
		}
	}
	now, err := readImage(path)
	if err != nil {
		return err
	}
	if now.digest() != c.Before {
		return errors.New("file changed during edit")
	}
	if err = next.restore(path); err != nil {
		return errors.Join(err, before.restore(path))
	}
	if r.Record != nil {
		role := "file_change"
		if artifact {
			role = "artifact"
		}
		if err = r.Record(role, c); err != nil {
			return errors.Join(err, before.restore(path))
		}
	}
	return nil
}

// Rewind verifies the full chain before applying any change. Refuse to
// overwrite content independently edited after the agent's last write.
func (r *Runtime) Rewind(turns int) error {
	if turns < 1 {
		return errors.New("expected a positive turn count")
	}
	if r.Manager.Busy(r.ID) {
		return cascade.ErrBusy
	}
	history, err := r.Manager.Store.Load(r.ID)
	if err != nil {
		return err
	}
	cut := len(history)
	for cut > 0 && turns > 0 {
		cut--
		if history[cut].Role == "fork" {
			return errors.New("cannot rewind before this fork")
		}
		if history[cut].Role == "user" {
			turns--
		}
	}
	if turns != 0 {
		return errors.New("not enough turns to rewind")
	}
	original, desired := map[string]image{}, map[string]image{}
	var paths []string
	for i := len(history) - 1; i >= cut; i-- {
		step := history[i]
		if step.Role != "file_change" && step.Role != "artifact" {
			continue
		}
		var c change
		if err = json.Unmarshal(step.Content, &c); err != nil {
			return err
		}
		if c.Session != r.ID || c.Snapshot == "" {
			continue
		}
		var path string
		if r.Authorize != nil {
			action := "write_file"
			if c.Artifact {
				action = "write_artifact"
			}
			if err = r.Authorize(action, Args{Path: c.Path}); err != nil {
				return err
			}
		}
		if c.Artifact {
			path, err = r.artifactPath(c.Path)
		} else {
			path, err = security.Resolve(r.Roots, c.Path, true)
		}
		if err != nil {
			return err
		}
		current, ok := desired[path]
		if !ok {
			current, err = readImage(path)
			if err != nil {
				return err
			}
			original[path] = current
			paths = append(paths, path)
		}
		if current.digest() != c.After {
			return fmt.Errorf("rewind conflict: %s changed externally", c.Path)
		}
		var pre image
		if c.Before != "absent" {
			p, err := r.snapshot(c.Snapshot)
			if err != nil {
				return err
			}
			pre, err = readImage(p)
			if err != nil {
				return err
			}
			pre.mode = c.Mode.Perm()
		}
		if pre.digest() != c.Before {
			return errors.New("snapshot integrity check failed")
		}
		desired[path] = pre
	}
	rollback := func(n int, why error) error {
		for j := n - 1; j >= 0; j-- {
			why = errors.Join(why, original[paths[j]].restore(paths[j]))
		}
		return why
	}
	for i, path := range paths {
		if err = desired[path].restore(path); err != nil {
			return rollback(i+1, err)
		}
	}
	if err = r.Manager.RevertToStep(r.ID, cut-1); err != nil {
		return rollback(len(paths), err)
	}
	r.ToolGroups = nil
	r.Steps = nil
	for _, st := range history[:cut] {
		switch st.Role {
		case "steps":
			_ = json.Unmarshal(st.Content, &r.Steps)
		case "tool_groups":
			_ = json.Unmarshal(st.Content, &r.ToolGroups)
		}
	}
	return nil
}

func (r *Runtime) artifactPath(name string) (string, error) {
	name = filepath.ToSlash(name)
	if !filepath.IsLocal(name) || strings.Contains(name, "\\") || name == "" || name == "." || filepath.ToSlash(filepath.Clean(name)) != name || !security.PathAllowed(name, true) {
		return "", errors.New("invalid artifact path")
	}
	if strings.Contains(name, "/") && !strings.HasPrefix(name, "scratch/") {
		return "", errors.New("subdirectories must be under scratch/")
	}
	return r.private(filepath.Join("brain", r.ID, name))
}
func (r *Runtime) InitArtifacts() error {
	p, err := r.artifactPath("scratch")
	if err != nil {
		return err
	}
	return os.MkdirAll(p, 0700)
}
func (r *Runtime) Artifacts() ([]string, error) {
	if err := r.InitArtifacts(); err != nil {
		return nil, err
	}
	base, err := r.private(filepath.Join("brain", r.ID))
	if err != nil {
		return nil, err
	}
	list := []string{}
	err = filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(base, path)
		if err != nil {
			return err
		}
		if _, err = r.artifactPath(rel); err == nil {
			list = append(list, filepath.ToSlash(rel))
		}
		return nil
	})
	slices.Sort(list)
	return list, err
}
func (r *Runtime) artifact(name string, a Args) (Result, error) {
	path, err := r.artifactPath(a.Path)
	if err != nil {
		return Result{}, err
	}
	if name == "read_artifact" {
		s, err := ReadFile(path, a.StartLine, a.EndLine, a.ByteOffset)
		return text(strings.ReplaceAll(s, "[continue read_file Path="+filepath.ToSlash(path)+" same range", "[continue read_artifact Path="+a.Path+" same range")), err
	}
	before, err := readImage(path)
	if err != nil {
		return Result{}, err
	}
	content := security.Redact(a.Content)
	if err = r.commit(path, a.Path, true, before, []byte(content), ""); err != nil {
		return Result{}, err
	}
	return Result{Text: "saved " + a.Path, Review: a.ArtifactMetadata != nil && a.ArtifactMetadata.RequestFeedback}, nil
}

func (r *Runtime) CopyArtifacts(dst *Runtime) error {
	files, err := r.Artifacts()
	if err != nil {
		return err
	}
	if err = dst.InitArtifacts(); err != nil {
		return err
	}
	for _, name := range files {
		src, err := r.artifactPath(name)
		if err != nil {
			return err
		}
		target, err := dst.artifactPath(name)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if err = cascade.Atomic(target, data); err != nil {
			return err
		}
	}
	return nil
}

// Render on demand from verified pre/post images. No source lines are added
// to the conversation log. Older or externally modified files keep summaries.
func (r *Runtime) UnifiedDiff(record json.RawMessage) string {
	var c change
	if json.Unmarshal(record, &c) != nil || c.Session != r.ID || c.Artifact || sensitivity.IsSensitive(c.Path) {
		return ""
	}
	path, err := security.Resolve(r.Roots, c.Path, false)
	if err != nil {
		return ""
	}
	read := func(p string) (image, error) {
		if st, e := os.Lstat(p); e != nil || st.Size() > 1<<20 {
			return image{}, errors.New("diff unavailable")
		}
		return readImage(p)
	}
	next, err := read(path)
	if err != nil || next.digest() != c.After {
		return ""
	}
	var prev image
	if c.Before != "absent" {
		p, err := r.snapshot(c.Snapshot)
		if err != nil {
			return ""
		}
		prev, err = read(p)
		if err != nil || prev.digest() != c.Before {
			return ""
		}
	}
	for _, b := range [][]byte{prev.data, next.data} {
		if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
			return ""
		}
	}
	split := func(b []byte) []string {
		if len(b) == 0 {
			return nil
		}
		lines := strings.SplitAfter(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
		if lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		return lines
	}
	a, b := split(prev.data), split(next.data)
	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		start++
	}
	for len(a) > start && len(b) > start && a[len(a)-1] == b[len(b)-1] {
		a = a[:len(a)-1]
		b = b[:len(b)-1]
	}
	if len(a) == start && len(b) == start {
		return ""
	}
	var out strings.Builder
	fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n@@ -%d,%d +%d,%d @@\n", c.Path, c.Path, min(start+1, len(a)), len(a)-start, min(start+1, len(b)), len(b)-start)
	for i, lines := range [][]string{a[start:], b[start:]} {
		for _, line := range lines {
			if out.Len()+len(line) > ReadLimit {
				return out.String() + "[diff truncated]"
			}
			out.WriteByte("-+"[i])
			out.WriteString(line)
			if !strings.HasSuffix(line, "\n") {
				out.WriteString("\n\\ No newline at end of file\n")
			}
		}
	}
	return out.String()
}
