package tools

import (
	"agy/internal/cascade"
	"agy/internal/provider"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

const DefaultDepth = 10

func CheckDepth(depth, limit int) error {
	if limit == 0 {
		limit = DefaultDepth
	}
	if depth >= limit {
		return errors.New("max_nesting_depth exceeded")
	}
	return nil
}

type Definition struct {
	Name, Description, SystemPrompt                       string
	EnableWriteTools, EnableSubagentTools, EnableMCPTools bool
}

func (d Definition) Allows(name string) bool {
	switch name {
	case "write_artifact", "write_file", "edit_file", "run_command", "run_workflow", "memory_write", "memory_delete", "desktop", "generate_image", "manage_task":
		return d.EnableWriteTools
	case "define_subagent", "invoke_subagent", "manage_subagents", "swarm", "send_message", "swarm_wait", "post_message":
		return d.EnableSubagentTools
	case "list_mcp_prompts", "get_mcp_prompt", "list_mcp_tools", "call_mcp_tool", "list_resources", "read_resource", "list_plugin_accounts":
		return d.EnableMCPTools
	}
	return true
}

type Member struct {
	Model       string
	waiting     bool
	parent, dir string
	delegate    Delegate
	definition  Definition

	ID, Name, Status, Output string
	Coordinator              bool
	cancel                   context.CancelFunc
}
type Post struct{ From, To, Channel, Message string }
type Team struct {
	Title, CoordinatorID string

	mu          sync.Mutex
	Definitions map[string]Definition
	Members     map[string]*Member
	Board       []Post
	changed     chan struct{}
	LiveCap     int
}

func NewTeam() *Team {
	return &Team{Definitions: map[string]Definition{}, Members: map[string]*Member{}, changed: make(chan struct{})}
}
func (t *Team) signal() { close(t.changed); t.changed = make(chan struct{}) }
func CheckLiveWorkerCap(members map[string]*Member, cap, n int) error {
	if cap <= 0 {
		return nil
	}
	for _, m := range members {
		if !m.Coordinator && (m.Status == "" || m.Status == "RUNNING") {
			n++
		}
	}
	if n > cap {
		return errors.New("live worker cap exceeded")
	}
	return nil
}

type Delegate func(context.Context, string, string, string, Definition) (string, error)

func (r *Runtime) spawn(ctx context.Context, a Args, swarm bool) (Result, error) {
	if e := CheckDepth(r.Depth, r.MaxDepth); e != nil {
		return Result{}, e
	}
	if r.Delegate == nil {
		return Result{}, errors.New("no agent runner")
	}
	if a.Workspace == "" {
		a.Workspace = "inherit"
	}
	if a.Workspace == "inherit" && r.WorkspaceMode != "" {
		a.Workspace = r.WorkspaceMode
	}
	if a.Workspace != "inherit" && a.Workspace != "share" && a.Workspace != "branch" {
		return Result{}, errors.New("invalid workspace")
	}
	t := r.Team
	t.mu.Lock()
	if a.TypeName == "" && !swarm {
		a.TypeName = a.Type
	}
	if a.TypeName == "" && (a.Role == "research" || a.Role == "self") {
		a.TypeName = a.Role
	}
	d, ok := t.Definitions[a.TypeName]
	switch a.TypeName {
	case "research":
		d, ok = Definition{Name: "research", SystemPrompt: "Investigate with read-only tools. Return evidence with paths and relevant lines."}, true
	case "self":
		d, ok = Definition{Name: "self", EnableWriteTools: true, EnableSubagentTools: true, EnableMCPTools: true}, true
		if a.Fork == "" {
			a.Fork = r.ID
		}
	}
	if a.TypeName != "" && !ok {
		t.mu.Unlock()
		return Result{}, errors.New("unknown agent type")
	}
	if !ok {
		d = Definition{Name: a.Role, SystemPrompt: a.Role, EnableWriteTools: true, EnableSubagentTools: true, EnableMCPTools: true}
	}
	if r.Permissions != nil {
		d.EnableWriteTools = d.EnableWriteTools && r.Permissions.EnableWriteTools
		d.EnableSubagentTools = d.EnableSubagentTools && r.Permissions.EnableSubagentTools
		d.EnableMCPTools = d.EnableMCPTools && r.Permissions.EnableMCPTools
	}
	if a.Workspace == "branch" && !d.EnableWriteTools {
		t.mu.Unlock()
		return Result{}, errors.New("branch creation requires write permission")
	}
	n := 1
	if swarm {
		n = max(1, a.N, len(a.Tasks))
	}
	if e := CheckLiveWorkerCap(t.Members, t.LiveCap, n); e != nil {
		t.mu.Unlock()
		return Result{}, e
	}
	if e := ctx.Err(); e != nil {
		t.mu.Unlock()
		return Result{}, e
	}
	if t.CoordinatorID == "" {
		t.CoordinatorID = r.ID
	}
	if a.N < 0 || a.Name == "all" || a.Name == "coordinator" || strings.Contains(a.Name, "*") {
		t.mu.Unlock()
		return Result{}, errors.New("invalid swarm name or count")
	}
	var history []cascade.Step
	if a.Fork != "" {
		source := t.CoordinatorID
		if a.Fork == r.ID {
			source = r.ID
		} else if a.Fork != "coordinator" {
			m := t.find(a.Fork)
			if m == nil {
				t.mu.Unlock()
				return Result{}, errors.New("unknown fork source")
			}
			source = m.ID
		}
		var err error
		history, err = r.forkHistory(source)
		if err != nil {
			t.mu.Unlock()
			return Result{}, err
		}
	}
	var ids []string
	var batch []*Member
	for i := 0; i < n; i++ {
		id := cascade.ID()
		name := a.Name
		if name == "" {
			name = d.Name
		}
		if name == "" {
			name = "worker-" + id[:8]
		}
		if n > 1 {
			name = fmt.Sprintf("%s-%d", name, i+1)
		}
		if t.find(name) != nil {
			if a.Name != "" {
				t.mu.Unlock()
				return Result{}, errors.New("duplicate worker name")
			}
			name += "-" + id[:8]
		}
		model := a.Model
		if model == "" {
			model = r.Model
		}
		m := &Member{ID: id, Name: name, Model: model, parent: r.ID, dir: r.Roots[0], definition: d, delegate: r.Delegate}
		if a.Workspace == "branch" {
			m.dir = filepath.Join(r.State, "worktrees", id)
		}
		ids = append(ids, id)
		batch = append(batch, m)
	}
	if len(history) > 0 {
		for _, id := range ids {
			if err := r.Manager.Store.Replace(id, history); err != nil {
				t.mu.Unlock()
				return Result{}, err
			}
		}
	}
	var done <-chan struct{}
	for i, m := range batch {
		t.Members[m.ID] = m
		prompt := a.Prompt
		if prompt == "" {
			prompt = a.Brief
		}
		if i < len(a.Tasks) {
			prompt = strings.TrimSpace(prompt + "\n" + a.Tasks[i])
		}
		done = r.launch(ctx, m, prompt, a.Workspace == "branch")
	}
	t.signal()
	t.mu.Unlock()
	if swarm || a.Async {
		return text(encode(ids)), nil
	}
	select {
	case <-ctx.Done():
		return Result{}, ctx.Err()
	case <-done:
	}
	t.mu.Lock()
	m := *t.Members[ids[0]]
	t.mu.Unlock()
	if m.Status != "DONE" {
		return Result{}, fmt.Errorf("agent %s %s", m.Status, m.Output)
	}
	return r.limit(encode(m))
}
func (r *Runtime) agents(ctx context.Context, name string, a Args) (Result, error) {
	t := r.Team
	switch name {
	case "invoke_subagent":
		return r.spawn(ctx, a, false)
	case "swarm":
		if a.Action == "fork" {
			if a.Fork == "" {
				a.Fork = "coordinator"
			}
			a.Action = "add"
		}
		if a.Action == "add" || a.Action == "" || a.Action == "spawn" || a.Action == "create" || a.Action == "start" {
			return r.spawn(ctx, a, true)
		}
	case "swarm_wait":
		t.mu.Lock()
		if m := t.Members[r.ID]; m != nil {
			m.waiting = true
			t.signal()
			defer func() { t.mu.Lock(); m.waiting = false; t.signal(); t.mu.Unlock() }()
		}
		t.mu.Unlock()
		for {
			t.mu.Lock()
			live := false
			for id, m := range t.Members {
				if id != r.ID && (!m.waiting || t.CoordinatorID == r.ID) && m.Status == "RUNNING" && !m.Coordinator {
					live = true
				}
			}
			ch := t.changed
			t.mu.Unlock()
			if !live {
				break
			}
			select {
			case <-ctx.Done():
				return Result{}, ctx.Err()
			case <-ch:
			}
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch name {
	case "swarm":
		return r.manageSwarm(ctx, a)
	case "define_subagent":
		if strings.TrimSpace(a.Name) == "" || a.Name == "research" || a.Name == "self" {
			return Result{}, errors.New("missing or reserved agent name")
		}
		t.Definitions[a.Name] = a.Definition
		return text("defined " + a.Name), nil
	case "post_message", "send_message":
		if name == "send_message" && t.Members[a.To] == nil {
			return Result{}, errors.New("unknown recipient")
		}
		t.Board = append(t.Board, Post{r.ID, a.To, a.Channel, a.Message})
		t.signal()
		return text("posted"), nil
	case "read_board":
		var posts []Post
		for _, p := range t.Board {
			if (a.Channel == "" || a.Channel == p.Channel) && (p.To == "" || p.To == r.ID || p.From == r.ID) {
				posts = append(posts, p)
			}
		}
		return r.limit(encode(posts))
	}
	if a.Action == "kill" || a.Action == "cancel" {
		m := t.Members[a.AgentID]
		if m == nil || m.Coordinator {
			return Result{}, errors.New("unknown worker")
		}
		if m.Status == "RUNNING" {
			m.Status = "KILLED"
			m.cancel()
			r.Manager.CancelTree(m.ID)
			t.signal()
		}
	}
	if a.AgentID != "" {
		if t.Members[a.AgentID] == nil {
			return Result{}, errors.New("unknown worker")
		}
		return r.limit(encode(t.Members[a.AgentID]))
	}
	return r.limit(encode(t.Members))
}

// Only copy replayable history. Billing and child links belong to their original session.
func (r *Runtime) forkHistory(source string) ([]cascade.Step, error) {
	steps, err := r.Manager.Store.Load(source)
	if err != nil {
		return nil, err
	}
	var history []cascade.Step
	for _, st := range steps {
		switch st.Role {
		case "checkpoint":
			history = []cascade.Step{st}
		case "assistant", "tool", "timer", "user", "sensitive_read":
			history = append(history, st)
		}
	}
	// A fork requested from inside a tool call cannot replay that pending call.
	if n := len(history); n > 0 && history[n-1].Role == "assistant" {
		var blocks []provider.Block
		if err = json.Unmarshal(history[n-1].Content, &blocks); err != nil {
			return nil, err
		}
		for _, b := range blocks {
			if b.Type == "tool_use" {
				history = history[:n-1]
				break
			}
		}
	}
	return history, nil
}

func (t *Team) find(name string) *Member {
	if m := t.Members[name]; m != nil {
		return m
	}
	for _, m := range t.Members {
		if m.Name == name {
			return m
		}
	}
	return nil
}

// Caller holds the team lock. A restart reuses the workspace and conversation ID.
func (r *Runtime) launch(ctx context.Context, m *Member, prompt string, branch bool) <-chan struct{} {
	t := r.Team
	run, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	m.cancel, m.Status, m.Output = cancel, "RUNNING", ""
	end := r.Manager.Track(m.parent, false)
	root := r.Roots[0]
	go func() {
		defer end()
		defer cancel()
		defer close(done)
		var err error
		var out string
		if branch {
			err = isolateWorkspace(run, root, m.dir, "agy-"+m.ID)
		}
		if err == nil {
			out, err = m.delegate(run, m.ID, m.dir, prompt, m.definition)
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		if m.Status != "KILLED" {
			m.Status = "DONE"
			if err != nil {
				m.Status = "ERROR"
				out = err.Error()
			}
			m.Output = out
		}
		t.signal()
	}()
	return done
}

func (t *Team) ModelFor(id, fallback string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if m := t.Members[id]; m != nil && m.Model != "" {
		return m.Model
	}
	return fallback
}

type WorkerStatus struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Model string `json:"model"`
	State string `json:"state"`
}

func (t *Team) status(active bool) []WorkerStatus {
	rows := []WorkerStatus{}
	for _, m := range t.Members {
		if m.Coordinator || active && m.Status != "RUNNING" {
			continue
		}
		state := "stopped"
		switch m.Status {
		case "RUNNING":
			state = "working"
			if m.waiting {
				state = "waiting"
			}
		case "KILLED":
			state = "killed"
		}
		rows = append(rows, WorkerStatus{m.ID, m.Name, m.Model, state})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
	return rows
}

func (t *Team) Active() []WorkerStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status(true)
}

func (r *Runtime) manageSwarm(ctx context.Context, a Args) (Result, error) {
	t := r.Team
	switch a.Action {
	case "status", "list":
	case "title":
		if a.Title != "" {
			t.Title = a.Title
		} else if a.Name != "" {
			t.Title = a.Name
		}
		return text(t.Title), nil
	case "models":
		seen := map[string]bool{r.Model: true}
		for _, m := range t.Members {
			seen[m.Model] = true
		}
		models := []string{}
		for name := range seen {
			if name != "" {
				models = append(models, name)
			}
		}
		sort.Strings(models)
		return text(encode(models)), nil
	case "kill", "cancel", "model":
		target := a.Name
		if target == "" {
			target = a.AgentID
		}
		prefix, group := strings.CutSuffix(target, "*")
		var matches []*Member
		restart := 0
		for _, m := range t.Members {
			if m.Coordinator || m.Status == "KILLED" {
				continue
			}
			if target == "all" || target == m.Name || target == m.ID || group && strings.HasSuffix(prefix, "-") && strings.HasPrefix(m.Name, prefix) {
				matches = append(matches, m)
				if m.Status != "RUNNING" {
					if a.Action == "model" && m.delegate == nil {
						return Result{}, errors.New("worker cannot be resumed")
					}
					restart++
				}
			}
		}
		if len(matches) == 0 {
			return Result{}, errors.New("unknown live worker")
		}
		if a.Action == "model" {
			if strings.TrimSpace(a.Model) == "" {
				return Result{}, errors.New("missing model")
			}
			if err := CheckLiveWorkerCap(t.Members, t.LiveCap, restart); err != nil {
				return Result{}, err
			}
			for _, m := range matches {
				m.Model = a.Model
				if m.Status != "RUNNING" {
					r.launch(ctx, m, "Continue from your current history with the new model. Check for pending work and report status.", false)
				}
			}
		} else {
			for _, m := range matches {
				m.Status = "KILLED"
				if m.cancel != nil {
					m.cancel()
				}
				r.Manager.CancelTree(m.ID)
			}
		}
		t.signal()
	default:
		return Result{}, errors.New("unsupported swarm action")
	}
	return text(encode(t.status(false))), nil
}
