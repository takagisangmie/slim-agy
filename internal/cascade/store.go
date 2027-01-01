package cascade

import (
	"agy/internal/configfile"
	"agy/internal/security"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"
)

type Step struct {
	Index   int             `json:"index"`
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
	Time    time.Time       `json:"time"`
}
type Store struct {
	Root     string
	mu       sync.Mutex
	listings map[string]listing
}

var idPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

func ValidID(id string) bool { return idPattern.MatchString(id) && filepath.IsLocal(id) }
func (s *Store) dir(id string) (string, error) {
	if !ValidID(id) {
		return "", errors.New("invalid conversation ID")
	}
	return filepath.Join(s.Root, id), nil
}
func Atomic(path string, b []byte) error {
	return AtomicMode(path, b, 0600)
}
func AtomicMode(path string, b []byte, mode os.FileMode) error {
	d := filepath.Dir(path)
	if e := os.MkdirAll(d, 0700); e != nil {
		return e
	}
	f, e := os.CreateTemp(d, ".stage-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(b); e == nil && mode.Perm() != 0600 {
		e = f.Chmod(mode.Perm())
	}
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	return os.Rename(f.Name(), path)
}
func read(path string) ([]byte, error) {
	b, e := configfile.Read(path)
	if os.IsNotExist(e) {
		return nil, nil
	}
	return b, e
}
func load(d string) (steps []Step, err error) {
	b, e := read(filepath.Join(d, "snapshot.json"))
	if e != nil {
		return nil, e
	}
	if len(b) > 0 {
		if e = json.Unmarshal(b, &steps); e != nil {
			return nil, e
		}
	}
	b, e = read(filepath.Join(d, "wal.jsonl"))
	if e != nil {
		return nil, e
	}
	for line := range bytes.SplitSeq(b[:bytes.LastIndexByte(b, '\n')+1], []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var st Step
		if e = json.Unmarshal(line, &st); e != nil {
			return nil, e
		}
		if st.Index > len(steps) {
			return nil, errors.New("WAL step gap")
		}
		if st.Index == len(steps) {
			steps = append(steps, st)
		}
	}
	return steps, nil
}
func (s *Store) Load(id string) ([]Step, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, e := s.dir(id)
	if e != nil {
		return nil, e
	}
	return load(d)
}
func visible(st Step) bool { return st.Role == "user" || st.Role == "assistant" }
func appendRecord(path string, b []byte) (int64, error) {
	raw, e := read(path)
	if e != nil {
		return 0, e
	}
	off := int64(bytes.LastIndexByte(raw, '\n') + 1)
	f, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return 0, e
	}
	if int64(len(raw)) != off {
		e = f.Truncate(off)
	}
	if e == nil {
		_, e = f.WriteAt(b, off)
	}
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e == nil {
		e = ce
	}
	if e != nil {
		_ = os.Truncate(path, off)
	}
	return off, e
}
func (s *Store) Append(id, role string, content any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, e := s.dir(id)
	if e != nil {
		return e
	}
	if e = os.MkdirAll(d, 0700); e != nil {
		return e
	}
	steps, e := load(d)
	if e != nil {
		return e
	}
	raw, e := json.Marshal(content)
	if e != nil {
		return e
	}
	raw, e = security.MaskJSON(raw)
	if e != nil {
		return e
	}
	st := Step{len(steps), role, raw, time.Now().UTC()}
	b, e := json.Marshal(st)
	if e != nil {
		return e
	}
	b = append(b, '\n')
	names := []string{"transcript_full.jsonl"}
	if visible(st) {
		names = append(names, "transcript.jsonl")
	}
	names = append(names, "wal.jsonl")
	offsets := map[string]int64{}
	for _, n := range names {
		p := filepath.Join(d, n)
		off, e := appendRecord(p, b)
		if e != nil {
			for file, pos := range offsets {
				_ = os.Truncate(file, pos)
			}
			return e
		}
		offsets[p] = off
	}
	return nil
}
func replace(d string, steps []Step) error {
	var full, short bytes.Buffer
	for i, st := range steps {
		st.Index = i
		steps[i] = st
		if e := json.NewEncoder(&full).Encode(st); e != nil {
			return e
		}
		if visible(st) {
			if e := json.NewEncoder(&short).Encode(st); e != nil {
				return e
			}
		}
	}
	b, e := json.Marshal(steps)
	if e != nil {
		return e
	}
	for _, f := range []struct {
		name string
		b    []byte
	}{{"snapshot.json", b}, {"wal.jsonl", nil}, {"transcript_full.jsonl", full.Bytes()}, {"transcript.jsonl", short.Bytes()}} {
		if e = Atomic(filepath.Join(d, f.name), f.b); e != nil {
			return e
		}
	}
	return nil
}
func (s *Store) Replace(id string, steps []Step) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, e := s.dir(id)
	if e != nil {
		return e
	}
	return replace(d, steps)
}
func (s *Store) Compact(id string, dry, undo bool) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, e := s.dir(id)
	if e != nil {
		return "", e
	}
	steps, e := load(d)
	if e != nil && !undo {
		return "", e
	}
	backup := filepath.Join(d, "backup.json.gz")
	if undo {
		file, e := os.Open(backup)
		if e != nil {
			return "", e
		}
		defer file.Close()
		gz, e := gzip.NewReader(file)
		if e != nil {
			return "", e
		}
		defer gz.Close()
		raw, e := io.ReadAll(gz)
		if e != nil {
			return "", e
		}
		if e = json.Unmarshal(raw, &steps); e != nil {
			return "", e
		}
	}
	info := fmt.Sprintf("%s steps=%d dry-run=%t undo=%t", id, len(steps), dry, undo)
	if dry {
		return info, nil
	}
	if !undo {
		if len(steps) == 0 {
			return "", errors.New("empty conversation")
		}
		var archive bytes.Buffer
		gz := gzip.NewWriter(&archive)
		if e = json.NewEncoder(gz).Encode(steps); e != nil {
			return "", e
		}
		if e = gz.Close(); e != nil {
			return "", e
		}
		if e = Atomic(backup, archive.Bytes()); e != nil {
			return "", e
		}
	}
	return info, replace(d, steps)
}
func (s *Store) DeleteBackup(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, e := s.dir(id)
	if e != nil {
		return e
	}
	e = os.Remove(filepath.Join(d, "backup.json.gz"))
	if os.IsNotExist(e) {
		return nil
	}
	return e
}
func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, e := s.dir(id)
	if e != nil {
		return e
	}
	return os.RemoveAll(d)
}
func (s *Store) Size(id string) (int64, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, e := s.dir(id)
	if e != nil {
		return 0, time.Time{}, e
	}
	steps, e := load(d)
	if e != nil {
		return 0, time.Time{}, e
	}
	var updated time.Time
	if len(steps) > 0 {
		updated = steps[len(steps)-1].Time
	}
	var total int64
	entries, e := os.ReadDir(d)
	if e != nil {
		return 0, updated, e
	}
	for _, ent := range entries {
		if info, err := ent.Info(); err == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
	}
	return total, updated, nil
}

