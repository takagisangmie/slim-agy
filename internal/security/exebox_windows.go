package security

import (
	"errors"
	"os/exec"
	"syscall"
	"unsafe"
)

const JobFlags = 0x2000

var kernel = syscall.NewLazyDLL("kernel32.dll")

func PSECAvailable() bool {
	for _, n := range []string{"CreateProcessSecurityEnvironment", "CloseProcessSecurityEnvironment", "QueryProcessSecurityEnvironmentSupport"} {
		if kernel.NewProc(n).Find() != nil {
			return false
		}
	}
	return true
}

type jobLimits struct {
	ProcessTime, JobTime int64
	LimitFlags           uint32
	MinWS, MaxWS         uintptr
	Active               uint32
	Affinity             uintptr
	Priority, Scheduling uint32
	IO                   [6]uint64
	Memory               [4]uintptr
}
type Job struct{ Handle syscall.Handle }

func (j *Job) Close() error { return syscall.CloseHandle(j.Handle) }
func NewJob() (*Job, error) {
	h, _, e := kernel.NewProc("CreateJobObjectW").Call(0, 0)
	if h == 0 {
		return nil, e
	}
	limits := jobLimits{LimitFlags: JobFlags}
	ok, _, e := kernel.NewProc("SetInformationJobObject").Call(h, 9, uintptr(unsafe.Pointer(&limits)), unsafe.Sizeof(limits))
	j := &Job{syscall.Handle(h)}
	if ok == 0 {
		j.Close()
		return nil, e
	}
	return j, nil
}

type threadEntry struct {
	Size, Usage, ID, Owner uint32
	Base, Delta            int32
	Flags                  uint32
}

func resume(pid uint32) error {
	snap, e := syscall.CreateToolhelp32Snapshot(4, 0)
	if e != nil {
		return e
	}
	defer syscall.CloseHandle(snap)
	var ent threadEntry
	ent.Size = uint32(unsafe.Sizeof(ent))
	next := kernel.NewProc("Thread32First")
	for {
		ok, _, e := next.Call(uintptr(snap), uintptr(unsafe.Pointer(&ent)))
		if ok == 0 {
			return e
		}
		if ent.Owner == pid {
			th, _, e := kernel.NewProc("OpenThread").Call(2, 0, uintptr(ent.ID))
			if th == 0 {
				return e
			}
			defer syscall.CloseHandle(syscall.Handle(th))
			n, _, e := kernel.NewProc("ResumeThread").Call(th)
			if uint32(n) == 0xffffffff {
				return e
			}
			return nil
		}
		next = kernel.NewProc("Thread32Next")
	}
}

// Start suspended so even a very short-lived parent cannot escape before assignment.
func (j *Job) Start(cmd *exec.Cmd) error {
	if j == nil {
		return errors.New("missing job")
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 4 | 0x08000000, HideWindow: true}
	if e := cmd.Start(); e != nil {
		return e
	}
	pid := uint32(cmd.Process.Pid)
	h, e := syscall.OpenProcess(0x101, false, pid)
	if e == nil {
		defer syscall.CloseHandle(h)
		ok, _, err := kernel.NewProc("AssignProcessToJobObject").Call(uintptr(j.Handle), uintptr(h))
		if ok == 0 {
			e = err
		} else {
			e = resume(pid)
		}
	}
	if e != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
	return e
}
