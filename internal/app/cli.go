package app

import (
	"agy/internal/acp"
	"agy/internal/cascade"
	"agy/internal/harness"
	"agy/internal/provider"
	"agy/internal/security"
	"agy/internal/skills"
	"agy/internal/tools"
	"agy/internal/version"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Options struct {
	ModeSet, ModelSet                                                           bool
	AllTools                                                                    bool
	MaxTokens, Window                                                           int
	APIKey, BaseURL, Provider                                                   string
	Global                                                                      bool
	Print, Sandbox, Skip, Continue, Help, Version                               bool
	Input, Output, Schema, Mode, Effort, Model, Conversation, Settings, LogFile string
	Timeout                                                                     time.Duration
	Dirs                                                                        []string
}

func getJSON(s string) (string, error) {
	if json.Valid([]byte(s)) {
		return s, nil
	}
	b, e := os.ReadFile(s)
	if e != nil {
		return "", errors.New("expected JSON or readable file")
	}
	if !json.Valid(b) {
		return "", errors.New("invalid JSON file")
	}
	return string(b), nil
}
func parse(args []string, out io.Writer) (Options, []string, error) {
	var o Options
	fs := flag.NewFlagSet("slim-agy", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	for _, k := range []string{"p", "print", "prompt"} {
		fs.BoolVar(&o.Print, k, false, "print one result for a prompt or stdin")
	}
	fs.BoolVar(&o.AllTools, "all-tools", false, "advertise all available tools")
	fs.Func("context-window", "context window limit in tokens (AGY_CONTEXT_WINDOW, default 500000)", func(s string) error {
		n, err := strconv.Atoi(s)
		if err != nil || n <= 0 {
			return errors.New("expected a positive integer")
		}
		o.Window = n
		return nil
	})
	fs.Func("max-tokens", fmt.Sprintf("positive output token limit (AGY_MAX_TOKENS, default %d)", provider.DefaultMaxTokens), func(s string) error {
		n, err := strconv.Atoi(s)
		if err != nil || n <= 0 {
			return errors.New("expected a positive integer")
		}
		o.MaxTokens = n
		return nil
	})
	fs.BoolVar(&o.Help, "help", false, "show help")
	fs.BoolVar(&o.Version, "version", false, "show version")
	fs.StringVar(&o.Input, "input-format", "text", "text or stream-json")
	fs.StringVar(&o.Output, "output-format", "text", "text, json or stream-json")
	fs.StringVar(&o.Schema, "json-schema", "", "JSON schema or path")
	fs.DurationVar(&o.Timeout, "print-timeout", 0, "print deadline, 0s disables")
	fs.StringVar(&o.Mode, "mode", "accept-edits", "accept-edits, auto or plan")
	fs.BoolVar(&o.Sandbox, "sandbox", false, "require sandbox or explicit review")
	fs.BoolVar(&o.Skip, "dangerously-skip-permissions", false, "skip ordinary permission prompts")
	fs.StringVar(&o.Effort, "effort", "", "none, low, medium, high, xhigh or max")
	fs.StringVar(&o.Model, "model", "", "model ID")
	fs.StringVar(&o.APIKey, "api-key", "", "API credential")
	fs.StringVar(&o.BaseURL, "base-url", "", "API base URL")
	fs.StringVar(&o.Provider, "provider", "", "anthropic or openai")
	fs.BoolVar(&o.Global, "global", false, "use user auth file")
	fs.Func("add-dir", "allow an additional directory", func(s string) error { o.Dirs = append(o.Dirs, s); return nil })
	for _, k := range []string{"continue", "last", "c"} {
		fs.BoolVar(&o.Continue, k, false, "continue latest conversation")
	}
	for _, k := range []string{"conversation", "resume", "r"} {
		fs.StringVar(&o.Conversation, k, "", "resume a conversation ID")
	}
	fs.StringVar(&o.Settings, "settings", "", "JSON settings or path")
	fs.StringVar(&o.LogFile, "log-file", "", "write redacted diagnostics")
	fs.Usage = func() {
		fs.SetOutput(out)
		fmt.Fprintln(out, "slim-agy [options] [prompt]\nCommands  auth login|status|logout, skills, acp, sessions list, resume [--last|ID], fork [--last|ID], conversations list|compact, mcp add|list|remove, agents, models, usage, help")
		fs.PrintDefaults()
	}
	var flags, rest []string
	for i := 0; i < len(args); i++ {
		s := args[i]
		if len(rest) >= 4 && rest[0] == "mcp" && rest[1] == "add" {
			rest = append(rest, args[i:]...)
			break
		}
		if s == "--" {
			rest = append(rest, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(s, "-") || s == "-" {
			rest = append(rest, s)
			continue
		}
		key, value, eq := strings.Cut(strings.TrimLeft(s, "-"), "=")
		if (key == "dry-run" || key == "undo") && len(rest) > 0 && rest[0] == "conversations" {
			rest = append(rest, s)
			continue
		}
		if eq && slices.Contains([]string{"prompt", "p", "print"}, key) {
			flags = append(flags, "-p")
			rest = append(rest, value)
			continue
		}
		flags = append(flags, s)
		if f := fs.Lookup(key); f != nil && !eq {
			if _, b := f.Value.(interface{ IsBoolFlag() bool }); !b && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		}
	}
	if e := fs.Parse(flags); e != nil {
		security.RegisterSecret(o.APIKey)
		return o, nil, e
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "mode":
			o.ModeSet = true
		case "model":
			o.ModelSet = true
		}
	})
	if o.Help || !o.Print && len(rest) > 0 && rest[0] == "help" {
		o.Help = true
		fs.Usage()
		return o, nil, nil
	}
	if !slices.Contains([]string{"text", "stream-json"}, o.Input) || !slices.Contains([]string{"text", "json", "stream-json"}, o.Output) || o.Input == "stream-json" && o.Output != "stream-json" {
		return o, nil, errors.New("invalid input/output combination. stream-json input requires stream-json output")
	}
	if !slices.Contains([]string{"accept-edits", "auto", "plan"}, o.Mode) || !slices.Contains([]string{"", "none", "low", "medium", "high", "xhigh", "max"}, o.Effort) || o.Timeout < 0 {
		return o, nil, errors.New("invalid mode, effort or timeout")
	}
	return o, rest, nil
}

type emittedError struct{ error }

func Main(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) int {
	if e := run(ctx, args, in, out, stderr); e != nil {
		if _, ok := e.(emittedError); !ok {
			fmt.Fprintln(stderr, security.Redact(e.Error()))
		}
		return 1
	}
	return 0
}
func run(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) error {
	o, rest, err := parse(args, out)
	if err != nil {
		return err
	}
	if o.Help {
		return nil
	}
	if o.Version {
		fmt.Fprintln(out, "slim-agy "+version.Version)
		return nil
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	state := filepath.Join(root, ".agy-clone")
	if st, e := os.Lstat(state); e == nil && (!st.IsDir() || st.Mode()&os.ModeSymlink != 0) {
		return errors.New("invalid state directory")
	}
	admin, err := loadAdmin()
	if err != nil {
		return err
	}
	if !o.Print && len(rest) == 1 && rest[0] == "skills" {
		if !admin.feature("skills") {
			return adminDenied("skills")
		}
		return json.NewEncoder(out).Encode(skills.Discover(root))
	}
	authCommand := !o.Print && len(rest) > 0 && rest[0] == "auth"
	if authCommand && len(rest) != 2 {
		return errors.New("expected auth login, status or logout")
	}
	if authCommand && rest[1] == "logout" {
		return logout(state, o.Global)
	}
	auth, err := resolveAuth(o, state)
	if err != nil {
		return err
	}
	if authCommand {
		switch rest[1] {
		case "login":
			if auth.Key == "" {
				o.APIKey, err = readKey(in, bufio.NewScanner(in), out)
				if err != nil {
					return err
				}
				auth, err = resolveAuth(o, state)
				if err != nil {
					return err
				}
			}
			if err = auth.save(state, o.Global); err != nil {
				return err
			}
		case "status":
		default:
			return errors.New("expected auth login, status or logout")
		}
		return auth.status(out)
	}
	o.Model = auth.Model
	o.APIKey = ""
	m := cascade.New(filepath.Join(state, "conversations"))
	e := &Engine{Admin: admin, Options: o, Auth: auth, Client: auth.client(), Roots: []string{root}, State: state, Manager: m}
	e.Roots, err = workspaceRoots(root, o.Dirs, stderr)
	if err != nil {
		return err
	}
	if o.Schema != "" {
		e.Schema, err = getJSON(o.Schema)
		if err != nil {
			return err
		}
	}
	if o.Settings != "" {
		raw, err := getJSON(o.Settings)
		if err != nil {
			return err
		}
		if err = decodeSettings([]byte(raw), &e.Config); err != nil {
			return err
		}
	}
	if o.Window > 0 {
		e.Config.Window = o.Window
	} else if raw := os.Getenv("AGY_CONTEXT_WINDOW"); raw != "" && e.Config.Window == 0 {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return errors.New("AGY_CONTEXT_WINDOW must be a positive integer")
		}
		e.Config.Window = n
	}
	e.Config.MaxOutputTokens, err = provider.ResolveMaxTokens(o.MaxTokens, e.Config.MaxOutputTokens)
	if err != nil {
		return err
	}
	if !admin.feature("hooks") {
		e.Config.Hooks = nil
	}
	mcpFile := filepath.Join(state, "mcp.json")
	saved, err := e.Config.loadServers(root, mcpFile)
	if err != nil {
		return err
	}
	defer e.closeServers()
	if err = e.setup(); err != nil {
		return err
	}
	if o.LogFile != "" {
		f, err := os.OpenFile(o.LogFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		defer f.Close()
		e.Log = func(s string) { fmt.Fprintln(f, security.Redact(s)) }
	}
	if o.Print || o.Input == "stream-json" || len(rest) > 0 && rest[0] != "resume" {
		var stop context.CancelFunc
		ctx, stop = signal.NotifyContext(ctx, os.Interrupt)
		defer stop()
	}
	out, restoreTerminal := outputTerminal(out, o.Output)
	defer restoreTerminal()
	if len(rest) > 0 && (rest[0] == "resume" || rest[0] == "fork") && (!o.Print || args[0] == rest[0]) {
		action := rest[0]
		rest = rest[1:]
		if !o.Continue && len(rest) > 0 {
			o.Conversation = rest[0]
			rest = rest[1:]
		}
		if o.Continue || o.Conversation == "" {
			ids, err := m.Store.List()
			if err != nil {
				return err
			}
			if len(ids) == 0 {
				return errors.New("no saved conversation")
			}
			o.Conversation = ids[0]
			o.Continue = false
		}
		if action == "fork" {
			steps, err := m.Store.Load(o.Conversation)
			if err != nil {
				return err
			}
			if len(steps) == 0 {
				return errors.New("unknown conversation")
			}
			source := o.Conversation
			o.Conversation, err = m.ForkConversation(source)
			if err != nil {
				return err
			}
			if err = e.runtime(source).CopyArtifacts(e.runtime(o.Conversation)); err != nil {
				return err
			}
			if err = m.Store.Append(o.Conversation, "fork", map[string]string{"source": source}); err != nil {
				return err
			}
			if !o.Print && len(rest) == 0 {
				if err = e.resumeState(o.Conversation, steps, stderr); err != nil {
					return err
				}
				fmt.Fprintln(out, o.Conversation)
				return nil
			}
		}
	}
	if !o.Print && len(rest) > 0 {
		switch rest[0] {
		case "acp":
			if !admin.feature("acp") {
				return adminDenied("acp")
			}
			r := tools.New(m, cascade.ID(), state, e.Roots)
			admin.apply(r, e.Config)
			var names []string
			for _, t := range r.Registry().Schemas(e.Mode == "plan", r.Remote) {
				names = append(names, t.Name)
			}
			srv := acp.Server{Manager: m, Run: e.acpRun, Commands: e.acpCommands(), Tools: names, Cancel: func(id string) { e.runtime(id).CloseMCP() }}
			return srv.Serve(ctx, in, out)
		case "conversations", "sessions":
			if len(rest) == 1 || rest[1] == "list" {
				ids, err := m.Store.List()
				if err != nil {
					return err
				}
				for _, id := range ids {
					fmt.Fprintln(out, id)
				}
				return nil
			}
			if rest[1] != "compact" {
				return errors.New("expected list or compact")
			}
			id := o.Conversation
			for _, s := range rest[2:] {
				if !strings.HasPrefix(s, "-") {
					id = s
				}
			}
			if id == "" {
				ids, err := m.Store.List()
				if err != nil {
					return err
				}
				if len(ids) > 0 {
					id = ids[0]
				}
			}
			msg, err := m.Store.Compact(id, slices.Contains(rest, "--dry-run"), slices.Contains(rest, "--undo"))
			if err == nil {
				fmt.Fprintln(out, msg)
			}
			return err
		case "mcp":
			return e.manageServers(rest[1:], saved, mcpFile, out)
		case "models":
			fmt.Fprintln(out, security.MaskSecrets(e.Model))
			if e.Config.PlannerModel != "" && e.Config.PlannerModel != e.Model {
				fmt.Fprintln(out, security.MaskSecrets(e.Config.PlannerModel))
			}
			return nil
		case "agents", "usage":
			ids, err := m.Store.List()
			if err != nil {
				return err
			}
			if rest[0] == "agents" {
				fmt.Fprintln(out, "general")
				for _, id := range ids {
					e.records(id, "agent", out)
				}
				return nil
			}
			return e.usage(ids, out)
		}
	}
	id := o.Conversation
	if o.Continue {
		ids, err := m.Store.List()
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			return errors.New("no saved conversation")
		}
		id = ids[0]
	}
	if id == "" {
		id = cascade.ID()
	} else {
		steps, err := m.Store.Load(id)
		if err != nil {
			return err
		}
		if len(steps) == 0 {
			return errors.New("unknown conversation")
		}
		if err = e.resumeState(id, steps, stderr); err != nil {
			return err
		}
	}
	defer m.CancelTree(id)
	if o.Print || len(rest) > 0 || o.Input == "stream-json" {
		enc := json.NewEncoder(out)
		one := func(prompt string) error {
			if strings.TrimSpace(prompt) == "" {
				return errors.New("missing prompt")
			}
			turn := ctx
			if o.Timeout > 0 {
				var stop context.CancelFunc
				turn, stop = context.WithTimeout(ctx, o.Timeout)
				defer stop()
			}
			var emit func(string, string)
			if o.Output == "text" {
				emit = textSteps(out)
			}
			if o.Output == "stream-json" {
				emit = func(kind, s string) {
					event := object{"type": kind, "content": plain(security.MaskSecrets(s)), "session_id": id}
					if kind == "steps" {
						event["steps"] = json.RawMessage(s)
					}
					_ = enc.Encode(event)
				}
			}
			answer, err := e.Run(turn, id, prompt, emit)
			if err != nil {
				return err
			}
			if o.Output == "text" {
				_, err = fmt.Fprintln(out, answer)
				return err
			}
			result := object{"type": "result", "result": plain(answer), "session_id": id}
			if e.Schema != "" {
				result["structured_output"] = json.RawMessage(answer)
			}
			return enc.Encode(result)
		}
		if o.Input == "stream-json" {
			sc := bufio.NewScanner(in)
			sc.Buffer(nil, 16<<20)
			for sc.Scan() {
				if strings.TrimSpace(sc.Text()) == "" {
					continue
				}
				prompt, err := inputText(sc.Bytes())
				if err == nil {
					err = one(prompt)
				}
				if err != nil {
					if e := enc.Encode(object{"type": "error", "error": security.Redact(err.Error()), "session_id": id}); e != nil {
						return e
					}
				}
			}
			return sc.Err()
		}
		prompt := strings.Join(rest, " ")
		if prompt == "" {
			b, err := io.ReadAll(in)
			if err != nil {
				return err
			}
			prompt = string(b)
		}
		err := one(prompt)
		if err != nil && o.Output == "stream-json" {
			if encErr := enc.Encode(object{"type": "error", "error": security.Redact(err.Error()), "session_id": id}); encErr != nil {
				return encErr
			}
			return emittedError{err}
		}
		return err
	}
	return e.repl(ctx, id, in, out)
}
func textSteps(out io.Writer) func(string, string) {
	return func(kind, s string) {
		if kind != "steps" {
			return
		}
		var steps []tools.Step
		if json.Unmarshal([]byte(s), &steps) == nil {
			for i, step := range steps {
				if colored(out) {
					icon := map[string]string{"done": "✔", "in_progress": "▶", "pending": "○", "skipped": "–", "failed": "✖"}[step.Status]
					style := map[string]string{"done": "32", "in_progress": "36", "pending": "37", "skipped": "90", "failed": "31"}[step.Status]
					fmt.Fprintf(out, "%d. %s %s\n", i+1, paint(out, style, icon), plain(step.Title))
					continue
				}
				mark := map[string]string{"done": "x", "in_progress": ">", "pending": " ", "skipped": "-", "failed": "!"}[step.Status]
				fmt.Fprintf(out, "%d. [%s] [%s] %s\n", i+1, mark, step.Status, step.Title)
			}
		}
	}
}
func inputText(b []byte) (string, error) {
	var s string
	if json.Unmarshal(b, &s) == nil {
		return s, nil
	}
	var input struct {
		Prompt  string
		Content json.RawMessage
		Message struct{ Content json.RawMessage }
	}
	if err := json.Unmarshal(b, &input); err != nil {
		return "", err
	}
	if input.Prompt != "" {
		return input.Prompt, nil
	}
	raw := input.Content
	if len(raw) == 0 {
		raw = input.Message.Content
	}
	if json.Unmarshal(raw, &s) == nil {
		return s, nil
	}
	var blocks []provider.Block
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return "", err
	}
	return provider.Response{Content: blocks}.Text(), nil
}
func (e *Engine) records(id, role string, out io.Writer) {
	steps, err := e.Manager.Store.Load(id)
	if err != nil {
		fmt.Fprintln(out, security.Redact(err.Error()))
		return
	}
	found := false
	for _, s := range steps {
		if s.Role == role {
			found = true
			if role == "file_change" {
				var c struct{ Path, Diff string }
				if json.Unmarshal(s.Content, &c) == nil {
					fmt.Fprintln(out, security.Redact(c.Path), plain(c.Diff))
					if e.Admin.tool("read_file") && e.Grants.Decide(security.Resource{Action: "read_file", Target: c.Path}) == security.Allow {
						if diff := e.runtime(id).UnifiedDiff(s.Content); diff != "" {
							renderDiff(out, security.Redact(diff))
						}
					}
					continue
				}
			}
			fmt.Fprintln(out, security.Redact(string(s.Content)))
		}
	}
	if !found && role == "file_change" {
		fmt.Fprintln(out, "No file changes in this session.")
	}
}
func (e *Engine) usage(ids []string, out io.Writer) error {
	sum, err := e.sumUsage(ids)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(sum)
}
func (e *Engine) repl(ctx context.Context, id string, in io.Reader, out io.Writer) error {
	defer func() { e.Manager.CancelTree(id) }()
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt)
	defer signal.Stop(interrupt)
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, 16<<20)
	sc.Split(splitInput)
	ed := editor{reader: bufio.NewReader(in), root: e.Roots[0]}
	input, tty := in.(*os.File)
	if tty {
		st, err := input.Stat()
		tty = err == nil && st.Mode()&os.ModeCharDevice != 0
	}
	if tty {
		ed.pending = pendingPaste(input)
	}
	if tty && colored(out) {
		fmt.Fprint(out, "\x1b[?2004h")
		defer fmt.Fprint(out, "\x1b[?2004l")
	}
	e.Ask = func(msg string) (string, error) {
		fmt.Fprint(out, msg)
		if !sc.Scan() {
			return "", io.EOF
		}
		return strings.TrimSpace(sc.Text()), nil
	}
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		prompt := paint(out, "1;36", "agy> ")
		if colored(out) && os.Getenv("AGY_NO_STATUS") == "" {
			history, _ := e.history(id)
			data, _ := json.Marshal(history)
			prompt = paint(out, "36", fmt.Sprintf("[%s %s ~%dt] ", e.Mode, security.MaskSecrets(e.Model), len(data)/4)) + prompt
		}
		var line string
		var err error
		if tty && e.Output == "text" {
			if restore, ok := inputMode(input); ok {
				fmt.Fprint(out, prompt)
				line, err = ed.read(out, prompt)
				restore()
			} else {
				line, err = e.Ask(prompt)
			}
		} else {
			fmt.Fprint(out, prompt)
			if !sc.Scan() {
				return sc.Err()
			}
			line = sc.Text()
			if !strings.Contains(line, "\n") {
				line = strings.TrimSpace(line)
			}
		}
		if err == io.EOF {
			return sc.Err()
		}
		if err != nil {
			return err
		}
		// An interrupt while editing the prompt must not cancel the next request.
		select {
		case <-interrupt:
		default:
		}
		if strings.Contains(line, "\n") {
			if runErr := e.runTurn(ctx, id, interrupt, func(turn context.Context) error { return e.streamTurn(turn, id, line, out) }); runErr != nil {
				fmt.Fprintln(out, security.Redact(runErr.Error()))
			}
			continue
		}
		if strings.HasPrefix(line, "!") {
			var result tools.Result
			err := e.runTurn(ctx, id, interrupt, func(turn context.Context) error {
				var runErr error
				result, runErr = e.terminalTool(turn, id, "run_command", tools.Args{CommandLine: strings.TrimSpace(line[1:]), Sync: true})
				return runErr
			})
			if result.Text != "" {
				fmt.Fprintln(out, security.Redact(result.Text))
			}
			if err != nil {
				fmt.Fprintln(out, security.Redact(err.Error()))
			}
			continue
		}
		cmd, arg, _ := strings.Cut(line, " ")
		if cmd == "/mcp" && strings.TrimSpace(arg) != "" {
			if err = e.runTurn(ctx, id, interrupt, func(turn context.Context) error {
				_, err := e.local(turn, &id, cmd, strings.TrimSpace(arg), out)
				return err
			}); err != nil {
				fmt.Fprintln(out, security.Redact(err.Error()))
			}
			continue
		}
		if handled, localErr := e.local(ctx, &id, cmd, strings.TrimSpace(arg), out); handled {
			if localErr != nil {
				fmt.Fprintln(out, security.Redact(localErr.Error()))
			}
			continue
		}
		switch cmd {
		case "/changelog":
			fmt.Fprintln(out, version.Version+" adds persistent plan/model state, multiline paste, scoped approvals, MCP sessions and cache-aware compaction. Use /usage for local token totals.")
		case "/agents":
			if err = json.NewEncoder(out).Encode(e.runtime(id).Team.Active()); err != nil {
				return err
			}
		case "/swarm":
			if !e.Admin.tool("swarm") {
				fmt.Fprintln(out, adminDenied("swarm"))
				continue
			}
			if err = e.runTurn(ctx, id, interrupt, func(turn context.Context) error { return e.swarmCommand(turn, id, arg, out) }); err != nil {
				fmt.Fprintln(out, security.Redact(err.Error()))
			}
		case "/skills":
			if !e.Admin.feature("skills") {
				fmt.Fprintln(out, adminDenied("skills"))
				continue
			}
			if err = json.NewEncoder(out).Encode(skills.Discover(e.Roots[0])); err != nil {
				return err
			}
		case "/config":
			current := e.Auth
			current.Model = e.Model
			if err = current.status(out); err != nil {
				return err
			}
		case "/logout":
			if arg != "" && arg != "--global" {
				fmt.Fprintln(out, "expected /logout [--global]")
				continue
			}
			if err = logout(e.State, arg == "--global"); err != nil {
				fmt.Fprintln(out, security.Redact(err.Error()))
				continue
			}
			e.Auth.Key = ""
			e.Client.Key = ""
			e.Auth.Source = "logged_out"
			fmt.Fprintln(out, "Signed out. Use /login to select a key.")
		case "/login":
			opts, extra, err := parse(strings.Fields(arg), io.Discard)
			if err != nil || len(extra) > 0 {
				fmt.Fprintln(out, "expected /login [--provider NAME] [--api-key KEY] [--base-url URL] [--model MODEL] [--global]")
				continue
			}
			if opts.APIKey == "" {
				opts.APIKey, err = readKey(in, sc, out)
				if err != nil {
					return err
				}

			}
			auth, err := resolveAuth(opts, e.State)
			if err == nil {
				err = auth.save(e.State, opts.Global)
			}
			if err != nil {
				fmt.Fprintln(out, security.Redact(err.Error()))
				continue
			}
			e.Auth, e.Client, e.Model = auth, auth.client(), auth.Model
			e.configureWindow()
			if err = e.saveState(id); err != nil {
				return err
			}
			if err = auth.status(out); err != nil {
				return err
			}
		case "/exit":
			return nil
		case "/plan":
			if e.Mode == "plan" {
				e.Mode = "accept-edits"
			} else {
				e.Mode = "plan"
			}
			e.planLocked = e.Mode == "plan"
			if err = e.saveState(id); err != nil {
				return err
			}
			fmt.Fprintln(out, e.Mode, "(use /plan to toggle)")
		case "/diff":
			e.records(id, "file_change", out)
		case "/artifact":
			e.records(id, "artifact", out)
		case "/context":
			h, err := e.history(id)
			if err != nil {
				return err
			}
			b, _ := json.Marshal(h)
			fmt.Fprintf(out, "%s messages=%d bytes=%d\n", id, len(h), len(b))
		case "/usage":
			if err = e.usage([]string{id}, out); err != nil {
				return err
			}
		case "/model":
			if arg != "" {
				e.Model = arg
				if err = e.saveState(id); err != nil {
					return err
				}
			}
			fmt.Fprintln(out, security.MaskSecrets(e.Model))
		case "/effort":
			if slices.Contains([]string{"none", "low", "medium", "high", "xhigh", "max"}, arg) {
				e.Effort = arg
			}
			fmt.Fprintln(out, e.Effort)
		case "/compact":
			if err = e.runTurn(ctx, id, interrupt, func(turn context.Context) error { return e.compactReport(turn, id, arg, out) }); err != nil {
				fmt.Fprintln(out, security.Redact(err.Error()))
			}
		case "":
		default:
			if strings.HasPrefix(cmd, "//") {
				line = line[1:]
			} else if strings.HasPrefix(cmd, "/") {
				fmt.Fprintf(out, "Unknown command. Try %s or /help. Prefix with // to send as a message.\n", closest(cmd))
				continue
			}
			if colored(out) && os.Getenv("AGY_NO_STATUS") == "" {
				fmt.Fprintln(out, "Working… Ctrl+C to interrupt")
			}
			if err := e.runTurn(ctx, id, interrupt, func(turn context.Context) error { return e.streamTurn(turn, id, line, out) }); err != nil {
				fmt.Fprintln(out, security.Redact(err.Error()))
			}
		}
	}
}

