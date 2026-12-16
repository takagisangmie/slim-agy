package app

import (
	"agy/internal/cascade"
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

// POSIX mode 0600 alone does not restrict the Windows DACL. Protect the
// staging file from creation, then atomically rename it within the same directory.
func savePrivate(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	token, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		return err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return err
	}
	sid, err := user.User.Sid.String()
	if err != nil {
		return err
	}
	sddl, err := syscall.UTF16PtrFromString("D:P(A;;FA;;;" + sid + ")")
	if err != nil {
		return err
	}
	var sa syscall.SecurityAttributes
	sa.Length = uint32(unsafe.Sizeof(sa))
	convert := syscall.NewLazyDLL("advapi32.dll").NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
	ok, _, err := convert.Call(uintptr(unsafe.Pointer(sddl)), 1, uintptr(unsafe.Pointer(&sa.SecurityDescriptor)), 0)
	if ok == 0 {
		return err
	}
	defer syscall.LocalFree(syscall.Handle(sa.SecurityDescriptor))
	temp := filepath.Join(dir, ".auth-"+cascade.ID())
	name, err := syscall.UTF16PtrFromString(temp)
	if err != nil {
		return err
	}
	handle, err := syscall.CreateFile(name, syscall.GENERIC_WRITE, 0, &sa, syscall.CREATE_NEW, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(handle), temp)
	defer os.Remove(temp)
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(temp, path)
}

func readKey(in io.Reader, sc *bufio.Scanner, out io.Writer) (string, error) {
	if f, ok := in.(*os.File); ok {
		var mode uint32
		h := f.Fd()
		if syscall.GetConsoleMode(syscall.Handle(h), &mode) == nil {
			const echo = 0x4
			set := syscall.NewLazyDLL("kernel32.dll").NewProc("SetConsoleMode")
			if ok, _, err := set.Call(h, uintptr(mode&^echo)); ok == 0 {
				return "", err
			}
			defer set.Call(h, uintptr(mode))
			fmt.Fprint(out, "API key> ")
			defer fmt.Fprintln(out)
		}
	}
	if !sc.Scan() || sc.Text() == "" {
		return "", errors.New("missing API key")
	}
	return sc.Text(), nil
}
