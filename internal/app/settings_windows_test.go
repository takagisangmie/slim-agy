package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Junctions also exercise reparse points on Windows hosts without SeCreateSymbolicLinkPrivilege.
func TestSettingsWindowsJunction(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	if err := os.Mkdir("target", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("target/settings.json", []byte(`{"keep":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{"profile", "target"}, {"loop", "loop"}} {
		cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", pair[0], pair[1])
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v", b, err)
		}
		defer os.Remove(pair[0])
	}
	e := &Engine{State: filepath.Join(root, "profile")}
	if err := e.saveSetting("window", 500000); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile("target/settings.json"); err != nil || !strings.Contains(string(b), `"keep": true`) || !strings.Contains(string(b), "500000") {
		t.Fatalf("%s %v", b, err)
	}
	e.State = filepath.Join(root, "loop")
	if e.saveSetting("window", 5) == nil {
		t.Fatal("accepted junction loop")
	}
}
