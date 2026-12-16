package security

import (
	"agy/internal/security/sensitivity"
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
)

var userinfo = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/\s@]+@`)
var secrets = []*regexp.Regexp{
	regexp.MustCompile(`AIzaSy[0-9A-Za-z-_]+`),
	regexp.MustCompile(`ghp_[0-9a-zA-Z]{36}`),
	regexp.MustCompile(`(?i)Bearer[ \t]+[A-Za-z0-9-._~+/]+=*`),
	regexp.MustCompile(`(?i)[a-z0-9_]*(?:secret|password|token|key)[a-z0-9_]*[ \t]*(?:[:=]=?)[ \t]*[^\s]+`),
}

var registered struct {
	sync.RWMutex
	keys []string
}

// Keep earlier credentials protected when a REPL session switches providers.
func RegisterSecret(key string) {
	if key == "" {
		return
	}
	registered.Lock()
	defer registered.Unlock()
	if !slices.Contains(registered.keys, key) {
		registered.keys = append(registered.keys, key)
		sort.Slice(registered.keys, func(i, j int) bool { return len(registered.keys[i]) > len(registered.keys[j]) })
	}
}
func MaskSecrets(s string) string {
	registered.RLock()
	defer registered.RUnlock()
	for _, key := range registered.keys {
		s = strings.ReplaceAll(s, key, "<redacted>")
	}
	return s
}

// Mask decoded values, so JSON quoting cannot hide credentials. Keep numbers exact.
func MaskJSON(raw []byte) ([]byte, error) {
	registered.RLock()
	empty := len(registered.keys) == 0
	registered.RUnlock()
	if empty {
		return raw, nil
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var walk func(any) any
	walk = func(x any) any {
		switch val := x.(type) {
		case string:
			return MaskSecrets(val)
		case []any:
			for i, v := range val {
				val[i] = walk(v)
			}
		case map[string]any:
			out := make(map[string]any, len(val))
			for k, v := range val {
				out[k] = walk(v)
			}
			return out
		}
		return x
	}
	return json.Marshal(walk(v))
}

// StreamMask buffers just the suffix that may continue into a credential.
func StreamMask(emit func(string)) (write func(string), flush func()) {
	var tail string
	write = func(chunk string) {
		s := MaskSecrets(tail + chunk)
		tail = ""
		registered.RLock()
		for _, key := range registered.keys {
			for n := min(len(s), len(key)-1); n > len(tail); n-- {
				if strings.HasSuffix(s, key[:n]) {
					tail = key[:n]
					break
				}
			}
		}
		registered.RUnlock()
		if len(s) > len(tail) {
			emit(s[:len(s)-len(tail)])
		}
	}
	flush = func() {
		if tail != "" {
			emit(tail)
			tail = ""
		}
	}
	return
}

func Redact(s string) string {
	s = MaskSecrets(s)
	s = userinfo.ReplaceAllString(s, "$1***@")
	for _, r := range secrets {
		s = r.ReplaceAllString(s, "<redacted>")
	}
	return s
}
func RedactACP(v any) any {
	switch x := v.(type) {
	case []any:
		y := make([]any, len(x))
		for i, a := range x {
			y[i] = RedactACP(a)
		}
		return y
	case map[string]any:
		y := map[string]any{}
		for k, a := range x {
			switch strings.ToLower(k) {
			case "headers", "api-key", "apikey", "api_key":
				y[k] = "<redacted>"
			default:
				y[k] = RedactACP(a)
			}
		}
		return y
	case string:
		return Redact(x)
	case json.RawMessage:
		var y any
		if json.Unmarshal(x, &y) == nil {
			return RedactACP(y)
		}
		return "<redacted>"
	}
	return v
}

const Auto = "AGENT_PERMISSION_PRESET_AUTO"

type Tracker = sensitivity.Tracker

func NewSafetyGateHook(mode string) *Tracker {
	if mode == Auto {
		return &Tracker{}
	}
	return nil
}
