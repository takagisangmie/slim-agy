package app

import (
	"agy/internal/configfile"
	"agy/internal/tools"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// This policy is loaded separately from user settings and is inherited by workers.
// A nil boolean or server list means that no additional restriction was supplied.
type adminSettings struct {
	Agents struct {
		Enabled, AllowSubagents, AllowSwarm, SubagentsEnabled, SwarmEnabled *bool
		DisableSubagents, DisableSwarm                                      bool
		MaxDepth, MaxNestingDepth                                           *int
	} `json:"agentControls"`
	MCP struct {
		Enabled        *bool
		Disabled       bool
		AllowedServers []string
	} `json:"mcpControls"`
	Features map[string]bool `json:"featureControls"`
}

func loadAdmin() (adminSettings, error) {
	var policy adminSettings
	path := os.Getenv("AGY_ADMIN_SETTINGS")
	if path == "" {
		var paths []string
		if dir, err := os.UserConfigDir(); err == nil {
			paths = append(paths, filepath.Join(dir, "slim-agy", "admin_settings.json"))
		}
		if home, err := os.UserHomeDir(); err == nil {
			paths = append(paths, filepath.Join(home, ".agy-clone", "admin_settings.json"))
		}
		for _, p := range paths {
			if _, err := os.Lstat(p); !os.IsNotExist(err) {
				path = p
				break
			}
		}
		if path == "" {
			return policy, nil
		}
	}
	data, err := configfile.Read(path)
	if err != nil {
		return policy, fmt.Errorf("cannot read admin_settings.json: %w", err)
	}
	raw := strings.TrimSpace(strings.TrimPrefix(string(data), "\uFEFF"))
	if !strings.HasPrefix(raw, "{") || json.Unmarshal([]byte(raw), &policy) != nil {
		return adminSettings{}, errors.New("invalid admin_settings.json")
	}
	for _, limit := range []*int{policy.Agents.MaxDepth, policy.Agents.MaxNestingDepth} {
		if limit != nil && *limit < 0 {
			return adminSettings{}, errors.New("invalid admin_settings.json: negative agent depth")
		}
	}
	return policy, nil
}

func (p adminSettings) feature(name string) bool {
	norm := func(s string) string { return strings.ToLower(strings.ReplaceAll(s, "_", "")) }
	name = norm(name)
	for k, v := range p.Features {
		key := norm(k)
		if !v && (key == name || key == name+"enabled" || key == "enable"+name) {
			return false
		}
	}
	return true
}
func permitted(v *bool) bool { return v == nil || *v }
func (p adminSettings) agentsEnabled() bool {
	a := p.Agents
	return permitted(a.Enabled) && permitted(a.AllowSubagents) && permitted(a.SubagentsEnabled) && !a.DisableSubagents && p.feature("subagents") && p.feature("agents") && p.depth(tools.DefaultDepth) > 0
}
func (p adminSettings) depth(configured int) int {
	for _, n := range []*int{p.Agents.MaxDepth, p.Agents.MaxNestingDepth} {
		if n == nil {
			continue
		}
		if configured == 0 {
			configured = tools.DefaultDepth
		}
		configured = min(configured, *n)
		if configured == 0 {
			return 0
		}
	}
	return configured
}
func (p adminSettings) mcpEnabled() bool {
	return permitted(p.MCP.Enabled) && !p.MCP.Disabled && p.feature("mcp")
}
func (p adminSettings) server(name string) bool {
	return p.mcpEnabled() && (p.MCP.AllowedServers == nil || slices.Contains(p.MCP.AllowedServers, name))
}
func (p adminSettings) tool(name string) bool {
	if !p.feature(name) {
		return false
	}
	switch name {
	case "invoke_subagent", "define_subagent", "manage_subagents":
		return p.agentsEnabled()
	case "swarm", "swarm_wait", "send_message", "post_message", "read_board":
		return p.agentsEnabled() && permitted(p.Agents.AllowSwarm) && permitted(p.Agents.SwarmEnabled) && !p.Agents.DisableSwarm && p.feature("swarm")
	case "list_mcp_prompts", "get_mcp_prompt", "list_mcp_tools", "call_mcp_tool", "list_resources", "read_resource", "list_plugin_accounts":
		return p.mcpEnabled() && (p.MCP.AllowedServers == nil || len(p.MCP.AllowedServers) > 0)
	case "read_artifact", "write_artifact":
		return p.feature("artifacts")
	case "grep_search":
		return p.feature("search_files")
	case "read_url":
		return p.feature("web")
	case "run_command":
		return p.feature("shell")
	case "run_workflow":
		return p.feature("workflows")
	case "memory_read", "memory_search", "memory_write", "memory_delete":
		return p.feature("memory")
	}
	return true
}

func (p adminSettings) apply(r *tools.Runtime, config Settings) {
	r.MaxDepth = p.depth(config.MaxNestingDepth)
	// Keep direct adapters (e.g. search_web) independent of the MCP allowlist.
	r.Remote = config.Remote
	r.LocalServers = config.MCPServers
	r.MCPServers = nil
	if p.MCP.AllowedServers != nil || !p.mcpEnabled() {
		r.MCPServers = make(map[string]string)
		for k, v := range config.Remote {
			if p.server(k) {
				r.MCPServers[k] = v
			}
		}
	}
	r.Enabled = func(name string) bool {
		if r.MCPServers != nil && len(r.MCPServers) == 0 {
			switch name {
			case "list_mcp_prompts", "get_mcp_prompt", "list_mcp_tools", "call_mcp_tool", "list_resources", "read_resource", "list_plugin_accounts":
				return false
			}
		}
		if (p.Agents.MaxDepth != nil || p.Agents.MaxNestingDepth != nil) &&
			(name == "swarm" || name == "invoke_subagent") && tools.CheckDepth(r.Depth, r.MaxDepth) != nil {
			return false
		}
		return p.tool(name)
	}
}

func adminDenied(name string) error { return fmt.Errorf("%s disabled by admin_settings.json", name) }
