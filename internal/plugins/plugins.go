// Package plugins provides local plugin discovery, validation, lifecycle
// management (install, uninstall, enable, disable, import), and component loading.
package plugins

import (
	"agy/internal/cascade"
	"agy/internal/hooks"
	"agy/internal/mcp"
	"agy/internal/security"
	"agy/internal/skills"
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var validPluginName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,99}$`)

var windowsReservedNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

type Manifest struct {
	Name        string `json:"name"`
	Version     string `json:"version,omitempty"`
	Description string `json:"description,omitempty"`
}

type AgentDef struct {
	Name                string
	Description         string
	SystemPrompt        string
	EnableWriteTools    bool
	EnableSubagentTools bool
	EnableMCPTools      bool
	Hidden              bool
}

type Plugin struct {
	Name        string   `json:"name"`
	Dir         string   `json:"dir"`
	Version     string   `json:"version,omitempty"`
	Description string   `json:"description,omitempty"`
	Path        string   `json:"path"`
	Enabled     bool     `json:"enabled"`
	Format      string   `json:"format"`
	SkillsCount int      `json:"skills_count"`
	RulesCount  int      `json:"rules_count"`
	AgentsCount int      `json:"agents_count"`
	Workflows   int      `json:"workflows_count"`
	HasHooks    bool     `json:"has_hooks"`
	MCPServers  []string `json:"mcp_servers,omitempty"`
}

type ValidationReport struct {
	Valid    bool     `json:"valid"`
	Path     string   `json:"path"`
	Name     string   `json:"name,omitempty"`
	Format   string   `json:"format,omitempty"`
	Errors   []string `json:"errors,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

type registryFile struct {
	Disabled []string `json:"disabled,omitempty"`
}

func InstallRoot(state string) string {
	if env := strings.TrimSpace(os.Getenv("AGY_PLUGINS_DIR")); env != "" {
		return env
	}
	return filepath.Join(state, "plugins")
}

func SearchRoots(state string, workspaceRoots []string) []string {
	var dirs []string
	seen := map[string]bool{}
	add := func(d string) {
		if d == "" {
			return
		}
		abs, err := filepath.Abs(d)
		if err != nil || seen[abs] {
			return
		}
		seen[abs] = true
		dirs = append(dirs, abs)
	}
	add(InstallRoot(state))
	// Existing workspace installations remain read-only discovery sources.
	if len(workspaceRoots) > 0 && os.Getenv("AGY_PLUGINS_DIR") == "" {
		dir := filepath.Join(workspaceRoots[0], ".agy-clone", "plugins")
		if st, err := os.Lstat(dir); err == nil && st.IsDir() && st.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0 {
			add(dir)
		}
	}
	if os.Getenv("AGY_PLUGINS_DIR") == "" && os.Getenv("AGY_NO_HOME_PLUGINS") == "" {
		if home, err := os.UserHomeDir(); err == nil {
			add(filepath.Join(home, ".gemini", "config", "plugins"))
		}
	}
	for _, root := range workspaceRoots {
		if root == "" {
			continue
		}
		add(filepath.Join(root, ".agy", "plugins"))
		add(filepath.Join(root, ".agents", "plugins"))
	}
	return dirs
}

func ValidateName(name string) error {
	if name == "" || !validPluginName.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("invalid plugin name %q: must match ^[a-z0-9][a-z0-9._-]{0,99}$", name)
	}
	upper := strings.ToUpper(strings.TrimSuffix(name, filepath.Ext(name)))
	if windowsReservedNames[upper] {
		return fmt.Errorf("invalid plugin name %q: reserved Windows device name", name)
	}
	return nil
}

func findManifest(dir string) (manifestPath, format string, err error) {
	candidates := []struct{ rel, fmtName string }{
		{"plugin.json", "native"},
		{filepath.Join(".antigravity-plugin", "plugin.json"), "antigravity"},
		{filepath.Join(".gemini-plugin", "plugin.json"), "gemini-plugin"},
		{filepath.Join(".claude-plugin", "plugin.json"), "claude"},
		{"gemini-extension.json", "gemini-extension"},
	}
	for _, c := range candidates {
		p := filepath.Join(dir, c.rel)
		if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() {
			return p, c.fmtName, nil
		}
	}
	return "", "", errors.New("no plugin manifest found (expected plugin.json, .antigravity-plugin/plugin.json, .gemini-plugin/plugin.json, .claude-plugin/plugin.json, or gemini-extension.json)")
}

