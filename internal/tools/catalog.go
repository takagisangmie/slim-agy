package tools

import (
	"agy/internal/provider"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Core order is part of the prompt cache prefix. Never sort a combined list.
var coreNames = []string{
	"read_file", "list_directory", "search_files", "edit_file", "write_file",
	"run_command", "manage_task", "run_workflow", "update_steps", "finish", "load_tools",
}

var groups = map[string][]string{
	"search":       {"grep_search"},
	"artifacts":    {"read_artifact", "write_artifact"},
	"plan":         {"enter_plan_mode", "exit_plan_mode"},
	"subagent":     {"define_subagent", "invoke_subagent", "manage_subagents"},
	"swarm":        {"swarm", "swarm_wait", "send_message", "post_message", "read_board"},
	"web":          {"read_url"},
	"mcp":          {"list_plugin_accounts", "list_mcp_prompts", "get_mcp_prompt", "list_mcp_tools", "list_resources", "read_resource", "call_mcp_tool"},
	"ask_question": {"ask_question", "ask_custom_permission"},
	"memory":       {"memory_read", "memory_search", "memory_write", "memory_delete"},
	"remote":       {"search_web", "search_marketplace", "webview_browser", "desktop", "generate_image"},
	"extras":       {"search_transcript", "computer_sandbox_read", "schedule", "update_focus", "submit_verdict"},
}

var groupOrder = []string{"search", "artifacts", "plan", "subagent", "swarm", "mcp", "web", "ask_question", "memory", "remote", "extras"}

// Schemas only materializes the selected definitions. Dispatch still uses the
// complete permission-filtered registry, including for calls in saved history.
func (r *Runtime) Schemas(reg Registry, planning bool) []provider.Tool {
	names := slices.Clone(coreNames)
	selected := r.ToolGroups
	if planning {
		selected = allGroups(selected)
	}
	for _, g := range selected {
		names = append(names, groups[g]...)
	}
	return reg.schemas(names, planning, r.Remote)
}

func allGroups(previous []string) []string {
	selected := slices.Clone(previous)
	for _, g := range groupOrder {
		if !slices.Contains(selected, g) {
			selected = append(selected, g)
		}
	}
	return selected
}

// EnableAllGroups is a CLI override and does not persist to the conversation.
func (r *Runtime) EnableAllGroups() { r.ToolGroups = allGroups(r.ToolGroups) }

func (r *Runtime) loadTools(a Args) (Result, error) {
	requested := a.Groups
	if a.Group != "" {
		requested = append(slices.Clip(requested), a.Group)
	}
	if len(requested) == 0 {
		return Result{}, errors.New("load_tools needs a non-empty groups array")
	}
	add := map[string]bool{}
	for _, g := range requested {
		g = strings.ToLower(strings.TrimSpace(g))
		switch g {
		case "worktree", "git", "subagents":
			g = "subagent"
		case "ask", "questions":
			g = "ask_question"
		case "all":
			for _, name := range groupOrder {
				add[name] = true
			}
			continue
		}
		if _, ok := groups[g]; !ok {
			return Result{}, fmt.Errorf("unknown tool group %q", g)
		}
		add[g] = true
	}
	// Canonicalize one request, preserving every previous activation as a prefix.
	next := slices.Clone(r.ToolGroups)
	for _, g := range groupOrder {
		if add[g] && !slices.Contains(next, g) {
			next = append(next, g)
		}
	}
	if len(next) != len(r.ToolGroups) {
		if r.Record != nil {
			if err := r.Record("tool_groups", next); err != nil {
				return Result{}, err
			}
		}
		r.ToolGroups = next
	}
	return text("Enabled groups (subject to permissions and configuration): " + strings.Join(next, ", ")), nil
}
