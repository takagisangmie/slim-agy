package tools

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestWorkflowPythonPriority(t *testing.T) {
	t.Setenv("ANTIGRAVITY_PYTHON", "env-python.exe")
	for override, want := range map[string]string{"configured-python.exe": "configured-python.exe", "": "env-python.exe"} {
		p, e := workflowPython(override)
		if e != nil || p != want {
			t.Fatal(p, e)
		}
	}
	t.Setenv("ANTIGRAVITY_PYTHON", "")
	t.Setenv("AGY_DISABLE_EMBEDDED_PYTHON", "1")
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	names := []string{"python", "python3"}
	if runtime.GOOS == "windows" {
		names = []string{"py.exe", "python.exe"}
	}
	for _, name := range names {
		path := filepath.Join(dir, name)
		if e := os.WriteFile(path, nil, 0700); e != nil {
			t.Fatal(e)
		}
		if p, e := workflowPython(""); e != nil || p != path {
			t.Fatal(p, e)
		}
	}
}
func TestNonRepositoryDircopy(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "test.txt"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(root, ".agy-clone", "worktrees", "fork")
	if err := isolateWorkspace(t.Context(), root, dest, "test"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "test.txt"), []byte("fork"), 0600); err != nil {
		t.Fatal(err)
	}
	if b, e := os.ReadFile(filepath.Join(root, "test.txt")); e != nil || string(b) != "original" {
		t.Fatal(e, string(b))
	}
	if _, e := os.Stat(filepath.Join(dest, ".agy-clone")); !os.IsNotExist(e) {
		t.Fatal("copied private state")
	}
}
