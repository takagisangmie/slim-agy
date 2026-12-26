package harness

import (
	"agy/internal/security"
	"agy/internal/skills"
	"agy/prompts"
	"os"
	"path/filepath"
	"strings"
	"text/template"
)

type Rule struct{ Path, Body string }
type Mixins struct {
	Skills                                   []skills.Skill
	OS, Shell, Branch                        string
	Root, Overrides, Effort, Handoff, Schema string
	Rules                                    []Rule
	NonInteractive, Auto, Planning, Dual     bool
}

var templates = template.Must(template.ParseFS(prompts.Files, "*.tmpl"))

func Render(name string, v any) (string, error) {
	var out strings.Builder
	e := templates.ExecuteTemplate(&out, name+".tmpl", v)
	return out.String(), e
}

// Rules are loaded from low to high priority. Evict the least local entries first.
func LoadRules(global, root string, budget int) []Rule {
	return loadRules(global, root, budget, true)
}
func PluginRules(root string, budget int) []Rule { return loadRules("", root, budget, false) }
func loadRules(global, root string, budget int, includeHome bool) []Rule {
	var rules []Rule
	size := 0
	seen := map[string]bool{}
	load := func(base, rel string) {
		if base == "" {
			return
		}
		path, err := security.CustomizationPath(base, rel)
		if err != nil || seen[path] {
			return
		}
		st, err := os.Lstat(path)
		if err != nil || !st.Mode().IsRegular() || st.Size() > int64(budget) {
			return
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return
		}
		seen[path] = true
		body := strings.ReplaceAll(security.Redact(string(b)), "</RULE>", "&lt;/RULE&gt;")
		rules = append(rules, Rule{path, body})
		size += len(body)
		for size > budget && len(rules) > 0 {
			size -= len(rules[0].Body)
			rules = rules[1:]
		}
	}
	dir := func(base, rel string) {
		if base == "" {
			return
		}
		st, err := os.Lstat(base)
		if err != nil || !st.IsDir() || st.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return
		}
		path, err := security.CustomizationPath(base, rel)
		if err != nil {
			return
		}
		entries, _ := os.ReadDir(path)
		for _, d := range entries {
			if strings.HasSuffix(d.Name(), ".md") {
				load(base, filepath.Join(rel, d.Name()))
			}
		}
	}
	if home, err := os.UserHomeDir(); includeHome && err == nil {
		load(home, ".gemini/config/AGENTS.md")
		dir(home, ".gemini/config/rules")
		load(home, ".gemini/GEMINI.md")
		dir(home, ".agy/rules")
	}
	if !includeHome {
		dir(root, ".")
		return rules
	}
	for _, base := range []string{global, root} {
		if base == "" {
			continue
		}
		st, err := os.Lstat(base)
		if err != nil || !st.IsDir() || st.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			continue
		}
		dir(base, "rules")
		dir(base, ".agents/rules")
		dir(base, ".agent/rules")
		dir(base, ".agy/rules")
		dir(base, ".antigravity/rules")
		load(base, "GEMINI.md")
		load(base, "AGENTS.md")
	}
	return rules
}
