package tests

import (
	"agy/internal/provider"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestOpenAISSEToolRoundTrip(t *testing.T) {
	t.Setenv("AGY_MAX_TOKENS", "")
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/prefix/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer mock" || r.Header.Get("x-api-key") != "" {
			t.Error("incorrect OpenAI envelope")
		}
		var body struct {
			Messages []struct {
				Role, Content string
				Reasoning     string `json:"reasoning_content"`
				ID            string `json:"tool_call_id"`
				Calls         []struct {
					ID       string
					Function struct{ Name, Arguments string }
				} `json:"tool_calls"`
			}
			Tools []struct {
				Type     string
				Function struct {
					Name       string
					Parameters map[string]any
				}
			}
			MaxTokens int             `json:"max_tokens"`
			Effort    string          `json:"reasoning_effort"`
			Cache     json.RawMessage `json:"cache_control"`
			Stream    bool
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if body.MaxTokens != 131072 {
			t.Errorf("unexpected OpenAI max_tokens %d", body.MaxTokens)
		}
		if body.Cache != nil || !body.Stream || len(body.Tools) != 1 || body.Tools[0].Function.Name != "read_file" || body.Tools[0].Function.Parameters["type"] != "object" || body.Effort != "high" || len(body.Messages) < 2 || body.Messages[0].Role != "system" || body.Messages[1].Content != "go" {
			t.Error("missing request fields")
		}
		if n.Add(1) == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, line := range []string{
				`{"choices":[{"delta":{"role":"assistant","reasoning_content":"rea"}}]}`,
				`{"choices":[{"delta":{"reasoning_content":"son","content":"I","tool_calls":[{"index":1,"id":"two","function":{"name":"other","arguments":"{}"}},{"index":0,"id":"one","function":{"name":"read_","arguments":"{\"Pa"}}]}}]}`,
				`{"choices":[{"delta":{"content":"O","tool_calls":[{"index":0,"function":{"name":"file","arguments":"th\":\"x\"}"}}]},"finish_reason":"tool_calls"}]}`,
				`{"choices":[],"usage":{"prompt_tokens":9,"completion_tokens":3}}`, "[DONE]"} {
				fmt.Fprintf(w, "data: %s\n\n", line)
			}
			return
		}
		m := body.Messages
		if len(m) != 5 || m[2].Reasoning != "reason" || len(m[2].Calls) != 2 || m[2].Calls[0].Function.Arguments != `{"Path":"x"}` || m[3].Role != "tool" || m[3].ID != "one" || m[3].Content != "result" || m[4].ID != "two" {
			t.Error("tool history corrupted")
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok","reasoning_content":"extra"},"finish_reason":"stop"}],"usage":{"prompt_tokens":13,"completion_tokens":2}}`)
	}))
	defer srv.Close()
	c := provider.Client{Format: "openai", BaseURL: srv.URL + "/prefix/v1/", Key: "mock"}
	req := provider.Request{Model: "m", System: "sys", Messages: []provider.Message{provider.User("go")}, Tools: []provider.Tool{{Name: "read_file", Schema: map[string]string{"type": "object"}}}, OutputConfig: map[string]string{"effort": "high"}}
	var parts []string
	res, err := c.Generate(t.Context(), req, func(s string) { parts = append(parts, s) })
	must(t, err)
	check(t, strings.Join(parts, "|") == "I|O" && res.Usage.Input == 9 && res.Usage.Output == 3 && res.Stop == "tool_use" && len(res.Content) == 4 && res.Content[2].ID == "one" && res.Content[2].Name == "read_file" && res.Content[3].ID == "two", res)
	req.Messages = append(req.Messages, provider.Message{Role: "assistant", Content: res.Content}, provider.Message{Role: "user", Content: []provider.Block{{Type: "tool_result", ToolUseID: "one", Content: "result"}, {Type: "tool_result", ToolUseID: "two"}}})
	c.BaseURL = srv.URL + "/prefix/v1/chat/completions"
	res, err = c.Generate(t.Context(), req, nil)
	must(t, err)
	check(t, res.Text() == "ok" && res.Content[0].Thinking == "extra" && res.Stop == "end_turn" && res.Usage.Input == 13 && res.Usage.Output == 2, res)
}

func TestOpenAIFallbackAndRetryBudgets(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Stream  bool
			Options any `json:"stream_options"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		i := n.Add(1)
		if r.URL.Path != "/v1/chat/completions" || req.Stream != (i == 1) || (req.Options != nil) != req.Stream {
			t.Error("bad retry request", i)
		}
		switch i {
		case 1:
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":{"message":"streaming is not supported"}}`)
		case 2:
			w.WriteHeader(429)
		case 3:
			fmt.Fprint(w, `{"choices":[{"message":{"tool_calls":[{"id":"bad","function":{"name":"x","arguments":"{"}}]}}]}`)
		default:
			fmt.Fprint(w, `{"choices":[{"message":{"content":null,"tool_calls":[{"id":"a","function":{"name":"x","arguments":"{}"}},{"id":"b","function":{"name":"y","arguments":"{}"}}]}}]}`)
		}
	}))
	defer srv.Close()
	c := provider.Client{Format: "openai", BaseURL: srv.URL, API: provider.ModelAPIRetryConfig{Retries: 1}, Output: provider.ModelOutputRetryConfig{Retries: 1}}
	res, err := c.Generate(t.Context(), provider.Request{Model: "m"}, nil)
	must(t, err)
	check(t, n.Load() == 4 && len(res.Content) == 2 && res.Content[1].Name == "y", res)
}
