package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type Block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
	Thinking  string          `json:"thinking,omitempty"`
	Signature string          `json:"signature,omitempty"`
	Data      string          `json:"data,omitempty"`
}

func (b Block) MarshalJSON() ([]byte, error) {
	type plain Block
	// The field belonging to a block's type must survive replay even when empty.
	if b.Type == "thinking" && b.Thinking == "" {
		return json.Marshal(struct {
			plain
			Thinking string `json:"thinking"`
		}{plain(b), ""})
	}
	if b.Type == "text" && b.Text == "" {
		return json.Marshal(struct {
			plain
			Text string `json:"text"`
		}{plain(b), ""})
	}
	if b.Type == "tool_result" && b.Content == "" {
		return json.Marshal(struct {
			plain
			Content string `json:"content"`
		}{plain(b), ""})
	}
	return json.Marshal(plain(b))
}

type Message struct {
	Role    string  `json:"role"`
	Content []Block `json:"content"`
}

func User(text string) Message { return Message{"user", []Block{{Type: "text", Text: text}}} }

type Tool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Schema      any    `json:"input_schema"`
}
type Request struct {
	Model        string            `json:"model"`
	System       string            `json:"system,omitempty"`
	Messages     []Message         `json:"messages"`
	Tools        []Tool            `json:"tools,omitempty"`
	MaxTokens    int               `json:"max_tokens"`
	Stream       bool              `json:"stream"`
	OutputConfig map[string]string `json:"output_config,omitempty"`
}
type Usage struct {
	Input  int `json:"input_tokens"`
	Output int `json:"output_tokens"`
}
type Response struct {
	Content []Block `json:"content"`
	Stop    string  `json:"stop_reason"`
	Usage   Usage   `json:"usage"`
}

func (r Response) Text() string {
	var b strings.Builder
	for _, v := range r.Content {
		if v.Type == "text" {
			b.WriteString(v.Text)
		}
	}
	return b.String()
}

type ModelOutputRetryConfig struct{ Retries int }
type ModelAPIRetryConfig struct {
	Retries int
	Backoff time.Duration
}
type Client struct {
	BaseURL, Key, Format string
	HTTP                 *http.Client
	API                  ModelAPIRetryConfig
	Output               ModelOutputRetryConfig
}
type apiError struct{ status int }

func (e apiError) Error() string {
	if e.status == http.StatusUnauthorized || e.status == http.StatusForbidden {
		return fmt.Sprintf("HTTP %d %s. Run /logout or 'slim-agy auth login' to sign in with another key", e.status, http.StatusText(e.status))
	}
	return fmt.Sprintf("messages API returned HTTP %d", e.status)
}

var invalid = errors.New("invalid or incomplete model output")

