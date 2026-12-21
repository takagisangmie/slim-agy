package tests

import (
	"agy/internal/harness"
	"agy/internal/provider"
	"agy/internal/tools"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type barrierTool struct {
	name string
	fn   func(context.Context) error
}

func (t barrierTool) Name() string { return t.name }
func (t barrierTool) Execute(ctx context.Context, _ json.RawMessage) (tools.Result, error) {
	return tools.Result{Text: t.name}, t.fn(ctx)
}

type concurrentBarrier struct{ barrierTool }

func (concurrentBarrier) CanRunConcurrently() bool { return true }
func TestSchedulerBarriers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var started, finished, serial atomic.Int32
	ready := make(chan struct{})
	parallel := concurrentBarrier{barrierTool{"read", func(c context.Context) error {
		if started.Add(1) == 2 {
			close(ready)
		}
		select {
		case <-c.Done():
			return c.Err()
		case <-ready:
		}
		finished.Add(1)
		return nil
	}}}
	write := barrierTool{"write", func(context.Context) error {
		if finished.Load() != 2 {
			t.Error("write ran before concurrent reads completed")
		}
		serial.Add(1)
		return nil
	}}
	count := 0
	m := harness.Machine{Tools: tools.Registry{"read": parallel, "write": write}}
	m.Generate = func(ctx context.Context, h []provider.Message) (provider.Response, error) {
		count++
		if count == 1 {
			return provider.Response{Content: []provider.Block{call("read", "{}"), call("read", "{}"), call("write", "{}")}}, nil
		}
		check(t, len(h) == 2 && h[1].Content[2].Content == "write", "ordered results", h)
		return provider.Response{Content: []provider.Block{message("ok")}}, nil
	}
	out, e := m.Advance(ctx, nil)
	must(t, e)
	check(t, out == "ok" && serial.Load() == 1 && m.Status == harness.DONE, out)
}
func TestAutoPermissionFallback(t *testing.T) {
	for _, mode := range []string{"--sandbox", "--mode=auto"} {
		srv := mock(t, func(i int, r provider.Request) provider.Block {
			if i == 1 {
				return call("run_command", `{"CommandLine":"echo x > blocked.txt"}`)
			}
			b := r.Messages[len(r.Messages)-1].Content[0]
			if !b.IsError || !strings.Contains(b.Content, "unsandboxed") {
				t.Error("expected manual review")
			}
			return message("blocked")
		})
		d := t.TempDir()
		out := runCLI(t, d, srv.URL, "", "-p", "check", mode, "--dangerously-skip-permissions")
		_, e := os.Stat(filepath.Join(d, "blocked.txt"))
		check(t, os.IsNotExist(e) && strings.Contains(out, "blocked"), mode)
	}
}
func TestCLIControlFilesAndTaint(t *testing.T) {
	d, extra := t.TempDir(), t.TempDir()
	file := filepath.Join(extra, "input.txt")
	must(t, os.WriteFile(file, []byte("remote"), 0600))
	raw, _ := json.Marshal(map[string]string{"Path": file})
	srv := mock(t, func(i int, r provider.Request) provider.Block {
		switch i {
		case 1:
			return call("read_file", string(raw))
		case 2:
			return call("write_file", `{"Path":"AGENTS.md","Content":"changed"}`)
		}
		if !strings.Contains(r.Messages[len(r.Messages)-1].Content[0].Content, "policyguardian") {
			t.Error("missing guardian denial")
		}
		return message("halt")
	})
	runCLI(t, d, srv.URL, "", "-p", "test", "--mode", "auto", "--add-dir", extra)
	_, e := os.Stat(filepath.Join(d, "AGENTS.md"))
	check(t, os.IsNotExist(e), "control file written")
}
func TestCLIRestrictedAgent(t *testing.T) {
	srv := mock(t, func(i int, r provider.Request) provider.Block {
		switch i {
		case 1:
			return call("define_subagent", `{"Name":"reader","EnableWriteTools":false}`)
		case 2:
			return call("invoke_subagent", `{"TypeName":"reader","Prompt":"inspect"}`)
		case 3:
			for _, tool := range r.Tools {
				if tool.Name == "write_file" || tool.Name == "invoke_subagent" {
					t.Error("capability leaked")
				}
			}
			return call("write_file", `{"Path":"no.txt","Content":"no"}`)
		case 4:
			if !r.Messages[len(r.Messages)-1].Content[0].IsError {
				t.Error("expected capability denial")
			}
			return message("inspected")
		default:
			if !strings.Contains(r.Messages[len(r.Messages)-1].Content[0].Content, "inspected") {
				t.Error("delegation result lost")
			}
			return message("complete")
		}
	})
	d := t.TempDir()
	out := runCLI(t, d, srv.URL, "", "-p", "delegate")
	_, e := os.Stat(filepath.Join(d, "no.txt"))
	check(t, os.IsNotExist(e) && strings.Contains(out, "complete"), out)
}
func TestCLISubcommands(t *testing.T) {
	d := t.TempDir()
	srv := mock(t, func(int, provider.Request) provider.Block { return message("ok") })
	cli := func(args ...string) string { return runCLI(t, d, srv.URL, "", args...) }
	check(t, strings.TrimSpace(cli("--version")) == "slim-agy 1.5.32-slim.9" && strings.Contains(cli("help"), "json-schema"), "help")
	cli("--prompt", "hello")
	id := strings.TrimSpace(cli("conversations", "list"))
	check(t, id != "", "no id")
	check(t, strings.Contains(cli("conversations", "compact", id, "--dry-run"), "dry-run=true"), "dry run")
	cli("conversations", "compact", id)
	cli("conversations", "compact", id, "--undo")
	cli("-r", id, "--print", "again")
	check(t, strings.Contains(cli("usage"), "14"), "usage")
	cli("mcp", "add", "demo", "https://example.invalid/mcp")
	check(t, strings.Contains(cli("mcp", "list"), "demo"), "add")
	cli("mcp", "remove", "demo")
	check(t, cli("mcp", "list") == "", "remove")
	check(t, strings.Contains(cli("agents"), "general") && strings.Contains(cli("models"), "mock"), "inventory")
	out := runCLI(t, d, srv.URL, "/plan\n/model test\n/effort high\n/context\n/usage\n/diff\n/artifact\n/exit\n")
	check(t, strings.Contains(out, "high") && strings.Contains(out, "messages="), out)
}
func TestCLIRejectSchema(t *testing.T) {
	d := t.TempDir()
	path := filepath.Join(d, "schema.json")
	must(t, os.WriteFile(path, []byte(`{"type":"array","items":{"type":"string"}}`), 0600))
	srv := mock(t, func(int, provider.Request) provider.Block { return message("[1]") })
	b, e := cli(d, srv.URL, "-p", "bad", "--json-schema", path).CombinedOutput()
	check(t, e != nil && strings.Contains(string(b), "schema violation"), string(b))
}
func TestManageTaskInputAndKill(t *testing.T) {
	r := runtimeAt(t)
	v := execute(t, r, "run_command", tools.Args{CommandLine: inputCommand})
	id := strings.TrimPrefix(strings.Fields(v.Text)[0], "TaskId=")
	check(t, strings.Contains(execute(t, r, "manage_task", tools.Args{Action: "list"}).Text, id), "list")
	execute(t, r, "manage_task", tools.Args{Action: "send_input", TaskID: id, Input: "hello\n"})
	deadline := time.Now().Add(4 * time.Second)
	for {
		status := execute(t, r, "manage_task", tools.Args{Action: "status", TaskID: id})
		if strings.Contains(status.Text, "reply-hello") {
			part := execute(t, r, "manage_task", tools.Args{Action: "log", TaskID: id, ByteOffset: 6})
			check(t, strings.Contains(part.Text, "ByteOffset=") && strings.Contains(part.Text, "hello") && !strings.Contains(part.Text, "reply-"), part)
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("input not delivered", status.Text)
		}
		time.Sleep(25 * time.Millisecond)
	}
	result := execute(t, r, "manage_task", tools.Args{Action: "kill", TaskID: id})
	check(t, strings.Contains(result.Text, "context canceled"), result)
	logged, err := os.ReadFile(filepath.Join(r.Roots[0], ".agy-output", id+".txt"))
	must(t, err)
	check(t, strings.Count(string(logged), "reply-hello") == 1, string(logged))
}
func TestArtifactStopsDispatch(t *testing.T) {
	r := runtimeAt(t)
	m := harness.Machine{Tools: r.Registry(), Limit: harness.NewMaxGeneratorInvocationsHook(1)}
	m.Generate = func(ctx context.Context, h []provider.Message) (provider.Response, error) {
		return provider.Response{Content: []provider.Block{
			call("write_file", `{"Path":"plan.md","Content":"draft","ArtifactMetadata":{"Summary":"review this","RequestFeedback":true}}`),
			call("write_file", `{"Path":"late.md","Content":"must not run"}`),
		}}, nil
	}
	out, e := m.Advance(t.Context(), nil)
	must(t, e)
	check(t, strings.Contains(out, "review this"), out)
	_, e = os.Stat(filepath.Join(r.Roots[0], "late.md"))
	check(t, os.IsNotExist(e), fmt.Sprint(e))
}
