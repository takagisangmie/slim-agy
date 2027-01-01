package app

import (
	"agy/internal/acp"
	"agy/internal/cascade"
	"agy/internal/configfile"
	"agy/internal/custom"
	"agy/internal/harness"
	"agy/internal/hooks"
	"agy/internal/plugins"
	"agy/internal/provider"
	"agy/internal/security"
	"agy/internal/skills"
	"agy/internal/tools"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

type Settings struct {
	ShowHeadlessSessions                                                                            *bool
	TerminalTitle                                                                                   titleSetting
	TitleLine                                                                                       struct{ Type, Command string }
	ModelDisplayName, Effort                                                                        string
	Orchestrator                                                                                    struct{ Planner, Executor string }
	ExactApprovals                                                                                  []string
	StatusLine                                                                                      struct{ Type, Command string }
	MCPServers                                                                                      servers
	Python                                                                                          string
	Model, PlannerModel, PlannerEffort, SystemPrompt, Goal                                          string
	MaxGeneratorInvocations, MaxNestingDepth, LiveWorkerCap, Window, MaxTokenLimit, MaxOutputTokens int
	Hooks                                                                                           map[string][]hooks.Handler
	Permissions                                                                                     struct{ Allow, Ask, Deny, CommandDeny, CommandAllow []string }
	Remote                                                                                          map[string]string
	Network                                                                                         []security.Rule
}

func decodeSettings(b []byte, cfg *Settings) error {
	var fields map[string]json.RawMessage
	if err := configfile.Decode(b, &fields); err != nil {
		return err
	}
	if fields == nil {
		return errors.New("expected settings object")
	}
	normalized := map[string]json.RawMessage{}
	local := servers{}
	for k, v := range fields {
		key := strings.ReplaceAll(k, "_", "")
		if strings.EqualFold(key, "model") {
			if len(v) > 0 && v[0] == '{' {
				var model struct {
					ID          string
					DisplayName string `json:"display_name"`
					Label       string `json:"displayName"`
					Effort      string
				}
				if err := json.Unmarshal(v, &model); err != nil {
					return err
				}
				cfg.ModelDisplayName = first(model.DisplayName, model.Label)
				cfg.Model = first(model.ID, cfg.ModelDisplayName)
				if model.Effort != "" {
					cfg.Effort = model.Effort
				}
				continue
			}
			cfg.ModelDisplayName = ""
		}
		if strings.EqualFold(key, "permissions") {
			var grants map[string]json.RawMessage
			if err := json.Unmarshal(v, &grants); err != nil {
				return err
			}
			fixed := map[string]json.RawMessage{}
			for action, rules := range grants {
				fixed[strings.ReplaceAll(action, "_", "")] = rules
			}
			v, _ = json.Marshal(fixed)
		}
		if strings.EqualFold(key, "remote") {
			var list servers
			if err := json.Unmarshal(v, &list); err != nil {
				return err
			}
			d := map[string]string{}
			for k, c := range list {
				if c.Command != "" {
					local[k] = c
				} else {
					d[k] = c.URL
				}
			}
			v, _ = json.Marshal(d)
		}
		normalized[key] = v
	}
	raw, err := json.Marshal(normalized)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, cfg); err != nil {
		return err
	}
	if len(local) > 0 {
		if cfg.MCPServers == nil {
			cfg.MCPServers = servers{}
		}
		for k, v := range local {
			if _, exists := cfg.MCPServers[k]; !exists {
				cfg.MCPServers[k] = v
			}
		}
	}
	return nil
}

type Engine struct {
	warning       func(string)
	planLocked    bool
	headless      bool
	titlePaused   bool
	input         *turnInput
	pluginServers []string
	approvals     approvalStore
	Admin         adminSettings
	Options
	Auth           credentials
	Config         Settings
	Manager        *cascade.CascadeManager
	Client         provider.Client
	Roots          []string
	State, Profile string
	Grants         security.PermissionGrantStore
	Ask            func(string) (string, error)
	Log            func(string)
	LastBTW        string
	mu             sync.Mutex
	sessions       map[string]*tools.Runtime
	headers        map[string]environment
}

