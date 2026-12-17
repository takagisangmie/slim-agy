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
