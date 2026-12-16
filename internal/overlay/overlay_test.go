//go:build windows

package overlay

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestAbsentAndMalformedManifest(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "fixture-")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err = f.WriteString("ordinary executable without overlay"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = read(f, "python"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("ordinary binary %v", err)
	}
	if err = binary.Write(f, binary.LittleEndian, ^uint64(0)); err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString(Magic); err != nil {
		t.Fatal(err)
	}
	if _, err = Manifest(f); err == nil {
		t.Fatal("accepted overflowing length")
	}
}

func TestZipEntryPolicy(t *testing.T) {
	for _, name := range []string{"..", "x/../a", "../escape", "/absolute", "C:/outside", "a\\..\\b", "//share/file", "name:stream", "NUL", "foo./file", "folder//file", "./dot"} {
		f := &zip.File{FileHeader: zip.FileHeader{Name: name}}
		if _, err := entryPath(f); err == nil {
			t.Errorf("accepted %q", name)
		}
	}
	link := &zip.File{FileHeader: zip.FileHeader{Name: "linked-file"}}
	link.SetMode(os.ModeSymlink | 0777)
	if _, err := entryPath(link); err == nil {
		t.Error("accepted symlink")
	}
}

func TestZipPublishAndReuse(t *testing.T) {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, name := range []string{"python.exe", "lib/module.py"} {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte("verified")); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err = visitZip(zr, dir, true); err != nil {
		t.Fatal(err)
	}
	if err = visitZip(zr, dir, false); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "unexpected.py"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = visitZip(zr, dir, false); err == nil {
		t.Error("unexpected file accepted")
	}
}
