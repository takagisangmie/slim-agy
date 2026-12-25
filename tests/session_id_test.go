package tests

import (
	"agy/internal/cascade"
	"agy/internal/provider"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestSessionIDProtocols(t *testing.T) {
	for _, tc := range []struct{ format, path, reply string }{
		{"anthropic", "/v1/messages", `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`},
		{"openai", "/v1/chat/completions", `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`},
		{"responses", "/v1/responses", `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}`},
	} {
		t.Run(tc.format, func(t *testing.T) {
			root := t.TempDir()
			var mu sync.Mutex
			var ids []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.path || len(r.Header.Values("x-session-id")) != 1 {
					t.Errorf("invalid %s request or missing session header", r.URL.Path)
				}
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["session_id"] != nil || body["SessionID"] != nil {
					t.Error("invalid payload or session metadata leaked into body")
				}
				mu.Lock()
				ids = append(ids, r.Header.Get("x-session-id"))
				first := len(ids) == 1
				mu.Unlock()
				if first {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, tc.reply)
			}))
			defer srv.Close()
			run := func(input string, args ...string) string {
				t.Helper()
				return runCLI(t, root, srv.URL, input, append([]string{"--provider", tc.format, "--base-url", srv.URL, "--model", "mock", "--api-key", "local-only"}, args...)...)
			}
			var initial struct {
				ID string `json:"session_id"`
			}
			const settings = `{"hooks":{"Stop":[{"type":"prompt","prompt":"evaluate completion"}]}}`
			must(t, json.Unmarshal([]byte(run("", "--settings", settings, "-p", "hello", "--output-format", "json")), &initial))
			check(t, cascade.ValidID(initial.ID), initial)
			out := run("next\nanother\n/btw question\n/compact focus\n/clear\nfresh\n/new\nnewer\n/exit\n", "resume", "--last")
			store := cascade.New(filepath.Join(stateAt(t, root, testHome(root)), "conversations")).Store
			saved, err := store.List()
			must(t, err)
			mu.Lock()
			defer mu.Unlock()
			// First request, retry, Stop hook, two resumed turns, side question and summary.
			if len(ids) != 9 || len(saved) != 3 {
				t.Fatalf("requests=%v saved=%v output=%s", ids, saved, out)
			}
			for _, id := range ids[:7] {
				if id != initial.ID {
					t.Fatalf("want persisted session %s, got %v", initial.ID, ids)
				}
			}
			if ids[7] == ids[8] || ids[7] == initial.ID || ids[8] == initial.ID {
				t.Fatalf("session did not rotate: %v", ids)
			}
			for _, id := range []string{initial.ID, ids[7], ids[8]} {
				if !slices.Contains(saved, id) || (id != initial.ID && !strings.Contains(out, "New session "+id)) {
					t.Fatalf("header %q did not match active conversation, saved=%v output=%s", id, saved, out)
				}
			}
		})
	}
}

func TestSessionIDDelegation(t *testing.T) {
	root := t.TempDir()
	model := mock(t, func(i int, req provider.Request) provider.Block {
		switch i {
		case 1:
			return call("load_tools", `{"groups":["subagent"]}`)
		case 2:
			return call("invoke_subagent", `{"type_name":"research","model":"reader","prompt":"inspect","workspace":"share"}`)
		case 3:
			return call("list_directory", `{"path":"."}`)
		case 4:
			return message("reviewed")
		default:
			return message("done")
		}
	})
	var mu sync.Mutex
	var ids []string
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ids = append(ids, r.Header.Get("x-session-id"))
		mu.Unlock()
		model.Config.Handler.ServeHTTP(w, r)
	}))
	defer gateway.Close()
	out := runCLI(t, root, gateway.URL, "", "-p", "delegate", "--output-format", "json")
	var result struct {
		ID string `json:"session_id"`
	}
	must(t, json.Unmarshal([]byte(out), &result))
	saved, err := cascade.New(filepath.Join(stateAt(t, root, testHome(root)), "conversations")).Store.List()
	must(t, err)
	mu.Lock()
	defer mu.Unlock()
	if len(ids) != 5 || !slices.Contains(saved, ids[2]) || ids[2] == result.ID || !slices.Equal(ids, []string{result.ID, result.ID, ids[2], ids[2], result.ID}) {
		t.Fatalf("parent=%q requests=%v saved=%v", result.ID, ids, saved)
	}
}
