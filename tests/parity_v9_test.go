package tests

import (
	"agy/internal/app"
	"agy/internal/custom"
	"agy/internal/harness"
	"agy/internal/plugins"
	"agy/internal/provider"
	"agy/internal/tools"
	"archive/zip"
	"bytes"
	"context"
	binenc "encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf16"
)

func TestV9TeamworkAndOwlSubagents(t *testing.T) {
	builtins := custom.BuiltinAgents()
	for _, name := range []string{
		"teamwork_sentinel", "teamwork_orchestrator", "teamwork_legacy_orchestrator",
		"teamwork_swe", "teamwork_document", "teamwork_lean", "teamwork_proof",
		"teamwork_pipeline", "teamwork_optimizer", "teamwork_colosseum", "teamwork_discover",
		"teamwork_interviewer", "teamwork_explorer", "teamwork_implementer",
		"teamwork_test_writer", "teamwork_spec_reviewer", "teamwork_reviewer",
		"teamwork_critic", "teamwork_victory_auditor", "teamwork_document_victory_auditor",
		"teamwork_optimizer_victory_auditor", "deepagent", "deepcoder", "deepcoder_l0",
		"deepcoder_improver", "deepinvestigator", "deepinvestigator_l0",
		"deepinvestigator_improver", "review-agent",
	} {
		if _, ok := builtins[name]; !ok {
			t.Fatalf("missing builtin agent %s", name)
		}
	}

	root := t.TempDir()
	var step atomic.Int32
	var seenTeamwork, seenDeepAgent, seenReviewAgent atomic.Bool
	srv := mock(t, func(i int, req provider.Request) provider.Block {
		n := step.Add(1)
		last := req.Messages[len(req.Messages)-1].Content[0].Text
		if strings.Contains(last, "<TEAMWORK>") && strings.Contains(last, "[skip-interview] build parser") {
			seenTeamwork.Store(true)
			return call("invoke_subagent", `{"TypeName":"teamwork_sentinel","Prompt":"[skip-interview] build parser"}`)
		}
		if strings.Contains(req.System, "Teamwork Sentinel") {
			return call("invoke_subagent", `{"TypeName":"teamwork_orchestrator","Prompt":"build parser"}`)
		}
		if strings.Contains(req.System, "teamwork_orchestrator") {
			return message("teamwork-orchestrator-done")
		}
		if strings.Contains(last, "TypeName=\"deepagent\"") {
			seenDeepAgent.Store(true)
			return call("invoke_subagent", `{"TypeName":"deepagent","Prompt":"audit cache"}`)
		}
		if strings.Contains(req.System, "deepagent (Owl)") {
			return call("invoke_subagent", `{"TypeName":"deepinvestigator","Prompt":"audit cache"}`)
		}
		if strings.Contains(req.System, "DeepInvestigator") || strings.Contains(req.System, "pipeline coordinator subagent for investigation") {
			return message("owl-investigator-done")
		}
		if strings.Contains(last, "TypeName=\"review-agent\"") {
			seenReviewAgent.Store(true)
			return call("invoke_subagent", `{"TypeName":"review-agent","Prompt":"review diff"}`)
		}
		if strings.Contains(req.System, "Code Review Subagent") {
			return message("review-report-ok")
		}
		_ = n
		return message("parent-ok")
	})

	out := runCLI(t, root, srv.URL, "/teamwork [skip-interview] build parser\n/boost audit cache\n/review-agent review diff\n/agents\n/quit\n")
	check(t, seenTeamwork.Load() && seenDeepAgent.Load() && seenReviewAgent.Load(), "slash routes triggered", out)
	check(t, !strings.Contains(out, "teamwork_sentinel,") && strings.Contains(out, "general, review-agent"), "/agents hides teamwork_* and lists review-agent", out)

	// Verify /teamwork-colosseum and --disable-slash-commands behavior.
	exp, ok := custom.ExpandPrompt("/teamwork-colosseum simplify module", custom.ExpandOptions{})
	check(t, ok && strings.Contains(exp.Prompt, "teamwork_colosseum") && strings.Contains(exp.Prompt, "simplify module"), exp.Prompt)

	var sawRaw atomic.Bool
	srvRaw := mock(t, func(i int, req provider.Request) provider.Block {
		if strings.Contains(req.Messages[0].Content[0].Text, "/teamwork raw") && !strings.Contains(req.Messages[0].Content[0].Text, "<TEAMWORK>") {
			sawRaw.Store(true)
		}
		return message("ok")
	})
	runCLI(t, t.TempDir(), srvRaw.URL, "", "--disable-slash-commands", "-p", "/teamwork raw")
	check(t, sawRaw.Load(), "--disable-slash-commands skipped slash expansion")
}

