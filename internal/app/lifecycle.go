package app

import (
	"bytes"
	"context"
	"os"
	"strings"
	"sync"
	"time"
)

func (e *Engine) leaveSession(id string) {
	e.Manager.CancelTree(id)
	e.approvals.reset()
	e.LastBTW = ""
	e.mu.Lock()
	r := e.sessions[id]
	delete(e.sessions, id)
	delete(e.headers, id)
	e.mu.Unlock()
	if r != nil {
		r.CancelTasks()
		r.CloseMCP()
	}
}

// Watch only live terminal/pipe input during a turn. Leave already-buffered
// scripted lines in the scanner and never steal an approval or password.
type turnInput struct {
	mu                  sync.Mutex
	file                *os.File
	tty, active, dialog bool
	restore             func()
	pending             []byte
	next                string
	cancel              context.CancelFunc
	escape              time.Time
}

func (k *turnInput) start(cancel context.CancelFunc) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.cancel = cancel
	k.active = true
	if k.tty {
		k.restore, k.active = inputMode(k.file)
	} else if len(k.pending) > 0 || inputReady(k.file, false) {
		// Piped commands already waiting at dispatch (especially -i) are a
		// script for subsequent prompts. Only watch for newly arriving input.
		k.active = false
	}
}
func (k *turnInput) finish() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.cancel = nil
	k.active = false
	if k.restore != nil {
		k.restore()
		k.restore = nil
	}
	k.escape = time.Time{}
}
func (k *turnInput) pause() func() {
	k.mu.Lock()
	k.dialog = true
	if k.restore != nil {
		k.restore()
		k.restore = nil
	}
	return func() {
		k.dialog = false
		if k.active && k.tty {
			k.restore, k.active = inputMode(k.file)
		}
		k.mu.Unlock()
	}
}
func (k *turnInput) interrupted() bool {
	if !k.mu.TryLock() {
		return false
	}
	defer k.mu.Unlock()
	if !k.active {
		return false
	}
	if inputReady(k.file, k.tty) {
		var buf [4096]byte
		n, _ := k.file.Read(buf[:])
		if n > 0 {
			k.pending = append(k.pending, buf[:n]...)
			if k.tty && bytes.IndexByte(k.pending, 3) >= 0 {
				k.pending = nil
				return true
			}
			if k.tty && len(k.pending) > 0 && k.pending[len(k.pending)-1] == 27 && k.pending[0] != '!' {
				k.escape = time.Now()
				return false
			}
			if k.tty && len(k.pending) > 1 && k.pending[0] == '!' && k.pending[len(k.pending)-1] == 27 {
				k.pending = nil
				return false
			}
		}
	}
	if k.tty && len(k.pending) > 0 && k.pending[len(k.pending)-1] == 27 && !k.escape.IsZero() && time.Since(k.escape) > 40*time.Millisecond {
		k.pending = nil
		return true
	}
	if i := bytes.IndexAny(k.pending, "\r\n"); i >= 0 {
		line := strings.TrimSpace(string(k.pending[:i]))
		if !k.tty && (line == "/exit" || line == "/quit") {
			return false
		}
		if k.queueSwitch(line) {
			k.pending = bytes.TrimLeft(k.pending[i+1:], "\r\n")
			return true
		}
	}
	if len(k.pending) > 16<<20 {
		k.pending = nil
		return true
	}
	return false
}

// Caller holds mu while reading input, including from a permission dialog.
func (k *turnInput) queueSwitch(line string) bool {
	switch line {
	case "/logout", "/logout --global", "/new", "/clear", "/exit", "/quit":
		if k.cancel != nil {
			k.next = line
			k.cancel()
			return true
		}
	}
	return false
}

// Return any unconsumed keystrokes to the normal line editor.
func (k *turnInput) Read(p []byte) (int, error) {
	if len(k.pending) > 0 && !(k.tty && k.dialog) {
		n := copy(p, k.pending)
		k.pending = k.pending[n:]
		return n, nil
	}
	return k.file.Read(p)
}
