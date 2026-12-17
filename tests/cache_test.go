package tests

import (
	"agy/internal/provider"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

type wirePart struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Text  string `json:"text"`
	Cache *struct {
		Type string `json:"type"`
	} `json:"cache_control"`
}

type wirePayload struct {
	System   []wirePart `json:"system"`
	Tools    []wirePart `json:"tools"`
	Messages []struct {
		Role    string
		Content []wirePart
	} `json:"messages"`
}

func TestAnthropicCacheBreakpoints(t *testing.T) {
	thinking := provider.Block{Type: "thinking", Signature: "signed"}
	msgs := []provider.Message{
		provider.User("first"),
		{Role: "assistant", Content: []provider.Block{thinking, call("read_file", `{"Path":"x"}`)}},
		{Role: "user", Content: []provider.Block{message("context"), {Type: "tool_result", ToolUseID: "call-read_file"}, thinking}},
		{Role: "assistant", Content: []provider.Block{{Type: "thinking", Thinking: "abc", Signature: "sig"}}},
	}
	tools := []provider.Tool{{Name: "a"}, {Name: "b"}}
	req := provider.Request{Model: "mock", System: "prompt", Messages: msgs, Tools: tools}
	before, _ := json.Marshal([]any{msgs, tools})
	payloads := make(chan []byte, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		payloads <- data
		fmt.Fprint(w, `{"content":[{"type":"text","text":"ok"}]}`)
	}))
	defer srv.Close()
	c := provider.Client{BaseURL: srv.URL}
	capture := func() []byte {
		t.Helper()
		_, err := c.Generate(t.Context(), req, nil)
		must(t, err)
		return <-payloads
	}
	raw := capture()
	check(t, bytes.Equal(raw, capture()), "identical requests must have identical bytes")
	var body wirePayload
	must(t, json.Unmarshal(raw, &body))
	check(t, bytes.Count(raw, []byte(`"cache_control"`)) == 3 && bytes.Count(raw, []byte(`"cache_control":{"type":"ephemeral"}`)) == 3, string(raw))
	check(t, len(body.System) == 1 && body.System[0].Type == "text" && body.System[0].Text == "prompt" && body.System[0].Cache != nil, string(raw))
	check(t, len(body.Tools) == 2 && body.Tools[0].Cache == nil && body.Tools[1].Cache != nil, string(raw))
	check(t, body.Messages[2].Content[1].Cache != nil && body.Messages[2].Content[2].Cache == nil, string(raw))
	for _, block := range []provider.Block{thinking, msgs[3].Content[0]} {
		b, err := json.Marshal(block)
		must(t, err)
		check(t, bytes.Contains(raw, b) && bytes.Contains(b, []byte(`"thinking":`)) && bytes.Contains(b, []byte(`"signature":`)), string(b))
	}
	after, _ := json.Marshal([]any{msgs, tools})
	check(t, bytes.Equal(before, after) && !bytes.Contains(after, []byte("cache_control")), "input mutated")
	var replay provider.Request
	must(t, json.Unmarshal(raw, &replay))
	req = replay
	req.Messages = append(req.Messages, provider.User("next"))
	raw = capture()
	var moved wirePayload
	must(t, json.Unmarshal(raw, &moved))
	check(t, bytes.Count(raw, []byte("cache_control")) == 3 && moved.Messages[2].Content[1].Cache == nil && moved.Messages[4].Content[0].Cache != nil, string(raw))
	req = provider.Request{Model: "mock", Messages: []provider.Message{provider.User("old"), {Role: "user", Content: []provider.Block{thinking, {Type: "redacted_thinking", Data: "opaque"}}}}}
	raw = capture()
	check(t, !bytes.Contains(raw, []byte("cache_control")) && !bytes.Contains(raw, []byte(`"system"`)) && !bytes.Contains(raw, []byte(`"tools"`)), string(raw))
}

