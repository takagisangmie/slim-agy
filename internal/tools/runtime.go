package tools

import (
	"agy/internal/cascade"
	"agy/internal/mcp"
	"agy/internal/provider"
	"agy/internal/security"
	"agy/internal/security/sensitivity"
	"agy/internal/skills"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
)

type Args struct {
	SpreadsheetOptions              SheetOptions
	IncludeLineNumbers              bool
	Includes, Excludes              []string
	Context, ContextLines, MaxDepth int
	OutputMode, Pattern             string
	Group                           string
	Groups                          []string
	Model, Fork, Title              string
	Steps                           []Step
	Questions                       []Question
	Definition
	Path, Content, Target, Replacement                                                          string
	DirectoryPath, SearchDirectory                                                              string
	Paths                                                                                       []string
	Overwrite, Append, AllowMultiple                                                            bool
	CaseInsensitive, IsRegex                                                                    bool
	Edits                                                                                       []Hunk
	ArtifactMetadata                                                                            *ArtifactMetadata
	StartLine, EndLine, ByteOffset, Offset                                                      int
	Scope, Query, Type                                                                          string
	Queries                                                                                     []string
	Limit, Count                                                                                int
	CommandLine, Cwd, Action, TaskID, Input, Script, ScriptPath                                 string
	Args                                                                                        []string
	IsDaemon, Sync, ExactTiming                                                                 bool
	NotificationTimeoutSeconds, MaxTimeoutMs, WaitMsBeforeAsync, DurationSeconds, MaxIterations int
	CronExpression, Prompt, TimerCondition                                                      string
	TypeName, Workspace, Role, Brief, Message, To, Recipient                                    string
	AgentID, Channel, Focus, Grant                                                              string
	ConversationIds, Tasks                                                                      []string
	N, Since, Seq                                                                               int
	Seqs                                                                                        []int
	Async, MentionsOnly                                                                         bool
	Reversible                                                                                  *bool
	Reason, Plan, Question, Summary, Server, ServerName, URI, Tool                              string
	ToolName, URL, Domain, SearchType, CountryCode, Kind                                        string
	Arguments                                                                                   map[string]any
}

func Decode(input json.RawMessage) (Args, error) {
	var m map[string]json.RawMessage
	var a Args
	if e := json.Unmarshal(input, &m); e != nil || m == nil {
		return a, errors.New("expected tool input object")
	}
	clean := map[string]json.RawMessage{}
	for k, v := range m {
		clean[strings.ReplaceAll(k, "_", "")] = v
	}
	b, e := json.Marshal(clean)
	if e == nil {
		e = json.Unmarshal(b, &a)
	}
	if e == nil {
		if a.Server == "" {
			a.Server = a.ServerName
		}
		if a.Tool == "" {
			a.Tool = a.ToolName
		}
		if a.To == "" {
			a.To = a.Recipient
		}
		if a.Content == "" {
			a.Content = a.Focus
		}
		if a.Content == "" && (a.Reversible != nil || a.Reason != "") {
			if a.Reversible != nil {
				a.Content = "reversible=" + strconv.FormatBool(*a.Reversible)
			}
			if a.Reason != "" {
				if a.Content != "" {
					a.Content += ": "
				}
				a.Content += a.Reason
			}
		}
		if a.ByteOffset == 0 && a.Offset > 0 {
			a.ByteOffset = a.Offset
		}
		if a.Path == "" {
			if a.DirectoryPath != "" {
				a.Path = a.DirectoryPath
			} else if a.SearchDirectory != "" {
				a.Path = a.SearchDirectory
			} else if len(a.Paths) > 0 {
				a.Path = a.Paths[0]
			}
		}
		if a.Question == "" {
			a.Question = a.Grant
		}
		if a.Query == "" && len(a.Queries) > 0 {
			a.Query = a.Queries[0]
		}
	}
	return a, e
}

type Runtime struct {
	Sensitivity              security.Tracker
	ToolGroups               []string
	Enabled                  func(string) bool
	Model                    string
	stepsMu                  sync.Mutex
	Steps                    []Step
	Emit                     func(string, string)
	Skills                   []skills.Skill
	ID, State, WorkspaceMode string
	Python                   string
	Roots                    []string
	Manager                  *cascade.CascadeManager
	Tasks                    *Tasks
	Team                     *Team
	Depth, MaxDepth          int
	Permissions              *Definition
	Gate                     *security.Tracker
	Authorize                func(string, Args) error
	Record                   func(string, any) error
	Delegate                 Delegate
	Handoff                  func(string, string) error
	Ask                      func(string) (string, error)
	Remote                   map[string]string
	// An optional subset of Remote used only by MCP calls and server listings.
	MCPServers   map[string]string
	LocalServers map[string]mcp.Config
	clients      clients
	Proxy        *security.Proxy
}

