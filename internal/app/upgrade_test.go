package app

import (
	"agy/internal/cascade"
	"agy/internal/security"
	"agy/internal/tools"
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLocalSettingsAtomicAndHooks(t *testing.T) {
	e := &Engine{State: t.TempDir()}
	path := e.settingsPath()
	target := filepath.Join(e.State, "real.json")
	src := "{   \"custom\": [42], \"window\": 510000 }\r\n"
	if err := os.WriteFile(target, []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	linked := true
	if err := os.Symlink(target, path); err != nil {
		if runtime.GOOS != "windows" {
			t.Fatal(err)
		}
		t.Log("no symlink privilege", err)
		linked = false
		if err = os.Rename(target, path); err != nil {
			t.Fatal(err)
		}
		target = path
	}
	snapshot := filepath.Join(e.State, "snapshot")
	if err := os.Link(target, snapshot); err != nil {
		t.Fatal(err)
	}
	if err := e.loadSettings(); err != nil || e.Config.Window != 510000 {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != src {
		t.Fatalf("read modified %s", b)
	}
	if err := e.saveHooks(`set {"UserPromptSubmit":[{"type":"command","command":"echo test"}]}`); err != nil {
		t.Fatal(err)
	}
	if old, err := os.ReadFile(snapshot); err != nil || string(old) != src {
		t.Fatal("not replaced atomically", err)
	}
	b, _ := os.ReadFile(target)
	var body struct {
		Custom []int
		Hooks  map[string]json.RawMessage
	}
	if json.Unmarshal(b, &body) != nil || len(body.Custom) != 1 || body.Custom[0] != 42 || body.Hooks["UserPromptSubmit"] == nil {
		t.Fatalf("lost fields: %s", b)
	}
	if linked {
		if _, err := os.Readlink(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, path); err != nil {
			t.Fatal(err)
		}
		if e.loadSettings() == nil || e.saveSetting("window", 50) == nil {
			t.Fatal("accepted symlink loop")
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := e.saveHooks("set {}"); err == nil || !strings.Contains(err.Error(), "could not save hooks") || len(e.Config.Hooks) == 0 {
		t.Fatal("save failure hidden or mutated active hooks", err)
	}
}

func TestPersistentApprovalReadOnly(t *testing.T) {
	e := &Engine{State: t.TempDir()}
	e.Config.ExactApprovals = []string{"command(temporary)"}
	res := security.Resource{Action: "write_file", Target: "notes.md"}
	review := func(answer string) error {
		e.Ask = func(s string) (string, error) { return answer, nil }
		return e.reviewRequest("write_file", tools.Args{Path: res.Target}, "Allow?", false, res, true)
	}
	for _, answer := range []string{"a write_file(*)", "a write_file(/)", "a read_file(other)", "a command(regex:.*)"} {
		if review(answer) == nil {
			t.Fatal(answer)
		}
	}
	if err := review("a read_file(notes.md)"); err == nil {
		t.Fatal("approved write")
	}
	restored := &Engine{State: e.State}
	if err := restored.loadSettings(); err != nil {
		t.Fatal(err)
	}
	if restored.hasApproval(security.Resource{Action: "command", Target: "temporary"}) || restored.hasApproval(res) || !restored.hasApproval(security.Resource{Action: "read_file", Target: "notes.md"}) {
		t.Fatal("wrong approval persisted")
	}
}
func TestEditorHomeAndEscape(t *testing.T) {
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("USERPROFILE", h)
	primary, extra := filepath.Join(h, "z"), filepath.Join(h, "a")
	for _, d := range []string{primary, extra} {
		if err := os.Mkdir(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(extra, "doc"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	roots, err := workspaceRoots(primary, []string{"~/a", `~\a`}, io.Discard)
	if err != nil || len(roots) != 2 || roots[0] != primary {
		t.Fatal(roots, err)
	}
	ed := editor{root: primary, roots: roots, reader: bufio.NewReader(strings.NewReader("!echo x\x1bhello\r/he\t\x1b\r"))}
	for _, s := range []string{"@~/a/d", `@~\a\d`} {
		if got := ed.complete(s); len(got) != 1 || got[0] != "@~/a/doc" {
			t.Fatal(got)
		}
	}
	for _, want := range []string{"hello", "/he"} {
		if got, err := ed.read(io.Discard, ""); err != nil || got != want {
			t.Fatal(got, err)
		}
	}
}
func TestStatusLineAndSafeField(t *testing.T) {
	if got := safeField("\x1b]8;;evil\x07a\x1b[31mb\u009b0m\u202e\u200b\r\nc\x1bPprivate\x1b\\\u009dhide\u009c"); got != "abc" {
		t.Fatal(got)
	}
	root := t.TempDir()
	e := &Engine{State: t.TempDir(), Manager: cascade.New(t.TempDir()), Roots: []string{root}, Options: Options{Mode: "accept-edits"}}
	e.Config.StatusLine.Command = "echo marker"
	got, err := e.statusLine(t.Context(), "status")
	if err != nil || got != "marker" {
		t.Fatalf("%q %v", got, err)
	}
	e.Sandbox = true
	if v, err := e.statusLine(t.Context(), "status"); err != nil || v != "" {
		t.Fatal(v, err)
	}
}

func TestSwitchReapsDaemonAndDropsTransientState(t *testing.T) {
	e := &Engine{State: t.TempDir(), Manager: cascade.New(t.TempDir()), Roots: []string{t.TempDir()}, LastBTW: "side answer"}
	if err := e.setup(); err != nil {
		t.Fatal(err)
	}
	id := cascade.ID()
	r := e.runtime(id)
	result, err := r.Execute(t.Context(), "schedule", []byte(`{"DurationSeconds":600,"Prompt":"later","IsDaemon":true}`))
	if err != nil {
		t.Fatal(err)
	}
	task := strings.TrimPrefix(result.Text, "TaskId=")
	e.leaveSession(id)
	raw, _ := json.Marshal(tools.Args{Action: "status", TaskID: task})
	result, err = r.Execute(t.Context(), "manage_task", raw)
	if err != nil || !strings.Contains(result.Text, "canceled") || e.LastBTW != "" || e.runtime(id) == r {
		t.Fatal(result.Text, err)
	}
}
