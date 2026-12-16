package sensitivity

import (
	"agy/internal/security/toolclassify"
	"errors"
	"sync/atomic"
)

type Tracker struct{ taint atomic.Bool }

func (t *Tracker) ObserveExternal() {
	if t != nil {
		t.taint.Store(true)
	}
}
func (t *Tracker) Check(name, path string) error {
	if t == nil || !t.taint.Load() {
		return nil
	}
	switch toolclassify.Classify(name, path) {
	case toolclassify.ControlEdit, toolclassify.Irreversible, toolclassify.Outbound, toolclassify.ExternalRead:
		return errors.New("policyguardian requires review after untrusted input")
	}
	return nil
}
