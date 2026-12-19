package tests

import (
	"agy/internal/cascade"
	"agy/internal/harness"
	"agy/internal/provider"
	"agy/internal/security"
	"agy/internal/tools"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"
)

func fixture(t *testing.T, root, name, content string) string {
	t.Helper()
	p := filepath.Join(root, name)
	must(t, os.MkdirAll(filepath.Dir(p), 0700))
	must(t, os.WriteFile(p, []byte(content), 0600))
	return p
}
func fileText(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	must(t, err)
	return string(b)
}

func TestParityAtomicHunksAndRewind(t *testing.T) {
	r := runtimeAt(t)
	p := fixture(t, r.Roots[0], "edit.txt", "one\ntwo\nthree\n")
	must(t, r.Record("user", "first"))
	_, err := r.Execute(t.Context(), "edit_file", []byte(`{"path":"edit.txt","edits":[{"target":"one","replacement":"ok"},{"target":"absent"},{"target":"ok"},{"target":"two"},{"target":"wo"}]}`))
	for _, i := range []int{2, 3, 4, 5} {
		check(t, err != nil && strings.Contains(err.Error(), fmt.Sprintf("edit %d", i)), err)
	}
	check(t, fileText(t, p) == "one\ntwo\nthree\n", "partial edit")
	result := execute(t, r, "edit_file", json.RawMessage(`{"path":"edit.txt","edits":[{"target":"three","replacement":"THREE"},{"target":"one","replacement":"ONE"}]}`))
	check(t, strings.Contains(result.Text, "+2/-2") && fileText(t, p) == "ONE\ntwo\nTHREE\n", result)
	execute(t, r, "write_artifact", tools.Args{Path: "implementation_plan.md", Content: "review"})
	execute(t, r, "write_artifact", tools.Args{Path: "scratch/memo.md", Content: "note"})
	check(t, execute(t, r, "read_artifact", tools.Args{Path: "scratch/memo.md"}).Text == "note", "artifact read")
	_, err = r.Execute(t.Context(), "write_artifact", []byte(`{"path":"../escape.md","content":"bad"}`))
	check(t, err != nil, "invalid artifact path")
	must(t, r.Record("user", "second"))
	execute(t, r, "edit_file", tools.Args{Path: "edit.txt", Target: "ONE", Replacement: "first"})
	execute(t, r, "write_file", tools.Args{Path: "created.txt", Content: "new"})
	execute(t, r, "update_steps", tools.Args{Steps: []tools.Step{{Title: "finish", Status: "done"}}})
	list, err := r.Artifacts()
	must(t, err)
	check(t, strings.Join(list, ",") == "implementation_plan.md,scratch/memo.md,task.md", list)
	must(t, os.WriteFile(p, []byte("manual"), 0600))
	check(t, r.Rewind(1) != nil && fileText(t, p) == "manual" && fileText(t, filepath.Join(r.Roots[0], "created.txt")) == "new", "conflict not protected")
	must(t, os.WriteFile(p, []byte("first\ntwo\nTHREE\n"), 0600))
	must(t, r.Rewind(1))
	_, err = os.Stat(filepath.Join(r.Roots[0], "created.txt"))
	check(t, os.IsNotExist(err) && fileText(t, p) == "ONE\ntwo\nTHREE\n" && len(r.Steps) == 0, "rewind second")
	must(t, r.Rewind(1))
	list, err = r.Artifacts()
	must(t, err)
	steps, err := r.Manager.Store.Load(r.ID)
	must(t, err)
	check(t, len(list) == 0 && len(steps) == 0 && fileText(t, p) == "one\ntwo\nthree\n", "rewind all")
}

