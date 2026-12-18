package toolclassify

import (
	"path/filepath"
	"strings"
)

type Effect uint8

const (
	LocalRead Effect = iota
	ExternalRead
	WorkspaceEdit
	ControlEdit
	Irreversible
	Outbound
)

func Classify(name, path string) Effect {
	switch name {
	case "write_file", "edit_file":
		file := strings.ToLower(filepath.Base(path))
		normalized := "/" + strings.ToLower(filepath.ToSlash(filepath.Clean(path)))
		if file == "skill.md" || file == "agents.md" || file == "gemini.md" || file == "settings.json" || strings.HasPrefix(file, ".") || strings.Contains(normalized, "/rules/") || strings.Contains(normalized, "/.git/") {
			return ControlEdit
		}
		return WorkspaceEdit
	case "read_url", "list_mcp_prompts", "get_mcp_prompt", "list_mcp_tools", "list_resources", "read_resource", "search_web", "search_marketplace", "webview_browser":
		return ExternalRead
	case "run_command", "run_workflow", "memory_delete", "memory_write", "invoke_subagent", "swarm", "manage_task", "desktop", "schedule":
		return Irreversible
	case "send_message", "post_message", "call_mcp_tool", "generate_image":
		return Outbound
	default:
		return LocalRead
	}
}
