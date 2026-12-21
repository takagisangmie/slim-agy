package tools

import (
	"agy/internal/security"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestTaskLogIncrementalUTF8(t *testing.T) {
	root := t.TempDir()
	task := &Task{ID: "test"}
	r := &Runtime{ID: "unit", State: root}
	task.startLog(r)
	path, err := r.outputPath(task.log.path)
	if err != nil {
		t.Fatal(err)
	}
	security.RegisterSecret("unique-fragment-secret-123")
	write := func(data string) {
		n, err := task.Write([]byte(data))
		if n != len(data) || err != nil {
			t.Fatal(n, err)
		}
	}
	check := func(expected string) {
		data, err := os.ReadFile(path)
		if err != nil || !utf8.Valid(data) || string(data) != expected {
			t.Fatalf("log %q %v", data, err)
		}
	}
	write("first\n" + "中"[:1])
	check("first\n")
	first := task.log.file
	write("中"[1:] + "文 unique-fragment-")
	check("first\n中文 ")
	write("secret-123\n")
	if task.log.file != first {
		t.Fatal("reopened task file")
	}
	check("first\n中文 <redacted>\n")
	// An independent append must survive subsequent writes using the same handle.
	ext, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ext.WriteString("marker\n"); err != nil {
		t.Fatal(err)
	}
	if err = ext.Close(); err != nil {
		t.Fatal(err)
	}
	write("end")
	task.closeLog()
	check("first\n中文 <redacted>\nmarker\nend")
	if _, err = first.Write([]byte("x")); err == nil {
		t.Fatal("log handle still open")
	}
}

type failingTaskWriter struct {
	calls int
	data  []byte
}

func (w *failingTaskWriter) Close() error { return nil }
func (w *failingTaskWriter) Write(p []byte) (int, error) {
	w.calls++
	if w.calls <= 2 {
		w.data = append(w.data, p[0])
		return 1, errors.New("disk full")
	}
	w.data = append(w.data, p...)
	return len(p), nil
}
func TestTaskLogBackoffAndPartialWrites(t *testing.T) {
	w := new(failingTaskWriter)
	l := taskLog{file: w}
	now := time.Unix(100, 0)
	l.appendPending(now, "abc")
	for range 1000 {
		l.appendPending(now, "abcdef")
	}
	if w.calls != 1 || l.written != 1 || l.delay != 100*time.Millisecond {
		t.Fatal(w.calls, l.written, l.delay)
	}
	l.appendPending(l.retryAt, "abcdef")
	if w.calls != 2 || l.delay != 200*time.Millisecond {
		t.Fatal(w.calls, l.delay)
	}
	l.appendPending(l.retryAt, "abcdefg")
	if string(w.data) != "abcdefg" || l.delay != 0 || l.written != 7 {
		t.Fatal(string(w.data), l.written, l.delay)
	}
	opens := 0
	l = taskLog{open: func() (io.WriteCloser, error) { opens++; return nil, errors.New("no access") }}
	for range 20 {
		l.appendPending(now, "abc")
		l.appendPending(now, "abc")
		now = l.retryAt
	}
	if opens != 20 || l.delay != 30*time.Second {
		t.Fatal(opens, l.delay)
	}
}
func TestTaskLogPollingReusesCursor(t *testing.T) {
	root := t.TempDir()
	r := &Runtime{ID: "unit", State: root}
	task := &Task{ID: "t", done: make(chan struct{})}
	task.startLog(r)
	data := strings.Repeat("a", 10000) + "\nend"
	_, _ = task.Write([]byte(data))
	task.closeLog()
	close(task.done)
	for range 5 {
		v, err := r.taskResult(task, true)
		if err != nil || !strings.Contains(v.Text, "Path=.agy-output/t.txt ByteOffset=") {
			t.Fatal(err, len(v.Text))
		}
	}
	files, err := os.ReadDir(filepath.Join(root, "outputs", r.ID))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
}

func TestOutputPagesAreSessionPrivate(t *testing.T) {
	r := &Runtime{ID: "first", State: t.TempDir(), Roots: []string{t.TempDir()}}
	result, err := r.limit(strings.Repeat("a", 2*ReadLimit) + "tail")
	if err != nil {
		t.Fatal(err)
	}
	_, ref, _ := strings.Cut(result.Text, "Path=")
	ref, _, _ = strings.Cut(ref, " ")
	page, err := r.file("read_file", Args{Path: ref, ByteOffset: ReadLimit})
	if err != nil || !strings.Contains(page.Text, "Path="+ref+" ") || strings.Contains(page.Text, r.State) {
		t.Fatal("invalid continuation", err)
	}
	for _, path := range []string{".agy-output/../auth.txt", ".agy-output/sub/file.txt", ".agy-output/../../auth.json"} {
		if _, err = r.outputPath(path); err == nil {
			t.Fatal(path)
		}
	}
	if _, err = r.file("write_file", Args{Path: ref, Content: "overwrite"}); err == nil {
		t.Fatal("wrote virtual output")
	}
	r.ID = "second"
	if _, err = r.file("read_file", Args{Path: ref}); !os.IsNotExist(err) {
		t.Fatal("cross-session read", err)
	}
	if entries, err := os.ReadDir(r.Roots[0]); err != nil || len(entries) > 0 {
		t.Fatal(entries, err)
	}
}
