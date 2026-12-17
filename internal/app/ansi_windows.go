package app

import (
	"os"
	"syscall"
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
	set := syscall.NewLazyDLL("kernel32.dll").NewProc("SetConsoleMode")
	if ok, _, _ := set.Call(h, uintptr(mode|4)); ok == 0 {
		return false, noop
	}
	return true, func() { set.Call(h, uintptr(mode)) }
}
