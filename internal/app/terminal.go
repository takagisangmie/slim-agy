package app

import (
	"agy/internal/cascade"
	"agy/internal/custom"
	"agy/internal/harness"
	"agy/internal/hooks"
	"agy/internal/plugins"
	"agy/internal/provider"
	"agy/internal/security"
	"agy/internal/tools"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"runtime"

	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
)

var reference = regexp.MustCompile(`(^|[ \t])@(?:"([^"\r\n]+)"|([^ \t\r\n]+))`)

func expandReferences(ctx context.Context, r *tools.Runtime, line string) (string, []provider.Block, error) {
	var images []provider.Block
	var err error
	out := reference.ReplaceAllStringFunc(line, func(token string) string {
		if err != nil {
			return token
		}
		match := reference.FindStringSubmatch(token)
		path := security.ExpandHome(first(match[2], match[3]))
		if id, ok := strings.CutPrefix(path, "conversation:"); ok && r.Manager != nil {
			rows, listErr := r.Manager.Store.Summaries(false)
			if listErr != nil {
				err = listErr
				return token
			}
			for _, row := range rows {
				if row.ID == id {
					return fmt.Sprintf("%s<conversation id=%q title=%q/>", match[1], id, security.Redact(row.Title))
				}
			}
			err = fmt.Errorf("unknown interactive conversation %q", id)
			return token
		}
		arg, _ := json.Marshal(map[string]string{"Path": path})
		var result tools.Result
		result, err = r.Execute(ctx, "read_file", arg)
		if err != nil {
			return token
		}
		if result.Image != nil {
			images = append(images, provider.Block{Type: "image", Source: result.Image})
		}
		return fmt.Sprintf("%s<file path=%q>\n%s\n</file>", match[1], path, security.Redact(result.Text))
	})
	return out, images, err
}

// Terminal commands enter through the same policy and runtime as model tools.
func (e *Engine) terminalTool(ctx context.Context, id, name string, a tools.Args) (tools.Result, error) {
	r := e.runtime(id)
	if _, err := e.restore(id, r); err != nil {
		return tools.Result{}, err
	}
	e.bindAgents(r)
	if e.Config.Network != nil || e.Sandbox {
		r.Proxy = &security.Proxy{Rules: e.Config.Network}
	}
	r.Ask = e.Ask
	plan := harness.PlanExecute{Planning: e.Mode == "plan"}
	r.Authorize = func(n string, arg tools.Args) error { return e.authorizeAction(&plan, n, arg, true) }
	b, err := json.Marshal(a)
	if err != nil {
		return tools.Result{}, err
	}
	return r.Execute(ctx, name, b)
}

// clip.exe can interpret unmarked UTF-8 as the active Windows code page.
// Mark the pipe as UTF-16LE explicitly, including when the console is redirected.
func windowsClipboardInput(text string) []byte {
	units := utf16.Encode([]rune(text))
	data := make([]byte, 2, 2+2*len(units))
	data[0], data[1] = 0xff, 0xfe
	for _, unit := range units {
		data = binary.LittleEndian.AppendUint16(data, unit)
	}
	return data
}

func copyToClipboard(text string) bool {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("clip.exe")
		cmd.Stdin = bytes.NewReader(windowsClipboardInput(text))
		return cmd.Run() == nil
	case "darwin":
		cmd = exec.Command("pbcopy")
	default:
		if _, err := exec.LookPath("xclip"); err == nil {
			cmd = exec.Command("xclip", "-selection", "clipboard")
		} else if _, err := exec.LookPath("wl-copy"); err == nil {
			cmd = exec.Command("wl-copy")
		}
	}
	if cmd == nil {
		return false
	}
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run() == nil
}

