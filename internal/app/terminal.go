package app

import (
	"agy/internal/cascade"
	"agy/internal/harness"
	"agy/internal/security"
	"agy/internal/tools"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var reference = regexp.MustCompile(`(^|[ \t])@(?:"([^"\r\n]+)"|([^ \t\r\n]+))`)

func expandReferences(ctx context.Context, r *tools.Runtime, line string) (string, error) {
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
		return fmt.Sprintf("%s<file path=%q>\n%s\n</file>", match[1], path, security.Redact(result.Text))
	})
	return out, err
}

// Terminal commands enter through the same policy and runtime as model tools.
func (e *Engine) terminalTool(ctx context.Context, id, name string, a tools.Args) (tools.Result, error) {
	r := e.runtime(id)
	if _, err := e.restore(id, r); err != nil {
		return tools.Result{}, err
	}
	e.bindAgents(r)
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
		var names []string
		for k := range e.Config.Remote {
			if e.Admin.server(k) {
				names = append(names, k)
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
		e.Manager.CancelTree(*id)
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
			fmt.Fprint(out, value)
			current.WriteString(value)
		case "tool":
			if current.Len() > 0 {
				fmt.Fprintln(out)
				current.Reset()
			}
			fmt.Fprintln(out, "→", security.Redact(value))
		case "tool_result":
			name, _, _ := strings.Cut(value, " ")
			fmt.Fprintln(out, "←", security.Redact(name))
		case "steps":
			progress(kind, value)
		}
	}
	answer, err := e.Run(ctx, id, line, emit)
	if current.Len() > 0 {
		fmt.Fprintln(out)
	}
	if err == nil && answer != "" && answer != current.String() {
		fmt.Fprintln(out, answer)
	}
	return err
}
