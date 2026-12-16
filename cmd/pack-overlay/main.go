package main

import (
	"agy/internal/overlay"
	"crypto/sha256"
	"debug/pe"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func run(src, out, assets string) error {
	base, e := os.Open(src)
	if e != nil {
		return e
	}
	defer base.Close()
	hdr, e := pe.NewFile(base)
	if e != nil {
		return e
	}
	if hdr.Machine != pe.IMAGE_FILE_MACHINE_AMD64 {
		return errors.New("expected amd64 PE")
	}
	if entries, e := overlay.Manifest(base); e != nil {
		return e
	} else if len(entries) != 0 {
		return errors.New("input already packed")
	}
	temp, e := os.CreateTemp(filepath.Dir(out), ".pack-*")
	if e != nil {
		return e
	}
	defer os.Remove(temp.Name())
	defer temp.Close()
	offset, e := io.Copy(temp, base)
	if e != nil {
		return e
	}
	if e = base.Close(); e != nil {
		return e
	}
	fmt.Printf("PE %d bytes\n", offset)
	var items []overlay.Entry
	for _, asset := range overlay.Assets() {
		f, e := os.Open(filepath.Join(assets, asset.File))
		if e != nil {
			return e
		}
		h := sha256.New()
		n, e := io.Copy(io.MultiWriter(h, temp), io.LimitReader(f, asset.Size+1))
		f.Close()
		if e != nil {
			return e
		}
		sum := fmt.Sprintf("%x", h.Sum(nil))
		if n != asset.Size || sum != asset.SHA256 {
			return fmt.Errorf("unexpected size or SHA-256 for %s", asset.Name)
		}
		items = append(items, overlay.Entry{Name: asset.Name, Offset: offset, Size: n, SHA256: sum})
		fmt.Printf("%s %d bytes SHA-256 %s\n", asset.Name, n, sum)
		offset += n
	}
	manifest, e := json.Marshal(items)
	if e != nil {
		return e
	}
	if _, e = temp.Write(manifest); e != nil {
		return e
	}
	if e = binary.Write(temp, binary.LittleEndian, uint64(len(manifest))); e != nil {
		return e
	}
	if _, e = temp.WriteString(overlay.Magic); e != nil {
		return e
	}
	if _, e = overlay.Manifest(temp); e != nil {
		return e
	}
	if e = temp.Sync(); e != nil {
		return e
	}
	if e = temp.Close(); e != nil {
		return e
	}
	if e = os.Rename(temp.Name(), out); e != nil {
		return e
	}
	total := offset + int64(len(manifest)) + overlay.TrailerSize
	fmt.Printf("manifest %d bytes\ntrailer %d bytes\ntotal %d bytes (%.3f MiB)\n", len(manifest), overlay.TrailerSize, total, float64(total)/(1<<20))
	return nil
}
func main() {
	src := flag.String("in", "bin/agy-clone.exe", "unpacked PE")
	out := flag.String("out", "bin/agy-clone.exe", "published PE")
	assets := flag.String("assets", "../.assets", "upstream distribution directory")
	flag.Parse()
	if e := run(*src, *out, *assets); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
