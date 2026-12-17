package app

import (
	"agy/internal/mcp"
	"agy/internal/security"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type servers map[string]mcp.Config

func (s *servers) UnmarshalJSON(raw []byte) error {
	var items map[string]json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || items == nil {
		return errors.New("invalid MCP configuration")
	}
	result := servers{}
	for k, v := range items {
		var c mcp.Config
		if json.Unmarshal(v, &c.URL) != nil {
			if err := json.Unmarshal(v, &c); err != nil {
				return errors.New("invalid MCP server")
			}
		}
		result[k] = c
	}
	*s = result
	return nil
}

func validateServer(name string, c mcp.Config) error {
	if strings.TrimSpace(name) == "" || strings.ContainsAny(name+c.Command, "\x00\r\n") || (c.Command == "") == (c.URL == "") {
		return errors.New("expected exactly one MCP command or URL")
	}
	if c.URL != "" {
		u, err := url.Parse(c.URL)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Scheme != "http" && u.Scheme != "https" {
			return errors.New("expected HTTP(S) endpoint without credentials")
		}
	} else if !slices.Contains([]string{"", "content-length", "ndjson"}, c.Framing) {
		return errors.New("invalid MCP framing")
	}
	return nil
}

func readServers(path string) (servers, error) {
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return servers{}, nil
	}
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > 1<<20 {
		return nil, errors.New("expected a regular MCP file up to 1 MiB")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var outer map[string]json.RawMessage
	if err = json.Unmarshal(b, &outer); err != nil {
		return nil, err
	}
	if items, ok := outer["mcpServers"]; ok {
		b = items
	}
	var s servers
	err = json.Unmarshal(b, &s)
	return s, err
}

func (cfg *Settings) loadServers(root, file string) (servers, error) {
	project, err := readServers(filepath.Join(root, ".mcp.json"))
	if err != nil {
		return nil, err
	}
	saved, err := readServers(file)
	if err != nil {
		return nil, err
	}
	if cfg.Remote == nil {
		cfg.Remote = map[string]string{}
	}
	for _, list := range []servers{saved, cfg.MCPServers} {
		for name, c := range list {
			project[name] = c
		}
	}
	cfg.MCPServers = project
	for name, c := range project {
		if err := validateServer(name, c); err != nil {
			return nil, err
		}
		if c.Command != "" {
			cfg.Remote[name] = "stdio:" + name
			for k, v := range c.Env {
				if strings.ContainsAny(k, "\x00=") || k == "" {
					return nil, errors.New("invalid MCP environment key")
				}
				key := strings.ToUpper(k)
				if strings.Contains(key, "KEY") || strings.Contains(key, "TOKEN") || strings.Contains(key, "SECRET") || strings.Contains(key, "PASS") {
					security.RegisterSecret(v)
				}
			}
		} else {
			cfg.Remote[name] = c.URL
		}
	}
	return saved, nil
}

func (e *Engine) manageServers(args []string, saved servers, path string, out io.Writer) error {
	if !e.Admin.mcpEnabled() {
		return adminDenied("MCP")
	}
	if len(args) == 0 || args[0] == "list" {
		names := []string{}
		for k := range e.Config.Remote {
			if e.Admin.server(k) {
				names = append(names, k)
			}
		}
		slices.Sort(names)
		for _, name := range names {
			target := e.Config.Remote[name]
			if strings.HasPrefix(target, "stdio:") {
				target = "stdio " + e.Config.MCPServers[name].Command
			}
			fmt.Fprintln(out, security.Redact(name+" "+target))
		}
		return nil
	}
	if len(args) < 2 {
		return errors.New("expected mcp add NAME [--] URL|COMMAND [args...] or remove NAME")
	}
	name := args[1]
	if !e.Admin.server(name) {
		return adminDenied("MCP server")
	}
	switch {
	case args[0] == "remove" && len(args) == 2:
		delete(saved, name)
	case args[0] == "add" && len(args) >= 3:
		c := mcp.Config{Command: args[2], Args: args[3:]}
		if strings.Contains(c.Command, "://") {
			if len(c.Args) != 0 {
				return errors.New("unexpected MCP URL arguments")
			}
			c = mcp.Config{URL: args[2]}
		}
		if err := validateServer(name, c); err != nil {
			return err
		}
		saved[name] = c
	default:
		return errors.New("expected mcp add NAME [--] URL|COMMAND [args...] or remove NAME")
	}
	b, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	return savePrivate(path, b)
}

func (e *Engine) closeServers() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, r := range e.sessions {
		r.CloseMCP()
	}
}
