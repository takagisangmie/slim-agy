package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

var badURL = errors.New("expected a canonical HTTP(S) MCP endpoint without credentials")
var hostLabel = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

// Validate before creating requests. A parser error may contain a token or
// embedded password, so callers only receive a generic diagnostic.
func ValidateURL(raw string) error {
	if !(strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://")) || strings.ContainsAny(raw, "\\#") || strings.IndexFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0 {
		return badURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Opaque != "" || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") {
		return badURL
	}
	if _, err = url.QueryUnescape(u.RawQuery); err != nil {
		return badURL
	}
	if p := u.Port(); p != "" {
		port, err := strconv.ParseUint(p, 10, 16)
		if err != nil || port == 0 || strconv.FormatUint(port, 10) != p {
			return badURL
		}
	}
	host := u.Hostname()
	if strings.ContainsAny(u.Host, "[]:") && strings.HasPrefix(u.Host, "[") {
		if ip, err := netip.ParseAddr(host); err != nil || !ip.Is6() || ip.Zone() != "" {
			return badURL
		}
		return nil
	}
	if len(host) > 253 {
		return badURL
	}
	for _, label := range strings.Split(strings.TrimSuffix(host, "."), ".") {
		if !hostLabel.MatchString(label) {
			return badURL
		}
	}
	if strings.Trim(host, "0123456789.") == "" {
		if _, err := netip.ParseAddr(host); err != nil {
			return badURL
		}
	}
	return nil
}

var headerName = regexp.MustCompile("^[!#$%&'*+.^_" + string(rune(96)) + "|~0-9A-Za-z-]+$")

// Preserve custom credentials, but never let configuration override wire
// framing, routing, session negotiation or protocol headers.
func FilterHeaders(src map[string]string) (map[string]string, int) {
	if src == nil {
		return nil, 0
	}
	dst := make(map[string]string)
	names := make([]string, 0, len(src))
	for k := range src {
		names = append(names, k)
	}
	sort.Strings(names)
	total := 0
	for _, k := range names {
		v := src[k]
		if !headerName.MatchString(k) || len(k) > 256 || len(k)+len(v) > 8192 || total+len(k)+len(v) > 32768 || strings.IndexFunc(v, func(r rune) bool { return unicode.IsControl(r) && r != '\t' || unicode.Is(unicode.Cf, r) }) >= 0 {
			continue
		}
		name := http.CanonicalHeaderKey(k)
		switch name {
		case "Host", "Content-Length", "Transfer-Encoding", "Connection", "Proxy-Connection", "Proxy-Authorization", "Te", "Trailer", "Upgrade", "Expect", "Keep-Alive", "Content-Type", "Accept", "Mcp-Session-Id", "Mcp-Protocol-Version":
			continue
		}
		if _, exists := dst[name]; exists {
			continue
		}
		dst[name] = v
		total += len(k) + len(v)
	}
	return dst, len(src) - len(dst)
}

type toolSpec struct{ invalid, summary bool }

func inspectSchema(raw json.RawMessage) toolSpec {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return toolSpec{invalid: len(raw) > 0}
	}
	var props map[string]json.RawMessage
	_ = json.Unmarshal(fields["properties"], &props)
	isPresent := func(raw json.RawMessage) bool {
		t := bytes.TrimSpace(raw)
		return len(t) > 0 && string(t) != "null"
	}
	rule := toolSpec{summary: isPresent(props["toolSummary"])}
	for _, key := range []string{"$ref", "allOf", "anyOf", "oneOf", "if", "then", "else", "not", "patternProperties"} {
		if fields[key] != nil {
			return rule
		}
	}
	if v := bytes.TrimSpace(fields["additionalProperties"]); string(v) == "true" || len(v) > 0 && v[0] == '{' {
		return rule
	}
	if v := bytes.TrimSpace(fields["type"]); len(v) > 0 && string(v) != `"object"` {
		return rule
	}
	var required []string
	if v := fields["required"]; v != nil && json.Unmarshal(v, &required) != nil {
		rule.invalid = true
	}
	for _, name := range required {
		if !isPresent(props[name]) {
			rule.invalid = true
		}
	}
	return rule
}
func (c *Client) discover(data json.RawMessage) (json.RawMessage, error) {
	var response map[string]json.RawMessage
	if json.Unmarshal(data, &response) != nil || response["tools"] == nil {
		return data, nil
	}
	var items []json.RawMessage
	if json.Unmarshal(response["tools"], &items) != nil {
		return nil, errors.New("invalid MCP tools list")
	}
	valid := make([]json.RawMessage, 0, len(items))
	if c.specs == nil {
		c.specs = map[string]toolSpec{}
	}
	for _, item := range items {
		var tool struct {
			Name        string
			InputSchema json.RawMessage
		}
		if json.Unmarshal(item, &tool) != nil || tool.Name == "" {
			continue
		}
		spec := inspectSchema(tool.InputSchema)
		c.specs[tool.Name] = spec
		if spec.invalid {
			continue
		}
		valid = append(valid, item)
	}
	if n := len(items) - len(valid); n != 0 {
		response["tools"], _ = json.Marshal(valid)
		response["warning"], _ = json.Marshal("disabled " + strconv.Itoa(n) + " invalid MCP tool schema(s)")
		return json.Marshal(response)
	}
	return data, nil
}
func (c *Client) prepare(params object) (object, error) {
	name, _ := params["name"].(string)
	rule := c.specs[name]
	if rule.invalid {
		return nil, errors.New("MCP tool disabled due to invalid input schema")
	}
	args, _ := params["arguments"].(map[string]any)
	if _, ok := args["toolSummary"]; ok && !rule.summary {
		params = maps.Clone(params)
		args = maps.Clone(args)
		delete(args, "toolSummary")
		params["arguments"] = args
	}
	return params, nil
}
