//go:build windows

package tests

import (
	"agy/internal/overlay"
	"agy/internal/provider"
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const windowsOnly = `C:\Windows\System32;C:\Windows\System32\WindowsPowerShell\v1.0`

type standalone struct {
	exe, cache, work string
	entries          []overlay.Entry
}

func packedCLI(t *testing.T) standalone {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join("..", "bin", "slim-agy.exe")
	if os.Getenv("AGY_CLONE_BIN") != "" {
		src = binary
	}
	// A source-only checkout can assemble the fixture from TestMain's binary.
	var items []overlay.Entry
	f, err := os.Open(src)
	if err == nil {
		items, err = overlay.Manifest(f)
		f.Close()
		must(t, err)
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(items) == 0 && os.Getenv("AGY_CLONE_BIN") == "" {
		src = filepath.Join(t.TempDir(), "packed.exe")
		assets := os.Getenv("AGY_ASSETS_DIR")
		if assets == "" {
			assets = "../../.assets"
		}
		cmd := exec.Command("go", "run", "../cmd/pack-overlay", "-in", binary, "-out", src, "-assets", assets)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("pack fixture %v %s", err, out)
		}
	}
	data, err := os.ReadFile(src)
	must(t, err)
	path := filepath.Join(dir, "slim-agy.exe")
	must(t, os.WriteFile(path, data, 0700))
	contents, err := os.ReadDir(dir)
	must(t, err)
	check(t, len(contents) == 1, "standalone directory should contain exactly one file")
	f, err = os.Open(path)
	must(t, err)
	defer f.Close()
	items, err = overlay.Manifest(f)
	must(t, err)
	check(t, len(items) == 2, "missing overlay")
	for _, entry := range items {
		b := data[entry.Offset : entry.Offset+entry.Size]
		check(t, fmt.Sprintf("%x", sha256.Sum256(b)) == entry.SHA256, "payload digest", entry.Name)
	}
	return standalone{path, t.TempDir(), t.TempDir(), items}
}
func (s standalone) cmd(t *testing.T, base string, args ...string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	t.Cleanup(cancel)
	c := exec.CommandContext(ctx, s.exe, args...)
	c.Dir = s.work
	c.Env = []string{"PATH=" + windowsOnly, "SystemRoot=C:\\Windows", "WINDIR=C:\\Windows", "COMSPEC=C:\\Windows\\System32\\cmd.exe", "PATHEXT=.COM;.EXE;.BAT;.CMD",
		"LOCALAPPDATA=" + s.cache, "APPDATA=" + s.cache, "USERPROFILE=" + s.cache, "TEMP=" + s.cache, "TMP=" + s.cache,
		"ANTHROPIC_API_KEY=local-only", "ANTHROPIC_BASE_URL=" + base + "/provider", "ANTHROPIC_MODEL=mock"}
	return c
}
func (s standalone) run(t *testing.T, base string, env ...string) string {
	t.Helper()
	cmd := s.cmd(t, base, "-p", "exercise standalone tools", "--output-format", "stream-json", "--settings", `{"Permissions":{"Allow":["command(*)"]},"MaxGeneratorInvocations":15}`)
	cmd.Env = append(cmd.Env, env...)
	out, e := cmd.CombinedOutput()
	if e != nil {
		t.Fatalf("standalone %v %s", e, out)
	}
	return string(out)
}
func (s standalone) engine(t *testing.T, want string) {
	t.Helper()
	logs, e := filepath.Glob(filepath.Join(stateAt(t, s.work, s.cache), "conversations", "*", "transcript_full.jsonl"))
	must(t, e)
	for _, log := range logs {
		b, e := os.ReadFile(log)
		must(t, e)
		if bytes.Contains(b, []byte(`"role":"search_engine","content":"`+want+`"`)) {
			return
		}
	}
	t.Fatal("missing search engine record", want)
}

func TestStandalone(t *testing.T) {
	s := packedCLI(t)
	for _, flag := range []string{"--version", "--help"} {
		out, err := s.cmd(t, "", flag).CombinedOutput()
		must(t, err)
		check(t, bytes.Contains(out, []byte("slim-agy")), flag, string(out))
	}
	_, e := os.Stat(filepath.Join(s.cache, "agy-clone"))
	check(t, os.IsNotExist(e), "eager extraction")
	acp := mock(t, func(int, provider.Request) provider.Block { return message("hello") })
	verifyACP(t, s.cmd(t, acp.URL, "acp"))
	t.Log("single-file version, help and ACP stdio passed with PATH", windowsOnly)
	must(t, os.MkdirAll(filepath.Join(s.work, "src"), 0700))
	must(t, os.MkdirAll(filepath.Join(s.work, ".git"), 0700))
	must(t, os.WriteFile(filepath.Join(s.work, "src", "input.txt"), []byte("find-42\r\n"), 0600))
	must(t, os.WriteFile(filepath.Join(s.work, ".git", "private"), []byte("find-42 hidden"), 0600))
	must(t, os.WriteFile(filepath.Join(s.work, ".env"), []byte("find-42 denied"), 0600))
	srv := mock(t, func(i int, r provider.Request) provider.Block {
		switch i {
		case 1:
			return call("run_command", `{"CommandLine":"Write-Output ('powershell-' + $PSVersionTable.PSVersion.ToString() + '-中文✓'); Write-Output $env:PATH","Sync":true}`)
		case 2:
			return call("search_files", `{"Query":"find-42"}`)
		case 3:
			return call("run_workflow", `{"Script":"import sys; print(sys.version); print('你好')","Sync":true}`)
		case 4:
			return call("invoke_subagent", `{"Workspace":"branch","Prompt":"Edit src/input.txt in the isolated workspace"}`)
		case 5:
			return call("edit_file", `{"Path":"src/input.txt","Target":"find-42","Replacement":"changed"}`)
		case 6:
			return message("isolated edit done")
		default:
			return message("verified")
		}
	})
	out := s.run(t, srv.URL)
	var results []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		var event struct{ Type, Content string }
		must(t, json.Unmarshal([]byte(line), &event))
		if event.Type == "tool_result" {
			results = append(results, event.Content)
		}
	}
	check(t, len(results) == 4, results)
	check(t, strings.Contains(results[0], "powershell-5.1.") && strings.Contains(results[0], "-中文✓") && strings.Contains(results[0], windowsOnly), results[0])
	check(t, strings.HasSuffix(results[1], "input.txt:1 find-42") && !strings.Contains(results[1], "hidden") && !strings.Contains(results[1], "denied"), results[1])
	check(t, strings.Contains(results[2], "3.13.3") && strings.Contains(results[2], "你好"), results[2])
	check(t, strings.Contains(results[3], "isolated edit done"), results[3])
	s.engine(t, "embedded-rg")
	rg := filepath.Join(s.cache, "agy-clone", "bin", "rg_embedded-"+s.entries[0].SHA256[:16]+".exe")
	b, e := os.ReadFile(rg)
	must(t, e)
	check(t, fmt.Sprintf("%x", sha256.Sum256(b)) == s.entries[0].SHA256, "rg cache checksum")
	python := filepath.Join(s.cache, "agy-clone", "python", s.entries[1].SHA256[:16], "python.exe")
	py, e := os.ReadFile(python)
	must(t, e)
	f, e := os.Open(s.exe)
	must(t, e)
	defer f.Close()
	z, e := zip.NewReader(io.NewSectionReader(f, s.entries[1].Offset, s.entries[1].Size), s.entries[1].Size)
	must(t, e)
	src, e := z.Open("python.exe")
	must(t, e)
	defer src.Close()
	original, e := io.ReadAll(src)
	must(t, e)
	check(t, bytes.Equal(original, py), "python.exe cache differs from verified ZIP")
	copies, e := filepath.Glob(filepath.Join(stateAt(t, s.work, s.cache), "worktrees", "*"))
	must(t, e)
	check(t, len(copies) == 1, copies)
	for _, p := range []string{".git", ".agy-clone"} {
		_, e = os.Stat(filepath.Join(copies[0], p))
		check(t, os.IsNotExist(e), p)
	}
	for path, want := range map[string]string{s.work: "find-42\r\n", copies[0]: "changed\r\n"} {
		b, e = os.ReadFile(filepath.Join(path, "src", "input.txt"))
		must(t, e)
		check(t, string(b) == want, path, string(b))
	}
	t.Logf("Windows PowerShell 5.1 UTF-8, verified embedded rg, Python 3.13.3, isolated dircopy passed\n%s\n%s", strings.TrimSpace(results[0]), strings.TrimSpace(results[2]))
	// Reuse the published distribution and verify that a modified cache cannot run.
	second := mock(t, func(i int, r provider.Request) provider.Block {
		if i%2 == 1 {
			return call("run_workflow", `{"Script":"print('reuse-ok')","Sync":true}`)
		}
		return message("end")
	})
	check(t, strings.Contains(s.run(t, second.URL), "reuse-ok"), "valid Python cache not reusable")
	py[1] ^= 1
	must(t, os.WriteFile(python, py, 0600))
	bad := s.run(t, second.URL)
	check(t, strings.Contains(bad, "SHA-256 mismatch") && !strings.Contains(bad, "reuse-ok"), bad)
}