func loadRegistry(state string) (registryFile, string) {
	path := filepath.Join(InstallRoot(state), "plugins.json")
	var reg registryFile
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &reg)
	}
	return reg, path
}

func saveRegistry(path string, reg registryFile) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(reg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0600)
}

func Discover(state string, workspaceRoots []string) []Plugin {
	reg, _ := loadRegistry(state)
	disabled := map[string]bool{}
	for _, name := range reg.Disabled {
		disabled[name] = true
	}
	var out []Plugin
	seen := map[string]bool{}
	for _, base := range SearchRoots(state, workspaceRoots) {
		// Never reactivate a disabled legacy installation during discovery.
		var blocked []string
		if len(workspaceRoots) > 0 && os.Getenv("AGY_PLUGINS_DIR") == "" && base == filepath.Join(workspaceRoots[0], ".agy-clone", "plugins") {
			legacy, _ := loadRegistry(filepath.Dir(base))
			blocked = legacy.Disabled
		}
		entries, err := os.ReadDir(base)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			dir := filepath.Join(base, e.Name())
			mPath, format, err := findManifest(dir)
			if err != nil {
				continue
			}
			b, err := os.ReadFile(mPath)
			if err != nil {
				continue
			}
			var m Manifest
			if json.Unmarshal(b, &m) != nil {
				continue
			}
			if m.Name == "" {
				m.Name = e.Name()
			}
			if seen[m.Name] {
				continue
			}
			seen[m.Name] = true
			p := Plugin{
				Name:        m.Name,
				Dir:         e.Name(),
				Version:     m.Version,
				Description: m.Description,
				Path:        dir,
				Enabled:     !disabled[m.Name] && !disabled[e.Name()] && !slices.Contains(blocked, m.Name) && !slices.Contains(blocked, e.Name()),
				Format:      format,
				SkillsCount: countDirSkills(filepath.Join(dir, "skills")),
				RulesCount:  countMarkdownFiles(filepath.Join(dir, "rules")),
				AgentsCount: countMarkdownFiles(filepath.Join(dir, "agents")),
				Workflows:   countWorkflowFiles(filepath.Join(dir, "workflows")),
				HasHooks:    hasFile(filepath.Join(dir, "hooks.json")) || hasFile(filepath.Join(dir, "hooks", "hooks.json")),
			}
			if servers, err := readPluginMCP(dir); err == nil {
				for k := range servers {
					p.MCPServers = append(p.MCPServers, k)
				}
				slices.Sort(p.MCPServers)
			}
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b Plugin) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func hasFile(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.Mode().IsRegular()
}

func countDirSkills(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() && hasFile(filepath.Join(dir, e.Name(), "SKILL.md")) {
			n++
		}
	}
	return n
}

func countMarkdownFiles(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			n++
		}
	}
	return n
}

func countWorkflowFiles(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if !e.IsDir() && (ext == ".md" || ext == ".py") {
			n++
		}
	}
	return n
}

