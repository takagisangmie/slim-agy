package mcp

import (
	"agy/internal/security"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
)

type askKey struct{}

// WithAsk binds the prompt to this call, even when the connection survives
// across ACP turns, cancellation and changes of session.
func WithAsk(ctx context.Context, ask func(string) (string, error)) context.Context {
	return context.WithValue(ctx, askKey{}, ask)
}
func askFor(ctx context.Context) func(string) (string, error) {
	ask, _ := ctx.Value(askKey{}).(func(string) (string, error))
	return ask
}

// Only support explicit form answers. Never open a URL or infer approval
// from an empty reply, and never treat the server's message as terminal control.
func answer(ctx context.Context, method string, id, params json.RawMessage) object {
	answer := object{"jsonrpc": "2.0", "id": id}
	switch method {
	case "ping":
		answer["result"] = object{}
	case "elicitation/create":
		reply := object{"action": "decline"}
		answer["result"] = reply
		var form struct {
			Mode, Message   string
			RequestedSchema struct {
				Type       string
				Properties map[string]json.RawMessage
				Required   []string
			}
		}
		ask := askFor(ctx)
		if ask == nil || json.Unmarshal(params, &form) != nil || (form.Mode != "" && form.Mode != "form") || form.Message == "" || form.RequestedSchema.Type != "object" {
			return answer
		}
		clean := func(v string) string {
			v = strings.Map(func(r rune) rune {
				if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
					return ' '
				}
				return r
			}, security.Redact(v))
			rs := []rune(v)
			return string(rs[:min(len(rs), 1024)])
		}
		schema, _ := json.Marshal(form.RequestedSchema.Properties)
		prompt := fmt.Sprintf("MCP request: %s\nFields: %s\nReply with a JSON object, y for an empty form, or n to decline > ", clean(form.Message), clean(string(schema)))
		input, err := ask(prompt)
		if err != nil {
			reply["action"] = "cancel"
			return answer
		}
		input = strings.TrimSpace(input)
		if strings.EqualFold(input, "y") || strings.EqualFold(input, "yes") {
			input = "{}"
		}
		var content object
		if json.Unmarshal([]byte(input), &content) != nil || content == nil {
			return answer
		}
		for _, k := range form.RequestedSchema.Required {
			if content[k] == nil {
				return answer
			}
		}
		for k, v := range content {
			if _, ok := form.RequestedSchema.Properties[k]; !ok {
				return answer
			}
			switch v.(type) {
			case string, float64, bool:
			default:
				return answer
			}
		}
		reply["action"] = "accept"
		reply["content"] = content
	default:
		answer["error"] = object{"code": -32601, "message": "method not supported"}
	}
	return answer
}
