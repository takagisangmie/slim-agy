// Package mcp implements session-scoped JSON-RPC over local process pipes.
package mcp

import (
	"agy/internal/security"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Config struct {
	URL      string            `json:"url,omitempty"`
	Command  string            `json:"command,omitempty"`
	Args     []string          `json:"args,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"`
	Framing  string            `json:"framing,omitempty"`
	Disabled bool              `json:"disabled,omitempty"`
}

const maxFrame = 16 << 20

type object = map[string]any

// A server has one reader and at most one call in flight. Notifications and
// server pings may be interleaved with the response to that call.
type Client struct {
	specs    map[string]toolSpec
	Proxy    *security.Proxy
	http     httpSession
	state    atomic.Value
	current  atomic.Pointer[process]
	refresh  bool
	once     sync.Once
	slot     chan struct{}
	lifetime context.Context
	shutdown context.CancelFunc
	proc     *process
}
type process struct {
	in     io.WriteCloser
	out    *bufio.Reader
	close  func()
	header bool
	done   <-chan struct{}
	seq    int
}

func start(c Config, dir string, env []string, header bool) (*process, error) {
	cmd := exec.Command(c.Command, c.Args...)
	cmd.Dir = dir
	cmd.Env = append([]string{}, env...)
	for k, v := range c.Env {
		if k == "" || strings.ContainsAny(k, "=\x00") {
			return nil, errors.New("invalid MCP environment key")
		}
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	job, err := security.NewJob()
	if err != nil {
		return nil, err
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		job.Close()
		return nil, err
	}
	out, writer, err := os.Pipe()
	if err != nil {
		job.Close()
		in.Close()
		return nil, err
	}
	cmd.Stdout = writer
	err = job.Start(cmd)
	writer.Close()
	if err != nil {
		job.Close()
		in.Close()
		out.Close()
		return nil, err
	}
	closeJob := sync.OnceFunc(func() { _ = job.Close() })
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); closeJob(); close(done) }()
	return &process{done: done, in: in, out: bufio.NewReader(out), header: header, close: func() {
		closeJob()
		_ = in.Close()
		_ = out.Close()
		<-done
	}}, nil
}

func (p *process) send(v object) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > maxFrame {
		return errors.New("oversized MCP request")
	}
	if p.header {
		if _, err = fmt.Fprintf(p.in, "Content-Length: %d\r\n\r\n", len(b)); err != nil {
			return err
		}
	} else {
		b = append(b, '\n')
	}
	_, err = p.in.Write(b)
	return err
}

