// Package skills indexes the small front matter of local agent skills.
package skills

import (
	"agy/internal/security"
	"bufio"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Path        string `json:"path"`
	root        string
}

// PluginSkill retains the validated plugin skills root for read-time checks.
func PluginSkill(root, name, description, path string) Skill {
	return Skill{root: root, Name: name, Description: description, Path: path}
}

// Resolve again at read time, without granting access to other files under home.
func (s Skill) Resolve() (string, error) {
	return security.Resolve([]string{s.root}, s.Path, false)
}

func Discover(project string) []Skill {
	type dir struct{ root, sub string }
	dirs := []dir{{project, ".agents/skills"}, {project, ".agent/skills"}, {project, ".agy/skills"}}
	if override := os.Getenv("AGY_SKILLS_DIR"); override != "" {
		dirs = append(dirs, dir{override, "."})
	} else if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, dir{home, ".agents/skills"}, dir{home, ".gemini/config/skills"}, dir{home, ".gemini/antigravity-cli/skills"})
	}
	out := []Skill{}
	seen := map[string]bool{}
	for _, d := range dirs {
		root, err := filepath.Abs(d.root)
		if err != nil {
			continue
		}
		root, err = security.PhysicalPath(root)
		if err != nil {
			continue
		}
		info, err := os.Lstat(root)
		if err != nil || !info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			continue
		}
		base, err := security.CustomizationPath(root, d.sub)
		if err != nil {
			continue
		}
		entries, _ := os.ReadDir(base)
		for _, e := range entries {
			if e.Type().IsRegular() {
				continue
			}
			md, err := security.CustomizationPath(root, filepath.Join(d.sub, e.Name(), "SKILL.md"))
			if err != nil {
				continue
			}
			info, err := os.Lstat(md)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			s := Skill{root: root, Path: md}
			if _, err = s.Resolve(); err != nil {
				continue
			}
			s.Name, s.Description = metadata(s.Path)
			if s.Name == "" || s.Description == "" || seen[s.Name] {
				continue
			}
			seen[s.Name] = true
			out = append(out, s)
		}
	}
	return out
}

func scalar(s string) string {
	if len(s) > 1 && s[0] == '"' {
		if v, err := strconv.Unquote(s); err == nil {
			return v
		}
	}
	if len(s) > 1 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	}
	v, _, _ := strings.Cut(s, " #")
	return strings.TrimSpace(v)
}

func metadata(path string) (string, string) {
	f, err := os.Open(path)
	if err != nil {
		return "", ""
	}
	defer f.Close()
	sc := bufio.NewScanner(io.LimitReader(f, 64<<10))
	if !sc.Scan() || strings.TrimSpace(strings.TrimPrefix(sc.Text(), "\ufeff")) != "---" {
		return "", ""
	}
	fields := map[string]string{}
	var multiline string
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			if multiline != "" {
				fields[multiline] += " " + strings.TrimSpace(line)
			}
			continue
		}
		multiline = ""
		if strings.TrimSpace(line) == "---" {
			return strings.TrimSpace(fields["name"]), strings.Join(strings.Fields(fields["description"]), " ")
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok || key != "name" && key != "description" {
			continue
		}
		val = strings.TrimSpace(val)
		switch val {
		case "", ">", ">-", ">+", "|", "|-", "|+":
			multiline = key
		default:
			fields[key] = scalar(val)
		}
	}
	return "", ""
}