func (e *Engine) swarmCommand(ctx context.Context, id, arg string, out io.Writer) error {
	arg = strings.TrimSpace(arg)
	if !strings.HasPrefix(arg, "{") {
		action, rest, _ := strings.Cut(arg, " ")
		a := tools.Args{Action: first(action, "status")}
		switch action {
		case "model":
			a.Name, a.Model, _ = strings.Cut(rest, " ")
		case "kill":
			a.Name = rest
		case "title":
			a.Title = rest
		case "add":
			a.Name, a.Brief, _ = strings.Cut(rest, " ")
		}
		raw, err := json.Marshal(a)
		if err != nil {
			return err
		}
		arg = string(raw)
	}
	r := e.runtime(id)
	if _, err := e.restore(id, r); err != nil {
		return err
	}
	r.Ask = e.Ask
	e.bindAgents(r)
	plan := harness.PlanExecute{Planning: e.Mode == "plan"}
	r.Authorize = func(name string, a tools.Args) error {
		if plan.Planning && (a.Action == "status" || a.Action == "models") {
			return nil
		}
		return e.authorize(&plan, name, a)
	}
	v, err := r.Execute(ctx, "swarm", json.RawMessage(arg))
	if err == nil {
		fmt.Fprintln(out, security.Redact(v.Text))
	}
	return err
}

func workspaceRoots(root string, dirs []string, stderr io.Writer) ([]string, error) {
	roots := []string{root}
	if len(dirs) == 0 {
		return roots, nil
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	seen := []os.FileInfo{info}
	paths := map[string]bool{root: true}
	for _, dir := range dirs {
		if strings.TrimSpace(dir) == "" {
			return nil, errors.New("invalid --add-dir: empty directory")
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			return nil, fmt.Errorf("invalid --add-dir %q: %w", dir, err)
		}
		if paths[abs] {
			continue
		}
		paths[abs] = true
		st, err := os.Stat(abs)
		if os.IsNotExist(err) {
			fmt.Fprintf(stderr, "warning: skipping --add-dir %q (directory does not exist)\n", security.Redact(abs))
			continue
		}
		if err != nil || !st.IsDir() {
			return nil, fmt.Errorf("invalid --add-dir %q: expected an accessible directory", dir)
		}
		if slices.ContainsFunc(seen, func(old os.FileInfo) bool { return os.SameFile(old, st) }) {
			continue
		}
		roots = append(roots, abs)
		seen = append(seen, st)
	}
	return roots, nil
}