func TestParitySearchAndPages(t *testing.T) {
	r := runtimeAt(t)
	root := r.Roots[0]
	fixture(t, root, ".gitignore", "*.tmp\n!visible.tmp\n/build/\n")
	fixture(t, root, "src/.gitignore", "ignore.go\n")
	for _, p := range []string{"node_modules/a.go", ".git/secret.go", "src/ignore.go", "hidden.tmp", "build/a.go", "src/drop.go", "src/not.txt", "credentials.json"} {
		fixture(t, root, p, "needle-9")
	}
	fixture(t, root, "visible.tmp", "needle-2")
	fixture(t, root, "src/ok.go", "start\nneedle-1\nmiddle\nneedle-2\nend\n")
	args := tools.Args{Query: "needle-[0-9]", Includes: []string{"**/*.go"}, Excludes: []string{"**/drop.go"}, Context: 1}
	first := execute(t, r, "grep_search", args).Text
	check(t, strings.Count(first, "ok.go:") == 5 && strings.Contains(first, ":1 start") && !strings.Contains(first, "needle-9"), first)
	t.Setenv("PATH", "")
	t.Setenv("AGY_DISABLE_EMBEDDED_RG", "1")
	check(t, execute(t, r, "grep_search", args).Text == first, "engines disagree")
	args.OutputMode = "count"
	check(t, strings.HasSuffix(execute(t, r, "grep_search", args).Text, "ok.go:2"), "count")
	args.Path = "src"
	args.OutputMode = "files_only"
	args.Query = "needle"
	check(t, execute(t, r, "search_files", args).Text == filepath.Join(root, "src", "ok.go"), "filtered literal search")
	s := execute(t, r, "search_files", tools.Args{Query: "needle", OutputMode: "files_only", Includes: []string{"*.tmp"}}).Text
	check(t, s == filepath.Join(root, "visible.tmp"), s)
	p := fixture(t, root, "data", strings.Repeat("a", 46079)+"界end")
	page, err := tools.ReadFile(p, 1, 0, 0)
	must(t, err)
	check(t, utf8.ValidString(page) && strings.Contains(page, "ByteOffset=46079"), len(page))
	tail, err := tools.ReadFile(p, 1, 0, 46079)
	must(t, err)
	check(t, tail == "界end", tail)
}

func TestParityRulesAndStableEnvironment(t *testing.T) {
	root := t.TempDir()
	fixture(t, root, ".test-home/.agy/rules/global.md", "rule-global")
	rule := fixture(t, root, ".agy/rules/a.md", "rule-before")
	fixture(t, root, ".antigravity/rules/b.md", "rule-second")
	fixture(t, root, "AGENTS.md", "rule-agents")
	fixture(t, root, "GEMINI.md", "rule-gemini")
	fixture(t, root, ".agy/skills/sample/SKILL.md", "---\nname: sample\ndescription: example skill\n---\nHIDDEN_BODY")
	head := fixture(t, root, ".git/HEAD", "ref: refs/heads/feat/work\n")
	outside := fixture(t, t.TempDir(), "outside.md", "not-for-rules")
	_ = os.Symlink(outside, filepath.Join(root, ".agy", "rules", "linked.md"))
	var initial string
	var calls atomic.Int32
	srv := mock(t, func(i int, req provider.Request) provider.Block {
		calls.Add(1)
		if i == 1 {
			initial = req.System
			for _, term := range []string{"feat/work", "OS=", "shell=", "rule-before", "rule-global", "rule-second", "rule-agents", "rule-gemini", "example skill", "update_steps", "ask_question"} {
				if !strings.Contains(initial, term) {
					t.Errorf("missing %s", term)
				}
			}
			if strings.Contains(initial, "HIDDEN_BODY") || strings.Contains(initial, "not-for-rules") {
				t.Error("unsafe eager load")
			}
			if err := os.WriteFile(rule, []byte("new rules"), 0600); err != nil {
				t.Error(err)
			}
			if err := os.WriteFile(head, []byte("ref: refs/heads/else"), 0600); err != nil {
				t.Error(err)
			}
		} else if initial != req.System {
			t.Error("session cache changed")
		}
		return message("ok")
	})
	runCLI(t, root, srv.URL, "one\ntwo\n/exit\n")
	runCLI(t, root, srv.URL, "", "--continue", "-p", "third")
	check(t, calls.Load() == 3, calls.Load())
}

