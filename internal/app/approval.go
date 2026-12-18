package app

import (
	"agy/internal/security"
	"agy/internal/tools"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
)

type approvalStore struct {
	mu       sync.Mutex
	approved map[[32]byte]bool
}

func (s *approvalStore) reset() { s.mu.Lock(); defer s.mu.Unlock(); s.approved = nil }

func (e *Engine) review(name string, a tools.Args, msg string, manual bool) error {
	store := &e.approvals
	store.mu.Lock()
	defer store.mu.Unlock()
	dir := "."
	if len(e.Roots) > 0 {
		dir = e.Roots[0]
	}
	if a.Cwd != "" {
		dir = a.Cwd
	}
	scope := "exact arguments"
	detail := a.Path
	var identity any = a
	switch name {
	case "list_mcp_tools", "list_mcp_prompts", "list_resources", "read_resource", "get_mcp_prompt":
		scope = "read-only MCP access to " + a.Server
		identity = []string{"read", a.Server, e.Config.Remote[a.Server]}
		detail = a.Server + " " + a.URI + " " + a.Name
		name = "MCP read"
	case "call_mcp_tool":
		scope = "MCP tool " + a.Server + "/" + a.Tool
		identity = []string{a.Server, e.Config.Remote[a.Server], a.Tool}
		raw, _ := json.Marshal(a.Arguments)
		detail = a.Server + "/" + a.Tool + " " + string(raw)
	case "run_command":
		detail = a.CommandLine
	case "run_workflow":
		detail = a.ScriptPath + " " + a.Script
	case "read_url":
		detail = a.URL
	case "write_file":
		detail = fmt.Sprintf("%s (%d bytes, overwrite=%t)", a.Path, len(a.Content), a.Overwrite)
	case "edit_file":
		detail = fmt.Sprintf("%s (%d edits) %s -> %s", a.Path, len(a.Edits), a.Target, a.Replacement)
	}
	raw, _ := json.Marshal([]any{name, dir, manual, identity})
	key := sha256.Sum256(raw)
	if store.approved[key] {
		return nil
	}
	if store.approved == nil {
		store.approved = map[[32]byte]bool{}
	}
	prompt := fmt.Sprintf("%s\n%s %s in %s\n[y] once / [s] session (%s) / [e] edit / [n reason] deny > ", msg, name, tools.Preview(detail), dir, scope)
	answer, err := e.Ask(plain(security.Redact(prompt)))
	if err != nil {
		return err
	}
	choice, rest, _ := strings.Cut(strings.TrimSpace(answer), " ")
	switch strings.ToLower(choice) {
	case "y", "yes":
		return nil
	case "s", "session":
		store.approved[key] = true
		return nil
	case "e", "edit":
		if rest == "" {
			label := "Replacement arguments (JSON object)> "
			if name == "run_command" {
				label = "New command or JSON arguments> "
			}
			rest, err = e.Ask(label)
			if err != nil {
				return err
			}
		}
		if strings.TrimSpace(rest) == "" {
			return errors.New("edit cancelled")
		}
		replacement := json.RawMessage(rest)
		if name == "run_command" && !strings.HasPrefix(strings.TrimSpace(rest), "{") {
			a.CommandLine = rest
			replacement, err = json.Marshal(a)
			if err != nil {
				return err
			}
		}
		if _, err = tools.Decode(replacement); err != nil {
			return errors.New("invalid replacement arguments")
		}
		return &tools.EditRequest{Input: replacement}
	default:
		if rest != "" {
			return errors.New("approval declined: " + security.Redact(rest))
		}
		return errors.New("approval declined")
	}
}
