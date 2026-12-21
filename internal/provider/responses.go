package provider

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strings"
)

func responsesEndpoint(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	path := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(path, "/responses") {
		path = strings.TrimSuffix(path, "/v1") + "/v1/responses"
	}
	u.Path = path
	return u.String()
}

func responsesRequest(r Request) any {
	var input []any
	for _, msg := range r.Messages {
		role := msg.Role
		if role != "assistant" {
			role = "user"
		}
		var parts []any
		var attachments []any
		flushParts := func() {
			if len(parts) > 0 {
				input = append(input, map[string]any{"type": "message", "role": role, "content": parts})
				parts = nil
			}
		}
		textType := "input_text"
		if role == "assistant" {
			textType = "output_text"
		}
		for _, b := range msg.Content {
			switch b.Type {
			case "text":
				if b.Text != "" || len(msg.Content) == 1 {
					parts = append(parts, map[string]any{"type": textType, "text": b.Text})
				}
			case "image":
				if b.Source != nil {
					parts = append(parts, map[string]any{
						"type":      "input_image",
						"image_url": "data:" + b.Source.MediaType + ";base64," + b.Source.Data,
					})
				}
			case "tool_use":
				flushParts()
				args := string(b.Input)
				if strings.TrimSpace(args) == "" {
					args = "{}"
				}
				input = append(input, map[string]any{
					"type":      "function_call",
					"call_id":   b.ID,
					"name":      b.Name,
					"arguments": args,
				})
			case "tool_result":
				flushParts()
				input = append(input, map[string]any{
					"type":    "function_call_output",
					"call_id": b.ToolUseID,
					"output":  b.Content,
				})
				if b.Image != nil {
					attachments = append(attachments,
						map[string]any{"type": "input_text", "text": "Image for " + b.ToolUseID},
						map[string]any{"type": "input_image", "image_url": "data:" + b.Image.MediaType + ";base64," + b.Image.Data},
					)
				}
			}
		}
		flushParts()
		if len(attachments) > 0 {
			input = append(input, map[string]any{"type": "message", "role": "user", "content": attachments})
		}
	}
	body := map[string]any{
		"model":             r.Model,
		"input":             input,
		"max_output_tokens": r.MaxTokens,
		"stream":            r.Stream,
	}
	if r.System != "" {
		body["instructions"] = r.System
	}
	if effort := r.OutputConfig["effort"]; effort != "" {
		body["reasoning"] = map[string]string{"effort": effort}
	}
	if len(r.Tools) > 0 {
		tools := make([]any, 0, len(r.Tools))
		for _, t := range r.Tools {
			tools = append(tools, map[string]any{
				"type":        "function",
				"name":        t.Name,
				"description": t.Description,
				"parameters":  t.Schema,
			})
		}
		body["tools"] = tools
	}
	return body
}

type responsesItem struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	Content   []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Summary []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"summary"`
}

type responsesPayload struct {
	Status            string          `json:"status"`
	Error             json.RawMessage `json:"error"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Output []responsesItem `json:"output"`
	Usage  *struct {
		Input   int `json:"input_tokens"`
		Output  int `json:"output_tokens"`
		Details struct {
			Cached int `json:"cached_tokens"`
		} `json:"input_tokens_details"`
	} `json:"usage"`
}

