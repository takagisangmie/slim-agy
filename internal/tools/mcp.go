package tools

import (
	"agy/internal/mcp"
	"agy/internal/security"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
)

type clients struct {
	mu    sync.Mutex
	items map[string]*mcp.Client
}

func (r *Runtime) CloseMCP() {
	r.clients.mu.Lock()
	items := r.clients.items
	r.clients.items = nil
	r.clients.mu.Unlock()
	for _, c := range items {
		c.Close()
	}
}

func (r *Runtime) MCPStatus(server string) string {
	r.clients.mu.Lock()
	defer r.clients.mu.Unlock()
	if c := r.clients.items[server]; c != nil {
		return c.Status()
	}
	return "not connected"
}
func (r *Runtime) callMCP(ctx context.Context, server, method string, params map[string]any) (Result, error) {
	endpoint := r.mcpServers()[server]
	cfg := r.LocalServers[server]
	if endpoint != "" && !strings.HasPrefix(endpoint, "stdio:") {
		cfg.URL = endpoint
	}
	if endpoint == "" || cfg.Command == "" && cfg.URL == "" {
		return Result{}, errors.New("unknown MCP server")
	}
	r.clients.mu.Lock()
	if r.clients.items == nil {
		r.clients.items = map[string]*mcp.Client{}
	}
	c := r.clients.items[server]
	if c == nil {
		c = &mcp.Client{Proxy: r.Proxy}
		r.clients.items[server] = c
	}
	r.clients.mu.Unlock()
	r.Gate.ObserveExternal()
	b, err := c.Call(mcp.WithAsk(ctx, r.Ask), cfg, r.Roots[0], CommandEnv(), method, params)
	if err != nil {
		return Result{}, err
	}
	var result struct {
		IsError bool `json:"isError"`
	}
	if method == "tools/call" && json.Unmarshal(b, &result) == nil && result.IsError {
		return Result{}, fmt.Errorf("MCP tool failed: %s", Preview(security.Redact(string(b))))
	}
	return r.limit(security.Redact(string(b)))
}
