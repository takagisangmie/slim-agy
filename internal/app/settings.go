package app

import (
	"agy/internal/cascade"
	"agy/internal/configfile"
	"agy/internal/hooks"
	"agy/internal/security"
	"agy/internal/tools"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func readRegular(path string) ([]byte, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("expected regular configuration file")
	}
	return configfile.Read(path)
}

func (e *Engine) settingsPath() string { return filepath.Join(e.State, "settings.json") }

func (e *Engine) loadSettings() error {
	path := e.settingsPath()
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return nil
	}
	b, err := readRegular(path)
	if err != nil {
		return fmt.Errorf("read settings.json: %w", err)
	}
	if err = decodeSettings(b, &e.Config); err != nil {
		return fmt.Errorf("invalid settings.json: %w", err)
	}
	for _, cmd := range e.Config.Permissions.CommandAllow {
		if err := security.ValidateGrant(security.Grant{Action: "command", Target: cmd, Access: security.Allow}, security.Resource{}); err != nil {
			return err
		}
	}
	for _, rule := range e.Config.Permissions.Allow {
		g, err := security.ParseGrant(security.Allow, rule)
		if err != nil {
			return err
		}
		if err = security.ValidateGrant(g, security.Resource{}); err != nil {
			return err
		}
	}
	return nil
}

// Mutate only the requested field. --settings remains an ephemeral overlay.
func (e *Engine) saveSetting(key string, value any) error {
	if e.State == "" {
		return errors.New("missing project state")
	}
	path := e.settingsPath()
	mode := os.FileMode(0600)
	fields := map[string]json.RawMessage{}
	if link, err := os.Lstat(path); !os.IsNotExist(err) {
		if err != nil {
			return err
		}
		// Resolve the leaf before rename so a file symlink survives. The OS
		// follows parent directories and Windows junctions for both operations.
		if link.Mode()&os.ModeSymlink != 0 {
			path, err = filepath.EvalSymlinks(path)
			if err != nil {
				return err
			}
		}
		st, err := os.Stat(path)
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			return errors.New("settings target is not a regular file")
		}
		mode = st.Mode().Perm()
		b, err := configfile.Read(path)
		if err != nil {
			return err
		}
		if err = configfile.Decode(b, &fields); err != nil || fields == nil {
			return errors.New("invalid settings.json")
		}
	}
	for k := range fields {
		if strings.EqualFold(strings.ReplaceAll(k, "_", ""), key) {
			delete(fields, k)
		}
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	fields[key] = raw
	data, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return err
	}
	return cascade.AtomicMode(path, append(data, '\n'), mode)
}

func (e *Engine) saveHooks(arg string) error {
	if e.Mode == "plan" {
		return errors.New("plan mode is read-only")
	}
	raw, ok := strings.CutPrefix(strings.TrimSpace(arg), "set ")
	if !ok {
		return errors.New("usage: /hooks set JSON")
	}
	var set map[string][]hooks.Handler
	if json.Unmarshal([]byte(raw), &set) != nil || set == nil {
		return errors.New("expected hooks JSON object")
	}
	for name, list := range set {
		if !slices.Contains(hooks.Events, name) {
			return fmt.Errorf("unknown hook event %q", name)
		}
		for _, h := range list {
			if !(h.Type == "command" && h.Command != "" || h.Type == "prompt" && h.Prompt != "") {
				return errors.New("invalid hook handler")
			}
		}
	}
	if err := e.saveSetting("hooks", set); err != nil {
		return fmt.Errorf("could not save hooks: %w", err)
	}
	e.Config.Hooks = set
	return nil
}

func (e *Engine) statusLine(ctx context.Context, id string) (string, error) {
	line := e.Config.StatusLine.Command
	if line == "" || e.Sandbox || e.Mode != "accept-edits" || !e.Admin.tool("run_command") {
		return "", nil
	}
	// Run only explicitly configured local commands, honoring deny and ask.
	res := security.Resource{Action: "command", Target: line, Shell: tools.ShellPath()}
	if e.Grants.DecideWithFallback(res, security.Allow) != security.Allow {
		return "", nil
	}
	run, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	r := tools.New(e.Manager, id, e.State, e.Roots)
	r.Record = nil
	info := object{"session_id": id, "cwd": e.Roots[0], "model": e.Model, "mode": e.Mode, "sandbox": e.Sandbox || e.Mode == "auto", "vcs": object{"branch": branch(e.Roots[0])}}
	if cascade.ValidID(id) {
		for _, file := range []string{"wal.jsonl", "snapshot.json"} {
			p := filepath.Join(e.Manager.Store.Root, id, file)
			if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() {
				info["transcript_path"] = p
				break
			}
		}
	}
	input, _ := json.Marshal(info)
	raw, _ := json.Marshal(tools.Args{CommandLine: line, Sync: true, Input: string(input) + "\n"})
	v, err := r.Execute(run, "run_command", raw)
	if err != nil {
		return "", err
	}
	_, body, _ := strings.Cut(v.Text, "\n")
	return safeField(strings.TrimRight(body, "\r\n")), nil
}
