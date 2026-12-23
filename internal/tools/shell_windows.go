package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const shellDescription = "Run PowerShell (cmd if PowerShell is absent)."

var pythonNames = []string{"python.exe", "py.exe"}

func ShellPath() string {
	if pwsh, err := exec.LookPath("pwsh.exe"); err == nil {
		return pwsh
	}
	system := filepath.Join(os.Getenv("SystemRoot"), "System32")
	ps := filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe")
	if filepath.IsAbs(ps) {
		if st, e := os.Stat(ps); e == nil && st.Mode().IsRegular() {
			return ps
		}
	}
	if filepath.IsAbs(system) {
		return filepath.Join(system, "cmd.exe")
	}
	return "cmd.exe"
}
func Shell(line string) *exec.Cmd {
	shell := ShellPath()
	if strings.EqualFold(filepath.Base(shell), "cmd.exe") {
		return exec.Command(shell, "/d", "/s", "/c", "chcp 65001 >nul && "+line)
	}
	// Job.Start uses CREATE_NO_WINDOW. Its console can still be CP936 even
	// when the parent is UTF-8. Both pwsh and Windows PowerShell use this
	// encoding for redirected output and their own child process pipes.
	line = "$OutputEncoding = [Console]::InputEncoding = [Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false)\n" + line
	if strings.EqualFold(filepath.Base(shell), "powershell.exe") {
		line += "\nif (-not $?) { if ($LASTEXITCODE) { exit $LASTEXITCODE }; exit 1 }"
	}
	return exec.Command(shell, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", line)
}
