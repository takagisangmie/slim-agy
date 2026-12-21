package provider

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strings"
)

func chatEndpoint(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	path := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(path, "/chat/completions") {
		path = strings.TrimSuffix(path, "/v1") + "/v1/chat/completions"
	}
	u.Path = path
	return u.String()
}

type chatFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}
type chatCall struct {
	Index    int          `json:"index,omitempty"`
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function chatFunction `json:"function"`
}
type imagePart struct {
	Type     string            `json:"type"`
	Text     string            `json:"text,omitempty"`
	ImageURL map[string]string `json:"image_url,omitempty"`
}

func imageURL(src *ImageSource) imagePart {
	return imagePart{Type: "image_url", ImageURL: map[string]string{"url": "data:" + src.MediaType + ";base64," + src.Data}}
}

type chatMessage struct {
	Parts     []imagePart `json:"-"`
	Role      string      `json:"role"`
	Content   string      `json:"content"`
	Reasoning string      `json:"reasoning_content,omitempty"`
	Calls     []chatCall  `json:"tool_calls,omitempty"`
	CallID    string      `json:"tool_call_id,omitempty"`
}

func (m chatMessage) MarshalJSON() ([]byte, error) {
	type fields chatMessage
	if len(m.Parts) == 0 {
		return json.Marshal(fields(m))
	}
	return json.Marshal(struct {
		fields
		Content []imagePart `json:"content"`
	}{fields(m), m.Parts})
}

func chatRequest(r Request) any {
	var messages []chatMessage
	if r.System != "" {
		messages = append(messages, chatMessage{Role: "system", Content: r.System})
	}
	for _, msg := range r.Messages {
		m := chatMessage{Role: msg.Role}
		var attachments []imagePart
		flushText := func() {
			if m.Content != "" {
				m.Parts = append(m.Parts, imagePart{Type: "text", Text: m.Content})
				m.Content = ""
			}
		}
		flush := func() {
			if len(m.Parts) > 0 {
				flushText()
			}
			if len(m.Parts) > 0 || m.Content != "" || m.Reasoning != "" || len(m.Calls) > 0 {
				messages = append(messages, m)
			}
			m = chatMessage{Role: msg.Role}
		}
		for _, b := range msg.Content {
			switch b.Type {
			case "text":
				m.Content += b.Text
			case "image":
				if b.Source != nil {
					flushText()
					m.Parts = append(m.Parts, imageURL(b.Source))
				}
			case "thinking":
				m.Reasoning += b.Thinking
			case "tool_use":
				args := string(b.Input)
				if strings.TrimSpace(args) == "" {
					args = "{}"
				}
				m.Calls = append(m.Calls, chatCall{Type: "function", ID: b.ID, Function: chatFunction{b.Name, args}})
			case "tool_result":
				flush()
				messages = append(messages, chatMessage{Role: "tool", CallID: b.ToolUseID, Content: b.Content})
				// Chat tool replies are text-only. Keep all call IDs adjacent, then
				// attach the images to the following user message.
				if b.Image != nil {
					attachments = append(attachments, imagePart{Type: "text", Text: "Image for " + b.ToolUseID}, imageURL(b.Image))
				}
			}
		}
		flush()
		if len(attachments) > 0 {
			messages = append(messages, chatMessage{Role: "user", Parts: attachments})
		}
	}
	body := map[string]any{"model": r.Model, "messages": messages, "stream": r.Stream, "max_tokens": r.MaxTokens}
	if r.Stream {
		body["stream_options"] = map[string]bool{"include_usage": true}
	}
	if effort := r.OutputConfig["effort"]; effort != "" {
		body["reasoning_effort"] = effort
	}
	if len(r.Tools) > 0 {
		var tools []any
		for _, t := range r.Tools {
			tools = append(tools, map[string]any{"type": "function", "function": map[string]any{"name": t.Name, "description": t.Description, "parameters": t.Schema}})
		}
		body["tools"] = tools
	}
	return body
}

type chatChunk struct {
	Error   json.RawMessage `json:"error"`
	Choices []struct {
		Index          int
		Delta, Message chatMessage
		Finish         string `json:"finish_reason"`
	}
	Usage *struct {
		Details struct {
			Cached int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
		Hit    int `json:"prompt_cache_hit_tokens"`
		Input  int `json:"prompt_tokens"`
		Output int `json:"completion_tokens"`
	}
}

func readChat(rd io.Reader, stream bool, delta func(string)) (Response, error) {
	var res Response
	var reasoning, content strings.Builder
	calls := map[int]*chatCall{}
	consume := func(raw []byte) error {
		var chunk chatChunk
		if json.Unmarshal(raw, &chunk) != nil {
			return invalid
		}
		if len(chunk.Error) > 0 && string(chunk.Error) != "null" {
			return errors.New("chat completion failed")
		}
		if u := chunk.Usage; u != nil {
			cached := min(u.Input, max(u.Details.Cached, u.Hit))
			res.Usage = Usage{Input: u.Input - cached, CacheRead: cached, Output: u.Output}
		}
		for _, choice := range chunk.Choices {
			if choice.Index != 0 {
				continue
			}
			m := choice.Message
			if stream {
				m = choice.Delta
			}
			if choice.Finish != "" {
				res.Stop = choice.Finish
				switch res.Stop {
				case "tool_calls":
					res.Stop = "tool_use"
				case "stop":
					res.Stop = "end_turn"
				case "length":
					res.Stop = "max_tokens"
				}
			}
			reasoning.WriteString(m.Reasoning)
			content.WriteString(m.Content)
			if delta != nil && m.Content != "" {
				delta(m.Content)
			}
			for i, frag := range m.Calls {
				if stream {
					i = frag.Index
				}
				if i < 0 || i > 4096 {
					return invalid
				}
				if calls[i] == nil {
					calls[i] = &chatCall{}
				}
				c := calls[i]
				c.ID += frag.ID
				c.Function.Name += frag.Function.Name
				c.Function.Arguments += frag.Function.Arguments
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
			if line == "[DONE]" {
				done = true
				break
			}
			if line != "" {
				if err := consume([]byte(line)); err != nil {
					return res, err
				}
			}
		}
		if sc.Err() != nil {
			return res, sc.Err()
		}
		if !done && res.Stop == "" {
			return res, invalid
		}
	} else {
		var raw json.RawMessage
		if json.NewDecoder(rd).Decode(&raw) != nil {
			return res, invalid
		}
		if err := consume(raw); err != nil {
			return res, err
		}
	}
	if reasoning.Len() > 0 {
		res.Content = append(res.Content, Block{Type: "thinking", Thinking: reasoning.String()})
	}
	if content.Len() > 0 {
		res.Content = append(res.Content, Block{Type: "text", Text: content.String()})
	}
	for i := 0; i < len(calls); i++ {
		c := calls[i]
		if c == nil {
			return res, invalid
		}
		res.Content = append(res.Content, Block{Type: "tool_use", ID: c.ID, Name: c.Function.Name, Input: json.RawMessage(c.Function.Arguments)})
	}
	return res, nil
}