func (e *Engine) local(ctx context.Context, id *string, cmd, arg string, out io.Writer) (bool, error) {
	switch strings.ToLower(cmd) {
	case "/help":
		// Keep commands intact on an 80-column console.
		row := ""
		for _, name := range commands {
			if len(row)+len(name)+2 > 76 {
				fmt.Fprintln(out, row)
				row = ""
			}
			if row != "" {
				row += "  "
			}
			row += name
		}
		fmt.Fprintln(out, row)
		fmt.Fprintln(out, "Use @path for files, !command for local execution, //text to send /text. /plan toggles read-only mode. Ctrl+C cancels the current turn.")
	case "/projects":
		return true, e.listProjects(out)
	case "/status":
		return true, e.status(*id, out)
	case "/history", "/branches", "/export", "/last":
		return true, e.inspect(*id, strings.ToLower(cmd), arg, out)
	case "/rules":
		h, err := e.environment(e.runtime(*id))
		if err != nil {
			return true, err
		}
		if len(h.Rules) == 0 {
			fmt.Fprintln(out, "No rules loaded.")
		}
		for _, v := range h.Rules {
			fmt.Fprintln(out, security.Redact(v.Path))
		}
	case "/open":
		if arg == "" {
			return true, errors.New("usage: /open PATH")
		}
		path := security.ExpandHome(strings.Trim(arg, `"`))
		v, err := e.terminalTool(ctx, *id, "read_file", tools.Args{Path: path})
		if err != nil {
			return true, err
		}
		fmt.Fprintln(out, plain(security.Redact(v.Text)))
	case "/hooks":
		assets := plugins.LoadActiveAssets(e.profile(), e.Roots)
		merged := maps.Clone(e.Config.Hooks)
		if merged == nil {
			merged = map[string][]hooks.Handler{}
		}
		for ev, list := range assets.Hooks {
			merged[ev] = append(merged[ev], list...)
		}
		if !e.Admin.feature("hooks") {
			fmt.Fprintln(out, "Hooks disabled by admin policy.")
			return true, nil
		}
		if arg != "" {
			if err := e.saveHooks(arg); err != nil {
				return true, err
			}
			fmt.Fprintln(out, "Hooks saved.")
			return true, nil
		}
		if len(merged) == 0 {
			fmt.Fprintln(out, "No hooks configured.")
			return true, nil
		}
		var names []string
		for k := range merged {
			names = append(names, k)
		}
		slices.Sort(names)
		for _, ev := range names {
			fmt.Fprintf(out, "%s: %d handler(s)\n", ev, len(merged[ev]))
			for _, h := range assets.Hooks[ev] {
				fmt.Fprintln(out, "  plugin (read-only)", safeField(security.Redact(h.Command+h.Prompt)))
			}
		}
	case "/permissions":
		arg = strings.TrimSpace(arg)
		if arg != "" {
			kind, rule, _ := strings.Cut(arg, " ")
			rule = strings.TrimSpace(rule)
			var acc security.Access
			switch strings.ToLower(kind) {
			case "allow":
				acc = security.Allow
			case "ask":
				acc = security.Ask
			case "deny":
				acc = security.Deny
			default:
				return true, errors.New("usage: /permissions [allow|ask|deny GRANT]")
			}
			if rule == "" {
				return true, errors.New("usage: /permissions [allow|ask|deny GRANT]")
			}
			g, err := security.ParseGrant(acc, rule)
			if err != nil {
				return true, err
			}
			if err = security.ValidateGrant(g, security.Resource{}); err != nil {
				return true, err
			}
			e.Grants.AddGrants(g)
			fmt.Fprintf(out, "Added %s rule %s\n", kind, security.Redact(rule))
			return true, nil
		}
		if err := json.NewEncoder(out).Encode(struct {
			Mode         string
			Effective    []security.Grant
			CommandAllow []string
			CommandDeny  []string
		}{e.Mode, e.Grants.Effective, e.Grants.CommandAllow, e.Grants.CommandDeny}); err != nil {
			return true, err
		}
	case "/add-dir":
		dir := strings.TrimSpace(arg)
		if dir == "" {
			for _, root := range e.Roots {
				fmt.Fprintln(out, security.Redact(root))
			}
			return true, nil
		}
		next, err := workspaceRoots(e.Roots[0], append(slices.Clone(e.Roots[1:]), dir), out)
		if err != nil {
			return true, err
		}
		e.Roots = next
		e.runtime(*id).Roots = next
		e.invalidateEnvironmentCache()
		fmt.Fprintf(out, "Workspace roots (%d): %s\n", len(next), security.Redact(strings.Join(next, ", ")))
	case "/plugin", "/plugins":
		args := strings.Fields(arg)
		if strings.HasPrefix(arg, "install \"") {
			path, after, ok := strings.Cut(strings.TrimPrefix(arg, "install \""), "\"")
			if !ok {
				return true, errors.New("unclosed plugin path")
			}
			args = append([]string{"install", path}, strings.Fields(after)...)
		}
		return true, e.managePlugins(args, out)
	case "/memory":
		sub, rest, _ := strings.Cut(strings.TrimSpace(arg), " ")
		rest = strings.TrimSpace(rest)
		switch strings.ToLower(sub) {
		case "", "list":
			v, err := e.terminalTool(ctx, *id, "memory_search", tools.Args{Query: rest, Limit: 20})
			if err != nil {
				return true, err
			}
			fmt.Fprintln(out, plain(security.Redact(v.Text)))
		case "read":
			if rest == "" {
				return true, errors.New("usage: /memory read <path>")
			}
			v, err := e.terminalTool(ctx, *id, "memory_read", tools.Args{Path: rest})
			if err != nil {
				return true, err
			}
			fmt.Fprintln(out, plain(security.Redact(v.Text)))
		case "search":
			v, err := e.terminalTool(ctx, *id, "memory_search", tools.Args{Query: rest, Limit: 20})
			if err != nil {
				return true, err
			}
			fmt.Fprintln(out, plain(security.Redact(v.Text)))
		default:
			v, err := e.terminalTool(ctx, *id, "memory_read", tools.Args{Path: strings.TrimSpace(arg)})
			if err != nil {
				return true, err
			}
			fmt.Fprintln(out, plain(security.Redact(v.Text)))
		}
	case "/tasks":
		v, err := e.terminalTool(ctx, *id, "manage_task", tools.Args{Action: "list"})
		if err != nil {
			return true, err
		}
		fmt.Fprintln(out, plain(security.Redact(v.Text)))
		if active := e.runtime(*id).Team.Active(); len(active) > 0 {
			_ = json.NewEncoder(out).Encode(active)
		}
	case "/rename", "/title":
		title := strings.TrimSpace(arg)
		if cmd == "/title" && first(e.Config.TitleLine.Command, e.Config.TerminalTitle.Command) != "" && (title == "off" || title == "on") {
			e.titlePaused = title == "off"
			fmt.Fprintln(out, "Title script", title)
			return true, nil
		}
		if title == "" {
			cur := e.sessionTitle(*id)
			if cur == "" {
				cur = "(untitled)"
			}
			fmt.Fprintln(out, security.Redact(cur))
			return true, nil
		}
		if strings.EqualFold(title, "off") {
			title = ""
		}
		if err := e.Manager.Store.Append(*id, "title", title); err != nil {
			return true, err
		}
		e.runtime(*id).Team.Title = title
		if title == "" {
			fmt.Fprintln(out, "Custom title disabled.")
		} else {
			fmt.Fprintln(out, "Renamed session:", security.Redact(title))
		}
	case "/thinking":
		val := strings.ToLower(strings.TrimSpace(arg))
		switch val {
		case "":
		case "on":
			if e.Effort == "" || e.Effort == "none" {
				e.Effort = "medium"
			}
		case "off":
			e.Effort = "none"
		case "none", "low", "medium", "high", "xhigh", "max":
			e.Effort = val
		default:
			return true, errors.New("usage: /thinking [on|off|none|low|medium|high|xhigh|max]")
		}
		if val != "" {
			if err := e.saveState(*id); err != nil {
				return true, err
			}
		}
		state := e.Effort
		if state == "" {
			state = "default"
		}
		fmt.Fprintln(out, "Thinking effort:", state)
	case "/copy":
		argTrim := strings.TrimSpace(arg)
		if strings.EqualFold(argTrim, "btw") {
			if e.LastBTW == "" {
				return true, errors.New("No /btw response to copy.")
			}
			copied := copyToClipboard(e.LastBTW)
			fmt.Fprintf(out, "Copied /btw response (%d bytes, clipboard=%v):\n%s\n", len(e.LastBTW), copied, plain(e.LastBTW))
			return true, nil
		}
		nth := 1
		if argTrim != "" {
			n, err := strconv.Atoi(argTrim)
			if err != nil || n < 1 {
				return true, errors.New("usage: /copy [1..N | btw]")
			}
			nth = n
		}
		txt, err := e.lastAssistantResponse(*id, nth)
		if err != nil {
			return true, err
		}
		copied := copyToClipboard(txt)
		fmt.Fprintf(out, "Copied response #%d (%d bytes, clipboard=%v):\n%s\n", nth, len(txt), copied, plain(txt))
	case "/goal":
		sub := strings.ToLower(strings.TrimSpace(arg))
		switch sub {
		case "status":
			active, task := e.sessionGoal(*id)
			if active {
				fmt.Fprintln(out, "Goal active:", security.Redact(task))
			} else {
				fmt.Fprintln(out, "Goal inactive.")
			}
			return true, nil
		case "off", "cancel", "stop":
			if err := e.Manager.Store.Append(*id, "goal_state", map[string]any{"active": false, "status": "cancelled"}); err != nil {
				return true, err
			}
			fmt.Fprintln(out, "Goal cancelled.")
			return true, nil
		default:
			// Handled by prompt expansion as a model turn.
			return false, nil
		}
	case "/mcp":
		if !e.Admin.mcpEnabled() {
			return true, adminDenied("MCP")
		}
		if arg != "" {
			return true, e.browseMCP(ctx, *id, arg, out)
		}
		var names []string
		for k := range e.Config.Remote {
			if e.Admin.server(k) {
				names = append(names, k+" ["+e.runtime(*id).MCPStatus(k)+"]")
			}
		}
		slices.Sort(names)
		fmt.Fprintln(out, "MCP servers", security.Redact(strings.Join(names, ", ")))
	case "/artifacts":
		if arg != "" {
			v, err := e.terminalTool(ctx, *id, "read_artifact", tools.Args{Path: arg})
			if err != nil {
				return true, err
			}
			fmt.Fprintln(out, security.Redact(v.Text))
			return true, nil
		}
		if !e.Admin.tool("read_artifact") {
			return true, adminDenied("read_artifact")
		}
		list, err := e.runtime(*id).Artifacts()
		if err != nil {
			return true, err
		}
		fmt.Fprintf(out, "brain/%s/ scratch/\n", *id)
		for _, path := range list {
			fmt.Fprintln(out, security.Redact(path))
		}
	case "/steps":
		r := e.runtime(*id)
		if _, err := e.restore(*id, r); err != nil {
			return true, err
		}
		if len(r.Steps) == 0 {
			fmt.Fprintln(out, "No steps.")
		}
		data, _ := json.Marshal(r.Steps)
		textSteps(out)("steps", string(data))
	case "/mode":
		if arg != "" {
			if !slices.Contains([]string{"plan", "auto", "accept-edits"}, arg) {
				return true, errors.New("mode must be plan, auto or accept-edits")
			}
			e.Mode = arg
			e.planLocked = arg == "plan"
			if err := e.saveState(*id); err != nil {
				return true, err
			}
		}
		fmt.Fprintln(out, e.Mode)
	case "/cost", "/quota":
		u, err := e.sumUsage([]string{*id})
		if err != nil {
			return true, err
		}
		hit := float64(u.CacheRead) * 100 / float64(max(1, u.Input+u.CacheRead))
		fmt.Fprintf(out, "input=%d cache_read=%d output=%d cache_hit_rate=%.2f%%\n", u.Input, u.CacheRead, u.Output, hit)
	case "/fork":
		if arg != "" {
			return true, errors.New("use /fork to branch the current conversation")
		}
		source := *id
		child, err := e.Manager.ForkConversation(source)
		if err != nil {
			return true, err
		}
		if err = e.runtime(source).CopyArtifacts(e.runtime(child)); err != nil {
			return true, err
		}
		if err = e.Manager.Store.Append(child, "fork", object{"source": source}); err != nil {
			return true, err
		}
		if err = e.saveState(child); err != nil {
			return true, err
		}
		e.leaveSession(source)
		*id = child
		fmt.Fprintln(out, "Forked session", child)
	case "/resume":
		if arg == "" {
			if err := e.agentView(out, ""); err != nil {
				return true, err
			}
			fmt.Fprintln(out, "Use /resume ID or /resume --last.")
			return true, nil
		}
		ids, err := e.Manager.Store.List()
		if err != nil {
			return true, err
		}
		if arg == "--last" && len(ids) > 0 {
			arg = ids[0]
		}
		if !slices.Contains(ids, arg) {
			return true, errors.New("unknown conversation")
		}
		steps, err := e.Manager.Store.Load(arg)
		if err != nil {
			return true, err
		}
		prevMode, prevModel, prevPlan := e.Mode, e.Model, e.planLocked
		if err = e.resumeState(arg, steps, out); err != nil {
			e.Mode, e.Model, e.planLocked = prevMode, prevModel, prevPlan
			return true, err
		}
		e.leaveSession(*id)
		*id = arg
	case "/clear", "/new":
		e.leaveSession(*id)
		*id = cascade.ID()
		fmt.Fprintln(out, "New session", *id)
	case "/rewind", "/undo":
		count := 1
		if arg != "" {
			n, err := strconv.Atoi(arg)
			if err != nil || n < 1 {
				return true, errors.New("usage: /rewind [positive turn count]")
			}
			count = n
		}
		if e.Mode == "plan" {
			return true, errors.New("plan mode is read-only")
		}
		r := e.runtime(*id)
		r.Authorize = func(n string, a tools.Args) error { return e.authorize(&harness.PlanExecute{}, n, a) }
		if err := r.Rewind(count); err != nil {
			return true, err
		}
		if err := e.saveState(*id); err != nil {
			return true, err
		}
		fmt.Fprintf(out, "Rewound %d turn(s).\n", count)
	default:
		return false, nil
	}
	return true, nil
}

