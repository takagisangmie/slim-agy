package security

import (
	"errors"
	"strings"
	"syscall"
	"unsafe"
)

var finalPath = kernel.NewProc("GetFinalPathNameByHandleW")

// PhysicalPath resolves all parent reparse points, including NTFS junctions
// that can appear as irregular directories rather than symbolic links.
func PhysicalPath(path string) (string, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	h, err := syscall.CreateFile(p, 0, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", err
	}
	defer syscall.CloseHandle(h)
	for size := uintptr(512); size <= 32768; {
		buf := make([]uint16, size)
		n, _, e := finalPath.Call(uintptr(h), uintptr(unsafe.Pointer(&buf[0])), size, 0)
		if n == 0 {
			return "", e
		}
		if n >= size {
			size = n + 1
			continue
		}
		name := syscall.UTF16ToString(buf[:n])
		if unc, ok := strings.CutPrefix(name, `\\?\UNC\`); ok {
			return `\\` + unc, nil
		}
		return strings.TrimPrefix(name, `\\?\`), nil
	}
	return "", errors.New("resolved path too long")
}
