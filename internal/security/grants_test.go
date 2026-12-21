package security

import (
	"path/filepath"
	"testing"
)

func TestExactGrantLimits(t *testing.T) {
	for _, target := range []string{"*", "echo *", "regex:^echo", "ReGeX:.*", "~", "/", "/tmp/..", `\`, "C:", `C:\`, `\\?\C:\`, `\\host\share`, "file:///", "file://host/share", "file:///D%3A%5C", "file:%252F", "vscode-remote://host/", "bad\u200cname"} {
		for _, action := range []string{"read_file", "write_file", "command"} {
			if action == "command" && target != "*" && target != "echo *" && target != "bad\u200cname" && target != "regex:^echo" && target != "ReGeX:.*" {
				continue
			}
			if action != "command" && target == "regex:^echo" {
				continue
			}
			r := Resource{Action: action, Target: target, RequireExactMatch: true}
			if ValidateGrant(Grant{Allow, action, target}, r) == nil {
				t.Errorf("accepted %s(%s)", action, target)
			}
		}
	}
	r := Resource{Action: "write_file", Target: "notes.md", RequireExactMatch: true}
	if ValidateGrant(Grant{Allow, "read_file", "notes.md"}, r) != nil || ValidateGrant(Grant{Allow, "read_file", "elsewhere"}, r) == nil {
		t.Fatal("bad narrowing")
	}
	var s PermissionGrantStore
	s.AddGrants(Grant{Allow, "command", "regex:.*"}, Grant{Allow, "command", "*"}, Grant{Allow, "read_file", "*"})
	s.CommandAllow = []string{"*", "regex:.*"}
	for _, a := range []string{"command", "read_file"} {
		if s.Decide(Resource{Action: a, Target: "notes.md", RequireExactMatch: true}) != Ask {
			t.Fatal(a)
		}
	}
}
func TestLauncherAndEscapedPolicy(t *testing.T) {
	for _, ext := range []string{".exe", ".CMD", ".bat", ".com"} {
		for _, cmd := range []string{"tool", `"C:\Program Files\tool"`} {
			line := cmd + ext
			if cmd[0] == '"' {
				line = cmd[:len(cmd)-1] + ext + `"`
			}
			if got := CommandSuggestion(line + " foo.exe"); got != cmd+" foo.exe" {
				t.Fatal(got)
			}
		}
	}
	var s PermissionGrantStore
	s.AddGrants(Grant{Allow, "command", `a\bc`}, Grant{Deny, "command", "abc"}, Grant{Deny, "command", `C:\bin\app`}, Grant{Allow, "command", "C:binapp"}, Grant{Ask, "command", "def"}, Grant{Allow, "command", `d\ef`})
	for line, want := range map[string]Access{`a\bc`: Deny, `C:\bin\app`: Deny, `d\ef`: Ask, "abc.cmd": Deny} {
		if got := s.Decide(Resource{Action: "command", Target: line, Shell: "cmd.exe"}); got != want {
			t.Errorf("%q got %v", line, got)
		}
	}
}
func TestExpandHomeLiteral(t *testing.T) {
	h := t.TempDir()
	t.Setenv("USERPROFILE", h)
	t.Setenv("HOME", h)
	for input, want := range map[string]string{"~": h, "~/test": filepath.Join(h, "test"), `~\test`: filepath.Join(h, "test"), "~backup": "~backup", "~backup/file": "~backup/file", "dir/~": "dir/~"} {
		if got := ExpandHome(input); got != want {
			t.Errorf("%q got %s", input, got)
		}
	}
}
