package tests

import (
	"agy/internal/harness"
	"agy/internal/provider"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestMaxTokenSettings(t *testing.T) {
	t.Setenv("AGY_MAX_TOKENS", "444")
	n, err := provider.ResolveMaxTokens(0, 12)
	must(t, err)
	check(t, n == 444, n)
	for _, tt := range []struct {
		env  string
		args []string
		want int
	}{
		{"", nil, 131072},
		{"", []string{"--settings", `{"max_output_tokens":512}`}, 512},
		{"701", []string{"--settings", `{"max_output_tokens":400}`}, 701},
		{"invalid", []string{"--max-tokens", "295"}, 295},
		{"500", []string{"--max-tokens=600"}, 600},
		{"0", nil, 0}, {"-1", nil, 0}, {"not-a-number", nil, 0},
		{"500", []string{"--max-tokens", "0"}, 0},
		{"", []string{"--max-tokens", "-10"}, 0},
	} {
		var count atomic.Int32
		srv := mock(t, func(_ int, req provider.Request) provider.Block {
			count.Add(1)
			if req.MaxTokens != tt.want {
				t.Errorf("%v sent max_tokens=%d", tt, req.MaxTokens)
			}
			return message("ok")
		})
		cmd := cli(t.TempDir(), srv.URL, append([]string{"-p", "test"}, tt.args...)...)
		cmd.Env = append(cmd.Env, "AGY_MAX_TOKENS="+tt.env)
		b, err := cmd.CombinedOutput()
		if tt.want == 0 {
			check(t, err != nil && count.Load() == 0 && strings.Contains(strings.ToLower(string(b)), "token"), tt, string(b))
		} else {
			must(t, err)
			check(t, count.Load() == 1, tt)
		}
	}
}

func TestMaxTokensTextContinuation(t *testing.T) {
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req provider.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		n := int(count.Add(1))
		if len(req.Messages) != 2*n-1 || req.MaxTokens != 17 {
			t.Errorf("bad continuation request %d %+v", n, req)
		}
		if n > 1 && req.Messages[len(req.Messages)-2].Role != "assistant" {
			t.Error("missing text prefix")
		}
		stop := "max_tokens"
		if n == 3 {
			stop = "end_turn"
		}
		fmt.Fprintf(w, `{"stop_reason":"%s","content":[{"type":"text","text":"part%d"}],"usage":{"input_tokens":4,"output_tokens":2}}`, stop, n)
	}))
	defer srv.Close()
	c := provider.Client{BaseURL: srv.URL}
	backing := []provider.Message{provider.User("prompt"), provider.User("unchanged")}
	var deltas strings.Builder
	res, err := c.Generate(t.Context(), provider.Request{Model: "mock", MaxTokens: 17, Messages: backing[:1]}, func(s string) { deltas.WriteString(s) })
	must(t, err)
	check(t, count.Load() == 3 && res.Text() == "part1part2part3" && res.Text() == deltas.String() && res.Usage.Input == 12 && res.Usage.Output == 6, res)
	check(t, backing[1].Content[0].Text == "unchanged", "overwrote caller history")
}

func truncatedToolStream(w http.ResponseWriter, closed bool) {
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprint(w, `data: {"type":"message_start","message":{"usage":{"input_tokens":10}}}

data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","name":"write_file","id":"unsafe-sibling","input":{"Path":"partial","Content":"must not run"}}}

data: {"type":"content_block_stop","index":0}

data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","name":"write_file","id":"cut","input":{}}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"Path\":\"truncated"}}

`)
	if closed {
		fmt.Fprint(w, "data: {\"type\":\"content_block_stop\",\"index\":1}\n\n")
	}
	fmt.Fprint(w, `data: {"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":16}}

data: {"type":"message_stop"}

`)
}

func TestTruncatedToolBatchNeverRuns(t *testing.T) {
	root := t.TempDir()
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := count.Add(1)
		data, err := io.ReadAll(r.Body)
		if err != nil || !json.Valid(data) || strings.Contains(string(data), "unsafe-sibling") {
			t.Error("invalid or partially replayed batch")
		}
		if n <= 2 {
			truncatedToolStream(w, n == 1)
			return
		}
		fmt.Fprint(w, `{"stop_reason":"end_turn","content":[{"type":"text","text":"recovered"}]}`)
	}))
	defer srv.Close()
	out := runCLI(t, root, srv.URL, "", "-p", "recover")
	check(t, count.Load() == 3 && strings.TrimSpace(out) == "recovered", out, count.Load())
	_, err := os.Stat(filepath.Join(root, "partial"))
	check(t, os.IsNotExist(err), "valid sibling of incomplete tool executed")
}

func TestTruncationBudget(t *testing.T) {
	for _, kind := range []string{"text", "empty", "tool"} {
		t.Run(kind, func(t *testing.T) {
			var count atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if count.Add(1) > 3 {
					w.WriteHeader(401)
					return
				}
				switch kind {
				case "tool":
					truncatedToolStream(w, true)
				case "text":
					fmt.Fprint(w, `{"stop_reason":"max_tokens","content":[{"type":"text","text":"partial"}]}`)
				case "empty":
					fmt.Fprint(w, `{"stop_reason":"max_tokens","content":[]}`)
				}
			}))
			defer srv.Close()
			b, err := cli(t.TempDir(), srv.URL, "-p", "recover", "--output-format", "json").CombinedOutput()
			check(t, err != nil && count.Load() == 3 && strings.Contains(string(b), "max_tokens") && !strings.Contains(string(b), `"result"`), string(b), count.Load())
		})
	}
}

func TestMaxTokensCompleteToolAndMachineGuard(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"stop_reason":"max_tokens","content":[{"type":"tool_use","id":"valid","name":"read_file","input":{"Path":"readme"}}]}`)
	}))
	defer srv.Close()
	c := provider.Client{BaseURL: srv.URL}
	res, err := c.Generate(t.Context(), provider.Request{Model: "test"}, nil)
	must(t, err)
	check(t, len(res.Content) == 1 && res.Content[0].ID == "valid", res)
	m := harness.Machine{Generate: func(context.Context, []provider.Message) (provider.Response, error) {
		return provider.Response{Stop: "max_tokens", Content: []provider.Block{message("partial")}}, nil
	}, Save: func(string, any) error { t.Fatal("saved incomplete response"); return nil }}
	_, err = m.Advance(t.Context(), nil)
	check(t, err != nil && strings.Contains(err.Error(), "max_tokens") && m.Status == harness.ERROR, err)
}
