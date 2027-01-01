package app

import (
	"agy/internal/security"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
)

type titleSetting struct {
	Status  bool   `json:"agentStatus"`
	Session bool   `json:"sessionName"`
	Project bool   `json:"project"`
	Command string `json:"command,omitempty"`
}

func (v titleSetting) enabled() bool { return v.Status || v.Session || v.Project || v.Command != "" }
func (v *titleSetting) UnmarshalJSON(raw []byte) error {
	*v = titleSetting{}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	var parts []string
	switch raw[0] {
	case '{':
		var opt struct {
			AgentStatus, Status, SessionName, Session, Project bool
			Command                                            string
			Enabled                                            *bool
		}
		if err := json.Unmarshal(raw, &opt); err != nil {
			return err
		}
		if opt.Enabled != nil && !*opt.Enabled {
			return nil
		}
		*v = titleSetting{opt.Status || opt.AgentStatus, opt.Session || opt.SessionName, opt.Project, opt.Command}
		if opt.Enabled != nil && !v.enabled() {
			*v = titleSetting{true, true, true, ""}
		}
		return nil
	case '[':
		if err := json.Unmarshal(raw, &parts); err != nil {
			return err
		}
	default:
		var str string
		if json.Unmarshal(raw, &str) != nil {
			str = string(raw)
		}
		parts = strings.Split(str, ",")
	}
	for _, part := range parts {
		switch strings.ToLower(strings.NewReplacer("_", "", "-", "", " ", "").Replace(part)) {
		case "false", "off", "null", "":
		case "true", "on", "all":
			*v = titleSetting{true, true, true, ""}
		case "agentstatus", "status":
			v.Status = true
		case "sessionname", "session", "title":
			v.Session = true
		case "project":
			v.Project = true
		default:
			return errors.New("terminalTitle expects off, on or a selection of status, session, project")
		}
	}
	return nil
}

func (e *Engine) configReport(arg string, out io.Writer) error {
	name, value, _ := strings.Cut(strings.TrimSpace(arg), " ")
	if name != "" {
		switch strings.ToLower(name) {
		case "showheadlesssessions":
			value = strings.ToLower(strings.TrimSpace(value))
			if !slices.Contains([]string{"on", "off", "true", "false"}, value) {
				return errors.New("use /config showHeadlessSessions on|off")
			}
			enabled := value == "on" || value == "true"
			if err := e.saveSetting("showHeadlessSessions", enabled); err != nil {
				return err
			}
			e.Config.ShowHeadlessSessions = &enabled
		case "terminaltitle":
			if value == "" {
				return errors.New("use /config terminalTitle on|off|status,session,project")
			}
			var title titleSetting
			raw, _ := json.Marshal(value)
			if err := json.Unmarshal(raw, &title); err != nil {
				return err
			}
			title.Command = e.Config.TerminalTitle.Command
			if err := e.saveSetting("terminalTitle", title); err != nil {
				return err
			}
			e.Config.TerminalTitle = title
		default:
			return errors.New("expected showHeadlessSessions or terminalTitle")
		}
	}
	current := e.Auth
	current.Model = e.Model
	info := current.report()
	info["sandbox"] = e.Sandbox || e.Mode == "auto"
	info["showHeadlessSessions"] = permitted(e.Config.ShowHeadlessSessions)
	title := e.Config.TerminalTitle
	title.Command = ""
	info["terminalTitle"] = title
	return json.NewEncoder(out).Encode(info)
}

func (e *Engine) scriptInfo(id, state string) object {
	display := e.Model
	if strings.EqualFold(e.Model, e.Config.Model) {
		display = first(e.Config.ModelDisplayName, e.Model)
	}
	model := object{"id": first(e.Model, display), "display_name": display, "effort": e.Effort}
	return object{"session_id": id, "cwd": e.Roots[0], "model": model, "mode": e.Mode, "status": state, "sandbox": e.Sandbox || e.Mode == "auto", "vcs": object{"branch": branch(e.Roots[0])}}
}

func (e *Engine) terminalTitle(ctx context.Context, id, state string) string {
	cfg := e.Config.TerminalTitle
	if cmd := first(e.Config.TitleLine.Command, cfg.Command); cmd != "" {
		if e.titlePaused {
			return ""
		}
		value, err := e.runStatusCommand(ctx, id, cmd, state)
		if err != nil {
			return ""
		}
		return value
	}
	parts := []string{}
	if cfg.Status {
		parts = append(parts, state)
	}
	if cfg.Session {
		parts = append(parts, first(e.sessionTitle(id), "untitled"))
	}
	if cfg.Project {
		parts = append(parts, first(e.Project, filepath.Base(e.Roots[0])))
	}
	return strings.Join(parts, " · ")
}

// Use the terminal title stack so changing a session or leaving the REPL
// restores the prior title. Never send OSC to redirected output.
func (e *Engine) updateTitle(ctx context.Context, out io.Writer, id, state string, active *bool) {
	if !colored(out) || !e.interactiveText() {
		return
	}
	title := []rune(safeField(security.Redact(e.terminalTitle(ctx, id, state))))
	if len(title) == 0 {
		if *active {
			fmt.Fprint(out, "\x1b[23;0t")
			*active = false
		}
		return
	}
	if !*active {
		fmt.Fprint(out, "\x1b[22;0t")
		*active = true
	}
	fmt.Fprintf(out, "\x1b]0;%s\x07", string(title[:min(200, len(title))]))
}
