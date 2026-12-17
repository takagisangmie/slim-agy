package harness

import (
	"agy/internal/cascade"
	"agy/internal/provider"
	"encoding/json"
	"errors"
	"strings"
)

const DefaultReserve = provider.DefaultMaxTokens

func MaxTokenLimit(w, r, l int) int {
	if r <= 0 {
		r = DefaultReserve
	}
	if l == 0 {
		l = max(w-40000, 0)
	}
	if w > 0 {
		l = min(l, max(0, w-r))
	}
	return l
}

type CortexStepCheckpoint struct {
	Start     int               `json:"included_step_index_start"`
	End       int               `json:"included_step_index_end"`
	Intent    string            `json:"user_intent"`
	Summary   string            `json:"session_summary"`
	Requests  []string          `json:"captured_user_requests"`
	Artifacts []json.RawMessage `json:"artifact_snapshots"`
	Diffs     []json.RawMessage `json:"trajectory_file_diffs"`
	Agents    []json.RawMessage `json:"subagent_snapshots"`
	Tasks     []json.RawMessage `json:"running_task_snapshots"`
}

func Checkpoint(steps []cascade.Step, summarize func(string) (string, error)) (CortexStepCheckpoint, error) {
	var c CortexStepCheckpoint
	if len(steps) == 0 {
		return c, errors.New("empty checkpoint")
	}
	c.Start = steps[0].Index
	c.End = steps[len(steps)-1].Index
	for _, st := range steps {
		switch st.Role {
		case "user":
			var s string
			if json.Unmarshal(st.Content, &s) == nil {
				c.Intent = s
				c.Requests = append(c.Requests, s)
			}
		case "artifact":
			c.Artifacts = append(c.Artifacts, st.Content)
		case "file_change":
			c.Diffs = append(c.Diffs, st.Content)
		case "agent":
			c.Agents = append(c.Agents, st.Content)
		case "task":
			c.Tasks = append(c.Tasks, st.Content)
		}
	}
	b, e := json.Marshal(steps)
	if e != nil {
		return c, e
	}
	feedback := ""
	for range 3 {
		prompt, e := Render("summary", map[string]string{"Records": string(b), "Feedback": feedback})
		if e != nil {
			return c, e
		}
		summary, e := summarize(prompt)
		if e == nil && strings.TrimSpace(summary) != "" {
			c.Summary = summary
			return c, nil
		}
		feedback = "The previous summary failed. Return nonempty plain text."
		if e != nil {
			feedback += " " + e.Error()
		}
	}
	return c, errors.New("summary retries exhausted")
}
