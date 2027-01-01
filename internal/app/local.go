package app

import (
	"agy/internal/cascade"
	"agy/internal/harness"
	"agy/internal/provider"
	"agy/internal/security"
	"agy/internal/tools"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"unicode"
)

var commands = strings.Fields("/add-dir /agents /artifact /artifacts /boost /branches /btw /changelog /clear /compact /config /context /copy /cost /deepagent /diff /effort /exit /export /fork /goal /grill-me /help /history /hooks /last /learn /login /logout /mcp /memory /mode /model /new /open /permissions /plan /plugin /plugins /projects /quit /quota /rename /review-agent /resume /rewind /rules /settings /skills /status /steps /swarm /tasks /teamwork /teamwork-colosseum /teamwork-discover /teamwork-document /teamwork-lean /teamwork-orchestrator /teamwork-optimizer /teamwork-pipeline /teamwork-proof /teamwork-swe /thinking /title /undo /usage")

// Use the first sentence in the user's own language without an extra model call.
func localTitle(prompt string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(prompt), "\n")
	line = strings.Join(strings.Fields(safeField(security.Redact(line))), " ")
	if strings.HasPrefix(line, "/") || strings.HasPrefix(line, "<") {
		return ""
	}
	for i, c := range line {
		if strings.ContainsRune("。！？!?", c) {
			line = line[:i]
			break
		}
	}
	switch strings.ToLower(strings.Trim(line, " .,!，。！")) {
	case "hi", "hello", "hey", "hello there", "good morning", "thank you", "thanks", "你好", "您好", "谢谢", "早上好":
		return ""
	}
	if len(strings.Fields(line)) == 1 && strings.IndexFunc(line, func(r rune) bool {
		return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana) || !unicode.IsLetter(r)
	}) < 0 {
		return ""
	}
	rs := []rune(line)
	if len(rs) > 72 {
		return string(rs[:71]) + "…"
	}
	return line
}
func closest(cmd string) string {
	best, score := "/help", len(cmd)+2
	for _, word := range commands {
		prev := make([]int, len(word)+1)
		for i := range prev {
			prev[i] = i
		}
		for i := range len(cmd) {
			diag := prev[0]
			prev[0] = i + 1
			for j := range len(word) {
				cost := 1
				if cmd[i] == word[j] {
					cost = 0
				}
				prev[j+1], diag = min(prev[j]+1, prev[j+1]+1, diag+cost), prev[j+1]
			}
		}
		if n := prev[len(word)]; n < score {
			score = n
			best = word
		}
	}
	if score > 3 {
		return "/help"
	}
	return best
}
func (e *Engine) status(id string, out io.Writer) error {
	if e.interactiveText() {
		history, err := e.history(id)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "session=%s\nmode=%s  model=%s\nContext  ~%d / %d tokens  %d messages\n", id, e.Mode, safeField(e.Model), harness.EstimateTokens(history), e.Config.Window, len(history))
		return e.usage([]string{id}, out)
	}
	report, err := e.usageReport(context.Background(), id)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "session=%s mode=%s model=%s %s\n", id, e.Mode, safeField(e.Model), report)
	return nil
}

