package tools

import (
	"agy/internal/cascade"
	"agy/internal/overlay"
	"agy/internal/security"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

func WaitMillis(v int) int { return max(500, min(v, 10000)) }

type Task struct {
	mu     sync.Mutex
	ID     string
	cancel context.CancelFunc
	done   chan struct{}
	stdin  io.WriteCloser
	output strings.Builder
	log    *taskLog
	err    error
}

func (t *Task) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.log != nil {
		t.log.write(b)
		t.log.appendPending(time.Now(), t.output.String())
		return len(b), nil
	}
	return t.output.Write(b)
}
func (t *Task) statusHeaderLocked() string {
	state := "RUNNING"
	select {
	case <-t.done:
		state = "DONE"
		if t.err != nil {
			state = "ERROR " + t.err.Error()
		}
	default:
	}
	return fmt.Sprintf("TaskId=%s %s\n", t.ID, state)
}

func (ts *Tasks) TakeNotifications() []string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	notices := ts.notices
	ts.notices = nil
	return notices
}

func (ts *Tasks) notifyAfter(t *Task, delay time.Duration) {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-t.done:
		return
	case <-timer.C:
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	select {
	case <-t.done:
		return
	default:
	}
	ts.notices = append(ts.notices, fmt.Sprintf("TaskId=%s still running after %s. Check with manage_task.", t.ID, delay))
}

type Tasks struct {
	notices []string
	mu      sync.Mutex
	items   map[string]*Task
}

