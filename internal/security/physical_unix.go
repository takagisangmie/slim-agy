//go:build !windows

package security

import "path/filepath"

func PhysicalPath(path string) (string, error) { return filepath.EvalSymlinks(path) }
