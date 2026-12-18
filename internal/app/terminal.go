package app

import (
	"agy/internal/cascade"
	"agy/internal/harness"
	"agy/internal/provider"
	"agy/internal/security"
	"agy/internal/tools"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"regexp"
	"slices"
	"strconv"
	"strings"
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
		path := first(match[2], match[3])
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

func (e *Engine) local(ctx context.Context, id *string, cmd, arg string, out io.Writer) (bool, error) {
	switch cmd {
	case "/help":
		fmt.Fprintln(out, strings.Join(commands, "  "))
		fmt.Fprintln(out, "Use @path for files, !command for local execution, //text to send /text. /plan toggles read-only mode. Ctrl+C cancels the current turn.")
	case "/status":
		return true, e.status(*id, out)
	case "/history", "/branches", "/export", "/last":
		return true, e.inspect(*id, cmd, arg, out)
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
	case "/cost":
		u, err := e.sumUsage([]string{*id})
		if err != nil {
			return true, err
		}
		hit := float64(u.CacheRead) * 100 / float64(max(1, u.Input+u.CacheRead))
		fmt.Fprintf(out, "input=%d cache_read=%d output=%d cache_hit_rate=%.2f%%\n", u.Input, u.CacheRead, u.Output, hit)
	case "/clear":
		e.approvals.reset()
		e.Manager.CancelTree(*id)
		e.runtime(*id).CloseMCP()
		*id = cascade.ID()
		fmt.Fprintln(out, "New session", *id)
	case "/rewind":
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
	go func() {
		select {
		case <-turn.Done():
		case <-interrupt:
			cancel()
		}
	}()
	err := run(turn)
	if turn.Err() != nil {
		e.Manager.CancelTree(id)
		e.runtime(id).CloseMCP()
		return context.Canceled
	}
	return err
}
