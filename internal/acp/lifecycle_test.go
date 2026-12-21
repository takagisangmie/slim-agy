package acp

import (
	"agy/internal/cascade"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

func TestPendingPromptsTeardown(t *testing.T) {
	for _, action := range []string{"session/close", "shutdown", "EOF", "reply"} {
		t.Run(action, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			s := Server{Manager: cascade.New(t.TempDir()), Run: func(ctx context.Context, _, text string, _ func(string, string)) (string, error) {
				return Ask(ctx)(text)
			}}
			in, client := io.Pipe()
			output, out := io.Pipe()
			defer client.Close()
			defer output.Close()
			done := make(chan error, 1)
			go func() { defer out.Close(); done <- s.Serve(ctx, in, out) }()
			stop := context.AfterFunc(ctx, func() { output.Close(); client.Close() })
			defer stop()
			dec := json.NewDecoder(output)
			var start struct{ Result struct{ SessionID string } }
			fmt.Fprintln(client, `{"jsonrpc":"2.0","id":1,"method":"session/new"}`)
			if err := dec.Decode(&start); err != nil || start.Result.SessionID == "" {
				t.Fatal(err)
			}
			sid := start.Result.SessionID
			prompt, method := "choose", "session/ask_question"
			if action == "reply" || action == "session/close" {
				prompt, method = "allow? [y] once", "session/request_permission"
			}
			fmt.Fprintf(client, "{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"session/prompt\",\"params\":{\"sessionId\":%q,\"prompt\":%q}}\n", sid, prompt)
			var req struct{ ID, Method string }
			if err := dec.Decode(&req); err != nil || req.Method != method || req.ID == "" {
				t.Fatal(req, err)
			}
			switch action {
			case "EOF":
				client.Close()
			case "reply":
				fmt.Fprintf(client, "{\"jsonrpc\":\"2.0\",\"id\":%q,\"result\":{\"outcome\":{\"outcome\":\"selected\",\"optionId\":\"once\"}}}\n", req.ID)
			default:
				fmt.Fprintf(client, "{\"jsonrpc\":\"2.0\",\"method\":%q,\"params\":{\"sessionId\":%q}}\n", action, sid)
			}
			var reply json.RawMessage
			if err := dec.Decode(&reply); err != nil {
				t.Fatal(err)
			}
			if action == "reply" {
				if !strings.Contains(string(reply), `"text":"y"`) {
					t.Fatal(string(reply))
				}
				if err := dec.Decode(&reply); err != nil || !strings.Contains(string(reply), "end_turn") {
					t.Fatal(err, string(reply))
				}
			} else if !strings.Contains(string(reply), "cancelled") {
				t.Fatal(string(reply))
			}
			client.Close()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("ACP stuck on pending prompt")
			}
		})
	}
}