func TestLazyToolWireBudget(t *testing.T) {
	// Exercise the actual CLI wire representation, including the last tool's cache marker.
	type capture struct {
		Tools     json.RawMessage
		MaxTokens int `json:"max_tokens"`
	}
	requests := make(chan capture, 12)
	responses := make(chan provider.Block, 12)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var c capture
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			t.Error(err)
			return
		}
		requests <- c
		select {
		case b := <-responses:
			if err := json.NewEncoder(w).Encode(provider.Response{Content: []provider.Block{b}}); err != nil {
				t.Error(err)
			}
		default:
			t.Error("unexpected invocation")
			w.WriteHeader(401)
		}
	}))
	defer srv.Close()
	run := func(root, stdin string, args ...string) { t.Helper(); runCLI(t, root, srv.URL, stdin, args...) }
	take := func() capture {
		t.Helper()
		select {
		case c := <-requests:
			return c
		default:
			t.Fatal("missing model request")
			return capture{}
		}
	}
	decode := func(c capture) []provider.Tool {
		t.Helper()
		var result []provider.Tool
		must(t, json.Unmarshal(c.Tools, &result))
		check(t, bytes.Count(c.Tools, []byte("cache_control")) == 1, "tool cache marker")
		return result
	}
	contains := func(tools []provider.Tool, name string) bool {
		return slices.ContainsFunc(tools, func(v provider.Tool) bool { return v.Name == name })
	}
	assertPrefix := func(a, b []provider.Tool) {
		t.Helper()
		check(t, len(a) < len(b), "schema did not grow")
		old, _ := json.Marshal(a)
		prefix, _ := json.Marshal(b[:len(a)])
		check(t, bytes.Equal(old, prefix), "tool prefix changed")
	}
	dir := t.TempDir()
	responses <- call("list_directory", `{"Path":"."}`)
	responses <- call("load_tools", `{"groups":["swarm","ask_question"]}`)
	responses <- call("load_tools", `{"groups":["plan","swarm"]}`)
	responses <- message("ready")
	run(dir, "", "-p", "test")
	first, second, third, fourth := take(), take(), take(), take()
	core := decode(first)
	t.Logf("first request: %d tools, %d bytes including cache_control", len(core), len(first.Tools))
	check(t, first.MaxTokens == provider.DefaultMaxTokens && len(core) <= 12 && len(first.Tools) <= 4000 && bytes.Equal(first.Tools, second.Tools), "first tool budget or stability", len(core), len(first.Tools))
	for _, name := range strings.Fields("read_file write_file edit_file search_files list_directory run_command manage_task update_steps finish load_tools") {
		check(t, contains(core, name), name)
	}
	check(t, !contains(core, "read_url") && !contains(core, "swarm") && !contains(core, "ask_question"), "non-core tool sent too early")
	expanded := decode(third)
	assertPrefix(core, expanded)
	check(t, contains(expanded, "swarm") && contains(expanded, "ask_question"), "activation failed")
	final := decode(fourth)
	assertPrefix(expanded, final)
	check(t, contains(final, "enter_plan_mode"), "plan group missing")
	responses <- message("resumed")
	run(dir, "", "-p", "resume", "--continue")
	check(t, bytes.Equal(take().Tools, fourth.Tools), "resume lost loaded groups")
	responses <- message("resumed all")
	run(dir, "", "-p", "resume all", "--continue", "--all-tools")
	assertPrefix(final, decode(take()))
	responses <- message("one")
	responses <- message("two")
	run(t.TempDir(), "one\ntwo\n/exit\n")
	check(t, bytes.Equal(take().Tools, first.Tools) && bytes.Equal(take().Tools, first.Tools), "interactive schema drift")
	responses <- message("all")
	run(t.TempDir(), "", "-p", "all", "--all-tools")
	allReq := take()
	all := decode(allReq)
	assertPrefix(core, all)
	t.Logf("all available: %d tools, %d bytes", len(all), len(allReq.Tools))
	check(t, contains(all, "swarm") && contains(all, "memory_write") && contains(all, "invoke_subagent"), "missing expanded tools")
	responses <- message("plan")
	run(t.TempDir(), "", "-p", "plan", "--mode", "plan")
	plan := decode(take())
	check(t, contains(plan, "exit_plan_mode") && contains(plan, "ask_question") && !contains(plan, "run_command"), "planning permissions")
}

func TestToolGroupCompatibility(t *testing.T) {
	r := runtimeAt(t)
	reg := r.Registry()
	r.Remote = map[string]string{"search_web": "x", "desktop": "x", "generate_image": "x", "search_marketplace": "x", "webview_browser": "x"}
	full := reg.Schemas(false, r.Remote)
	seen := map[string]bool{}
	for _, v := range full {
		check(t, reg[v.Name] != nil && !seen[v.Name], v.Name)
		seen[v.Name] = true
	}
	check(t, len(seen) == len(reg), "group missing tool", len(seen), len(reg))
	_, err := reg["load_tools"].Execute(t.Context(), []byte(`{"groups":["ask_question","missing"]}`))
	check(t, err != nil && len(r.ToolGroups) == 0, "partial group activation")
	_, err = reg["load_tools"].Execute(t.Context(), []byte(`{"groups":["swarm","swarm"]}`))
	must(t, err)
	check(t, len(r.ToolGroups) == 1, "duplicate loaded group")
	// A registered tool may be called even if the model never requested its group.
	_, err = reg["ask_question"].Execute(t.Context(), []byte(`{"questions":[{"question":"choose","options":["x","y"]}]}`))
	must(t, err)
}
