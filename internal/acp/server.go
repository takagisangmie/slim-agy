package acp

import (
	"agy/internal/cascade"
	"agy/internal/provider"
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

type progressKey struct{}
type progress struct {
	tool  func(string, string, string, string)
	usage provider.Usage
}

func Tool(ctx context.Context, id, name, status, text string) bool {
	p, ok := ctx.Value(progressKey{}).(*progress)
	if ok {
		p.tool(id, name, status, text)
	}
	return ok
}
func Usage(ctx context.Context, u provider.Usage) {
	if p, ok := ctx.Value(progressKey{}).(*progress); ok {
		p.usage.Input += u.Input
		p.usage.Output += u.Output
		p.usage.CacheRead += u.CacheRead
	}
}
func toolKind(name string) string {
	switch name {
	case "read_file", "read_artifact", "read_resource", "list_directory":
		return "read"
	case "write_file", "edit_file", "write_artifact":
		return "edit"
	case "run_command", "run_workflow":
		return "execute"
	case "read_url":
		return "fetch"
	case "grep_search", "search_files", "search_web":
		return "search"
	default:
		return "other"
	}
}

type Server struct {
	Tools    []string
	Cancel   func(string)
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
	var activeMu sync.Mutex
	active := map[string]context.CancelFunc{}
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
			ok(q.ID, obj{"_meta": obj{"commands": catalog, "tools": s.Tools}, "protocolVersion": 1, "agentInfo": obj{"name": "slim-agy", "version": version.Version}, "agentCapabilities": obj{"loadSession": true, "promptCapabilities": obj{"image": false}, "mcpCapabilities": obj{"http": false, "sse": false}, "_meta": obj{"toolCalls": true, "usage": true}, "sessionCapabilities": obj{"fork": obj{}, "resume": obj{}}}})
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
		case "session/cancel", "cancel":
			if !known[id] {
				if q.ID != nil {
					fail(q.ID, -32602, "unknown session")
				}
				continue
			}
			activeMu.Lock()
			if cancel := active[id]; cancel != nil {
				cancel()
			}
			s.Manager.CancelTree(id)
			activeMu.Unlock()
			if s.Cancel != nil {
				s.Cancel(id)
			}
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
			// Register cancellation before launching the prompt goroutine. An
			// immediate cancel must work even before AcquireExecution starts.
			activeMu.Lock()
			if active[id] != nil {
				activeMu.Unlock()
				fail(q.ID, -32000, "session is busy")
				continue
			}
			turn, cancel := context.WithCancel(ctx)
			active[id] = cancel
			activeMu.Unlock()
			wg.Go(func() {
				defer cancel()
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
				p := &progress{tool: func(callID, name, status, text string) {
					update := obj{"sessionUpdate": "tool_call", "toolCallId": callID, "status": status, "title": name, "kind": toolKind(name)}
					if status != "in_progress" {
						update["sessionUpdate"] = "tool_call_update"
						update["content"] = []any{obj{"type": "content", "content": obj{"type": "text", "text": text}}}
					}
					write(obj{"jsonrpc": "2.0", "method": "session/update", "params": obj{"sessionId": id, "update": security.RedactACP(update)}})
				}}
				result, e := s.prompt(context.WithValue(turn, progressKey{}, p), id, prompt, emit)
				activeMu.Lock()
				delete(active, id)
				activeMu.Unlock()
				if turn.Err() != nil || errors.Is(e, context.Canceled) {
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
				u := p.usage
				usage := obj{"inputTokens": u.Input, "outputTokens": u.Output, "cachedReadTokens": u.CacheRead, "totalTokens": u.Input + u.Output + u.CacheRead, "cache_read_input_tokens": u.CacheRead}
				ok(q.ID, obj{"stopReason": "end_turn", "usage": usage})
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
