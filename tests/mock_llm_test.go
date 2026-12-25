package tests

import (
	"agy/internal/provider"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

var binary, testHomes string

func TestMain(m *testing.M) {
	// A private copy of the test executable stands in for clip.exe. Capture
	// each invocation in order without touching the desktop clipboard.
	if dst := os.Getenv("AGY_TEST_CLIPBOARD"); dst != "" && strings.EqualFold(filepath.Base(os.Args[0]), "clip.exe") {
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			panic(err)
		}
		_, err = io.Copy(f, os.Stdin)
		if f.Close() != nil || err != nil || len(os.Args) != 1 {
			os.Exit(1)
		}
		os.Exit(0)
	}
	dir, err := os.MkdirTemp("", "agy-homes-")
	if err != nil {
		panic(err)
	}
	testHomes = dir
	code := runTests(m)
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
func runTests(m *testing.M) int {
	if override := os.Getenv("AGY_CLONE_BIN"); override != "" {
		// go test starts in tests/. Also accept paths relative to the module.
		if !filepath.IsAbs(override) {
			if _, err := os.Stat(override); os.IsNotExist(err) {
				override = filepath.Join("..", override)
			}
		}
		path, err := filepath.Abs(override)
		if err != nil {
			panic(err)
		}
		if _, err = os.Stat(path); err != nil {
			panic(err)
		}
		binary = path
		return m.Run()
	}
	d, e := os.MkdirTemp("", "agy-test-")
	if e != nil {
		panic(e)
	}
	binary = filepath.Join(d, "agy-clone.exe")
	cmd := exec.Command("go", "build", "-buildvcs=false", "-o", binary, "../cmd/agy-clone")
	if b, e := cmd.CombinedOutput(); e != nil {
		panic(string(b))
	}
	code := m.Run()
	_ = os.RemoveAll(d)
	return code
}
func testHome(root string) string {
	return filepath.Join(testHomes, fmt.Sprintf("%x", sha256.Sum256([]byte(root)))[:12])
}
func stateAt(t *testing.T, root, home string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(root)
	must(t, err)
	if runtime.GOOS == "windows" {
		real = strings.ToLower(real)
	}
	return filepath.Join(home, ".agy-clone", "projects", fmt.Sprintf("%x", sha256.Sum256([]byte(real)))[:32])
}
func mock(t *testing.T, fn func(int, provider.Request) provider.Block) *httptest.Server {
	t.Helper()
	var seq atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/provider/v1/messages" || r.Method != "POST" || r.Header.Get("anthropic-version") == "" || r.Header.Get("x-api-key") != "local-only" {
			t.Error("invalid request envelope")
			w.WriteHeader(400)
			return
		}
		var req provider.Request
		if e := json.NewDecoder(r.Body).Decode(&req); e != nil {
			t.Error(e)
			return
		}
		b := fn(int(seq.Add(1)), req)
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(x any) { raw, _ := json.Marshal(x); fmt.Fprintf(w, "data: %s\n\n", raw); w.(http.Flusher).Flush() }
		send(map[string]any{"type": "message_start", "message": map[string]any{"usage": map[string]int{"input_tokens": 7}}})
		start := b
		start.Text = ""
		start.Input = nil
		send(map[string]any{"type": "content_block_start", "index": 0, "content_block": start})
		delta := "text"
		value := b.Text
		if b.Type == "tool_use" {
			delta = "partial_json"
			value = string(b.Input)
		}
		rr := []rune(value)
		for _, s := range []string{string(rr[:len(rr)/2]), string(rr[len(rr)/2:])} {
			send(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]string{delta: s}})
		}
		send(map[string]any{"type": "content_block_stop", "index": 0})
		send(map[string]any{"type": "message_delta", "delta": map[string]string{"stop_reason": "end_turn"}, "usage": map[string]int{"output_tokens": 3}})
		send(map[string]string{"type": "message_stop"})
	}))
	t.Cleanup(srv.Close)
	return srv
}
func message(s string) provider.Block { return provider.Block{Type: "text", Text: s} }
func call(name, input string) provider.Block {
	return provider.Block{Type: "tool_use", Name: name, Input: json.RawMessage(input), ID: "call-" + name}
}
func cli(root, base string, args ...string) *exec.Cmd {
	cmd := exec.Command(binary, args...)
	cmd.Dir = root
	cmd.Env = []string{}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(kv), "AGY_PROVIDER=") && !strings.HasPrefix(strings.ToUpper(kv), "OPENAI_") && !strings.HasPrefix(strings.ToUpper(kv), "DEEPSEEK_") && !strings.HasPrefix(strings.ToUpper(kv), "ANTHROPIC_") && !strings.HasPrefix(strings.ToUpper(kv), "OTEL_") && !strings.HasPrefix(strings.ToUpper(kv), "ANTIGRAVITY_OTEL_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "AGY_MAX_TOKENS=", "AGY_ADMIN_SETTINGS=", "APPDATA="+testHome(root), "XDG_CONFIG_HOME="+testHome(root), "AGY_PROVIDER=anthropic", "AGY_SKILLS_DIR="+filepath.Join(root, ".test-global-skills"), "USERPROFILE="+testHome(root), "HOME="+testHome(root), "ANTHROPIC_API_KEY=local-only", "ANTHROPIC_BASE_URL="+base+"/provider", "ANTHROPIC_MODEL=mock")
	return cmd
}
func runCLI(t *testing.T, dir, base, stdin string, args ...string) string {
	t.Helper()
	cmd := cli(dir, base, args...)
	cmd.Stdin = strings.NewReader(stdin)
	b, e := cmd.CombinedOutput()
	if e != nil {
		t.Fatalf("cli failed %v %s", e, b)
	}
	return string(b)
}
