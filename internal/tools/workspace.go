package tools

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func isolateWorkspace(ctx context.Context, root, dest, branch string) error {
	// Never take the HEAD of an enclosing repository outside the selected workspace.
	if git, e := exec.LookPath("git"); e == nil {
		if _, e = os.Lstat(filepath.Join(root, ".git")); e == nil {
			gitCommand := func(args ...string) *exec.Cmd {
				base := []string{
					"-c", "core.hooksPath=" + os.DevNull,
					"-c", "core.longpaths=true",
					"-c", "core.quotepath=false",
					"-c", "diff.noprefix=false",
					"-c", "diff.mnemonicPrefix=false",
					"-c", "diff.submodule=short",
					"-c", "apply.whitespace=nowarn",
					"-C", root,
				}
				c := exec.CommandContext(ctx, git, append(base, args...)...)
				c.WaitDelay = 2 * time.Second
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
					cleanupWorkspace(root, dest, branch)
					return fmt.Errorf("git worktree %w %s", e, b)
				}
				for _, args := range [][]string{{"diff", "--no-ext-diff", "--no-renames", "--name-only", "-z", "HEAD", "--"}, {"ls-files", "--others", "--exclude-standard", "-z", "--"}} {
					names, err := gitCommand(args...).Output()
					if err == nil {
						err = copyLocalChanges(ctx, root, dest, names)
					}
					if err != nil {
						cleanupWorkspace(root, dest, branch)
						return fmt.Errorf("copy workspace changes: %w", err)
					}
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
			if _, err := os.Lstat(filepath.Join(path, ".git")); !os.IsNotExist(err) {
				return fs.SkipDir
			}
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

// Apply the working tree view on top of HEAD. Use NUL-separated Git paths
// and root-relative I/O to avoid dereferencing untracked links or gitlinks.
func copyLocalChanges(ctx context.Context, root, dest string, names []byte) error {
	src, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer dst.Close()
	for name := range bytes.SplitSeq(names, []byte{0}) {
		if err = ctx.Err(); err != nil {
			return err
		}
		rel := filepath.FromSlash(string(name))
		if rel == "" || !filepath.IsLocal(rel) || strings.HasSuffix(string(name), "/") {
			continue
		}
		skip := false
		for p := rel; p != "."; p = filepath.Dir(p) {
			if strings.EqualFold(filepath.Base(p), ".git") || strings.EqualFold(filepath.Base(p), ".agy-clone") {
				skip = true
				break
			}
			if p != rel {
				if _, e := src.Lstat(filepath.Join(p, ".git")); !os.IsNotExist(e) {
					skip = true
					break
				}
				if st, e := src.Lstat(p); e == nil && !st.IsDir() {
					skip = true
					break
				}
			}
		}
		if skip {
			continue
		}
		st, err := src.Lstat(rel)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if st != nil && !st.Mode().IsRegular() && st.Mode()&os.ModeSymlink == 0 {
			continue
		}
		if old, e := dst.Lstat(rel); e == nil && !old.IsDir() {
			if err := dst.Remove(rel); err != nil {
				return err
			}
		}
		if st == nil {
			continue
		}
		if err = dst.MkdirAll(filepath.Dir(rel), 0700); err != nil {
			return err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			target, e := src.Readlink(rel)
			if e != nil {
				return e
			}
			if filepath.IsAbs(target) || !filepath.IsLocal(filepath.Join(filepath.Dir(rel), target)) {
				continue
			}
			if err = dst.Symlink(target, rel); err != nil {
				return err
			}
			continue
		}
		in, e := src.Open(rel)
		if e != nil {
			return e
		}
		out, e := dst.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, st.Mode().Perm())
		if e != nil {
			in.Close()
			return e
		}
		_, e = io.Copy(out, in)
		in.Close()
		closeErr := out.Close()
		if e != nil {
			return e
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

// Only discard a freshly allocated workspace that failed before the worker
// recorded its first turn. Keep failed work after execution for inspection.
func cleanupWorkspace(root, dest, branch string) {
	if filepath.Base(filepath.Dir(dest)) != "worktrees" || branch != "agy-"+filepath.Base(dest) {
		return
	}
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	git := func(args ...string) error {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root, "-c", "core.hooksPath=" + os.DevNull, "-c", "core.longpaths=true"}, args...)...)
		cmd.WaitDelay = 2 * time.Second
		for _, kv := range CommandEnv() {
			if !strings.HasPrefix(strings.ToUpper(kv), "GIT_") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		cmd.Env = append(cmd.Env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		return cmd.Run()
	}
	if _, e := os.Lstat(filepath.Join(root, ".git")); e == nil {
		if st, e := os.Lstat(filepath.Join(dest, ".git")); e == nil && st.Mode().IsRegular() {
			_ = git("worktree", "remove", "--force", dest)
		}
		_ = os.RemoveAll(dest)
		_ = git("worktree", "prune")
		_ = git("branch", "-D", branch)
		return
	}
	_ = os.RemoveAll(dest)
}
