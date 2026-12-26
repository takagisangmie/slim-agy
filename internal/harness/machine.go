package harness

import (
	"agy/internal/hooks"
	"agy/internal/mcp"
	"agy/internal/provider"
	"agy/internal/security"
	"agy/internal/tools"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
)

type CortexStepStatus string

const (
	GENERATING                 CortexStepStatus = "GENERATING"
	QUEUED                     CortexStepStatus = "QUEUED"
	PENDING                    CortexStepStatus = "PENDING"
	RUNNING                    CortexStepStatus = "RUNNING"
	WAITING                    CortexStepStatus = "WAITING"
	DONE                       CortexStepStatus = "DONE"
	ERROR                      CortexStepStatus = "ERROR"
	INTERRUPTED                CortexStepStatus = "INTERRUPTED"
	CANCELED                   CortexStepStatus = "CANCELED"
	STOP_REASON_CLIENT_LOOPING                  = 19
)

type Event struct {
	Status CortexStepStatus `json:"status"`
	ID     string           `json:"id,omitempty"`
	Name   string           `json:"name,omitempty"`
	Text   string           `json:"text,omitempty"`
}
type completion struct {
	index  int
	result tools.Result
	err    error
}
type Scheduler struct{ wake chan completion }
type GeneratorHook struct{ Limit, Count int }

func NewMaxGeneratorInvocationsHook(n ...int) *GeneratorHook {
	v := -1
	if len(n) > 0 {
		v = n[0]
	}
	return &GeneratorHook{Limit: v}
}
func (h *GeneratorHook) Before() error {
	if h.Limit > 0 && h.Count >= h.Limit {
		return errors.New("maximum generator invocations reached")
	}
	h.Count++
	return nil
}

type GoalStopHook func(string) bool

const (
	GoalCompleteMarker  = "<!-- GOAL_COMPLETE -->"
	GoalCancelledMarker = "<!-- GOAL_CANCELLED -->"
	DefaultGoalPrompt   = "Continue working toward your active /goal. Audit your changes, verify all requirements and tests, and continue until finished. Include <!-- GOAL_COMPLETE --> when completely done, or <!-- GOAL_CANCELLED --> if cancelled."
)

func NewGoalStopHook(goal string) GoalStopHook {
	return func(s string) bool {
		if strings.Contains(s, GoalCompleteMarker) || strings.Contains(s, GoalCancelledMarker) {
			return true
		}
		return goal != "" && strings.Contains(s, goal)
	}
}

type Machine struct {
	Tools                tools.Registry
	Compact              func(context.Context, []provider.Message) ([]provider.Message, error)
	Generate             func(context.Context, []provider.Message) (provider.Response, error)
	Save                 func(string, any) error
	Emit                 func(Event)
	Hooks                hooks.Hooks
	Limit                *GeneratorHook
	Goal                 GoalStopHook
	GoalLoop             bool
	GoalMaxContinuations int
	GoalResult           string // "complete", "cancelled", or ""
	Status               CortexStepStatus
	StopReason           int
	last                 string
	repeat               int
	disconnects          int
	mu                   sync.Mutex
}

