package app

import (
	"agy/internal/provider"
	"agy/internal/security"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type credentials struct {
	Provider string `json:"provider"`
	BaseURL  string `json:"base_url"`
	Model    string `json:"model"`
	Key      string `json:"api_key"`
	Source   string `json:"-"`
}

func first(values ...string) string {
	for _, s := range values {
		if s != "" {
			return s
		}
	}
	return ""
}
func looksResponses(base string) bool {
	u, err := url.Parse(base)
	if err != nil {
		return false
	}
	return strings.Contains(u.Path, "/responses")
}
func looksOpenAI(base string) bool {
	u, err := url.Parse(base)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "api.openai.com", "api.deepseek.com", "openrouter.ai":
		return true
	}
	return strings.Contains(u.Path, "/chat/completions")
}
func authPath(state string, global bool) (string, error) {
	if global {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		state = filepath.Join(home, ".agy-clone")
	}
	if st, err := os.Lstat(state); err == nil && (!st.IsDir() || st.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0) {
		return "", errors.New("invalid auth directory")
	}
	return filepath.Join(state, "auth.json"), nil
}
func readAuth(state string, global bool) (credentials, error) {
	var c credentials
	path, err := authPath(state, global)
	if err != nil {
		return c, err
	}
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if !st.Mode().IsRegular() {
		return c, errors.New("invalid auth file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if json.Unmarshal(raw, &c) != nil {
		return credentials{}, errors.New("invalid auth.json")
	}
	if c.Provider == "" {
		if looksResponses(c.BaseURL) {
			c.Provider = "responses"
		} else if looksOpenAI(c.BaseURL) {
			c.Provider = "openai"
		}
	}
	c.Provider = first(c.Provider, "anthropic")
	c.Source = "workspace"
	if global {
		c.Source = "global"
	}
	return c, nil
}
func resolveAuth(o Options, state, repoConfig string) (credentials, error) {
	security.RegisterSecret(o.APIKey)
	var saved []credentials
	for _, global := range []bool{false, true} {
		if o.Global && !global {
			continue
		}
		if global {
			home, err := os.UserHomeDir()
			st, statErr := os.Stat(home)
			if !o.Global && (err != nil || statErr != nil || !st.IsDir()) {
				continue
			}
		}
		c, err := readAuth(state, global)
		if err == nil && !global && c.Provider == "" {
			// Legacy repository profiles are inputs only.
			c, err = readAuth(repoConfig, false)
		}
		if err != nil {
			return credentials{}, err
		}
		if c.Provider != "" {
			saved = append(saved, c)
		}
	}
	env := os.Getenv
	anth, open, deep := env("ANTHROPIC_API_KEY"), env("OPENAI_API_KEY"), env("DEEPSEEK_API_KEY")
	format := first(o.Provider, env("AGY_PROVIDER"))
	if format == "" {
		candidateURL := first(o.BaseURL, env("OPENAI_BASE_URL"), env("ANTHROPIC_BASE_URL"))
		switch {
		case looksResponses(candidateURL):
			format = "responses"
		case looksOpenAI(candidateURL), anth == "" && first(open, deep) != "":
			format = "openai"
		case anth != "":
			format = "anthropic"
		case len(saved) > 0:
			format = saved[0].Provider
		default:
			format = "anthropic"
		}
	}
	if format != "openai" && format != "anthropic" && format != "responses" {
		return credentials{}, errors.New("provider must be anthropic, openai or responses")
	}
	c := credentials{Provider: format, Source: "default"}
	defBase, defModel := "https://api.anthropic.com", "deepseek/deepseek-v4.1-flash"
	if format == "openai" || format == "responses" {
		c.Key = first(open, deep)
		c.BaseURL = env("OPENAI_BASE_URL")
		c.Model = env("OPENAI_MODEL")
		defBase, defModel = "https://api.openai.com", "gpt-4o-mini"
		if deep != "" && open == "" && c.BaseURL == "" {
			c.BaseURL = "https://api.deepseek.com"
			c.Model = first(c.Model, "deepseek-chat")
		}
	} else {
		c.Key, c.BaseURL, c.Model = anth, env("ANTHROPIC_BASE_URL"), env("ANTHROPIC_MODEL")
	}
	if first(c.Key, c.BaseURL, c.Model, env("AGY_PROVIDER")) != "" {
		c.Source = "env"
	}
	c.BaseURL = first(o.BaseURL, c.BaseURL)
	c.Model = first(o.Model, c.Model)
	c.Key = first(o.APIKey, c.Key)
	if first(o.Provider, o.APIKey, o.BaseURL, o.Model) != "" {
		c.Source = "cli"
	}
	for _, s := range saved {
		if s.Provider != format {
			continue
		}
		if c.Source == "default" {
			c.Source = s.Source
		}
		c.Model = first(c.Model, s.Model)
		// A repository must never redirect a global or environment credential.
		if s.Source == "global" || c.Key == "" && s.Key != "" || c.Key != "" && c.Key == s.Key {
			c.BaseURL = first(c.BaseURL, s.BaseURL)
		}
		c.Key = first(c.Key, s.Key)
	}
	c.Model = first(c.Model, defModel)
	c.BaseURL = first(c.BaseURL, defBase)
	security.RegisterSecret(c.Key)
	u, err := url.Parse(c.BaseURL)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Fragment != "" {
		return c, errors.New("expected an HTTP(S) API endpoint without user information")
	}
	return c, nil
}

const keySetupHint = "No API key configured. Use /login or run slim-agy auth login. You can also set ANTHROPIC_API_KEY, OPENAI_API_KEY or DEEPSEEK_API_KEY."

// Custom gateways such as local model servers may intentionally be keyless.
func (c credentials) needsKey() bool {
	if strings.TrimSpace(c.Key) != "" {
		return false
	}
	if c.Source == "logged_out" {
		return true
	}
	u, err := url.Parse(c.BaseURL)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "api.anthropic.com", "api.openai.com", "api.deepseek.com", "openrouter.ai":
		return true
	}
	return false
}

func (c credentials) client() provider.Client {
	return provider.Client{Format: c.Provider, BaseURL: c.BaseURL, Key: c.Key, API: provider.ModelAPIRetryConfig{Retries: 2, Backoff: 200 * time.Millisecond}, Output: provider.ModelOutputRetryConfig{Retries: 2}}
}
func (c credentials) report() object {
	u, _ := url.Parse(c.BaseURL)
	u.RawQuery = ""
	v := object{"provider": c.Provider, "model": security.Redact(c.Model), "base_url": security.Redact(u.String()), "api_key_configured": c.Key != "", "source": c.Source}
	return v
}
func (c credentials) status(out io.Writer, sandbox ...bool) error {
	v := c.report()
	if len(sandbox) > 0 {
		v["sandbox"] = sandbox[0]
	}
	return json.NewEncoder(out).Encode(v)
}
func (c credentials) save(state string, global bool) error {
	if strings.TrimSpace(c.Key) == "" {
		return errors.New("missing API key, set the provider environment variable or --api-key")
	}
	path, err := authPath(state, global)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return savePrivate(path, b)
}
func logout(state string, global bool) error {
	path, err := authPath(state, global)
	if err != nil {
		return err
	}
	if st, err := os.Lstat(path); err == nil && !st.Mode().IsRegular() {
		return errors.New("invalid auth file")
	}
	err = os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
