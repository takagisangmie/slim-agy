package app

import (
	"agy/internal/skills"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func Test165CustomizationBudgetPriority(t *testing.T) {
	items := []customization{
		{workspace: false, mcp: false, skill: &skills.Skill{Name: "global-skill"}, line: strings.Repeat("a", 40)},
		{workspace: false, mcp: true, line: "MCP server \"global-mcp\"\n"},
		{workspace: true, mcp: false, skill: &skills.Skill{Name: "local-skill"}, line: strings.Repeat("b", 40)},
		{workspace: true, mcp: true, line: "MCP server \"local-mcp\"\n"},
		// Oversized item should be skipped without blocking smaller items after it.
		{workspace: true, mcp: false, skill: &skills.Skill{Name: "huge-local"}, line: strings.Repeat("x", 400)},
		{workspace: true, mcp: false, skill: &skills.Skill{Name: "small-local"}, line: "tiny\n"},
	}
	// Budget fits local-mcp (~6), local-skill (10), small-local (2), global-mcp (~6),
	// leaving no room for global-skill (10) or huge-local (100).
	selected, catalog := selectCustomizations(items, 26)
	if !strings.Contains(catalog, `"local-mcp"`) || !strings.Contains(catalog, `"global-mcp"`) {
		t.Fatalf("expected both workspace and global MCP preserved before global skills, got catalog=%q", catalog)
	}
	names := map[string]bool{}
	for _, s := range selected {
		names[s.Name] = true
	}
	if !names["local-skill"] || !names["small-local"] || names["huge-local"] || names["global-skill"] {
		t.Fatalf("unexpected skill selection: %+v", names)
	}
}

func Test165TerminalTitleAndScriptInfo(t *testing.T) {
	var ts titleSetting
	for _, raw := range []string{`false`, `"off"`, `{"enabled":false}`} {
		if err := json.Unmarshal([]byte(raw), &ts); err != nil || ts.enabled() {
			t.Fatalf("%s -> %+v %v", raw, ts, err)
		}
	}
	if err := json.Unmarshal([]byte(`"status,project"`), &ts); err != nil || !ts.Status || ts.Session || !ts.Project {
		t.Fatalf("status,project -> %+v %v", ts, err)
	}
	if err := json.Unmarshal([]byte(`["agentStatus","sessionName"]`), &ts); err != nil || !ts.Status || !ts.Session || ts.Project {
		t.Fatalf("array -> %+v %v", ts, err)
	}
	if err := json.Unmarshal([]byte(`"bogus"`), &ts); err == nil {
		t.Fatal("expected error on invalid terminalTitle")
	}

	root := t.TempDir()
	e := &Engine{
		Roots: []string{root},
		Config: Settings{
			Model:            "claude-sonnet-4",
			ModelDisplayName: "Sonnet 4",
			TerminalTitle:    titleSetting{Status: true, Session: true, Project: true},
		},
		Options: Options{Model: "claude-sonnet-4", Mode: "accept-edits", Effort: "high", Project: "demo-proj"},
	}
	info := e.scriptInfo("sess1", "working")
	model, _ := info["model"].(object)
	if model["id"] != "claude-sonnet-4" || model["display_name"] != "Sonnet 4" || model["effort"] != "high" {
		t.Fatalf("unexpected model info: %+v", model)
	}
	// Fallback when display name is absent.
	e.Model = "gpt-5"
	model = e.scriptInfo("sess1", "idle")["model"].(object)
	if model["id"] != "gpt-5" || model["display_name"] != "gpt-5" {
		t.Fatalf("unexpected fallback model info: %+v", model)
	}

	// Built-in title formatting and paused custom script precedence.
	if got := e.terminalTitle(t.Context(), "", "idle"); got != "idle · untitled · demo-proj" {
		t.Fatalf("built-in title = %q", got)
	}
	e.Config.TitleLine.Command = "echo custom"
	e.titlePaused = true
	if got := e.terminalTitle(t.Context(), "", "idle"); got != "" {
		t.Fatalf("paused custom title script should suppress built-in title, got %q", got)
	}
}

func Test165EditorAddDirAndConversationCompletion(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	ed := editor{
		root: root,
		conversations: func() []string {
			return []string{"aaa111", "bbb222"}
		},
	}
	got := ed.complete("/add-dir " + root)
	if len(got) < 2 || got[0] != "/add-dir "+root {
		t.Fatalf("expected typed directory first in /add-dir completion, got %v", got)
	}
	conv := ed.complete("@conversation:aa")
	if len(conv) != 1 || conv[0] != "@conversation:aaa111" {
		t.Fatalf("unexpected @conversation completion: %v", conv)
	}
}