func Validate(target string, strict bool) ValidationReport {
	abs, err := filepath.Abs(security.ExpandHome(target))
	if err != nil {
		return ValidationReport{Path: target, Errors: []string{err.Error()}}
	}
	rep := ValidationReport{Path: abs}
	st, err := os.Lstat(abs)
	if err != nil {
		rep.Errors = append(rep.Errors, err.Error())
		return rep
	}
	if !st.IsDir() {
		rep.Errors = append(rep.Errors, "plugin target must be a directory")
		return rep
	}
	mPath, format, err := findManifest(abs)
	if err != nil {
		rep.Errors = append(rep.Errors, err.Error())
		return rep
	}
	rep.Format = format
	b, err := os.ReadFile(mPath)
	if err != nil {
		rep.Errors = append(rep.Errors, err.Error())
		return rep
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		rep.Errors = append(rep.Errors, "invalid manifest JSON: "+err.Error())
		return rep
	}
	if m.Name == "" {
		m.Name = filepath.Base(abs)
		rep.Warnings = append(rep.Warnings, "manifest omits 'name'; defaulting to directory name")
	}
	rep.Name = m.Name
	if err := ValidateName(m.Name); err != nil {
		rep.Errors = append(rep.Errors, err.Error())
	}

	// Warn on hidden dot-prefixed paths (other than standard plugin manifest dirs) and __pycache__.
	_ = filepath.WalkDir(abs, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			rep.Errors = append(rep.Errors, werr.Error())
			return nil
		}
		if p == abs {
			return nil
		}
		rel, _ := filepath.Rel(abs, p)
		base := d.Name()
		if base == "__pycache__" || strings.HasPrefix(base, ".") && !slices.Contains([]string{".antigravity-plugin", ".gemini-plugin", ".claude-plugin", ".mcp.json"}, base) {
			rep.Warnings = append(rep.Warnings, "path dropped by bundle packaging: "+filepath.ToSlash(rel))
			if d.IsDir() {
				return filepath.SkipDir
			}
		}
		return nil
	})

	// Validate hooks JSON if present.
	for _, hRel := range []string{"hooks.json", filepath.Join("hooks", "hooks.json")} {
		hp := filepath.Join(abs, hRel)
		if hasFile(hp) {
			if _, err := readHooks(hp); err != nil {
				rep.Errors = append(rep.Errors, hRel+": "+err.Error())
			} else if hRel != "hooks.json" && format == "native" {
				rep.Warnings = append(rep.Warnings, "native plugins should place hooks.json at plugin root")
			}
		}
	}

	// Validate MCP config JSON if present.
	for _, mRel := range []string{"mcp_config.json", ".mcp.json"} {
		mp := filepath.Join(abs, mRel)
		if hasFile(mp) {
			var raw map[string]json.RawMessage
			data, _ := os.ReadFile(mp)
			if err := json.Unmarshal(data, &raw); err != nil {
				rep.Errors = append(rep.Errors, mRel+": "+err.Error())
			}
		}
	}

	// Validate skills frontmatter if skills/ exists.
	if st, err := os.Stat(filepath.Join(abs, "skills")); err == nil && st.IsDir() {
		entries, _ := os.ReadDir(filepath.Join(abs, "skills"))
		for _, e := range entries {
			if e.IsDir() && !hasFile(filepath.Join(abs, "skills", e.Name(), "SKILL.md")) {
				rep.Warnings = append(rep.Warnings, "skills/"+e.Name()+" missing SKILL.md")
			}
		}
	}

	rep.Valid = len(rep.Errors) == 0 && (!strict || len(rep.Warnings) == 0)
	return rep
}

func Install(state, source, customName string) (Plugin, error) {
	if strings.TrimSpace(source) == "" {
		return Plugin{}, errors.New("missing plugin source path, archive, or git URL")
	}
	stageDir, cleanup, err := materializeSource(security.ExpandHome(source))
	if err != nil {
		return Plugin{}, err
	}
	defer cleanup()

	rep := Validate(stageDir, false)
	if !rep.Valid {
		return Plugin{}, fmt.Errorf("plugin validation failed: %s", strings.Join(rep.Errors, "; "))
	}
	name := customName
	if name == "" {
		name = rep.Name
	}
	if err := ValidateName(name); err != nil {
		return Plugin{}, err
	}

	root := InstallRoot(state)
	if err := os.MkdirAll(root, 0700); err != nil {
		return Plugin{}, err
	}
	dest := filepath.Join(root, name)
	// Finish validation and conversion before replacing an installed plugin.
	stage, err := os.MkdirTemp(root, ".install-")
	if err != nil {
		return Plugin{}, err
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(stage)
		}
	}()
	next := filepath.Join(stage, "new")
	if err = copyDirNoSymlinks(stageDir, next); err != nil {
		return Plugin{}, err
	}
	if !hasFile(filepath.Join(next, "hooks.json")) && hasFile(filepath.Join(next, "hooks", "hooks.json")) {
		b, err := os.ReadFile(filepath.Join(next, "hooks", "hooks.json"))
		if err != nil {
			return Plugin{}, err
		}
		if err = cascade.Atomic(filepath.Join(next, "hooks.json"), b); err != nil {
			return Plugin{}, err
		}
	}
	if err = stageMCP(next); err != nil {
		return Plugin{}, fmt.Errorf("import plugin MCP: %w", err)
	}
	prior := filepath.Join(stage, "prior")
	moved := false
	if _, err = os.Lstat(dest); err == nil {
		if err = os.Rename(dest, prior); err != nil {
			return Plugin{}, err
		}
		moved = true
	} else if !os.IsNotExist(err) {
		return Plugin{}, err
	}
	if err = os.Rename(next, dest); err != nil {
		if moved {
			if rollback := os.Rename(prior, dest); rollback != nil {
				keep = true
				return Plugin{}, fmt.Errorf("install: %w, restore: %v (previous installation in %s)", err, rollback, prior)
			}
		}
		return Plugin{}, err
	}
	// Ensure enabled on explicit install.
	if err = SetEnabled(state, name, true); err != nil {
		return Plugin{}, err
	}

	for _, p := range Discover(state, nil) {
		if p.Name == name || p.Dir == name {
			return p, nil
		}
	}
	return Plugin{Name: name, Dir: name, Path: dest, Enabled: true, Format: rep.Format}, nil
}

