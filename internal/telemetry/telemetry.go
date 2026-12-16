package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const OptOut = "[REDACTED: telemetry opt-out]"

type Config struct {
	Endpoint string
	Headers  http.Header
	Enabled  bool
}

func truth(s string) bool { v, _ := strconv.ParseBool(s); return v }
func ConfigFromEnv() (Config, error) {
	if truth(os.Getenv("OTEL_SDK_DISABLED")) || !truth(os.Getenv("ANTIGRAVITY_OTEL_ENABLED")) {
		return Config{}, nil
	}
	endpoint := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	if endpoint == "" {
		return Config{}, nil
	}
	c := Config{endpoint, http.Header{}, true}
	for kv := range strings.SplitSeq(os.Getenv("OTEL_EXPORTER_OTLP_HEADERS"), ",") {
		if kv == "" {
			continue
		}
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return Config{}, errors.New("invalid OTLP headers")
		}
		c.Headers.Set(strings.TrimSpace(k), strings.TrimSpace(v))
	}
	if e := c.validate(); e != nil {
		return Config{}, e
	}
	return c, nil
}
func (c Config) validate() error {
	u, e := url.Parse(c.Endpoint)
	if e != nil || u.Hostname() == "" || u.Scheme != "https" && u.Scheme != "http" {
		return errors.New("invalid OTLP endpoint")
	}
	switch strings.ToLower(u.Hostname()) {
	case "localhost", "127.0.0.1", "::1":
		return nil
	}
	if u.Scheme == "http" && (u.User != nil || len(c.Headers) > 0) {
		return errors.New("refusing plaintext remote OTLP with credentials")
	}
	return nil
}
func (c Config) LanguageServer(skip *bool) Config {
	if skip == nil || *skip {
		return Config{}
	}
	return c
}
func (c Config) Filter(v string) string {
	if !c.Enabled {
		return OptOut
	}
	return v
}
func (c Config) Emit(ctx context.Context, event string) error {
	if !c.Enabled {
		return nil
	}
	if e := c.validate(); e != nil {
		return e
	}
	data, _ := json.Marshal(map[string]any{"resourceLogs": []any{map[string]any{"scopeLogs": []any{map[string]any{"logRecords": []any{map[string]any{"timeUnixNano": strconv.FormatInt(time.Now().UnixNano(), 10), "body": map[string]string{"stringValue": event}}}}}}}})
	req, e := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(c.Endpoint, "/")+"/v1/logs", bytes.NewReader(data))
	if e != nil {
		return e
	}
	for k, v := range c.Headers {
		req.Header[k] = v
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, e := client.Do(req)
	if e != nil {
		return errors.New("OTLP transport failed")
	}
	r.Body.Close()
	if r.StatusCode/100 != 2 {
		return errors.New("OTLP rejected")
	}
	return nil
}