func TestParityThreeTiers(t *testing.T) {
	long := strings.Repeat("x", 7000)
	var h []provider.Message
	for _, turn := range []string{"old", "recent", "last"} {
		h = append(h, provider.User(turn), provider.Message{Role: "assistant", Content: []provider.Block{message("decision"), call("read_file", "{}")}}, provider.Message{Role: "user", Content: []provider.Block{{Type: "tool_result", ToolUseID: "call-read_file", Content: long}}})
	}
	compact := harness.MicroCompact(h, 2)
	check(t, len(compact[2].Content[0].Content) < 512 && compact[5].Content[0].Content == long && compact[1].Content[0].Text == "decision" && h[2].Content[0].Content == long, "micro")
	steps := []cascade.Step{
		{Role: "user", Content: json.RawMessage(`"goal"`)},
		{Role: "steps", Content: json.RawMessage(`[{"title":"verify","status":"pending"}]`)},
		{Role: "artifact", Content: json.RawMessage(`{"path":"walkthrough.md"}`)},
		{Role: "file_change", Content: json.RawMessage(`{"path":"main.go"}`)},
	}
	cp, err := harness.Checkpoint(steps, func(s string) (string, error) {
		check(t, strings.Contains(s, "unanswered questions") && strings.Contains(s, "walkthrough.md"), s)
		return "Decision: keep API. Open issue: tests.", nil
	})
	must(t, err)
	for _, v := range []string{"verify", "walkthrough.md", "main.go", "Decision", "Open issue"} {
		check(t, strings.Contains(cp.Handoff(), v), cp.Handoff())
	}
	req := provider.Request{Model: "mock", System: "static", Messages: h, MaxTokens: 100}
	fit, err := harness.HardFit(req, 475, "anthropic")
	must(t, err)
	b, err := json.Marshal(fit)
	must(t, err)
	check(t, len(b) <= 1500 && fit.Messages[0].Content[0].Text == "last" && len(fit.Messages) == 3 && h[8].Content[0].Content == long, "hard fit")
	// Verify ~15K tokens (~60KB) fits completely untouched inside a 64K token window with 32K output reserve.
	big60k := provider.Request{Model: "mock", System: "static", Messages: []provider.Message{provider.User(strings.Repeat("x", 60000))}, MaxTokens: 32768}
	fit64k, err := harness.HardFit(big60k, 64000, "anthropic")
	must(t, err)
	check(t, len(fit64k.Messages) == 1 && len(fit64k.Messages[0].Content[0].Text) == 60000, "64k HardFit keeps 60KB (~15k tokens) intact")
	_, err = harness.HardFit(req, 100, "anthropic")
	check(t, err != nil, "impossible window accepted")
}

func TestParitySensitiveAudit(t *testing.T) {
	r := runtimeAt(t)
	for _, name := range []string{".env", "private.pem", "credentials.json"} {
		fixture(t, r.Roots[0], name, "sensitive-sample-should-stay-local")
	}
	_, err := r.Execute(t.Context(), "read_file", []byte(`{"path":".env"}`))
	check(t, err != nil, ".env default deny lost")
	for _, name := range []string{"private.pem", "credentials.json"} {
		got := execute(t, r, "read_file", tools.Args{Path: name}).Text
		check(t, strings.Contains(got, "redacted") && !strings.Contains(got, "sensitive-sample"), got)
	}
	check(t, r.Sensitivity.Sensitive(), "untracked read")
	_, err = r.Execute(t.Context(), "run_command", []byte(`{"CommandLine":"echo test"}`))
	check(t, err != nil && strings.Contains(err.Error(), "review"), err)
	records, err := r.Manager.Store.Load(r.ID)
	must(t, err)
	raw, _ := json.Marshal(records)
	check(t, bytes.Contains(raw, []byte("sensitive_access")) && bytes.Contains(raw, []byte("sensitive_read")) && !bytes.Contains(raw, []byte("sensitive-sample")), string(raw))
	grants := security.PermissionGrantStore{CommandDeny: []string{"*"}}
	grants.AddGrants(security.Grant{Action: "command", Target: "*", Access: security.Allow})
	check(t, grants.Decide(security.Resource{Action: "command", Target: "echo"}) == security.Deny, "command deny lost")
}

