package harness

import (
	"agy/internal/cascade"
	"agy/internal/provider"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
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
	Skills    []string          `json:"read_skills,omitempty"`
	Start     int               `json:"included_step_index_start"`
	End       int               `json:"included_step_index_end"`
	Intent    string            `json:"user_intent"`
	Steps     json.RawMessage   `json:"steps,omitempty"`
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
	records := make([]cascade.Step, 0, len(steps))
	skillCalls := map[string]string{}
	for _, st := range steps {
		if st.Role == "environment" || st.Role == "usage" {
			continue
		}
		if st.Role == "tool" && len(st.Content) > 2048 {
			var blocks []provider.Block
			if json.Unmarshal(st.Content, &blocks) == nil {
				for i := range blocks {
					blocks[i].Content = clipMiddle(blocks[i].Content, 1024)
				}
				st.Content, _ = json.Marshal(blocks)
			}
		}
		records = append(records, st)
		switch st.Role {
		case "checkpoint":
			var old CortexStepCheckpoint
			if json.Unmarshal(st.Content, &old) == nil {
				c.Steps = old.Steps
				c.Artifacts = old.Artifacts
				c.Diffs = old.Diffs
				c.Intent = old.Intent
				c.Skills = slices.Clone(old.Skills)
			}
		case "assistant", "tool":
			var blocks []provider.Block
			if json.Unmarshal(st.Content, &blocks) == nil {
				for _, b := range blocks {
					if b.Type == "tool_use" && b.Name == "read_file" {
						var a struct{ Path string }
						if json.Unmarshal(b.Input, &a) == nil && strings.EqualFold(filepath.Base(strings.ReplaceAll(a.Path, "\\", "/")), "SKILL.md") {
							skillCalls[b.ID] = a.Path
						}
					}
					if p := skillCalls[b.ToolUseID]; p != "" && b.Type == "tool_result" && !b.IsError && !slices.Contains(c.Skills, p) {
						c.Skills = append(c.Skills, p)
					}
				}
			}
		case "steps":
			c.Steps = st.Content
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
	b, e := json.Marshal(records)
	if e != nil {
		return c, e
	}
	feedback := ""
	for range 3 {
		prompt, e := Render("summary", map[string]string{"Records": string(b), "Feedback": feedback})
		if e != nil {
			return c, e
		}
		if len(c.Skills) > 0 {
			prompt += "\nRetain the paths of skills already read and remind the next agent to re-read them: " + strings.Join(c.Skills, ", ")
		}
		summary, e := summarize(prompt)
		if provider.PermanentRequestError(e) || errors.Is(e, context.Canceled) || errors.Is(e, context.DeadlineExceeded) {
			return c, e
		}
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

// Handoff combines the model's decisions and open questions with exact state.
func (c CortexStepCheckpoint) Handoff() string {
	var b strings.Builder
	b.WriteString("Conversation summary\n" + c.Summary)
	if len(c.Skills) > 0 {
		b.WriteString("\nRe-read applicable skills before continuing: " + strings.Join(c.Skills, ", "))
	}
	if len(c.Steps) > 0 {
		b.WriteString("\nSteps: " + string(c.Steps))
	}
	add := func(title string, records []json.RawMessage) {
		seen := map[string]bool{}
		for _, record := range records {
			var item struct{ Path string }
			if json.Unmarshal(record, &item) == nil && item.Path != "" && !seen[item.Path] {
				b.WriteString("\n" + title + ": " + item.Path)
				seen[item.Path] = true
			}
		}
	}
	add("Artifact", c.Artifacts)
	add("Changed file", c.Diffs)
	return b.String()
}
