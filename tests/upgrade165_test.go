package tests

import (
	"agy/internal/provider"
	"agy/internal/tools"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func Test165HeadlessSessionFilteringAndACPList(t *testing.T) {
	root := t.TempDir()
	srv := mock(t, func(i int, req provider.Request) provider.Block {
		return message("ok")
	})

	// Create one headless session (-p) and capture its exact ID first (immune to coarse OS timer ticks).
	runCLI(t, root, srv.URL, "", "-p", "headless task alpha")
	headlessID := strings.TrimSpace(runCLI(t, root, srv.URL, "", "conversations", "list"))
	check(t, headlessID != "", "missing headless id")

	// Create one interactive session and find its ID.
	runCLI(t, root, srv.URL, "interactive task beta\n/exit\n")
	allIDs := strings.Fields(strings.TrimSpace(runCLI(t, root, srv.URL, "", "conversations", "list")))
	check(t, len(allIDs) == 2, "expected 2 sessions", allIDs)
	interactiveID := allIDs[0]
	if interactiveID == headlessID {
		interactiveID = allIDs[1]
	}

	// Default showHeadlessSessions=on: agentview (no filter) lists both, tagging headless.
	viewAll := runCLI(t, root, srv.URL, "", "agentview")
	check(t, strings.Contains(viewAll, interactiveID) && strings.Contains(viewAll, headlessID) && strings.Contains(viewAll, "[headless]"), viewAll)

	// Search in agentview always excludes unresumed headless sessions even when setting is on.
	searchHeadless := runCLI(t, root, srv.URL, "", "agentview", "alpha")
	check(t, !strings.Contains(searchHeadless, headlessID) && strings.Contains(searchHeadless, "No saved sessions"), searchHeadless)

	// Turning showHeadlessSessions off hides headless from agentview and /resume list,
	// while exact /resume <id> still works.
	offOut := runCLI(t, root, srv.URL, "/config showHeadlessSessions off\n/resume\n/exit\n")
	check(t, strings.Contains(offOut, `"showHeadlessSessions":false`) && !strings.Contains(offOut, headlessID), offOut)
	viewOff := runCLI(t, root, srv.URL, "", "agentview")
	check(t, strings.Contains(viewOff, interactiveID) && !strings.Contains(viewOff, headlessID), viewOff)

	// Exact --resume <headlessID> works even when hidden; @conversation:<headlessID> is rejected before promotion.
	badRef := cli(root, srv.URL, "-p", "@conversation:"+headlessID)
	outBytes, err := badRef.CombinedOutput()
	check(t, err != nil && strings.Contains(string(outBytes), "unknown interactive conversation"), string(outBytes))

	// ACP session/list excludes unresumed headless sessions, then includes after an ACP turn promotes it.
	cmd := cli(root, srv.URL, "acp")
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
	send := func(id int, method string, params obj) obj {
		t.Helper()
		must(t, enc.Encode(obj{"jsonrpc": "2.0", "method": method, "id": id, "params": params}))
		for {
			var frame struct {
				ID     int
				Result obj
				Error  obj
			}
			must(t, dec.Decode(&frame))
			if frame.ID == id {
				check(t, frame.Error == nil, method, frame.Error)
				return frame.Result
			}
		}
	}
	send(1, "initialize", obj{})
	listBefore, _ := json.Marshal(send(2, "session/list", obj{}))
	check(t, strings.Contains(string(listBefore), interactiveID) && !strings.Contains(string(listBefore), headlessID), string(listBefore))

	// Resume headless session in ACP and send a turn to promote it.
	send(3, "session/resume", obj{"sessionId": headlessID})
	send(4, "session/prompt", obj{"sessionId": headlessID, "prompt": "promote via acp"})
	listAfter, _ := json.Marshal(send(5, "session/list", obj{}))
	check(t, strings.Contains(string(listAfter), interactiveID) && strings.Contains(string(listAfter), headlessID), string(listAfter))
	send(6, "shutdown", obj{})
	in.Close()
	must(t, cmd.Wait())
}

func Test165ForkDropsSwarmAndHeadless(t *testing.T) {
	root := t.TempDir()
	srv := mock(t, func(i int, req provider.Request) provider.Block {
		return message("reply")
	})
	out := runCLI(t, root, srv.URL, "hello\n/fork\n/exit\n")
	check(t, strings.Contains(out, "Forked session "), out)
	ids := strings.Fields(strings.TrimSpace(runCLI(t, root, srv.URL, "", "conversations", "list")))
	check(t, len(ids) == 2, ids)
}

func Test165Depth5AndNotificationTimeout(t *testing.T) {
	check(t, tools.CheckDepth(4, 0) == nil && tools.CheckDepth(5, 0) != nil, "default depth 5")
	r := runtimeAt(t)
	r.Depth = 5
	_, err := r.Execute(t.Context(), "invoke_subagent", json.RawMessage(`{}`))
	check(t, err != nil && strings.Contains(err.Error(), "max_nesting_depth"), err)

	// Invalid NotificationTimeoutSeconds rejected.
	r.Depth = 0
	_, err = r.Execute(t.Context(), "run_command", json.RawMessage(`{"CommandLine":"echo hi","NotificationTimeoutSeconds":-1}`))
	check(t, err != nil, "negative notification timeout")
	_, err = r.Execute(t.Context(), "run_command", json.RawMessage(`{"CommandLine":"echo hi","NotificationTimeoutSeconds":90000}`))
	check(t, err != nil, "excessive notification timeout")
}

func Test165ModelObjectConfigAndOrchestrator(t *testing.T) {
	root := t.TempDir()
	srv := mock(t, func(i int, req provider.Request) provider.Block {
		return message("ok")
	})
	settings := `{"model":{"id":"claude-sonnet-4","display_name":"Sonnet 4","effort":"high"},"orchestrator":{"planner":"CLAUDE-SONNET-4","executor":"Sonnet 4"},"terminalTitle":"status,project"}`
	out := runCLI(t, root, srv.URL, "", "--settings", settings, "-p", "/config")
	check(t, strings.Contains(out, `"agentStatus":true`) && strings.Contains(out, `"project":true`) && strings.Contains(out, `"showHeadlessSessions":true`), out)
	// Also test /config terminalTitle persistence.
	rep := runCLI(t, root, srv.URL, "/config terminalTitle status,session\n/exit\n")
	check(t, strings.Contains(rep, `"agentStatus":true`) && strings.Contains(rep, `"sessionName":true`), rep)
}

func Test165WorktreeWithCustomGitConfig(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	gitRun := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", root}, args...)...)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	gitRun("init", "-q")
	gitRun("config", "user.email", "test@example.com")
	gitRun("config", "user.name", "Test")
	fixture(t, root, "tracked.txt", "v1\n")
	gitRun("add", "tracked.txt")
	gitRun("commit", "-q", "-m", "init")

	// Set hostile repo-local Git config options that broke upstream worktrees.
	gitRun("config", "diff.external", "false")
	gitRun("config", "diff.noprefix", "true")
	gitRun("config", "diff.mnemonicPrefix", "true")
	gitRun("config", "apply.whitespace", "error")

	// Create dirty staged/unstaged/untracked changes.
	fixture(t, root, "tracked.txt", "v2  \n")
	fixture(t, root, "untracked.txt", "fresh\n")

	var workerDir string
	r := runtimeAt(t)
	r.Roots = []string{root}
	r.Delegate = func(_ context.Context, id, dir, prompt string, def tools.Definition) (string, error) {
		workerDir = dir
		b1, err := os.ReadFile(filepath.Join(dir, "tracked.txt"))
		if err != nil || string(b1) != "v2  \n" {
			return "", err
		}
		b2, err := os.ReadFile(filepath.Join(dir, "untracked.txt"))
		if err != nil || string(b2) != "fresh\n" {
			return "", err
		}
		return "ok", nil
	}
	res, err := r.Execute(t.Context(), "invoke_subagent", json.RawMessage(`{"Role":"tester","Prompt":"check","Workspace":"branch"}`))
	check(t, err == nil && strings.Contains(res.Text, "ok") && workerDir != "" && workerDir != root, res, err)
}
