package tools

import (
	"agy/internal/security"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

type Step struct {
	Title  string `json:"title"`
	Status string `json:"status"`
}
type Question struct {
	Question string   `json:"question"`
	Options  []string `json:"options"`
	Multi    bool     `json:"is_multi_select,omitempty"`
}

var statuses = []string{"pending", "in_progress", "done", "skipped", "failed"}

func interactionSchema(field string) map[string]any {
	type obj = map[string]any
	str := obj{"type": "string", "minLength": 1}
	item := obj{"type": "object"}
	schema := obj{"type": "array", "minItems": 1, "items": item}
	if field == "steps" {
		schema["maxItems"] = 12
		item["required"] = []string{"title", "status"}
		item["properties"] = obj{"title": str, "status": obj{"type": "string", "enum": statuses}}
	} else {
		item["required"] = []string{"question", "options"}
		item["properties"] = obj{"question": str, "options": obj{"type": "array", "items": str}, "is_multi_select": obj{"type": "boolean"}}
	}
	return schema
}

func (r *Runtime) updateSteps(steps []Step) (Result, error) {
	if len(steps) < 1 || len(steps) > 12 {
		return Result{}, errors.New("expected 1 to 12 steps")
	}
	for i, s := range steps {
		if strings.TrimSpace(s.Title) == "" || !slices.Contains(statuses, s.Status) {
			return Result{}, errors.New("invalid step title or status")
		}
		steps[i].Title = security.Redact(s.Title)
	}
	var task strings.Builder
	for _, s := range steps {
		mark := " "
		if s.Status == "done" {
			mark = "x"
		}
		fmt.Fprintf(&task, "- [%s] %s (%s)\n", mark, s.Title, s.Status)
	}
	r.stepsMu.Lock()
	defer r.stepsMu.Unlock()
	if r.State != "" && (r.Enabled == nil || r.Enabled("write_artifact")) {
		if _, err := r.artifact("write_artifact", Args{Path: "task.md", Content: task.String()}); err != nil {
			return Result{}, err
		}
	}
	if err := r.Record("steps", steps); err != nil {
		return Result{}, err
	}
	r.Steps = slices.Clone(steps)
	if r.Emit != nil {
		r.Emit("steps", encode(steps))
	}
	return text("steps updated"), nil
}

func (r *Runtime) askQuestions(qs []Question) (Result, error) {
	if len(qs) == 0 {
		return Result{}, errors.New("expected questions")
	}
	for _, q := range qs {
		if strings.TrimSpace(q.Question) == "" || q.Options == nil {
			return Result{}, errors.New("expected question and options")
		}
		for _, s := range q.Options {
			if strings.TrimSpace(s) == "" {
				return Result{}, errors.New("empty option")
			}
		}
	}
	if r.Ask == nil {
		return text(encode(map[string]any{"status": "non_interactive", "questions": qs, "answers": []string{}})), nil
	}
	answers := make([][]string, 0, len(qs))
	for _, q := range qs {
		var b strings.Builder
		fmt.Fprintln(&b, q.Question)
		for i, opt := range q.Options {
			fmt.Fprintf(&b, "%d. %s\n", i+1, opt)
		}
		if len(q.Options) > 0 {
			if q.Multi {
				b.WriteString("Choose numbers separated by commas or type an answer. ")
			} else {
				b.WriteString("Choose one number or type an answer. ")
			}
		}
		b.WriteString("> ")
		s, err := r.Ask(security.Redact(b.String()))
		if err != nil {
			return Result{}, err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return Result{}, errors.New("empty answer")
		}
		choice := []string{s}
		if len(q.Options) > 0 && strings.Trim(s, "0123456789, ，\t") == "" {
			nums := strings.FieldsFunc(s, func(c rune) bool { return c == ',' || c == '，' || c == ' ' || c == '\t' })
			if len(nums) == 0 || len(nums) > 1 && !q.Multi {
				return Result{}, errors.New("invalid number of selections")
			}
			choice = nil
			for _, v := range nums {
				n, err := strconv.Atoi(v)
				if err != nil || n < 1 || n > len(q.Options) {
					return Result{}, errors.New("selection outside options")
				}
				if !slices.Contains(choice, q.Options[n-1]) {
					choice = append(choice, q.Options[n-1])
				}
			}
		}
		answers = append(answers, choice)
	}
	return text(encode(map[string]any{"status": "answered", "answers": answers})), nil
}
