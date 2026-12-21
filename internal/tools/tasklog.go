package tools

import (
	"agy/internal/security"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// taskLog is owned by the command's single output reader. written is a byte
// cursor in the retained status buffer, including after a short write.
type taskLog struct {
	path    string
	open    func() (io.WriteCloser, error)
	file    io.WriteCloser
	written int
	retryAt time.Time
	delay   time.Duration
	tail    string
	mask    func(string)
	flush   func()
}

func (t *Task) startLog(roots []string) {
	name := filepath.Join(".agy-output", t.ID+".txt")
	l := &taskLog{path: filepath.ToSlash(name)}
	l.open = func() (io.WriteCloser, error) {
		path, err := security.Resolve(roots, name, true)
		if err != nil {
			return nil, err
		}
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return nil, err
		}
		return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0600)
	}
	l.mask, l.flush = security.StreamMask(func(s string) { t.output.WriteString(security.Redact(s)) })
	t.log = l
}

func (l *taskLog) appendPending(now time.Time, s string) {
	if l.written >= len(s) || now.Before(l.retryAt) {
		return
	}
	var err error
	if l.file == nil {
		l.file, err = l.open()
		if err != nil {
			l.file = nil
		}
	}
	if err == nil {
		var n int
		n, err = io.WriteString(l.file, s[l.written:])
		l.written += n
		if n == 0 && err == nil {
			err = io.ErrShortWrite
		}
	}
	if err != nil || l.written < len(s) {
		l.delay = min(30*time.Second, max(100*time.Millisecond, 2*l.delay))
		l.retryAt = now.Add(l.delay)
	} else {
		l.delay = 0
		l.retryAt = time.Time{}
	}
}

func (l *taskLog) write(b []byte) {
	s := l.tail + string(b)
	l.tail = ""
	// A pipe read can stop midway through a rune.
	start := len(s)
	for start > 0 && len(s)-start < utf8.UTFMax {
		start--
		if utf8.RuneStart(s[start]) {
			if !utf8.FullRuneInString(s[start:]) {
				l.tail = s[start:]
				s = s[:start]
			}
			break
		}
	}
	if len(s) > 0 {
		l.mask(strings.ToValidUTF8(s, "\uFFFD"))
	}
}

func (t *Task) closeLog() {
	if l := t.log; l != nil {
		if l.tail != "" {
			l.mask("\uFFFD")
		}
		l.flush()
		// One final drain on exit, even if the last write was backed off.
		l.retryAt = time.Time{}
		l.appendPending(time.Now(), t.output.String())
		if l.file != nil {
			_ = l.file.Close()
		}
	}
}

func (r *Runtime) taskResult(t *Task, propagateError bool) (Result, error) {
	t.mu.Lock()
	header, output, cmdErr := t.statusHeaderLocked(), t.output.String(), t.err
	if !propagateError {
		cmdErr = nil
	}
	if t.log == nil {
		t.mu.Unlock()
		out, err := r.limitBytes(header+security.Redact(output), ToolLimit)
		if err != nil {
			return out, err
		}
		return out, cmdErr
	}
	written, path := t.log.written, t.log.path
	total := len(output)
	t.mu.Unlock()
	full := header + output
	s := full[:min(len(full), ToolLimit)]
	if len(full) > ToolLimit {
		n := boundary(s, ToolLimit)
		offset := max(0, n-len(header))
		s = s[:n]
		if written > offset {
			s += fmt.Sprintf("\n[truncated %d bytes total, read_file Path=%s ByteOffset=%d]", total, path, offset)
		} else {
			s += fmt.Sprintf("\n[truncated %d bytes total; log flushing]", total)
		}
		s += tailPreview(full, n)
	}
	if written < total {
		s += "\n[task log incomplete]"
	}
	return text(s), cmdErr
}
