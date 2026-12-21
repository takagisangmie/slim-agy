package app

import (
	"agy/internal/security"
	"agy/internal/tools"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
)

type approvalStore struct {
	mu       sync.Mutex
	approved map[[32]byte]bool
}

func (s *approvalStore) reset() { s.mu.Lock(); defer s.mu.Unlock(); s.approved = nil }

func (e *Engine) review(name string, a tools.Args, msg string, manual bool) error {
	return e.reviewRequest(name, a, msg, manual, security.Resource{}, false)
}

func (e *Engine) hasApproval(res security.Resource) bool {
	e.approvals.mu.Lock()
	defer e.approvals.mu.Unlock()
	for _, raw := range e.Config.ExactApprovals {
		g, err := security.ParseGrant(security.Allow, raw)
		if err == nil && g.Action == res.Action && g.Target == res.Target && security.ValidateGrant(g, security.Resource{Action: res.Action, Target: res.Target, RequireExactMatch: true}) == nil {
			return true
		}
	}
	return false
}
func (e *Engine) reviewRequest(name string, a tools.Args, msg string, manual bool, res security.Resource, persist bool) error {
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

	suggestion := res.Target
	if name == "run_command" {
		suggestion = security.CommandSuggestion(suggestion)
	}
	if persist {
		prompt = fmt.Sprintf("[a] always allow exact %s(%s)\n%s", res.Action, suggestion, prompt)
	}
	answer, err := e.Ask(plain(security.Redact(prompt)))
	if err != nil {
		return err
	}
	choice, rest, _ := strings.Cut(strings.TrimSpace(answer), " ")
	switch strings.ToLower(choice) {
	case "a", "always":
		if !persist {
			return errors.New("persistent approval unavailable for this request")
		}
		res.RequireExactMatch = true
		if rest == "" {
			rest = res.Action + "(" + res.Target + ")"
		}
		g, err := security.ParseGrant(security.Allow, rest)
		if err != nil {
			return err
		}
		if err = security.ValidateGrant(g, res); err != nil {
			return err
		}
		if security.Redact(rest) != rest {
			return errors.New("cannot persist sensitive arguments")
		}
		// Only the selected rule may be promoted from this invocation.
		disk := &Engine{State: e.State}
		if err = disk.loadSettings(); err != nil {
			return err
		}
		list := disk.Config.ExactApprovals
		if !slices.Contains(list, rest) {
			if err = e.saveSetting("exactApprovals", append(list, rest)); err != nil {
				return err
			}
		}
		if !slices.Contains(e.Config.ExactApprovals, rest) {
			e.Config.ExactApprovals = append(slices.Clone(e.Config.ExactApprovals), rest)
		}
		if g.Action != res.Action {
			return errors.New("read permission saved, write declined")
		}
		return nil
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
