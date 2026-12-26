package app

import (
	"agy/internal/harness"
	"agy/internal/tools"
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestWorkspaceRoots(t *testing.T) {
	base := t.TempDir()
	extra := filepath.Join(base, "extra")
	if err := os.Mkdir(extra, 0700); err != nil {
		t.Fatal(err)
	}
	var warnings bytes.Buffer
	missing := filepath.Join(base, "gone")
	roots, err := workspaceRoots(base, []string{base, extra, extra + string(os.PathSeparator) + ".", missing, missing}, &warnings)
	if err != nil || len(roots) != 2 || roots[1] != extra || strings.Count(warnings.String(), "skipping --add-dir") != 1 {
		t.Fatal(roots, err, warnings.String())
	}
	file := filepath.Join(base, "file")
	if err = os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	warnings.Reset()
	roots, err = workspaceRoots(base, []string{file, file, extra}, &warnings)
	if err != nil || len(roots) != 2 || roots[0] != base || roots[1] != extra || strings.Count(warnings.String(), "skipping --add-dir") != 1 || !strings.Contains(warnings.String(), strconv.Quote(file)) {
		t.Fatal(roots, err, warnings.String())
	}
	if _, err = workspaceRoots(base, []string{""}, &warnings); err == nil || !strings.Contains(err.Error(), "invalid --add-dir") {
		t.Fatal(err)
	}
}
func TestAdminLocationsAndDefaults(t *testing.T) {
	base := t.TempDir()
	for _, k := range []string{"HOME", "USERPROFILE", "APPDATA", "XDG_CONFIG_HOME"} {
		t.Setenv(k, base)
	}
	t.Setenv("AGY_ADMIN_SETTINGS", "")
	a, err := loadAdmin()
	if err != nil || !a.server("any") || !a.tool("invoke_subagent") || !a.feature("skills") {
		t.Fatal(a, err)
	}
	config, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(config, "slim-agy", "admin_settings.json")
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte(`{"agentControls":{"maxDepth":1,"allowSwarm":false},"mcpControls":{"allowedServers":["ok"]},"featureControls":{"skills":false,"runCommand":false}}`), 0600); err != nil {
		t.Fatal(err)
	}
	a, err = loadAdmin()
	if err != nil || a.depth(7) != 1 || a.tool("swarm") || !a.tool("invoke_subagent") || a.feature("skills") || a.tool("run_command") || a.server("bad") || !a.server("ok") {
		t.Fatal(a, err)
	}
	r := &tools.Runtime{Depth: 1}
	a.apply(r, Settings{MaxNestingDepth: 10, Remote: map[string]string{"bad": "denied", "ok": "allowed"}})
	if r.Registry()["invoke_subagent"] != nil || r.Registry()["swarm"] != nil || len(r.MCPServers) != 1 || r.MCPServers["ok"] != "allowed" {
		t.Fatal("depth or server restriction lost")
	}
	if _, err = r.Execute(t.Context(), "run_command", []byte("{}")); err == nil || !strings.Contains(err.Error(), "admin") {
		t.Fatal(err)
	}
	override := filepath.Join(base, "override.json")
	t.Setenv("AGY_ADMIN_SETTINGS", override)
	if err = os.WriteFile(override, []byte(`{"agentControls":{"disableSubagents":true},"mcpControls":{"enabled":false}}`), 0600); err != nil {
		t.Fatal(err)
	}
	a, err = loadAdmin()
	if err != nil || a.tool("swarm") || a.tool("invoke_subagent") || a.tool("call_mcp_tool") || !a.feature("skills") {
		t.Fatal(a, err)
	}
	a.apply(r, Settings{Remote: map[string]string{"search_web": "https://example.invalid"}})
	if len(r.MCPServers) != 0 || r.Registry()["call_mcp_tool"] != nil || r.Registry()["search_web"] == nil || r.Remote["search_web"] == "" {
		t.Fatal("MCP disabled an independent adapter")
	}
	if err = os.WriteFile(override, []byte(`{"agentControls":{"maxDepth":-1}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = loadAdmin(); err == nil {
		t.Fatal("invalid depth accepted")
	}
}

func TestAdminDoesNotRelaxPermissions(t *testing.T) {
	var a adminSettings
	limit := 3
	a.Agents.MaxNestingDepth = &limit
	if a.depth(1) != 1 || a.depth(0) != 3 {
		t.Fatal("unexpected effective depth")
	}
	a.MCP.AllowedServers = []string{}
	if a.server("a") || a.tool("read_resource") {
		t.Fatal("empty allowlist enabled a server")
	}
	engine := Engine{Admin: a}
	engine.Skip = true
	if err := engine.authorize(&harness.PlanExecute{}, "call_mcp_tool", tools.Args{Server: "a"}); err == nil || !strings.Contains(err.Error(), "admin_settings") {
		t.Fatal("permission skip bypassed the admin policy", err)
	}
	a.Agents.MaxDepth = new(int)
	if a.tool("swarm") || a.tool("invoke_subagent") {
		t.Fatal("zero depth allowed delegation")
	}
}
