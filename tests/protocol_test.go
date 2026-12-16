package tests

import (
	"agy/internal/provider"
	"agy/internal/security"
	"agy/internal/telemetry"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestEmptyBlockFieldsRoundTrip(t *testing.T) {
	for _, raw := range []string{
		`{"type":"thinking","thinking":"","signature":"test-signature"}`,
		`{"type":"text","text":""}`,
		`{"type":"tool_result","tool_use_id":"zero","content":""}`,
	} {
		var block provider.Block
		var want, got map[string]string
		must(t, json.Unmarshal([]byte(raw), &block))
		must(t, json.Unmarshal([]byte(raw), &want))
		encoded, err := json.Marshal(block)
		must(t, err)
		must(t, json.Unmarshal(encoded, &got))
		if !maps.Equal(got, want) {
			t.Errorf("round trip changed %s to %s", raw, encoded)
		}
	}
}

func TestMessagesJSONFallback(t *testing.T) {
	var n atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req provider.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if n.Add(1) == 1 {
			if !req.Stream {
				t.Error("first call did not request SSE")
			}
			w.WriteHeader(400)
			return
		}
		if req.Stream {
			t.Error("fallback still requests SSE")
		}
		fmt.Fprint(w, `{"content":[{"type":"text","text":"fallback"}]}`)
	}))
	defer server.Close()
	client := provider.Client{BaseURL: server.URL + "/v1"}
	v, err := client.Generate(t.Context(), provider.Request{Model: "unit"}, nil)
	must(t, err)
	check(t, v.Text() == "fallback" && n.Load() == 2, v)
	raw, err := json.Marshal(provider.Block{Type: "tool_result", ToolUseID: "zero"})
	must(t, err)
	check(t, strings.Contains(string(raw), `"content":""`), string(raw))
}
func TestProxyForwardAndDeny(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("Proxy-Authorization") != "" {
			t.Error("forwarded proxy credentials")
		}
		fmt.Fprint(w, "ok")
	}))
	defer target.Close()
	proxy := security.Proxy{Rules: []security.Rule{{Domain: "127.0.0.1", Method: "GET", Path: "/safe"}}}
	for _, test := range []struct {
		method, path string
		want         int
	}{{"GET", "/safe", 200}, {"POST", "/safe", 403}, {"GET", "/other", 403}} {
		r := httptest.NewRequest(test.method, target.URL+test.path, nil)
		r.Header.Set("Proxy-Authorization", "local-only")
		w := httptest.NewRecorder()
		proxy.ServeHTTP(w, r)
		check(t, w.Code == test.want, test, w.Code)
	}
	check(t, hits.Load() == 1, "unexpected forwards")
}
func TestTelemetryLoopback(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		b, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(b), "session_start") || r.URL.Path != "/v1/logs" {
			t.Error("wrong event")
		}
	}))
	defer server.Close()
	cfg := telemetry.Config{Enabled: true, Endpoint: server.URL, Headers: http.Header{"X-Unit": []string{"yes"}}}
	must(t, cfg.Emit(t.Context(), "session_start"))
	skip := true
	must(t, cfg.LanguageServer(&skip).Emit(t.Context(), "skip"))
	check(t, hits.Load() == 1, "telemetry did not honor skip")
}
func TestPermissionOrderAndSeparators(t *testing.T) {
	s := security.PermissionGrantStore{}
	s.AddGrants(security.Grant{Action: "command", Target: "echo", Access: security.Allow})
	for _, line := range []string{`echo "a;b"`, `echo a && echo b`, "echo a\necho b"} {
		check(t, s.Decide(security.Resource{Action: "command", Target: line}) == security.Allow, line)
	}
	for _, line := range []string{`echo "unclosed`, "echo a; next", "echo x | next", "echo x && next"} {
		check(t, s.Decide(security.Resource{Action: "command", Target: line}) == security.Ask, line)
	}
	check(t, s.Decide(security.Resource{Action: "command", Target: "echo", OrganizationBlocked: true}) == security.Deny, "prerequisite")
}
func TestStopHookDenial(t *testing.T) {
	s := mock(t, func(i int, req provider.Request) provider.Block {
		if i == 1 {
			return message("complete")
		}
		return message(`{"decision":"block","reason":"test veto"}`)
	})
	b, e := cli(t.TempDir(), s.URL, "--settings", `{"hooks":{"Stop":[{"type":"prompt","prompt":"evaluate completion"}]}}`, "-p", "do task").CombinedOutput()
	check(t, e != nil && strings.Contains(string(b), "test veto"), string(b))
}
