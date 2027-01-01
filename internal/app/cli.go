package app

import (
	"agy/internal/acp"
	"agy/internal/cascade"
	"agy/internal/configfile"
	"agy/internal/harness"
	"agy/internal/plugins"
	"agy/internal/provider"
	"agy/internal/security"
	"agy/internal/skills"
	"agy/internal/tools"
	"agy/internal/version"
	"bufio"
	"bytes"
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
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Options struct {
	Project                                                                           string
	NewProject                                                                        bool
	ModeSet, ModelSet                                                                 bool
	AllTools, PromptInteractive, Fork, DisableSlash, Stdio, DisableTelemetry, JSONOut bool
	MaxTokens, Window                                                                 int
	APIKey, BaseURL, Provider, Agent                                                  string
	Global                                                                            bool
	Print, Sandbox, Skip, Continue, Help, Version                                     bool
	Input, Output, Schema, Mode, Effort, Model, Conversation, Settings, LogFile       string
	Timeout                                                                           time.Duration
	Dirs                                                                              []string
}

func settingsJSON(s string) (string, error) {
	if strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(s, "\ufeff")), "{") {
		return s, nil
	}
	path := security.ExpandHome(s)
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return "", errors.New("expected settings JSON or readable file")
	}
	b, err := configfile.Read(path)
	return string(b), err
}
func getJSON(s string) (string, error) {
	if json.Valid([]byte(s)) {
		return s, nil
	}
	b, e := readRegular(security.ExpandHome(s))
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
	for _, k := range []string{"i", "prompt-interactive"} {
		fs.BoolVar(&o.PromptInteractive, k, false, "run an initial prompt interactively and continue the session")
	}
	fs.BoolVar(&o.DisableSlash, "disable-slash-commands", false, "disable slash command and skill expansion in print mode")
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
	fs.BoolVar(&o.JSONOut, "json", false, "shorthand for JSON output on supported commands")
	fs.StringVar(&o.Schema, "json-schema", "", "JSON schema or path")
	fs.DurationVar(&o.Timeout, "print-timeout", 0, "print deadline, 0s disables")
	fs.StringVar(&o.Mode, "mode", "accept-edits", "accept-edits, auto or plan")
	fs.StringVar(&o.Project, "project", "", "local project name or ID within this workspace")
	fs.BoolVar(&o.NewProject, "new-project", false, "start a new local project and print its ID")
	fs.BoolVar(&o.Sandbox, "sandbox", false, "require sandbox or explicit review")
	fs.BoolVar(&o.Skip, "dangerously-skip-permissions", false, "skip ordinary permission prompts")
	fs.StringVar(&o.Effort, "effort", "", "none, low, medium, high, xhigh or max")
	for _, k := range []string{"model", "m"} {
		fs.StringVar(&o.Model, k, "", "model ID")
	}
	fs.StringVar(&o.Agent, "agent", "", "agent for the current CLI session")
	fs.StringVar(&o.APIKey, "api-key", "", "API credential")
	fs.StringVar(&o.BaseURL, "base-url", "", "API base URL")
	fs.StringVar(&o.Provider, "provider", "", "anthropic, openai or responses")
	fs.BoolVar(&o.Global, "global", false, "use user auth file")
	fs.Func("add-dir", "allow an additional directory", func(s string) error { o.Dirs = append(o.Dirs, s); return nil })
	for _, k := range []string{"continue", "last", "c"} {
		fs.BoolVar(&o.Continue, k, false, "continue latest conversation")
	}
	for _, k := range []string{"conversation", "resume", "r"} {
		fs.StringVar(&o.Conversation, k, "", "resume a conversation ID")
	}
	fs.BoolVar(&o.Fork, "fork", false, "fork the resumed conversation into a new session")
	fs.StringVar(&o.Settings, "settings", "", "session-only JSON settings or path")
	for _, k := range []string{"log-file", "cli_log_file"} {
		fs.StringVar(&o.LogFile, k, "", "write redacted diagnostics")
	}
	fs.Bool("no-server", true, "run in-process without a shared server (always enabled)")
	fs.BoolVar(&o.Stdio, "stdio", true, "use stdio JSON-RPC transport for ACP")
	for _, k := range []string{"disable-telemetry", "disable_telemetry"} {
		fs.BoolVar(&o.DisableTelemetry, k, true, "telemetry is always disabled")
	}
	fs.Usage = func() {
		fs.SetOutput(out)
		fmt.Fprintln(out, "slim-agy [options] [prompt]\nCommands  auth login|status|logout, agentview [search], skills, plugin list|install|uninstall|enable|disable|import|validate, acp, sessions list, resume [--last|ID], fork [--last|ID], conversations list|clean|compact, mcp add|remove|list|enable|disable, agent|agents, models, usage, changelog, help")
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
		if key == "version" && len(rest) > 0 {
			rest = append(rest, s)
			continue
		}
		if len(rest) > 0 && (rest[0] == "plugin" || rest[0] == "plugins") && slices.Contains([]string{"json", "strict", "name", "y", "yes", "force"}, key) {
			rest = append(rest, s)
			if !eq && key == "name" && i+1 < len(args) {
				i++
				rest = append(rest, args[i])
			}
			continue
		}
		if len(rest) >= 2 && rest[0] == "mcp" && rest[1] == "add" && slices.Contains([]string{"e", "env", "H", "header", "t", "type"}, key) {
			rest = append(rest, s)
			if !eq && i+1 < len(args) {
				i++
				rest = append(rest, args[i])
			}
			continue
		}
		if len(rest) > 0 && (rest[0] == "conversations" || rest[0] == "sessions") && slices.Contains([]string{"dry-run", "undo", "delete-backups", "y", "yes", "limit", "sort"}, key) {
			rest = append(rest, s)
			if !eq && (key == "limit" || key == "sort") && i+1 < len(args) {
				i++
				rest = append(rest, args[i])
			}
			continue
		}
		if eq && (key == "i" || key == "prompt-interactive") && value != "true" && value != "false" {
			flags = append(flags, "-i")
			rest = append(rest, value)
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
		case "model", "m":
			o.ModelSet = true
		}
	})
	if o.Version && o.Print && !o.Help {
		return o, nil, errors.New("--version cannot be combined with --print")
	}
	if o.NewProject && o.Project != "" {
		return o, nil, errors.New("--new-project and --project are mutually exclusive")
	}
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
type usageError struct{ error }

