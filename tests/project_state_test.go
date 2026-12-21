package tests

import (
	"agy/internal/cascade"
	"agy/internal/provider"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitWorkspaceRemainsClean(t *testing.T) {
	root := t.TempDir()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Log("Git unavailable, checking the entire directory directly")
	}
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(git, args...)
		cmd.Dir = root
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(strings.ToUpper(kv), "GIT_") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		cmd.Env = append(cmd.Env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, b)
		}
		return string(b)
	}
	if git != "" {
		runGit("init", "--quiet")
	}
	clean := func() {
		t.Helper()
		if git != "" {
			if s := runGit("status", "--porcelain"); s != "" {
				t.Fatalf("dirty workspace %q", s)
			}
		}
		files, err := os.ReadDir(root)
		must(t, err)
		for _, f := range files {
			if f.Name() != ".git" {
				t.Fatalf("agent created %q", f.Name())
			}
		}
	}
	srv := mock(t, func(i int, req provider.Request) provider.Block {
		switch i {
		case 1:
			return call("update_steps", `{"steps":[{"title":"project marker","status":"pending"}]}`)
		case 2:
			return call("run_command", `{"CommandLine":"echo log-marker","Sync":false,"WaitMsBeforeAsync":10000}`)
		case 3:
			last := req.Messages[len(req.Messages)-1].Content[0]
			if last.IsError || !strings.Contains(last.Content, "log-marker") {
				t.Errorf("missing task output %s", last.Content)
			}
			return message("first-done")
		case 4:
			return call("update_steps", `{"steps":[{"title":"updated marker","status":"done"}]}`)
		default:
			return message("interactive-done")
		}
	})
	out := runCLI(t, root, srv.URL, "", "--settings", `{"permissions":{"allow":["command(*)"]}}`, "-p", "initial")
	check(t, strings.Contains(out, "first-done"), out)
	clean()
	id := strings.TrimSpace(runCLI(t, root, srv.URL, "", "sessions", "list"))
	check(t, cascade.ValidID(id), id)
	dir := stateAt(t, root, testHome(root))
	logs, err := filepath.Glob(filepath.Join(dir, "outputs", id, "*.txt"))
	must(t, err)
	check(t, len(logs) == 1 && strings.Contains(fileText(t, logs[0]), "log-marker"), logs, out)
	out = runCLI(t, root, srv.URL, "/artifacts task.md\nfinish\n/exit\n", "--continue")
	check(t, strings.Contains(out, "project marker") && strings.Contains(out, "interactive-done"), out)
	clean()
	out = runCLI(t, root, srv.URL, "/artifacts task.md\n/rewind 1\n/artifacts task.md\n/exit\n", "resume", "--last")
	check(t, strings.Contains(out, "updated marker") && strings.Contains(out, "project marker"), out)
	clean()
	other := t.TempDir()
	ids := authCLI(t, other, testHome(root), "", nil, "sessions", "list")
	check(t, !strings.Contains(ids, id), "cross-project session leak", ids)
}

func TestLegacyProjectConfigReadOnly(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	auth := fixture(t, root, ".agy-clone/auth.json", `{"provider":"anthropic","api_key":"local-only","model":"legacy-profile"}`)
	mcp := fixture(t, root, ".agy-clone/mcp.json", `{"legacy":{"url":"https://example.org/mcp"}}`)
	rule := fixture(t, root, ".agy-clone/global/rules/one.md", "legacy-rule")
	fixture(t, root, ".agy-clone/plugins/demo/plugin.json", `{"name":"legacyplugin","version":"1.0"}`)
	before := []string{fileText(t, auth), fileText(t, mcp), fileText(t, rule)}
	run := func(args ...string) string { return authCLI(t, root, home, "", nil, args...) }
	check(t, strings.Contains(run("auth", "status"), "legacy-profile"), "legacy auth missing")
	check(t, strings.Contains(run("plugin", "list"), "legacyplugin"), "legacy plugin missing")
	run("auth", "login", "--api-key", "local-only", "--model", "project-login")
	check(t, strings.Contains(run("auth", "status"), "project-login"), "project auth missing")
	run("mcp", "add", "newserver", "https://example.org/new")
	out := run("mcp", "list")
	check(t, strings.Contains(out, "legacy") && strings.Contains(out, "newserver"), out)
	srv := mock(t, func(_ int, r provider.Request) provider.Block {
		if !strings.Contains(r.System, "legacy-rule") {
			t.Error("legacy rule missing")
		}
		return message("ok")
	})
	run("--base-url", srv.URL+"/provider", "-p", "check")
	for i, file := range []string{auth, mcp, rule} {
		check(t, fileText(t, file) == before[i], file)
	}
	entries, err := os.ReadDir(filepath.Dir(auth))
	must(t, err)
	check(t, len(entries) == 4, entries)
}

func TestStateFallbackWithoutHome(t *testing.T) {
	root, cache := t.TempDir(), t.TempDir()
	srv := mock(t, func(_ int, r provider.Request) provider.Block { return message("fallback-ok") })
	for _, home := range []string{"", root} {
		run := func(args ...string) string {
			return authCLI(t, root, home, "", []string{"XDG_CACHE_HOME=" + cache, "LOCALAPPDATA=" + cache, "ANTHROPIC_API_KEY=local-only", "ANTHROPIC_BASE_URL=" + srv.URL + "/provider"}, args...)
		}
		check(t, strings.Contains(run("-p", "first"), "fallback-ok"), "no first turn")
		check(t, strings.Contains(run("--continue", "-p", "second"), "Resumed"), "no resume")
		entries, err := os.ReadDir(root)
		must(t, err)
		check(t, len(entries) == 0, entries)
	}
}
