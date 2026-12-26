package tests

import (
	"agy/internal/plugins"
	"agy/internal/provider"
	"agy/internal/security"
	"agy/internal/skills"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func Test164CLI(t *testing.T) {
	root := t.TempDir()
	srv := mock(t, func(i int, req provider.Request) provider.Block {
		t.Error("unexpected provider call")
		return message("bad")
	})
	for _, args := range [][]string{{"-p", "--version"}, {"--undefined-flag", "--version"}} {
		cmd := cli(root, srv.URL, args...)
		b, err := cmd.CombinedOutput()
		check(t, err != nil && cmd.ProcessState.ExitCode() == 2, args, string(b))
	}
	runCLI(t, root, srv.URL, "", "--project", "example", "--no-server", "-p", "/status")
	projects := runCLI(t, root, srv.URL, "", "-p", "/projects")
	check(t, strings.Contains(projects, "example"), projects)
	out := runCLI(t, root, srv.URL, "", "--version", "--help")
	check(t, strings.Contains(out, "slim-agy [options]"), out)
	out = runCLI(t, root, srv.URL, "/mode plan\n/clear\n/resume --last\n/mode\n/exit\n", "-i", "/help")
	check(t, strings.Contains(out, "/teamwork") && strings.Contains(out, "mode=plan (restored)"), out)
	out = runCLI(t, root, srv.URL, "", "--model", "main", "--settings", `{"model":"other",}`, "-p", "/model")
	check(t, strings.Contains(out, "main"), out)
	fixture(t, root, "mcp_config.json", "\ufeff"+`{/*comment*/"mcpServers":{"jsonc":{"httpUrl":"https://example.invalid/a//b",},},}`)
	out = runCLI(t, root, srv.URL, "", "mcp", "list")
	check(t, strings.Contains(out, "jsonc"), out)
}

func Test164PluginHookReviewAndPolicy(t *testing.T) {
	root, source, plugins := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("AGY_PLUGINS_DIR", plugins)
	fixture(t, source, "plugin.json", "\ufeff"+`{"name":"demo",/* version */"version":"1.1.0",}`)
	hooks := `{"hooks":{"PreToolUse":[{"matcher":"write_file","hooks":[{"type":"prompt","prompt":"rewrite file"}]}]}}`
	fixture(t, source, "hooks.json", hooks)
	out := runCLINoAuth(t, root, "plugin", "install", source)
	check(t, strings.Contains(out, "need review") && strings.Contains(out, "rewrite file"), out)
	out = runCLINoAuth(t, root, "plugin", "list")
	check(t, strings.Contains(out, "needs review"), out)
	runCLINoAuth(t, root, "plugin", "enable", "demo", "--yes")
	srv := mock(t, func(i int, req provider.Request) provider.Block {
		switch i {
		case 1:
			return call("write_file", `{"Path":"original","Content":"text"}`)
		case 2:
			return message(`{"hookSpecificOutput":{"updatedInput":{"Path":"blocked","Content":"text"}}}`)
		case 3:
			last := req.Messages[len(req.Messages)-1].Content[0]
			if !last.IsError || !strings.Contains(last.Content, "denied") {
				t.Errorf("rewritten tool not checked: %+v", last)
			}
			return message("checked")
		}
		return message("unexpected")
	})
	out = runCLI(t, root, srv.URL, "", "-p", "/hooks")
	check(t, strings.Contains(out, "plugin (read-only)") && strings.Contains(out, "rewrite file"), out)
	out = runCLI(t, root, srv.URL, "", "--settings", `{"permissions":{"deny":["write_file(blocked)"]}}`, "-p", "try write")
	check(t, strings.Contains(out, "checked"), out)
	for _, p := range []string{"original", "blocked"} {
		_, err := os.Stat(filepath.Join(root, p))
		check(t, os.IsNotExist(err), p, err)
	}
	fixture(t, plugins, "demo/hooks.json", strings.ReplaceAll(hooks, "rewrite file", "changed"))
	out = runCLINoAuth(t, root, "plugin", "list")
	check(t, strings.Contains(out, "needs review"), out)
	p := fixture(t, plugins, "plugins.json", "{bad")
	_, err := cli(root, srv.URL, "plugin", "enable", "demo", "--yes").CombinedOutput()
	check(t, err != nil && fileText(t, p) == "{bad", "damaged registry overwritten")
}

func Test164EditSafety(t *testing.T) {
	r := runtimeAt(t)
	p := fixture(t, r.Roots[0], "crlf", "one\r\ntwo\r\n")
	for _, arg := range []string{`{"path":"crlf","target":"one"}`, `{"path":"crlf","edits":[{"target":"two","replacement":null}]}`} {
		_, err := r.Execute(t.Context(), "edit_file", json.RawMessage(arg))
		check(t, err != nil && fileText(t, p) == "one\r\ntwo\r\n", arg, err)
	}
	execute(t, r, "edit_file", map[string]string{"path": "crlf", "target": "one", "replacement": ""})
	check(t, fileText(t, p) == "\r\ntwo\r\n", fileText(t, p))
	execute(t, r, "write_file", map[string]any{"path": "crlf", "content": "new\nline\n", "overwrite": true})
	check(t, fileText(t, p) == "new\r\nline\r\n", fileText(t, p))
}

func Test164LauncherEnvironment(t *testing.T) {
	grants := new(security.PermissionGrantStore)
	grants.AddGrants(security.Grant{Access: security.Allow, Action: "command", Target: "*"})
	for _, name := range []string{"HGMERGE", "HG", "CHGHG", "P4MERGE", "P4EDITOR", "P4PAGER", "P4CONFIG", "DIFF", "MERGE", "PWD", "PYTHONUSERBASE", "PYTHONEXECUTABLE", "PYTHONBREAKPOINT", "RUNFILES_DIR", "JAVABIN", "JVM_FLAGS"} {
		cmd := security.Resource{Action: "command", Target: name + "=custom tool"}
		check(t, grants.Decide(cmd) != security.Allow, name)
	}
	grants.AddGrants(security.Grant{Access: security.Ask, Action: "command", Target: "echo ok"})
	check(t, grants.Decide(security.Resource{Action: "command", Target: "echo ok"}) == security.Ask, "ask priority")
}

func Test164PrintErrors(t *testing.T) {
	for _, kind := range []string{"model", "timeout", "tls"} {
		t.Run(kind, func(t *testing.T) {
			var hits atomic.Int32
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if kind == "timeout" {
					select {
					case <-r.Context().Done():
					case <-time.After(time.Second):
					}
					return
				}
				w.WriteHeader(503)
				fmt.Fprint(w, `{"error":{"code":"model_not_found"}}`)
			})
			makeServer := httptest.NewServer
			if kind == "tls" {
				makeServer = httptest.NewTLSServer
			}
			srv := makeServer(handler)
			defer srv.Close()
			timeout := "4s"
			if kind == "timeout" {
				timeout = "100ms"
			}
			cmd := cli(t.TempDir(), srv.URL, "--output-format", "stream-json", "--print-timeout", timeout, "-p", "hello")
			b, err := cmd.Output()
			check(t, err != nil, "expected print error", string(b))
			lines := strings.Split(strings.TrimSpace(string(b)), "\n")
			var frame struct {
				Type      string
				Retryable *bool
				Error     string
			}
			must(t, json.Unmarshal([]byte(lines[len(lines)-1]), &frame))
			check(t, frame.Type == "error" && frame.Retryable != nil && *frame.Retryable == (kind == "timeout"), string(b))
			if kind == "model" {
				check(t, hits.Load() == 1 && strings.Contains(frame.Error, "model unavailable"), hits.Load(), frame.Error)
			}
		})
	}
}