// Cache only listing metadata. A resumed conversation always reloads its
// complete history and permissions. Recheck both files for other writers.
type Summary struct {
	ID       string    `json:"sessionId"`
	Title    string    `json:"title,omitempty"`
	Cwd      string    `json:"cwd,omitempty"`
	Updated  time.Time `json:"updatedAt"`
	Headless bool      `json:"-"`
}

func Headless(steps []Step) bool {
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i].Role == "headless" {
			return string(steps[i].Content) == "true"
		}
	}
	return false
}

type listing struct {
	summary Summary
	files   [2]os.FileInfo
	last    time.Time
	present bool
}

func (s *Store) listing(id string) (listing, error) {
	dir := filepath.Join(s.Root, id)
	old, unchanged := s.listings[id]
	var next listing
	for i, name := range []string{"snapshot.json", "wal.jsonl"} {
		fi, err := os.Lstat(filepath.Join(dir, name))
		if err != nil && !os.IsNotExist(err) {
			return listing{}, err
		}
		prior := old.files[i]
		if fi != nil && !fi.Mode().IsRegular() {
			return listing{}, errors.New("expected regular conversation file")
		}
		if (fi == nil) != (prior == nil) || fi != nil && (!fi.ModTime().Equal(prior.ModTime()) || fi.Size() != prior.Size() || !os.SameFile(fi, prior)) {
			unchanged = false
		}
		next.files[i] = fi
	}
	if unchanged {
		return old, nil
	}
	steps, err := load(dir)
	if err == nil && len(steps) > 0 {
		next.present = true
		next.last = steps[len(steps)-1].Time
		row := Summary{ID: id, Updated: next.last, Headless: Headless(steps)}
		for _, st := range steps {
			switch st.Role {
			case "title":
				_ = json.Unmarshal(st.Content, &row.Title)
			case "environment":
				var env struct{ Root string }
				if json.Unmarshal(st.Content, &env) == nil {
					row.Cwd = env.Root
				}
			}
		}
		next.summary = row
	}
	return next, err
}
func (s *Store) List() ([]string, error) {
	rows, err := s.Summaries(true)
	var ids []string
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	return ids, err
}

func (s *Store) Summaries(includeHeadless bool) ([]Summary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	es, e := os.ReadDir(s.Root)
	if os.IsNotExist(e) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	var rows []Summary
	next := make(map[string]listing, len(es))
	for _, ent := range es {
		if ent.IsDir() && ValidID(ent.Name()) {
			item, e := s.listing(ent.Name())
			if e != nil {
				return nil, e
			}
			next[ent.Name()] = item
			if item.present && (includeHeadless || !item.summary.Headless) {
				rows = append(rows, item.summary)
			}
		}
	}
	s.listings = next
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Updated.After(rows[j].Updated) })
	return rows, nil
}