func materializeSource(source string) (string, func(), error) {
	noop := func() {}
	if strings.HasSuffix(strings.ToLower(source), ".zip") {
		tmp, err := os.MkdirTemp("", "agy-plugin-zip-*")
		if err != nil {
			return "", noop, err
		}
		cleanup := func() { _ = os.RemoveAll(tmp) }
		if err := extractZipSafe(source, tmp); err != nil {
			cleanup()
			return "", noop, err
		}
		// Unwrap single top-level directory if manifest lives one level down.
		if _, _, err := findManifest(tmp); err != nil {
			if entries, err := os.ReadDir(tmp); err == nil && len(entries) == 1 && entries[0].IsDir() {
				sub := filepath.Join(tmp, entries[0].Name())
				if _, _, err := findManifest(sub); err == nil {
					return sub, cleanup, nil
				}
			}
		}
		return tmp, cleanup, nil
	}
	if strings.HasPrefix(source, "http://") || strings.HasPrefix(source, "https://") || strings.HasPrefix(source, "file://") || strings.HasSuffix(source, ".git") {
		tmp, err := os.MkdirTemp("", "agy-plugin-git-*")
		if err != nil {
			return "", noop, err
		}
		cleanup := func() { _ = os.RemoveAll(tmp) }
		cmd := exec.Command("git", "clone", "--depth", "1", source, tmp)
		if out, err := cmd.CombinedOutput(); err != nil {
			cleanup()
			return "", noop, fmt.Errorf("git clone %s: %w: %s", source, err, strings.TrimSpace(string(out)))
		}
		return tmp, cleanup, nil
	}
	abs, err := filepath.Abs(source)
	if err != nil {
		return "", noop, err
	}
	return abs, noop, nil
}

func extractZipSafe(zipPath, destDir string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()
	cleanDest := filepath.Clean(destDir)
	for _, f := range zr.File {
		rel := filepath.FromSlash(f.Name)
		if filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." {
			return fmt.Errorf("zip entry escapes destination: %s", f.Name)
		}
		target := filepath.Join(cleanDest, rel)
		if target != cleanDest && !strings.HasPrefix(target, cleanDest+string(filepath.Separator)) {
			return fmt.Errorf("zip entry escapes destination: %s", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0700); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
		if err != nil {
			rc.Close()
			return err
		}
		_, copyErr := io.Copy(out, io.LimitReader(rc, 32<<20))
		out.Close()
		rc.Close()
		if copyErr != nil {
			return copyErr
		}
	}
	return nil
}

func copyDirNoSymlinks(src, dst string) error {
	if rel, err := filepath.Rel(src, dst); err == nil && filepath.IsLocal(rel) {
		return errors.New("cannot install a plugin inside its source")
	}
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || !info.IsDir() && !info.Mode().IsRegular() {
			return fmt.Errorf("refusing symlink in plugin bundle: %s", p)
		}
		rel, _ := filepath.Rel(src, p)
		if rel == ".git" || strings.HasPrefix(rel, ".git"+string(filepath.Separator)) || d.Name() == "__pycache__" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return cascade.Atomic(target, b)
	})
}

func Uninstall(state, name string) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	root := InstallRoot(state)
	target := filepath.Join(root, name)
	if _, err := os.Stat(target); os.IsNotExist(err) {
		return fmt.Errorf("plugin %q not found in %s", name, root)
	}
	if err := os.RemoveAll(target); err != nil {
		return err
	}
	reg, regPath := loadRegistry(state)
	reg.Disabled = slices.DeleteFunc(reg.Disabled, func(s string) bool { return s == name })
	return saveRegistry(regPath, reg)
}

