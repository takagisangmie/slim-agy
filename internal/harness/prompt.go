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
func LoadRules(global, root string, budget int) []Rule {
	var rules []Rule
	size := 0
	for _, base := range []string{global, root} {
		if base == "" {
			continue
		}
		files, _ := filepath.Glob(filepath.Join(base, "rules", "*.md"))
		files = append(files, filepath.Join(base, "GEMINI.md"), filepath.Join(base, "AGENTS.md"))
		for _, path := range files {
			if _, e := security.Resolve([]string{base}, path, false); e != nil {
				continue
			}
			b, e := os.ReadFile(path)
			if e != nil {
				continue
			}
			n := len(b)
			if n > budget {
				continue
			}
			body := strings.ReplaceAll(string(b), "</RULE>", "&lt;/RULE&gt;")
			rules = append(rules, Rule{path, body})
			size += n
			for size > budget && len(rules) > 0 {
				size -= len(rules[0].Body)
				rules = rules[1:]
			}
		}
	}
	return rules
}