func TestParityREPLAndSessions(t *testing.T) {
	root := t.TempDir()
	p := fixture(t, root, "a.txt", "original")
	fixture(t, root, "AGENTS.md", "review first")
	var calls atomic.Int32
	srv := mock(t, func(i int, req provider.Request) provider.Block {
		calls.Add(1)
		switch i {
		case 1:
			if !strings.Contains(req.Messages[0].Content[0].Text, "original") {
				t.Error("missing file reference")
			}
			return call("load_tools", `{"groups":["artifacts"]}`)
		case 2:
			return call("write_artifact", `{"path":"walkthrough.md","content":"verified notes"}`)
		case 3:
			return call("update_steps", `{"steps":[{"title":"review","status":"done"}]}`)
		case 4:
			return call("edit_file", `{"path":"a.txt","target":"original","replacement":"changed"}`)
		case 5:
			return message("finished-stream")
		case 6:
			return message("Decision recorded")
		default:
			t.Error("unexpected model call")
			return message("unexpected")
		}
	})
	out := runCLI(t, root, srv.URL, "/rules\n/mode\n/mcp\n!echo shell-ok\nreview @a.txt\n/steps\n/artifacts\n/artifacts walkthrough.md\n/diff\n/cost\n/compact\n/exit\n", "--settings", `{"Permissions":{"Allow":["command(*)"]}}`)
	for _, s := range []string{"AGENTS.md", "accept-edits", "MCP servers", "shell-ok", "[x]", "review", "task.md", "verified notes", "+1/-1", "cache_read=", "finished-stream", "→ edit_file"} {
		check(t, strings.Contains(out, s), s, out)
	}
	check(t, calls.Load() == 6 && strings.Count(out, "finished-stream") == 1 && fileText(t, p) == "changed", out)
	id := strings.TrimSpace(runCLI(t, root, srv.URL, "", "sessions", "list"))
	check(t, cascade.ValidID(id), id)
	forkOut, err := cli(root, srv.URL, "fork", "--last").Output()
	must(t, err)
	fork := strings.TrimSpace(string(forkOut))
	check(t, cascade.ValidID(fork) && id != fork, fork)
	out = runCLI(t, root, srv.URL, "/steps\n/artifacts walkthrough.md\n/exit\n", "resume", fork)
	check(t, strings.Contains(out, "verified notes") && strings.Contains(out, "review"), out)
	out = runCLI(t, root, srv.URL, "/rewind 1\n/context\n/clear\n/steps\n/exit\n", "resume", id)
	check(t, fileText(t, p) == "original" && strings.Contains(out, "messages=0") && strings.Contains(out, "No steps."), out)
}