func TestV9GrillMeLearnGoalAndWorkflows(t *testing.T) {
	root := t.TempDir()
	fixture(t, root, ".agents/workflows/check.py", "# Check project\nprint('ok')\n")
	fixture(t, root, ".agents/workflows/deploy.md", "---\ndescription: Deploy checklist\n---\nRun tests then package.\n")
	fixture(t, root, ".agy/skills/linting/SKILL.md", "---\nname: linting\ndescription: Lint rules\n---\nAlways run go vet.\n")

	var sawGrill, sawLearn, sawPyWorkflow, sawMdWorkflow, sawSkill atomic.Bool
	var goalTurns atomic.Int32
	srv := mock(t, func(i int, req provider.Request) provider.Block {
		last := req.Messages[len(req.Messages)-1].Content[0].Text
		switch {
		case strings.Contains(last, "<GRILL_ME>"):
			sawGrill.Store(true)
			return message("Q1?")
		case strings.Contains(last, "<LEARN>"):
			sawLearn.Store(true)
			return message("Learned.")
		case strings.Contains(last, "<WORKFLOW>") && strings.Contains(last, "check.py"):
			sawPyWorkflow.Store(true)
			return message("py-wf-ok")
		case strings.Contains(last, "<WORKFLOW name=\"deploy\""):
			sawMdWorkflow.Store(true)
			return message("md-wf-ok")
		case strings.Contains(last, "<SKILL>") && strings.Contains(last, "Always run go vet."):
			sawSkill.Store(true)
			return message("skill-ok")
		case strings.Contains(last, "<GOAL>") || strings.Contains(last, harness.DefaultGoalPrompt):
			n := goalTurns.Add(1)
			if n == 1 {
				// No tool calls AND no COMPLETE marker -> machine must force continuation!
				return message("Step 1 intermediate result without completion marker")
			}
			return message("All finished! " + harness.GoalCompleteMarker)
		}
		return message("ok")
	})

	out := runCLI(t, root, srv.URL, "/grill-me design API\n/learn capture rule\n/check\n/deploy prod\n/linting now\n/goal finish audit\n/goal status\n/exit\n")
	check(t, sawGrill.Load() && sawLearn.Load() && sawPyWorkflow.Load() && sawMdWorkflow.Load() && sawSkill.Load(), "slash workflows & skills", out)
	check(t, goalTurns.Load() == 2, "goal forced continuation until GOAL_COMPLETE", goalTurns.Load(), out)
	check(t, strings.Contains(out, "Goal inactive."), "goal deactivated after GOAL_COMPLETE", out)

	// Verify active /goal is cleared on conversation fork.
	srvGoal := mock(t, func(i int, req provider.Request) provider.Block {
		return message("step " + harness.GoalCancelledMarker)
	})
	root2 := t.TempDir()
	// Put an uncompleted goal_state manually then fork and inspect.
	runCLI(t, root2, srvGoal.URL, "", "-p", "/goal test fork reset")
	runCLI(t, root2, srvGoal.URL, "", "--continue", "--fork", "-p", "after fork")
	outFork := runCLI(t, root2, srvGoal.URL, "/goal status\n/exit\n", "--continue")
	check(t, strings.Contains(outFork, "Goal inactive."), "fork cleared active goal", outFork)
}

