package app

import (
	"agy/internal/cascade"
	"agy/internal/harness"
	"agy/internal/mcp"
	"agy/internal/provider"
	"agy/internal/tools"
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDialogCancelAndEditing(t *testing.T) {
	for _, key := range []string{"\x03", "\x1b"} {
		dialog := editor{dialog: true, reader: bufio.NewReader(strings.NewReader("discard" + key))}
		if _, err := dialog.read(io.Discard, "> "); err != context.Canceled {
			t.Fatal(err)
		}
	}
	dialog := editor{dialog: true, reader: bufio.NewReader(strings.NewReader("n 原错\x7f因\r"))}
	if answer, err := dialog.read(io.Discard, "> "); err != nil || answer != "n 原因" || len(dialog.history) != 0 {
		t.Fatal(answer, err, dialog.history)
	}
}

func TestEditorPasteHistoryCompletion(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "space name.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	ed := editor{root: dir, reader: bufio.NewReaderSize(strings.NewReader(pasteStart+"  a\r\nb\rc\n  "+pasteEnd+"\r\ndraft\x1b[A\x1b[B\r/he\t\rsee @spa\t\r\x1b[A\r"), 16)}
	for _, want := range []string{"  a\nb\nc\n  ", "draft", "/help", `see @"space name.txt"`, `see @"space name.txt"`} {
		got, err := ed.read(io.Discard, "")
		if err != nil || got != want {
			t.Fatalf("got %q, want %q, err %v", got, want, err)
		}
	}
	n := len(ed.history)
	ed.remember("/login --api-key never-store-this")
	ed.remember("password=not-for-history")
	if len(ed.history) != n {
		t.Fatal("sensitive history")
	}
	sc := bufio.NewScanner(strings.NewReader(pasteStart + "incomplete\r\n"))
	sc.Split(splitInput)
	if sc.Scan() || sc.Err() == nil {
		t.Fatal("incomplete paste was submitted")
	}
}

// The second write reaches the peer, but its reply is lost. No implicit
// replay is safe. A subsequent model-requested call gets a new tool list.
func TestStdioReconnectNoReplay(t *testing.T) {
	if os.Getenv("SLIM_RECONNECT") == "yes" {
		rd := bufio.NewScanner(os.Stdin)
		for rd.Scan() {
			var q struct {
				ID     int
				Method string
			}
			if json.Unmarshal(rd.Bytes(), &q) != nil {
				os.Exit(1)
			}
			f, err := os.OpenFile("trace", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
			if err != nil {
				os.Exit(2)
			}
			fmt.Fprintln(f, q.Method)
			f.Close()
			if q.Method == "notifications/initialized" {
				continue
			}
			if q.Method == "tools/call" {
				log, _ := os.ReadFile("trace")
				if strings.Count(string(log), "tools/call") == 2 {
					os.Exit(3)
				}
			}
			fmt.Fprintf(os.Stdout, "{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"reply\":\"ok\"}}\n", q.ID)
		}
		os.Exit(0)
	}
	root := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := tools.New(cascade.New(filepath.Join(root, "state")), "session", root, []string{root})
	r.Remote = map[string]string{"demo": "stdio:demo"}
	r.LocalServers = map[string]mcp.Config{"demo": {Command: exe, Args: []string{"-test.run=^TestStdioReconnectNoReplay$"}, Env: map[string]string{"SLIM_RECONNECT": "yes"}}}
	defer r.CloseMCP()
	m := harness.Machine{Tools: r.Registry()}
	n := 0
	m.Generate = func(_ context.Context, h []provider.Message) (provider.Response, error) {
		n++
		if n == 3 {
			b := h[len(h)-1].Content[0]
			if !b.IsError || !strings.Contains(b.Content, "outcome unknown") || !strings.Contains(r.MCPStatus("demo"), "disconnected") {
				t.Fatal(b, r.MCPStatus("demo"))
			}
		}
		if n == 4 {
			if h[len(h)-1].Content[0].IsError {
				t.Fatal("reconnect failed")
			}
			return provider.Response{Content: []provider.Block{{Type: "text", Text: "done"}}}, nil
		}
		return provider.Response{Content: []provider.Block{{ID: fmt.Sprint(n), Type: "tool_use", Name: "call_mcp_tool", Input: json.RawMessage(`{"Server":"demo","Tool":"write"}`)}}}, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	result, err := m.Advance(ctx, nil)
	if err != nil || result != "done" {
		t.Fatal(err, result)
	}
	raw, err := os.ReadFile(filepath.Join(root, "trace"))
	if err != nil || strings.Join(strings.Fields(string(raw)), ",") != "initialize,notifications/initialized,tools/call,tools/call,initialize,notifications/initialized,tools/list,tools/call" {
		t.Fatal(string(raw), err)
	}
}
func TestMCPSessionApprovals(t *testing.T) {
	e := &Engine{}
	e.Config.Remote = map[string]string{"docs": "https://example.invalid/mcp", "other": "https://example.org/mcp"}
	e.Config.Permissions.Deny = []string{"read_resource(https://example.org/mcp)"}
	if err := e.setup(); err != nil {
		t.Fatal(err)
	}
	asks := 0
	e.Ask = func(s string) (string, error) { asks++; return "s", nil }
	for _, name := range []string{"list_mcp_tools", "call_mcp_tool", "call_mcp_tool", "list_resources", "read_resource", "list_mcp_prompts"} {
		if err := e.authorize(&harness.PlanExecute{}, name, tools.Args{Server: "docs", Tool: "echo"}); err != nil {
			t.Fatal(err)
		}
	}
	if asks != 2 {
		t.Fatal(asks)
	}
	if err := e.authorize(&harness.PlanExecute{}, "read_resource", tools.Args{Server: "other"}); err == nil {
		t.Fatal("deny bypassed")
	}
	e.approvals.reset()
	if err := e.authorize(&harness.PlanExecute{}, "list_resources", tools.Args{Server: "docs"}); err != nil || asks != 3 {
		t.Fatal(err, asks)
	}
}
