package tests

import (
	"agy/internal/cascade"
	"agy/internal/harness"
	"agy/internal/provider"
	"agy/internal/tools"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestResponsesAPIRoundTripAndErrors(t *testing.T) {
	t.Setenv("AGY_MAX_TOKENS", "")
	var seq atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer rkey" {
			t.Errorf("unexpected responses request %s %s", r.URL.Path, r.Header.Get("Authorization"))
			w.WriteHeader(400)
			return
		}
		var req struct {
			Model           string `json:"model"`
			Instructions    string `json:"instructions"`
			MaxOutputTokens int    `json:"max_output_tokens"`
			Stream          bool   `json:"stream"`
			Reasoning       struct {
				Effort string `json:"effort"`
			} `json:"reasoning"`
			Tools []struct {
				Type string `json:"type"`
				Name string `json:"name"`
			} `json:"tools"`
			Input []map[string]any `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.MaxOutputTokens != 131072 || req.Instructions != "sys" || req.Reasoning.Effort != "high" || len(req.Tools) != 1 || req.Tools[0].Name != "read_file" {
			t.Errorf("bad responses request: %+v", req)
		}
		switch seq.Add(1) {
		case 1:
			w.Header().Set("Content-Type", "text/event-stream")
			for _, ev := range []string{
				`{"type":"response.reasoning_summary_text.delta","delta":"think"}`,
				`{"type":"response.output_text.delta","delta":"A"}`,
				`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","call_id":"fc_1","name":"read_file","arguments":""}}`,
				`{"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"Path\":\"x\"}"}`,
				`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","call_id":"fc_1","name":"read_file","arguments":"{\"Path\":\"x\"}"}}`,
				`{"type":"response.output_text.delta","delta":"B"}`,
				`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":12,"output_tokens":5,"input_tokens_details":{"cached_tokens":4}}}}`,
			} {
				fmt.Fprintf(w, "data: %s\n\n", ev)
			}
		default:
			if len(req.Input) < 3 || req.Input[len(req.Input)-1]["type"] != "function_call_output" {
				t.Errorf("missing function_call_output in %+v", req.Input)
			}
			fmt.Fprint(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"done-responses"}]}],"usage":{"input_tokens":20,"output_tokens":4}}`)
		}
	}))
	defer srv.Close()
	c := provider.Client{Format: "responses", BaseURL: srv.URL, Key: "rkey"}
	req := provider.Request{
		Model:        "gpt-5",
		System:       "sys",
		Messages:     []provider.Message{provider.User("go")},
		Tools:        []provider.Tool{{Name: "read_file", Schema: map[string]string{"type": "object"}}},
		OutputConfig: map[string]string{"effort": "high"},
	}
	var deltas strings.Builder
	res, err := c.Generate(t.Context(), req, func(s string) { deltas.WriteString(s) })
	must(t, err)
	check(t, deltas.String() == "AB" && res.Stop == "tool_use" && res.Usage.Input == 8 && res.Usage.CacheRead == 4 && res.Usage.Output == 5, res, deltas.String())
	req.Messages = append(req.Messages, provider.Message{Role: "assistant", Content: res.Content}, provider.Message{Role: "user", Content: []provider.Block{{Type: "tool_result", ToolUseID: "fc_1", Content: "ok"}}})
	res, err = c.Generate(t.Context(), req, nil)
	must(t, err)
	check(t, res.Text() == "done-responses" && res.Stop == "end_turn", res)

	// Verify 400 non-retry on responses provider.
	var errHits atomic.Int32
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		errHits.Add(1)
		w.WriteHeader(400)
		fmt.Fprint(w, `{"error":{"type":"invalid_request_error","message":"bad"}}`)
	}))
	defer badSrv.Close()
	out, err := cli(t.TempDir(), badSrv.URL, "--provider", "responses", "--api-key", "rkey", "--base-url", badSrv.URL+"/v1/responses", "-p", "hi").CombinedOutput()
	check(t, err != nil && errHits.Load() == 1 && strings.Contains(string(out), "400"), errHits.Load(), string(out))
}

func TestEditCRLFAndNoEOFPreservation(t *testing.T) {
	r := runtimeAt(t)
	root := r.Roots[0]
	crlfPath := filepath.Join(root, "crlf.txt")
	// File with CRLF line endings and NO trailing newline at EOF.
	must(t, os.WriteFile(crlfPath, []byte("alpha\r\nbeta\r\ngamma"), 0600))
	execute(t, r, "edit_file", map[string]any{
		"Path":        "crlf.txt",
		"Target":      "alpha\nbeta",
		"Replacement": "alpha\nBETA",
	})
	got := fileText(t, crlfPath)
	check(t, got == "alpha\r\nBETA\r\ngamma", fmt.Sprintf("%q", got))

	// WriteFile preserves CRLF and no-EOF.
	noEOF := filepath.Join(root, "noeof.txt")
	execute(t, r, "write_file", tools.Args{Path: "noeof.txt", Content: "one\r\ntwo"})
	check(t, fileText(t, noEOF) == "one\r\ntwo", fmt.Sprintf("%q", fileText(t, noEOF)))
}

func TestHeadTailPreviewAndFullSpill(t *testing.T) {
	r := runtimeAt(t)
	res := execute(t, r, "run_command", tools.Args{CommandLine: longCommand, Sync: true})
	check(t, strings.Index(res.Text, "\n[truncated") == 8192, len(res.Text))
	check(t, strings.Contains(res.Text, "ByteOffset=8192") && strings.Contains(res.Text, "\n[tail]\n") && strings.Contains(res.Text, "tail-ok"), res.Text)
	_, p, _ := strings.Cut(res.Text, "Path=")
	p, _, _ = strings.Cut(p, " ")
	fullTail := execute(t, r, "read_file", tools.Args{Path: p, ByteOffset: 8192})
	check(t, strings.Contains(fullTail.Text, "tail-ok"), fullTail.Text)
}

func TestUpstreamToolFieldAliasesAndConcurrentSteps(t *testing.T) {
	r := runtimeAt(t)
	// Concurrent update_steps calls must be race-free and declared concurrent.
	reg := r.Registry()
	check(t, tools.Concurrent(reg["update_steps"]), "update_steps must be concurrent")
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_, err := reg["update_steps"].Execute(t.Context(), []byte(fmt.Sprintf(`{"steps":[{"title":"step %d","status":"in_progress"}]}`, n)))
			if err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()

	// update_focus with upstream 'focus', submit_verdict with 'reversible'+'reason'.
	v := execute(t, r, "update_focus", map[string]any{"focus": "Auditing tool aliases"})
	check(t, v.Text == "Auditing tool aliases", v.Text)
	v = execute(t, r, "submit_verdict", map[string]any{"reversible": true, "reason": "Only local edit"})
	check(t, strings.Contains(v.Text, "reversible=true") && strings.Contains(v.Text, "Only local edit"), v.Text)

	// MCP ServerName / ToolName aliases.
	var gotCall bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var q struct {
			ID     int
			Method string
			Params map[string]any
		}
		_ = json.NewDecoder(req.Body).Decode(&q)
		if q.Method == "initialize" {
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"protocolVersion":"2025-03-26","capabilities":{"tools":{}}}}`, q.ID)
			return
		}
		if q.Method == "notifications/initialized" {
			w.WriteHeader(202)
			return
		}
		if q.Method == "tools/call" && q.Params["name"] == "ping" {
			gotCall = true
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"ok":true}}`, q.ID)
	}))
	defer srv.Close()
	r.Remote = map[string]string{"docs": srv.URL}
	defer r.CloseMCP()
	execute(t, r, "call_mcp_tool", map[string]any{"ServerName": "docs", "ToolName": "ping", "Arguments": map[string]any{}})
	check(t, gotCall, "ServerName/ToolName alias failed")

	// send_message with Recipient + @children, manage_subagents list/list_peers/kill_all.
	started := make(chan struct{}, 1) // The worker can signal before invoke_subagent returns.
	release := make(chan struct{})
	r.Delegate = func(ctx context.Context, id, dir, prompt string, d tools.Definition) (string, error) {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-release:
			return "done", nil
		}
	}
	execute(t, r, "invoke_subagent", map[string]any{"Prompt": "hold", "Async": true})
	<-started
	bcast := execute(t, r, "send_message", map[string]any{"Recipient": "@children", "Message": "hello child"})
	check(t, strings.Contains(bcast.Text, "1 active"), bcast.Text)
	listOut := execute(t, r, "manage_subagents", map[string]any{"Action": "list"}).Text
	check(t, strings.Contains(listOut, "RUNNING"), listOut)
	execute(t, r, "manage_subagents", map[string]any{"Action": "kill_all"})
	close(release)

	// schedule with TimerCondition='never'.
	sched := execute(t, r, "schedule", map[string]any{"DurationSeconds": 1, "Prompt": "wake", "TimerCondition": "never"})
	check(t, strings.HasPrefix(sched.Text, "TaskId="), sched.Text)
	execute(t, r, "manage_task", tools.Args{Action: "kill", TaskID: strings.TrimPrefix(sched.Text, "TaskId=")})
}

func TestNoFalseImageCompaction(t *testing.T) {
	// A 2 MiB base64 image must count as 4,096 tokens, NOT 700k+ text tokens.
	bigData := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 2<<20))
	longOut := strings.Repeat("z", 5000)
	history := []provider.Message{
		{Role: "user", Content: []provider.Block{{Type: "text", Text: "look"}, {Type: "image", Source: &provider.ImageSource{Type: "base64", MediaType: "image/png", Data: bigData}}}},
		{Role: "assistant", Content: []provider.Block{call("read_file", "{}")}},
		{Role: "user", Content: []provider.Block{{Type: "tool_result", ToolUseID: "call-read_file", Content: longOut}}},
	}
	for i := range 6 {
		history = append(history, provider.User(fmt.Sprintf("turn-%d", i)))
	}
	est := harness.EstimateTokens(history)
	check(t, est < 10000, "image inflated token estimate:", est)
	after := harness.CompactUnderPressure(history, 500000)
	check(t, after[2].Content[0].Content == longOut, "false micro-compaction triggered by image payload")
}

func TestCLIAlignedFlagsAndSubcommands(t *testing.T) {
	root := t.TempDir()
	// Rule discovery in ~/.gemini/GEMINI.md and .agents/rules/
	home := testHome(root)
	fixture(t, home, ".gemini/GEMINI.md", "rule-home-gemini")
	fixture(t, root, ".agents/rules/extra.md", "rule-agents-dir")
	var seenModel, seenSys string
	srv := mock(t, func(i int, req provider.Request) provider.Block {
		seenModel = req.Model
		seenSys = req.System
		return message("ok-" + fmt.Sprint(i))
	})
	// -m short alias, --agent, rule discovery
	out := runCLI(t, root, srv.URL, "", "-m", "short-model", "--agent", "reviewer", "-p", "check")
	check(t, strings.Contains(out, "ok-1") && seenModel == "short-model" && strings.Contains(seenSys, "rule-home-gemini") && strings.Contains(seenSys, "rule-agents-dir") && strings.Contains(seenSys, "Agent profile: reviewer"), out, seenModel)

	// -i / --prompt-interactive runs initial prompt and enters REPL
	out = runCLI(t, root, srv.URL, "second\n/exit\n", "-i", "first")
	check(t, strings.Contains(out, "ok-2") && strings.Contains(out, "ok-3"), out)

	// --fork with --continue
	out = runCLI(t, root, srv.URL, "", "--continue", "--fork", "-p", "branched")
	check(t, strings.Contains(out, "ok-4"), out)

	// agent (singular) & changelog
	check(t, strings.Contains(runCLI(t, root, srv.URL, "", "agent"), "general"), "agent singular")
	check(t, strings.Contains(runCLI(t, root, srv.URL, "", "changelog"), "1.6.4-slim.1"), "changelog")

	// mcp add -e -H -t and enable/disable
	runCLI(t, root, srv.URL, "", "mcp", "add", "-t", "http", "-H", "X-Auth: secret-val", "api", "https://example.invalid/mcp")
	check(t, strings.Contains(runCLI(t, root, srv.URL, "", "mcp", "list"), "api https://example.invalid/mcp"), "mcp list active")
	runCLI(t, root, srv.URL, "", "mcp", "disable", "api")
	check(t, strings.Contains(runCLI(t, root, srv.URL, "", "mcp", "list"), "api [disabled]"), "mcp disable")
	runCLI(t, root, srv.URL, "", "mcp", "enable", "api")
	check(t, strings.Contains(runCLI(t, root, srv.URL, "", "mcp", "list"), "api https://example.invalid/mcp"), "mcp enable")

	// conversations list --limit --sort, compact --delete-backups, clean
	ids := strings.Fields(runCLI(t, root, srv.URL, "", "conversations", "list", "--sort", "size", "--limit", "1"))
	check(t, len(ids) == 1 && cascade.ValidID(ids[0]), ids)
	runCLI(t, root, srv.URL, "", "conversations", "compact", ids[0])
	check(t, strings.Contains(runCLI(t, root, srv.URL, "", "conversations", "compact", "--delete-backups", ids[0]), "deleted backup"), "delete backups")
	check(t, strings.Contains(runCLI(t, root, srv.URL, "", "conversations", "clean", ids[0]), "deleted "+ids[0]), "clean")

	// ACP launcher compat flags (--stdio --disable-telemetry)
	verifyACP(t, cli(root, srv.URL, "acp", "--stdio", "--disable-telemetry"))
}