func (e *Engine) configureWindow() {
	window, format := e.Config.Window, e.Client.Format
	e.Client.Fit = func(r provider.Request) (provider.Request, error) { return harness.HardFit(r, window, format) }
}
func (e *Engine) setup() error {
	e.configureWindow()
	e.sessions = map[string]*tools.Runtime{}
	p := e.Config.Permissions
	for access, items := range [][]string{p.Deny, p.Ask, p.Allow} {
		for _, raw := range items {
			g, err := security.ParseGrant(security.Access(access), raw)
			if err != nil {
				return err
			}
			e.Grants.AddGrants(g)
		}
	}
	e.Grants.CommandDeny = p.CommandDeny
	e.Grants.CommandAllow = p.CommandAllow
	for _, name := range []string{"read_file", "list_directory", "search_files", "write_file", "edit_file", "memory_write", "memory_delete"} {
		e.Grants.DefaultGrants = append(e.Grants.DefaultGrants, security.Grant{Action: name, Target: "*", Access: security.Allow})
	}
	return nil
}
func (e *Engine) authorize(plan *harness.PlanExecute, name string, a tools.Args) error {
	return e.authorizeAction(plan, name, a, false)
}
func (e *Engine) authorizeAction(plan *harness.PlanExecute, name string, a tools.Args, direct bool) error {
	if !e.Admin.tool(name) {
		return adminDenied(name)
	}
	switch name {
	case "list_mcp_prompts", "get_mcp_prompt", "list_mcp_tools", "call_mcp_tool", "read_resource", "list_resources":
		if !e.Admin.server(a.Server) {
			return adminDenied("MCP server")
		}
	}
	if plan.Planning && !tools.PlanSafe(name) {
		return errors.New("plan mode is read-only")
	}
	res := security.Resource{Action: name, Target: a.Path}
	manual := false
	switch name {
	case "run_command", "run_workflow":
		res.Action = "command"
		res.Shell = tools.ShellPath()
		res.Target = a.CommandLine
		if name == "run_workflow" {
			res.Target = "python " + a.ScriptPath + " " + a.Script
			if len(a.Args) > 0 {
				raw, _ := json.Marshal(a.Args)
				res.Target += " " + string(raw)
			}
		}
		if e.Sandbox || e.Mode == "auto" {
			manual = true
			if e.Grants.Decide(res) == security.Deny {
				return errors.New("command denied")
			}
			res.Action = "unsandboxed"
		}
	case "invoke_subagent", "swarm":
		if a.Workspace != "branch" {
			return nil
		}
		if e.Sandbox || e.Mode == "auto" {
			return errors.New("branch creation requires repository metadata access")
		}
		res.Action = "write_file"
		res.Target = ".git/worktrees"
	case "read_artifact":
		res.Action = "read_file"
	case "write_artifact":
		res.Action = "write_file"
	case "grep_search":
		res.Action = "search_files"
	case "computer_sandbox_read":
		res.Action = "read_file"
	case "read_file", "write_file", "edit_file", "list_directory", "search_files", "memory_write", "memory_delete":
	case "list_mcp_prompts", "get_mcp_prompt", "list_mcp_tools", "call_mcp_tool", "desktop", "generate_image", "webview_browser", "read_resource", "list_resources", "search_web", "search_marketplace":
		res.Target = e.Config.Remote[name]
		if a.Server != "" {
			res.Target = e.Config.Remote[a.Server]
		}
		if a.URL != "" && security.InternalURL(a.URL) {
			return errors.New("internal URL denied")
		}
	case "read_url":
		res.Target = a.URL
	case "manage_task":
		if a.Action != "send_input" {
			return nil
		}
		res.Target = a.Input
	default:
		return nil
	}
	fallback := security.Ask
	if !manual && (e.Skip || direct && name == "run_command") {
		fallback = security.Allow
	}
	decision := e.Grants.DecideWithFallback(res, fallback)
	mcpGrant := ""
	if name == "call_mcp_tool" && a.Server != "" && a.Tool != "" {
		target := a.Server + "/" + a.Tool
		mcpGrant = "mcp(" + target + ")"
		// Combine both names. An explicit deny or ask on either wins.
		alias := security.Resource{Action: "mcp", Target: target}
		switch {
		case e.Grants.DecideWithFallback(res, security.Allow) != security.Allow:
			decision = min(decision, e.Grants.DecideWithFallback(alias, security.Allow))
		default:
			decision = e.Grants.DecideWithFallback(alias, decision)
		}
	}
	if strings.HasPrefix(res.Target, "stdio:") && a.Server != "" {
		cfg := e.Config.MCPServers[a.Server]
		if cfg.Command == "" {
			return errors.New("unknown MCP command")
		}
		line := strings.Join(append([]string{cfg.Command}, cfg.Args...), " ")
		decision = min(decision, e.Grants.DecideWithFallback(security.Resource{Action: "command", Target: line}, security.Allow))
		if e.Mode == "auto" || e.Sandbox {
			manual = true
			decision = min(decision, e.Grants.DecideWithFallback(security.Resource{Action: "unsandboxed", Target: line}, security.Allow))
		}
		res.Target += " " + cfg.Command + fmt.Sprintf(" (%d arguments)", len(cfg.Args))
	}
	if name == "grep_search" || name == "read_artifact" || name == "write_artifact" {
		decision = min(decision, e.Grants.DecideWithFallback(security.Resource{Action: name, Target: a.Path}, security.Allow))
	}
	if decision == security.Deny {
		return errors.New("policy denied " + name)
	}
	if !manual && decision == security.Allow {
		return nil
	}
	msg := fmt.Sprintf("Allow %s %s?", res.Action, security.Redact(res.Target))
	if manual {
		reason := "OS sandbox unavailable."
		if security.PSECAvailable() {
			reason = "PSEC exports detected but no isolated launch environment is active."
		}
		msg = reason + " Review unsandboxed execution. " + msg
	}
	persist := !manual && e.Mode != "plan" && (name == "run_command" && a.Cwd == "" && a.Input == "" || name == "read_file" || name == "write_file" || name == "edit_file")
	if persist && e.Grants.DecideWithFallback(res, security.Allow) == security.Allow && e.hasApproval(res) {
		return nil
	}
	if e.Ask == nil {
		if mcpGrant != "" {
			msg += " To allow this tool use " + mcpGrant
		}
		return errors.New("approval required. " + msg)
	}
	return e.reviewRequest(name, a, msg, manual, res, persist)
}
func (e *Engine) runtime(id string) *tools.Runtime {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.sessions[id]
	if r == nil {
		r = tools.New(e.Manager, id, e.State, e.Roots)
		r.Team.LiveCap = e.Config.LiveWorkerCap
		e.sessions[id] = r
	}
	return r
}
func (e *Engine) Run(ctx context.Context, id, prompt string, emit func(string, string)) (string, error) {
	if e.Auth.needsKey() {
		return "", errors.New(keySetupHint)
	}
	return e.turn(ctx, e.runtime(id), "", prompt, emit)
}
func (e *Engine) history(id string) ([]provider.Message, error) {
	return e.restore(id, nil)
}
func (e *Engine) restore(id string, r *tools.Runtime) ([]provider.Message, error) {
	steps, err := e.Manager.Store.Load(id)
	if err != nil {
		return nil, err
	}
	var messages []provider.Message
	for _, step := range steps {
		switch step.Role {
		case "sensitive_read":
			if r != nil {
				r.Sensitivity.ObserveSensitive()
			}
		case "tool_groups":
			if r != nil {
				if err = json.Unmarshal(step.Content, &r.ToolGroups); err != nil {
					return nil, err
				}
			}
		case "steps":
			if r != nil {
				if err = json.Unmarshal(step.Content, &r.Steps); err != nil {
					return nil, err
				}
			}
		case "checkpoint":
			var c harness.CortexStepCheckpoint
			if err = json.Unmarshal(step.Content, &c); err != nil {
				return nil, err
			}
			messages = []provider.Message{provider.User(c.Handoff())}
		case "timer", "user":
			var s string
			if err = json.Unmarshal(step.Content, &s); err != nil {
				return nil, err
			}
			messages = append(messages, provider.User(s))
		case "assistant", "tool":
			var b []provider.Block
			if err = json.Unmarshal(step.Content, &b); err != nil {
				return nil, err
			}
			role := step.Role
			if role == "tool" {
				role = "user"
			}
			messages = append(messages, provider.Message{Role: role, Content: b})
		}
	}
	return messages, nil
}
func outputConfig(effort string) map[string]string {
	if effort == "" || effort == "none" {
		return nil
	}
	return map[string]string{"effort": effort}
}
func (e *Engine) compact(ctx context.Context, id string, focus ...string) error {
	if e.Auth.needsKey() {
		return errors.New(keySetupHint)
	}
	steps, err := e.Manager.Store.Load(id)
	if err != nil {
		return err
	}
	for i := len(steps) - 1; i > 0; i-- {
		if steps[i].Role == "checkpoint" {
			steps = steps[i:]
			break
		}
	}
	c, err := harness.Checkpoint(steps, func(prompt string) (string, error) {
		if len(focus) > 0 && focus[0] != "" {
			prompt = "Prioritize this user-specified focus in the handoff: " + focus[0] + "\n" + prompt
		}
		req := provider.Request{SessionID: id, Model: e.Model, OutputConfig: outputConfig(e.Effort), MaxTokens: e.Config.MaxOutputTokens, Messages: []provider.Message{provider.User(prompt)}}
		v, err := e.Client.Generate(ctx, req, nil)
		if err == nil {
			err = e.Manager.Store.Append(id, "usage", v.Usage)
		}
		return v.Text(), err
	})
	if err != nil {
		return err
	}
	return e.Manager.Store.Append(id, "checkpoint", c)
}
func (e *Engine) applyPluginAssets(r *tools.Runtime) plugins.ActiveAssets {
	assets := plugins.LoadActiveAssets(e.profile(), e.Roots)
	for _, a := range assets.Agents {
		r.Team.Definitions[a.Name] = tools.Definition{
			Name:                a.Name,
			Description:         a.Description,
			SystemPrompt:        a.SystemPrompt,
			EnableWriteTools:    a.EnableWriteTools,
			EnableSubagentTools: a.EnableSubagentTools,
			EnableMCPTools:      a.EnableMCPTools,
			Hidden:              a.Hidden,
		}
	}
	return assets
}