func (m *Machine) event(s CortexStepStatus, n, t string, ids ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Status = s
	if m.Emit != nil {
		ev := Event{Status: s, Name: n, Text: t}
		if len(ids) > 0 {
			ev.ID = ids[0]
		}
		m.Emit(ev)
	}
}
func (m *Machine) save(role string, v any) error {
	if m.Save != nil {
		return m.Save(role, v)
	}
	return nil
}
func (m *Machine) startConcurrentSiblings(ctx context.Context, calls []provider.Block, i int, s Scheduler) int {
	first := i
	for i < len(calls) && i-first < 16 {
		call := calls[i]
		t := m.Tools[call.Name]
		parallel := tools.Concurrent(t)
		if i > first && !parallel {
			break
		}
		m.event(PENDING, call.Name, "")
		go func(k int) {
			var result tools.Result
			e := m.Hooks.Run(ctx, "PreToolUse", &call)
			m.event(RUNNING, call.Name, security.Redact(string(call.Input)), call.ID)
			if e == nil {
				if t == nil {
					e = errors.New("unknown or disallowed tool")
				} else {
					result, e = t.Execute(ctx, call.Input)
				}
			}
			if post := m.Hooks.Run(ctx, "PostToolUse", map[string]any{"name": call.Name, "result": result.Text, "failed": e != nil}); post != nil && e == nil {
				e = post
			}
			s.wake <- completion{k, result, e}
		}(i)
		i++
		if !parallel {
			break
		}
	}
	return i
}
func (m *Machine) advanceToolDispatch(ctx context.Context, calls []provider.Block) ([]provider.Block, string, bool, error) {
	replies := make([]provider.Block, len(calls))
	s := Scheduler{make(chan completion, len(calls))}
	for _, c := range calls {
		m.event(QUEUED, c.Name, "")
	}
	var final string
	stop := false
	failed := false
	for i := 0; i < len(calls); {
		if failed && calls[i].Name == "swarm_wait" {
			replies[i] = provider.Block{Type: "tool_result", ToolUseID: calls[i].ID, IsError: true, Content: "wait skipped after tool error, resolve the failure first"}
			m.event(ERROR, calls[i].Name, replies[i].Content, calls[i].ID)
			i++
			continue
		}
		next := m.startConcurrentSiblings(ctx, calls, i, s)
		m.event(WAITING, "", "")
		for k := i; k < next; k++ {
			c := <-s.wake
			call := calls[c.index]
			v := c.result.Text
			status := DONE
			if c.err != nil {
				failed = true
				if errors.Is(c.err, mcp.ErrDisconnected) {
					m.last = ""
					m.repeat = 0
					m.disconnects++
				}
				v += " " + c.err.Error()
				status = ERROR
			} else if c.result.Review || c.result.Finish {
				stop = true
				final = v
			}
			v = security.Redact(v)
			replies[c.index] = provider.Block{Type: "tool_result", ToolUseID: call.ID, Content: v, IsError: c.err != nil}
			if c.err == nil {
				replies[c.index].Image = c.result.Image
			}
			m.event(status, call.Name, tools.Preview(v), call.ID)
		}
		if ctx.Err() != nil {
			return nil, "", false, ctx.Err()
		}
		if stop {
			for _, call := range calls[next:] {
				replies[next] = provider.Block{Type: "tool_result", ToolUseID: call.ID, Content: "skipped after stop", IsError: true}
				next++
			}
			break
		}
		i = next
	}
	return replies, final, stop, nil
}
func (m *Machine) Advance(ctx context.Context, history []provider.Message) (final string, err error) {
	if m.Limit == nil {
		m.Limit = NewMaxGeneratorInvocationsHook()
	}
	defer func() {
		status := DONE
		if err != nil {
			status = ERROR
		}
		if errors.Is(err, context.Canceled) {
			status = CANCELED
		}
		if errors.Is(err, context.DeadlineExceeded) {
			status = INTERRUPTED
		}
		m.event(status, "", "")
	}()
	for {
		if e := ctx.Err(); e != nil {
			return "", e
		}
		if e := m.Limit.Before(); e != nil {
			return "", e
		}
		m.event(GENERATING, "", "")
		if e := m.Hooks.Run(ctx, "PreInvocation", m.Limit.Count); e != nil {
			return "", e
		}
		if m.Compact != nil {
			compacted, ce := m.Compact(ctx, history)
			if ce != nil {
				return "", ce
			}
			history = compacted
		}
		res, e := m.Generate(ctx, history)
		if e != nil {
			return "", e
		}
		if res.Truncated() {
			return "", errors.New("max_tokens truncated the model response before a complete tool call")
		}
		if e = m.Hooks.Run(ctx, "PostInvocation", res); e != nil {
			return "", e
		}
		if e = m.save("assistant", res.Content); e != nil {
			return "", e
		}
		history = append(history, provider.Message{Role: "assistant", Content: res.Content})
		var calls []provider.Block
		var fingerprint strings.Builder
		for _, b := range res.Content {
			if b.Type == "tool_use" {
				calls = append(calls, b)
				raw, _ := json.Marshal(b.Input)
				fingerprint.WriteString(b.Name + string(raw))
			}
		}
		if len(calls) == 0 {
			ans := res.Text()
			if strings.Contains(ans, GoalCancelledMarker) {
				m.GoalResult = "cancelled"
				return ans, nil
			}
			if strings.Contains(ans, GoalCompleteMarker) || !m.GoalLoop || (m.Goal != nil && m.Goal(ans)) {
				if strings.Contains(ans, GoalCompleteMarker) {
					m.GoalResult = "complete"
				}
				return ans, nil
			}
			maxCont := m.GoalMaxContinuations
			if maxCont <= 0 {
				maxCont = 16
			}
			if m.Limit != nil && m.Limit.Count >= maxCont {
				return ans, nil
			}
			if e = m.save("user", DefaultGoalPrompt); e != nil {
				return "", e
			}
			history = append(history, provider.User(DefaultGoalPrompt))
			continue
		}
		if fingerprint.String() == m.last {
			m.repeat++
		} else {
			m.last = fingerprint.String()
			m.repeat = 1
		}
		if m.repeat >= 3 {
			m.StopReason = STOP_REASON_CLIENT_LOOPING
			skipped := make([]provider.Block, len(calls))
			for i, c := range calls {
				skipped[i] = provider.Block{Type: "tool_result", ToolUseID: c.ID, Content: "stopped repeated tool call", IsError: true}
			}
			if e = m.save("tool", skipped); e != nil {
				return "", e
			}
			return "", fmt.Errorf("STOP_REASON_CLIENT_LOOPING (%d)", m.StopReason)
		}
		previous := m.disconnects
		replies, answer, stop, e := m.advanceToolDispatch(ctx, calls)
		if previous == m.disconnects {
			m.disconnects = 0
		}
		if e == nil && m.repeat == 2 && len(replies) > 0 {
			replies[0].Content += "\n[Repeated call. Check progress and change strategy before retrying.]"
		}
		if e != nil {
			if ctx.Err() != nil {
				cancelled := make([]provider.Block, len(calls))
				for k, call := range calls {
					cancelled[k] = provider.Block{Type: "tool_result", ToolUseID: call.ID, Content: "interrupted; verify side effects before retrying", IsError: true}
				}
				if saveErr := m.save("tool", cancelled); saveErr != nil {
					return "", saveErr
				}
			}
			return "", e
		}
		// Keep binary payloads out of the event store and transcript search.
		saved := slices.Clone(replies)
		for k := range saved {
			saved[k].Image = nil
		}
		if e = m.save("tool", saved); e != nil {
			return "", e
		}
		if m.disconnects >= 6 {
			return "", errors.New("MCP connection failed repeatedly; check server status before retrying")
		}
		history = append(history, provider.Message{Role: "user", Content: replies})
		if stop {
			return answer, nil
		}
		if m.Goal != nil && m.Goal(res.Text()) {
			return res.Text(), nil
		}
	}
}