func readFrame(r *bufio.Reader) ([]byte, bool, error) {
	for {
		var line []byte
		for {
			part, err := r.ReadSlice('\n')
			if len(line)+len(part) > maxFrame {
				return nil, false, errors.New("oversized MCP frame")
			}
			line = append(line, part...)
			if err == bufio.ErrBufferFull {
				continue
			}
			if err != nil {
				return nil, false, err
			}
			break
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		if line[0] == '{' {
			return line, false, nil
		}
		size := 0
		for n := 0; len(line) > 0; n++ {
			key, value, ok := strings.Cut(string(line), ":")
			if !ok || n >= 32 {
				return nil, false, errors.New("invalid MCP header")
			}
			if strings.EqualFold(key, "Content-Length") {
				num, err := strconv.Atoi(strings.TrimSpace(value))
				if err != nil || size != 0 || num <= 0 || num > maxFrame {
					return nil, false, errors.New("invalid MCP content length")
				}
				size = num
			}
			next, err := r.ReadSlice('\n')
			if err != nil {
				return nil, false, err
			}
			line = bytes.TrimSpace(next)
		}
		if size == 0 {
			return nil, false, errors.New("missing MCP content length")
		}
		b := make([]byte, size)
		_, err := io.ReadFull(r, b)
		return b, true, err
	}
}

type rpcError struct {
	Code    int
	Message string
}

func (e *rpcError) Error() string {
	return fmt.Sprintf("MCP error %d: %s", e.Code, security.Redact(e.Message))
}
func (p *process) request(ctx context.Context, method string, params object) (json.RawMessage, error) {
	p.seq++
	if err := p.send(object{"jsonrpc": "2.0", "id": p.seq, "method": method, "params": params}); err != nil {
		return nil, err
	}
	for {
		raw, header, err := readFrame(p.out)
		if err != nil {
			return nil, err
		}
		p.header = header
		var msg struct {
			JSONRPC, Method    string
			ID, Result, Params json.RawMessage
			Error              *rpcError
		}
		if json.Unmarshal(raw, &msg) != nil || msg.JSONRPC != "2.0" {
			return nil, errors.New("invalid MCP response")
		}
		if msg.Method != "" {
			if len(msg.ID) == 0 {
				continue
			}
			answer := answer(ctx, msg.Method, msg.ID, msg.Params)
			if err = p.send(answer); err != nil {
				return nil, err
			}
			continue
		}
		if string(msg.ID) != strconv.Itoa(p.seq) {
			return nil, errors.New("unexpected MCP response id")
		}
		if msg.Error != nil {
			return nil, msg.Error
		}
		if len(msg.Result) == 0 || msg.Result[0] != '{' {
			return nil, errors.New("missing MCP result")
		}
		return msg.Result, nil
	}
}

// Interrupt blocked reads and writes by closing the entire job. A transport
// failure invalidates the session. Never replay a tool call after failure.
func (c *Client) exchange(ctx context.Context, method string, params object) (json.RawMessage, error) {
	p := c.proc
	if err := ctx.Err(); err != nil {
		p.close()
		c.proc = nil
		return nil, err
	}
	stop := context.AfterFunc(ctx, p.close)
	data, err := p.request(ctx, method, params)
	if err == nil && method == "initialize" {
		err = p.send(object{"jsonrpc": "2.0", "method": "notifications/initialized"})
	}
	if !stop() || ctx.Err() != nil {
		err = ctx.Err()
	}
	var rpc *rpcError
	if err != nil && (method == "initialize" || !errors.As(err, &rpc)) {
		p.close()
		c.proc = nil
	}
	return data, err
}

func (c *Client) Status() string {
	if p := c.current.Load(); p != nil {
		select {
		case <-p.done:
			return "disconnected"
		default:
		}
	}

	if state, ok := c.state.Load().(string); ok {
		return state
	}
	return "not connected"
}
func (c *Client) connected(capabilities map[string]json.RawMessage) {
	var names []string
	for _, name := range []string{"tools", "resources", "prompts"} {
		if capabilities[name] != nil {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	c.state.Store("connected " + strings.Join(names, ","))
}
func (c *Client) setup() {
	c.once.Do(func() {
		c.slot = make(chan struct{}, 1)
		c.lifetime, c.shutdown = context.WithCancel(context.Background())
	})
}

func (c *Client) Call(ctx context.Context, cfg Config, dir string, env []string, method string, params object) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	c.setup()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.lifetime.Done():
		return nil, errors.New("MCP session closed")
	case c.slot <- struct{}{}:
	}
	defer func() { <-c.slot }()
	stop := context.AfterFunc(c.lifetime, cancel)
	defer stop()
	if c.lifetime.Err() != nil {
		return nil, errors.New("MCP session closed")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	before := c.Status()
	defer func() {
		if errors.Is(ctx.Err(), context.Canceled) {
			c.current.Store(nil)
			c.state.Store(before)
		}
	}()
	if cfg.URL != "" {
		if err := ValidateURL(cfg.URL); err != nil {
			return nil, err
		}
		cfg.Headers, _ = FilterHeaders(cfg.Headers)
	}
	if method == "tools/call" {
		args, _ := params["arguments"].(map[string]any)
		name, _ := params["name"].(string)
		_, seen := c.specs[name]
		if _, ok := args["toolSummary"]; ok && !seen {
			raw, err := c.callLocked(ctx, cfg, dir, env, "tools/list", object{})
			if err != nil {
				return nil, err
			}
			if _, err = c.discover(raw); err != nil {
				return nil, err
			}
		}
		var err error
		if params, err = c.prepare(params); err != nil {
			return nil, err
		}
	}
	raw, err := c.callLocked(ctx, cfg, dir, env, method, params)
	if err == nil && method == "tools/list" {
		return c.discover(raw)
	}
	return raw, err
}

func (c *Client) callLocked(ctx context.Context, cfg Config, dir string, env []string, method string, params object) (json.RawMessage, error) {
	if cfg.URL != "" {
		return c.httpCall(ctx, cfg.URL, cfg.Headers, method, params)
	}
	if c.proc != nil {
		select {
		case <-c.proc.done:
			c.proc.close()
			c.proc = nil
			c.refresh = true
			c.state.Store("disconnected")
		default:
		}
	}
	if c.proc == nil {
		header := cfg.Framing == "content-length"
		for {
			p, err := start(cfg, dir, env, header)
			if err != nil {
				return nil, err
			}
			c.proc = p
			c.current.Store(p)
			initCtx := ctx
			auto := cfg.Framing == "" && !header
			if auto {
				var stop context.CancelFunc
				initCtx, stop = context.WithTimeout(ctx, 5*time.Second)
				defer stop()
			}
			info, err := c.exchange(initCtx, "initialize", initializeParams(ctx))
			if err == nil {
				var init struct{ Capabilities map[string]json.RawMessage }
				if json.Unmarshal(info, &init) != nil {
					p.close()
					c.proc = nil
					return nil, errors.New("invalid MCP initialization result")
				}
				c.connected(init.Capabilities)
				break
			}
			c.state.Store("disconnected")
			var rpc *rpcError
			if !auto || ctx.Err() != nil || errors.As(err, &rpc) {
				if !errors.As(err, &rpc) && ctx.Err() == nil {
					return nil, fmt.Errorf("%w during initialize: %w", ErrDisconnected, err)
				}
				return nil, fmt.Errorf("MCP initialize: %w", err)
			}
			header = true
		}
	}
	if c.refresh && method == "tools/call" {
		info, err := c.exchange(ctx, "tools/list", object{})
		if err != nil {
			if c.proc == nil {
				c.state.Store("disconnected")
				return nil, fmt.Errorf("%w during tools refresh: %w", ErrDisconnected, err)
			}
			return nil, fmt.Errorf("MCP refresh: %w", err)
		}
		if _, err = c.discover(info); err != nil {
			return nil, err
		}
		if params, err = c.prepare(params); err != nil {
			return nil, err
		}
	}
	if method == "tools/call" || method == "tools/list" {
		c.refresh = false
	}
	data, err := c.exchange(ctx, method, params)
	if err != nil && c.proc == nil {
		c.refresh = true
		c.state.Store("disconnected")
		return nil, fmt.Errorf("%w: %w; outcome unknown, no replay. Next call reconnects", ErrDisconnected, err)
	}
	return data, err
}

func (c *Client) Close() {
	c.setup()
	c.shutdown()
	c.slot <- struct{}{}
	defer func() { <-c.slot }()
	if c.proc != nil {
		c.proc.close()
		c.proc = nil
	}
}