func (e *Engine) discoverAllSkills(id string) []skills.Skill {
	var all []skills.Skill
	seen := map[string]bool{}
	for _, root := range e.Roots {
		for _, s := range skills.Discover(root) {
			if !seen[s.Name] {
				seen[s.Name] = true
				all = append(all, s)
			}
		}
	}
	for _, s := range plugins.LoadActiveAssets(e.profile(), e.Roots).Skills {
		if !seen[s.Name] {
			seen[s.Name] = true
			all = append(all, s)
		}
	}
	for _, s := range custom.BuiltinSkills() {
		if !seen[s.Name] {
			seen[s.Name] = true
			all = append(all, s)
		}
	}
	_ = id
	return all
}

func (e *Engine) sessionGoal(id string) (bool, string) {
	steps, err := e.Manager.Store.Load(id)
	if err != nil {
		return false, ""
	}
	active := false
	task := ""
	for _, st := range steps {
		switch st.Role {
		case "fork":
			// Forked sessions do not inherit active /goal state from source.
			active = false
			task = ""
		case "goal_state":
			var gs struct {
				Active bool   `json:"active"`
				Task   string `json:"task"`
			}
			if json.Unmarshal(st.Content, &gs) == nil {
				active = gs.Active
				task = gs.Task
			}
		}
	}
	return active, task
}

