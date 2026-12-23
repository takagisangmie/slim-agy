package tests

import (
	"agy/internal/provider"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
	"unsafe"
)

var consoleDLL = syscall.NewLazyDLL("kernel32.dll")

func page(which string) uintptr {
	n, _, _ := consoleDLL.NewProc("GetConsole" + which + "CP").Call()
	return n
}
func modes() (uint32, uint32) {
	var in, out uint32
	syscall.GetConsoleMode(syscall.Handle(os.Stdin.Fd()), &in)
	syscall.GetConsoleMode(syscall.Handle(os.Stdout.Fd()), &out)
	return in, out
}

// This test process is the shell's parent inside a real pseudoconsole.
// Observe shared console state without redirecting the CLI's standard handles.
func consoleHost(t *testing.T, shell string) {
	// The outer test runner may have inherited redirected handles. Bind the
	// child shell to its own console devices, never to the runner's pipes.
	var err error
	os.Stdin, err = os.OpenFile("CONIN$", os.O_RDWR, 0)
	must(t, err)
	os.Stdout, err = os.OpenFile("CONOUT$", os.O_RDWR, 0)
	must(t, err)
	os.Stderr = os.Stdout
	for _, which := range []string{"", "Output"} {
		if ok, _, err := consoleDLL.NewProc("SetConsole" + which + "CP").Call(936); ok == 0 {
			t.Fatal(err)
		}
	}
	// cmd.exe disables mouse reporting for its child, so establish the same
	// state as an interactive cmd prompt before comparing restored modes.
	if shell == "cmd.exe" {
		m, _ := modes()
		consoleDLL.NewProc("SetConsoleMode").Call(os.Stdin.Fd(), uintptr(m&^0x10))
	}
	in, out := modes()
	fmt.Printf("BASE=%d/%d modes=%x/%x\n", page(""), page("Output"), in, out)
	cmd := exec.Command("cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /d /q /c ""%AGY_CLONE_BIN%""`}
	if shell == "direct" {
		cmd = exec.Command(binary)
	} else if shell != "cmd.exe" {
		cmd = exec.Command(shell, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", `chcp.com 936 > $null; & $env:AGY_CLONE_BIN; exit $LASTEXITCODE`)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	must(t, cmd.Start())
	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	var input, output uintptr
	samples := 0
	attached := consoleDLL.NewProc("GetConsoleProcessList")
	var pids [16]uint32
	for {
		select {
		case err := <-wait:
			i, o := modes()
			n, _, _ := attached.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
			fmt.Printf("\nACTIVE=%d/%d EXIT=%d/%d modes=%x/%x restored=%v samples=%d attached=%d\n", input, output, page(""), page("Output"), i, o, i == in && o == out, samples, n)
			must(t, err)
			return
		case <-tick.C:
			if mode, _ := modes(); mode&0x200 != 0 && mode&7 == 0 {
				// A turn may finish between reading the mode and reading the
				// two pages. Count only samples taken wholly in raw mode.
				a, b := page(""), page("Output")
				if after, _ := modes(); after == mode {
					samples++
					input, output = a, b
					if a != 65001 || b != 65001 {
						t.Errorf("active code pages %d/%d", a, b)
					}
				}
			}
		}
	}
}

type consoleSession struct {
	t       *testing.T
	input   *os.File
	process syscall.Handle
	mu      sync.Mutex
	output  bytes.Buffer
	cursor  int
}

var vtControl = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[=>])`)

func (c *consoleSession) capture() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.output.String()
}
func (c *consoleSession) send(s string) {
	c.t.Helper()
	_, err := io.WriteString(c.input, s)
	must(c.t, err)
}
func (c *consoleSession) until(want string) string {
	c.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		s := c.capture()
		plain := vtControl.ReplaceAllString(s, "")
		if len(plain) >= c.cursor {
			if i := strings.Index(plain[c.cursor:], want); i >= 0 {
				end := c.cursor + i + len(want)
				got := plain[c.cursor:end]
				c.cursor = end
				return got
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	s := c.capture()
	c.t.Fatalf("timeout waiting for %q, VT tail %q", want, s[max(0, len(s)-1600):])
	return ""
}

func startConsole(t *testing.T, root, base, shell string, noKey bool) *consoleSession {
	t.Helper()
	for _, entry := range cli(root, base).Env {
		key, v, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "AGY_") || strings.HasPrefix(key, "ANTHROPIC_") || key == "USERPROFILE" || key == "HOME" || key == "APPDATA" {
			t.Setenv(key, v)
		}
	}
	for _, k := range []string{"OPENAI_API_KEY", "DEEPSEEK_API_KEY", "AGY_NO_STATUS", "NO_COLOR"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	t.Setenv("TERM", "xterm-256color")
	if noKey {
		t.Setenv("ANTHROPIC_API_KEY", "")
		t.Setenv("AGY_PROVIDER", "")
		t.Setenv("ANTHROPIC_BASE_URL", "")
		t.Setenv("ANTHROPIC_MODEL", "")
	}
	t.Setenv("AGY_TEST_CONSOLE_HOST", shell)
	t.Setenv("AGY_CLONE_BIN", binary)
	exe, err := os.Executable()
	must(t, err)
	create := consoleDLL.NewProc("CreatePseudoConsole")
	must(t, create.Find())
	reader, send, err := os.Pipe()
	must(t, err)
	defer reader.Close()
	receive, writer, err := os.Pipe()
	must(t, err)
	defer writer.Close()
	var pc uintptr
	if hr, _, _ := create.Call(160|50<<16, reader.Fd(), writer.Fd(), 0, uintptr(unsafe.Pointer(&pc))); hr != 0 {
		t.Fatalf("CreatePseudoConsole HRESULT %#x", hr)
	}
	c := &consoleSession{t: t, input: send}
	drain := make(chan struct{})
	go func() {
		defer close(drain)
		var b [8192]byte
		for {
			n, err := receive.Read(b[:])
			c.mu.Lock()
			c.output.Write(b[:n])
			c.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		send.Close()
		consoleDLL.NewProc("ClosePseudoConsole").Call(pc)
		receive.Close()
		<-drain
		if c.process != 0 {
			syscall.WaitForSingleObject(c.process, 5000)
			syscall.CloseHandle(c.process)
		}
	})
	init := consoleDLL.NewProc("InitializeProcThreadAttributeList")
	var size uintptr
	init.Call(0, 1, 0, uintptr(unsafe.Pointer(&size)))
	list := make([]byte, size)
	ptr := &list[0]
	if ok, _, err := init.Call(uintptr(unsafe.Pointer(ptr)), 1, 0, uintptr(unsafe.Pointer(&size))); ok == 0 {
		t.Fatal(err)
	}
	defer consoleDLL.NewProc("DeleteProcThreadAttributeList").Call(uintptr(unsafe.Pointer(ptr)))
	const pseudoConsoleAttribute = 0x20016
	if ok, _, err := consoleDLL.NewProc("UpdateProcThreadAttribute").Call(uintptr(unsafe.Pointer(ptr)), 0, pseudoConsoleAttribute, pc, unsafe.Sizeof(pc), 0, 0); ok == 0 {
		t.Fatal(err)
	}
	var si struct {
		syscall.StartupInfo
		Attributes *byte
	}
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Attributes = ptr
	var pi syscall.ProcessInformation
	cmd, err := syscall.UTF16PtrFromString(syscall.EscapeArg(exe) + " -test.run=^TestConsole936$")
	must(t, err)
	dir, err := syscall.UTF16PtrFromString(root)
	must(t, err)
	const extendedStartupInfoPresent = 0x80000
	must(t, syscall.CreateProcess(nil, cmd, nil, nil, false, extendedStartupInfoPresent, nil, dir, &si.StartupInfo, &pi))
	runtime.KeepAlive(list)
	syscall.CloseHandle(pi.Thread)
	c.process = pi.Process
	return c
}
func (c *consoleSession) finish() {
	c.t.Helper()
	c.send("/exit\r")
	state, err := syscall.WaitForSingleObject(c.process, 8000)
	if err != nil || state != syscall.WAIT_OBJECT_0 {
		c.t.Fatal("shell did not exit", state, err, c.capture())
	}
	var code uint32
	must(c.t, syscall.GetExitCodeProcess(c.process, &code))
	c.until("attached=")
	raw := c.capture()
	s := vtControl.ReplaceAllString(raw, "")
	c.t.Logf("console exit %d %s", code, strings.TrimSpace(s[max(0, strings.LastIndex(s, "ACTIVE=")):]))
	if code != 0 || !strings.Contains(s, "BASE=936/936") || !strings.Contains(s, "ACTIVE=65001/65001 EXIT=936/936") || !strings.Contains(s, "restored=true") || !strings.Contains(s, "attached=1") {
		c.t.Errorf("console state or exit incorrect: %q", s[max(0, len(s)-250):])
	}
	if !utf8.ValidString(raw) || !strings.Contains(raw, "\x1b[?2004l") || strings.ContainsAny(s, "\x1b�") || strings.Contains(s, "鈻") || strings.Contains(s, "鈹€") {
		c.t.Error("control leak or corrupt terminal output", s)
	}
}

func TestConsole936(t *testing.T) {
	if shell := os.Getenv("AGY_TEST_CONSOLE_HOST"); shell != "" {
		consoleHost(t, shell)
		return
	}
	t.Run("unconfigured", func(t *testing.T) {
		c := startConsole(t, t.TempDir(), "", "direct", true)
		startup := c.until("agy>")
		if !strings.Contains(startup, "/login") || !strings.Contains(startup, "ANTHROPIC_API_KEY") {
			t.Error("no setup guidance", startup)
		}
		c.send("before login\r")
		c.until("No API key")
		c.until("agy>")
		c.send("/help\r")
		c.until("Use @path")
		c.until("agy>")
		c.finish()
	})
	for _, shell := range []string{"cmd.exe", "pwsh.exe"} {
		if _, err := exec.LookPath(shell); err != nil {
			shell = "powershell.exe"
		}
		t.Run(shell, func(t *testing.T) {
			root := t.TempDir()
			if git, err := exec.LookPath("git.exe"); err == nil {
				init := exec.Command(git, "init", "--quiet", root)
				must(t, init.Run())
				defer func() {
					status := exec.Command(git, "-C", root, "status", "--porcelain")
					b, err := status.Output()
					must(t, err)
					if len(b) != 0 {
						t.Errorf("dirty repository %s", b)
					}
				}()
			}
			file := fixture(t, root, "中文.txt", "文档内容")
			defer os.Remove(file)
			var count atomic.Int32
			const answer = "Hello 你好世界 ── ✔"
			srv := mock(t, func(i int, r provider.Request) provider.Block {
				count.Add(1)
				last := r.Messages[len(r.Messages)-1].Content[0]
				t.Logf("SSE #%d %.52q %.96q", i, last.Text, last.Content)
				switch i {
				case 1:
					if last.Text != "Hello 你好世界" {
						t.Errorf("edited prompt %q", last.Text)
					}
				case 2:
					if last.Text != "第一行\n第二行" {
						t.Errorf("paste %q", last.Text)
					}
				case 3:
					return call("read_file", `{"Path":"中文.txt"}`)
				case 4:
					if last.IsError || !strings.Contains(last.Content, "文档内容") {
						t.Error(last)
					}
					return call("run_command", `{"CommandLine":"echo 命令成功","Sync":true}`)
				case 5:
					if last.IsError || !strings.Contains(last.Content, "命令成功") {
						t.Error(last)
					}
				case 6, 8:
					return call("run_command", `{"CommandLine":"echo original","Sync":true}`)
				case 7:
					if !last.IsError || !strings.Contains(last.Content, "拒绝") {
						t.Error(last)
					}
				case 9:
					if last.IsError || !strings.Contains(last.Content, "编辑成功") {
						t.Error(last)
					}
				case 10:
					if !strings.Contains(last.Text, "进度") {
						t.Error("compact focus lost")
					}
				case 12:
					return call("run_command", `{"CommandLine":"echo cancel-now","Sync":true}`)
				case 11:
					if last.Text != "after" {
						t.Error("unexpected next request", last.Text)
					}
				default:
					t.Errorf("extra turn %d", i)
				}
				return message(answer)
			})
			stopped := make(chan struct{}, 2)
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				var q provider.Request
				if err := json.Unmarshal(b, &q); err != nil || len(q.Messages) == 0 {
					t.Error("bad request", err)
					w.WriteHeader(400)
					return
				}
				if q.Messages[len(q.Messages)-1].Content[0].Text != "stream" {
					r.Body = io.NopCloser(bytes.NewReader(b))
					srv.Config.Handler.ServeHTTP(w, r)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"正在生成 streaming longer text\"}}\n\n")
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
					stopped <- struct{}{}
				case <-time.After(12 * time.Second):
					t.Error("stream not cancelled")
				}
			}))
			t.Cleanup(gateway.Close)
			c := startConsole(t, root, gateway.URL, shell, false)
			t.Logf("startup %q", c.until("agy>"))
			round := func(input, want string) {
				t.Helper()
				c.send(input + "\r")
				c.until(want)
				c.until("agy>")
			}
			round("Hello 你好世错\x7f界", answer)
			round("/he\t", "Use @path")
			round("\x1b[A", "Use @path")
			round("\x1b[200~第一行\r\n第二行\x1b[201~", answer)
			c.send("tools\r")
			c.until("read_file")
			c.until("[n reason] deny >")
			round("y", answer)
			c.send("deny\r")
			c.until("[n reason] deny >")
			round("n 拒绝", answer)
			c.send("edit\r")
			c.until("[n reason] deny >")
			c.send("e\r")
			c.until("New command or JSON arguments>")
			c.send("echo 编辑成功\r")
			c.until("[n reason] deny >")
			round("y", answer)
			for _, v := range [][2]string{{"/help", "Use @path"}, {"/model", "mock"}, {"/status", "session="}, {"/mode", "accept-edits"}, {"/diff", "No file changes"}, {"/compact 进度", "Compacted messages"}, {"/usage", "Tokens  input"}} {
				round(v[0], v[1])
				t.Log("commands", v[0], "OK")
			}
			c.send("!echo should-not-run\x1b")
			time.Sleep(90 * time.Millisecond)
			round("/diff", "No file changes")
			c.send("discard\x03")
			c.until("agy>")
			for _, key := range []string{"\x1b", "\x03"} {
				c.send("stream\r")
				c.until("正在生成")
				if key == "\x03" {
					c.send("draft")
				}
				c.send(key)
				c.until("agy>")
				select {
				case <-stopped:
				case <-time.After(2 * time.Second):
					t.Error("server still connected")
				}
			}
			round("after", answer)
			c.send("!echo 本地输出\r")
			c.until("DONE")
			c.until("本地输出")
			c.until("agy>")
			c.send("@中\t")
			c.until("@中文.txt")
			c.send("\x03")
			c.until("agy>")
			if shell == "cmd.exe" {
				// Verify the real process handle signals on Ctrl+C, not just
				// that the prompt redraws while the shell keeps sleeping.
				marker := filepath.Join(root, "console.pid")
				defer os.Remove(marker)
				c.send("![IO.File]::WriteAllText($PWD.Path+'\\console.pid',[string]$PID); Start-Sleep 60\r")
				var pid uint32
				deadline := time.Now().Add(35 * time.Second)
				for pid == 0 && time.Now().Before(deadline) {
					if data, err := os.ReadFile(marker); err == nil {
						fmt.Sscan(string(data), &pid)
					}
					time.Sleep(25 * time.Millisecond)
				}
				if pid == 0 {
					s := c.capture()
					t.Fatalf("test command did not start, VT tail: %q", s[max(0, len(s)-700):])
				}
				proc, err := syscall.OpenProcess(syscall.SYNCHRONIZE, false, pid)
				must(t, err)
				defer syscall.CloseHandle(proc)
				c.send("\x03")
				c.until("agy>")
				state, err := syscall.WaitForSingleObject(proc, 5000)
				if err != nil || state != syscall.WAIT_OBJECT_0 {
					t.Fatal("command process survived interrupt", pid, state, err)
				}
				t.Logf("shell process %d terminated after interrupt", pid)
			}
			c.send("cancel-approval\r")
			c.until("[n reason] deny >")
			c.send("\x03")
			c.until("agy>")
			round("/diff", "No file changes")
			c.finish()
			if count.Load() != 12 {
				t.Error(count.Load())
			}
			if _, err := os.Stat(filepath.Join(root, ".agy-clone")); !os.IsNotExist(err) {
				t.Error("polluted workspace")
			}
		})
	}
}
