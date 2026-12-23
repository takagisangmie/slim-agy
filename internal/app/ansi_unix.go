//go:build !windows

package app

import (
	"io"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

func consoleUTF8(...any) func() { return func() {} }

func consoleLine(io.Writer) func() bool { return nil }

func enableANSI(f *os.File) (bool, func()) {
	var mode syscall.Termios
	return terminalMode(f.Fd(), readTermios, &mode) == nil, func() {}
}

func inputMode(f *os.File) (func(), bool) {
	var mode syscall.Termios
	fd := f.Fd()
	if terminalMode(fd, readTermios, &mode) != nil {
		return nil, false
	}
	raw := mode
	raw.Lflag &^= syscall.ICANON | syscall.ECHO | syscall.ISIG
	raw.Iflag &^= syscall.ICRNL | syscall.INLCR | syscall.IGNCR
	raw.Cc[syscall.VMIN] = 1
	raw.Cc[syscall.VTIME] = 0
	if terminalMode(fd, writeTermios, &raw) != nil {
		return nil, false
	}
	return func() { _ = terminalMode(fd, writeTermios, &mode) }, true
}
func pendingPaste(*os.File) func(bool) bool { return nil }

func inputReady(f *os.File, _ bool) bool {
	// FIONREAD for Linux and Darwin.
	code := uintptr(0x541b)
	if runtime.GOOS == "darwin" {
		code = 0x4004667f
	}
	var n int32
	_, _, err := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), code, uintptr(unsafe.Pointer(&n)))
	return err == 0 && n > 0
}
