package hooks

import (
	"agy/internal/provider"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
)

type Handler struct{ Type, Command, Prompt, Matcher string }

func (h Handler) Validate() error {
	if h.Matcher != "" && h.Matcher != "*" {
		_, err := regexp.Compile("^(?:" + h.Matcher + ")$")
		return err
	}
	return nil
}

type Invoke func(context.Context, string, string) (string, error)
type Hooks struct {
	Events          map[string][]Handler
	Command, Prompt Invoke
}

var Events = []string{"SessionStart", "UserPromptSubmit", "PreInvocation", "PreToolUse", "PostToolUse", "PostInvocation", "Stop"}

func (h Hooks) Run(ctx context.Context, name string, v any) error {
	for _, handler := range h.Events[name] {
		if err := ctx.Err(); err != nil {
			return err
		}
		payload := map[string]any{"event": name, "hook_event_name": name, "data": v}
		call, _ := v.(*provider.Block)
		var tool string
		if call != nil {
			tool = call.Name
			payload["tool_input"] = call.Input
			payload["tool_args"] = call.Input
		}
		if data, ok := v.(map[string]any); ok {
			tool, _ = data["name"].(string)
		}
		if tool != "" {
			payload["tool_name"] = tool
			if handler.Matcher != "" && handler.Matcher != "*" {
				hit, err := regexp.MatchString("^(?:"+handler.Matcher+")$", tool)
				if err != nil {
					return err
				}
				if !hit {
					continue
				}
			}
		}
		raw, e := json.Marshal(payload)
		if e != nil {
			return e
		}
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
		var result struct {
			Decision, Reason, PermissionDecision string
			UpdatedInput, ToolArgs               json.RawMessage
			Args                                 json.RawMessage `json:"tool_args"`
			Specific                             struct {
				UpdatedInput       json.RawMessage
				PermissionDecision string
			} `json:"hookSpecificOutput"`
		}
		_ = json.Unmarshal([]byte(output), &result)
		if result.Decision == "deny" || result.Decision == "block" || result.PermissionDecision == "deny" || result.Specific.PermissionDecision == "deny" {
			return errors.New("hook blocked " + name + " " + result.Reason)
		}
		if call != nil && name == "PreToolUse" {
			for _, updated := range []json.RawMessage{result.Specific.UpdatedInput, result.UpdatedInput, result.ToolArgs, result.Args} {
				if len(updated) == 0 {
					continue
				}
				if updated[0] != '{' {
					return errors.New("PreToolUse expected an input object")
				}
				call.Input = updated
				break
			}
		}
		if strings.EqualFold(strings.TrimSpace(output), "deny") {
			return errors.New("hook blocked " + name)
		}
	}
	return nil
}
