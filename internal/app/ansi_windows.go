package app

import (
	"os"
	"syscall"
	"time"
	"unsafe"
)

var (
	kernel    = syscall.NewLazyDLL("kernel32.dll")
	peekInput = kernel.NewProc("PeekConsoleInputW")
	peekPipe  = kernel.NewProc("PeekNamedPipe")
	setMode   = kernel.NewProc("SetConsoleMode")
)

func enableANSI(f *os.File) (bool, func()) {
	var mode uint32
	h := f.Fd()
	noop := func() {}
	if syscall.GetConsoleMode(syscall.Handle(h), &mode) != nil {
		return false, noop
	}
	if mode&4 != 0 {
		return true, noop
	}
	if ok, _, _ := setMode.Call(h, uintptr(mode|4)); ok == 0 {
		return false, noop
	}
	return true, func() { setMode.Call(h, uintptr(mode)) }
}

func inputMode(f *os.File) (func(), bool) {
	h := f.Fd()
	var mode uint32
	if syscall.GetConsoleMode(syscall.Handle(h), &mode) != nil {
		return nil, false
	}
	// Virtual terminal input, with line processing and echo handled by us.
	if ok, _, _ := setMode.Call(h, uintptr((mode&^7)|0x200)); ok == 0 {
		return nil, false
	}
	return func() { setMode.Call(h, uintptr(mode)) }, true
}

// Some ConPTY hosts consume CSI 200~/201~ even with VT input enabled.
// Peek for a short burst of key-down events without a second console reader.
// A pending LF alone is the second half of CRLF, not a new line of text.
func pendingPaste(f *os.File) func(bool) bool {
	return consoleReady(f, peekInput, 220*time.Millisecond)
}

func inputReady(f *os.File, tty bool) bool {
	if tty {
		return consoleReady(f, peekInput, 0)(false)
	}
	var available uint32
	ok, _, _ := peekPipe.Call(f.Fd(), 0, 0, 0, uintptr(unsafe.Pointer(&available)), 0)
	return ok != 0 && available > 0
}
func consoleReady(f *os.File, peek *syscall.LazyProc, wait time.Duration) func(bool) bool {
	return func(skipLF bool) bool {
		deadline := time.Now().Add(wait)
		for {
			var events [64]struct {
				Kind, Down              uint32
				Repeat, Key, Scan, Char uint16
				Flags                   uint32
			}
			var n uint32
			ok, _, _ := peek.Call(f.Fd(), uintptr(unsafe.Pointer(&events[0])), uintptr(len(events)), uintptr(unsafe.Pointer(&n)))
			if ok == 0 {
				return false
			}
			skip := skipLF
			for _, event := range events[:n] {
				if event.Kind&0xffff != 1 || event.Down == 0 || event.Char == 0 {
					continue
				}
				if skip && event.Char == '\n' {
					skip = false
					continue
				}
				return true
			}
			if time.Now().After(deadline) {
				return false
			}
			time.Sleep(6 * time.Millisecond)
		}
	}
}
