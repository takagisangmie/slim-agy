package harness

import "errors"

type Model struct{ ID, Effort string }
type PlanExecute struct {
	Planner, Executor Model
	Planning          bool
	Handoff           string
}

func (p PlanExecute) Dual() bool { return p.Planner != p.Executor }
func (p PlanExecute) Current() Model {
	if p.Planning {
		return p.Planner
	}
	return p.Executor
}
func (p *PlanExecute) Transfer(name, message string) error {
	if message == "" {
		return errors.New("handoff needs a plan or reason")
	}
	switch name {
	case "exit_plan_mode":
		if !p.Planning {
			return errors.New("already executing")
		}
		p.Planning = false
	case "enter_plan_mode":
		if p.Planning {
			return errors.New("already planning")
		}
		p.Planning = true
	default:
		return errors.New("invalid handoff")
	}
	p.Handoff = message
	return nil
}
