package tools

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func isolateWorkspace(ctx context.Context, root, dest, branch string) error {
	// Never take the HEAD of an enclosing repository outside the selected workspace.
	if git, e := exec.LookPath("git"); e == nil {
		if _, e = os.Lstat(filepath.Join(root, ".git")); e == nil {
			gitCommand := func(args ...string) *exec.Cmd {
				c := exec.CommandContext(ctx, git, append([]string{"-c", "core.hooksPath=" + os.DevNull, "-C", root}, args...)...)
				for _, kv := range CommandEnv() {
					if !strings.HasPrefix(strings.ToUpper(kv), "GIT_") {
						c.Env = append(c.Env, kv)
					}
				}
				c.Env = append(c.Env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
				return c
			}
			if gitCommand("rev-parse", "--verify", "--quiet", "HEAD^{commit}").Run() == nil {
				if b, e := gitCommand("worktree", "add", "-b", branch, dest, "HEAD").CombinedOutput(); e != nil {
					return fmt.Errorf("git worktree %w %s", e, b)
				}
				return nil
			}
		}
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	parent := filepath.Dir(dest)
	if e := os.MkdirAll(parent, 0700); e != nil {
		return e
	}
	tmp, e := os.MkdirTemp(parent, ".dircopy-*")
	if e != nil {
		return e
	}
	defer os.RemoveAll(tmp)
	src, e := os.OpenRoot(root)
	if e != nil {
		return e
	}
	defer src.Close()
	e = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if path == root {
			return nil
		}
		if strings.EqualFold(d.Name(), ".git") || strings.EqualFold(d.Name(), ".agy-clone") || strings.EqualFold(path, tmp) || d.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		target := filepath.Join(tmp, rel)
		if d.IsDir() {
			return os.Mkdir(target, 0700)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		f, err := src.Open(rel)
		if err != nil {
			return err
		}
		defer f.Close()
		out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm()|0600)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, f)
		ce := out.Close()
		if err != nil {
			return err
		}
		return ce
	})
	if e != nil {
		return e
	}
	return os.Rename(tmp, dest)
}
