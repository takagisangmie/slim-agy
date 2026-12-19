package tests

import (
	"agy/internal/harness"
	"agy/internal/provider"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestResumePlanAndModel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	must(t, os.WriteFile(path, []byte("original"), 0600))
	srv := mock(t, func(i int, r provider.Request) provider.Block {
		last := r.Messages[len(r.Messages)-1].Content[0]
		if last.Type == "tool_result" {
			if i < 8 && (!last.IsError || !strings.Contains(last.Content, "plan mode")) {
				t.Errorf("lost plan %d %s", i, last.Content)
			}
			return message("ok")
		}
		if i < 7 && r.Model != "qa-model" || i >= 7 && r.Model != "new-model" {
			t.Errorf("model %d %s", i, r.Model)
		}
		return call("edit_file", `{"Path":"note.txt","Target":"original","Replacement":"changed"}`)
	})
	runCLI(t, dir, srv.URL, "/plan\n/model qa-model\n/exit\n")
	for _, args := range [][]string{{"--continue", "-p", "try"}, {"resume", "--last", "-p", "try"}, {"fork", "--last", "-p", "try"}} {
		out := runCLI(t, dir, srv.URL, "", args...)
		check(t, strings.Contains(out, "mode=plan (restored)") && strings.Contains(out, "model=qa-model (restored)") && fileText(t, path) == "original", out)
	}
	out := runCLI(t, dir, srv.URL, "", "--continue", "--mode", "accept-edits", "--model", "new-model", "-p", "apply")
	check(t, strings.Contains(out, "mode=accept-edits (CLI override)") && fileText(t, path) == "changed", out)
}
func TestPasteAndOrdinaryPipe(t *testing.T) {
	dir := t.TempDir()
	var n atomic.Int32
	want := []string{"A\nB", "C\nD", "E\nF", "ordinary", "next"}
	srv := mock(t, func(i int, r provider.Request) provider.Block {
		n.Add(1)
		got := r.Messages[len(r.Messages)-1].Content[0].Text
		if i > len(want) || got != want[i-1] {
			t.Errorf("turn %d %q", i, got)
		}
		return message("ok")
	})
	runCLI(t, dir, srv.URL, "\x1b[200~A\rB\x1b[201~\r\n\x1b[200~C\r\nD\x1b[201~\r\n\x1b[200~E\nF\x1b[201~\nordinary\nnext\n/exit\n")
	check(t, int(n.Load()) == len(want), n.Load())
}
func TestLocalOnlyAndFocusedCompact(t *testing.T) {
	var calls atomic.Int32
	srv := mock(t, func(i int, r provider.Request) provider.Block {
		calls.Add(1)
		if i == 2 && !strings.Contains(r.Messages[0].Content[0].Text, "FOCUS-9") {
			t.Error("missing focus")
		}
		return message("response")
	})
	dir := t.TempDir()
	out := runCLI(t, dir, srv.URL, "/help\n/hlp\n/status\n/history\n/branches\n/diff\n/export empty.txt\n/exit\n")
	for _, want := range []string{"Try /help", "mode=accept-edits", "No user messages", "No session forks", "No file changes", "Exported"} {
		check(t, strings.Contains(out, want), out)
	}
	check(t, calls.Load() == 0, calls.Load())
	out = runCLI(t, dir, srv.URL, "hello local-only\n/history\n/export chat.txt\n/compact FOCUS-9\n/exit\n")
	check(t, calls.Load() == 2 && strings.Contains(out, "messages 2 -> 1") && strings.Contains(out, "FOCUS-9"), out)
	saved := fileText(t, filepath.Join(dir, "chat.txt"))
	check(t, !strings.Contains(saved, "local-only") && strings.Contains(saved, "hello") && strings.Contains(saved, "response"), saved)
}
func TestStablePrefixAndPressure(t *testing.T) {
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "large.txt"), []byte(strings.Repeat("a", 6616)), 0600))
	var prefix []byte
	var calls atomic.Int32
	srv := mock(t, func(i int, r provider.Request) provider.Block {
		calls.Add(1)
		if i == 1 {
			return call("read_file", `{"Path":"large.txt"}`)
		}
		b, _ := json.Marshal(r.Messages[:3])
		if i == 2 {
			prefix = b
		} else if !bytes.Equal(prefix, b) {
			t.Errorf("prefix changed at turn %d", i)
		}
		return message("ok")
	})
	runCLI(t, dir, srv.URL, strings.Repeat("next\n", 12)+"/exit\n")
	check(t, calls.Load() == 13 && len(prefix) > 6600, calls.Load(), len(prefix))
	var h []provider.Message
	for range 7 {
		h = append(h, provider.User("question"), provider.Message{Role: "assistant", Content: []provider.Block{call("read_file", "{}")}}, provider.Message{Role: "user", Content: []provider.Block{{Type: "tool_result", Content: strings.Repeat("b", 4000)}}})
	}
	// ~28,000 bytes (~7,000 tokens): must stay untouched under 64K token window, and compact under 8K token window.
	untouched := harness.CompactUnderPressure(h, 64000)
	check(t, len(untouched[2].Content[0].Content) == 4000, "64k window must not prematurely compact 7k tokens")
	view := harness.CompactUnderPressure(h, 8000)
	check(t, len(view[2].Content[0].Content) < 512 && len(view[5].Content[0].Content) == 4000 && len(h[2].Content[0].Content) == 4000, "pressure bounds")
}
func TestClientErrorsEndStream(t *testing.T) {
	for _, format := range []string{"anthropic", "openai"} {
		for _, code := range []int{400, 401, 403} {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(code)
				fmt.Fprint(w, `{"error":{"type":"invalid_request_error","message":"bad request"}}`)
			}))
			cmd := cli(t.TempDir(), srv.URL, "--provider", format, "--api-key", "local-only", "--base-url", srv.URL, "--output-format", "stream-json", "-p", "bad")
			b, err := cmd.Output()
			srv.Close()
			var v struct{ Type, Error string }
			check(t, err != nil && calls.Load() == 1 && json.Unmarshal(b, &v) == nil && v.Type == "error" && strings.Contains(v.Error, fmt.Sprint(code)), format, code, calls.Load(), string(b))
		}
	}
}
func TestMCPInitializeFailureStops(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(401) }))
	defer srv.Close()
	r := runtimeAt(t)
	r.Remote = map[string]string{"docs": srv.URL}
	defer r.CloseMCP()
	_, err := r.Execute(t.Context(), "list_mcp_tools", []byte(`{"Server":"docs"}`))
	check(t, calls.Load() == 1 && err != nil && strings.Contains(err.Error(), "initialize") && strings.Contains(err.Error(), "401"), calls.Load(), err)
}
func TestApprovalScopesAndEdits(t *testing.T) {
	dir := t.TempDir()
	settings := `{"permissions":{"ask":["write_file(*)"],"deny":["write_file(blocked)"]}}`
	srv := mock(t, func(i int, r provider.Request) provider.Block {
		switch i {
		case 1, 3, 5, 7:
			return call("write_file", `{"Path":"original","Content":"ok","Overwrite":true}`)
		case 2, 4:
			return call("write_file", `{"Path":"other","Content":"ok","Overwrite":true}`)
		case 6, 8:
			return message("end")
		}
		return message("unexpected")
	})
	out := runCLI(t, dir, srv.URL, "go\ns\nn not now\ne\n{\"Path\":\"blocked\",\"Content\":\"no\"}\n/exit\n", "--settings", settings)
	check(t, strings.Count(out, "[y] once") == 3 && fileText(t, filepath.Join(dir, "original")) == "ok", out)
	for _, name := range []string{"other", "blocked"} {
		_, err := os.Stat(filepath.Join(dir, name))
		check(t, os.IsNotExist(err), name)
	}
}
func TestRepeatedCallProtection(t *testing.T) {
	r := runtimeAt(t)
	m := harness.Machine{Tools: r.Registry()}
	n := 0
	m.Generate = func(_ context.Context, h []provider.Message) (provider.Response, error) {
		n++
		if n == 3 && !strings.Contains(h[len(h)-1].Content[0].Content, "Repeated call") {
			t.Error("missing warning")
		}
		return provider.Response{Content: []provider.Block{call("list_directory", `{"Path":"."}`)}}, nil
	}
	_, err := m.Advance(t.Context(), nil)
	check(t, err != nil && m.StopReason == harness.STOP_REASON_CLIENT_LOOPING && n == 3, err)
}
