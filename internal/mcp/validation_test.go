package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func Test165ValidateURLAndFilterHeaders(t *testing.T) {
	good := []string{
		"https://example.com/mcp",
		"http://127.0.0.1:8080/rpc",
		"http://[::1]:8080/mcp",
	}
	for _, u := range good {
		if err := ValidateURL(u); err != nil {
			t.Fatalf("expected valid URL %q, got %v", u, err)
		}
	}
	bad := []string{
		"https://user:secretpass@example.com/mcp",
		"https://example.com:/mcp",
		"https://exämple.com/mcp",
		"https://example.com/mcp#frag",
		"https://example.com/mcp\\bad",
		"ftp://example.com/mcp",
		"https://example.com:0/mcp",
	}
	for _, u := range bad {
		err := ValidateURL(u)
		if err == nil {
			t.Fatalf("expected invalid URL %q to fail", u)
		}
		if strings.Contains(err.Error(), "secretpass") || strings.Contains(err.Error(), "example.com") {
			t.Fatalf("URL leaked into error: %v", err)
		}
	}

	clean, dropped := FilterHeaders(map[string]string{
		"Authorization":        "Bearer ok",
		"X-Custom":             "yes",
		"Host":                 "evil.invalid",
		"Content-Length":       "99",
		"Transfer-Encoding":    "chunked",
		"Mcp-Session-Id":       "forged",
		"Mcp-Protocol-Version": "1999",
		"Bad\r\nHeader":        "nope",
		"X-Ctrl":               "val\r\ninject",
	})
	if dropped != 7 || clean["Authorization"] != "Bearer ok" || clean["X-Custom"] != "yes" || len(clean) != 2 {
		t.Fatalf("unexpected header filter result: dropped=%d clean=%+v", dropped, clean)
	}
}

func Test165MCPToolSchemaAndToolSummary(t *testing.T) {
	var sawArgs atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string
			ID     any
			Params map[string]any
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		switch req.Method {
		case "initialize":
			fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26"}}`)
		case "notifications/initialized":
			w.WriteHeader(202)
		case "tools/list":
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%v,"result":{"tools":[
				{"name":"ok_plain","inputSchema":{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}},
				{"name":"ok_summary","inputSchema":{"type":"object","properties":{"q":{"type":"string"},"toolSummary":{"type":"string"}},"required":["q"]}},
				{"name":"bad_missing","inputSchema":{"type":"object","properties":{"a":{"type":"string"}},"required":["a","missing"]}},
				{"name":"bad_null","inputSchema":{"type":"object","properties":{"a":null},"required":["a"]}},
				{"name":"ok_composed","inputSchema":{"allOf":[{"type":"object"}],"required":["anything"]}},
				{"name":"ok_extra","inputSchema":{"type":"object","additionalProperties":true,"required":["extra"]}}
			]}}`, req.ID)
		case "tools/call":
			b, _ := json.Marshal(req.Params["arguments"])
			sawArgs.Store(string(b))
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%v,"result":{"content":[{"type":"text","text":"done"}]}}`, req.ID)
		}
	}))
	defer srv.Close()

	c := new(Client)
	defer c.Close()
	cfg := Config{URL: srv.URL}

	// Lazy tools/call with toolSummary before tools/list should discover, strip undeclared toolSummary.
	if _, err := c.Call(t.Context(), cfg, "", nil, "tools/call", object{
		"name":      "ok_plain",
		"arguments": map[string]any{"q": "hi", "toolSummary": "should-strip"},
	}); err != nil {
		t.Fatal(err)
	}
	if got := sawArgs.Load().(string); strings.Contains(got, "toolSummary") {
		t.Fatalf("undeclared toolSummary was forwarded: %s", got)
	}

	// Declared toolSummary must be preserved.
	if _, err := c.Call(t.Context(), cfg, "", nil, "tools/call", object{
		"name":      "ok_summary",
		"arguments": map[string]any{"q": "hi", "toolSummary": "keep-me"},
	}); err != nil {
		t.Fatal(err)
	}
	if got := sawArgs.Load().(string); !strings.Contains(got, "keep-me") {
		t.Fatalf("declared toolSummary was stripped: %s", got)
	}

	// Invalid tools must be filtered out of tools/list and rejected on call.
	raw, err := c.Call(t.Context(), cfg, "", nil, "tools/list", object{})
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Contains(text, "bad_missing") || strings.Contains(text, "bad_null") {
		t.Fatalf("invalid tools remained in list: %s", text)
	}
	if !strings.Contains(text, "ok_composed") || !strings.Contains(text, "ok_extra") || !strings.Contains(text, "disabled 2 invalid MCP tool") {
		t.Fatalf("unexpected tools/list output: %s", text)
	}
	for _, bad := range []string{"bad_missing", "bad_null"} {
		if _, err := c.Call(t.Context(), cfg, "", nil, "tools/call", object{"name": bad, "arguments": map[string]any{}}); err == nil {
			t.Fatalf("expected disabled tool %s to fail", bad)
		}
	}
}

func Test165CanceledLoadPreservesStatus(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string
			ID     any
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Method {
		case "initialize":
			fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26"}}`)
		case "notifications/initialized":
			w.WriteHeader(202)
		case "tools/list":
			select {
			case <-started:
			default:
				close(started)
			}
			<-r.Context().Done()
		}
	}))
	defer srv.Close()

	c := new(Client)
	defer c.Close()
	cfg := Config{URL: srv.URL}
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-started
		cancel()
	}()
	_, err := c.Call(ctx, cfg, "", nil, "tools/list", object{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if got := c.Status(); got != "not connected" {
		t.Fatalf("canceled initial load overwrote status: %q", got)
	}
}
