package tests

import (
	"agy/internal/cascade"
	"agy/internal/provider"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestACPCommandsAndLocalUsage(t *testing.T) {
	root := t.TempDir()
	var calls atomic.Int32
	srv := mock(t, func(int, provider.Request) provider.Block { calls.Add(1); return message("unexpected") })
	m := cascade.New(filepath.Join(stateAt(t, root, testHome(root)), "conversations"))
	must(t, m.Store.Append("parent", "user", "some history"))
	must(t, m.Store.Append("parent", "usage", provider.Usage{Input: 11, Output: 7}))
	child, err := m.ForkConversation("parent")
	must(t, err)
	must(t, m.Store.Append(child, "usage", provider.Usage{Input: 8, Output: 3}))
	for range 2 {
		must(t, m.Store.Append("parent", "agent", map[string]string{"id": child}))
	}
	must(t, m.Store.Append(child, "agent", map[string]string{"id": "parent"}))
	transcript := runCLI(t, root, srv.URL, `{"jsonrpc":"2.0","id":1,"method":"initialize"}
{"jsonrpc":"2.0","id":2,"method":"session/new"}
{"jsonrpc":"2.0","id":3,"method":"session/load","params":{"sessionId":"parent"}}
{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"parent","prompt":[{"type":"text","text":" /usage "}]}}
`, "acp")
	type update struct {
		SessionUpdate     string
		AvailableCommands []struct{ Name string }
		Content           struct{ Text string }
	}
	var catalogs, reports int
	for _, line := range strings.Split(strings.TrimSpace(transcript), "\n") {
		var msg struct {
			Error  any
			Params struct{ Update update }
			Result struct {
				Meta struct{ Commands update } `json:"_meta"`
			}
		}
		must(t, json.Unmarshal([]byte(line), &msg))
		if msg.Error != nil {
			t.Fatal(line)
		}
		u := msg.Params.Update
		if u.SessionUpdate == "" {
			u = msg.Result.Meta.Commands
		}
		switch u.SessionUpdate {
		case "available_commands_update":
			names := map[string]bool{}
			for _, c := range u.AvailableCommands {
				names[c.Name] = true
			}
			check(t, names["usage"] && names["skills"] && names["compact"], line)
			catalogs++
		case "agent_message_chunk":
			var report map[string]int
			must(t, json.Unmarshal([]byte(u.Content.Text), &report))
			check(t, report["context_tokens_estimate"] > 0 && report["context_window"] > 0 && report["input_tokens"] == 19 && report["output_tokens"] == 10 && report["total_tokens"] == 29, report)
			reports++
		}
	}
	check(t, catalogs == 3 && reports == 1 && calls.Load() == 0, transcript)
}

func TestAdminPolicyCLI(t *testing.T) {
	root := t.TempDir()
	policy := filepath.Join(root, "admin_settings.json")
	must(t, os.WriteFile(policy, []byte(`{"agentControls":{"allowSubagents":false},"featureControls":{"skills":false,"shell":false},"mcpControls":{"allowedServers":["trusted"]}}`), 0600))
	for _, args := range [][]string{{"skills"}, {"mcp", "add", "other", "https://example.invalid"}} {
		cmd := cli(root, "http://localhost", args...)
		cmd.Env = append(cmd.Env, "AGY_ADMIN_SETTINGS="+policy)
		out, err := cmd.CombinedOutput()
		check(t, err != nil && strings.Contains(string(out), "admin_settings.json"), string(out))
	}
	cmdACP := cli(root, "http://127.0.0.1:1", "acp")
	cmdACP.Env = append(cmdACP.Env, "AGY_ADMIN_SETTINGS="+policy)
	m := cascade.New(filepath.Join(stateAt(t, root, testHome(root)), "conversations"))
	must(t, m.Store.Append("policy", "user", "test"))
	cmdACP.Stdin = strings.NewReader(`{"jsonrpc":"2.0","method":"session/load","id":1,"params":{"sessionId":"policy"}}
{"jsonrpc":"2.0","method":"session/prompt","id":2,"params":{"sessionId":"policy","prompt":"/skills"}}
`)
	reply, err := cmdACP.CombinedOutput()
	check(t, err == nil && !strings.Contains(string(reply), `"name":"skills"`) && strings.Contains(string(reply), "skills disabled by admin_settings.json"), string(reply))
	srv := mock(t, func(_ int, req provider.Request) provider.Block {
		for _, tool := range req.Tools {
			switch tool.Name {
			case "invoke_subagent", "swarm", "run_command":
				t.Errorf("disabled tool advertised: %s", tool.Name)
			}
		}
		return message("policy checked")
	})
	cmd := cli(root, srv.URL, "-p", "test", "--mode", "auto", "--settings", `{"MaxNestingDepth":100}`)
	cmd.Env = append(cmd.Env, "AGY_ADMIN_SETTINGS="+policy)
	out, err := cmd.CombinedOutput()
	check(t, err == nil && strings.Contains(string(out), "policy checked"), string(out))
}

func TestLogoutAndMissingDirectory(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	authCLI(t, root, home, "", nil, "auth", "login", "--api-key", "offline-test-secret")
	output := authCLI(t, root, home, "/logout\n/config\n/exit\n", nil, "--add-dir", "absent", "--add-dir", "./absent")
	check(t, strings.Count(output, "skipping --add-dir") == 1 && strings.Contains(output, "absent") && strings.Contains(output, `"api_key_configured":false`) && !strings.Contains(output, "offline-test-secret"), output)
	if _, err := os.Stat(filepath.Join(stateAt(t, root, home), "auth.json")); !os.IsNotExist(err) {
		t.Fatal("workspace profile retained", err)
	}
}

func TestProviderSignInErrors(t *testing.T) {
	for _, code := range []int{401, 403} {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			http.Error(w, "untrusted-body", code)
		}))
		for _, format := range []string{"anthropic", "openai"} {
			client := provider.Client{Format: format, BaseURL: srv.URL, Key: "unused", API: provider.ModelAPIRetryConfig{Retries: 3}}
			_, err := client.Generate(t.Context(), provider.Request{Model: "mock", Messages: []provider.Message{{Role: "user", Content: []provider.Block{message("hello")}}}}, nil)
			want := fmt.Sprintf("HTTP %d %s. Run /logout or 'slim-agy auth login' to sign in with another key", code, http.StatusText(code))
			if err == nil || err.Error() != want {
				t.Errorf("%s: %v", format, err)
			}
		}
		srv.Close()
		check(t, calls.Load() == 2, calls.Load())
	}
}
