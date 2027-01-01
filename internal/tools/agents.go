package tools

import (
	"agy/internal/cascade"
	"agy/internal/custom"
	"agy/internal/provider"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const DefaultDepth = 5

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
	Name, Description, SystemPrompt                               string
	EnableWriteTools, EnableSubagentTools, EnableMCPTools, Hidden bool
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
type Post struct {
	Seq      int      `json:"seq"`
	Time     string   `json:"time,omitempty"`
	From     string   `json:"from,omitempty"`
	To       string   `json:"to,omitempty"`
	Channel  string   `json:"channel,omitempty"`
	Mentions []string `json:"mentions,omitempty"`
	Message  string   `json:"message"`
}
type Team struct {
	Title, CoordinatorID string

	mu          sync.Mutex
	NextSeq     int
	Definitions map[string]Definition
	Members     map[string]*Member
	Board       []Post
	BoardFile   string
	changed     chan struct{}
	LiveCap     int
}

func NewTeam() *Team {
	defs := map[string]Definition{}
	for k, spec := range custom.BuiltinAgents() {
		defs[k] = Definition{
			Name:                spec.Name,
			Description:         spec.Description,
			SystemPrompt:        spec.SystemPrompt,
			EnableWriteTools:    spec.EnableWriteTools,
			EnableSubagentTools: spec.EnableSubagentTools,
			EnableMCPTools:      spec.EnableMCPTools,
			Hidden:              spec.Hidden,
		}
	}
	return &Team{Definitions: defs, Members: map[string]*Member{}, changed: make(chan struct{})}
}

var mentionPattern = regexp.MustCompile(`@([a-zA-Z0-9][a-zA-Z0-9._-]*)`)

func extractMentions(msg string) []string {
	matches := mentionPattern.FindAllStringSubmatch(msg, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, m := range matches {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

func (t *Team) appendPost(r *Runtime, p Post) {
	t.NextSeq++
	p.Seq = t.NextSeq
	if p.Time == "" {
		p.Time = time.Now().UTC().Format(time.RFC3339)
	}
	if p.Channel == "" && p.To == "" {
		p.Channel = "main"
	}
	p.Channel = strings.TrimPrefix(p.Channel, "#")
	if len(p.Mentions) == 0 {
		p.Mentions = extractMentions(p.Message)
	}
	t.Board = append(t.Board, p)
	if t.BoardFile == "" && r != nil && r.State != "" {
		coord := t.CoordinatorID
		if coord == "" {
			coord = r.ID
		}
		t.BoardFile = filepath.Join(r.State, "boards", coord+".jsonl")
	}
	if t.BoardFile != "" {
		if err := os.MkdirAll(filepath.Dir(t.BoardFile), 0700); err == nil {
			if b, err := json.Marshal(p); err == nil {
				if f, err := os.OpenFile(t.BoardFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600); err == nil {
					_, _ = f.Write(append(b, '\n'))
					_ = f.Close()
				}
			}
		}
	}
}

func (t *Team) matchesSelf(id string, p Post) bool {
	if p.To == id {
		return true
	}
	var selfName string
	if m := t.Members[id]; m != nil {
		selfName = m.Name
	}
	for _, mention := range p.Mentions {
		if mention == id || (selfName != "" && strings.EqualFold(mention, selfName)) {
			return true
		}
		if t.CoordinatorID == id && mention == "coordinator" {
			return true
		}
	}
	return false
}

// PublicAgentNames returns non-hidden defined agent names for /agents and CLI listing.
func (t *Team) PublicAgentNames() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var names []string
	for k, d := range t.Definitions {
		if !d.Hidden {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	return names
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
		waitBoard := a.Since > 0 || a.MentionsOnly
		t.mu.Unlock()
		for {
			t.mu.Lock()
			if waitBoard {
				for _, p := range t.Board {
					if p.Seq > a.Since && (!a.MentionsOnly || t.matchesSelf(r.ID, p)) && (p.To == "" || p.To == r.ID || p.From == r.ID) {
						t.mu.Unlock()
						goto waited
					}
				}
			}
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
	waited:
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
		if name == "send_message" && a.To == "@children" {
			sent := 0
			for _, m := range t.Members {
				if m.parent == r.ID && m.Status == "RUNNING" {
					t.appendPost(r, Post{From: r.ID, To: m.ID, Channel: a.Channel, Message: a.Message})
					sent++
				}
			}
			t.signal()
			return text(fmt.Sprintf("posted to %d active child(ren)", sent)), nil
		}
		if name == "send_message" && t.Members[a.To] == nil && a.To != t.CoordinatorID {
			return Result{}, errors.New("unknown recipient")
		}
		t.appendPost(r, Post{From: r.ID, To: a.To, Channel: a.Channel, Message: a.Message})
		seq := t.NextSeq
		t.signal()
		return text(fmt.Sprintf("posted #%d", seq)), nil
	case "read_board":
		reqChan := strings.TrimPrefix(a.Channel, "#")
		var posts []Post
		for _, p := range t.Board {
			if reqChan != "" && reqChan != p.Channel {
				continue
			}
			if a.Since > 0 && p.Seq <= a.Since {
				continue
			}
			if len(a.Seqs) > 0 && !slices.Contains(a.Seqs, p.Seq) {
				continue
			}
			if a.MentionsOnly && !t.matchesSelf(r.ID, p) {
				continue
			}
			if p.To == "" || p.To == r.ID || p.From == r.ID {
				posts = append(posts, p)
			}
		}
		if a.Limit > 0 && len(posts) > a.Limit {
			posts = posts[len(posts)-a.Limit:]
		}
		return r.limit(encode(posts))
	}
	switch a.Action {
	case "list":
		filtered := map[string]*Member{}
		for id, m := range t.Members {
			if m.parent == r.ID {
				filtered[id] = m
			}
		}
		return r.limit(encode(filtered))
	case "list_peers":
		parent := ""
		if self := t.Members[r.ID]; self != nil {
			parent = self.parent
		}
		filtered := map[string]*Member{}
		for id, m := range t.Members {
			if id != r.ID && parent != "" && m.parent == parent {
				filtered[id] = m
			}
		}
		return r.limit(encode(filtered))
	case "kill_all":
		for _, m := range t.Members {
			if !m.Coordinator && m.Status == "RUNNING" {
				m.Status = "KILLED"
				if m.cancel != nil {
					m.cancel()
				}
				r.Manager.CancelTree(m.ID)
			}
		}
		t.signal()
		return r.limit(encode(t.Members))
	case "kill", "cancel":
		targets := a.ConversationIds
		if len(targets) == 0 && a.AgentID != "" {
			targets = []string{a.AgentID}
		}
		if len(targets) == 0 {
			return Result{}, errors.New("missing agent or conversation ID")
		}
		for _, target := range targets {
			m := t.Members[target]
			if m == nil || m.Coordinator {
				return Result{}, errors.New("unknown worker")
			}
			if m.Status == "RUNNING" {
				m.Status = "KILLED"
				m.cancel()
				r.Manager.CancelTree(m.ID)
			}
		}
		t.signal()
		if len(targets) == 1 {
			return r.limit(encode(t.Members[targets[0]]))
		}
		return r.limit(encode(t.Members))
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
			var count int
			if branch {
				old, _ := r.Manager.Store.Load(m.ID)
				count = len(old)
			}
			out, err = m.delegate(run, m.ID, m.dir, prompt, m.definition)
			if err != nil && branch {
				if steps, e := r.Manager.Store.Load(m.ID); e == nil {
					launched := false
					for _, st := range steps[min(count, len(steps)):] {
						if st.Role == "user" {
							launched = true
							break
						}
					}
					if !launched {
						cleanupWorkspace(root, m.dir, "agy-"+m.ID)
					}
				}
			}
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
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Name != rows[j].Name {
			return rows[i].Name < rows[j].Name
		}
		return rows[i].ID < rows[j].ID
	})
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