func TestParityCost(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"content":[{"type":"text","text":"hello"}],"usage":{"input_tokens":10,"cache_read_input_tokens":90,"output_tokens":2}}`)
	}))
	defer s.Close()
	out := runCLI(t, t.TempDir(), s.URL, "hi\n/cost\n/exit\n")
	check(t, strings.Contains(out, "input=10 cache_read=90 output=2 cache_hit_rate=90.00%"), out)
}

func TestParityLoadedDelegates(t *testing.T) {
	root := t.TempDir()
	var children, coordinator atomic.Int32
	srv := mock(t, func(_ int, r provider.Request) provider.Block {
		last := r.Messages[len(r.Messages)-1].Content[0]
		if r.Model != "mock" {
			children.Add(1)
			if r.Model == "reader" {
				for _, v := range r.Tools {
					if v.Name == "write_file" || v.Name == "run_command" {
						t.Error("research has writes")
					}
				}
			}
			if r.Model == "clone" && r.Messages[0].Content[0].Text != "delegate" {
				t.Error("self lost history")
			}
			if r.Model == "board" && last.Type == "text" {
				return call("post_message", `{"channel":"work","message":"ready"}`)
			}
			return message("child result")
		}
		if last.IsError {
			t.Error(last.Content)
			return message("failed")
		}
		switch coordinator.Add(1) {
		case 1:
			return call("load_tools", `{"groups":["subagent","swarm"]}`)
		case 2:
			var declared bool
			for _, v := range r.Tools {
				if v.Name == "invoke_subagent" {
					declared = true
				}
			}
			if !declared {
				t.Error("not advertised")
			}
			return call("invoke_subagent", `{"type_name":"research","model":"reader","prompt":"inspect","workspace":"share"}`)
		case 3:
			return call("invoke_subagent", `{"type_name":"self","model":"clone","prompt":"summarize","workspace":"inherit"}`)
		case 4:
			return call("define_subagent", `{"name":"auditor","description":"inspect"}`)
		case 5:
			return call("invoke_subagent", `{"type_name":"auditor","model":"custom","prompt":"review"}`)
		case 6:
			return call("swarm", `{"action":"fork","name":"board","model":"board","brief":"post","tasks":["left","right"]}`)
		case 7:
			return call("swarm_wait", "{}")
		case 8:
			return call("read_board", `{"channel":"work"}`)
		default:
			if strings.Count(last.Content, "ready") != 2 {
				t.Errorf("incomplete board %q", last.Content)
			}
			return message("delegated")
		}
	})
	out := runCLI(t, root, srv.URL, "", "-p", "delegate")
	check(t, strings.Contains(out, "delegated") && children.Load() == 7 && coordinator.Load() == 9, children.Load(), coordinator.Load(), out)
}

func TestParityAutomaticSummary(t *testing.T) {
	var n atomic.Int32
	srv := mock(t, func(_ int, req provider.Request) provider.Block {
		switch n.Add(1) {
		case 1:
			return message("first answer")
		case 2:
			if !strings.Contains(req.Messages[0].Content[0].Text, "continuation handoff") {
				t.Error("missing summary prompt")
			}
			return message("preserved decision")
		default:
			if !strings.Contains(req.Messages[0].Content[0].Text, "preserved decision") {
				t.Error("handoff lost")
			}
			return message("second answer")
		}
	})
	out := runCLI(t, t.TempDir(), srv.URL, "first\nsecond\n/exit\n", "--settings", `{"max_token_limit":1}`)
	check(t, n.Load() == 3 && strings.Contains(out, "second answer"), out)
}

func TestParityPromptAndPermissionBoundaries(t *testing.T) {
	sys, err := harness.Render("system", harness.Mixins{Root: "project", OS: "linux", Shell: "/bin/sh", Branch: "main"})
	must(t, err)
	t.Logf("static prompt %d bytes", len(sys))
	check(t, len(sys) >= 1500 && len(sys) <= 2200, len(sys))
	root := t.TempDir()
	fixture(t, root, "origin.txt", "original")
	direct := runCLI(t, root, "http://127.0.0.1:1", "!echo direct-ok\n/exit\n")
	check(t, strings.Contains(direct, "direct-ok") && !strings.Contains(direct, "Allow command"), direct)
	ask := runCLI(t, root, "http://127.0.0.1:1", "!echo guarded\nn\n/exit\n", "--settings", `{"permissions":{"ask":["command(*)"],"allow":["command(*)"]}}`)
	check(t, strings.Contains(ask, "approval declined"), ask)
	out := runCLI(t, root, "http://127.0.0.1:1", "/mode plan\n!echo unexpected\n/mode auto\n!echo forbidden\n/exit\n", "--settings", `{"permissions":{"deny":["command(*)"]}}`)
	check(t, strings.Contains(out, "read-only") && strings.Contains(out, "command denied") && !strings.Contains(out, "unexpected"), out)
	cmd := cli(root, "http://127.0.0.1:1", "-p", "read @origin.txt", "--settings", `{"permissions":{"deny":["read_file(origin.txt)"]}}`)
	b, err := cmd.CombinedOutput()
	check(t, err != nil && strings.Contains(string(b), "policy denied"), string(b))
}