func (e *Engine) sessionTitle(id string) string {
	if e.Manager == nil || id == "" {
		return ""
	}
	steps, err := e.Manager.Store.Load(id)
	if err != nil {
		return ""
	}
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i].Role == "title" {
			var title string
			if json.Unmarshal(steps[i].Content, &title) == nil {
				return title
			}
		}
	}
	return ""
}

func (e *Engine) lastAssistantResponse(id string, nth int) (string, error) {
	if nth <= 0 {
		nth = 1
	}
	steps, err := e.Manager.Store.Load(id)
	if err != nil {
		return "", err
	}
	found := 0
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i].Role != "assistant" {
			continue
		}
		var answer provider.Response
		if json.Unmarshal(steps[i].Content, &answer.Content) != nil {
			continue
		}
		txt := strings.TrimSpace(answer.Text())
		if txt == "" {
			continue
		}
		found++
		if found == nth {
			return security.MaskSecrets(txt), nil
		}
	}
	return "", errors.New("no assistant response found")
}

func (e *Engine) btw(ctx context.Context, id, question string, out io.Writer) error {
	if e.Auth.needsKey() {
		return errors.New(keySetupHint)
	}
	question = strings.TrimSpace(question)
	if question == "" {
		return errors.New("Usage: /btw <question>")
	}
	ctx, release, err := e.Manager.AcquireExecution(ctx, id, "")
	if err != nil {
		return err
	}
	defer release()
	r := e.runtime(id)
	history, err := e.restore(id, nil)
	if err != nil {
		return err
	}
	env, err := e.environment(r)
	if err != nil {
		return err
	}
	sys, err := harness.Render("system", harness.Mixins{
		Skills: env.Skills, Catalog: env.Catalog, Root: env.Root, OS: env.OS, Shell: env.Shell, Branch: env.Branch,
		Overrides: strings.TrimSpace(e.Config.SystemPrompt + "\nAnswer the user's side question directly using current context. Do not mutate files or claim edits."),
		Rules:     env.Rules, NonInteractive: true, Effort: e.Effort,
	})
	if err != nil {
		return err
	}
	msgs := append(slices.Clone(history), provider.User(question))
	req := provider.Request{
		SessionID:    id,
		System:       sys,
		Model:        e.Model,
		MaxTokens:    e.Config.MaxOutputTokens,
		Messages:     msgs,
		OutputConfig: outputConfig(e.Effort),
	}
	res, err := e.Client.Generate(ctx, req, nil)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	ans := security.MaskSecrets(res.Text())
	e.LastBTW = ans
	fmt.Fprintf(out, "[btw] %s\n", plain(ans))
	return nil
}