func isReadOnlyPrintSlash(prompt string) bool {
	trimmed := strings.TrimSpace(prompt)
	if !strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "//") {
		return false
	}
	cmd, arg, _ := strings.Cut(trimmed, " ")
	switch strings.ToLower(cmd) {
	case "/hooks", "/model":
		return strings.TrimSpace(arg) == ""
	case "/help", "/changelog", "/config", "/settings", "/rules", "/skills", "/agents", "/projects", "/usage", "/quota", "/cost", "/context", "/status", "/history", "/branches", "/steps", "/tasks", "/last":
		return true
	case "/permissions", "/memory", "/plugin", "/plugins", "/artifact", "/artifacts":
		return true
	case "/swarm":
		sub, _, _ := strings.Cut(strings.TrimSpace(arg), " ")
		sub = strings.ToLower(sub)
		return sub == "" || sub == "status" || sub == "board" || sub == "list" || sub == "models"
	}
	return false
}

func (e *Engine) tryPrintSlash(ctx context.Context, id *string, prompt string, out io.Writer) (bool, error) {
	if e.DisableSlash || !isReadOnlyPrintSlash(prompt) {
		return false, nil
	}
	cmd, arg, _ := strings.Cut(strings.TrimSpace(prompt), " ")
	arg = strings.TrimSpace(arg)
	switch strings.ToLower(cmd) {
	case "/model":
		fmt.Fprintln(out, safeField(e.Model))
		return true, nil
	case "/changelog":
		fmt.Fprintln(out, versionLine())
		return true, nil
	case "/agents":
		return true, e.printAgents(*id, out)
	case "/skills":
		if !e.Admin.feature("skills") {
			return true, adminDenied("skills")
		}
		return true, json.NewEncoder(out).Encode(e.discoverAllSkills(*id))
	case "/config", "/settings":
		return true, e.configReport("", out)
	case "/usage", "/quota":
		return true, e.usage([]string{*id}, out)
	case "/diff":
		e.records(*id, "file_change", out)
		return true, nil
	case "/artifact":
		e.records(*id, "artifact", out)
		return true, nil
	case "/swarm":
		if !e.Admin.tool("swarm") {
			return true, adminDenied("swarm")
		}
		return true, e.swarmCommand(ctx, *id, arg, out)
	}
	return e.local(ctx, id, cmd, arg, out)
}

