package app

import (
	"agy/internal/cascade"
	"agy/internal/security"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// Resolve the existing ancestor even when a profile or cache is not yet created.
func canonicalDir(path string) (string, error) {
	path = filepath.Clean(path)
	real, err := filepath.EvalSymlinks(path)
	if os.IsNotExist(err) && filepath.Dir(path) != path {
		if _, statErr := os.Lstat(path); !os.IsNotExist(statErr) {
			return "", err // dangling link
		}
		parent, err := canonicalDir(filepath.Dir(path))
		if err != nil {
			return "", err
		}
		return filepath.Join(parent, filepath.Base(path)), nil
	}
	return real, err
}

func projectState(root string) (string, error) {
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	key := real
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	project := fmt.Sprintf("%x", sha256.Sum256([]byte(key)))[:32]

	home, _ := os.UserHomeDir()
	cache, _ := os.UserCacheDir()
	for i, base := range []string{home, cache, os.TempDir()} {
		if !filepath.IsAbs(base) {
			continue
		}
		base, err = canonicalDir(base)
		if err != nil {
			continue
		}
		namespace := ".agy-clone"
		if i == 2 {
			account, err := user.Current()
			if err != nil || !filepath.IsLocal(account.Uid) {
				continue
			}
			namespace = "slim-agy-" + account.Uid
		}
		// A home, cache or temp directory can itself be in the working tree.
		if rel, err := filepath.Rel(real, filepath.Join(base, namespace, "projects", project)); err == nil && filepath.IsLocal(rel) {
			continue
		}
		path := base
		if err = os.MkdirAll(base, 0700); err != nil {
			continue
		}
		for _, part := range []string{namespace, "projects", project} {
			path = filepath.Join(path, part)
			err = os.Mkdir(path, 0700)
			if err != nil && !os.IsExist(err) {
				break
			}
			var st os.FileInfo
			st, err = os.Lstat(path)
			if err != nil {
				break
			}
			if !st.IsDir() || st.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
				return "", fmt.Errorf("invalid state directory %s", path)
			}
			if i == 2 && part == namespace && runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
				return "", errors.New("insecure temporary state directory")
			}
		}
		if err == nil {
			return path, nil
		}
	}
	return "", errors.New("no usable project state directory outside workspace")
}

func (e *Engine) profile() string {
	if e.Profile != "" {
		return e.Profile
	}
	return e.State
}

func scopeProject(state, name string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", errors.New("empty project name")
	}
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(name)))[:32]
	path, err := security.Resolve([]string{state}, filepath.Join("scopes", key), true)
	if err != nil {
		return "", err
	}
	if err = os.MkdirAll(path, 0700); err != nil {
		return "", err
	}
	if err = cascade.Atomic(filepath.Join(path, "project-name"), []byte(safeField(name))); err != nil {
		return "", err
	}
	return path, nil
}

// Only local, explicitly named scopes have a project-name file.
func (e *Engine) listProjects(out io.Writer) error {
	fmt.Fprintln(out, "Current project", safeField(first(e.Project, "default")), safeField(e.Roots[0]))
	scopes, err := security.Resolve([]string{e.profile()}, "scopes", false)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(scopes)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	type item struct {
		name string
		at   time.Time
	}
	var recent []item
	for _, entry := range entries {
		if !entry.IsDir() || len(entry.Name()) != 32 {
			continue
		}
		path, err := security.Resolve([]string{scopes}, filepath.Join(entry.Name(), "project-name"), false)
		if err != nil {
			continue
		}
		st, err := os.Lstat(path)
		if err != nil || !st.Mode().IsRegular() || st.Size() > 1024 {
			continue
		}
		b, err := os.ReadFile(path)
		if err != nil || len(b) == 0 || string(b) == safeField(e.Project) {
			continue
		}
		recent = append(recent, item{safeField(string(b)), st.ModTime()})
	}
	sort.SliceStable(recent, func(i, j int) bool { return recent[i].at.After(recent[j].at) })
	for _, p := range recent[:min(len(recent), 10)] {
		fmt.Fprintln(out, p.name)
	}
	return nil
}
