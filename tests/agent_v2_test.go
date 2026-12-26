package tests

import (
	"agy/internal/acp"
	"agy/internal/cascade"
	"agy/internal/harness"
	"agy/internal/provider"
	"agy/internal/security"
	"agy/internal/skills"
	"agy/internal/tools"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestSkillDiscoveryAndLazyRead(t *testing.T) {
	r := runtimeAt(t)
	root := r.Roots[0]
	home, err := security.PhysicalPath(t.TempDir())
	must(t, err)
	t.Setenv("AGY_SKILLS_DIR", "")
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	write := func(base, dir, name, desc string) string {
		path := filepath.Join(base, dir, name, "SKILL.md")
		must(t, os.MkdirAll(filepath.Dir(path), 0700))
		must(t, os.WriteFile(path, []byte("---\r\nname: '"+name+"'\r\ndescription: "+desc+"\r\n---\r\nSECRET_BODY"+strings.Repeat("b", 100000)), 0600))
		return path
	}
	write(root, ".agents/skills", "first", ">-\n  use this\n  for tests")
	write(root, ".agent/skills", "second", `"quoted: value"`)
	write(home, ".agents/skills", "first", "ignored")
	p := write(home, ".agents/skills", "global", "shared")
	r.Skills = skills.Discover(root)
	check(t, len(r.Skills) == 3 && r.Skills[0].Description == "use this for tests" && r.Skills[1].Description == "quoted: value" && r.Skills[2].Path == p, r.Skills)
	sys, err := harness.Render("system", harness.Mixins{Root: root, Skills: r.Skills})
	must(t, err)
	check(t, strings.Contains(sys, p) && strings.Contains(sys, "read_file") && !strings.Contains(sys, "SECRET_BODY") && len(sys) < 4096, sys)
	r.Gate = security.NewSafetyGateHook(security.Auto)
	read := execute(t, r, "read_file", tools.Args{Path: p})
	check(t, strings.Contains(read.Text, "SECRET_BODY") && r.Gate.Check("run_command", "") != nil, "missing global read / taint")
	other := filepath.Join(filepath.Dir(p), "private.txt")
	must(t, os.WriteFile(other, []byte("private"), 0600))
	b, _ := json.Marshal(tools.Args{Path: other})
	_, err = r.Execute(t.Context(), "read_file", b)
	check(t, err != nil, "unlisted global file readable")
	b, _ = json.Marshal(tools.Args{Path: p, Content: "overwrite", Overwrite: true})
	_, err = r.Execute(t.Context(), "write_file", b)
	check(t, err != nil, "global skill writable")
	t.Setenv("AGY_SKILLS_DIR", filepath.Join(home, "override"))
	write(home, "override", "replacement", "new")
	found := skills.Discover(root)
	check(t, len(found) == 3 && found[2].Name == "replacement", found)
	for _, s := range []string{runCLI(t, root, "http://127.0.0.1", "", "skills"), runCLI(t, root, "http://127.0.0.1", "/skills\n/exit\n")} {
		check(t, strings.Contains(s, "first") && strings.Contains(s, "second") && !strings.Contains(s, "SECRET_BODY"), s)
	}
}

func TestStepsAndQuestions(t *testing.T) {
	r := runtimeAt(t)
	events := 0
	r.Emit = func(kind, s string) {
		events++
		check(t, kind == "steps" && json.Valid([]byte(s)), kind, s)
	}
	for _, raw := range []string{`{"steps":[]}`, `{"steps":[{"title":"bad","status":"unknown"}]}`, `{"steps":[{"title":" ","status":"done"}]}`, `{"steps":[` + strings.Repeat(`{"title":"a","status":"done"},`, 12) + `{"title":"b","status":"pending"}]}`} {
		_, err := r.Execute(t.Context(), "update_steps", []byte(raw))
		check(t, err != nil, "bad steps accepted")
	}
	execute(t, r, "update_steps", json.RawMessage(`{"steps":[{"title":"a","status":"pending"},{"title":"b","status":"in_progress"}]}`))
	execute(t, r, "update_steps", json.RawMessage(`{"steps":[{"title":"c","status":"skipped"}]}`))
	saved, err := r.Manager.Store.Load(r.ID)
	must(t, err)
	check(t, events == 2 && len(saved) == 4 && saved[0].Role == "artifact" && saved[1].Role == "steps" && saved[3].Role == "steps" && len(r.Steps) == 1 && r.Steps[0].Title == "c", "steps were not replaced")
	raw := json.RawMessage(`{"questions":[{"question":"Pick","options":["red","blue"],"is_multi_select":true},{"question":"Pick one","options":["a","b"]}]}`)
	res := execute(t, r, "ask_question", raw)
	check(t, strings.Contains(res.Text, "non_interactive") && json.Valid([]byte(res.Text)), res)
	r.Ask = func(s string) (string, error) {
		if strings.Contains(s, "1. red") && strings.Contains(s, "2. blue") {
			return "2,1", nil
		}
		return "2", nil
	}
	res = execute(t, r, "ask_question", raw)
	check(t, strings.Contains(res.Text, `[["blue","red"],["b"]]`), res)
	r.Ask = func(string) (string, error) { return "3", nil }
	_, err = r.Execute(t.Context(), "ask_question", raw)
	check(t, err != nil, "invalid index accepted")
	schema, _ := json.Marshal(r.Registry().Schemas(true, nil))
	check(t, strings.Contains(string(schema), `"is_multi_select"`) && strings.Contains(string(schema), `"maxItems":12`), "incomplete tool schema")
}

func TestStepEventsCLIAndACP(t *testing.T) {
	const steps = `[{"title":"verify","status":"done"}]`
	srv := mock(t, func(i int, r provider.Request) provider.Block {
		if i%2 == 1 {
			return call("update_steps", `{"steps":`+steps+"}")
		}
		return message("finished")
	})
	s := runCLI(t, t.TempDir(), srv.URL, "", "-p", "go", "--output-format", "stream-json")
	check(t, strings.Contains(s, `"type":"steps"`) && strings.Contains(s, `"steps":`+steps) && strings.Index(s, `"type":"steps"`) < strings.Index(s, "finished"), s)
	s = runCLI(t, t.TempDir(), srv.URL, "", "-p", "go")
	check(t, strings.Contains(s, "[done] verify") && strings.Contains(s, "finished"), s)
	m := cascade.New(t.TempDir())
	must(t, m.Store.Append("test", "user", "root"))
	server := acp.Server{Manager: m, Run: func(_ context.Context, _, _ string, emit func(string, string)) (string, error) {
		emit("steps", steps)
		return "ok", nil
	}}
	in := strings.NewReader(`{"jsonrpc":"2.0","method":"session/load","params":{"sessionId":"test"},"id":1}
{"jsonrpc":"2.0","method":"session/prompt","params":{"sessionId":"test","prompt":"go"},"id":2}
`)
	var out bytes.Buffer
	must(t, server.Serve(t.Context(), in, &out))
	check(t, strings.Contains(out.String(), `"sessionUpdate":"plan"`) && strings.Contains(out.String(), `"status":"completed"`) && strings.Contains(out.String(), `"status":"done"`), out.String())
}

func TestSwarmForkModelAndStatus(t *testing.T) {
	r := runtimeAt(t)
	r.Model = "base"
	must(t, r.Record("user", "old"))
	must(t, r.Record("checkpoint", harness.CortexStepCheckpoint{Summary: "context"}))
	must(t, r.Record("user", "new"))
	must(t, r.Record("usage", provider.Usage{Input: 4}))
	must(t, r.Record("assistant", []provider.Block{call("swarm", "{}")}))
	var mu sync.Mutex
	runs := map[string][]string{}
	r.Delegate = func(ctx context.Context, id, dir, prompt string, d tools.Definition) (string, error) {
		model := r.Team.ModelFor(id, "")
		mu.Lock()
		runs[id] = append(runs[id], model)
		mu.Unlock()
		return prompt, r.Manager.Store.Append(id, "user", prompt)
	}
	swarm := func(s string) string { return execute(t, r, "swarm", json.RawMessage(s)).Text }
	wait := func() { execute(t, r, "swarm_wait", tools.Args{}) }
	status := func() []tools.WorkerStatus {
		var rows []tools.WorkerStatus
		must(t, json.Unmarshal([]byte(swarm(`{"action":"status"}`)), &rows))
		return rows
	}
	swarm(`{"action":"add","fork":"coordinator","name":"group","brief":"split","tasks":["a","b"],"workspace":"share","model":"first"}`)
	wait()
	rows := status()
	check(t, len(rows) == 2 && rows[0].Name == "group-1" && rows[1].State == "stopped" && rows[1].Model == "first", rows)
	id := rows[0].ID
	steps, err := r.Manager.Store.Load(id)
	must(t, err)
	check(t, len(steps) == 3 && steps[0].Role == "checkpoint" && string(steps[2].Content) == `"split\na"`, steps)
	swarm(`{"action":"add","fork":"group-1","name":"review","brief":"inspect"}`)
	wait()
	rows = status()
	steps, err = r.Manager.Store.Load(rows[2].ID)
	must(t, err)
	check(t, len(steps) == 4 && string(steps[3].Content) == `"inspect"`, steps)
	swarm(`{"action":"model","name":"group-*","model":"second"}`)
	wait()
	rows = status()
	check(t, rows[0].ID == id && rows[1].Model == "second" && rows[2].Model == "base", rows)
	swarm(`{"action":"kill","name":"group-2"}`)
	swarm(`{"action":"model","name":"all","model":"third"}`)
	wait()
	rows = status()
	check(t, rows[0].Model == "third" && rows[1].State == "killed" && rows[1].Model == "second" && rows[2].Model == "third", rows)
	check(t, swarm(`{"action":"title","title":"research"}`) == "research" && strings.Contains(swarm(`{"action":"models"}`), "third"), "models or title")
	mu.Lock()
	defer mu.Unlock()
	check(t, strings.Join(runs[id], ",") == "first,second,third" && len(runs[rows[1].ID]) == 2 && len(runs[rows[2].ID]) == 2, runs)
}

func TestSwarmCLIUsageAndModel(t *testing.T) {
	var calls, workers atomic.Int32
	srv := mock(t, func(i int, r provider.Request) provider.Block {
		calls.Add(1)
		if r.Model == "worker" || r.Model == "changed" {
			workers.Add(1)
			if len(r.Messages) < 2 || r.Messages[0].Content[0].Text != "start" {
				t.Error("fork lost user context")
			}
			return message("child finished")
		}
		switch len(r.Messages) {
		case 1:
			return call("swarm", `{"action":"add","fork":"coordinator","name":"child","model":"worker","brief":"help"}`)
		case 3, 7:
			return call("swarm_wait", `{}`)
		case 5:
			return call("swarm", `{"action":"model","name":"all","model":"changed"}`)
		default:
			return message("finished")
		}
	})
	s := runCLI(t, t.TempDir(), srv.URL, "start\n/usage\n/swarm\n/agents\n/changelog\n/exit\n")
	check(t, calls.Load() == 7 && workers.Load() == 2 && strings.Contains(s, `"input_tokens":49`) && strings.Contains(s, `"output_tokens":21`) && strings.Contains(s, `"model":"changed"`) && strings.Contains(s, "1.6.4-slim.1") && strings.Contains(s, "/usage"), s, calls.Load())
}

func TestSwarmLiveModelAndKill(t *testing.T) {
	r := runtimeAt(t)
	started, stopped := make(chan struct{}), make(chan struct{})
	r.Delegate = func(ctx context.Context, id, dir, prompt string, d tools.Definition) (string, error) {
		close(started)
		<-ctx.Done()
		close(stopped)
		return "", ctx.Err()
	}
	execute(t, r, "swarm", json.RawMessage(`{"action":"add","name":"solo","brief":"test","model":"a"}`))
	<-started
	result := execute(t, r, "swarm", json.RawMessage(`{"action":"model","name":"solo","model":"b"}`))
	check(t, strings.Contains(result.Text, `"state":"working"`) && strings.Contains(result.Text, `"model":"b"`), result)
	execute(t, r, "swarm", json.RawMessage(`{"action":"kill","name":"solo"}`))
	<-stopped
	check(t, len(r.Team.Active()) == 0, "killed worker still active")
}
