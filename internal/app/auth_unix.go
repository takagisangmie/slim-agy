//go:build !windows

package app

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

func savePrivate(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	// authPath rejects links. Recheck the directory before changing its mode.
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return errors.New("invalid auth directory")
	}
	if err = os.Chmod(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".auth-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func terminalMode(fd, request uintptr, mode *syscall.Termios) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, request, uintptr(unsafe.Pointer(mode)))
	if errno != 0 {
		return errno
	}
	return nil
}

func readKey(in io.Reader, sc *bufio.Scanner, out io.Writer) (string, error) {
	if f, ok := in.(*os.File); ok {
		var saved syscall.Termios
		fd := f.Fd()
		err := terminalMode(fd, readTermios, &saved)
		if err == nil {
			hidden := saved
			hidden.Lflag &^= syscall.ECHO
			if err = terminalMode(fd, writeTermios, &hidden); err != nil {
				return "", err
			}
			defer terminalMode(fd, writeTermios, &saved)
			fmt.Fprint(out, "API key> ")
			defer fmt.Fprintln(out)
		} else if !errors.Is(err, syscall.ENOTTY) {
			return "", err
		}
	}
	if !sc.Scan() || sc.Text() == "" {
		if err := sc.Err(); err != nil {
			return "", err
		}
		return "", errors.New("missing API key")
	}
	return sc.Text(), nil
}