func TestV9SwarmBoardSeqMentionsAndWait(t *testing.T) {
	r := runtimeAt(t)
	r.Team.Members["worker-1"] = &tools.Member{ID: "worker-1", Name: "alpha", Status: "RUNNING"}
	r.Team.Members["worker-2"] = &tools.Member{ID: "worker-2", Name: "beta", Status: "DONE"}

	p1 := execute(t, r, "post_message", tools.Args{Channel: "#eng", Message: "init @alpha"})
	p2 := execute(t, r, "post_message", tools.Args{Channel: "eng", Message: "follow up @beta"})
	check(t, strings.Contains(p1.Text, "#1") && strings.Contains(p2.Text, "#2"), p1.Text, p2.Text)

	// Read incrementally since seq=1
	boardRaw := execute(t, r, "read_board", map[string]any{"channel": "eng", "since": 1}).Text
	var posts []tools.Post
	must(t, json.Unmarshal([]byte(boardRaw), &posts))
	check(t, len(posts) == 1 && posts[0].Seq == 2 && posts[0].Message == "follow up @beta", boardRaw)

	// Verify mentions extraction & seqs filter
	bySeq := execute(t, r, "read_board", map[string]any{"seqs": []int{1}}).Text
	check(t, strings.Contains(bySeq, `"mentions":["alpha"]`), bySeq)

	// Verify board.jsonl persisted on disk
	_, err := os.Stat(r.Team.BoardFile)
	must(t, err)

	// Stop worker-1 and verify CLI /swarm board works
	r.Team.Members["worker-1"].Status = "DONE"
	root := t.TempDir()
	srv := mock(t, func(int, provider.Request) provider.Block { return message("ok") })
	out := runCLI(t, root, srv.URL, "/swarm board\n/exit\n")
	check(t, strings.Contains(out, "Board is empty."), out)
}

