package tools

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Only decorators embedding mcpToolWrapper delegate concurrency. Embedding
// Tool itself intentionally erases the optional capability.
type cwdReadFileTool struct{ Tool }
type timeoutTool struct {
	Tool
	Timeout time.Duration
}
type providerToolWrapper struct{ Tool }
type mcpAppTool struct{ Tool }
type toolOverrideDecorator struct {
	mcpToolWrapper
	Alias string
}
type knowledgeOutputTruncationTool struct {
	mcpToolWrapper
	runtime *Runtime
}
type augmentedToolDecorator struct {
	mcpToolWrapper
	Defaults map[string]any
}
type outputTruncationTool struct {
	mcpToolWrapper
	runtime *Runtime
}
type toolTimestampTool struct {
	mcpToolWrapper
	Now func() time.Time
}
type webSearchTool struct{ concurrent }

func (t cwdReadFileTool) Execute(ctx context.Context, raw json.RawMessage) (Result, error) {
	a, e := Decode(raw)
	if e != nil {
		return Result{}, e
	}
	if len(a.Path) == 0 {
		return Result{}, errors.New("missing relative path")
	}
	return t.Tool.Execute(ctx, raw)
}
func (t timeoutTool) Execute(ctx context.Context, raw json.RawMessage) (Result, error) {
	if t.Timeout <= 0 {
		return t.Tool.Execute(ctx, raw)
	}
	child, cancel := context.WithTimeout(ctx, t.Timeout)
	defer cancel()
	return t.Tool.Execute(child, raw)
}
func (t toolOverrideDecorator) Name() string {
	if t.Alias != "" {
		return t.Alias
	}
	return t.Tool.Name()
}
func (t augmentedToolDecorator) Execute(ctx context.Context, raw json.RawMessage) (Result, error) {
	merged := map[string]any{}
	for k, v := range t.Defaults {
		merged[k] = v
	}
	if e := json.Unmarshal(raw, &merged); e != nil {
		return Result{}, e
	}
	b, e := json.Marshal(merged)
	if e != nil {
		return Result{}, e
	}
	return t.Tool.Execute(ctx, b)
}
func (t toolTimestampTool) Execute(ctx context.Context, raw json.RawMessage) (Result, error) {
	v, e := t.Tool.Execute(ctx, raw)
	v.Text = t.Now().UTC().Format(time.RFC3339) + " " + v.Text
	return v, e
}
func (t outputTruncationTool) Execute(ctx context.Context, raw json.RawMessage) (Result, error) {
	v, e := t.Tool.Execute(ctx, raw)
	if e != nil || len(v.Text) <= ToolLimit {
		return v, e
	}
	limited, e := t.runtime.limit(v.Text)
	v.Text = limited.Text
	return v, e
}
func (t knowledgeOutputTruncationTool) Execute(ctx context.Context, raw json.RawMessage) (Result, error) {
	return (outputTruncationTool{t.mcpToolWrapper, t.runtime}).Execute(ctx, raw)
}
func (r *Runtime) Matrix(target Tool) []Tool {
	reg := r.Registry()
	list := make([]Tool, 0, len(reg)+11)
	for _, n := range sorted(reg) {
		list = append(list, reg[n])
	}
	w := mcpToolWrapper{target}
	return append(list, webSearchTool{concurrent{tool{"search_web", r}}},
		cwdReadFileTool{reg["read_file"]}, timeoutTool{target, time.Minute},
		mcpAppTool{reg["call_mcp_tool"]}, providerToolWrapper{target},
		toolOverrideDecorator{w, ""}, knowledgeOutputTruncationTool{w, r},
		augmentedToolDecorator{w, nil}, outputTruncationTool{w, r}, toolTimestampTool{w, time.Now}, w)
}
