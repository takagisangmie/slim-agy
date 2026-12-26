package tools

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func Test164CopyWorktreeChanges(t *testing.T) {
	root, dst := t.TempDir(), t.TempDir()
	put := func(dir, name, value string) {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put(root, "changed", "new")
	put(root, "sub/untracked", "fresh")
	put(root, "nested/.git/config", "nested")
	put(root, "nested/private", "excluded")
	put(root, ".agy-clone/auth.json", "excluded")
	put(dst, "deleted", "delete me")
	put(dst, "changed", "old")
	err := copyLocalChanges(t.Context(), root, dst, []byte("changed\x00sub/untracked\x00nested/\x00nested/private\x00.agy-clone/auth.json\x00deleted\x00"))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"changed": "new", "sub/untracked": "fresh", "nested/private": "", ".agy-clone/auth.json": "", "deleted": ""} {
		raw, err := os.ReadFile(filepath.Join(dst, name))
		if string(raw) != want || want == "" && !os.IsNotExist(err) {
			t.Fatalf("%s got %q %v", name, raw, err)
		}
	}
}

func Test164OfficeRead(t *testing.T) {
	archive := func(name string, parts map[string]string) string {
		path := filepath.Join(t.TempDir(), name)
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		z := zip.NewWriter(f)
		for n, v := range parts {
			w, err := z.Create(n)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = w.Write([]byte(v)); err != nil {
				t.Fatal(err)
			}
		}
		if err = z.Close(); err != nil {
			t.Fatal(err)
		}
		if err = f.Close(); err != nil {
			t.Fatal(err)
		}
		return path
	}
	path := archive("book.xlsx", map[string]string{
		"xl/workbook.xml":          `<workbook><sheets><sheet name="Prices"/></sheets></workbook>`,
		"xl/sharedStrings.xml":     `<sst><si><t>苹果</t></si></sst>`,
		"xl/worksheets/sheet1.xml": `<worksheet><sheetData><row><c r="A1"><v>123</v></c><c r="B1" t="s"><v>0</v></c></row></sheetData></worksheet>`,
	})
	got, err := documentText(path, SheetOptions{Sheet: "Prices", Range: "B1:B1"})
	if err != nil || !strings.Contains(got, "B1=苹果") || strings.Contains(got, "123") {
		t.Fatal(got, err)
	}
	if _, err = documentText(path, SheetOptions{Range: "A1:.."}); err == nil {
		t.Fatal("invalid range")
	}
	doc := archive("sample.docx", map[string]string{"word/document.xml": `<w:document><w:p><w:r><w:t>A &amp; B</w:t></w:r></w:p></w:document>`})
	if got, err = documentText(doc, SheetOptions{}); err != nil || !strings.Contains(got, "A & B") {
		t.Fatal(got, err)
	}
}
