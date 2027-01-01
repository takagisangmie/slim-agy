package plugins

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeFixture(t *testing.T, root, rel, body string) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func Test165PluginValidateAuthAndThemes(t *testing.T) {
	// 1. Valid plugin with auth.json and themes/*.json
	good := t.TempDir()
	writeFixture(t, good, ".antigravity-plugin/plugin.json", `{"name":"valid-plug","version":"1.0.0"}`)
	writeFixture(t, good, "auth.json", `{"providers":{"gh":{"type":"api_key","optional":true,"domains":["api.github.com"],"delivery":"env","env":{"GH_TOKEN":"token"}}}}`)
	writeFixture(t, good, "assets/bg.png", "png")
	writeFixture(t, good, "themes/night.json", `{"id":"night","label":"Night","theme":{"bg":"#112233"},"wallpapers":{"main":{"src":"assets/bg.png"}}}`)

	rep := Validate(filepath.Join(good, ".antigravity-plugin", "plugin.json"), true)
	if !rep.Valid || rep.Components["themes"] != 1 {
		t.Fatalf("expected valid strict plugin with 1 theme, got %+v", rep)
	}

	// 2. auth.json errors: comments, unknown fields, invalid provider, non-HTTPS oauth2
	for name, body := range map[string]string{
		"comment":     `{/* comment */ "providers":{"a":{"type":"api_key","domains":["example.com"]}}}`,
		"unknown":     `{"providers":{"a":{"type":"api_key","domains":["example.com"],"bogus":1}}}`,
		"empty":       `{"providers":{}}`,
		"bad_type":    `{"providers":{"a":{"type":"magic","domains":["example.com"]}}}`,
		"http_oauth2": `{"providers":{"a":{"type":"oauth2","domains":["example.com"],"oauth2":{"clientId":"id","authorizeUrl":"http://example.com/a","tokenUrl":"https://example.com/t"}}}}`,
		"opt_oauth2":  `{"providers":{"a":{"type":"oauth2","optional":true,"domains":["example.com"],"oauth2":{"clientId":"id","authorizeUrl":"https://example.com/a","tokenUrl":"https://example.com/t"}}}}`,
	} {
		t.Run("auth_"+name, func(t *testing.T) {
			d := t.TempDir()
			writeFixture(t, d, "plugin.json", `{"name":"auth-bad"}`)
			writeFixture(t, d, "auth.json", body)
			r := Validate(d, false)
			if r.Valid || len(r.Errors) == 0 {
				t.Fatalf("expected auth error for %s, got %+v", name, r)
			}
		})
	}

	// 3. Theme errors & warnings
	badTheme := t.TempDir()
	writeFixture(t, badTheme, "plugin.json", `{"name":"theme-check"}`)
	writeFixture(t, badTheme, "theme/misplaced.json", `{}`)
	writeFixture(t, badTheme, "themes/empty-id.json", `{"id":"   "}`)
	writeFixture(t, badTheme, "themes/huge.json", strings.Repeat(" ", 65537))
	writeFixture(t, badTheme, "themes/one.json", `{"id":"dup","extraField":1,"theme":{"fg":"not-hex"},"wallpapers":{"a":{"src":".hidden/pic.png"}}}`)
	writeFixture(t, badTheme, ".hidden/pic.png", "png")
	writeFixture(t, badTheme, "themes/two.json", `{"id":"dup"}`)

	rep = Validate(badTheme, false)
	if rep.Valid || rep.Components["themes"] != 2 {
		t.Fatalf("expected invalid with 2 counted themes, got %+v", rep)
	}
	joinedErr := strings.Join(rep.Errors, "\n")
	joinedWarn := strings.Join(rep.Warnings, "\n")
	for _, want := range []string{"empty or invalid theme id", "up to 65536 bytes"} {
		if !strings.Contains(joinedErr, want) {
			t.Fatalf("missing error %q in %q", want, joinedErr)
		}
	}
	for _, want := range []string{"use themes/*.json", "duplicate theme id", "unknown field", "invalid color", "wallpaper path dropped by bundle"} {
		if !strings.Contains(joinedWarn, want) {
			t.Fatalf("missing warning %q in %q", want, joinedWarn)
		}
	}
}

func Test165PluginEscapingManifestSymlinkRejected(t *testing.T) {
	outside := t.TempDir()
	writeFixture(t, outside, "plugin.json", `{"name":"escaped"}`)
	dir := t.TempDir()
	linkDst := filepath.Join(dir, ".antigravity-plugin")
	err := os.Symlink(outside, linkDst)
	if err != nil && runtime.GOOS == "windows" {
		if out, e := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", linkDst, outside).CombinedOutput(); e != nil {
			t.Fatal(e, string(out))
		}
	} else if err != nil {
		t.Fatal(err)
	}
	rep := Validate(dir, false)
	if rep.Valid || rep.Name == "escaped" {
		t.Fatalf("escaping manifest directory should be rejected before reading: %+v", rep)
	}
}
