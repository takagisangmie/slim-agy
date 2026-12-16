package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

type Handler struct{ Type, Command, Prompt string }
type Invoke func(context.Context, string, string) (string, error)
type Hooks struct {
	Events          map[string][]Handler
	Command, Prompt Invoke
}

var Events = []string{"SessionStart", "UserPromptSubmit", "PreInvocation", "PreToolUse", "PostToolUse", "PostInvocation", "Stop"}

func (h Hooks) Run(ctx context.Context, name string, v any) error {
	raw, e := json.Marshal(map[string]any{"event": name, "data": v})
	if e != nil {
		return e
	}
	for _, handler := range h.Events[name] {
		var fn Invoke
		var target string
		switch handler.Type {
		case "command":
			fn, target = h.Command, handler.Command
		case "prompt":
			fn, target = h.Prompt, handler.Prompt
		}
		if fn == nil || target == "" {
			return errors.New("invalid hook handler")
		}
		output, e := fn(ctx, target, string(raw))
		if e != nil {
			return e
		}
		var result struct{ Decision, Reason string }
		if json.Unmarshal([]byte(output), &result) == nil && (result.Decision == "deny" || result.Decision == "block") {
			return errors.New("hook blocked " + name + " " + result.Reason)
		}
		if strings.EqualFold(strings.TrimSpace(output), "deny") {
			return errors.New("hook blocked " + name)
		}
	}
	return nil
}