func New(m *cascade.CascadeManager, id, state string, roots []string) *Runtime {
	return &Runtime{Manager: m, ID: id, State: state, Roots: roots, Tasks: &Tasks{}, Team: NewTeam(), Record: func(role string, v any) error { return m.Store.Append(id, role, v) }}
}

type Tool interface {
	Name() string
	Execute(context.Context, json.RawMessage) (Result, error)
}
type ConcurrencyDeclarer interface{ CanRunConcurrently() bool }
type tool struct {
	name string
	r    *Runtime
}

func (t tool) Name() string { return t.name }
func (t tool) Execute(ctx context.Context, v json.RawMessage) (Result, error) {
	return t.r.Execute(ctx, t.name, v)
}

type concurrent struct{ tool }

func (concurrent) CanRunConcurrently() bool { return true }

type mcpToolWrapper struct{ Tool }

func (w mcpToolWrapper) CanRunConcurrently() bool { return Concurrent(w.Tool) }
func Wrap(t Tool) Tool                            { return mcpToolWrapper{t} }
func Concurrent(t Tool) bool                      { d, ok := t.(ConcurrencyDeclarer); return ok && d.CanRunConcurrently() }

type Registry map[string]Tool

func (r *Runtime) Registry() Registry {
	reg := Registry{}
	for name := range specs {
		if r.Enabled != nil && !r.Enabled(name) {
			continue
		}
		if r.Permissions != nil && !r.Permissions.Allows(name) {
			continue
		}
		v := tool{name, r}
		switch name {
		case "read_file", "run_command", "search_web", "list_resources", "read_resource", "search_marketplace", "update_focus", "update_steps":
			reg[name] = concurrent{v}
		default:
			reg[name] = v
		}
	}
	return reg
}
func sorted(reg Registry) []string {
	var list []string
	for k := range reg {
		list = append(list, k)
	}
	sort.Strings(list)
	return list
}