func TestStandaloneFallbacks(t *testing.T) {
	s := packedCLI(t)
	must(t, os.WriteFile(filepath.Join(s.work, "match.txt"), []byte("fallback-42\r\n"), 0600))
	srv := mock(t, func(i int, r provider.Request) provider.Block {
		switch (i - 1) % 4 {
		case 0:
			return call("search_files", `{"Query":"fallback-42"}`)
		case 1:
			return call("run_workflow", `{"Script":"print('should-not-run')","Sync":true}`)
		case 2:
			return call("run_command", `{"CommandLine":"exit 23","Sync":true}`)
		default:
			return message("end")
		}
	})
	out := s.run(t, srv.URL, "AGY_DISABLE_EMBEDDED_RG=1", "AGY_DISABLE_EMBEDDED_PYTHON=1")
	check(t, strings.Contains(out, `match.txt:1 fallback-42"`) && strings.Contains(out, "no embedded or system Python") && strings.Contains(out, "exit status 23"), out)
	s.engine(t, "go")
	_, err := os.Stat(filepath.Join(s.cache, "agy-clone"))
	check(t, os.IsNotExist(err), "disabled runtimes were extracted")
	raw, err := os.ReadFile(s.exe)
	must(t, err)
	for _, item := range s.entries {
		raw[item.Offset] ^= 1
	}
	corrupt := filepath.Join(t.TempDir(), "agy-clone-corrupt.exe")
	must(t, os.WriteFile(corrupt, raw, 0700))
	s.exe = corrupt
	out = s.run(t, srv.URL)
	check(t, strings.Contains(out, "match.txt:1 fallback-42") && strings.Contains(out, "python overlay SHA-256 mismatch"), out)
	_, err = os.Stat(filepath.Join(s.cache, "agy-clone"))
	check(t, os.IsNotExist(err), "corrupt payload published")
}
