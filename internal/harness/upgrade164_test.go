package harness

import (
	"agy/internal/cascade"
	"agy/internal/provider"
	"agy/internal/tools"
	"encoding/json"
	"strings"
	"testing"
)

func Test164BatchAndFailedSibling(t *testing.T) {
	r := tools.New(nil, "test", t.TempDir(), []string{t.TempDir()})
	m := Machine{Tools: r.Registry()}
	calls := make([]provider.Block, 20)
	for i := range calls {
		calls[i] = provider.Block{Name: "read_file", Input: json.RawMessage(`{"path":"missing"}`)}
	}
	s := Scheduler{make(chan completion, len(calls))}
	n := m.startConcurrentSiblings(t.Context(), calls, 0, s)
	for range n {
		<-s.wake
	}
	if n != 16 {
		t.Fatalf("batch size %d", n)
	}
	var ran bool
	m.Emit = func(e Event) {
		if e.Name == "swarm_wait" && e.Status == RUNNING {
			ran = true
		}
	}
	replies, _, _, err := m.advanceToolDispatch(t.Context(), []provider.Block{calls[0], {Name: "swarm_wait", Input: json.RawMessage("{}")}})
	if err != nil || ran || len(replies) != 2 || !replies[1].IsError {
		t.Fatal(ran, replies, err)
	}
}

func Test164SkillsSurviveCompaction(t *testing.T) {
	steps := []cascade.Step{
		{Role: "assistant", Content: json.RawMessage(`[{"type":"tool_use","id":"1","name":"read_file","input":{"path":"ok/SKILL.md"}},{"type":"tool_use","id":"2","name":"read_file","input":{"path":"bad/SKILL.md"}}]`)},
		{Role: "tool", Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"1","content":"rules"},{"type":"tool_result","tool_use_id":"2","is_error":true,"content":"failed"}]`)}}
	for range 2 {
		cp, err := Checkpoint(steps, func(prompt string) (string, error) {
			if !strings.Contains(prompt, "re-read") {
				t.Error("missing reminder")
			}
			return "summary", nil
		})
		if err != nil || len(cp.Skills) != 1 || !strings.Contains(cp.Handoff(), "ok/SKILL.md") {
			t.Fatal(cp, err)
		}
		raw, _ := json.Marshal(cp)
		steps = []cascade.Step{{Role: "checkpoint", Content: raw}}
	}
}
