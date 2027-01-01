package acp

import (
	"agy/internal/cascade"
	"agy/internal/provider"
	"agy/internal/security"
	"agy/internal/version"
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

type Command struct {
	Hidden      bool                                          `json:"-"`
	Name        string                                        `json:"name"`
	Description string                                        `json:"description"`
	Run         func(context.Context, string) (string, error) `json:"-"`
}

type imageKey struct{}

func Images(ctx context.Context) []provider.Block {
	images, _ := ctx.Value(imageKey{}).([]provider.Block)
	return images
}

type cwdKey struct{}

func Cwd(ctx context.Context) string { dir, _ := ctx.Value(cwdKey{}).(string); return dir }

type progressKey struct{}
type progress struct {
	ask   func(string) (string, error)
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

func Ask(ctx context.Context) func(string) (string, error) {
	if p, ok := ctx.Value(progressKey{}).(*progress); ok {
		return p.ask
	}
	return nil
}

type request struct {
	Result struct {
		Answer  string                             `json:"answer"`
		Outcome struct{ Outcome, OptionID string } `json:"outcome"`
	} `json:"result"`
	Error   json.RawMessage `json:"error"`
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  struct {
		SessionID string          `json:"sessionId"`
		Cwd       string          `json:"cwd"`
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
	dirs := map[string]string{}
	var activeMu sync.Mutex
	active := map[string]context.CancelFunc{}
	pending := map[string]chan request{}
	stopSession := func(id string) {
		activeMu.Lock()
		if cancel := active[id]; cancel != nil {
			cancel()
		}
		activeMu.Unlock()
		s.Manager.CancelTree(id)
		if s.Cancel != nil {
			s.Cancel(id)
		}
	}
	// Closing a transport releases a blocked Scanner as well as prompt waiters.
	if closer, ok := in.(io.ReadCloser); ok {
		stop := context.AfterFunc(ctx, func() { _ = closer.Close() })
		defer stop()
	}
	stopping := false
	for !stopping && sc.Scan() {
		var q request
		if json.Unmarshal(sc.Bytes(), &q) != nil {
			fail(nil, -32700, "parse error")
			continue
		}
		if q.Version == "2.0" && q.Method == "" && q.ID != nil {
			activeMu.Lock()
			if ch := pending[string(q.ID)]; ch != nil {
				delete(pending, string(q.ID))
				ch <- q
			}
			activeMu.Unlock()
			continue
		}
		if q.Version != "2.0" || q.Method == "" {
			fail(q.ID, -32600, "invalid request")
			continue
		}
		id := q.Params.SessionID
		dir := dirs[id]
		if q.Method == "session/new" || q.Method == "session/load" || q.Method == "session/resume" || q.Method == "session/fork" {
			if q.Params.Cwd != "" {
				root, err := security.PhysicalPath(q.Params.Cwd)
				if err != nil || !filepath.IsAbs(q.Params.Cwd) || !filepath.IsAbs(root) {
					fail(q.ID, -32602, "cwd must be an existing absolute directory")
					continue
				}
				if st, err := os.Stat(root); err != nil || !st.IsDir() {
					fail(q.ID, -32602, "invalid cwd")
					continue
				}
				dir = root
			}
			activeMu.Lock()
			busy := active[id] != nil
			activeMu.Unlock()
			if busy {
				fail(q.ID, -32000, "session is busy")
				continue
			}
		}
		switch q.Method {
		case "initialize":
			ok(q.ID, obj{"_meta": obj{"commands": catalog, "tools": s.Tools}, "protocolVersion": 1, "agentInfo": obj{"name": "slim-agy", "version": version.Version}, "agentCapabilities": obj{"loadSession": true, "promptCapabilities": obj{"image": true}, "mcpCapabilities": obj{"http": false, "sse": false}, "_meta": obj{"toolCalls": true, "usage": true}, "sessionCapabilities": obj{"list": obj{}, "fork": obj{}, "resume": obj{}}}})
		case "initialized", "notifications/initialized":
		case "session/list":
			rows, err := s.Manager.Store.Summaries(false)
			if err != nil {
				fail(q.ID, -32603, "cannot list sessions")
				continue
			}
			var filter string
			if q.Params.Cwd != "" {
				if !filepath.IsAbs(q.Params.Cwd) {
					fail(q.ID, -32602, "invalid cwd")
					continue
				}
				filter, err = security.PhysicalPath(q.Params.Cwd)
				if err != nil {
					fail(q.ID, -32602, "invalid cwd")
					continue
				}
			}
			result := []cascade.Summary{}
			for _, row := range rows {
				if filter != "" {
					dir, err := security.PhysicalPath(row.Cwd)
					if err != nil || dir != filter {
						continue
					}
				}
				row.Title = security.Redact(row.Title)
				result = append(result, row)
			}
			ok(q.ID, obj{"sessions": result})
		case "session/new":
			id = cascade.ID()
			known[id] = true
			dirs[id] = dir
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
			dirs[id] = dir
			ok(q.ID, obj{"sessionId": id})
			announce(id)
		case "shutdown", "exit":
			stopping = true
			ok(q.ID, obj{})
		case "session/cancel", "cancel", "session/close":
			if !known[id] {
				if q.ID != nil {
					fail(q.ID, -32602, "unknown session")
				}
				continue
			}
			stopSession(id)
			if q.Method == "session/close" {
				delete(known, id)
				delete(dirs, id)
			}
			ok(q.ID, obj{})
		case "session/prompt":
			if !known[id] {
				fail(q.ID, -32602, "unknown session")
				continue
			}
			var images []provider.Block
			var prompt string
			if json.Unmarshal(q.Params.Prompt, &prompt) != nil {
				var parts []struct{ Type, Text, MimeType, Data string }
				if json.Unmarshal(q.Params.Prompt, &parts) == nil {
					var b strings.Builder
					for _, p := range parts {
						if p.Type == "image" {
							data, err := base64.StdEncoding.DecodeString(p.Data)
							if err != nil || len(data) > 5<<20 || !slices.Contains([]string{"image/png", "image/jpeg", "image/gif", "image/webp"}, p.MimeType) || http.DetectContentType(data) != p.MimeType {
								images = nil
								b.Reset()
								break
							}
							images = append(images, provider.Block{Type: "image", Source: &provider.ImageSource{Type: "base64", MediaType: p.MimeType, Data: p.Data}})
						}
						b.WriteString(p.Text)
					}
					prompt = b.String()
					if prompt == "" && len(images) > 0 {
						prompt = "(attached media)"
					}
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
			turn, cancel := context.WithCancel(context.WithValue(ctx, cwdKey{}, dir))
			if len(images) > 0 {
				turn = context.WithValue(turn, imageKey{}, images)
			}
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
					if status == "in_progress" && json.Valid([]byte(text)) {
						update["rawInput"] = json.RawMessage(text)
					}
					if status != "in_progress" {
						update["sessionUpdate"] = "tool_call_update"
						update["content"] = []any{obj{"type": "content", "content": obj{"type": "text", "text": text}}}
					}
					write(obj{"jsonrpc": "2.0", "method": "session/update", "params": obj{"sessionId": id, "update": security.RedactACP(update)}})
				}}
				p.ask = func(msg string) (string, error) {
					rid := "agy-" + cascade.ID()
					key := "\"" + rid + "\""
					ch := make(chan request, 1)
					activeMu.Lock()
					if turn.Err() != nil {
						activeMu.Unlock()
						return "", turn.Err()
					}
					pending[key] = ch
					activeMu.Unlock()
					defer func() { activeMu.Lock(); delete(pending, key); activeMu.Unlock() }()
					method := "session/ask_question"
					params := obj{"sessionId": id, "question": security.Redact(msg)}
					if strings.Contains(msg, "[y] once") || strings.HasSuffix(msg, "[y/N] ") {
						method = "session/request_permission"
						params = obj{"sessionId": id, "toolCall": obj{"toolCallId": rid, "title": security.Redact(msg)}, "options": []obj{{"optionId": "once", "name": "Allow once", "kind": "allow_once"}, {"optionId": "deny", "name": "Deny", "kind": "reject_once"}}}
					}
					write(obj{"jsonrpc": "2.0", "method": method, "id": rid, "params": params})
					select {
					case <-turn.Done():
						return "", turn.Err()
					case reply := <-ch:
						if turn.Err() != nil {
							return "", turn.Err()
						}
						if reply.Error != nil {
							return "", errors.New("client declined prompt")
						}
						if method == "session/ask_question" {
							return reply.Result.Answer, nil
						}
						choice := reply.Result.Outcome
						if choice.Outcome == "selected" && choice.OptionID == "once" {
							return "y", nil
						}
						return "n", nil
					}
				}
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
	// On ordinary EOF let already-dispatched local queries drain briefly.
	// Explicit shutdown and session/close never wait for client input.
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	if !stopping && ctx.Err() == nil && sc.Err() == nil {
		select {
		case <-done:
		case <-time.After(150 * time.Millisecond):
		case <-ctx.Done():
		}
	}
	for id := range known {
		stopSession(id)
	}
	<-done
	if ctx.Err() != nil {
		return ctx.Err()
	}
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
