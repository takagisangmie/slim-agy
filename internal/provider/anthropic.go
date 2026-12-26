package provider

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

type cacheControl struct {
	Type string `json:"type"`
}

type ImageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type Block struct {
	Source *ImageSource `json:"source,omitempty"`
	Image  *ImageSource `json:"-"` // nested image on a tool_result

	// Only set on the request-local copy, never decoded from a model response.
	cache     *cacheControl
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
	type fields Block
	type plain struct {
		fields
		Cache *cacheControl `json:"cache_control,omitempty"`
	}
	p := plain{fields(b), b.cache}
	// The field belonging to a block's type must survive replay even when empty.
	if b.Type == "thinking" && b.Thinking == "" {
		return json.Marshal(struct {
			plain
			Thinking string `json:"thinking"`
		}{p, ""})
	}
	if b.Type == "text" && b.Text == "" {
		return json.Marshal(struct {
			plain
			Text string `json:"text"`
		}{p, ""})
	}
	if b.Type == "tool_result" && b.Image != nil {
		return json.Marshal(struct {
			plain
			Content []Block `json:"content"`
		}{p, []Block{{Type: "text", Text: b.Content}, {Type: "image", Source: b.Image}}})
	}
	if b.Type == "tool_result" && b.Content == "" {
		return json.Marshal(struct {
			plain
			Content string `json:"content"`
		}{p, ""})
	}
	return json.Marshal(p)
}