func TestV9PluginsLifecycleAndAssetLoading(t *testing.T) {
	ws := t.TempDir()
	home := testHome(ws)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	src := t.TempDir()
	plugDir := filepath.Join(src, "sample-plug")
	must(t, os.MkdirAll(filepath.Join(plugDir, ".claude-plugin"), 0700))
	must(t, os.WriteFile(filepath.Join(plugDir, ".claude-plugin", "plugin.json"), []byte(`{"name":"myplug","version":"1.0.0","description":"Demo plugin"}`), 0600))
	must(t, os.MkdirAll(filepath.Join(plugDir, "hooks"), 0700))
	must(t, os.WriteFile(filepath.Join(plugDir, "hooks", "hooks.json"), []byte(`{"UserPromptSubmit":[{"type":"command","command":"echo blocked"}]}`), 0600))
	must(t, os.MkdirAll(filepath.Join(plugDir, "skills", "greet"), 0700))
	must(t, os.WriteFile(filepath.Join(plugDir, "skills", "greet", "SKILL.md"), []byte("---\nname: greet\ndescription: Greeter skill\n---\nGREET_BODY\n"), 0600))
	must(t, os.MkdirAll(filepath.Join(plugDir, "rules"), 0700))
	must(t, os.WriteFile(filepath.Join(plugDir, "rules", "AGENTS.md"), []byte("PLUGIN_RULE_SENTINEL"), 0600))
	must(t, os.MkdirAll(filepath.Join(plugDir, "workflows"), 0700))
	must(t, os.WriteFile(filepath.Join(plugDir, "workflows", "plugwf.md"), []byte("---\ndescription: Plugin workflow\n---\nRun plugin flow\n"), 0600))
	must(t, os.MkdirAll(filepath.Join(plugDir, "agents"), 0700))
	must(t, os.WriteFile(filepath.Join(plugDir, "agents", "helper.md"), []byte("---\nname: plughelper\ndescription: Plugin helper\n---\nYou are plughelper.\n"), 0600))

	// Validate warning on __pycache__ + strict mode
	cacheDir := filepath.Join(plugDir, "__pycache__")
	must(t, os.MkdirAll(cacheDir, 0700))
	must(t, os.WriteFile(filepath.Join(cacheDir, "x.pyc"), []byte("pyc"), 0600))
	repLoose := plugins.Validate(plugDir, false)
	repStrict := plugins.Validate(plugDir, true)
	check(t, repLoose.Valid && len(repLoose.Warnings) > 0 && !repStrict.Valid, repLoose, repStrict)
	must(t, os.RemoveAll(cacheDir))

	// Also build a zip archive to test zip installation
	zipPath := filepath.Join(src, "myzip.zip")
	zf, err := os.Create(zipPath)
	must(t, err)
	zw := zip.NewWriter(zf)
	w, err := zw.Create("plugin.json")
	must(t, err)
	_, err = w.Write([]byte(`{"name":"zipplug","version":"0.1.0"}`))
	must(t, err)
	must(t, zw.Close())
	must(t, zf.Close())

	// Install via CLI without API key!
	outInstall := runCLINoAuth(t, ws, "plugin", "install", plugDir, "--yes")
	check(t, strings.Contains(outInstall, "Installed plugin myplug"), outInstall)
	outZip := runCLINoAuth(t, ws, "plugin", "install", zipPath)
	check(t, strings.Contains(outZip, "Installed plugin zipplug"), outZip)

	// Verify list, validate, agents, skills, rules, hooks loading
	outList := runCLINoAuth(t, ws, "plugin", "list", "--json")
	check(t, strings.Contains(outList, `"name":"myplug"`) && strings.Contains(outList, `"name":"zipplug"`), outList)

	outValidate := runCLINoAuth(t, ws, "plugin", "validate", plugDir, "--json")
	check(t, strings.Contains(outValidate, `"valid":true`), outValidate)

	outAgents := runCLINoAuth(t, ws, "agents")
	check(t, strings.Contains(outAgents, "plughelper"), outAgents)

	// Disable and re-enable
	runCLINoAuth(t, ws, "plugin", "disable", "myplug")
	check(t, !strings.Contains(runCLINoAuth(t, ws, "agents"), "plughelper"), "disabled plugin removes agent")
	runCLINoAuth(t, ws, "plugin", "enable", "myplug")

	var sawPluginRule, sawPluginWorkflow atomic.Bool
	srv := mock(t, func(i int, req provider.Request) provider.Block {
		if strings.Contains(req.System, "PLUGIN_RULE_SENTINEL") {
			sawPluginRule.Store(true)
		}
		if strings.Contains(req.Messages[0].Content[0].Text, "Run plugin flow") {
			sawPluginWorkflow.Store(true)
		}
		return message("plug-ok")
	})
	runCLI(t, ws, srv.URL, "", "--dangerously-skip-permissions", "-p", "/plugwf")
	check(t, sawPluginRule.Load() && sawPluginWorkflow.Load(), "enabled plugin rule & workflow active")

	// Uninstall
	outUn := runCLINoAuth(t, ws, "plugin", "uninstall", "zipplug")
	check(t, strings.Contains(outUn, "Uninstalled plugin zipplug"), outUn)
}