func (e *Engine) inspect(id, cmd, arg string, out io.Writer) error {
	if cmd == "/branches" {
		ids, err := e.Manager.Store.List()
		if err != nil {
			return err
		}
		fmt.Fprintln(out, "Current session", id)
		found := false
		for _, child := range ids {
			steps, err := e.Manager.Store.Load(child)
			if err != nil {
				return err
			}
			for i := len(steps) - 1; i >= 0; i-- {
				if steps[i].Role == "fork" {
					var link struct{ Source string }
					if json.Unmarshal(steps[i].Content, &link) == nil && cascade.ValidID(link.Source) {
						fmt.Fprintf(out, "%s -> %s\n", link.Source, child)
						found = true
					}
					break
				}
			}
		}
		if !found {
			fmt.Fprintln(out, "No session forks.")
		}
		return nil
	}
	steps, err := e.Manager.Store.Load(id)
	if err != nil {
		return err
	}
	if cmd == "/last" {
		for i := len(steps) - 1; i >= 0; i-- {
			if steps[i].Role != "tool" {
				continue
			}
			var replies []provider.Block
			if err := json.Unmarshal(steps[i].Content, &replies); err != nil {
				return err
			}
			for _, reply := range replies {
				fmt.Fprintln(out, plain(security.Redact(reply.ToolUseID+"\n"+reply.Content)))
			}
			return nil
		}
		fmt.Fprintln(out, "No tool results.")
		return nil
	}
	var b strings.Builder
	for _, step := range steps {
		var text string
		switch step.Role {
		case "user":
			if err = json.Unmarshal(step.Content, &text); err != nil {
				return err
			}
		case "assistant":
			if cmd == "/history" {
				continue
			}
			var answer provider.Response
			if err = json.Unmarshal(step.Content, &answer.Content); err != nil {
				return err
			}
			text = answer.Text()
		default:
			continue
		}
		if text != "" {
			fmt.Fprintf(&b, "%s: %s\n", step.Role, plain(security.Redact(text)))
		}
	}
	if cmd == "/history" {
		if b.Len() == 0 {
			fmt.Fprintln(out, "No user messages.")
		} else {
			fmt.Fprint(out, b.String())
		}
		return nil
	}
	if e.Mode == "plan" {
		return errors.New("plan mode is read-only")
	}
	if arg == "" {
		arg = "session-" + id + ".txt"
	}
	arg = strings.Trim(arg, "\"")
	if _, err = e.terminalTool(context.Background(), id, "write_file", tools.Args{Path: arg, Content: b.String()}); err != nil {
		return err
	}
	fmt.Fprintln(out, "Exported redacted text to", security.Redact(filepath.Clean(arg)))
	return nil
}
func (e *Engine) compactReport(ctx context.Context, id, focus string, out io.Writer) error {
	before, err := e.history(id)
	if err != nil {
		return err
	}
	if len(before) == 0 {
		return errors.New("No messages to compact.")
	}
	if err = e.compact(ctx, id, focus); err != nil {
		return err
	}
	after, err := e.history(id)
	if err == nil {
		fmt.Fprintf(out, "Compacted messages %d -> %d. Focus %s\n", len(before), len(after), security.Redact(focus))
	}
	return err
}
func (e *Engine) browseMCP(ctx context.Context, id, arg string, out io.Writer) error {
	action, rest, _ := strings.Cut(arg, " ")
	server, rest, _ := strings.Cut(rest, " ")
	name := map[string]string{"tools": "list_mcp_tools", "resources": "list_resources", "read": "read_resource", "prompts": "list_mcp_prompts", "get": "get_mcp_prompt"}[action]
	if server == "" || name == "" {
		return errors.New("usage: /mcp tools|resources|read|prompts|get SERVER [URI|NAME [JSON]]")
	}
	a := tools.Args{Server: server}
	if action == "read" {
		a.URI = rest
	}
	if action == "get" {
		key, raw, _ := strings.Cut(rest, " ")
		a.Name = key
		if raw != "" {
			if err := json.Unmarshal([]byte(raw), &a.Arguments); err != nil {
				return err
			}
		}
	}
	result, err := e.terminalTool(ctx, id, name, a)
	if err == nil {
		fmt.Fprintln(out, plain(security.Redact(result.Text)))
	}
	return err
}

func (e *Engine) agentView(out io.Writer, filter string) error {
	rows, err := e.Manager.Store.Summaries(filter == "" && permitted(e.Config.ShowHeadlessSessions))
	if err != nil {
		return err
	}
	found := 0
	for _, row := range rows {
		label := safeField(row.Title)
		if filter != "" && !strings.Contains(strings.ToLower(label+" "+row.ID), strings.ToLower(filter)) {
			continue
		}
		if row.Headless {
			label += " [headless]"
		}
		fmt.Fprintln(out, strings.TrimSpace(row.ID+" "+label))
		found++
	}
	if found == 0 {
		fmt.Fprintln(out, "No saved sessions.")
	}
	return nil
}
