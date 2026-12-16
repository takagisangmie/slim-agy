//go:build !windows

package overlay

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestUnixCacheAndNoWindowsPayloads(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "custom-cache"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "unused"))
	base, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := cacheDir("", "bin")
	if err != nil || dir != filepath.Join(base, "agy-clone", "bin") {
		t.Fatal(dir, err)
	}
	if _, err := ExtractBinary("rg", ""); !errors.Is(err, ErrUnavailable) {
		t.Fatal("unexpected Windows binary", err)
	}
	if _, err := ExtractZip("python", ""); !errors.Is(err, ErrUnavailable) {
		t.Fatal("unexpected Windows Python", err)
	}
}
