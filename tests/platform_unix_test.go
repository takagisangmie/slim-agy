//go:build !windows

package tests

import (
	"agy/internal/security"
	"agy/internal/tools"
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	slowCommand    = "sleep 1; echo complete"
	longCommand    = `printf '%010000d\ntail-ok\n' 0`
	timeoutCommand = "sleep 30"
	inputCommand   = `IFS= read -r v; echo "reply-$v"; sleep 30`
)

func testPython(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"python3", "python"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	t.Skip("Python is optional on Unix")
	return ""
}

func TestUnixProcessGroup(t *testing.T) {
	check(t, !security.PSECAvailable(), "PSEC is Windows-only")
	job, err := security.NewJob()
	must(t, err)
	defer job.Close()
	rd, wr, err := os.Pipe()
	must(t, err)
	defer rd.Close()
	defer wr.Close()
	cmd := tools.Shell(`sleep 30 & echo "$!"; wait`)
	cmd.Stdout = wr
	must(t, job.Start(cmd))
	must(t, wr.Close())
	must(t, rd.SetReadDeadline(time.Now().Add(5*time.Second)))
	br := bufio.NewReader(rd)
	line, err := br.ReadString('\n')
	must(t, err)
	child, err := strconv.Atoi(strings.TrimSpace(line))
	must(t, err)
	group, err := syscall.Getpgid(child)
	must(t, err)
	check(t, group == cmd.Process.Pid && group != syscall.Getpgrp(), "child not in isolated process group")
	must(t, job.Close())
	must(t, job.Close())
	err = cmd.Wait()
	var exit *exec.ExitError
	check(t, errors.As(err, &exit) && exit.Sys().(syscall.WaitStatus).Signal() == syscall.SIGKILL, "shell not killed", err)
	// Even an unreaped zombie has closed its file descriptors. EOF verifies
	// that no surviving child holds the writer without relying on PID reuse.
	_, err = br.ReadByte()
	check(t, errors.Is(err, io.EOF), "descendant still owns the pipe", err)
}

func TestUnixAuthModesAndStdin(t *testing.T) {
	work, home := t.TempDir(), t.TempDir()
	for _, global := range []bool{false, true} {
		dir := filepath.Join(work, ".agy-clone")
		args := []string{"auth", "login", "--provider", "openai"}
		if global {
			dir = filepath.Join(home, ".agy-clone")
			args = append(args, "--global")
		}
		must(t, os.MkdirAll(dir, 0755))
		must(t, os.Chmod(dir, 0755))
		result := authCLI(t, work, home, "unix-private-test\n", nil, args...)
		check(t, !strings.Contains(result, "unix-private-test") && !strings.Contains(result, "API key>"), "stdin credential echoed")
		path := filepath.Join(dir, "auth.json")
		before, err := os.Stat(path)
		must(t, err)
		authCLI(t, work, home, "", nil, append(args, "--api-key", "unix-replaced-test")...)
		after, err := os.Stat(path)
		must(t, err)
		parent, err := os.Stat(dir)
		must(t, err)
		check(t, !os.SameFile(before, after) && before.Mode().Perm() == 0600 && after.Mode().Perm() == 0600 && parent.Mode().Perm() == 0700, "credential mode or atomic replacement failed")
		must(t, os.Remove(path))
	}
}

func TestUnixShellSelection(t *testing.T) {
	r := runtimeAt(t)
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	for _, name := range []string{"sh", "bash"} {
		path := filepath.Join(dir, name)
		must(t, os.Symlink("/bin/"+name, path))
		check(t, tools.ShellPath() == path, tools.ShellPath())
		cmd := tools.Shell("exit 0")
		check(t, len(cmd.Args) == 3 && cmd.Args[1] == "-c", cmd.Args)
		result := execute(t, r, "run_command", tools.Args{CommandLine: `printf 'shell-%s' '中文'`, Sync: true})
		check(t, strings.Contains(result.Text, "shell-中文"), result)
	}
}

func TestUnixWorkspaceBoundaries(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	must(t, os.Symlink(other, filepath.Join(root, "link")))
	for _, p := range []string{"link/nested", ".agy-clone/auth.json", "a/.ssh/id", "../escape", other} {
		for _, write := range []bool{false, true} {
			_, err := security.Resolve([]string{root}, p, write)
			check(t, err != nil, "allowed", p, write)
		}
	}
	path, err := security.Resolve([]string{root}, "src/main.go", true)
	must(t, err)
	check(t, path == filepath.Join(root, "src/main.go"), path)
	_, err = security.Resolve([]string{root}, ".git/config", false)
	must(t, err)
	_, err = security.Resolve([]string{root}, ".git/config", true)
	check(t, err != nil, ".git write allowed")
}

func TestUnixSearchBackends(t *testing.T) {
	r := runtimeAt(t)
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	path := filepath.Join(r.Roots[0], "sample.txt")
	must(t, os.WriteFile(path, []byte("needle\n"), 0600))
	must(t, os.WriteFile(filepath.Join(r.Roots[0], ".env"), []byte("needle"), 0600))
	var engine string
	r.Record = func(role string, v any) error {
		if role == "search_engine" {
			engine = v.(string)
		}
		return nil
	}
	verify := func(want string) {
		t.Helper()
		result := execute(t, r, "search_files", tools.Args{Query: "needle"})
		check(t, result.Text == path+":1 needle" && engine == want, result.Text, engine, want)
	}
	verify("go")
	// Only the allowed file may be passed after --. A failing rg must fall back to Go.
	script := `#!/bin/sh
while [ "$#" -gt 0 ] && [ "$1" != "--" ]; do shift; done
[ "$#" -eq 2 ] || exit 2
printf '{"type":"match","data":{"path":{"text":"%s"},"lines":{"text":"needle"},"line_number":1}}\n' "$2"
`
	exe := filepath.Join(dir, "rg")
	must(t, os.WriteFile(exe, []byte(script), 0700))
	verify("system-rg")
	must(t, os.WriteFile(exe, []byte("#!/bin/sh\nexit 2\n"), 0700))
	verify("go")
}
