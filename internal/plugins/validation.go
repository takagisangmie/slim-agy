package plugins

import (
	"agy/internal/configfile"
	"agy/internal/mcp"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type authProvider struct {
	Type, Delivery, Description, AlternativeGroup string
	Optional                                      bool
	Domains                                       []string
	AdditionalAllowedUnauthenticatedHTTPHosts     []string
	CLIs, MCPServers                              []string
	Env                                           map[string]string
	APIKey                                        *struct{ Header string }
	OAuth2                                        *struct {
		ClientID, ClientSecret, AuthorizeURL, TokenURL, RedirectURL string
		Scopes                                                      []string
		AuthParams                                                  map[string]string
	}
}

func validateAuth(data []byte) error {
	var doc struct{ Providers map[string]authProvider }
	if !json.Valid(data) {
		return errors.New("expected strict JSON without comments or trailing commas")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return fmt.Errorf("invalid provider configuration: %w", err)
	}
	if len(doc.Providers) == 0 {
		return errors.New("expected non-empty providers object")
	}
	for name, p := range doc.Providers {
		if strings.TrimSpace(name) == "" || len(p.Domains) == 0 {
			return errors.New("provider requires name and domains")
		}
		if p.Optional && p.Type != "api_key" {
			return errors.New("optional is only supported for api_key providers")
		}
		for _, host := range p.Domains {
			if host == "" || strings.ContainsAny(host, "/ \t\r\n@") {
				return errors.New("invalid provider domain")
			}
		}
		if p.Delivery != "" && p.Delivery != "env" || p.Delivery == "env" && len(p.Env) == 0 {
			return errors.New("invalid delivery or missing env map")
		}
		switch p.Type {
		case "api_key":
		case "oauth2":
			if p.OAuth2 == nil || strings.TrimSpace(p.OAuth2.ClientID) == "" {
				return errors.New("oauth2 requires clientId")
			}
			for _, endpoint := range []string{p.OAuth2.AuthorizeURL, p.OAuth2.TokenURL} {
				if !strings.HasPrefix(endpoint, "https://") || mcp.ValidateURL(endpoint) != nil {
					return errors.New("oauth2 requires valid HTTPS authorizeUrl and tokenUrl")
				}
			}
		case "ssoproxy":
			if p.Delivery != "env" {
				return errors.New("ssoproxy requires env delivery")
			}
		default:
			return errors.New("unsupported provider type, expected api_key, oauth2 or ssoproxy")
		}
	}
	return nil
}

var hexColor = regexp.MustCompile(`^#(?:[[:xdigit:]]{3}|[[:xdigit:]]{6}|[[:xdigit:]]{8})$`)

func (rep *ValidationReport) checkThemes(root string) {
	if _, err := os.Lstat(filepath.Join(root, "theme")); err == nil {
		rep.Warnings = append(rep.Warnings, "theme: use themes/*.json")
	}
	if _, err := os.Lstat(filepath.Join(root, "themes")); os.IsNotExist(err) {
		return
	}
	dir := confined(root, "themes")
	entries, err := os.ReadDir(dir)
	if err != nil {
		rep.Errors = append(rep.Errors, "themes: inaccessible or outside plugin")
		return
	}
	seen := map[string]bool{}
	for _, entry := range entries {
		rel := filepath.Join("themes", entry.Name())
		if entry.IsDir() {
			rep.Warnings = append(rep.Warnings, "themes: nested theme directories are ignored")
			continue
		}
		if !strings.EqualFold(filepath.Ext(rel), ".json") {
			continue
		}
		path := confined(root, rel)
		st, err := os.Lstat(path)
		if err != nil || !st.Mode().IsRegular() || st.Size() > 65536 {
			rep.Errors = append(rep.Errors, rel+": expected a regular file up to 65536 bytes")
			continue
		}
		b, err := configfile.Read(path)
		var doc map[string]json.RawMessage
		if err != nil || json.Unmarshal(b, &doc) != nil || doc == nil {
			rep.Errors = append(rep.Errors, rel+": invalid theme JSON")
			continue
		}
		var id string
		if json.Unmarshal(doc["id"], &id) != nil || strings.TrimSpace(id) == "" {
			rep.Errors = append(rep.Errors, rel+": empty or invalid theme id")
			continue
		}
		rep.Components["themes"]++
		warn := func(v string) { rep.Warnings = append(rep.Warnings, rel+": "+v) }
		if seen[id] {
			warn("duplicate theme id")
		}
		seen[id] = true
		for name, raw := range doc {
			switch name {
			case "id":
			case "label":
				var label string
				if json.Unmarshal(raw, &label) != nil {
					rep.Errors = append(rep.Errors, rel+": invalid theme label")
				}
			case "wallpapers":
				var papers map[string]struct{ Src string }
				if json.Unmarshal(raw, &papers) != nil {
					rep.Errors = append(rep.Errors, rel+": invalid wallpapers")
					continue
				}
				for _, paper := range papers {
					src := paper.Src
					if !filepath.IsLocal(src) || strings.Contains(src, ":") || !hasFile(confined(root, src)) {
						warn("invalid or missing wallpaper path")
						continue
					}
					for _, part := range strings.Split(filepath.ToSlash(src), "/") {
						if strings.HasPrefix(part, ".") || part == "__pycache__" {
							warn("wallpaper path dropped by bundle")
							break
						}
					}
				}
			case "syntax", "theme", "tokens", "colors", "light", "dark":
				if !slices.Contains([]string{"syntax", "theme", "tokens"}, name) {
					warn(fmt.Sprintf("unknown field %q", name))
				}
				var colors map[string]any
				if json.Unmarshal(raw, &colors) != nil {
					warn("invalid color group")
					continue
				}
				for _, v := range colors {
					if value, ok := v.(string); ok && !hexColor.MatchString(value) {
						warn("invalid color")
						break
					}
				}
			default:
				warn(fmt.Sprintf("unknown field %q", name))
			}
		}
	}
}

func (rep *ValidationReport) validateAssets(root string) {
	rep.Components = map[string]int{"themes": 0, "skills": countDirSkills(confined(root, "skills")), "agents": countMarkdownFiles(confined(root, "agents")), "rules": countMarkdownFiles(confined(root, "rules")), "workflows": countWorkflowFiles(confined(root, "workflows"))}
	if _, err := os.Lstat(filepath.Join(root, "auth.json")); !os.IsNotExist(err) {
		path := confined(root, "auth.json")
		if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 {
			rep.Errors = append(rep.Errors, "auth.json: inaccessible, oversized or outside plugin")
		} else if b, err := configfile.Read(path); err != nil {
			rep.Errors = append(rep.Errors, "auth.json: read failed")
		} else if err = validateAuth(b); err != nil {
			rep.Errors = append(rep.Errors, "auth.json: "+err.Error())
		}
	}
	rep.checkThemes(root)
	servers, err := readPluginMCP(root)
	if err == nil {
		rep.Components["mcpServers"] = len(servers)
		for _, server := range servers {
			if server.URL != "" && mcp.ValidateURL(server.URL) != nil {
				rep.Errors = append(rep.Errors, "invalid MCP HTTP endpoint")
			}
			if _, n := mcp.FilterHeaders(server.Headers); n > 0 {
				rep.Warnings = append(rep.Warnings, "invalid or reserved MCP headers will be ignored")
			}
		}
	}
	slices.Sort(rep.Errors)
	slices.Sort(rep.Warnings)
}
