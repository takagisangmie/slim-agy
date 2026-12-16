//go:build !windows

package security

import (
	"errors"
	"os/exec"
	"sync"
	"syscall"
)

func PSECAvailable() bool { return false }

// Each command owns a fresh process group. Closing it also terminates children
// that still hold the output pipe after the original shell has exited.
type Job struct {
	mu     sync.Mutex
	pgid   int
	closed bool
}

func NewJob() (*Job, error) { return &Job{}, nil }

func (j *Job) Start(cmd *exec.Cmd) error {
	if j == nil {
		return errors.New("missing job")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed || j.pgid != 0 {
		return errors.New("job already started or closed")
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	j.pgid = cmd.Process.Pid
	return nil
}

func (j *Job) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed || j.pgid <= 0 {
		j.closed = true
		return nil
	}
	err := syscall.Kill(-j.pgid, syscall.SIGKILL)
	if err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	j.closed = true
	return nil
}
