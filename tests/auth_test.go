package tests

import (
	"agy/internal/security"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func authCLI(t *testing.T, dir, home, stdin string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Dir = dir
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(strings.ToUpper(kv), "=")
		if strings.HasPrefix(k, "ANTHROPIC_") || strings.HasPrefix(k, "OPENAI_") || strings.HasPrefix(k, "OTEL_") || strings.HasPrefix(k, "ANTIGRAVITY_OTEL_") || k == "DEEPSEEK_API_KEY" || k == "AGY_PROVIDER" {
			continue
		}
		cmd.Env = append(cmd.Env, kv)
	}
	cmd.Env = append(cmd.Env, "AGY_MAX_TOKENS=", "AGY_ADMIN_SETTINGS=", "APPDATA="+home, "XDG_CONFIG_HOME="+home, "HOME="+home, "USERPROFILE="+home, "AGY_SKILLS_DIR="+filepath.Join(home, "skills"))
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdin = strings.NewReader(stdin)
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("CLI failed %v", err)
	}
	return string(b)
}

func TestAuthProfilesAndPriority(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	const key = "custom!$$@123abc"
	run := func(env []string, args ...string) string {
		s := authCLI(t, dir, home, "", env, append([]string{"auth"}, args...)...)
		check(t, !strings.Contains(s, key), "key leaked")
		return s
	}
	run(nil, "login", "--global", "--api-key", key, "--provider", "anthropic", "--model", "user")
	check(t, strings.Contains(run(nil, "status"), `"source":"global"`), "missing global")
	run(nil, "login", "--base-url", "https://openrouter.ai/api/v1", "--api-key", key, "--model", "project")
	s := run(nil, "status")
	check(t, strings.Contains(s, `"source":"workspace"`) && strings.Contains(s, `"provider":"openai"`) && strings.Contains(s, `"api_key_configured":true`) && strings.Contains(s, "project"), s)
	s = run([]string{"DEEPSEEK_API_KEY=" + key}, "status")
	check(t, strings.Contains(s, "https://api.deepseek.com") && strings.Contains(s, "deepseek-chat") && strings.Contains(s, `"source":"env"`), s)
	s = run([]string{"AGY_PROVIDER=openai", "OPENAI_API_KEY=" + key, "OPENAI_BASE_URL=https://env.local", "OPENAI_MODEL=env-model"}, "status", "--model", "flag-model")
	check(t, strings.Contains(s, "flag-model") && strings.Contains(s, "https://env.local") && strings.Contains(s, `"source":"cli"`), s)
	s = run([]string{"AGY_PROVIDER=openai", "OPENAI_API_KEY=" + key}, "status", "--provider", "anthropic")
	check(t, strings.Contains(s, `"provider":"anthropic"`) && strings.Contains(s, `"model":"user"`), s)
	run(nil, "logout")
	check(t, strings.Contains(run(nil, "status"), `"source":"global"`), "global fallback")
	run(nil, "logout", "--global")
	check(t, strings.Contains(run(nil, "status"), `"api_key_configured":false`), "logout")
	s = authCLI(t, dir, home, "/login --provider openai --model repl\n"+key+"\n/config\n/exit\n", nil)
	check(t, !strings.Contains(s, key) && strings.Count(s, `"model":"repl"`) == 2, "REPL login")
}

func TestCustomKeySessionRedaction(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	key := `odd.$/<&>\"end`
	security.RegisterSecret(key)
	check(t, security.Redact("value "+key) == "value <redacted>", "dynamic redaction")
	var stream strings.Builder
	send, flush := security.StreamMask(func(s string) { stream.WriteString(s) })
	send("before " + key[:4])
	send(key[4:8])
	send(key[8:] + " after")
	flush()
	check(t, stream.String() == "before <redacted> after", "split secret leaked")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key || r.URL.Path != "/custom/chat/completions" {
			t.Error("missing auth")
		}
		b, _ := json.Marshal("completed " + key)
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%s}}]}`, b)
	}))
	defer srv.Close()
	authCLI(t, dir, home, "", nil, "auth", "login", "--api-key", key, "--base-url", srv.URL+"/custom/chat/completions", "--model", "unit")
	out := authCLI(t, dir, home, "", nil, "-p", "test "+key, "--log-file", "run.log", "--output-format", "stream-json")
	check(t, !strings.Contains(out, "odd.$") && strings.Contains(out, "completed"), "output leak")
	paths, _ := filepath.Glob(filepath.Join(stateAt(t, dir, home), "conversations", "*", "*.jsonl"))
	check(t, len(paths) == 3, "missing transcripts")
	for _, p := range append(paths, filepath.Join(dir, "run.log")) {
		b, err := os.ReadFile(p)
		must(t, err)
		check(t, !strings.Contains(string(b), "odd.$"), "secret found in "+filepath.Base(p))
	}
}
