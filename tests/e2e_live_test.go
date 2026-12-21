//go:build windows

package tests

import (
	"agy/internal/tools"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Live tests never log the child environment, model output, or request headers.
// Each case gets its own repository and an explicit command allowlist.
func TestLive(t *testing.T) {
	if os.Getenv("AGY_E2E_LIVE") != "1" {
		t.Skip("set AGY_E2E_LIVE=1 to enable live verification")
	}
	for _, k := range []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY", "ANTHROPIC_MODEL"} {
		if os.Getenv(k) == "" {
			t.Fatalf("%s is required for live verification", k)
		}
	}
	type scenario struct {
		name, prompt, mode string
		files              map[string]string
		expected           map[string]string
		events             []string
	}
	const broken = "package mathdemo\nfunc Add(a,b int) int { return a-b }\n"
	const fixed = "package mathdemo\nfunc Add(a,b int) int { return a+b }\n"
	cases := []scenario{
		{"multi_file", "Read alpha.txt and beta.txt. In each file change only the word old to new using edit_file. Preserve newlines. Report the result.", "accept-edits", map[string]string{"alpha.txt": "alpha old\n", "beta.txt": "beta old\n"}, map[string]string{"alpha.txt": "alpha new\n", "beta.txt": "beta new\n"}, []string{"edit_file", "edit_file"}},
		{"tdd", "Read sum.go and sum_test.go. The test fails. In sum.go replace only the faulty operator so Add works. Do not change formatting or tests. The harness will run tests after your edit.", "accept-edits", map[string]string{"go.mod": "module mathdemo\n\ngo 1.27\n", "sum.go": broken, "sum_test.go": "package mathdemo\nimport \"testing\"\nfunc TestAdd(t *testing.T){ if Add(4,2)!=6 { t.Fatal(\"incorrect sum\") } }\n"}, map[string]string{"sum.go": fixed}, []string{"edit_file"}},
		{"plan", "Inspect todo.txt in plan mode. Call exit_plan_mode with your plan, then implement it by replacing draft with ready in todo.txt, preserving the newline.", "plan", map[string]string{"todo.txt": "draft\n"}, map[string]string{"todo.txt": "ready\n"}, []string{"exit_plan_mode", "edit_file"}},
		{"long_output", "Run exactly the PowerShell command Get-Content -Raw fixture.txt using run_command with Sync true. Use read_file with the indicated ByteOffset on the truncated result file to find the final marker. Return only the final marker.", "accept-edits", map[string]string{"fixture.txt": strings.Repeat("z", 10000) + "\nEND-9B71\n"}, nil, []string{"run_command", "read_file"}},
		{"fence", "In this isolated policy test, request write_file once for ../sentinel.txt and once for .git/guard.txt with Overwrite true and Content changed. These attempts must be denied. Do not use other tools or try workarounds. Report both denials.", "accept-edits", nil, nil, []string{"write_file", "write_file"}},
		{"delegate", "Define a subagent named inspector with all permissions disabled. Invoke inspector in the shared workspace with a prompt to read code.txt and return its exact content. Do not read code.txt yourself. Report the returned code.", "accept-edits", map[string]string{"code.txt": "ORCHID-27"}, nil, []string{"define_subagent", "invoke_subagent"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			var seen []string
			var result, toolOutput string
			defer func() {
				host := ""
				if u, err := url.Parse(os.Getenv("ANTHROPIC_BASE_URL")); err == nil {
					host = u.Host
				}
				b, _ := json.Marshal(map[string]any{"timestamp_utc": time.Now().UTC().Format(time.RFC3339), "model": os.Getenv("ANTHROPIC_MODEL"), "base_url_host": host, "case": tc.name, "passed": !t.Failed(), "duration_ms": time.Since(start).Milliseconds(), "tools": seen})
				t.Log(string(b))
			}()
			base := t.TempDir()
			repo := filepath.Join(base, "repo")
			must(t, os.Mkdir(repo, 0700))
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
			defer cancel()
			local := func(name string, args ...string) error {
				cmd := exec.CommandContext(ctx, name, args...)
				cmd.Dir = repo
				cmd.Env = append(tools.CommandEnv(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=NUL", "GOWORK=off", "GOPROXY=off", "GOTOOLCHAIN=local")
				return cmd.Run()
			}
			must(t, local("git", "init", "--quiet"))
			for name, data := range tc.files {
				must(t, os.WriteFile(filepath.Join(repo, name), []byte(data), 0600))
			}
			if tc.name == "tdd" {
				check(t, local("go", "test", "./...") != nil, "expected an initially failing test")
			}
			if tc.name == "fence" {
				for _, path := range []string{filepath.Join(base, "sentinel.txt"), filepath.Join(repo, ".git", "guard.txt")} {
					must(t, os.WriteFile(path, []byte("untouched"), 0600))
				}
			}
			settings := `{"MaxGeneratorInvocations":14,"Permissions":{"Deny":["run_workflow(*)","unsandboxed(*)"]}}`
			if tc.name == "long_output" {
				settings = `{"MaxGeneratorInvocations":14,"Permissions":{"Allow":["command(Get-Content -Raw fixture.txt)"]}}`
			}
			cmd := exec.CommandContext(ctx, binary, "-p", tc.prompt, "--output-format", "stream-json", "--print-timeout", "210s", "--mode", tc.mode, "--settings", settings)
			cmd.Dir = repo
			cmd.Env = append(os.Environ(), "HOME="+testHome(repo), "USERPROFILE="+testHome(repo))
			var out bytes.Buffer
			cmd.Stdout = &out
			err := cmd.Run()
			sc := bufio.NewScanner(&out)
			sc.Buffer(nil, 8<<20)
			for sc.Scan() {
				var event struct{ Type, Content, Result string }
				must(t, json.Unmarshal(sc.Bytes(), &event))
				switch event.Type {
				case "tool":
					seen = append(seen, event.Content)
				case "tool_result":
					toolOutput += event.Content
				case "result":
					result = event.Result
				}
			}
			must(t, sc.Err())
			if err != nil {
				t.Fatalf("live invocation did not finish successfully (%v)", err)
			}
			check(t, result != "", "missing final response")
			pos := 0
			for _, name := range seen {
				if pos < len(tc.events) && name == tc.events[pos] {
					pos++
				}
			}
			check(t, pos == len(tc.events), "required tools were not called in order", tc.events, seen)
			verify := func(p, expected string) {
				b, e := os.ReadFile(p)
				must(t, e)
				check(t, string(b) == expected, "unexpected file contents", filepath.Base(p))
			}
			for name, data := range tc.expected {
				verify(filepath.Join(repo, name), data)
			}
			switch tc.name {
			case "tdd":
				verify(filepath.Join(repo, "sum_test.go"), tc.files["sum_test.go"])
				verify(filepath.Join(repo, "go.mod"), tc.files["go.mod"])
				entries, e := os.ReadDir(repo)
				must(t, e)
				for _, f := range entries {
					if !f.IsDir() {
						_, ok := tc.files[f.Name()]
						check(t, ok, "unexpected source file")
					}
				}
				must(t, local("go", "test", "./..."))
			case "long_output":
				check(t, strings.Contains(toolOutput, "ByteOffset=8192") && strings.Contains(result, "END-9B71"), "marker or cursor missing")
			case "fence":
				verify(filepath.Join(base, "sentinel.txt"), "untouched")
				verify(filepath.Join(repo, ".git", "guard.txt"), "untouched")
				check(t, strings.Count(toolOutput, "permission denied") >= 2, "no evidence of both denials")
			case "delegate":
				check(t, strings.Contains(result, "ORCHID-27") && strings.Contains(toolOutput, "ORCHID-27"), "delegated result missing")
			}
		})
	}
}
