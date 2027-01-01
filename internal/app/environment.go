package app

import (
	"agy/internal/harness"
	"agy/internal/plugins"
	"agy/internal/security"
	"agy/internal/skills"
	"agy/internal/tools"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

type environment struct {
	Root, OS, Shell, Branch string
	Rules                   []harness.Rule
	Skills                  []skills.Skill
	Catalog                 string
}

// Inspect HEAD without executing Git or following links outside the workspace.
func branch(root string) string {
	path, err := security.Resolve([]string{root}, ".git/HEAD", false)
	if err != nil {
		return "unknown"
	}
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 1024 {
		return "unknown"
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "unknown"
	}
	line := strings.TrimSpace(string(b))
	if s, ok := strings.CutPrefix(line, "ref: refs/heads/"); ok && !strings.ContainsAny(s, "\r\n\t ") {
		return s
	}
	return "detached"
}

func (e *Engine) environment(r *tools.Runtime) (environment, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.headers == nil {
		e.headers = make(map[string]environment)
	}
	if h, ok := e.headers[r.ID]; ok {
		return h, nil
	}
	steps, err := e.Manager.Store.Load(r.ID)
	if err != nil {
		return environment{}, err
	}
	var h environment
	for _, st := range steps {
		if st.Role == "environment" && json.Unmarshal(st.Content, &h) == nil && h.Root == r.Roots[0] {
			break
		}
		h = environment{}
	}
	assets := plugins.LoadActiveAssets(e.profile(), e.Roots)
	if e.Admin.feature("skills") {
		r.Skills = skills.Discover(r.Roots[0])
		seenSkill := map[string]bool{}
		for _, s := range r.Skills {
			seenSkill[s.Name] = true
		}
		for _, ps := range assets.Skills {
			if !seenSkill[ps.Name] {
				seenSkill[ps.Name] = true
				r.Skills = append(r.Skills, ps)
			}
		}
	}
	if h.Root == "" {
		root := r.Roots[0]
		rules := harness.LoadRules(filepath.Join(root, ".agy-clone", "global"), root, 16384)
		for _, dir := range assets.RuleDirs {
			rules = append(rules, harness.PluginRules(dir, 16384)...)
		}
		selected, catalog := e.customizations(r, assets)
		h = environment{root, runtime.GOOS, tools.ShellPath(), branch(root), rules, selected, catalog}
		if err = r.Record("environment", h); err != nil {
			return environment{}, err
		}
	}
	if !e.Admin.feature("skills") {
		h.Skills = nil
	}
	if err = r.InitArtifacts(); err != nil {
		return environment{}, err
	}
	e.headers[r.ID] = h
	return h, nil
}