func (c Client) Generate(ctx context.Context, r Request, delta func(string)) (Response, error) {
	if r.Model == "" || c.BaseURL == "" {
		return Response{}, errors.New("model and API base URL required")
	}
	if r.MaxTokens == 0 {
		r.MaxTokens = 16384
	}
	r.Stream = true
	api, out := c.API.Retries, c.Output.Retries
	for {
		res, e := c.generate(ctx, r, delta)
		if e == nil && len(res.Content) > 0 {
			valid := true
			hasOutput := false
			for _, b := range res.Content {
				if b.Type == "text" || b.Type == "tool_use" {
					hasOutput = true
				}
				if b.Type == "tool_use" && (b.Name == "" || b.ID == "" || !json.Valid(b.Input)) || b.Type == "text" && b.Text == "" {
					valid = false
				}
			}
			if valid && hasOutput {
				return res, nil
			}
		}
		if ctx.Err() != nil {
			return Response{}, ctx.Err()
		}
		var ae apiError
		switch {
		case e == nil || errors.Is(e, invalid):
			if out <= 0 {
				return Response{}, invalid
			}
			out--
		case errors.As(e, &ae) && ae.status == 400 && r.Stream:
			r.Stream = false
		case errors.As(e, &ae) && ae.status < 500 && ae.status != 429 && ae.status != 408:
			return Response{}, e
		default:
			if api <= 0 {
				return Response{}, e
			}
			api--
			select {
			case <-ctx.Done():
				return Response{}, ctx.Err()
			case <-time.After(c.API.Backoff * time.Duration(c.API.Retries-api)):
			}
		}
	}
}
func (c Client) generate(ctx context.Context, r Request, delta func(string)) (Response, error) {
	var res Response
	var payload any = r
	openAI := c.Format == "openai"
	if openAI {
		payload = chatRequest(r)
	}
	data, e := json.Marshal(payload)
	if e != nil {
		return res, e
	}
	target := strings.TrimSuffix(strings.TrimRight(c.BaseURL, "/"), "/v1") + "/v1/messages"
	if openAI {
		target = chatEndpoint(c.BaseURL)
	}
	req, e := http.NewRequestWithContext(ctx, "POST", target, bytes.NewReader(data))
	if e != nil {
		return res, errors.New("invalid endpoint")
	}
	req.Header.Set("Content-Type", "application/json")
	if openAI {
		if c.Key != "" {
			req.Header.Set("Authorization", "Bearer "+c.Key)
		}
	} else {
		req.Header.Set("anthropic-version", "2023-06-01")
		if c.Key != "" {
			req.Header.Set("x-api-key", c.Key)
		}
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	resp, e := client.Do(req)
	if e != nil {
		return res, errors.New("messages request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return res, apiError{resp.StatusCode}
	}
	rd := bufio.NewReader(resp.Body)
	peek, _ := rd.Peek(1)
	if openAI {
		return readChat(rd, strings.Contains(resp.Header.Get("Content-Type"), "event-stream") || len(peek) > 0 && strings.ContainsRune("de:", rune(peek[0])), delta)
	}
	if !strings.Contains(resp.Header.Get("Content-Type"), "event-stream") && (len(peek) == 0 || peek[0] != 'd' && peek[0] != 'e') {
		if json.NewDecoder(rd).Decode(&res) != nil {
			return res, invalid
		}
		if delta != nil && res.Text() != "" {
			delta(res.Text())
		}
		return res, nil
	}
	return stream(rd, delta)
}
func stream(rd io.Reader, delta func(string)) (Response, error) {
	var res Response
	type event struct {
		Type    string   `json:"type"`
		Index   int      `json:"index"`
		Block   Block    `json:"content_block"`
		Message Response `json:"message"`
		Usage   Usage    `json:"usage"`
		Delta   struct {
			Text      string `json:"text"`
			JSON      string `json:"partial_json"`
			Thinking  string `json:"thinking"`
			Signature string `json:"signature"`
			Stop      string `json:"stop_reason"`
		} `json:"delta"`
	}
	parts := map[int]*strings.Builder{}
	sc := bufio.NewScanner(rd)
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		line, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		line = strings.TrimSpace(line)
		if line == "[DONE]" {
			return res, nil
		}
		var ev event
		if json.Unmarshal([]byte(line), &ev) != nil {
			return res, invalid
		}
		i := ev.Index
		if i < 0 || i > 4096 {
			return res, invalid
		}
		switch ev.Type {
		case "message_start":
			res = ev.Message
		case "content_block_start":
			for len(res.Content) <= i {
				res.Content = append(res.Content, Block{})
			}
			res.Content[i] = ev.Block
			if delta != nil && ev.Block.Text != "" {
				delta(ev.Block.Text)
			}
		case "content_block_delta":
			if i >= len(res.Content) {
				return res, invalid
			}
			res.Content[i].Thinking += ev.Delta.Thinking
			res.Content[i].Signature += ev.Delta.Signature
			if ev.Delta.Text != "" {
				res.Content[i].Text += ev.Delta.Text
				if delta != nil {
					delta(ev.Delta.Text)
				}
			}
			if ev.Delta.JSON != "" {
				if parts[i] == nil {
					parts[i] = &strings.Builder{}
				}
				parts[i].WriteString(ev.Delta.JSON)
			}
		case "content_block_stop":
			if parts[i] != nil {
				res.Content[i].Input = json.RawMessage(parts[i].String())
				delete(parts, i)
			}
		case "message_delta":
			res.Stop = ev.Delta.Stop
			res.Usage.Output = ev.Usage.Output
		case "message_stop":
			if len(parts) > 0 {
				return res, invalid
			}
			return res, nil
		case "error":
			return res, errors.New("model stream failed")
		}
	}
	if sc.Err() != nil {
		return res, sc.Err()
	}
	return res, invalid
}
