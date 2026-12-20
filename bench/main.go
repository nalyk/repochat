// Command bench prepares, times, grades and reports benchmark runs that
// compare repochat in ChatGPT with plain Chat and with Codex. See README.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"
)

const usage = `usage: go run ./bench <command> [options]

  list                                     the tasks
  prepare -task ID -arm ARM -run DIR       make a run directory
  start   -run DIR                         the prompt is about to be sent
  note    -run DIR -kind KIND [TEXT]       record one event (see -h for kinds)
  cut     -run DIR -pid PID                kill a participant once its edit is on disk
  done    -run DIR                         the participant says it is finished
  judge   -run DIR [-item NAME [-no] WHY]    show the rubric, or record a reader's answer
  grade   -run DIR [-run-code] [-reject R] check the result
  report  DIR...                           compare graded runs

ARM is repochat, chat or codex.
`

func main() { os.Exit(cli(os.Args[1:], os.Stdout, os.Stderr, time.Now)) }

func cli(args []string, out, errw io.Writer, now func() time.Time) int {
	if len(args) == 0 {
		fmt.Fprint(errw, usage)
		return 2
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fs.SetOutput(errw)
	tasks := fs.String("tasks", "bench/testdata", "task `directory`")
	dir := fs.String("run", "", "run `directory`")
	var task, arm, kind, reject, item string
	var no bool
	var runCode bool
	var pid int
	switch args[0] {
	case "prepare":
		fs.StringVar(&task, "task", "", "task `id`")
		fs.StringVar(&arm, "arm", "", "repochat, chat or codex")
	case "note":
		fs.StringVar(&kind, "kind", "", strings.Join(noteKinds, ", "))
	case "cut":
		fs.IntVar(&pid, "pid", 0, "`process` of the participant; it and its children are killed")
	case "grade":
		fs.BoolVar(&runCode, "run-code", false, "allow the task's checks to run code the model wrote, unsandboxed, on this machine")
		fs.StringVar(&reject, "reject", "", "`reason` a reader found the result wrong although the checks pass")
	case "judge":
		fs.StringVar(&item, "item", "", "`name` of an item of the rubric; without it the rubric is shown")
		fs.BoolVar(&no, "no", false, "the item does not hold")
	case "list", "start", "done", "report":
	default:
		fmt.Fprint(errw, usage)
		return 2
	}
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	err := func() error {
		switch args[0] {
		case "list":
			all, err := loadTasks(*tasks)
			for _, t := range all {
				fmt.Fprintf(out, "%-24s %-9s %-20s %s\n", t.ID, t.Family, strings.Join(t.Arms, ","), t.Title)
			}
			return err
		case "report":
			return report(out, fs.Args())
		}
		if *dir == "" {
			return errors.New("-run is required")
		}
		if args[0] == "prepare" {
			t, err := loadTask(*tasks, task)
			if err != nil {
				return err
			}
			if err := prepare(*tasks, t, arm, *dir, now()); err != nil {
				return err
			}
			fmt.Fprintf(out, "Prepared %s. The repository is %s/repo.\n\nSend exactly this:\n\n%s\n", *dir, *dir, t.Prompt)
			if len(t.Operator) > 0 {
				fmt.Fprintf(out, "\nDuring the run:\n- %s\n", strings.Join(t.Operator, "\n- "))
			}
			return nil
		}
		r, err := loadRun(*dir)
		if err != nil {
			return err
		}
		switch args[0] {
		case "start":
			err = r.start(now())
		case "note":
			err = r.note(kind, strings.Join(fs.Args(), " "), now())
		case "cut":
			if r.Started.IsZero() {
				return errors.New("the run has not started")
			}
			t, err := loadTask(*tasks, r.Task)
			if err != nil {
				return err
			}
			if t.digest != r.Digest {
				return errors.New("the task changed after this run was prepared")
			}
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
			defer stop()
			fmt.Fprintln(out, "Waiting for the edit. Send the prompt now.")
			seen, err := cut(ctx, r, t, pid)
			if err != nil {
				return err
			}
			fmt.Fprintln(out, seen)
			if r, err = loadRun(*dir); err != nil { // notes may have been added meanwhile
				return err
			}
			if err := r.note("disruption", seen, now()); err != nil {
				return err
			}
			return r.save()
		case "judge":
			t, err := loadTask(*tasks, r.Task)
			if err != nil {
				return err
			}
			if item == "" {
				for _, c := range t.Rubric {
					fmt.Fprintf(out, "%s: %s\n", c.Name, c.Asks)
				}
				return nil
			}
			if err := r.judge(t, item, !no, strings.Join(fs.Args(), " ")); err != nil {
				return err
			}
			return r.save()
		case "done":
			err = r.finish(now())
		case "grade":
			var t *Task
			if t, err = loadTask(*tasks, r.Task); err != nil {
				return err
			}
			if err = r.grade(*tasks, t, runCode, reject); err == nil {
				for _, c := range r.Grade.Checks {
					fmt.Fprintf(out, "%-5s %s%s\n", map[bool]string{true: "ok", false: "FAIL"}[c.OK], c.Name, detail(c.Detail))
				}
				fmt.Fprintf(out, "correct: %v\n", r.Grade.Correct)
			}
		}
		if err != nil {
			return err
		}
		return r.save()
	}()
	if err != nil {
		fmt.Fprintln(errw, "bench:", err)
		return 1
	}
	return 0
}

func detail(s string) string {
	if s == "" {
		return ""
	}
	return ": " + s
}
