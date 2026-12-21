package app

import (
	"agy/internal/cascade"
	"agy/internal/harness"
	"agy/internal/tools"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestColorAndPlain(t *testing.T) {
	t.Setenv("TERM", "xterm")
	t.Setenv("NO_COLOR", "1")
	if colorAllowed("text", true) {
		t.Fatal("ignored NO_COLOR")
	}
	os.Unsetenv("NO_COLOR")
	if !colorAllowed("text", true) || colorAllowed("json", true) || colorAllowed("stream-json", true) || colorAllowed("text", false) {
		t.Fatal("invalid color detection")
	}
	var b bytes.Buffer
	for _, color := range []bool{true, false} {
		b.Reset()
		out := terminal{&b, color}
		renderDiff(out, "@@ -1 +1 @@\n-old\n+new\n")
		textSteps(out)("steps", `[{"status":"done","title":"check"},{"status":"in_progress"},{"status":"pending"},{"status":"failed"}]`)
		if color {
			for _, s := range []string{"\x1b[36m@@", "\x1b[32m+new", "\x1b[31m-old", "✔", "▶", "○", "✖"} {
				if !strings.Contains(b.String(), s) {
					t.Fatal(b.String())
				}
			}
		} else {
			io.WriteString(out, "\x1b[31mred\x1b[0m")
			if strings.Contains(b.String(), "\x1b") || !strings.Contains(b.String(), "[x]") {
				t.Fatal(b.String())
			}
		}
	}
}
func TestTurnInterruptAndResume(t *testing.T) {
	root := t.TempDir()
	e := Engine{Manager: cascade.New(filepath.Join(root, "state")), Roots: []string{root}}
	if err := e.setup(); err != nil {
		t.Fatal(err)
	}
	interrupt := make(chan os.Signal, 1)
	ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
	defer stop()
	err := e.runTurn(ctx, "test", interrupt, func(c context.Context) error {
		run, release, err := e.Manager.AcquireExecution(c, "test", "")
		if err != nil {
			return err
		}
		defer release()
		interrupt <- os.Interrupt
		<-run.Done()
		return run.Err()
	})
	if !errors.Is(err, context.Canceled) || ctx.Err() != nil {
		t.Fatal(err, ctx.Err())
	}
	err = e.runTurn(ctx, "test", interrupt, func(c context.Context) error {
		run, release, err := e.Manager.AcquireExecution(c, "test", "")
		if err != nil {
			return err
		}
		defer release()
		return run.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
}
func TestReadURLGrants(t *testing.T) {
	e := Engine{}
	e.Config.Permissions.Allow = []string{"read_url(*)"}
	e.Config.Permissions.Ask = []string{"read_url(https://example.org/ask)"}
	e.Config.Permissions.Deny = []string{"url(https://example.org/no)"}
	if err := e.setup(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"yes", "ask", "no"} {
		err := e.authorize(&harness.PlanExecute{}, "read_url", tools.Args{URL: "https://example.org/" + path})
		if (path == "yes") != (err == nil) || path == "ask" && !strings.Contains(err.Error(), "approval") || path == "no" && !strings.Contains(err.Error(), "denied") {
			t.Fatalf("%s %v", path, err)
		}
	}
}
func TestServerConfigAndFlags(t *testing.T) {
	root := t.TempDir()
	saved := filepath.Join(t.TempDir(), "mcp.json")
	if err := os.WriteFile(filepath.Join(root, ".mcp.json"), []byte(`{"mcpServers":{"peer":{"command":"peer","env":{"MODE":"stdio"}},"http":{"url":"https://example.org"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"mcp", "add", "run", "--", "prog", "--opt", "some value"}, {"mcp", "add", "run", "prog", "--opt", "some value"}} {
		_, rest, err := parse(args, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		e := Engine{}
		if err = decodeSettings([]byte(`{"mcpServers":{"other":{"command":"other"}},"remote":{"legacy":"https://example.org/old","embedded":{"command":"local"}}}`), &e.Config); err != nil {
			t.Fatal(err)
		}
		entries, err := e.Config.loadServers(root, saved)
		if err != nil {
			t.Fatal(err)
		}
		if err = e.manageServers(rest[1:], entries, saved, io.Discard); err != nil {
			t.Fatal(err)
		}
		var cfg Settings
		entries, err = cfg.loadServers(root, saved)
		if err != nil || len(entries) != 1 || len(cfg.Remote) != 3 || cfg.MCPServers["peer"].Env["MODE"] != "stdio" || cfg.Remote["http"] != "https://example.org" || e.Config.Remote["embedded"] != "stdio:embedded" || e.Config.Remote["other"] != "stdio:other" || e.Config.Remote["legacy"] != "https://example.org/old" {
			t.Fatal(err, entries, cfg.Remote)
		}
		b, _ := json.Marshal(entries["run"].Args)
		if string(b) != `["--opt","some value"]` {
			t.Fatal(string(b))
		}
	}
}

func TestLocalMCPChain(t *testing.T) {
	if os.Getenv("SLIM_APP_MCP") == "peer" {
		if os.Getenv("ANTHROPIC_API_KEY") != "" {
			os.Exit(2)
		}
		sc := bufio.NewScanner(os.Stdin)
		for _, name := range []string{"initialize", "notifications/initialized", "tools/list", "tools/call", "resources/list", "resources/read"} {
			var q struct {
				ID     int
				Method string
				Params map[string]any
			}
			if !sc.Scan() || json.Unmarshal(sc.Bytes(), &q) != nil || q.Method != name {
				os.Exit(3)
			}
			if name == "notifications/initialized" {
				continue
			}
			if name == "tools/call" && q.Params["name"] != "echo" {
				os.Exit(4)
			}
			if name == "resources/read" && q.Params["uri"] != "docs://a" {
				os.Exit(5)
			}
			fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"completed\":%q}}\n", q.ID, name)
		}
		os.Exit(0)
	}
	dir := t.TempDir()
	t.Chdir(dir)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("ANTHROPIC_API_KEY", "mock-secret-cli")
	t.Setenv("AGY_ADMIN_SETTINGS", "")
	t.Setenv("AGY_SKILLS_DIR", dir)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(object{"mcpServers": object{"local": object{"command": exe, "args": []string{"-test.run=^TestLocalMCPChain$"}, "env": object{"SLIM_APP_MCP": "peer"}}}})
	if err = os.WriteFile(".mcp.json", b, 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Tools    []struct{ Name string }
			Messages []struct {
				Content []struct {
					Content string
					IsError bool `json:"is_error"`
				}
			}
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Error("failed to decode request")
			return
		}
		i := int(calls.Add(1)) - 1
		if i == 0 {
			fmt.Fprint(w, `{"content":[{"type":"tool_use","id":"load","name":"load_tools","input":{"groups":["mcp","web"]}}]}`)
			return
		}
		names := map[string]bool{}
		for _, v := range req.Tools {
			names[v.Name] = true
		}
		if !names["read_url"] || !names["list_mcp_tools"] || !names["call_mcp_tool"] {
			t.Error("missing enabled schemas")
		}
		last := req.Messages[len(req.Messages)-1].Content[0]
		if last.IsError || i > 1 && !strings.Contains(last.Content, []string{"tools/list", "tools/call", "resources/list", "resources/read"}[i-2]) {
			t.Errorf("tool failed: %v", last)
		}
		if i == 5 {
			fmt.Fprint(w, `{"content":[{"type":"text","text":"workflow-ok"}]}`)
			return
		}
		name := []string{"list_mcp_tools", "call_mcp_tool", "list_resources", "read_resource"}[i-1]
		fmt.Fprintf(w, `{"content":[{"type":"tool_use","id":"step%d","name":%q,"input":{"Server":"local","Tool":"echo","URI":"docs://a"}}]}`, i, name)
	}))
	defer srv.Close()
	var out bytes.Buffer
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	err = run(ctx, []string{"--provider", "anthropic", "--base-url", srv.URL, "--settings", `{"permissions":{"allow":["list_mcp_tools(stdio:local)","call_mcp_tool(stdio:local)","read_resource(stdio:local)","list_resources(stdio:local)"]}}`, "-p", "inspect"}, strings.NewReader(""), &out, &out)
	if err != nil || calls.Load() != 6 || !strings.Contains(out.String(), "workflow-ok") {
		t.Fatal(err, calls.Load(), out.String())
	}
}

func TestInterruptCancelsHTTPAndShell(t *testing.T) {
	root := t.TempDir()
	state := t.TempDir()
	e := Engine{Manager: cascade.New(filepath.Join(state, "conversations")), Roots: []string{root}, State: state}
	if err := e.setup(); err != nil {
		t.Fatal(err)
	}
	interrupt := make(chan os.Signal, 1)
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		interrupt <- os.Interrupt
		select {
		case <-r.Context().Done():
		case <-ctx.Done():
			t.Error("model request stayed open")
		}
	}))
	defer srv.Close()
	e.Model = "offline"
	e.Client.BaseURL = srv.URL
	err := e.runTurn(ctx, "session", interrupt, func(c context.Context) error {
		_, err := e.Run(c, "session", "question", nil)
		return err
	})
	if !errors.Is(err, context.Canceled) || ctx.Err() != nil {
		t.Fatal(err)
	}
	line := "echo started > ready; sleep 30"
	if runtime.GOOS == "windows" {
		line = "Set-Content ready started; Start-Sleep -Seconds 30"
	}
	err = e.runTurn(ctx, "session", interrupt, func(c context.Context) error {
		go func() {
			for c.Err() == nil {
				if _, err := os.Stat(filepath.Join(root, "ready")); err == nil {
					interrupt <- os.Interrupt
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()
		_, err := e.terminalTool(c, "session", "run_command", tools.Args{CommandLine: line, Sync: true})
		return err
	})
	if !errors.Is(err, context.Canceled) || ctx.Err() != nil {
		t.Fatal(err)
	}
	if err = e.Manager.WaitForConversationFullyIdle(ctx, "session"); err != nil {
		t.Fatal(err)
	}
}
