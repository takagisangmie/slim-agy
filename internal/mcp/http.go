package mcp

import (
	"agy/internal/security"
	"agy/internal/version"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

var ErrDisconnected = errors.New("MCP disconnected")

var transport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.HTTP2 = &http.HTTP2Config{SendPingTimeout: 20 * time.Second, PingTimeout: 10 * time.Second}
	return t
}()

func initializeParams(ctx context.Context) object {
	caps := object{}
	if askFor(ctx) != nil {
		caps["elicitation"] = object{"form": object{}}
	}
	return object{"protocolVersion": "2025-03-26", "capabilities": caps, "clientInfo": object{"name": "slim-agy", "version": version.Version}}
}

type httpSession struct {
	ready        bool
	id, protocol string
	seq          int
}

func (c *Client) post(ctx context.Context, url string, headers map[string]string, method string, params object, proxy *security.Proxy) (json.RawMessage, error) {
	h := &c.http
	body := object{"jsonrpc": "2.0", "method": method}
	if params != nil {
		body["params"] = params
	}
	notify := method == "notifications/initialized"
	if method == "" {
		body = params
		notify = true
	}
	if !notify {
		h.seq++
		body["id"] = h.seq
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("invalid MCP endpoint")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if h.id != "" {
		req.Header.Set("Mcp-Session-Id", h.id)
	}
	if h.protocol != "" {
		req.Header.Set("MCP-Protocol-Version", h.protocol)
	}
	if proxy != nil {
		if ok, why := proxy.Evaluate(req); !ok {
			return nil, errors.New(why)
		}
	}
	client := http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrDisconnected
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 401, 403:
		return nil, fmt.Errorf("MCP HTTP %d: authorization required; check server credentials (no automatic OAuth)", resp.StatusCode)
	case 404, 410:
		if h.ready {
			return nil, fmt.Errorf("%w: HTTP %d", ErrDisconnected, resp.StatusCode)
		}
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("MCP HTTP %d", resp.StatusCode)
	}
	if notify {
		return nil, nil
	}
	if method == "initialize" {
		h.id = resp.Header.Get("Mcp-Session-Id")
	}
	rd := io.LimitReader(resp.Body, maxFrame+1)
	decode := func(raw []byte) (json.RawMessage, error) {
		var msg struct {
			JSONRPC            string
			ID, Result, Params json.RawMessage
			Method             string
			Error              *rpcError
		}
		if len(raw) > maxFrame || json.Unmarshal(raw, &msg) != nil || msg.JSONRPC != "2.0" {
			return nil, errors.New("invalid MCP JSON-RPC response")
		}
		if msg.Method != "" {
			if len(msg.ID) == 0 {
				return nil, nil
			}
			if method == "initialize" {
				return nil, errors.New("unexpected MCP initialization request")
			}
			return c.post(ctx, url, headers, "", answer(ctx, msg.Method, msg.ID, msg.Params), proxy)
		}
		if string(msg.ID) != strconv.Itoa(h.seq) {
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
	if strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		sc := bufio.NewScanner(rd)
		sc.Buffer(nil, maxFrame)
		var event strings.Builder
		for sc.Scan() {
			line := sc.Text()
			if s, ok := strings.CutPrefix(line, "data:"); ok {
				event.WriteString(strings.TrimSpace(s))
				event.WriteByte('\n')
			}
			if line == "" && event.Len() > 0 {
				result, err := decode([]byte(event.String()))
				event.Reset()
				if err != nil || result != nil {
					return result, err
				}
			}
		}
		if event.Len() > 0 {
			return decode([]byte(event.String()))
		}
		return nil, ErrDisconnected
	}
	b, err := io.ReadAll(rd)
	if err != nil || len(b) == 0 {
		return nil, ErrDisconnected
	}
	result, err := decode(b)
	if result == nil && err == nil {
		return nil, ErrDisconnected
	}
	return result, err
}
func (c *Client) httpCall(ctx context.Context, url string, headers map[string]string, method string, params object) (json.RawMessage, error) {
	h := &c.http
	if !h.ready {
		*h = httpSession{}
		raw, err := c.post(ctx, url, headers, "initialize", initializeParams(ctx), c.Proxy)
		if err != nil {
			c.state.Store("initialization failed")
			if strings.Contains(err.Error(), "authorization required") {
				c.state.Store("authorization required")
			}
			return nil, fmt.Errorf("MCP initialize: %w", err)
		}
		var info struct {
			ProtocolVersion string
			Capabilities    map[string]json.RawMessage
		}
		if json.Unmarshal(raw, &info) != nil || info.ProtocolVersion == "" {
			return nil, errors.New("MCP initialize: missing protocolVersion")
		}
		h.protocol = info.ProtocolVersion
		if _, err = c.post(ctx, url, headers, "notifications/initialized", nil, c.Proxy); err != nil {
			return nil, fmt.Errorf("MCP notifications/initialized: %w", err)
		}
		c.connected(info.Capabilities)
		h.ready = true
	}
	data, err := c.post(ctx, url, headers, method, params, c.Proxy)
	if err != nil {
		var rpc *rpcError
		if !errors.As(err, &rpc) {
			h.ready = false
			c.state.Store("disconnected")
		}
		if errors.Is(err, ErrDisconnected) {
			return nil, fmt.Errorf("%w; outcome unknown, no replay. Next call reconnects", err)
		}
	}
	return data, err
}