func (b *Block) UnmarshalJSON(raw []byte) error {
	type fields Block
	var v struct {
		fields
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	*b = Block(v.fields)
	if len(v.Content) == 0 {
		return nil
	}
	if v.Content[0] != '[' {
		return json.Unmarshal(v.Content, &b.Content)
	}
	var parts []Block
	if err := json.Unmarshal(v.Content, &parts); err != nil {
		return err
	}
	for _, part := range parts {
		switch part.Type {
		case "text":
			b.Content += part.Text
		case "image":
			b.Image = part.Source
		}
	}
	return nil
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
	// SessionID is transport metadata, never part of the model payload.
	SessionID    string            `json:"-"`
	Model        string            `json:"model"`
	System       string            `json:"system,omitempty"`
	Messages     []Message         `json:"messages"`
	Tools        []Tool            `json:"tools,omitempty"`
	MaxTokens    int               `json:"max_tokens"`
	Stream       bool              `json:"stream"`
	OutputConfig map[string]string `json:"output_config,omitempty"`
}

// MarshalJSON emits the native Messages wire format. The OpenAI adapter
// constructs its own payload and never sees these request-only markers.
func (r Request) MarshalJSON() ([]byte, error) {
	type request Request
	type wireTool struct {
		Tool
		Cache *cacheControl `json:"cache_control,omitempty"`
	}
	payload := struct {
		request
		System []Block    `json:"system,omitempty"`
		Tools  []wireTool `json:"tools,omitempty"`
	}{request: request(r)}
	marker := &cacheControl{Type: "ephemeral"}
	if r.System != "" {
		payload.System = []Block{{Type: "text", Text: r.System, cache: marker}}
	}
	if len(r.Tools) > 0 {
		payload.Tools = make([]wireTool, len(r.Tools))
		for i, t := range r.Tools {
			payload.Tools[i].Tool = t
		}
		payload.Tools[len(r.Tools)-1].Cache = marker
	}
	for i := len(r.Messages) - 1; i >= 0; i-- {
		msg := r.Messages[i]
		if msg.Role != "user" {
			continue
		}
		for j := len(msg.Content) - 1; j >= 0; j-- {
			if kind := msg.Content[j].Type; kind == "thinking" || kind == "redacted_thinking" {
				continue
			}
			payload.Messages = slices.Clone(r.Messages)
			payload.Messages[i].Content = slices.Clone(msg.Content)
			payload.Messages[i].Content[j].cache = marker
			break
		}
		break
	}
	return json.Marshal(payload)
}

// Accept both legacy string prompts and the block array emitted above.
// Decoding drops cache metadata so replay always computes fresh breakpoints.
func (r *Request) UnmarshalJSON(data []byte) error {
	type request Request
	var raw struct {
		request
		System json.RawMessage `json:"system"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if len(raw.System) > 0 {
		if raw.System[0] == '[' {
			var blocks []Block
			if err := json.Unmarshal(raw.System, &blocks); err != nil {
				return err
			}
			for _, b := range blocks {
				raw.request.System += b.Text
			}
		} else if err := json.Unmarshal(raw.System, &raw.request.System); err != nil {
			return err
		}
	}
	*r = Request(raw.request)
	return nil
}

type Usage struct {
	CacheRead int `json:"cache_read_input_tokens,omitempty"`
	Input     int `json:"input_tokens"`
	Output    int `json:"output_tokens"`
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
	// Fit runs before every attempt, including private continuation messages.
	Fit                  func(Request) (Request, error)
	BaseURL, Key, Format string
	HTTP                 *http.Client
	API                  ModelAPIRetryConfig
	Output               ModelOutputRetryConfig
}
type apiError struct {
	unavailable       bool
	status            int
	streamUnsupported bool
	retryAfter        time.Duration
}

var certificateFailure = errors.New("TLS certificate verification failed. Check the provider host and trusted certificates")
var timeoutFailure = errors.New("model request timed out. Retry or increase --print-timeout")

func PermanentRequestError(err error) bool {
	var e apiError
	return errors.Is(err, certificateFailure) || errors.As(err, &e) && (e.unavailable || e.status >= 400 && e.status < 500 && e.status != 408 && e.status != 429)
}
func Retryable(err error) bool {
	if PermanentRequestError(err) {
		return false
	}
	var ae apiError
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, timeoutFailure) || errors.Is(err, connectionFailure) || errors.As(err, &ae) && (ae.status == 408 || ae.status == 429 || ae.status >= 500)
}

var connectionFailure = errors.New("messages request failed")

func (e apiError) Error() string {
	if e.unavailable {
		return fmt.Sprintf("HTTP %d model unavailable for this account. Check --model and provider access", e.status)
	}
	if e.status == 408 || e.status == 504 {
		return fmt.Sprintf("HTTP %d %s", e.status, timeoutFailure)
	}
	if e.status == http.StatusUnauthorized || e.status == http.StatusForbidden {
		return fmt.Sprintf("HTTP %d %s. Run /logout or 'slim-agy auth login' to sign in with another key", e.status, http.StatusText(e.status))
	}
	return fmt.Sprintf("messages API returned HTTP %d", e.status)
}

var invalid = errors.New("invalid or incomplete model output")

const DefaultMaxTokens = 131072
const maxContinuations = 2

// ResolveMaxTokens keeps the context reserve, native and OpenAI requests in sync.
func ResolveMaxTokens(explicit, configured int) (int, error) {
	if explicit != 0 {
		if explicit < 0 {
			return 0, errors.New("max_tokens must be positive")
		}
		return explicit, nil
	}
	if raw := os.Getenv("AGY_MAX_TOKENS"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return 0, errors.New("AGY_MAX_TOKENS must be a positive integer")
		}
		return n, nil
	}
	if configured < 0 {
		return 0, errors.New("max_output_tokens must be positive")
	}
	if configured > 0 {
		return configured, nil
	}
	return DefaultMaxTokens, nil
}

// A complete tool batch can still be dispatched at the token boundary.
// One incomplete argument invalidates the entire batch to avoid partial effects.
func (r Response) Truncated() bool {
	if r.Stop != "max_tokens" {
		return false
	}
	found := false
	for _, b := range r.Content {
		if b.Type != "tool_use" {
			continue
		}
		input := bytes.TrimSpace(b.Input)
		if b.Name == "" || b.ID == "" || len(input) == 0 || input[0] != '{' || !json.Valid(input) {
			return true
		}
		found = true
	}
	return !found
}

func (c Client) Generate(ctx context.Context, r Request, delta func(string)) (Response, error) {
	if r.Model == "" || c.BaseURL == "" {
		return Response{}, errors.New("model and API base URL required")
	}
	limit, err := ResolveMaxTokens(r.MaxTokens, 0)
	if err != nil {
		return Response{}, err
	}
	r.MaxTokens = limit
	r.Stream = true
	api, out := c.API.Retries, c.Output.Retries
	var prior Usage
	var prefix []Block
	continuations := 0
	for {
		if c.Fit != nil {
			r, err = c.Fit(r)
			if err != nil {
				return Response{}, err
			}
		}
		res, e := c.generate(ctx, r, delta)
		if res.Stop == "max_tokens" && (e != nil || res.Truncated()) {
			if ctx.Err() != nil {
				return Response{}, ctx.Err()
			}
			if continuations >= maxContinuations {
				return Response{}, fmt.Errorf("max_tokens reached after %d continuations. Increase --max-tokens or request a smaller change", maxContinuations)
			}
			continuations++
			prior.CacheRead += res.Usage.CacheRead
			prior.Input += res.Usage.Input
			prior.Output += res.Usage.Output
			// The continuation is private to this request. Never replay partial JSON
			// or run any sibling tools from a truncated batch.
			var fragment []Block
			instruction := "Continue exactly where the previous answer stopped. Do not repeat it. Keep the remaining answer short."
			for _, b := range res.Content {
				if b.Type == "tool_use" {
					instruction = "The previous tool input exceeded max_tokens. No tools ran. Retry with a smaller complete tool call and valid JSON."
				}
				if b.Type == "text" && b.Text != "" {
					fragment = append(fragment, b)
				}
			}
			r.Messages = slices.Clip(r.Messages)
			if len(fragment) > 0 {
				prefix = append(prefix, fragment...)
				r.Messages = append(r.Messages, Message{Role: "assistant", Content: fragment})
			}
			r.Messages = append(r.Messages, User(instruction))
			continue
		}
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
				if len(prefix) > 0 {
					res.Content = append(prefix, res.Content...)
				}
				res.Usage.CacheRead += prior.CacheRead
				res.Usage.Input += prior.Input
				res.Usage.Output += prior.Output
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
		case errors.As(e, &ae) && ae.streamUnsupported && r.Stream:
			r.Stream = false
		case PermanentRequestError(e):
			return Response{}, e
		default:
			if api <= 0 {
				return Response{}, e
			}
			api--
			delay := c.API.Backoff * time.Duration(c.API.Retries-api)
			if errors.As(e, &ae) && ae.retryAfter > delay {
				delay = ae.retryAfter
			}
			select {
			case <-ctx.Done():
				return Response{}, ctx.Err()
			case <-time.After(delay):
			}
		}
	}
}
func (r Request) Payload(format string) ([]byte, error) {
	switch format {
	case "openai":
		return json.Marshal(chatRequest(r))
	case "responses":
		return json.Marshal(responsesRequest(r))
	}
	return r.MarshalJSON()
}
func (c Client) generate(ctx context.Context, r Request, delta func(string)) (Response, error) {
	var res Response
	bearer := c.Format == "openai" || c.Format == "responses"
	data, e := r.Payload(c.Format)
	if e != nil {
		return res, e
	}
	target := strings.TrimSuffix(strings.TrimRight(c.BaseURL, "/"), "/v1") + "/v1/messages"
	switch c.Format {
	case "openai":
		target = chatEndpoint(c.BaseURL)
	case "responses":
		target = responsesEndpoint(c.BaseURL)
	}
	req, e := http.NewRequestWithContext(ctx, "POST", target, bytes.NewReader(data))
	if e != nil {
		return res, errors.New("invalid endpoint")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-session-id", sessionHeader(r.SessionID))
	if bearer {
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
		var cert *tls.CertificateVerificationError
		if errors.As(e, &cert) {
			return res, certificateFailure
		}
		var ne net.Error
		if errors.As(e, &ne) && ne.Timeout() {
			return res, timeoutFailure
		}
		return res, connectionFailure
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		ae := apiError{status: resp.StatusCode}
		if secs, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && secs > 0 {
			ae.retryAfter = min(30*time.Second, time.Duration(secs)*time.Second)
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		s := strings.ToLower(string(raw))
		for _, marker := range []string{"model_not_found", "model_not_available", "model_access_denied", "unsupported_model", "model is unavailable for", "model is not available for", "model is not enabled", "access to this model", "model does not exist", "not licensed for"} {
			if strings.Contains(s, marker) {
				ae.unavailable = true
				break
			}
		}
		if resp.StatusCode == 400 && r.Stream && !ae.unavailable {
			// Only negotiate non-streaming when the endpoint explicitly rejects streaming.
			ae.streamUnsupported = !strings.Contains(s, "invalid_request_error") && (strings.Contains(s, "streaming is not supported") || strings.Contains(s, "unsupported_stream") || strings.Contains(s, "stream is not supported"))
		}
		return res, ae
	}
	rd := bufio.NewReader(resp.Body)
	peek, _ := rd.Peek(1)
	isSSE := strings.Contains(resp.Header.Get("Content-Type"), "event-stream") || len(peek) > 0 && strings.ContainsRune("de:", rune(peek[0]))
	switch c.Format {
	case "openai":
		return readChat(rd, isSSE, delta)
	case "responses":
		return readResponses(rd, isSSE, delta)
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
	// An unclosed tool can still have a placeholder input of {}.
	openTools := map[int]bool{}
	sc := bufio.NewScanner(rd)
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		line, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		line = strings.TrimSpace(line)
		if line == "[DONE]" {
			if len(parts) > 0 || len(openTools) > 0 {
				return res, invalid
			}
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
			if ev.Block.Type == "tool_use" {
				openTools[i] = true
			}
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
			delete(openTools, i)
			if parts[i] != nil {
				res.Content[i].Input = json.RawMessage(parts[i].String())
				delete(parts, i)
			}
		case "message_delta":
			res.Stop = ev.Delta.Stop
			if ev.Usage.Input > 0 {
				res.Usage.Input = ev.Usage.Input
			}
			if ev.Usage.CacheRead > 0 {
				res.Usage.CacheRead = ev.Usage.CacheRead
			}
			res.Usage.Output = ev.Usage.Output
		case "message_stop":
			if len(parts) > 0 || len(openTools) > 0 {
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
