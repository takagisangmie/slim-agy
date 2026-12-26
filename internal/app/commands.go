package app

import (
	"agy/internal/acp"
	"agy/internal/cascade"
	"agy/internal/harness"
	"agy/internal/provider"
	"agy/internal/skills"
	"context"
	"encoding/json"
	"time"
)

func (e *Engine) sumUsage(ids []string) (provider.Usage, error) {
	var sum provider.Usage
	seen := map[string]bool{}
	// ForkConversation copies the original records, including their timestamps.
	type usageEvent struct {
		when   time.Time
		index  int
		tokens provider.Usage
	}
	counted := make(map[usageEvent]bool)
	for len(ids) > 0 {
		id := ids[0]
		ids = ids[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		steps, err := e.Manager.Store.Load(id)
		if err != nil {
			return sum, err
		}
		for _, st := range steps {
			if st.Role == "agent" {
				var link struct{ ID string }
				if json.Unmarshal(st.Content, &link) == nil && cascade.ValidID(link.ID) {
					ids = append(ids, link.ID)
				}
			}
			if st.Role == "usage" {
				var u provider.Usage
				if err = json.Unmarshal(st.Content, &u); err != nil {
					return sum, err
				}
				event := usageEvent{st.Time, st.Index, u}
				if !st.Time.IsZero() && counted[event] {
					continue
				}
				counted[event] = true
				sum.CacheRead += u.CacheRead
				sum.Input += u.Input
				sum.Output += u.Output
			}
		}
	}
	return sum, nil
}

func (e *Engine) usageReport(_ context.Context, id string) (string, error) {
	history, err := e.history(id)
	if err != nil {
		return "", err
	}
	estimate := harness.EstimateTokens(history)
	sum, err := e.sumUsage([]string{id})
	if err != nil {
		return "", err
	}
	window := e.Config.Window
	if window <= 0 {
		window = harness.DefaultContextWindow
	}
	b, err := json.Marshal(object{"context_tokens_estimate": estimate, "context_window": window, "messages": len(history), "input_tokens": sum.Input, "output_tokens": sum.Output, "cache_read": sum.CacheRead, "cache_read_input_tokens": sum.CacheRead, "total_tokens": sum.Input + sum.CacheRead + sum.Output})
	return string(b), err
}

func (e *Engine) acpCommands() []acp.Command {
	commands := []acp.Command{{Name: "usage", Description: "Estimate current context and show cumulative token usage locally", Run: e.usageReport}}
	commands = append(commands, acp.Command{Name: "skills", Description: "List discovered skills", Hidden: !e.Admin.feature("skills"), Run: func(ctx context.Context, _ string) (string, error) {
		if !e.Admin.feature("skills") {
			return "", adminDenied("skills")
		}
		b, err := json.Marshal(skills.Discover(first(acp.Cwd(ctx), e.Roots[0])))
		return string(b), err
	}})
	commands = append(commands, acp.Command{Name: "compact", Description: "Summarize the current session using the model", Run: func(ctx context.Context, id string) (string, error) {
		run, release, err := e.Manager.AcquireExecution(ctx, id, "")
		if err != nil {
			return "", err
		}
		defer release()
		if err = e.compact(run, id); err != nil {
			return "", err
		}
		return "Session compacted.", nil
	}})
	for _, item := range []struct{ name, desc string }{
		{"teamwork", "Delegate a request to the Teamwork multi-agent team"},
		{"boost", "Run a task using the Owl deepagent pipeline"},
		{"review-agent", "Run the read-only code review subagent"},
		{"grill-me", "Run a structured requirements interview in related rounds"},
		{"learn", "Distill reusable rules or skills from recent turns"},
		{"goal", "Run in persistent goal mode until <!-- GOAL_COMPLETE -->"},
	} {
		cmdName := "/" + item.name
		commands = append(commands, acp.Command{Name: item.name, Description: item.desc, Run: func(ctx context.Context, id string) (string, error) {
			return e.acpRun(ctx, id, cmdName, nil)
		}})
	}
	return commands
}