func SetEnabled(state, name string, enabled bool) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("missing plugin name")
	}
	reg, regPath := loadRegistry(state)
	reg.Disabled = slices.DeleteFunc(reg.Disabled, func(s string) bool { return s == name })
	if !enabled {
		reg.Disabled = append(reg.Disabled, name)
		slices.Sort(reg.Disabled)
	}
	return saveRegistry(regPath, reg)
}

func ImportFrom(state, sourceKind, sourceDir string) ([]Plugin, error) {
	if sourceDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		switch strings.ToLower(sourceKind) {
		case "claude":
			sourceDir = filepath.Join(home, ".claude", "plugins")
		case "gemini":
			sourceDir = filepath.Join(home, ".gemini", "extensions")
		default:
			return nil, fmt.Errorf("expected import source 'claude' or 'gemini', got %q", sourceKind)
		}
	}
	sourceDir = security.ExpandHome(sourceDir)
	entries, err := os.ReadDir(sourceDir)
	if err != nil {
		return nil, err
	}
	var imported []Plugin
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pDir := filepath.Join(sourceDir, e.Name())
		if _, _, err := findManifest(pDir); err != nil {
			continue
		}
		p, err := Install(state, pDir, "")
		if err != nil {
			return imported, err
		}
		imported = append(imported, p)
	}
	return imported, nil
}

// ActiveAssets aggregates skills, rules, workflows, agents, hooks, and MCP servers from enabled plugins.
type ActiveAssets struct {
	Skills       []skills.Skill
	RuleDirs     []string
	WorkflowDirs []string
	Agents       []AgentDef
	Hooks        map[string][]hooks.Handler
	MCPServers   map[string]mcp.Config
}

func LoadActiveAssets(state string, workspaceRoots []string) ActiveAssets {
	out := ActiveAssets{
		Hooks:      map[string][]hooks.Handler{},
		MCPServers: map[string]mcp.Config{},
	}
	for _, p := range Discover(state, workspaceRoots) {
		if !p.Enabled {
			continue
		}
		// Skills
		skillsDir := filepath.Join(p.Path, "skills")
		if entries, err := os.ReadDir(skillsDir); err == nil {
			for _, e := range entries {
				if !e.IsDir() {
					continue
				}
				md := filepath.Join(skillsDir, e.Name(), "SKILL.md")
				if !hasFile(md) {
					continue
				}
				name, desc := parseFrontmatterMeta(md)
				if name == "" {
					name = e.Name()
				}
				if desc == "" {
					desc = "Plugin skill from " + p.Name
				}
				out.Skills = append(out.Skills, skills.Skill{Name: p.Name + ":" + name, Description: desc, Path: md})
			}
		}
		if st, err := os.Stat(filepath.Join(p.Path, "rules")); err == nil && st.IsDir() {
			out.RuleDirs = append(out.RuleDirs, filepath.Join(p.Path, "rules"))
		}
		if st, err := os.Stat(filepath.Join(p.Path, "workflows")); err == nil && st.IsDir() {
			out.WorkflowDirs = append(out.WorkflowDirs, filepath.Join(p.Path, "workflows"))
		}
		if agents, err := readPluginAgents(filepath.Join(p.Path, "agents"), p.Name); err == nil {
			out.Agents = append(out.Agents, agents...)
		}
		for _, hp := range []string{filepath.Join(p.Path, "hooks.json"), filepath.Join(p.Path, "hooks", "hooks.json")} {
			if hasFile(hp) {
				if hs, err := readHooks(hp); err == nil {
					for ev, list := range hs {
						out.Hooks[ev] = append(out.Hooks[ev], list...)
					}
				}
				break
			}
		}
		if srvs, err := readPluginMCP(p.Path); err == nil {
			for k, v := range srvs {
				if _, exists := out.MCPServers[k]; !exists {
					out.MCPServers[k] = v
				}
			}
		}
	}
	return out
}

