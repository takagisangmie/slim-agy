package app

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func Test164EditorAndTitle(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "docs"), 0700); err != nil {
		t.Fatal(err)
	}
	e := editor{root: root, reader: bufio.NewReader(strings.NewReader("“你好”字\x1b[127;2u\r"))}
	if got, err := e.read(io.Discard, "> "); err != nil || got != "“你好”" {
		t.Fatal(got, err)
	}
	if got := e.complete("/add-dir do"); len(got) != 1 || got[0] != "/add-dir docs/" {
		t.Fatal(got)
	}
	if got := e.complete("@invalid./file"); len(got) != 0 {
		t.Fatal(got)
	}
	if localTitle("你好！") != "" || localTitle("Hello") != "" || localTitle("修复缓存。后续问题") != "修复缓存" {
		t.Fatal("local title")
	}
}