func (r *Runtime) newTask(ctx context.Context, daemon bool) (*Task, context.Context, func(error)) {
	ctx, cancel := context.WithCancel(ctx)
	t := &Task{ID: cascade.ID(), cancel: cancel, done: make(chan struct{})}
	r.Tasks.mu.Lock()
	if r.Tasks.items == nil {
		r.Tasks.items = map[string]*Task{}
	}
	r.Tasks.items[t.ID] = t
	r.Tasks.mu.Unlock()
	end := r.Manager.Track(r.ID, daemon)
	return t, ctx, func(e error) {
		t.mu.Lock()
		t.closeLog()
		t.err = e
		close(t.done)
		t.mu.Unlock()
		cancel()
		end()
	}
}
func (r *Runtime) manage(a Args) (Result, error) {
	r.Tasks.mu.Lock()
	t := r.Tasks.items[a.TaskID]
	var ids []string
	if a.Action == "list" {
		for id := range r.Tasks.items {
			ids = append(ids, id)
		}
	}
	r.Tasks.mu.Unlock()
	if a.Action == "list" {
		sort.Strings(ids)
		return text(encode(ids)), nil
	}
	if t == nil {
		return Result{}, errors.New("unknown task")
	}
	switch a.Action {
	case "kill":
		t.cancel()
		<-t.done
	case "send_input":
		t.mu.Lock()
		in := t.stdin
		t.mu.Unlock()
		if in == nil {
			return Result{}, errors.New("no input stream")
		}
		if _, e := io.WriteString(in, a.Input); e != nil {
			return Result{}, e
		}
	case "log", "output":
		t.mu.Lock()
		defer t.mu.Unlock()
		s := t.output.String()
		if a.ByteOffset < 0 || a.ByteOffset > len(s) {
			return Result{}, errors.New("invalid task log offset")
		}
		s = s[a.ByteOffset:]
		n := boundary(s, min(len(s), ReadLimit))
		return text(fmt.Sprintf("TaskId=%s ByteOffset=%d\n%s", t.ID, a.ByteOffset+n, security.Redact(s[:n]))), nil
	case "status":
	default:
		return Result{}, errors.New("invalid task action")
	}
	return r.taskResult(t, false)
}
func CommandEnv() []string {
	var env []string
	for _, entry := range os.Environ() {
		k, _, _ := strings.Cut(entry, "=")
		k = strings.ToUpper(k)
		if k == "AGY_CLONE_BIN" || k == "AGY_E2E_LIVE" {
			continue
		}
		if strings.Contains(k, "TOKEN") || strings.Contains(k, "PASSWORD") || strings.Contains(k, "SECRET") || strings.Contains(k, "KEY") || strings.HasPrefix(k, "ANTHROPIC_") || strings.HasPrefix(k, "OTEL_") {
			continue
		}
		env = append(env, entry)
	}
	return env
}
func workflowPython(configured string) (string, error) {
	if configured != "" {
		return configured, nil
	}
	if path := os.Getenv("ANTIGRAVITY_PYTHON"); path != "" {
		return path, nil
	}
	if path, err := overlay.ExtractZip("python", ""); err == nil {
		return path, nil
	} else if !errors.Is(err, overlay.ErrUnavailable) {
		return "", err
	}
	for _, name := range pythonNames {
		if path, err := exec.LookPath(name); err == nil {
			return path, nil
		}
	}
	return "", errors.New("no embedded or system Python interpreter available")
}
func (r *Runtime) command(ctx context.Context, a Args, workflow bool) (Result, error) {
	if a.NotificationTimeoutSeconds < 0 || a.NotificationTimeoutSeconds > 86400 {
		return Result{}, fmt.Errorf("NotificationTimeoutSeconds must be between 0 and 86400")
	}
	var cmd *exec.Cmd
	if workflow {
		if (a.Script == "") == (a.ScriptPath == "") {
			return Result{}, errors.New("provide exactly one script source")
		}
		script := a.Script
		if a.ScriptPath != "" {
			path, e := security.Resolve(r.Roots, a.ScriptPath, false)
			if e != nil {
				return Result{}, e
			}
			f, e := os.Open(path)
			if e != nil {
				return Result{}, e
			}
			defer f.Close()
			b, e := io.ReadAll(io.LimitReader(f, (1<<20)+1))
			if e != nil {
				return Result{}, e
			}
			script = string(b)
		}
		if len(script) > 1<<20 {
			return Result{}, errors.New("workflow exceeds 1 MiB")
		}
		py, e := workflowPython(r.Python)
		if e != nil {
			return Result{}, e
		}
		cmd = exec.Command(py, append([]string{"-B", "-X", "utf8", "-"}, a.Args...)...)
		a.Input = script + "\n"
	} else {
		if a.CommandLine == "" {
			return Result{}, errors.New("missing command")
		}
		cmd = Shell(a.CommandLine)
	}
	dir := r.Roots[0]
	if a.Cwd != "" {
		var e error
		dir, e = security.Resolve(r.Roots, a.Cwd, false)
		if e != nil {
			return Result{}, e
		}
	}
	cmd.Dir = dir
	cmd.Env = CommandEnv()
	t, run, finish := r.newTask(ctx, a.IsDaemon)
	if !a.Sync || a.IsDaemon {
		t.mu.Lock()
		t.startLog(r)
		t.mu.Unlock()
	}
	if a.MaxTimeoutMs > 0 && !a.IsDaemon {
		var cancel context.CancelFunc
		run, cancel = context.WithTimeout(run, time.Duration(a.MaxTimeoutMs)*time.Millisecond)
		old := finish
		finish = func(e error) { cancel(); old(e) }
	}
	in, e := cmd.StdinPipe()
	if e != nil {
		finish(e)
		return Result{}, e
	}
	t.mu.Lock()
	t.stdin = in
	t.mu.Unlock()
	pr, pw, e := os.Pipe()
	if e != nil {
		in.Close()
		finish(e)
		return Result{}, e
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	job, e := security.NewJob()
	if e == nil {
		e = job.Start(cmd)
	}
	pw.Close()
	if e != nil {
		if job != nil {
			job.Close()
		}
		pr.Close()
		in.Close()
		finish(e)
		return Result{}, e
	}
	go func() {
		copied := make(chan struct{})
		go func() { _, _ = io.Copy(t, pr); pr.Close(); close(copied) }()
		closeJob := sync.OnceFunc(func() { _ = job.Close() })
		stop := context.AfterFunc(run, closeJob)
		err := cmd.Wait()
		stop()
		closeJob()
		<-copied
		if run.Err() != nil {
			err = run.Err()
		}
		finish(err)
	}()
	if a.Input != "" {
		go func() { _, _ = io.WriteString(in, a.Input); _ = in.Close() }()
	}
	if r.Record != nil {
		record := map[string]any{"id": t.ID, "daemon": a.IsDaemon}
		if t.log != nil {
			record["output_path"] = t.log.path
		}
		if e = r.Record("task", record); e != nil {
			t.cancel()
			return Result{}, e
		}
	}
	if a.NotificationTimeoutSeconds > 0 && !a.Sync {
		go r.Tasks.notifyAfter(t, time.Duration(a.NotificationTimeoutSeconds)*time.Second)
	}
	if a.Sync {
		<-t.done
	} else {
		select {
		case <-t.done:
		case <-time.After(time.Duration(WaitMillis(a.WaitMsBeforeAsync)) * time.Millisecond):
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}
	}
	return r.taskResult(t, true)
}

type Cron [5]map[int]bool

func ParseCron(s string) (Cron, error) {
	var c Cron
	fields := strings.Fields(s)
	bad := errors.New("invalid five-field cron")
	if len(fields) != 5 {
		return c, bad
	}
	for i, f := range fields {
		c[i] = map[int]bool{}
		lo := []int{0, 0, 1, 1, 0}[i]
		hi := []int{59, 23, 31, 12, 7}[i]
		for part := range strings.SplitSeq(f, ",") {
			rng, stride, has := strings.Cut(part, "/")
			step := 1
			if has {
				var e error
				step, e = strconv.Atoi(stride)
				if e != nil || step < 1 || step > hi+1 {
					return c, bad
				}
			}
			start, end := lo, hi
			if rng != "*" {
				a, b, pair := strings.Cut(rng, "-")
				var e error
				start, e = strconv.Atoi(a)
				if e != nil {
					return c, bad
				}
				if pair {
					end, e = strconv.Atoi(b)
					if e != nil {
						return c, bad
					}
				} else if !has {
					end = start
				}
			}
			if start < lo || end > hi || start > end {
				return c, bad
			}
			for v := start; v <= end; v += step {
				if i == 4 && v == 7 {
					c[i][0] = true
				} else {
					c[i][v] = true
				}
			}
		}
	}
	return c, nil
}
func (c Cron) Next(t time.Time) (time.Time, error) {
	for n, k := t.Truncate(time.Minute).Add(time.Minute), 0; k < 8*366*1440; k, n = k+1, n.Add(time.Minute) {
		day, dow := c[2][n.Day()], c[4][int(n.Weekday())]
		ok := day && dow
		if len(c[2]) < 31 && len(c[4]) < 7 {
			ok = day || dow
		}
		if c[0][n.Minute()] && c[1][n.Hour()] && ok && c[3][int(n.Month())] {
			return n, nil
		}
	}
	return time.Time{}, errors.New("unreachable cron")
}
func (r *Runtime) schedule(ctx context.Context, a Args) (Result, error) {
	if (a.DurationSeconds > 0) == (a.CronExpression != "") || a.DurationSeconds < 0 {
		return Result{}, errors.New("provide duration or cron exclusively")
	}
	var cron Cron
	var e error
	if a.CronExpression != "" {
		cron, e = ParseCron(a.CronExpression)
		if e != nil {
			return Result{}, e
		}
	}
	var condition string
	var msgCondition string
	initialBoard := 0
	if tc := strings.TrimSpace(a.TimerCondition); tc != "" && !strings.EqualFold(tc, "never") {
		if strings.EqualFold(tc, "any") || cascade.ValidID(tc) && !strings.ContainsAny(tc, "/\\.") {
			resolved, resErr := security.Resolve(r.Roots, filepath.Clean(tc), false)
			if resErr == nil {
				if _, stErr := os.Stat(resolved); stErr == nil {
					condition = resolved
				}
			}
			if condition == "" {
				msgCondition = tc
				if r.Team != nil {
					r.Team.mu.Lock()
					initialBoard = len(r.Team.Board)
					r.Team.mu.Unlock()
				}
				if resErr == nil && !strings.EqualFold(tc, "any") {
					condition = resolved
				}
			}
		} else {
			condition, e = security.Resolve(r.Roots, filepath.Clean(tc), false)
			if e != nil {
				return Result{}, e
			}
		}
	}
	t, run, finish := r.newTask(ctx, a.IsDaemon)
	go func() {
		var err error
		defer func() { finish(err) }()
		for i := 0; a.MaxIterations <= 0 || i < a.MaxIterations; i++ {
			delay := time.Duration(a.DurationSeconds) * time.Second
			if a.CronExpression != "" {
				next, e := cron.Next(time.Now())
				if e != nil {
					err = e
					return
				}
				delay = time.Until(next)
			}
			alarm := time.NewTimer(delay)
			for waiting := true; waiting; {
				var check <-chan time.Time
				var boardChanged <-chan struct{}
				if msgCondition != "" && r.Team != nil {
					r.Team.mu.Lock()
					matched := false
					for _, p := range r.Team.Board[initialBoard:] {
						if strings.EqualFold(msgCondition, "any") && (p.To == "" || p.To == r.ID) || p.From == msgCondition {
							matched = true
							break
						}
					}
					boardChanged = r.Team.changed
					r.Team.mu.Unlock()
					if matched {
						alarm.Stop()
						_, _ = io.WriteString(t, "TimerCondition met")
						return
					}
				}
				if condition != "" {
					if _, e := os.Stat(condition); e == nil {
						alarm.Stop()
						_, _ = io.WriteString(t, "TimerCondition met")
						return
					}
					check = time.After(100 * time.Millisecond)
				}
				select {
				case <-run.Done():
					alarm.Stop()
					err = run.Err()
					return
				case <-boardChanged:
				case <-check:
				case <-alarm.C:
					waiting = false
				}
			}
			_, _ = io.WriteString(t, a.Prompt+"\n")
			if r.Record != nil {
				err = r.Record("timer", a.Prompt)
				if err != nil {
					return
				}
			}
			if a.CronExpression == "" {
				return
			}
		}
	}()
	return text("TaskId=" + t.ID), nil
}

// Cancel daemons too, even when started outside a foreground execution lease.
func (r *Runtime) CancelTasks() {
	if r.Tasks == nil {
		return
	}
	r.Tasks.mu.Lock()
	batch := make([]*Task, 0, len(r.Tasks.items))
	for _, t := range r.Tasks.items {
		t.cancel()
		batch = append(batch, t)
	}
	r.Tasks.mu.Unlock()
	for _, t := range batch {
		<-t.done
	}
}
