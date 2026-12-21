package tests

import (
	"agy/internal/provider"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLocalProjectFlagsAndPromptOrder(t *testing.T) {
	root := t.TempDir()
	var seen atomic.Int32
	srv := mock(t, func(i int, req provider.Request) provider.Block {
		seen.Add(1)
		if i == 2 && (req.Model != "custom" || len(req.Messages) < 3) {
			t.Error("prompt sent before restore", req.Model, len(req.Messages))
		}
		return message("done")
	})
	for _, args := range [][]string{{"--new-project", "--project", "oops"}, {"--continue", "-i", "missing"}, {"--settings", "null", "-i", "bad"}} {
		if b, err := cli(root, srv.URL, args...).CombinedOutput(); err == nil {
			t.Fatalf("accepted %q %s", args, b)
		}
	}
	if seen.Load() != 0 {
		t.Fatal("sent premature prompt")
	}
	first := runCLI(t, root, srv.URL, "", "--new-project", "--log-file", "~/first.log", "--model", "custom", "-p", "one")
	_, tail, found := strings.Cut(first, "Created local project ")
	check(t, found, first)
	key := strings.Fields(tail)[0]
	for _, args := range [][]string{{"--project", "different", "--continue", "-p", "/model"}, {"--continue", "-p", "/model"}} {
		if b, err := cli(root, srv.URL, args...).CombinedOutput(); err == nil || !strings.Contains(string(b), "no saved conversation") {
			t.Fatal("scope leaked", args, string(b))
		}
	}
	next := runCLI(t, root, srv.URL, "/exit\n", "--project", key, "-cli_log_file", "~/next.log", "--continue", "--prompt-interactive", "two")
	check(t, seen.Load() == 2 && strings.Contains(next, "done"), next)
	for _, name := range []string{"first.log", "next.log"} {
		_, err := os.Stat(filepath.Join(testHome(root), name))
		must(t, err)
	}
	reply := runCLI(t, root, srv.URL, "!echo sandbox-marker\nn blocked\n/exit\n", "--sandbox", "--dangerously-skip-permissions")
	check(t, strings.Contains(reply, "approval declined: blocked"), reply)
	if files, err := os.ReadDir(root); err != nil || len(files) != 0 {
		t.Fatal("polluted root", files, err)
	}
}
func TestHomeAndHeadlessOutput(t *testing.T) {
	root := t.TempDir()
	home := testHome(root)
	fixture(t, home, "docs/info", "from-home")
	fixture(t, root, "~backup", "literal")
	fixture(t, root, "file", "primary")
	fixture(t, home, "docs/file", "extra")
	out := runCLI(t, root, "http://127.0.0.1:1", "/add-dir ~/docs\n/open file\n/open ~backup\n/open ~\\docs\\info\n/exit\n", "--add-dir", "~/docs")
	for _, v := range []string{"from-home", "literal", "primary"} {
		check(t, strings.Contains(out, v), out)
	}
	for _, args := range [][]string{{"models"}, {"usage"}, {"-p", "/usage"}, {"-p", "/model"}} {
		out = runCLI(t, root, "http://127.0.0.1:1", "", append([]string{"--model", "mo\x1b[31md\u202ee\u200bl\x1b]2;evil\x07\x01"}, args...)...)
		if strings.ContainsAny(out, "\x01\x1b\x07\u202e\u200b") || strings.Contains(out, "evil") || strings.Contains(strings.Join(args, " "), "model") && !strings.Contains(out, "model") {
			t.Fatalf("%q: %q", args, out)
		}
	}
}
func TestPluginImportHeadersAndGlobPath(t *testing.T) {
	root, src := t.TempDir(), t.TempDir()
	t.Setenv("AGY_PLUGINS_DIR", "")
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Custom") != "header-ok" || r.Header.Get("Authorization") != "Bearer hidden-123" {
			t.Error("missing custom headers")
		}
		requests.Add(1)
		var body struct {
			ID     json.RawMessage
			Method string
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if body.Method == "notifications/initialized" {
			w.WriteHeader(202)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-03-26","capabilities":{"tools":{}},"tools":[{"name":"demo-tool"}]}}`, body.ID)
	}))
	defer srv.Close()
	sub := "dir[abc]"
	if runtime.GOOS != "windows" {
		sub += "?*"
	}
	dir := filepath.Join(src, sub)
	fixture(t, dir, "gemini-extension.json", fmt.Sprintf(`{"name":"demo","version":"1.0.0","mcpServers":{"demo":{"httpUrl":%q,"headers":{"X-Custom":"header-ok","Authorization":"Bearer hidden-123"}}}}`, srv.URL))
	out := runCLI(t, root, srv.URL, "", "plugin", "validate", dir)
	check(t, strings.HasPrefix(out, "VALID "), out)
	out = runCLI(t, root, srv.URL, "", "plugin", "import", "gemini", src)
	check(t, strings.Contains(out, "Imported 1"), out)
	path := filepath.Join(stateAt(t, root, testHome(root)), "plugins", "demo", "mcp_config.json")
	st, err := os.Stat(path)
	must(t, err)
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0600 {
		t.Fatal(st.Mode())
	}
	check(t, strings.Contains(fileText(t, path), "header-ok"), path)
	out = runCLI(t, root, srv.URL, "/mcp tools demo\ny\n/exit\n")
	check(t, requests.Load() == 3 && strings.Contains(out, "demo-tool") && !strings.Contains(out, "hidden-123"), out, requests.Load())
}
func TestTurnSwitchCancelsInFlight(t *testing.T) {
	for _, tc := range []struct{ prompt, cmd, want string }{{"question", "/new", "New session"}, {"/btw question", "/logout", "Signed out"}} {
		t.Run(tc.cmd[1:], func(t *testing.T) {
			started, stopped := make(chan struct{}, 1), make(chan struct{}, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				select {
				case started <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
					stopped <- struct{}{}
				case <-time.After(7 * time.Second):
				}
			}))
			defer srv.Close()
			cmd := cli(t.TempDir(), srv.URL)
			in, err := cmd.StdinPipe()
			must(t, err)
			var out bytes.Buffer
			cmd.Stdout = &out
			cmd.Stderr = &out
			must(t, cmd.Start())
			defer cmd.Process.Kill()
			fmt.Fprintln(in, tc.prompt)
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("no model request")
			}
			fmt.Fprintln(in, tc.cmd+"\n/exit")
			in.Close()
			wait := make(chan error, 1)
			go func() { wait <- cmd.Wait() }()
			select {
			case err := <-wait:
				if err != nil || !strings.Contains(out.String(), tc.want) {
					t.Fatal(err, out.String())
				}
			case <-time.After(4 * time.Second):
				t.Fatal("turn did not stop")
			}
			select {
			case <-stopped:
			case <-time.After(time.Second):
				t.Fatal("HTTP request leaked")
			}
		})
	}
}

func TestAlwaysCommandIsExactAcrossRuns(t *testing.T) {
	root := t.TempDir()
	srv := mock(t, func(i int, r provider.Request) provider.Block {
		switch i {
		case 1, 3:
			return call("run_command", `{"CommandLine":"echo exact","Sync":true}`)
		case 5:
			return call("run_command", `{"CommandLine":"echo exact extra","Sync":true}`)
		default:
			reply := r.Messages[len(r.Messages)-1].Content[0]
			if reply.IsError != (i == 6) {
				t.Errorf("unexpected command decision %d: %s", i, reply.Content)
			}
			return message("complete")
		}
	})
	first := runCLI(t, root, srv.URL, "try\na\n/exit\n")
	check(t, strings.Contains(first, "always allow exact"), first)
	second := runCLI(t, root, srv.URL, "try again\n/exit\n")
	check(t, !strings.Contains(second, "always allow exact") && strings.Contains(second, "complete"), second)
	third := runCLI(t, root, srv.URL, "different\nn\n/exit\n")
	check(t, strings.Contains(third, "always allow exact"), third)
}