func (e *Engine) canExpandSlash(id, line string) bool {
	if e.DisableSlash {
		return false
	}
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "//") {
		return false
	}
	assets := plugins.LoadActiveAssets(e.profile(), e.Roots)
	_, ok := custom.ExpandPrompt(trimmed, custom.ExpandOptions{
		Skills:    e.discoverAllSkills(id),
		Workflows: custom.DiscoverWorkflows(e.Roots, assets.WorkflowDirs),
	})
	return ok
}

func (e *Engine) streamTurn(ctx context.Context, id, line string, out io.Writer) error {
	var current strings.Builder
	progress := textSteps(out)
	emit := func(kind, value string) {
		switch kind {
		case "text":
			fmt.Fprint(out, plain(value))
			current.WriteString(value)
		case "tool":
			if current.Len() > 0 {
				fmt.Fprintln(out)
				current.Reset()
			}
			fmt.Fprintln(out, paint(out, "1;36", "→ "+security.Redact(value)))
		case "tool_result":
			name, _, _ := strings.Cut(value, " ")
			fmt.Fprintln(out, paint(out, "32", "← "+security.Redact(name)))
		case "steps":
			progress(kind, value)
		}
	}
	answer, err := e.Run(ctx, id, line, emit)
	if current.Len() > 0 {
		fmt.Fprintln(out)
	}
	if err == nil && answer != "" && answer != current.String() {
		fmt.Fprintln(out, plain(answer))
	}
	return err
}

