package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func Test164ElicitationPerTurn(t *testing.T) {
	answers := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string
			ID     any
			Result json.RawMessage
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
		case "":
			answers <- string(req.Result)
			w.WriteHeader(202)
		case "tools/call":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintln(w, `data: {"jsonrpc":"2.0","id":"ask","method":"elicitation/create","params":{"message":"Confirm?\u001b","requestedSchema":{"type":"object"}}}`)
			fmt.Fprintf(w, "\ndata: {\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{}}\n\n", req.ID)
		default:
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%v,"result":null}`, req.ID)
		}
	}))
	defer srv.Close()
	c := new(Client)
	defer c.Close()
	cfg := Config{URL: srv.URL}
	for _, v := range []string{"y", "n"} {
		ctx := WithAsk(t.Context(), func(q string) (string, error) {
			if strings.ContainsRune(q, 27) {
				t.Error("terminal injection")
			}
			return v, nil
		})
		if _, err := c.Call(ctx, cfg, "", nil, "tools/call", object{}); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-answers:
			if v == "y" && !strings.Contains(got, `"content":{}`) || v == "n" && !strings.Contains(got, "decline") {
				t.Fatal(got)
			}
		default:
			t.Fatal("no form reply")
		}
	}
	if _, err := c.Call(t.Context(), cfg, "", nil, "tools/list", object{}); err == nil {
		t.Fatal("null result")
	}
}
func Test164CancelWhileQueued(t *testing.T) {
	c := new(Client)
	c.setup()
	defer c.Close()
	c.slot <- struct{}{}
	defer func() { <-c.slot }()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := c.Call(ctx, Config{}, "", nil, "tools/list", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}
