package app

import (
	"agy/internal/plugins"
	"agy/internal/security"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

func (e *Engine) managePlugins(args []string, out io.Writer) error {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = strings.ToLower(args[0])
		args = args[1:]
	}
	jsonOut := e.JSONOut
	strict := false
	customName := ""
	var rest []string
	for i := 0; i < len(args); i++ {
		s := args[i]
		if !strings.HasPrefix(s, "-") {
			rest = append(rest, s)
			continue
		}
		key, val, eq := strings.Cut(strings.TrimLeft(s, "-"), "=")
		switch key {
		case "json":
			jsonOut = true
		case "strict":
			strict = true
		case "name":
			if eq {
				customName = val
			} else if i+1 < len(args) {
				i++
				customName = args[i]
			} else {
				return errors.New("missing value for --name")
			}
		case "y", "yes", "force":
		default:
			return fmt.Errorf("unknown plugin flag %s", s)
		}
	}

	switch sub {
	case "list", "ls":
		list := plugins.Discover(e.profile(), e.Roots)
		if jsonOut {
			return json.NewEncoder(out).Encode(list)
		}
		if len(list) == 0 {
			fmt.Fprintln(out, "No plugins installed.")
			return nil
		}
		for _, p := range list {
			state := "enabled"
			if !p.Enabled {
				state = "disabled"
			}
			fmt.Fprintf(out, "%s (%s) [%s] skills=%d rules=%d agents=%d workflows=%d hooks=%v mcp=%d %s\n",
				p.Name, p.Format, state, p.SkillsCount, p.RulesCount, p.AgentsCount, p.Workflows, p.HasHooks, len(p.MCPServers), security.Redact(p.Path))
		}
		return nil
	case "install", "add":
		if len(rest) == 0 {
			return errors.New("usage: plugin install <path|zip|git-url> [--name NAME]")
		}
		p, err := plugins.Install(e.profile(), rest[0], customName)
		if err != nil {
			return err
		}
		e.invalidateEnvironmentCache()
		if jsonOut {
			return json.NewEncoder(out).Encode(p)
		}
		fmt.Fprintf(out, "Installed plugin %s -> %s\n", p.Name, security.Redact(p.Path))
		return nil
	case "uninstall", "remove", "rm":
		if len(rest) == 0 {
			return errors.New("usage: plugin uninstall <name>")
		}
		if err := plugins.Uninstall(e.profile(), rest[0]); err != nil {
			return err
		}
		e.invalidateEnvironmentCache()
		fmt.Fprintf(out, "Uninstalled plugin %s.\n", rest[0])
		return nil
	case "enable":
		if len(rest) == 0 {
			return errors.New("usage: plugin enable <name>")
		}
		if err := plugins.SetEnabled(e.profile(), rest[0], true); err != nil {
			return err
		}
		e.invalidateEnvironmentCache()
		fmt.Fprintf(out, "Enabled plugin %s.\n", rest[0])
		return nil
	case "disable":
		if len(rest) == 0 {
			return errors.New("usage: plugin disable <name>")
		}
		if err := plugins.SetEnabled(e.profile(), rest[0], false); err != nil {
			return err
		}
		e.invalidateEnvironmentCache()
		fmt.Fprintf(out, "Disabled plugin %s.\n", rest[0])
		return nil
	case "import":
		if len(rest) == 0 {
			return errors.New("usage: plugin import <claude|gemini> [source-dir]")
		}
		srcDir := ""
		if len(rest) > 1 {
			srcDir = rest[1]
		}
		imported, err := plugins.ImportFrom(e.profile(), rest[0], srcDir)
		if err != nil {
			return err
		}
		e.invalidateEnvironmentCache()
		if jsonOut {
			return json.NewEncoder(out).Encode(imported)
		}
		fmt.Fprintf(out, "Imported %d plugin(s) from %s.\n", len(imported), rest[0])
		return nil
	case "validate":
		target := e.Roots[0]
		if len(rest) > 0 {
			target = rest[0]
		}
		rep := plugins.Validate(target, strict)
		if jsonOut {
			if err := json.NewEncoder(out).Encode(rep); err != nil {
				return err
			}
			if !rep.Valid {
				return errors.New("plugin validation failed")
			}
			return nil
		}
		status := "VALID"
		if !rep.Valid {
			status = "INVALID"
		}
		fmt.Fprintf(out, "%s %s (%s)\n", status, security.Redact(rep.Path), rep.Format)
		for _, w := range rep.Warnings {
			fmt.Fprintln(out, "warning:", w)
		}
		for _, eMsg := range rep.Errors {
			fmt.Fprintln(out, "error:", eMsg)
		}
		if !rep.Valid {
			return errors.New("plugin validation failed")
		}
		return nil
	default:
		return errors.New("expected plugin list, install, uninstall, enable, disable, import or validate")
	}
}

func (e *Engine) invalidateEnvironmentCache() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.headers = nil
	if e.Manager != nil {
		for _, r := range e.sessions {
			r.CloseMCP()
		}
		e.refreshPluginServers()
	}
}