type terminal struct {
	io.Writer
	color bool
}

var escapes = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)?)?`)

// Remove terminal strings (OSC, DCS, PM, APC, SOS) before discarding C0/C1
// controls, otherwise their payload would survive as plausible report text.
var reportString = regexp.MustCompile(`(?:\x1b[\]PX^_]|[\x{90}\x{98}\x{9d}-\x{9f}])[^\x07\x1b\x{9c}]*(?:\x07|\x1b\\|\x{9c})?`)

func safeField(s string) string {
	s = reportString.ReplaceAllString(s, "")
	s = plain(strings.ReplaceAll(s, "\u009b", "\x1b["))
	return security.MaskSecrets(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			return -1
		}
		return r
	}, s))
}
func plain(s string) string { return escapes.ReplaceAllString(s, "") }
func (t terminal) Write(b []byte) (int, error) {
	if t.color {
		return t.Writer.Write(b)
	}
	_, err := io.WriteString(t.Writer, plain(string(b)))
	if err != nil {
		return 0, err
	}
	return len(b), nil
}
func colorAllowed(format string, tty bool) bool {
	_, disabled := os.LookupEnv("NO_COLOR")
	return tty && format == "text" && !disabled && os.Getenv("TERM") != "dumb"
}
func outputTerminal(out io.Writer, format string) (io.Writer, func()) {
	var enabled bool
	restore := func() {}
	if f, ok := out.(*os.File); ok && colorAllowed(format, true) {
		enabled, restore = enableANSI(f)
	}
	return terminal{out, enabled}, restore
}
func colored(out io.Writer) bool { t, ok := out.(terminal); return ok && t.color }
func paint(out io.Writer, style, s string) string {
	s = plain(s)
	if !colored(out) {
		return s
	}
	return "\x1b[" + style + "m" + s + "\x1b[0m"
}
func renderDiff(out io.Writer, s string) {
	for line := range strings.SplitSeq(strings.TrimSuffix(s, "\n"), "\n") {
		style := ""
		switch {
		case strings.HasPrefix(line, "@@"):
			style = "36"
		case strings.HasPrefix(line, "+"):
			style = "32"
		case strings.HasPrefix(line, "-"):
			style = "31"
		}
		if style != "" {
			line = paint(out, style, line)
		}
		fmt.Fprintln(out, line)
	}
}

// Interrupt belongs to this turn. The session and the next turn keep their
// own contexts, even when an in-flight model request or job is interrupted.
func (e *Engine) runTurn(ctx context.Context, id string, interrupt <-chan os.Signal, run func(context.Context) error) error {
	turn, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := make(chan struct{})
	stopped := make(chan struct{})
	input := e.input
	if input != nil {
		input.start(cancel)
	}
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-turn.Done():
				return
			case <-stop:
				return
			case <-interrupt:
				cancel()
				return
			case <-ticker.C:
				if input != nil && input.interrupted() {
					cancel()
					return
				}
			}
		}
	}()
	err := run(turn)
	close(stop)
	<-stopped
	if input != nil {
		input.finish()
	}
	if turn.Err() != nil {
		e.Manager.CancelTree(id)
		e.runtime(id).CloseMCP()
		return context.Canceled
	}
	return err
}
