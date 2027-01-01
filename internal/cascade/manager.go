package cascade

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
)

func ID() string { return fmt.Sprintf("%x", rand.Text()[:16]) }

var ErrBusy = errors.New("conversation is executing")

type session struct {
	parent  string
	ctx     context.Context
	cancel  context.CancelFunc
	busy    bool
	pending int
}
type CascadeManager struct {
	mu       sync.Mutex
	sessions map[string]*session
	changed  chan struct{}
	Store    *Store
}

func New(root string) *CascadeManager {
	return &CascadeManager{sessions: map[string]*session{}, changed: make(chan struct{}), Store: &Store{Root: root}}
}
func (m *CascadeManager) signal() { close(m.changed); m.changed = make(chan struct{}) }
func (m *CascadeManager) get(id string) *session {
	s := m.sessions[id]
	if s == nil {
		s = &session{}
		m.sessions[id] = s
	}
	return s
}
func (m *CascadeManager) AcquireExecution(ctx context.Context, id, parent string) (context.Context, func(), error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !ValidID(id) || parent != "" && !ValidID(parent) {
		return nil, nil, errors.New("invalid conversation")
	}
	for p := parent; p != ""; p = m.get(p).parent {
		if p == id {
			return nil, nil, errors.New("cyclic conversation parent")
		}
	}
	s := m.get(id)
	if s.busy {
		return nil, nil, ErrBusy
	}
	s.busy = true
	s.parent = parent
	// An old task may outlive its foreground lease. Keep a separate cancellation root.
	if s.ctx == nil || s.ctx.Err() != nil {
		s.ctx, s.cancel = context.WithCancel(context.Background())
	}
	run, cancel := context.WithCancel(s.ctx)
	stop := context.AfterFunc(ctx, cancel)
	if ctx.Err() != nil {
		cancel()
	}
	return run, sync.OnceFunc(func() { stop(); m.mu.Lock(); defer m.mu.Unlock(); s.busy = false; m.signal() }), nil
}
func (m *CascadeManager) Track(id string, daemon bool) func() {
	if daemon {
		return func() {}
	}
	m.mu.Lock()
	s := m.get(id)
	s.pending++
	m.mu.Unlock()
	return sync.OnceFunc(func() { m.mu.Lock(); defer m.mu.Unlock(); s.pending--; m.signal() })
}
func (m *CascadeManager) CancelTree(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := map[string]bool{}
	var walk func(string)
	walk = func(k string) {
		if seen[k] {
			return
		}
		seen[k] = true
		if s := m.sessions[k]; s != nil && s.cancel != nil {
			s.cancel()
		}
		for n, t := range m.sessions {
			if t.parent == k {
				walk(n)
			}
		}
	}
	walk(id)
}
func (m *CascadeManager) WaitForConversationFullyIdle(ctx context.Context, id string) error {
	for {
		m.mu.Lock()
		ready := true
		for key, s := range m.sessions {
			if !s.busy && s.pending == 0 {
				continue
			}
			for p := key; p != ""; p = m.sessions[p].parent {
				if p == id {
					ready = false
					break
				}
			}
			if !ready {
				break
			}
		}
		ch := m.changed
		m.mu.Unlock()
		if ready {
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
func (m *CascadeManager) ForkConversation(id string) (string, error) {
	steps, e := m.Store.Load(id)
	if e != nil {
		return "", e
	}
	child := ID()
	m.mu.Lock()
	m.get(child).parent = id
	m.mu.Unlock()
	// A fork gets a new coordinator and board. Keep dialogue and usage,
	// but do not transfer the parent's roster, pending tasks or board grants.
	fork := make([]Step, 0, len(steps))
	for _, s := range steps {
		switch s.Role {
		case "agent", "task", "swarm", "swarm_state", "board", "roster", "headless":
			continue
		case "tool_groups":
			var groups []string
			if json.Unmarshal(s.Content, &groups) == nil {
				groups = slices.DeleteFunc(groups, func(g string) bool { return g == "swarm" })
				s.Content, _ = json.Marshal(groups)
			}
		}
		fork = append(fork, s)
	}
	return child, m.Store.Replace(child, fork)
}
func (m *CascadeManager) RevertToStep(id string, index int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.get(id); s.busy || s.pending != 0 {
		return ErrBusy
	}
	steps, e := m.Store.Load(id)
	if e != nil {
		return e
	}
	if index < -1 || index >= len(steps) {
		return errors.New("invalid step")
	}
	return m.Store.Replace(id, steps[:index+1])
}

func (m *CascadeManager) Busy(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.get(id)
	return s.busy || s.pending != 0
}
