package app

import (
	"agy/internal/custom"
	"agy/internal/plugins"
	"agy/internal/security"
	"agy/internal/skills"
	"agy/internal/tools"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// Keep the static discovery index separate from executable definitions. MCP
// schemas stay lazy: listing a server here never starts it or exposes its config.
type customization struct {
	workspace, mcp bool
	line           string
	skill          *skills.Skill
}

func selectCustomizations(items []customization, budget int) ([]skills.Skill, string) {
	var selected []skills.Skill
	var catalog strings.Builder
	for _, local := range []bool{true, false} {
		for _, mcp := range []bool{true, false} {
			for _, item := range items {
				if item.workspace != local || item.mcp != mcp {
					continue
				}
				// Estimate one token per four ASCII bytes and at least one per non-ASCII rune.
				cost := (len(item.line) + 3) / 4
				if !utf8.ValidString(item.line) {
					continue
				}
				for _, r := range item.line {
					if r >= utf8.RuneSelf {
						cost++
					}
				}
				if cost > budget {
					continue
				}
				budget -= cost
				if item.skill != nil {
					selected = append(selected, *item.skill)
				} else {
					catalog.WriteString(item.line)
				}
			}
		}
	}
	return selected, catalog.String()
}

func (e *Engine) customizations(r *tools.Runtime, assets plugins.ActiveAssets) ([]skills.Skill, string) {
	norm := func(p string) string {
		if real, err := security.PhysicalPath(p); err == nil {
			return real
		}
		return p
	}
	roots := make([]string, len(r.Roots))
	for i, root := range r.Roots {
		roots[i] = norm(root)
	}
	local := func(path string) bool {
		real := norm(path)
		for _, root := range roots {
			if rel, err := filepath.Rel(root, real); err == nil && filepath.IsLocal(rel) {
				return true
			}
		}
		return false
	}
	var items []customization
	allowed := func(name string) bool {
		return (r.Enabled == nil || r.Enabled(name)) && (r.Permissions == nil || r.Permissions.Allows(name))
	}
	if allowed("list_mcp_tools") {
		servers := r.MCPServers
		if servers == nil {
			servers = r.Remote
		}
		var names []string
		for name := range servers {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			if _, plugin := assets.MCPServers[name]; plugin || r.LocalServers[name].URL != "" || r.LocalServers[name].Command != "" {
				items = append(items, customization{workspace: !plugin, mcp: true, line: fmt.Sprintf("MCP server %q\n", name)})
			}
		}
	}
	for i := range r.Skills {
		s := &r.Skills[i]
		items = append(items, customization{workspace: local(s.Path), skill: s, line: fmt.Sprintf("- %q | %q | %s\n", s.Name, s.Description, s.Path)})
	}
	if allowed("run_workflow") && e.Admin.feature("workflows") {
		for _, w := range custom.DiscoverWorkflows(r.Roots, assets.WorkflowDirs) {
			items = append(items, customization{workspace: local(w.Path), line: fmt.Sprintf("Workflow %q | %q\n", w.Name, w.Description)})
		}
	}
	if allowed("invoke_subagent") {
		for _, a := range assets.Agents {
			if !a.Hidden {
				items = append(items, customization{line: fmt.Sprintf("Subagent %q | %q\n", a.Name, a.Description)})
			}
		}
	}
	return selectCustomizations(items, 20000)
}