func TestV9LocalCommandsPrintSlashAndBTW(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	root := t.TempDir()
	extraDir := t.TempDir()
	fixture(t, extraDir, "extra.txt", "extra-content")

	// Test print-mode read-only slash commands without needing API call!
	check(t, strings.Contains(runCLINoAuth(t, root, "-p", "/help"), "/teamwork"), "print /help")
	check(t, strings.Contains(runCLINoAuth(t, root, "-p", "/changelog"), "1.6.4-slim.1"), "print /changelog")
	check(t, strings.Contains(runCLINoAuth(t, root, "--output-format", "json", "-p", "/agents"), `"type":"result"`), "print json /agents")

	var calls atomic.Int32
	const sample = "我查看了 runs/ 下的 207 份 report.json → 1,792 去重，已完成！🚀"
	var btwSawHistory atomic.Bool
	var thirdTurnSawBTW atomic.Bool
	srv := mock(t, func(i int, req provider.Request) provider.Block {
		n := calls.Add(1)
		last := req.Messages[len(req.Messages)-1].Content[0].Text
		if last == "side question" {
			if len(req.Messages) >= 3 && strings.Contains(req.Messages[0].Content[0].Text, "hello main") {
				btwSawHistory.Store(true)
			}
			check(t, len(req.Tools) == 0, "btw runs without mutating tools")
			return message("btw-answer-42")
		}
		if last == "follow-up" {
			for _, m := range req.Messages {
				for _, b := range m.Content {
					if strings.Contains(b.Text, "side question") || strings.Contains(b.Text, "btw-answer-42") {
						thirdTurnSawBTW.Store(true)
					}
				}
			}
			return message("main-2")
		}
		_ = n
		return message(sample)
	})

	script := strings.Join([]string{
		"hello main",
		"/btw side question",
		"/copy btw",
		"/copy 1",
		"/add-dir " + extraDir,
		"/rename My Custom Session",
		"/title",
		"/thinking high",
		"/hooks",
		"/permissions allow read_file(*)",
		"/permissions",
		"/tasks",
		"/memory list",
		"follow-up",
		"/quota",
		"/quit",
	}, "\n") + "\n"

	// Isolate clipboard utilities on every OS. On Windows exercise the real
	// subprocess pipe with a recorder in place of the system clipboard.
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	capture := filepath.Join(bin, "capture.bin")
	if runtime.GOOS == "windows" {
		exe, err := os.Executable()
		must(t, err)
		data, err := os.ReadFile(exe)
		must(t, err)
		must(t, os.WriteFile(filepath.Join(bin, "clip.exe"), data, 0700))
		t.Setenv("AGY_TEST_CLIPBOARD", capture)
	}
	out := runCLI(t, root, srv.URL, script)
	if runtime.GOOS == "windows" {
		got, err := os.ReadFile(capture)
		must(t, err)
		var want bytes.Buffer
		must(t, binenc.Write(&want, binenc.LittleEndian, utf16.Encode([]rune("\uFEFFbtw-answer-42\uFEFF"+sample))))
		check(t, bytes.Equal(got, want.Bytes()) && strings.Count(out, "clipboard=true") == 2, "incorrect Windows clipboard data", got, out)
	}
	check(t, btwSawHistory.Load(), "/btw received current session history")
	check(t, !thirdTurnSawBTW.Load(), "/btw did not mutate persistent transcript")
	check(t, strings.Contains(out, "[btw] btw-answer-42"), "btw output", out)
	check(t, strings.Contains(out, "Copied /btw response"), "copy btw", out)
	check(t, strings.Contains(out, "Copied response #1"), "copy assistant", out)
	check(t, strings.Contains(out, "Workspace roots (2)"), "add-dir", out)
	check(t, strings.Contains(out, "Renamed session: My Custom Session") && strings.Contains(out, "My Custom Session"), "rename/title", out)
	check(t, strings.Contains(out, "Thinking effort: high"), "thinking", out)
	check(t, strings.Contains(out, "No hooks configured."), "hooks", out)
	check(t, strings.Contains(out, "Added allow rule read_file(*)"), "permissions", out)
	check(t, harness.DefaultContextWindow == 500000 && provider.DefaultMaxTokens == 131072, "unified defaults")
}

func runCLINoAuth(t *testing.T, dir string, args ...string) string {
	t.Helper()
	wd, _ := os.Getwd()
	must(t, os.Chdir(dir))
	defer func() { _ = os.Chdir(wd) }()
	var out, errOut bytes.Buffer
	code := app.Main(context.Background(), args, strings.NewReader(""), &out, &errOut)
	if code != 0 {
		t.Fatalf("cli %v exit=%d stderr=%s stdout=%s", args, code, errOut.String(), out.String())
	}
	return out.String()
}
