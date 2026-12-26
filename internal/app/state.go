package app

import (
	"agy/internal/acp"
	"agy/internal/cascade"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
)

type sessionState struct {
	Mode  string `json:"mode"`
	Model string `json:"model"`
}

func (e *Engine) saveState(id string) error {
	return e.Manager.Store.Append(id, "session_state", sessionState{e.Mode, e.Model})
}

func (e *Engine) resumeState(id string, steps []cascade.Step, out io.Writer) error {
	var saved sessionState
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i].Role != "session_state" {
			continue
		}
		if json.Unmarshal(steps[i].Content, &saved) != nil || !slices.Contains([]string{"auto", "plan", "accept-edits"}, saved.Mode) {
			return errors.New("invalid saved session mode")
		}
		break
	}
	restore := func(explicit bool, stored string, dst *string) string {
		if explicit {
			return "CLI override"
		}
		if stored != "" {
			*dst = stored
			return "restored"
		}
		return "startup default"
	}
	mode := restore(e.ModeSet, saved.Mode, &e.Mode)
	model := restore(e.ModelSet, saved.Model, &e.Model)
	e.planLocked = e.Mode == "plan"
	if saved.Mode != e.Mode || saved.Model != e.Model {
		if err := e.saveState(id); err != nil {
			return err
		}
	}
	fmt.Fprintf(out, "Resumed %s mode=%s (%s) model=%s (%s). Session approvals reset.\n", id, e.Mode, mode, safeField(e.Model), model)
	return nil
}

// ACP runs several sessions concurrently. Never put a resumed session's
// authority or model on the shared server engine.
func (e *Engine) acpRun(ctx context.Context, id, prompt string, emit func(string, string)) (string, error) {
	steps, err := e.Manager.Store.Load(id)
	if err != nil {
		return "", err
	}
	roots := slices.Clone(e.Roots)
	if dir := acp.Cwd(ctx); dir != "" {
		roots[0] = dir
	}
	r := e.runtime(id)
	if r.Roots[0] != roots[0] {
		r.CancelTasks()
		r.CloseMCP()
		e.mu.Lock()
		delete(e.sessions, id)
		delete(e.headers, id)
		e.mu.Unlock()
		r = e.runtime(id)
		r.Roots = roots
	}
	local := &Engine{Options: e.Options, Admin: e.Admin, Config: e.Config, Manager: e.Manager, Client: e.Client, Roots: roots, State: e.State, Profile: e.Profile, Log: e.Log}
	local.Ask = acp.Ask(ctx)
	if err = local.setup(); err != nil {
		return "", err
	}
	if err = local.resumeState(id, steps, io.Discard); err != nil {
		return "", err
	}
	return local.turn(ctx, r, "", prompt, emit)
}