var specs = map[string]string{
	"load_tools":            "groups!:a|Enable groups for this session: search, artifacts, plan, subagent (branch workspaces), swarm, mcp, web, ask_question, memory, remote, extras (schedule, transcript, review), all.",
	"read_file":             "Path! StartLine:i EndLine:i ByteOffset:i IncludeLineNumbers:b SpreadsheetOptions:o|Read text, images, Office or OpenDocument. XLSX accepts Sheet and Range (A1:C20).",
	"write_file":            "Path! Content! Overwrite:b Append:b ArtifactMetadata:o|Create a file. Select Overwrite or Append for existing files. Metadata supports Summary, UserFacing and RequestFeedback.",
	"edit_file":             "Path! Target Replacement AllowMultiple:b Edits:h ArtifactMetadata:o|Replace exact original text atomically. Use Edits for multiple disjoint changes.",
	"list_directory":        "Path!|List names in a directory.",
	"search_files":          "Query! Path includes:a excludes:a output_mode context:i|Literal search. Modes: content, files_only, count.",
	"grep_search":           "Query! Path includes:a excludes:a output_mode context:i|Regex search. Modes: content, files_only, count.",
	"write_artifact":        "Path! Content! ArtifactMetadata:o|Save a session document or scratch/name.",
	"read_artifact":         "Path! StartLine:i EndLine:i ByteOffset:i|Read a session artifact.",
	"search_transcript":     "Query!|Find text in this conversation.",
	"computer_sandbox_read": "Path!|Read a workspace file.",
	"run_command":           "CommandLine! Cwd WaitMsBeforeAsync:i MaxTimeoutMs:i NotificationTimeoutSeconds:i IsDaemon:b Sync:b|" + shellDescription + " A running TaskId can be checked with manage_task. Sync waits for exit.",
	"run_workflow":          "Script ScriptPath Args:a Cwd WaitMsBeforeAsync:i Sync:b|Run one Python script or script path.",
	"manage_task":           "Action! TaskId Input ByteOffset:i|Use list, status, log (byte offset), send_input or kill.",
	"schedule":              "DurationSeconds:i CronExpression Prompt! TimerCondition MaxIterations:i IsDaemon:b ExactTiming:b|Schedule a prompt by duration or five-field cron. Cancel early on TimerCondition ('never', 'any', sender ID, or file path).",
	"define_subagent":       "Name! Description SystemPrompt EnableWriteTools:b EnableSubagentTools:b EnableMCPTools:b|Register a restricted role.",
	"invoke_subagent":       "TypeName Role Prompt! Workspace Async:b|Use research for read-only work, self for a fork, or a custom TypeName. Workspace is inherit, share or branch.",
	"manage_subagents":      "Action! AgentID|List, inspect or kill workers.",
	"send_message":          "To! Message!|Send a message to a worker ID.",
	"swarm":                 "action name n:i brief tasks:a workspace agent_id model fork title|Use add, fork, status, models, title, model or kill. For add use inherit/share/branch workspace and optional fork from coordinator or worker name. Model targets a name, group-* or all.",
	"post_message":          "Channel Message!|Post to the team board (@worker mentions notify teammates).",
	"read_board":            "Channel Since:i Seqs:a MentionsOnly:b Limit:i|List board posts and incoming direct messages incrementally.",
	"swarm_wait":            "Since:i MentionsOnly:b|Wait until workers finish or matching board posts arrive.",
	"memory_read":           "path! scope|Read MEMORY.md, preferences.md or topics/lowercase-slug.md.",
	"memory_search":         "query! scope type limit:i|Search local project or global notes.",
	"memory_write":          "path! scope content!|Store safe notes.",
	"memory_delete":         "path! scope|Remove a note.",
	"enter_plan_mode":       "reason!|Ask planner to reconsider the approach.",
	"exit_plan_mode":        "plan!|Transfer the complete plan to execution.",
	"ask_question":          "questions!:q|Collect answers. Supply options, or an empty array for free text.",
	"ask_custom_permission": "Question!|Request explicit approval.",
	"finish":                "Summary!|Return the final answer.",
	"update_steps":          "steps!:s|Replace the complete session checklist with 1 to 12 steps.",
	"update_focus":          "Content!|Record current focus.",
	"submit_verdict":        "Content!|Record review decision.",
	"read_url":              "URL!|Read public HTTP(S) page text.",
	"list_mcp_prompts":      "Server!|List configured MCP prompts.",
	"get_mcp_prompt":        "Server! Name! Arguments:o|Get a prompt template with arguments.",
	"list_mcp_tools":        "Server!|List available MCP tools and input schemas.",
	"call_mcp_tool":         "Server! Tool! Arguments:o|Call a configured MCP tool.",
	"list_resources":        "Server!|List MCP resources.",
	"read_resource":         "Server! URI!|Read an MCP resource.",
	"list_plugin_accounts":  "|List registered connector names.",
	"search_web":            "query!|Query configured web search service.",
	"search_marketplace":    "query!|Query configured marketplace.",
	"desktop":               "Action! Arguments:o|Send action to configured desktop adapter.",
	"generate_image":        "Prompt!|Request image from configured rendering service.",
	"webview_browser":       "URL!|Open a URL through the browser adapter.",
}

func (reg Registry) Schemas(planning bool, remote map[string]string) []provider.Tool {
	return (&Runtime{ToolGroups: groupOrder, Remote: remote}).Schemas(reg, planning)
}
func (reg Registry) schemas(names []string, planning bool, remote map[string]string) []provider.Tool {
	var out []provider.Tool
	for _, n := range names {
		if reg[n] == nil || planning && !PlanSafe(n) {
			continue
		}
		switch n {
		case "desktop", "webview_browser", "search_web", "generate_image", "search_marketplace":
			if remote[n] == "" {
				continue
			}
		case "list_mcp_prompts", "get_mcp_prompt", "list_mcp_tools", "call_mcp_tool", "list_resources", "read_resource", "list_plugin_accounts":
			if len(remote) == 0 {
				continue
			}
		}
		fields, desc, _ := strings.Cut(specs[n], "|")
		props := map[string]any{}
		required := []string{}
		for _, f := range strings.Fields(fields) {
			key, kind, _ := strings.Cut(f, ":")
			if strings.HasSuffix(key, "!") {
				key = strings.TrimSuffix(key, "!")
				required = append(required, key)
			}
			typ := map[string]string{"": "string", "i": "integer", "b": "boolean", "o": "object", "h": "array", "a": "array"}[kind]
			p := map[string]any{"type": typ}
			if kind == "a" {
				p["items"] = map[string]string{"type": "string"}
			}
			if kind == "h" {
				p["items"] = map[string]any{"type": "object", "properties": map[string]any{"Target": map[string]string{"type": "string"}, "Replacement": map[string]string{"type": "string"}, "AllowMultiple": map[string]string{"type": "boolean"}}, "required": []string{"Target", "Replacement"}}
			}
			if kind == "q" || kind == "s" {
				p = interactionSchema(key)
			}
			props[key] = p
		}
		out = append(out, provider.Tool{Name: n, Description: desc, Schema: map[string]any{"type": "object", "properties": props, "required": required}})
	}
	return out
}
func PlanSafe(n string) bool {
	switch n {
	case "read_url", "list_mcp_prompts", "get_mcp_prompt", "list_mcp_tools", "grep_search", "read_artifact", "load_tools", "read_file", "search_files", "search_transcript", "list_directory", "memory_read", "memory_search", "ask_question", "update_steps", "update_focus", "exit_plan_mode", "finish", "search_web", "list_resources", "read_resource":
		return true
	}
	return false
}