func readResponses(rd io.Reader, stream bool, delta func(string)) (Response, error) {
	var res Response
	var reasoning, text strings.Builder
	calls := map[int]*chatCall{}
	callOrder := []int{}
	ensureCall := func(idx int) *chatCall {
		if c := calls[idx]; c != nil {
			return c
		}
		c := &chatCall{Index: idx}
		calls[idx] = c
		callOrder = append(callOrder, idx)
		return c
	}
	applyPayload := func(p responsesPayload, emitText bool) error {
		if len(p.Error) > 0 && string(p.Error) != "null" || p.Status == "failed" {
			return errors.New("responses request failed")
		}
		if u := p.Usage; u != nil {
			cached := min(u.Input, u.Details.Cached)
			res.Usage = Usage{Input: u.Input - cached, CacheRead: cached, Output: u.Output}
		}
		if p.IncompleteDetails != nil && (p.IncompleteDetails.Reason == "max_output_tokens" || p.IncompleteDetails.Reason == "max_tokens") {
			res.Stop = "max_tokens"
		}
		for i, item := range p.Output {
			switch item.Type {
			case "reasoning":
				if reasoning.Len() == 0 {
					for _, s := range item.Summary {
						reasoning.WriteString(s.Text)
					}
				}
			case "message":
				if text.Len() == 0 {
					for _, c := range item.Content {
						if c.Text != "" {
							text.WriteString(c.Text)
							if emitText && delta != nil {
								delta(c.Text)
							}
						}
					}
				}
			case "function_call":
				c := ensureCall(i)
				if item.CallID != "" {
					c.ID = item.CallID
				} else if c.ID == "" {
					c.ID = item.ID
				}
				if item.Name != "" {
					c.Function.Name = item.Name
				}
				if item.Arguments != "" {
					c.Function.Arguments = item.Arguments
				}
			}
		}
		return nil
	}
	if stream {
		sc := bufio.NewScanner(rd)
		sc.Buffer(nil, 16<<20)
		done := false
		for sc.Scan() {
			line, ok := strings.CutPrefix(sc.Text(), "data:")
			if !ok {
				continue
			}
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if line == "[DONE]" {
				done = true
				break
			}
			var ev struct {
				Type        string            `json:"type"`
				OutputIndex int               `json:"output_index"`
				Delta       string            `json:"delta"`
				Arguments   string            `json:"arguments"`
				Item        *responsesItem    `json:"item"`
				Response    *responsesPayload `json:"response"`
			}
			if json.Unmarshal([]byte(line), &ev) != nil {
				return res, invalid
			}
			switch ev.Type {
			case "response.output_text.delta":
				text.WriteString(ev.Delta)
				if delta != nil && ev.Delta != "" {
					delta(ev.Delta)
				}
			case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
				reasoning.WriteString(ev.Delta)
			case "response.output_item.added":
				if ev.Item != nil && ev.Item.Type == "function_call" {
					c := ensureCall(ev.OutputIndex)
					if ev.Item.CallID != "" {
						c.ID = ev.Item.CallID
					} else if ev.Item.ID != "" {
						c.ID = ev.Item.ID
					}
					c.Function.Name = ev.Item.Name
					c.Function.Arguments = ev.Item.Arguments
				}
			case "response.function_call_arguments.delta":
				if ev.OutputIndex < 0 || ev.OutputIndex > 4096 {
					return res, invalid
				}
				ensureCall(ev.OutputIndex).Function.Arguments += ev.Delta
			case "response.function_call_arguments.done":
				if ev.OutputIndex < 0 || ev.OutputIndex > 4096 {
					return res, invalid
				}
				if ev.Arguments != "" {
					ensureCall(ev.OutputIndex).Function.Arguments = ev.Arguments
				}
			case "response.output_item.done":
				if ev.Item != nil && ev.Item.Type == "function_call" {
					c := ensureCall(ev.OutputIndex)
					if ev.Item.CallID != "" {
						c.ID = ev.Item.CallID
					} else if c.ID == "" {
						c.ID = ev.Item.ID
					}
					if ev.Item.Name != "" {
						c.Function.Name = ev.Item.Name
					}
					if ev.Item.Arguments != "" {
						c.Function.Arguments = ev.Item.Arguments
					}
				}
			case "response.completed", "response.incomplete":
				done = true
				if ev.Response != nil {
					if err := applyPayload(*ev.Response, false); err != nil {
						return res, err
					}
				}
			case "response.failed", "error":
				return res, errors.New("responses stream failed")
			}
		}
		if sc.Err() != nil {
			return res, sc.Err()
		}
		if !done {
			return res, invalid
		}
	} else {
		var p responsesPayload
		if json.NewDecoder(rd).Decode(&p) != nil {
			return res, invalid
		}
		if err := applyPayload(p, true); err != nil {
			return res, err
		}
	}
	if reasoning.Len() > 0 {
		res.Content = append(res.Content, Block{Type: "thinking", Thinking: reasoning.String()})
	}
	if text.Len() > 0 {
		res.Content = append(res.Content, Block{Type: "text", Text: text.String()})
	}
	for _, idx := range callOrder {
		c := calls[idx]
		res.Content = append(res.Content, Block{Type: "tool_use", ID: c.ID, Name: c.Function.Name, Input: json.RawMessage(c.Function.Arguments)})
	}
	if res.Stop == "" {
		if len(callOrder) > 0 {
			res.Stop = "tool_use"
		} else {
			res.Stop = "end_turn"
		}
	}
	return res, nil
}