func readHooks(path string) (map[string][]hooks.Handler, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, err
	}
	if inner, ok := raw["hooks"]; ok {
		if err := json.Unmarshal(inner, &raw); err != nil {
			return nil, err
		}
	}
	out := map[string][]hooks.Handler{}
	for ev, payload := range raw {
		var list []hooks.Handler
		if err := json.Unmarshal(payload, &list); err == nil {
			out[ev] = list
			continue
		}
		// Also support Claude hooks format [{matcher: ..., hooks: [{type, command, prompt}]}].
		var blocks []struct {
			Hooks []hooks.Handler `json:"hooks"`
		}
		if err := json.Unmarshal(payload, &blocks); err == nil {
			for _, blk := range blocks {
				out[ev] = append(out[ev], blk.Hooks...)
			}
		}
	}
	return out, nil
}

func readPluginMCP(pluginDir string) (map[string]mcp.Config, error) {
	for _, rel := range []string{"mcp_config.json", ".mcp.json"} {
		mp := filepath.Join(pluginDir, rel)
		if !hasFile(mp) {
			continue
		}
		b, err := os.ReadFile(mp)
		if err != nil {
			return nil, err
		}
		var outer map[string]json.RawMessage
		if err := json.Unmarshal(b, &outer); err != nil {
			return nil, err
		}
		if inner, ok := outer["mcpServers"]; ok {
			b = inner
		}
		out := map[string]mcp.Config{}
		if err := json.Unmarshal(b, &out); err != nil {
			return nil, err
		}
		for k, v := range out {
			for i, arg := range v.Args {
				v.Args[i] = strings.ReplaceAll(arg, "${CLAUDE_PLUGIN_ROOT}", pluginDir)
			}
			v.Command = strings.ReplaceAll(v.Command, "${CLAUDE_PLUGIN_ROOT}", pluginDir)
			out[k] = v
		}
		return out, nil
	}
	return nil, nil
}

func readPluginAgents(dir, pluginName string) ([]AgentDef, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []AgentDef
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			continue
		}
		full := filepath.Join(dir, e.Name())
		b, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		name, desc := parseFrontmatterMeta(full)
		if name == "" {
			name = strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
		}
		if desc == "" {
			desc = "Plugin agent from " + pluginName
		}
		body := stripFrontmatter(string(b))
		out = append(out, AgentDef{
			Name:                name,
			Description:         desc,
			SystemPrompt:        security.Redact(body),
			EnableWriteTools:    true,
			EnableSubagentTools: false,
			EnableMCPTools:      true,
		})
	}
	return out, nil
}

func parseFrontmatterMeta(path string) (string, string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", ""
	}
	lines := strings.Split(strings.TrimPrefix(string(b), "\ufeff"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return "", ""
	}
	var name, desc string
	for _, line := range lines[1:] {
		if strings.TrimSpace(line) == "---" {
			break
		}
		if k, v, ok := strings.Cut(line, ":"); ok {
			key := strings.ToLower(strings.TrimSpace(k))
			val := strings.Trim(strings.TrimSpace(v), "\"'")
			switch key {
			case "name":
				name = val
			case "description":
				desc = val
			}
		}
	}
	return name, desc
}

func stripFrontmatter(s string) string {
	s = strings.TrimPrefix(s, "\ufeff")
	if !strings.HasPrefix(s, "---") {
		return strings.TrimSpace(s)
	}
	rest := s[3:]
	if idx := strings.Index(rest, "\n---"); idx >= 0 {
		return strings.TrimSpace(rest[idx+4:])
	}
	return strings.TrimSpace(s)
}

// Preserve provider-specific fields, including arbitrary HTTP headers.
func stageMCP(dir string) error {
	dest := filepath.Join(dir, "mcp_config.json")
	source := filepath.Join(dir, ".mcp.json")
	embedded := false
	if hasFile(dest) {
		source = dest
	} else if !hasFile(source) {
		path, _, err := findManifest(dir)
		if err != nil {
			return err
		}
		source = path
		embedded = true
	}
	raw, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	var outer map[string]json.RawMessage
	if err = json.Unmarshal(raw, &outer); err != nil {
		return err
	}
	if inner, ok := outer["mcpServers"]; ok {
		raw = inner
	} else if embedded {
		return nil
	}
	var servers map[string]map[string]json.RawMessage
	if err = json.Unmarshal(raw, &servers); err != nil {
		return err
	}
	for _, srv := range servers {
		if url, ok := srv["httpUrl"]; ok && srv["url"] == nil {
			srv["url"] = url
		}
	}
	data, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		return err
	}
	return cascade.Atomic(dest, data)
}