func Main(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) int {
	defer consoleUTF8(in, out, stderr)()
	if e := run(ctx, args, in, out, stderr); e != nil {
		if _, ok := e.(emittedError); !ok {
			fmt.Fprintln(stderr, security.Redact(e.Error()))
		}
		if _, bad := e.(usageError); bad {
			return 2
		}
		return 1
	}
	return 0
}
func run(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) error {
	o, rest, err := parse(args, out)
	if err != nil {
		return usageError{err}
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
	repoConfig := filepath.Join(root, ".agy-clone")
	if st, e := os.Lstat(repoConfig); e == nil && (!st.IsDir() || st.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0) {
		return errors.New("invalid state directory")
	}
	state, err := projectState(root)
	if err != nil {
		return err
	}
	admin, err := loadAdmin()
	if err != nil {
		return err
	}
	if !o.Print && len(rest) == 1 && rest[0] == "skills" {
		if !admin.feature("skills") {
			return adminDenied("skills")
		}
		all := skills.Discover(root)
		for _, ps := range plugins.LoadActiveAssets(state, []string{root}).Skills {
			all = append(all, ps)
		}
		return json.NewEncoder(out).Encode(all)
	}
	if !o.Print && len(rest) > 0 && (rest[0] == "plugin" || rest[0] == "plugins") {
		roots, err := workspaceRoots(root, o.Dirs, stderr)
		if err != nil {
			return err
		}
		e := &Engine{Admin: admin, Options: o, Roots: roots, State: state}
		return e.managePlugins(rest[1:], out)
	}
	authCommand := !o.Print && len(rest) > 0 && rest[0] == "auth"
	if authCommand && len(rest) != 2 {
		return errors.New("expected auth login, status or logout")
	}
	if authCommand && rest[1] == "logout" {
		return logout(state, o.Global)
	}
	auth, err := resolveAuth(o, state, repoConfig)
	if err != nil {
		if o.Print && !o.DisableSlash && len(rest) > 0 && isReadOnlyPrintSlash(strings.Join(rest, " ")) {
			auth = credentials{Provider: "anthropic", Model: first(o.Model, "deepseek/deepseek-v4.1-flash"), Source: "none"}
		} else if !o.Print && len(rest) > 0 && (rest[0] == "changelog" || rest[0] == "agentview" || rest[0] == "agent" || rest[0] == "agents") {
			auth = credentials{Provider: "anthropic", Model: first(o.Model, "deepseek/deepseek-v4.1-flash"), Source: "none"}
		} else {
			return err
		}
	}
	if authCommand {
		switch rest[1] {
		case "login":
			if auth.Key == "" {
				o.APIKey, err = readKey(in, bufio.NewScanner(in), out)
				if err != nil {
					return err
				}
				auth, err = resolveAuth(o, state, repoConfig)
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
	profile := state
	if o.NewProject {
		o.Project = cascade.ID()
		fmt.Fprintln(stderr, "Created local project", o.Project)
	}
	if o.Project != "" {
		state, err = scopeProject(state, o.Project)
		if err != nil {
			return err
		}
	}
	m := cascade.New(filepath.Join(state, "conversations"))
	e := &Engine{Admin: admin, Options: o, Auth: auth, Client: auth.client(), Roots: []string{root}, State: state, Profile: profile, Manager: m}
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
	if err = e.loadSettings(); err != nil {
		return err
	}
	if o.Settings != "" {
		raw, err := settingsJSON(o.Settings)
		if err != nil {
			return err
		}
		if err = decodeSettings([]byte(raw), &e.Config); err != nil {
			return err
		}
	}
	resolveRole := func(name string) string {
		for _, known := range []string{e.Config.Model, e.Model, e.Config.PlannerModel} {
			if strings.EqualFold(name, known) {
				return known
			}
		}
		if name != "" && strings.EqualFold(name, e.Config.ModelDisplayName) {
			return e.Config.Model
		}
		return name
	}
	if e.Config.Orchestrator.Planner != "" {
		e.Config.PlannerModel = resolveRole(e.Config.Orchestrator.Planner)
	}
	if e.Config.Orchestrator.Executor != "" {
		e.Config.Model = resolveRole(e.Config.Orchestrator.Executor)
	}
	if e.Effort == "" {
		e.Effort = e.Config.Effort
		if !slices.Contains([]string{"", "none", "low", "medium", "high", "xhigh", "max"}, e.Effort) {
			return errors.New("invalid saved effort")
		}
	}
	modelEnv := "ANTHROPIC_MODEL"
	if auth.Provider != "anthropic" {
		modelEnv = "OPENAI_MODEL"
	}
	if !o.ModelSet && os.Getenv(modelEnv) == "" && strings.TrimSpace(e.Config.Model) != "" {
		e.Model = strings.TrimSpace(e.Config.Model)
		e.Auth.Model = e.Model
	}
	if e.Config.Window < 0 {
		return errors.New("context window must be positive")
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
	if e.Config.Window == 0 {
		e.Config.Window = harness.DefaultContextWindow
	}
	e.Config.MaxOutputTokens, err = provider.ResolveMaxTokens(o.MaxTokens, e.Config.MaxOutputTokens)
	if err != nil {
		return err
	}
	if !admin.feature("dangerouslySkipPermissions") || !admin.feature("skipPermissions") {
		e.Skip = false
	}
	if !admin.feature("hooks") {
		e.Config.Hooks = nil
	}
	mcpFile := filepath.Join(profile, "mcp.json")
	saved, err := e.Config.loadServers(root, mcpFile)
	if err != nil {
		return err
	}
	e.warning = func(msg string) { fmt.Fprintln(stderr, msg) }
	for name, cfg := range e.Config.MCPServers {
		cfg.Headers = e.cleanHeaders(cfg.Headers)
		e.Config.MCPServers[name] = cfg
	}
	e.refreshPluginServers()
	defer e.closeServers()
	if err = e.setup(); err != nil {
		return err
	}
	if o.LogFile != "" {
		f, err := os.OpenFile(security.ExpandHome(o.LogFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		defer f.Close()
		e.Log = func(s string) { fmt.Fprintln(f, security.Redact(s)) }
	}
	if !o.PromptInteractive && (o.Print || o.Input == "stream-json" || len(rest) > 0 && rest[0] != "resume") {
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
			_ = m.Store.Append(o.Conversation, "goal_state", map[string]any{"active": false})
			if !o.Print && len(rest) == 0 {
				if err = e.resumeState(o.Conversation, steps, stderr); err != nil {
					return err
				}
				fmt.Fprintln(out, o.Conversation)
				return nil
			}
		}
	}
	if !o.Print && !o.PromptInteractive && len(rest) > 0 {
		switch rest[0] {
		case "changelog":
			fmt.Fprintln(out, versionLine())
			return nil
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
			srv := acp.Server{Manager: m, Run: e.acpRun, Commands: e.acpCommands(), Tools: names, Cancel: func(id string) { r := e.runtime(id); r.CancelTasks(); r.CloseMCP() }}
			return srv.Serve(ctx, in, out)
		case "agentview":
			return e.agentView(out, strings.Join(rest[1:], " "))
		case "conversations", "sessions":
			return e.manageConversations(rest[1:], o.Conversation, out)
		case "mcp":
			return e.manageServers(rest[1:], saved, mcpFile, out)
		case "models":
			fmt.Fprintln(out, safeField(e.Model))
			if e.Config.PlannerModel != "" && e.Config.PlannerModel != e.Model {
				fmt.Fprintln(out, safeField(e.Config.PlannerModel))
			}
			return nil
		case "agent", "agents", "usage":
			ids, err := m.Store.List()
			if err != nil {
				return err
			}
			if rest[0] == "agent" || rest[0] == "agents" {
				if err := e.printAgents(cascade.ID(), out); err != nil {
					return err
				}
				for _, cid := range ids {
					e.records(cid, "agent", out)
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
	if o.Fork && id == "" {
		return errors.New("--fork requires --continue or --resume")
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
		if o.Fork {
			source := id
			id, err = m.ForkConversation(source)
			if err != nil {
				return err
			}
			if err = e.runtime(source).CopyArtifacts(e.runtime(id)); err != nil {
				return err
			}
			if err = m.Store.Append(id, "fork", map[string]string{"source": source}); err != nil {
				return err
			}
			_ = m.Store.Append(id, "goal_state", map[string]any{"active": false})
		}
		if err = e.resumeState(id, steps, stderr); err != nil {
			return err
		}
	}
	defer m.CancelTree(id)
	if o.PromptInteractive {
		if strings.TrimSpace(strings.Join(rest, " ")) != "" && e.Auth.needsKey() {
			return errors.New(keySetupHint)
		}
		return e.repl(ctx, id, in, out, strings.Join(rest, " "))
	}
	if o.Print || len(rest) > 0 || o.Input == "stream-json" {
		e.headless = true
		defer e.leaveSession(id)
		enc := json.NewEncoder(out)
		one := func(prompt string) (turnErr error) {
			if strings.TrimSpace(prompt) == "" {
				return errors.New("missing prompt")
			}
			if o.DisableSlash && strings.HasPrefix(strings.TrimSpace(prompt), "/") {
				prompt = " " + prompt
			}
			turn := ctx
			if o.Timeout > 0 {
				var stop context.CancelFunc
				turn, stop = context.WithTimeout(ctx, o.Timeout)
				defer stop()
				// A canceled child execution can mask the parent print deadline.
				defer func() {
					if turnErr != nil && errors.Is(turn.Err(), context.DeadlineExceeded) {
						turnErr = context.DeadlineExceeded
					}
				}()
			}
			if !o.DisableSlash && isReadOnlyPrintSlash(prompt) {
				var buf bytes.Buffer
				if handled, err := e.tryPrintSlash(turn, &id, prompt, &buf); handled {
					if err != nil {
						return err
					}
					answer := strings.TrimSpace(buf.String())
					if o.Output == "text" {
						_, err = fmt.Fprintln(out, answer)
						return err
					}
					return enc.Encode(object{"type": "result", "result": plain(answer), "session_id": id})
				}
			}
			if !o.DisableSlash {
				cmdWord, restArg, _ := strings.Cut(strings.TrimSpace(prompt), " ")
				if strings.EqualFold(cmdWord, "/btw") {
					var buf bytes.Buffer
					if err := e.btw(turn, id, restArg, &buf); err != nil {
						return err
					}
					answer := strings.TrimSpace(buf.String())
					if o.Output == "text" {
						_, err = fmt.Fprintln(out, answer)
						return err
					}
					return enc.Encode(object{"type": "result", "result": plain(answer), "session_id": id})
				}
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
					if e := enc.Encode(printFailure(id, err)); e != nil {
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
		if err != nil && (o.Output == "stream-json" || o.Output == "json") {
			if encErr := enc.Encode(printFailure(id, err)); encErr != nil {
				return encErr
			}
			return emittedError{err}
		}
		return err
	}
	return e.repl(ctx, id, in, out, "")
}
func printFailure(id string, err error) object {
	msg := security.Redact(err.Error())
	if errors.Is(err, context.DeadlineExceeded) {
		msg = "Print request timed out. Retry or increase --print-timeout"
	}
	return object{"type": "error", "error": msg, "retryable": provider.Retryable(err), "session_id": id}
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
	if e.interactiveText() {
		_, err = fmt.Fprintf(out, "Tokens  input %d  cache read %d  output %d  total %d\n", sum.Input, sum.CacheRead, sum.Output, sum.Input+sum.CacheRead+sum.Output)
		return err
	}
	return json.NewEncoder(out).Encode(sum)
}
func (e *Engine) interactiveText() bool { return e.input != nil && e.input.tty && e.Output == "text" }
func (e *Engine) repl(ctx context.Context, id string, in io.Reader, out io.Writer, initial string) error {
	defer func() { e.leaveSession(id); e.input = nil }()
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt)
	defer signal.Stop(interrupt)
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, 16<<20)
	sc.Split(splitInput)
	ed := editor{reader: bufio.NewReader(in), root: e.Roots[0]}
	ed.conversations = func() []string {
		rows, _ := e.Manager.Store.Summaries(false)
		var ids []string
		for _, row := range rows {
			ids = append(ids, row.ID)
		}
		return ids
	}
	input, tty := in.(*os.File)
	if tty {
		st, err := input.Stat()
		tty = err == nil && st.Mode()&os.ModeCharDevice != 0
	}
	if tty {
		ed.pending = pendingPaste(input)
	}
	if input != nil {
		if st, err := input.Stat(); err == nil && (tty || st.Mode()&os.ModeNamedPipe != 0) {
			e.input = &turnInput{file: input, tty: tty}
			ed.reader = bufio.NewReader(e.input)
			sc = bufio.NewScanner(e.input)
			sc.Buffer(nil, 16<<20)
			sc.Split(splitInput)
		}
	}
	if tty && e.Output == "text" && e.Auth.needsKey() {
		fmt.Fprintln(out, keySetupHint)
	}
	if tty && colored(out) {
		fmt.Fprint(out, "\x1b[?2004h")
		defer fmt.Fprint(out, "\x1b[?2004l")
	}
	var titleActive bool
	defer func() {
		if titleActive {
			fmt.Fprint(out, "\x1b[23;0t")
		}
	}()
	var dialogMu sync.Mutex
	e.Ask = func(msg string) (string, error) {
		dialogMu.Lock()
		defer dialogMu.Unlock()
		if e.input != nil {
			defer e.input.pause()()
		}
		// Cooked ReadConsole turns Ctrl+C into a permanent Scanner EOF.
		// Use a private editor while the turn watcher is paused. Never reuse
		// typed-ahead text, command history or completion for an approval.
		var line string
		var restore func()
		if tty && e.Output == "text" {
			restore, _ = inputMode(input)
		}
		fmt.Fprint(out, msg)
		if restore != nil {
			defer restore()
			dialog := editor{reader: bufio.NewReader(input), dialog: true}
			label := msg[strings.LastIndex(msg, "\n")+1:]
			answer, err := dialog.read(out, label)
			if err != nil {
				if e.input != nil && e.input.cancel != nil {
					e.input.cancel()
				}
				return "", err
			}
			line = strings.TrimSpace(answer)
		} else {
			if !sc.Scan() {
				return "", io.EOF
			}
			line = strings.TrimSpace(sc.Text())
		}
		if e.input != nil && e.input.queueSwitch(line) {
			return "", context.Canceled
		}
		return line, nil
	}
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		for _, notice := range e.runtime(id).Tasks.TakeNotifications() {
			fmt.Fprintln(out, notice)
		}
		e.updateTitle(ctx, out, id, "idle", &titleActive)
		prompt := paint(out, "1;36", "agy> ")
		if colored(out) && os.Getenv("AGY_NO_STATUS") == "" {
			if line, err := e.statusLine(ctx, id); err != nil {
				fmt.Fprintln(out, "statusLine:", safeField(err.Error()))
			} else if line != "" {
				fmt.Fprintln(out, line)
			}
			history, _ := e.history(id)
			prompt = paint(out, "36", fmt.Sprintf("[%s %s ~%dt] ", e.Mode, safeField(e.Model), harness.EstimateTokens(history))) + prompt
		}
		var line string
		var err error
		if strings.TrimSpace(initial) != "" {
			line, initial = initial, ""
		} else if e.input != nil && e.input.next != "" {
			line, e.input.next = e.input.next, ""
		} else if tty && e.Output == "text" {
			if restore, ok := inputMode(input); ok {
				fmt.Fprint(out, prompt)
				ed.roots = e.Roots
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
		if line != "" && !strings.HasPrefix(line, "/") {
			e.updateTitle(ctx, out, id, "working", &titleActive)
		}
		if strings.Contains(line, "\n") {
			if runErr := e.runTurn(ctx, id, interrupt, func(turn context.Context) error { return e.streamTurn(turn, id, line, out) }); runErr != nil {
				printTurnError(out, runErr)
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
			if result.Text != "" && !errors.Is(err, context.Canceled) {
				fmt.Fprintln(out, security.Redact(result.Text))
			}
			if err != nil {
				printTurnError(out, err)
			}
			continue
		}
		cmd, arg, _ := strings.Cut(line, " ")
		if cmd == "/mcp" && strings.TrimSpace(arg) != "" {
			if err = e.runTurn(ctx, id, interrupt, func(turn context.Context) error {
				_, err := e.local(turn, &id, cmd, strings.TrimSpace(arg), out)
				return err
			}); err != nil {
				printTurnError(out, err)
			}
			continue
		}
		priorID := id
		if handled, localErr := e.local(ctx, &id, cmd, strings.TrimSpace(arg), out); handled {
			if priorID != id {
				ed.history = nil
			}
			if localErr != nil {
				fmt.Fprintln(out, security.Redact(localErr.Error()))
			}
			continue
		}
		switch strings.ToLower(cmd) {
		case "/changelog":
			fmt.Fprintln(out, versionLine())
		case "/agents":
			if err = e.printAgents(id, out); err != nil {
				return err
			}
		case "/swarm":
			argTrim := strings.TrimSpace(arg)
			sub, _, _ := strings.Cut(argTrim, " ")
			isMgmt := argTrim == "" || strings.HasPrefix(argTrim, "{") || slices.Contains([]string{"status", "board", "list", "models", "title", "add", "kill", "cancel", "model", "fork"}, strings.ToLower(sub))
			if !isMgmt && !e.DisableSlash && e.canExpandSlash(id, line) {
				if colored(out) && os.Getenv("AGY_NO_STATUS") == "" {
					fmt.Fprintln(out, "Working… Ctrl+C to interrupt")
				}
				if err := e.runTurn(ctx, id, interrupt, func(turn context.Context) error { return e.streamTurn(turn, id, line, out) }); err != nil {
					printTurnError(out, err)
				}
				continue
			}
			if !e.Admin.tool("swarm") {
				fmt.Fprintln(out, adminDenied("swarm"))
				continue
			}
			if err = e.runTurn(ctx, id, interrupt, func(turn context.Context) error { return e.swarmCommand(turn, id, arg, out) }); err != nil {
				printTurnError(out, err)
			}
		case "/skills":
			if !e.Admin.feature("skills") {
				fmt.Fprintln(out, adminDenied("skills"))
				continue
			}
			if err = json.NewEncoder(out).Encode(e.discoverAllSkills(id)); err != nil {
				return err
			}
		case "/config", "/settings":
			if err = e.configReport(arg, out); err != nil {
				fmt.Fprintln(out, safeField(err.Error()))
			}
		case "/logout":
			if arg != "" && arg != "--global" {
				fmt.Fprintln(out, "expected /logout [--global]")
				continue
			}
			e.leaveSession(id)
			ed.history = nil
			if err = logout(e.profile(), arg == "--global"); err != nil {
				printTurnError(out, err)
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
			auth, err := resolveAuth(opts, e.profile(), filepath.Join(e.Roots[0], ".agy-clone"))
			if err == nil {
				err = auth.save(e.profile(), opts.Global)
			}
			if err != nil {
				printTurnError(out, err)
				continue
			}
			e.leaveSession(id)
			ed.history = nil
			e.Auth, e.Client, e.Model = auth, auth.client(), auth.Model
			e.configureWindow()
			if err = e.saveState(id); err != nil {
				return err
			}
			if err = auth.status(out); err != nil {
				return err
			}
		case "/exit", "/quit":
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
		case "/usage", "/quota":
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
			fmt.Fprintln(out, safeField(e.Model))
		case "/effort":
			if slices.Contains([]string{"none", "low", "medium", "high", "xhigh", "max"}, arg) {
				e.Effort = arg
			}
			fmt.Fprintln(out, e.Effort)
		case "/compact":
			if err = e.runTurn(ctx, id, interrupt, func(turn context.Context) error { return e.compactReport(turn, id, arg, out) }); err != nil {
				printTurnError(out, err)
			}
		case "/btw":
			if err = e.runTurn(ctx, id, interrupt, func(turn context.Context) error { return e.btw(turn, id, arg, out) }); err != nil {
				printTurnError(out, err)
			}
		case "":
		default:
			if strings.HasPrefix(cmd, "//") {
				line = line[1:]
			} else if strings.HasPrefix(cmd, "/") && !e.canExpandSlash(id, line) {
				fmt.Fprintf(out, "Unknown command. Try %s or /help. Prefix with // to send as a message.\n", closest(cmd))
				continue
			}
			if colored(out) && os.Getenv("AGY_NO_STATUS") == "" {
				fmt.Fprintln(out, "Working… Ctrl+C to interrupt")
			}
			if err := e.runTurn(ctx, id, interrupt, func(turn context.Context) error { return e.streamTurn(turn, id, line, out) }); err != nil {
				printTurnError(out, err)
			}
		}
	}
}

func printTurnError(out io.Writer, err error) {
	if errors.Is(err, context.Canceled) {
		fmt.Fprintln(out, "Interrupted.")
		return
	}
	fmt.Fprintln(out, security.Redact(err.Error()))
}

func versionLine() string {
	return version.Version + " adds headless session filtering, opt-in terminal titles, depth-5 subagents, plugin auth/theme checks and MCP validation. Includes reviewed plugin hooks, safer edits, JSONC MCP configuration, per-session ACP directories and typed provider errors. Keeps Unicode clipboard support and stable x-session-id headers. Includes local --project and --new-project, safer permission grants, settings saves, plugin imports and session cancellation. Includes /teamwork multi-agent orchestration, Owl (/boost deepcoder/deepinvestigator), /review-agent, /grill-me, /learn, /goal continuation loop, /btw, /swarm board seq/mentions, local plugin lifecycle, multi-protocol responses API, and cache-aware compaction. Use /usage for local token totals."
}

func (e *Engine) printAgents(id string, out io.Writer) error {
	r := e.runtime(id)
	e.applyPluginAssets(r)
	public := append([]string{"general"}, r.Team.PublicAgentNames()...)
	fmt.Fprintln(out, strings.Join(public, ", "))
	if active := r.Team.Active(); len(active) > 0 {
		return json.NewEncoder(out).Encode(active)
	}
	return nil
}

func (e *Engine) swarmCommand(ctx context.Context, id, arg string, out io.Writer) error {
	arg = strings.TrimSpace(arg)
	r := e.runtime(id)
	if _, err := e.restore(id, r); err != nil {
		return err
	}
	r.Ask = e.Ask
	e.bindAgents(r)
	plan := harness.PlanExecute{Planning: e.Mode == "plan"}
	r.Authorize = func(name string, a tools.Args) error {
		if plan.Planning && (name == "read_board" || a.Action == "status" || a.Action == "models") {
			return nil
		}
		return e.authorize(&plan, name, a)
	}
	if !strings.HasPrefix(arg, "{") {
		action, rest, _ := strings.Cut(arg, " ")
		rest = strings.TrimSpace(rest)
		if strings.EqualFold(action, "board") {
			ba := tools.Args{}
			if rest != "" {
				p1, p2, _ := strings.Cut(rest, " ")
				if n, err := strconv.Atoi(p1); err == nil {
					ba.Since = n
				} else {
					ba.Channel = p1
					if n, err := strconv.Atoi(strings.TrimSpace(p2)); err == nil {
						ba.Since = n
					}
				}
			}
			raw, _ := json.Marshal(ba)
			v, err := r.Execute(ctx, "read_board", raw)
			if err != nil {
				return err
			}
			var posts []tools.Post
			if json.Unmarshal([]byte(v.Text), &posts) == nil {
				if len(posts) == 0 {
					fmt.Fprintln(out, "Board is empty.")
					return nil
				}
				for _, p := range posts {
					ch := p.Channel
					if ch == "" {
						ch = "dm"
					}
					fmt.Fprintf(out, "#%d [%s] %s: %s\n", p.Seq, ch, p.From, security.Redact(p.Message))
				}
				return nil
			}
			fmt.Fprintln(out, security.Redact(v.Text))
			return nil
		}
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
		abs, err := filepath.Abs(security.ExpandHome(strings.Trim(dir, `"`)))
		if err != nil {
			return nil, fmt.Errorf("invalid --add-dir %q: %w", dir, err)
		}
		if paths[abs] {
			continue
		}
		paths[abs] = true
		st, err := os.Stat(abs)
		if os.IsNotExist(err) || err == nil && !st.IsDir() {
			fmt.Fprintf(stderr, "warning: skipping --add-dir %q (missing or not a directory)\n", security.Redact(abs))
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

func (e *Engine) manageConversations(args []string, defaultID string, out io.Writer) error {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = args[0]
		args = args[1:]
	}
	var dry, undo, deleteBackups bool
	limit := 0
	sortOrder := "age"
	var ids []string
	for i := 0; i < len(args); i++ {
		s := args[i]
		if !strings.HasPrefix(s, "-") {
			ids = append(ids, s)
			continue
		}
		key, val, eq := strings.Cut(strings.TrimLeft(s, "-"), "=")
		next := func() (string, error) {
			if eq {
				return val, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("missing value for %s", s)
			}
			i++
			return args[i], nil
		}
		switch key {
		case "dry-run":
			dry = true
		case "undo":
			undo = true
		case "delete-backups":
			deleteBackups = true
		case "y", "yes":
		case "limit":
			v, err := next()
			if err != nil {
				return err
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return errors.New("expected non-negative --limit")
			}
			limit = n
		case "sort":
			v, err := next()
			if err != nil {
				return err
			}
			if v != "size" && v != "age" {
				return errors.New("expected --sort size or age")
			}
			sortOrder = v
		default:
			return fmt.Errorf("unknown conversations flag %s", s)
		}
	}
	switch sub {
	case "list":
		all, err := e.Manager.Store.List()
		if err != nil {
			return err
		}
		if sortOrder == "size" {
			sizes := map[string]int64{}
			for _, id := range all {
				sz, _, _ := e.Manager.Store.Size(id)
				sizes[id] = sz
			}
			sort.SliceStable(all, func(i, j int) bool { return sizes[all[i]] > sizes[all[j]] })
		}
		if limit > 0 && limit < len(all) {
			all = all[:limit]
		}
		for _, id := range all {
			fmt.Fprintln(out, id)
		}
		return nil
	case "compact":
		if deleteBackups {
			if len(ids) == 0 {
				var err error
				ids, err = e.Manager.Store.List()
				if err != nil {
					return err
				}
			}
			for _, id := range ids {
				if err := e.Manager.Store.DeleteBackup(id); err != nil {
					return err
				}
				fmt.Fprintln(out, "deleted backup", id)
			}
			return nil
		}
		id := defaultID
		if len(ids) > 0 {
			id = ids[0]
		}
		if id == "" {
			all, err := e.Manager.Store.List()
			if err != nil {
				return err
			}
			if len(all) > 0 {
				id = all[0]
			}
		}
		msg, err := e.Manager.Store.Compact(id, dry, undo)
		if err == nil {
			fmt.Fprintln(out, msg)
		}
		return err
	case "clean":
		if len(ids) == 0 && defaultID != "" {
			ids = []string{defaultID}
		}
		if len(ids) == 0 {
			return errors.New("expected conversation ID(s) to clean")
		}
		for _, id := range ids {
			if dry {
				fmt.Fprintln(out, "would delete", id)
				continue
			}
			if err := e.Manager.Store.Delete(id); err != nil {
				return err
			}
			fmt.Fprintln(out, "deleted", id)
		}
		return nil
	default:
		return errors.New("expected list, clean or compact")
	}
}