type EditRequest struct{ Input json.RawMessage }

func (*EditRequest) Error() string { return "edit unavailable for this action" }

// Edited input re-enters decoding, authorization, taint and workspace checks.
func (r *Runtime) Execute(ctx context.Context, name string, v json.RawMessage) (Result, error) {
	for range 8 {
		result, err := r.execute(ctx, name, v)
		var edit *EditRequest
		if !errors.As(err, &edit) {
			return result, err
		}
		v = edit.Input
	}
	return Result{}, errors.New("too many approval edits")
}
func (r *Runtime) execute(ctx context.Context, name string, v json.RawMessage) (Result, error) {
	if e := ctx.Err(); e != nil {
		return Result{}, e
	}
	if r.Permissions != nil && !r.Permissions.Allows(name) {
		return Result{}, errors.New("agent capability denied")
	}
	if r.Enabled != nil && !r.Enabled(name) {
		return Result{}, errors.New("tool disabled by admin policy or agent depth limit")
	}
	a, e := Decode(v)
	if e != nil {
		return Result{}, e
	}
	switch name {
	case "read_file", "computer_sandbox_read", "write_file", "edit_file", "list_directory", "search_files", "grep_search":
		a.Path = security.ExpandHome(a.Path)
	}
	sensitive := (name == "read_file" || name == "computer_sandbox_read") && sensitivity.IsSensitive(a.Path)
	if sensitive && r.Record != nil {
		if err := r.Record("sensitive_access", map[string]string{"path": security.Redact(a.Path), "action": "read_attempt"}); err != nil {
			return Result{}, err
		}
	}
	if name == "edit_file" {
		if err := checkReplacements(v, a); err != nil {
			return Result{}, err
		}
	}
	if r.Authorize != nil {
		if e = r.Authorize(name, a); e != nil {
			return Result{}, e
		}
	}
	if e = r.Gate.Check(name, a.Path); e != nil {
		return Result{}, e
	}
	if err := r.Sensitivity.Check(name, a.Path); err != nil {
		if r.Ask == nil {
			return Result{}, err
		}
		answer, askErr := r.Ask("Sensitive file in this session. Allow " + name + "? [y/N] ")
		if askErr != nil || !(strings.EqualFold(answer, "y") || strings.EqualFold(answer, "yes")) {
			return Result{}, err
		}
	}
	if sensitive {
		path, err := security.Resolve(r.Roots, a.Path, false)
		if err != nil {
			return Result{}, err
		}
		st, err := os.Stat(path)
		if err != nil || !st.Mode().IsRegular() {
			return Result{}, errors.New("sensitive file unavailable")
		}
		r.Sensitivity.ObserveSensitive()
		if r.Record != nil {
			if err = r.Record("sensitive_read", map[string]string{"path": security.Redact(a.Path), "content": "<redacted>"}); err != nil {
				return Result{}, err
			}
		}
		return text("<redacted> sensitive file"), nil
	}
	switch name {
	case "read_url":
		return r.readURL(ctx, a.URL)
	case "load_tools":
		return r.loadTools(a)
	case "read_artifact", "write_artifact":
		return r.artifact(name, a)
	case "read_file", "write_file", "edit_file", "computer_sandbox_read", "list_directory":
		return r.file(name, a)
	case "search_files", "grep_search", "search_transcript":
		return r.search(ctx, name, a)
	case "memory_read", "memory_write", "memory_search", "memory_delete":
		return r.memory(name, a)
	case "run_command", "run_workflow":
		return r.command(ctx, a, name == "run_workflow")
	case "manage_task":
		return r.manage(a)
	case "schedule":
		return r.schedule(ctx, a)
	case "define_subagent", "invoke_subagent", "manage_subagents", "swarm", "send_message", "post_message", "read_board", "swarm_wait":
		return r.agents(ctx, name, a)
	case "enter_plan_mode", "exit_plan_mode":
		if r.Handoff == nil {
			return Result{}, errors.New("no planning session")
		}
		msg := a.Plan
		if name == "enter_plan_mode" {
			msg = a.Reason
		}
		if err := r.Handoff(name, msg); err != nil {
			return Result{}, err
		}
		if name == "enter_plan_mode" {
			return text("Entered read-only Plan mode. Editing, writing files and running commands are disabled. Investigate the reason below with read-only tools, revise the plan, then call exit_plan_mode with the complete plan when ready to execute.\n\nReason\n" + msg), nil
		}
		if r.Permissions != nil && !r.Permissions.EnableWriteTools {
			return text("Exited Plan mode. Execution is active, but this agent has no write or command permissions. Continue with the permitted steps now and report any blocked changes.\n\nPlan\n" + msg), nil
		}
		return text("Exited read-only Plan mode. Execution is active. The edit_file, write_file and run_command tools are now available subject to normal permissions. Start implementing the plan now by calling the next required tool. Verify the changes before giving your final answer.\n\nPlan\n" + msg), nil
	case "ask_question":
		return r.askQuestions(a.Questions)
	case "update_steps":
		return r.updateSteps(a.Steps)
	case "ask_custom_permission":
		if r.Ask == nil {
			return Result{}, errors.New("interactive review required")
		}
		s, e := r.Ask(a.Question)
		return text(s), e
	case "finish":
		return Result{Text: a.Summary, Finish: true}, nil
	case "update_focus", "submit_verdict":
		return text(a.Content), r.Record(name, a.Content)
	case "list_plugin_accounts":
		keys := []string{}
		for k := range r.mcpServers() {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return text(encode(keys)), nil
	default:
		return r.remote(ctx, name, a, v)
	}
}
func (r *Runtime) search(ctx context.Context, name string, a Args) (Result, error) {
	if a.Query == "" {
		a.Query = a.Pattern
	}
	if a.Query == "" {
		return Result{}, errors.New("missing query")
	}
	var hits []string
	if name == "search_transcript" {
		steps, e := r.Manager.Store.Load(r.ID)
		if e != nil {
			return Result{}, e
		}
		for _, st := range steps {
			if strings.Contains(string(st.Content), a.Query) {
				hits = append(hits, string(st.Content))
			}
		}
	} else {
		if a.Path == "" {
			a.Path = "."
		}
		p, e := security.Resolve(r.Roots, a.Path, false)
		if e != nil {
			return Result{}, e
		}
		if _, e := security.Resolve(r.Roots[:1], p, false); e != nil {
			r.Gate.ObserveExternal()
		}
		hits, e = r.searchFiles(ctx, p, a, name == "grep_search" || a.IsRegex)
		if e != nil {
			return Result{}, e
		}
	}
	return r.limit(security.Redact(strings.Join(hits, "\n")))
}
func (r *Runtime) mcpServers() map[string]string {
	if r.MCPServers != nil {
		return r.MCPServers
	}
	return r.Remote
}

func (r *Runtime) remote(ctx context.Context, name string, a Args, v json.RawMessage) (Result, error) {
	endpoint := r.Remote[name]
	body := string(v)
	if method := map[string]string{"list_mcp_prompts": "prompts/list", "get_mcp_prompt": "prompts/get", "list_mcp_tools": "tools/list", "list_resources": "resources/list", "read_resource": "resources/read", "call_mcp_tool": "tools/call"}[name]; method != "" {

		params := map[string]any{}
		if name == "call_mcp_tool" || name == "get_mcp_prompt" {
			params["name"] = a.Tool
			if name == "get_mcp_prompt" {
				params["name"] = a.Name
			}
			if a.Arguments == nil {
				a.Arguments = map[string]any{}
			}
			params["arguments"] = a.Arguments
		} else if name == "read_resource" {
			params["uri"] = a.URI
		}
		return r.callMCP(ctx, a.Server, method, params)
	}
	if endpoint == "" {
		return Result{}, errors.New("adapter not configured")
	}
	req, e := http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(body))
	if e != nil {
		return Result{}, errors.New("invalid adapter endpoint")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if r.Proxy != nil {
		if ok, why := r.Proxy.Evaluate(req); !ok {
			return Result{}, errors.New(why)
		}
	}
	r.Gate.ObserveExternal()
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, e := client.Do(req)
	if e != nil {
		return Result{}, errors.New("adapter request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return Result{}, fmt.Errorf("adapter returned %d", resp.StatusCode)
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if e != nil {
		return Result{}, e
	}
	return r.limit(string(b))
}
