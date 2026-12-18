//go:build !windows

package app

import (
	"os"
	"syscall"
)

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
