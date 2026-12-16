//go:build windows

package tests

import (
	"agy/internal/provider"
	"agy/internal/security"
	"agy/internal/tools"
	"bufio"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	slowCommand    = "Start-Sleep -Milliseconds 850; 'complete'"
	longCommand    = "'x' * 10000; 'tail-ok'"
	timeoutCommand = "Start-Sleep 30"
	inputCommand   = "$v=[Console]::ReadLine(); 'reply-' + $v; Start-Sleep 30"
)

func TestWindowsJobTree(t *testing.T) {
	t.Run("preferred", verifyWindowsJobTree)
	t.Run("windows-powershell", func(t *testing.T) {
		t.Setenv("PATH", windowsOnly)
		check(t, strings.EqualFold(filepath.Base(tools.ShellPath()), "powershell.exe"), tools.ShellPath())
		verifyWindowsJobTree(t)
	})
}
func verifyWindowsJobTree(t *testing.T) {
	check(t, security.JobFlags == 0x2000, "job limit flags")
	j, e := security.NewJob()
	must(t, e)
	cmd := tools.Shell(`$p=Start-Process -WindowStyle Hidden -FilePath ([Diagnostics.Process]::GetCurrentProcess().MainModule.FileName) -ArgumentList '-NoProfile','-Command','Start-Sleep 60' -PassThru; Write-Output $p.Id; Start-Sleep 60`)
	pipe, e := cmd.StdoutPipe()
	must(t, e)
	must(t, j.Start(cmd))
	var once sync.Once
	closeJob := func() { once.Do(func() { must(t, j.Close()) }) }
	defer closeJob()
	timer := time.AfterFunc(10*time.Second, closeJob)
	defer timer.Stop()
	line, e := bufio.NewReader(pipe).ReadString('\n')
	must(t, e)
	pid, e := strconv.Atoi(strings.TrimSpace(line))
	must(t, e)
	child, e := syscall.OpenProcess(syscall.SYNCHRONIZE, false, uint32(pid))
	must(t, e)
	defer syscall.CloseHandle(child)
	status, e := syscall.WaitForSingleObject(child, 0)
	must(t, e)
	check(t, status == syscall.WAIT_TIMEOUT, "child not running")
	parent, e := syscall.OpenProcess(syscall.SYNCHRONIZE, false, uint32(cmd.Process.Pid))
	must(t, e)
	defer syscall.CloseHandle(parent)
	status, e = syscall.WaitForSingleObject(parent, 0)
	must(t, e)
	check(t, status == syscall.WAIT_TIMEOUT, "parent not running")
	closeJob()
	for label, h := range map[string]syscall.Handle{"parent": parent, "child": child} {
		status, e = syscall.WaitForSingleObject(h, 5000)
		must(t, e)
		check(t, status == syscall.WAIT_OBJECT_0, label, "survived", pid)
	}
	_ = cmd.Wait()
	t.Log("PSEC exports available", security.PSECAvailable())
}
func testPython(t *testing.T) string {
	t.Helper()
	py, e := exec.LookPath("python")
	if e != nil {
		// Exercise the same explicit interpreter path even on a build host
		// with only Go and the two distribution assets installed.
		s := packedCLI(t)
		srv := mock(t, func(i int, _ provider.Request) provider.Block {
			if i == 1 {
				return call("run_workflow", `{"Script":"print(42)","Sync":true}`)
			}
			return message("done")
		})
		check(t, strings.Contains(s.run(t, srv.URL), "42"), "embedded workflow failed")
		py = filepath.Join(s.cache, "agy-clone", "python", s.entries[1].SHA256[:16], "python.exe")
	}
	return py
}