func (e *Engine) turn(parent context.Context, r *tools.Runtime, parentID, prompt string, emit func(string, string)) (answer string, err error) {
	id := r.ID
	ctx, release, err := e.Manager.AcquireExecution(parent, id, parentID)
	if err != nil {
		return "", err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	defer func() {
		if ctx.Err() != nil {
			r.CancelTasks()
			r.CloseMCP()
		}
	}()
	cfg := e.Config
	execModel := harness.Model{ID: e.Model, Effort: e.Effort}
	planner := execModel
	if cfg.PlannerModel != "" {
		planner.ID = cfg.PlannerModel
	}
	if cfg.PlannerEffort != "" {
		planner.Effort = cfg.PlannerEffort
	}
	plan := harness.PlanExecute{Planner: planner, Executor: execModel, Planning: e.Mode == "plan" || planner != execModel}
	r.Handoff = func(name, v string) error {
		if name == "exit_plan_mode" && e.planLocked {
			return errors.New("plan mode is read-only until the user exits with /plan or --mode accept-edits")
		}
		next := plan
		if err := next.Transfer(name, v); err != nil {
			return err
		}
		if err := r.Record("handoff", next); err != nil {
			return err
		}
		if parentID == "" && !next.Dual() {
			mode := e.Mode
			if next.Planning {
				mode = "plan"
			} else if mode == "plan" {
				mode = "accept-edits"
			}
			if mode != e.Mode {
				if err := r.Record("session_state", sessionState{mode, e.Model}); err != nil {
					return err
				}
				e.Mode = mode
			}
		}
		plan = next
		return nil
	}
	r.Ask = e.Ask
	r.Emit = emit

	if cfg.Network != nil || e.Sandbox {
		r.Proxy = &security.Proxy{Rules: cfg.Network}
	}
	r.Python = cfg.Python
	if e.Mode == "auto" {
		r.Gate = security.NewSafetyGateHook(security.Auto)
	} else {
		r.Gate = nil
	}
	r.Authorize = func(name string, a tools.Args) error { return e.authorize(&plan, name, a) }
	e.bindAgents(r)
	assets := e.applyPluginAssets(r)
	env, err := e.environment(r)
	if err != nil {
		return "", err
	}
	goalActive, _ := e.sessionGoal(id)
	if parentID == "" && !e.DisableSlash {
		allSkills := e.discoverAllSkills(id)
		wfs := custom.DiscoverWorkflows(e.Roots, assets.WorkflowDirs)
		if exp, ok := custom.ExpandPrompt(prompt, custom.ExpandOptions{Skills: allSkills, Workflows: wfs}); ok {
			prompt = exp.Prompt
			if exp.GoalActive {
				goalActive = true
				_ = r.Record("goal_state", map[string]any{"active": true, "task": exp.GoalTask})
			}
		}
	}
	reg := r.Registry()
	mergedHooks := maps.Clone(cfg.Hooks)
	if e.Admin.feature("hooks") && len(assets.Hooks) > 0 {
		if mergedHooks == nil {
			mergedHooks = map[string][]hooks.Handler{}
		}
		for ev, list := range assets.Hooks {
			mergedHooks[ev] = append(mergedHooks[ev], list...)
		}
	}
	h := hooks.Hooks{Events: mergedHooks}
	h.Prompt = func(c context.Context, p, input string) (string, error) {
		v, err := e.Client.Generate(c, provider.Request{SessionID: id, Model: e.Model, OutputConfig: outputConfig(e.Effort), System: p, MaxTokens: cfg.MaxOutputTokens, Messages: []provider.Message{provider.User(input)}}, nil)
		if err == nil {
			err = e.Manager.Store.Append(id, "usage", v.Usage)
		}
		return v.Text(), err
	}
	h.Command = func(c context.Context, line, input string) (string, error) {
		if r.Permissions != nil && !r.Permissions.EnableWriteTools {
			return "", errors.New("command hooks unavailable for restricted agent")
		}
		raw, _ := json.Marshal(map[string]any{"CommandLine": line, "Input": input + "\n", "Sync": true})
		v, err := r.Execute(c, "run_command", raw)
		_, body, _ := strings.Cut(v.Text, "\n")
		return body, err
	}
	history, err := e.restore(id, r)
	if err != nil {
		return "", err
	}
	var images []provider.Block
	if parentID == "" && len(acp.Images(parent)) > 0 {
		images = acp.Images(parent)
	}
	if parentID == "" && strings.Contains(prompt, "@") {
		var refs []provider.Block
		prompt, refs, err = expandReferences(ctx, r, prompt)
		images = append(images, refs...)
		if err != nil {
			return "", err
		}
	}
	if e.AllTools {
		r.EnableAllGroups()
	}
	if len(history) == 0 && parentID == "" && e.Mode != "" {
		if err = e.saveState(id); err != nil {
			return "", err
		}
	}
	if len(history) == 0 {
		if err = h.Run(ctx, "SessionStart", id); err != nil {
			return "", err
		}
	}
	if err = h.Run(ctx, "UserPromptSubmit", prompt); err != nil {
		return "", err
	}
	defer func() {
		if stop := h.Run(ctx, "Stop", answer); err == nil && stop != nil {
			err = stop
		}
	}()
	w := cfg.Window
	if w <= 0 {
		w = harness.DefaultContextWindow
	}
	limit := harness.MaxTokenLimit(w, cfg.MaxOutputTokens, cfg.MaxTokenLimit)
	history = harness.CompactUnderPressure(history, w)
	if limit > 0 && len(history) > 0 && harness.EstimateTokens(history) >= limit {
		if err = e.compact(ctx, id); err == nil {
			history, err = e.history(id)
			if err != nil {
				return "", err
			}
		} else if provider.PermanentRequestError(err) {
			return "", err
		} else if ctx.Err() != nil {
			return "", ctx.Err()
		} else if e.Log != nil {
			e.Log("summary failed, using bounded history")
		}
	}
	if len(history) == 0 && parentID == "" && e.Ask != nil && e.sessionTitle(id) == "" {
		if title := localTitle(prompt); title != "" {
			if err = r.Record("title", title); err != nil {
				return "", err
			}
		}
	}
	if parentID == "" {
		steps, err := e.Manager.Store.Load(id)
		if err != nil {
			return "", err
		}
		// A mere load, /usage or a rejected prompt never promotes a conversation.
		fresh := !slices.ContainsFunc(steps, func(st cascade.Step) bool {
			return st.Role == "user" || st.Role == "checkpoint" || st.Role == "headless"
		})
		if fresh && e.headless || !e.headless && cascade.Headless(steps) {
			if err = r.Record("headless", e.headless); err != nil {
				return "", err
			}
		}
	}
	if err = r.Record("user", prompt); err != nil {
		return "", err
	}
	msg := provider.User(prompt)
	msg.Content = append(msg.Content, images...)
	history = append(history, msg)
	overrides := cfg.SystemPrompt
	if e.Agent != "" {
		if def, ok := r.Team.Definitions[e.Agent]; ok {
			if def.SystemPrompt != "" {
				overrides = strings.TrimSpace(def.SystemPrompt + "\n" + overrides)
			}
			if r.Permissions == nil {
				d := def
				r.Permissions = &d
				reg = r.Registry()
			}
		} else {
			overrides = strings.TrimSpace("Agent profile: " + e.Agent + "\n" + overrides)
		}
	}
	if r.Permissions != nil && e.Agent == "" {
		overrides += "\n" + r.Permissions.SystemPrompt
	}
	rules := env.Rules
	machine := harness.Machine{Tools: reg, Save: r.Record, Hooks: h, Goal: harness.NewGoalStopHook(cfg.Goal), GoalLoop: goalActive, Limit: harness.NewMaxGeneratorInvocationsHook()}
	var lastCompactLen int
	machine.Compact = func(c context.Context, msgs []provider.Message) ([]provider.Message, error) {
		msgs = harness.CompactUnderPressure(msgs, w)
		if limit > 0 && len(msgs) > 3 && harness.EstimateTokens(msgs) >= limit && len(msgs) > lastCompactLen+2 {
			if cerr := e.compact(c, id); cerr == nil {
				if next, herr := e.history(id); herr == nil && len(next) > 0 {
					lastCompactLen = len(next)
					return next, nil
				}
			} else if provider.PermanentRequestError(cerr) || c.Err() != nil {
				return msgs, cerr
			}
		}
		return msgs, nil
	}
	if cfg.MaxGeneratorInvocations > 0 {
		machine.Limit = harness.NewMaxGeneratorInvocationsHook(cfg.MaxGeneratorInvocations)
	}
	machine.Emit = func(event harness.Event) {
		if e.Log != nil {
			detail := event.Text
			if event.Status == harness.RUNNING {
				detail = ""
			}
			e.Log(string(event.Status) + " " + event.Name + " " + detail)
		}
		if emit != nil && event.Name != "" {
			if status := map[harness.CortexStepStatus]string{harness.RUNNING: "in_progress", harness.DONE: "completed", harness.ERROR: "failed"}[event.Status]; status != "" && acp.Tool(parent, event.ID, event.Name, status, event.Text) {
				return
			}
			if event.Status == harness.RUNNING {
				emit("tool", event.Name)
			} else if event.Status == harness.ERROR || event.Status == harness.DONE {
				emit("tool_result", event.Name+" "+event.Text)
			}
		}
	}
	machine.Generate = func(c context.Context, msgs []provider.Message) (provider.Response, error) {
		model := plan.Current()
		if parentID != "" {
			model.ID = r.Team.ModelFor(id, model.ID)
		}
		sys, err := harness.Render("system", harness.Mixins{Skills: env.Skills, Catalog: env.Catalog, Root: env.Root, OS: env.OS, Shell: env.Shell, Branch: env.Branch, Overrides: overrides, Rules: rules, NonInteractive: e.Ask == nil, Planning: plan.Planning, Dual: plan.Dual(), Handoff: plan.Handoff, Effort: model.Effort, Schema: e.Schema, Auto: r.Gate != nil})
		if err != nil {
			return provider.Response{}, err
		}
		req := provider.Request{SessionID: id, System: sys, Model: model.ID, MaxTokens: cfg.MaxOutputTokens, Messages: msgs, Tools: r.Schemas(reg, plan.Planning)}
		req.OutputConfig = outputConfig(model.Effort)
		var delta func(string)
		if emit != nil {
			var flush func()
			delta, flush = security.StreamMask(func(s string) { emit("text", s) })
			defer flush()
		}
		res, err := e.Client.Generate(c, req, delta)
		if err == nil {
			acp.Usage(parent, res.Usage)
			err = r.Record("usage", res.Usage)
		}
		return res, err
	}
	answer, err = machine.Advance(ctx, history)
	if err == nil && machine.GoalResult != "" {
		_ = r.Record("goal_state", map[string]any{"active": false, "status": machine.GoalResult})
	}
	answer = security.MaskSecrets(answer)
	if err == nil && e.Schema != "" && parentID == "" {
		err = Validate(e.Schema, answer)
	}
	return answer, err
}
func DefaultClient() provider.Client {
	root, err := os.Getwd()
	if err != nil {
		return provider.Client{}
	}
	state, err := projectState(root)
	if err != nil {
		return provider.Client{}
	}
	c, _ := resolveAuth(Options{}, state, filepath.Join(root, ".agy-clone"))
	return c.client()
}

func (e *Engine) bindAgents(r *tools.Runtime) {
	id := r.ID
	opts, cfg, client := e.Options, e.Config, e.Client
	r.Model = opts.Model
	e.Admin.apply(r, cfg)
	r.Delegate = func(c context.Context, childID, dir, task string, d tools.Definition) (string, error) {
		child := tools.New(e.Manager, childID, r.State, []string{dir})
		defer child.CloseMCP()
		child.Team = r.Team
		if r.Sensitivity.Sensitive() {
			child.Sensitivity.ObserveSensitive()
		}
		child.Depth = r.Depth + 1
		child.Permissions = &d
		if dir != r.Roots[0] {
			child.WorkspaceMode = "branch"
		} else {
			child.WorkspaceMode = "share"
		}
		if err := r.Record("agent", map[string]string{"id": childID, "role": d.Name, "workspace": dir}); err != nil {
			return "", err
		}
		worker := &Engine{Admin: e.Admin, Options: opts, Config: cfg, Manager: e.Manager, Client: client, Roots: child.Roots, State: r.State, Profile: e.Profile, Log: e.Log}
		if e.Ask != nil {
			worker.Ask = func(prompt string) (string, error) {
				label := safeField(d.Name + " " + childID)
				return e.Ask("[subagent " + label + "] " + prompt)
			}
		}
		worker.Model = r.Team.ModelFor(childID, opts.Model)
		worker.Config.PlannerModel = ""
		if err := worker.setup(); err != nil {
			return "", err
		}
		return worker.turn(c, child, id, task, nil)
	}
}
