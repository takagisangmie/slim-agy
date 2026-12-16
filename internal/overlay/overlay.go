// Package overlay stores two pinned upstream distributions after the Windows PE.
// The last 16 bytes are a little-endian uint64 JSON length and ASCII magic.
package overlay

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const Magic = "AGYOVL01"
const TrailerSize = 16

var ErrUnavailable = errors.New("embedded runtime unavailable")

type Entry struct {
	Name   string `json:"name"`
	Offset int64  `json:"offset"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type Asset struct {
	Name, File string
	Size       int64
	SHA256     string
}

func Assets() []Asset {
	return []Asset{
		{"rg", "rg.exe", 4074496, "a140ac0ec5346e6aa59e13bdb09f001237632bafcede54c13b885e08efcecf64"},
		{"python", "python-3.13.3-embed-amd64.zip", 10885425, "59ff76e16e6597de47474fb22be69e7191a89116910d728ab735079b078e52db"},
	}
}
func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

// Manifest returns no entries for an ordinary Go executable. An invalid
// manifest on a tagged file is an integrity error, not an absent runtime.
func Manifest(f *os.File) ([]Entry, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	end := st.Size() - TrailerSize
	if end < 0 {
		return nil, nil
	}
	var trailer [TrailerSize]byte
	if _, err = f.ReadAt(trailer[:], end); err != nil {
		return nil, err
	}
	if string(trailer[8:]) != Magic {
		return nil, nil
	}
	n := binary.LittleEndian.Uint64(trailer[:8])
	if n == 0 || n > 65536 || n > uint64(end) {
		return nil, errors.New("invalid overlay manifest length")
	}
	b := make([]byte, n)
	start := end - int64(n)
	if _, err = f.ReadAt(b, start); err != nil {
		return nil, err
	}
	var items []Entry
	assets := Assets()
	if json.Unmarshal(b, &items) != nil || len(items) != len(assets) {
		return nil, errors.New("invalid overlay manifest")
	}
	// Validate backwards so untrusted sizes and offsets cannot overflow.
	for i := len(items) - 1; i >= 0; i-- {
		item, want := items[i], assets[i]
		if item.Name != want.Name || item.Size != want.Size || item.SHA256 != want.SHA256 || item.Offset <= 0 || item.Offset != start-want.Size {
			return nil, errors.New("invalid overlay entry")
		}
		start = item.Offset
	}
	return items, nil
}

func read(f *os.File, name string) (Entry, []byte, error) {
	items, e := Manifest(f)
	if e != nil {
		return Entry{}, nil, e
	}
	for _, item := range items {
		if item.Name != name {
			continue
		}
		b := make([]byte, item.Size)
		if _, e = f.ReadAt(b, item.Offset); e != nil {
			return Entry{}, nil, e
		}
		if digest(b) != item.SHA256 {
			return Entry{}, nil, fmt.Errorf("%s overlay SHA-256 mismatch", name)
		}
		return item, b, nil
	}
	return Entry{}, nil, ErrUnavailable
}
func payload(name string) (Entry, []byte, error) {
	if runtime.GOOS != "windows" || os.Getenv("AGY_DISABLE_EMBEDDED_"+strings.ToUpper(name)) == "1" {
		return Entry{}, nil, ErrUnavailable
	}
	path, e := os.Executable()
	if e != nil {
		return Entry{}, nil, e
	}
	f, e := os.Open(path)
	if e != nil {
		return Entry{}, nil, e
	}
	defer f.Close()
	return read(f, name)
}

func cacheDir(root, sub string) (string, error) {
	var err error
	if root == "" {
		root, err = os.UserCacheDir()
		if err != nil {
			return "", err
		}
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if err = os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	for _, part := range []string{"agy-clone", sub} {
		root = filepath.Join(root, part)
		if e := os.Mkdir(root, 0700); e != nil && !os.IsExist(e) {
			return "", e
		}
		st, e := os.Lstat(root)
		if e != nil {
			return "", e
		}
		if !st.IsDir() || st.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return "", errors.New("invalid cache directory")
		}
	}
	return root, nil
}
func validBinary(path string, item Entry) bool {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() != item.Size {
		return false
	}
	b, err := os.ReadFile(path)
	return err == nil && digest(b) == item.SHA256
}
func ExtractBinary(name, cacheRoot string) (string, error) {
	if name != "rg" {
		return "", ErrUnavailable
	}
	item, data, e := payload(name)
	if e != nil {
		return "", e
	}
	dir, e := cacheDir(cacheRoot, "bin")
	if e != nil {
		return "", e
	}
	dest := filepath.Join(dir, name+"_embedded-"+item.SHA256[:16]+".exe")
	if validBinary(dest, item) {
		return dest, nil
	}
	f, e := os.CreateTemp(dir, ".binary-*")
	if e != nil {
		return "", e
	}
	defer os.Remove(f.Name())
	_, e = f.Write(data)
	if ce := f.Close(); e == nil {
		e = ce
	}
	if e != nil {
		return "", e
	}
	if !validBinary(f.Name(), item) {
		return "", errors.New("cached binary SHA-256 mismatch")
	}
	if e = os.Rename(f.Name(), dest); e != nil && !validBinary(dest, item) {
		return "", e
	}
	return dest, nil
}

func entryPath(z *zip.File) (string, error) {
	name := strings.TrimSuffix(z.Name, "/")
	if name == "." || !fs.ValidPath(name) || strings.ContainsAny(name, "\\:\x00") || !filepath.IsLocal(name) ||
		(!z.Mode().IsRegular() && z.Mode().Type() != os.ModeDir) {
		return "", fmt.Errorf("invalid archive path or type %q", z.Name)
	}
	for _, part := range strings.Split(name, "/") {
		if strings.TrimRight(part, ". ") != part {
			return "", errors.New("ambiguous archive path")
		}
	}
	return filepath.Localize(name)
}

// visitZip uses the verified archive as the source of truth on both initial
// install and reuse. Unexpected files are refused, including injected modules.
func visitZip(zr *zip.Reader, dir string, install bool) error {
	st, e := os.Lstat(dir)
	if e != nil {
		return e
	}
	if !st.IsDir() || st.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return errors.New("invalid runtime directory")
	}
	root, e := os.OpenRoot(dir)
	if e != nil {
		return e
	}
	defer root.Close()
	seen := map[string]bool{}
	var remaining uint64 = 128 << 20
	for _, z := range zr.File {
		rel, e := entryPath(z)
		if e != nil {
			return e
		}
		key := strings.ToLower(rel)
		if seen[key] || z.UncompressedSize64 > remaining {
			return errors.New("duplicate or oversized zip member")
		}
		seen[key] = true
		remaining -= z.UncompressedSize64
		if z.Mode().IsDir() {
			if install {
				if e = root.MkdirAll(rel, 0700); e != nil {
					return e
				}
			}
			continue
		}
		src, e := z.Open()
		if e != nil {
			return e
		}
		if install {
			if e = root.MkdirAll(filepath.Dir(rel), 0700); e != nil {
				src.Close()
				return e
			}
			var dst *os.File
			dst, e = root.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if e == nil {
				_, e = io.Copy(dst, src)
				if ce := dst.Close(); e == nil {
					e = ce
				}
			}
		} else {
			var info os.FileInfo
			info, e = root.Lstat(rel)
			if e == nil && (!info.Mode().IsRegular() || info.Size() != int64(z.UncompressedSize64)) {
				e = errors.New("invalid cached runtime file")
			}
			if e == nil {
				var cached *os.File
				cached, e = root.Open(rel)
				if e == nil {
					a, b := sha256.New(), sha256.New()
					if _, e = io.Copy(a, src); e == nil {
						_, e = io.Copy(b, cached)
					}
					cached.Close()
					if e == nil && !bytes.Equal(a.Sum(nil), b.Sum(nil)) {
						e = errors.New("cached runtime SHA-256 mismatch")
					}
				}
			}
		}
		src.Close()
		if e != nil {
			return e
		}
	}
	if info, err := root.Lstat("python.exe"); !seen["python.exe"] || err != nil || !info.Mode().IsRegular() {
		return errors.New("archive missing python.exe")
	}
	return fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 || !d.IsDir() && !seen[strings.ToLower(filepath.FromSlash(path))] {
			return errors.New("unexpected runtime cache entry")
		}
		return nil
	})
}
func ExtractZip(name, cacheRoot string) (string, error) {
	if name != "python" {
		return "", ErrUnavailable
	}
	item, data, e := payload(name)
	if e != nil {
		return "", e
	}
	zr, e := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if e != nil {
		return "", e
	}
	dir, e := cacheDir(cacheRoot, name)
	if e != nil {
		return "", e
	}
	dest := filepath.Join(dir, item.SHA256[:16])
	exe := filepath.Join(dest, "python.exe")
	if _, e = os.Lstat(dest); e == nil {
		if err := visitZip(zr, dest, false); err != nil {
			return "", err
		}
		return exe, nil
	} else if !os.IsNotExist(e) {
		return "", e
	}
	tmp, e := os.MkdirTemp(dir, ".unpack-*")
	if e != nil {
		return "", e
	}
	defer os.RemoveAll(tmp)
	if e = visitZip(zr, tmp, true); e != nil {
		return "", e
	}
	if e = os.Rename(tmp, dest); e != nil {
		// A concurrent first launch may have published an identical distribution.
		if verify := visitZip(zr, dest, false); verify != nil {
			return "", fmt.Errorf("publish runtime: %w", e)
		}
	}
	return exe, nil
}
