package sensitivity

import (
	"agy/internal/security/toolclassify"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
)

type Tracker struct{ taint, sensitive atomic.Bool }

func IsSensitive(path string) bool {
	name := strings.ToLower(filepath.Base(path))
	switch name {
	case ".env", "id_rsa", "id_dsa", "id_ed25519", "id_ecdsa", "credentials", ".netrc", "_netrc", "auth.json", "secrets":
		return true
	}
	switch filepath.Ext(name) {
	case ".key", ".pem", ".p12", ".pfx", ".ppk":
		return true
	}
	return strings.HasPrefix(name, ".env.") || strings.HasPrefix(name, "credentials.") || strings.HasPrefix(name, "secrets.") || strings.Contains(name, "private_key")
}
func (t *Tracker) ObserveSensitive() {
	if t != nil {
		t.sensitive.Store(true)
	}
}
func (t *Tracker) Sensitive() bool { return t != nil && t.sensitive.Load() }

func (t *Tracker) ObserveExternal() {
	if t != nil {
		t.taint.Store(true)
	}
}
func (t *Tracker) Check(name, path string) error {
	if t.Sensitive() {
		switch toolclassify.Classify(name, path) {
		case toolclassify.Irreversible, toolclassify.ControlEdit, toolclassify.ExternalRead, toolclassify.Outbound:
			return errors.New("review required after sensitive file access")
		}
	}
	if t == nil || !t.taint.Load() {
		return nil
	}
	switch toolclassify.Classify(name, path) {
	case toolclassify.ControlEdit, toolclassify.Irreversible, toolclassify.Outbound, toolclassify.ExternalRead:
		return errors.New("policyguardian requires review after untrusted input")
	}
	return nil
}