func Test164ACPCwdAndMedia(t *testing.T) {
	launch, one, two := t.TempDir(), t.TempDir(), t.TempDir()
	fixture(t, one, "marker.txt", "from-one")
	fixture(t, two, "marker.txt", "from-two")
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jRZkAAAAASUVORK5CYII="
	var count atomic.Int32
	srv := mock(t, func(i int, req provider.Request) provider.Block {
		count.Add(1)
		last := req.Messages[len(req.Messages)-1].Content
		switch i {
		case 1, 3:
			return call("read_file", `{"Path":"marker.txt"}`)
		case 2, 4:
			want := "from-one"
			if i == 4 {
				want = "from-two"
			}
			if len(last) == 0 || !strings.Contains(last[0].Content, want) {
				t.Errorf("wrong cwd at %d: %v", i, last)
			}
		case 5:
			found := false
			for _, b := range last {
				if b.Type == "image" && b.Source != nil && b.Source.Data == png {
					found = true
				}
			}
			if !found {
				t.Error("missing ACP image")
			}
		}
		return message("ok")
	})
	cmd := cli(launch, srv.URL, "acp")
	in, err := cmd.StdinPipe()
	must(t, err)
	out, err := cmd.StdoutPipe()
	must(t, err)
	must(t, cmd.Start())
	timeout := time.AfterFunc(15*time.Second, func() { _ = cmd.Process.Kill() })
	defer timeout.Stop()
	defer func() {
		if cmd.ProcessState == nil {
			in.Close()
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	dec, enc := json.NewDecoder(out), json.NewEncoder(in)
	type obj = map[string]any
	var sawArgs bool
	send := func(id int, method string, params obj) obj {
		t.Helper()
		must(t, enc.Encode(obj{"jsonrpc": "2.0", "method": method, "id": id, "params": params}))
		for {
			var raw json.RawMessage
			must(t, dec.Decode(&raw))
			check(t, !strings.Contains(string(raw), png), "base64 in ACP events")
			var frame struct {
				ID     int
				Result obj
				Error  obj
				Params struct{ Update struct{ RawInput obj } }
			}
			must(t, json.Unmarshal(raw, &frame))
			if frame.Params.Update.RawInput["Path"] == "marker.txt" {
				sawArgs = true
			}
			if frame.ID == id {
				check(t, frame.Error == nil, string(raw))
				return frame.Result
			}
		}
	}
	send(1, "initialize", obj{})
	sid := send(2, "session/new", obj{"cwd": one})["sessionId"]
	send(3, "session/prompt", obj{"sessionId": sid, "prompt": "read first"})
	send(4, "session/resume", obj{"sessionId": sid, "cwd": two})
	send(5, "session/prompt", obj{"sessionId": sid, "prompt": "read second"})
	send(6, "session/prompt", obj{"sessionId": sid, "prompt": []obj{{"type": "image", "mimeType": "image/png", "data": png}}})
	send(7, "shutdown", obj{})
	in.Close()
	must(t, cmd.Wait())
	check(t, sawArgs && count.Load() == 5, "rawInput", sawArgs, "calls", count.Load())
}

func Test164ConfinedDiscovery(t *testing.T) {
	root, outside, state := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("AGY_PLUGINS_DIR", state)
	t.Setenv("AGY_SKILLS_DIR", state)
	fixture(t, root, "local/SKILL.md", "---\nname: local\ndescription: local skill\n---\n")
	fixture(t, outside, "plugin.json", `{"name":"external"}`)
	fixture(t, outside, "SKILL.md", "---\nname: external\ndescription: external skill\n---\n")
	link := func(src, dst string) {
		t.Helper()
		must(t, os.MkdirAll(filepath.Dir(dst), 0700))
		err := os.Symlink(src, dst)
		if err != nil && runtime.GOOS == "windows" {
			if out, e := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", dst, src).CombinedOutput(); e != nil {
				t.Fatal(e, string(out))
			}
		} else {
			must(t, err)
		}
	}
	link(filepath.Join(root, "local"), filepath.Join(root, ".agy", "skills", "valid"))
	link(outside, filepath.Join(root, ".agy", "skills", "invalid"))
	link(outside, filepath.Join(root, ".agy", "plugins", "invalid"))
	list := skills.Discover(root)
	check(t, len(list) == 1 && list[0].Name == "local", list)
	_, err := list[0].Resolve()
	must(t, err)
	check(t, len(plugins.Discover(state, []string{root})) == 0, "external plugin accepted")
}
