package acp

import (
	"agy/internal/cascade"
	"agy/internal/security"
	"agy/internal/version"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
)

type Command struct {
	Hidden      bool                                          `json:"-"`
	Name        string                                        `json:"name"`
	Description string                                        `json:"description"`
	Run         func(context.Context, string) (string, error) `json:"-"`
}

type Server struct {
	Commands []Command
	Manager  *cascade.CascadeManager
	Run      func(context.Context, string, string, func(string, string)) (string, error)
}
type request struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  struct {
		SessionID string          `json:"sessionId"`
		Prompt    json.RawMessage `json:"prompt"`
	} `json:"params"`
}
type obj = map[string]any

func (s Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	var mu sync.Mutex
	var wg sync.WaitGroup
	enc := json.NewEncoder(out)
	write := func(v any) { mu.Lock(); defer mu.Unlock(); _ = enc.Encode(v) }
	fail := func(id json.RawMessage, n int, msg string) {
		write(obj{"jsonrpc": "2.0", "id": id, "error": obj{"code": n, "message": security.Redact(msg)}})
	}
	ok := func(id json.RawMessage, v any) {
		if id != nil {
			write(obj{"jsonrpc": "2.0", "id": id, "result": v})
		}
	}
	available := []Command{}
	for _, cmd := range s.Commands {
		if !cmd.Hidden {
			available = append(available, cmd)
		}
	}
	catalog := obj{"sessionUpdate": "available_commands_update", "availableCommands": available}
	announce := func(id string) {
		if len(s.Commands) > 0 {
			write(obj{"jsonrpc": "2.0", "method": "session/update", "params": obj{"sessionId": id, "update": catalog}})
		}
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, 16<<20)
	known := map[string]bool{}
	for sc.Scan() {
		var q request
		if json.Unmarshal(sc.Bytes(), &q) != nil {
			fail(nil, -32700, "parse error")
			continue
		}
		if q.Version != "2.0" || q.Method == "" {
			fail(q.ID, -32600, "invalid request")
			continue
		}
		id := q.Params.SessionID
		switch q.Method {
		case "initialize":
			ok(q.ID, obj{"_meta": obj{"commands": catalog}, "protocolVersion": 1, "agentInfo": obj{"name": "slim-agy", "version": version.Version}, "agentCapabilities": obj{"loadSession": true, "sessionCapabilities": obj{"fork": obj{}, "resume": obj{}}}})
		case "initialized", "notifications/initialized":
		case "session/new":
			id = cascade.ID()
			known[id] = true
			ok(q.ID, obj{"sessionId": id})
			announce(id)
		case "session/load", "session/resume", "session/fork":
			steps, e := s.Manager.Store.Load(id)
			if e != nil || !known[id] && len(steps) == 0 {
				fail(q.ID, -32602, "unknown session")
				continue
			}
			if q.Method == "session/fork" {
				id, e = s.Manager.ForkConversation(id)
				if e != nil {
					fail(q.ID, -32603, e.Error())
					continue
				}
			}
			known[id] = true
			ok(q.ID, obj{"sessionId": id})
			announce(id)
		case "session/cancel":
			s.Manager.CancelTree(id)
			ok(q.ID, obj{})
		case "session/prompt":
			if !known[id] {
				fail(q.ID, -32602, "unknown session")
				continue
			}
			var prompt string
			if json.Unmarshal(q.Params.Prompt, &prompt) != nil {
				var parts []struct{ Text string }
				if json.Unmarshal(q.Params.Prompt, &parts) == nil {
					var b strings.Builder
					for _, p := range parts {
						b.WriteString(p.Text)
					}
					prompt = b.String()
				}
			}
			if prompt == "" {
				fail(q.ID, -32602, "empty prompt")
				continue
			}
			wg.Go(func() {
				sent := false
				emit := func(kind, text string) {
					var update obj
					if kind == "steps" {
						var steps []struct{ Title, Status string }
						if json.Unmarshal([]byte(text), &steps) != nil {
							return
						}
						entries := []obj{}
						for _, step := range steps {
							status := step.Status
							if status == "done" || status == "skipped" {
								status = "completed"
							}
							if status == "failed" {
								status = "pending"
							}
							entries = append(entries, obj{"content": step.Title, "priority": "medium", "status": status})
						}
						update = obj{"sessionUpdate": "plan", "entries": entries, "steps": json.RawMessage(text)}
					} else if kind == "text" {
						sent = true
						update = obj{"sessionUpdate": "agent_message_chunk", "content": obj{"type": "text", "text": text}}
					} else if kind == "tool_result" {
						name, body, _ := strings.Cut(text, " ")
						update = obj{"sessionUpdate": "tool_call_update", "toolCallId": name, "status": "completed", "content": []any{obj{"type": "content", "content": obj{"type": "text", "text": body}}}}
					} else {
						update = obj{"sessionUpdate": "tool_call", "toolCallId": text, "title": text, "status": "in_progress"}
					}
					write(obj{"jsonrpc": "2.0", "method": "session/update", "params": obj{"sessionId": id, "update": security.RedactACP(update)}})
				}
				result, e := s.prompt(ctx, id, prompt, emit)
				if errors.Is(e, context.Canceled) {
					ok(q.ID, obj{"stopReason": "cancelled"})
					return
				}
				if e != nil {
					fail(q.ID, -32603, e.Error())
					return
				}
				if !sent {
					emit("text", result)
				}
				ok(q.ID, obj{"stopReason": "end_turn"})
			})
		default:
			fail(q.ID, -32601, "method not found")
		}
	}
	wg.Wait()
	return sc.Err()
}

func (s Server) prompt(ctx context.Context, id, prompt string, emit func(string, string)) (string, error) {
	text := strings.TrimSpace(prompt)
	for _, cmd := range s.Commands {
		if text == "/"+cmd.Name {
			return cmd.Run(ctx, id)
		}
	}
	return s.Run(ctx, id, prompt, emit)
}
