package app

import (
	"agy/internal/configfile"
	"agy/internal/mcp"
	"agy/internal/plugins"
	"agy/internal/security"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"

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
			if c.URL == "" {
				var extra struct {
					HTTPURL string `json:"httpUrl"`
				}
				_ = json.Unmarshal(v, &extra)
				c.URL = extra.HTTPURL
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
		return mcp.ValidateURL(c.URL)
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
	b, err := configfile.Read(path)
	if err != nil {
		return nil, err
	}
	var outer map[string]json.RawMessage
	if err = configfile.Decode(b, &outer); err != nil {
		return nil, err
	}
	if items, ok := outer["mcpServers"]; ok {
		b = items
	}
	var s servers
	err = configfile.Decode(b, &s)
	return s, err
}

func (cfg *Settings) loadServers(root, file string) (servers, error) {
	project, err := readServers(filepath.Join(root, ".mcp.json"))
	if err != nil {
		return nil, err
	}
	for _, path := range []string{filepath.Join(root, "mcp_config.json"), filepath.Join(filepath.Dir(file), "mcp_config.json")} {
		extra, err := readServers(path)
		if err != nil {
			return nil, err
		}
		for name, cfg := range extra {
			if _, exists := project[name]; !exists {
				project[name] = cfg
			}
		}
	}
	legacy, err := readServers(filepath.Join(root, ".agy-clone", "mcp.json"))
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
	for _, list := range []servers{legacy, saved, cfg.MCPServers} {
		for name, c := range list {
			project[name] = c
		}
	}
	cfg.MCPServers = project
	for name, c := range project {
		if c.Disabled {
			continue
		}
		if err := validateServer(name, c); err != nil {
			return nil, err
		}
		registerHeaders(c)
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

func (e *Engine) cleanHeaders(headers map[string]string) map[string]string {
	clean, dropped := mcp.FilterHeaders(headers)
	if dropped > 0 && e.warning != nil {
		e.warning(fmt.Sprintf("warning: ignored %d invalid, oversized or reserved MCP header(s)", dropped))
	}
	return clean
}
func registerHeaders(c mcp.Config) {
	for k, v := range c.Headers {
		key := strings.ToUpper(k)
		if strings.Contains(key, "AUTH") || strings.Contains(key, "KEY") || strings.Contains(key, "TOKEN") || strings.Contains(key, "SECRET") || strings.Contains(key, "PASS") {
			security.RegisterSecret(v)
		}
	}
}

// Merge the entire server definition before policy checks and client setup.
// An explicit server (including a disabled one) always shadows plugin defaults.
func (e *Engine) refreshPluginServers() {
	cfg := &e.Config
	cfg.Remote = maps.Clone(cfg.Remote)
	cfg.MCPServers = maps.Clone(cfg.MCPServers)
	for _, name := range e.pluginServers {
		delete(cfg.Remote, name)
		delete(cfg.MCPServers, name)
	}
	e.pluginServers = nil
	for name, c := range plugins.LoadActiveAssets(e.profile(), e.Roots).MCPServers {
		if _, ok := cfg.MCPServers[name]; ok || c.Disabled || cfg.Remote[name] != "" || !e.Admin.server(name) || validateServer(name, c) != nil {
			continue
		}
		if cfg.MCPServers == nil {
			cfg.MCPServers = servers{}
		}
		if cfg.Remote == nil {
			cfg.Remote = map[string]string{}
		}
		c.Headers = e.cleanHeaders(c.Headers)
		registerHeaders(c)
		cfg.MCPServers[name] = c
		cfg.Remote[name] = c.URL
		if c.Command != "" {
			cfg.Remote[name] = "stdio:" + name
		}
		e.pluginServers = append(e.pluginServers, name)
	}
}
func (e *Engine) manageServers(args []string, saved servers, path string, out io.Writer) error {
	if !e.Admin.mcpEnabled() {
		return adminDenied("MCP")
	}
	if len(args) == 0 || args[0] == "list" {
		names := []string{}
		seen := map[string]bool{}
		for k := range e.Config.Remote {
			if e.Admin.server(k) {
				names = append(names, k)
				seen[k] = true
			}
		}
		for k, c := range saved {
			if c.Disabled && !seen[k] && e.Admin.server(k) {
				names = append(names, k)
			}
		}
		slices.Sort(names)
		for _, name := range names {
			if c, ok := saved[name]; ok && c.Disabled {
				fmt.Fprintln(out, security.Redact(name+" [disabled]"))
				continue
			}
			target := e.Config.Remote[name]
			if strings.HasPrefix(target, "stdio:") {
				target = "stdio " + e.Config.MCPServers[name].Command
			}
			fmt.Fprintln(out, security.Redact(name+" "+target))
		}
		return nil
	}
	if args[0] == "add" {
		var kind string
		env := map[string]string{}
		headers := map[string]string{}
		pos := 1
		for pos < len(args) {
			s := args[pos]
			if s == "--" {
				pos++
				break
			}
			if !strings.HasPrefix(s, "-") {
				break
			}
			key, val, eq := strings.Cut(strings.TrimLeft(s, "-"), "=")
			next := func() (string, error) {
				if eq {
					return val, nil
				}
				if pos+1 >= len(args) {
					return "", fmt.Errorf("missing value for %s", s)
				}
				pos++
				return args[pos], nil
			}
			switch key {
			case "t", "type":
				v, err := next()
				if err != nil {
					return err
				}
				kind = strings.ToLower(v)
				if kind != "stdio" && kind != "http" {
					return errors.New("mcp add --type must be stdio or http")
				}
			case "e", "env":
				v, err := next()
				if err != nil {
					return err
				}
				k, ev, ok := strings.Cut(v, "=")
				if !ok || k == "" || strings.ContainsAny(k, "\x00=") {
					return errors.New("expected --env KEY=value")
				}
				env[k] = ev
			case "H", "header":
				v, err := next()
				if err != nil {
					return err
				}
				k, hv, ok := strings.Cut(v, ":")
				if !ok || strings.TrimSpace(k) == "" {
					return errors.New("expected --header 'Key: Value'")
				}
				headers[strings.TrimSpace(k)] = strings.TrimSpace(hv)
			default:
				return fmt.Errorf("unknown mcp add flag %s", s)
			}
			pos++
		}
		rest := args[pos:]
		if len(rest) < 2 {
			return errors.New("expected mcp add [flags] <name> <commandOrUrl> [args...]")
		}
		name := rest[0]
		if !e.Admin.server(name) {
			return adminDenied("MCP server")
		}
		target := rest[1]
		isHTTP := kind == "http" || kind == "" && strings.Contains(target, "://")
		var c mcp.Config
		if isHTTP {
			if len(rest) > 2 {
				return errors.New("unexpected MCP URL arguments")
			}
			c = mcp.Config{URL: target}
			if len(headers) > 0 {
				c.Headers = headers
			}
		} else {
			c = mcp.Config{Command: target, Args: rest[2:]}
			if len(env) > 0 {
				c.Env = env
			}
		}
		if err := validateServer(name, c); err != nil {
			return err
		}
		c.Headers = e.cleanHeaders(c.Headers)
		saved[name] = c
		b, err := json.Marshal(saved)
		if err != nil {
			return err
		}
		return savePrivate(path, b)
	}
	if len(args) != 2 {
		return errors.New("expected mcp add|remove|enable|disable NAME ...")
	}
	name := args[1]
	if !e.Admin.server(name) {
		return adminDenied("MCP server")
	}
	switch args[0] {
	case "remove":
		delete(saved, name)
	case "enable", "disable":
		c, ok := saved[name]
		if !ok {
			return errors.New("unknown saved MCP server")
		}
		c.Disabled = args[0] == "disable"
		saved[name] = c
	default:
		return errors.New("expected mcp add|remove|enable|disable|list")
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
