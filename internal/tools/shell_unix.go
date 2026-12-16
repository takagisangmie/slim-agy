//go:build !windows

package tools

import "os/exec"

const shellDescription = "Run bash -c, falling back to sh -c."

var pythonNames = []string{"python3", "python"}

func ShellPath() string {
	for _, name := range []string{"bash", "sh"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	return "/bin/sh"
}
func Shell(line string) *exec.Cmd {
	return exec.Command(ShellPath(), "-c", line)
}
