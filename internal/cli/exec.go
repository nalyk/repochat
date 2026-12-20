package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/nalyk/repochat/internal/jobs"
	"github.com/nalyk/repochat/internal/repo"
	"github.com/nalyk/repochat/internal/tools"
)

// keepJobs is how long the jobs of a session stay after it has ended.
const keepJobs = 30 * 24 * time.Hour

// openJobs opens the store of jobs, next to the sessions.
func openJobs() (*jobs.Store, error) {
	dir, err := sessionsDir()
	if err != nil {
		return nil, err
	}
	return jobs.Open(filepath.Dir(dir))
}

// sessionEnded voids the approvals of a session that is gone and stops its
// jobs, whichever command ended it. Without any jobs it touches nothing.
func sessionEnded(notify func(string)) func(string) {
	return func(id string) {
		dir, err := sessionsDir()
		if err == nil {
			if _, serr := os.Lstat(filepath.Join(filepath.Dir(dir), "jobs", id)); errors.Is(serr, fs.ErrNotExist) {
				return
			}
			var store *jobs.Store
			if store, err = openJobs(); err == nil {
				err = store.EndSession(id)
			}
		}
		if err != nil && notify != nil {
			notify("The session ended, but its jobs could not be closed: " + err.Error())
		}
	}
}

// supervise prepares the execution of tasks in this process. report receives
// a note when a job waits for the owner and when it has ended.
func supervise(ss *repo.Sessions, report func(sessionNote)) (*jobs.Supervisor, error) {
	store, err := openJobs()
	if err != nil {
		return nil, err
	}
	if err := store.Prune(time.Now().Add(-keepJobs)); err != nil {
		return nil, err
	}
	return jobs.NewSupervisor(&jobs.Runner{Store: store, Sessions: ss}, func(j *jobs.Job) { report(jobNote(j)) }), nil
}

func jobNote(j *jobs.Job) sessionNote {
	n := sessionNote{Tool: "run_task", Checkpoint: j.Action.Checkpoint}
	what := fmt.Sprintf("task %s, job %s", j.Action.Task, j.Code())
	switch {
	case j.State == jobs.Waiting:
		n.Note = fmt.Sprintf("ChatGPT asks to run the %s: to look at it and decide, run `repochat approve %s`", what, j.Code())
	case j.State == jobs.Denied:
		n.Note = what + " did not run: " + j.Why
	default:
		n.Note = what + ": " + string(j.State)
		if r := j.Result; r != nil && j.State == jobs.Failed {
			if r.Exited {
				n.Note += fmt.Sprintf(", exit %d", r.Exit)
			} else {
				n.Note += ", " + r.Detail
			}
		}
	}
	return n
}

// execOptions adds task execution to a write-mode server when --exec is given.
// done ends what runs. resume takes over the jobs that an earlier process
// left: for a server that stays, not for a single call.
func execOptions(ctx context.Context, s *session, ss *repo.Sessions, report func(sessionNote), resume bool) (opts []tools.Option, done func(), err error) {
	if !s.Exec {
		return nil, func() {}, nil
	}
	v, err := supervise(ss, report)
	if err != nil {
		return nil, nil, err
	}
	if resume {
		if err := v.Resume(ctx); err != nil {
			// Editing does not depend on it, and every job says so itself.
			report(sessionNote{Note: "the tasks asked for earlier in this session could not be read, so none of them starts: " + err.Error()})
		}
	}
	return []tools.Option{tools.WithJobs(v)}, v.Close, nil
}

// place is what the commands below work on.
type place struct {
	r     *repo.Repo
	ss    *repo.Sessions
	store *jobs.Store
}

func (p *place) close() {
	p.ss.Close()
	p.r.Close()
}

func openPlace(ctx context.Context, c *console, s *session) (*place, error) {
	cfg, err := loadConfig()
	if err != nil {
		return nil, err
	}
	r, err := openRepo(ctx, s, cfg)
	if err != nil {
		return nil, err
	}
	ss, err := observeSessions(r, s.repoOptions(cfg), func(msg string) { c.warn("%s", msg) })
	if err != nil {
		r.Close()
		return nil, err
	}
	store, err := openJobs()
	if err != nil {
		ss.Close()
		r.Close()
		return nil, err
	}
	return &place{r, ss, store}, nil
}

// here returns this repository's jobs, and how many of other repositories
// wait for an answer.
func (p *place) here() (list []*jobs.Job, elsewhere int, err error) {
	all, err := p.store.List()
	for _, j := range all {
		if j.Action.RepoID == p.ss.Owner() {
			list = append(list, j)
		} else if j.State == jobs.Waiting {
			elsewhere++
		}
	}
	return list, elsewhere, err
}

var codeRe = regexp.MustCompile(`^[0-9a-f]{8,32}$`)

// named picks the job whose ID starts with code.
func named(list []*jobs.Job, code string) (*jobs.Job, error) {
	if !codeRe.MatchString(code) {
		return nil, errors.New("a job is named by its code of 8 characters, as `repochat jobs` shows it")
	}
	var found *jobs.Job
	for _, j := range list {
		if strings.HasPrefix(j.ID, code) {
			if found != nil {
				return nil, errors.New("more than one job has this code: give the whole ID")
			}
			found = j
		}
	}
	if found == nil {
		return nil, fmt.Errorf("this repository has no job %s", code)
	}
	return found, nil
}

// word takes the first argument off when it is not an option.
func word(args []string) (string, []string) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return args[0], args[1:]
	}
	return "", args
}

// cmdApprove is `repochat approve [CODE]`: the owner looks at the exact job
// and decides. It needs a terminal, and there is no option that answers.
func cmdApprove(c *console, args []string) int {
	code, args := word(args)
	fs := flag.NewFlagSet("approve", flag.ContinueOnError)
	fs.SetOutput(c.errw)
	var s session
	fs.StringVar(&s.Root, "root", "", "repository (default: the one containing the current directory)")
	full := fs.Bool("full", false, "show the isolation policy, the environment and the modules in full")
	if code, ok := parseOptions(c, fs, args); !ok {
		return code
	}
	if !c.tty {
		c.fail("approve asks in a terminal, and there is none here; nothing can answer in its place")
		return 1
	}
	ctx, stop := signalContext()
	defer stop()
	p, err := openPlace(ctx, c, &s)
	if err != nil {
		c.fail("%v", err)
		return 1
	}
	defer p.close()
	list, elsewhere, err := p.here()
	if err != nil {
		c.fail("%v", err)
		return 1
	}
	if code != "" {
		j, err := named(list, code)
		if err != nil {
			c.fail("%v", err)
			return 1
		}
		if j.State != jobs.Waiting {
			c.fail("job %s is %s; there is nothing to answer", j.Code(), j.State)
			return 1
		}
		list = []*jobs.Job{j}
	}
	asked := false
	for _, j := range list {
		if j.State != jobs.Waiting {
			continue
		}
		asked = true
		showJob(ctx, c, p, j, *full)
		yes := c.confirm("Run this once?", false)
		if c.interrupted {
			c.say("Nothing was answered.")
			return 130
		}
		if err := p.store.Answer(j.Session, j.ID, j.Digest, yes); err != nil {
			c.fail("%v", err)
			return 1
		}
		if yes {
			c.ok("Approved: one run, within %v. A repochat that shares this repository with --write --exec starts it; if none is running, start one.", jobs.Lifetime)
		} else {
			c.say("Denied.")
		}
	}
	if !asked {
		c.say("No job of this repository waits for approval.")
	}
	if elsewhere > 0 {
		c.say("%d job(s) of other repositories wait; run this there.", elsewhere)
	}
	return 0
}

// showModules tells which modules from the module cache the job can read, and
// so print to ChatGPT: those that are new since the last approved run, or all.
func showModules(c *console, p *place, j *jobs.Job, full bool) {
	if len(j.Modules) == 0 {
		return
	}
	list := func(names []string) {
		for _, m := range names {
			c.say("    %s", repo.SanitizeLine(m))
		}
	}
	c.warn("the job can read, and print to ChatGPT, %d module(s) from your module cache, private ones too", len(j.Modules))
	known, _, err := p.here()
	added, before := jobs.NewModules(known, j)
	const most = 20
	switch {
	case err != nil:
		c.warn("which of them are new could not be read: %v", err)
	case before == nil:
		c.say("  No approved run with modules is on record to compare with, so all of them are new to this approval.")
	case len(added) == 0:
		c.say("  None is new since the last approved run with modules, job %s.", before.Code())
	default:
		c.say("  New since the last approved run with modules, job %s:", before.Code())
		if full || len(added) <= most {
			list(added)
		} else {
			list(added[:most])
			c.say("    and %d more; --full shows all", len(added)-most)
		}
	}
	if full {
		c.say("  modules")
		list(j.Modules)
	} else {
		c.say("  --full lists every module.")
	}
}

// showJob prints what an approval would cover. Everything comes from the
// record itself, except the changed files and the counts, which say so.
func showJob(ctx context.Context, c *console, p *place, j *jobs.Job, full bool) {
	a := j.Action
	line := func(name, format string, v ...any) {
		c.say("  %-12s %s", name, repo.SanitizeLine(fmt.Sprintf(format, v...)))
	}
	c.say("")
	c.say("%s", c.bold("ChatGPT asks to run a task. Job "+j.Code()))
	line("task", "%s", a.Task)
	line("command", "%q", a.Argv)
	for i := 0; i+3 < len(a.Toolchain); i += 4 {
		line("tool", "%s, seen in the job as %s: %s (%s)", a.Toolchain[i], a.Toolchain[i+1], a.Toolchain[i+2], clip(a.Toolchain[i+3], 12))
	}
	line("checkpoint", "%s", a.Checkpoint)
	if a.Evidence == jobs.EvidencePinned {
		line("checks", "pinned: your own check files, as they were when the session started, replace the session's")
	} else {
		line("checks", "the session's own: ChatGPT can have edited the tests and build files that run")
	}
	if a.Merge == jobs.MergeRequired {
		line("merge", "finish_session needs this check to pass on this checkpoint")
	}
	line("files", "a copy of %d, with %d value(s) masked; digest %s", j.Inputs.Files, j.Inputs.Masked, clip(a.Projection, 12))
	if a.Network == jobs.NetworkNone {
		line("network", "none")
	} else {
		line("network", "its own loopback, nothing else")
	}
	showModules(c, p, j, full)
	line("limits", "%s", strings.Join(a.Limits, " "))
	line("isolation", "policy %s; --full shows it", clip(jobs.PolicyDigest(a), 12))
	line("record", "%s", j.Digest)
	if full {
		c.say("  %s", "environment")
		for _, e := range a.Env {
			c.say("    %s", repo.SanitizeLine(e))
		}
		c.say("  %s", "isolation policy")
		for _, l := range strings.Split(strings.TrimSpace(a.Policy), "\n") {
			c.say("    %s", repo.SanitizeLine(l))
		}
	}
	info, err := p.ss.Current(ctx)
	if err != nil || info.SessionID != a.SessionID {
		c.warn("its session is no longer open, so it cannot start")
		return
	}
	if info.Base == a.Checkpoint {
		c.say("  The session has changed nothing yet.")
		return
	}
	d, err := p.r.Diff(ctx, repo.DiffOptions{Mode: "range", Base: info.Base, Target: a.Checkpoint, StatOnly: true}, 64<<10)
	if err != nil {
		c.warn("what the session changed could not be listed: %v", err)
		return
	}
	c.say("  Changed by the session (repochat session diff shows how):")
	for _, l := range strings.Split(strings.TrimSpace(d.Text), "\n") {
		c.say("    %s", repo.SanitizeLine(l))
	}
	if d.Incomplete || len(d.Omitted)+len(d.Cut) > 0 {
		c.warn("the list of changed files is not complete")
	}
}

// cmdJobs is `repochat jobs [cancel CODE]`.
func cmdJobs(c *console, args []string) int {
	sub, args := word(args)
	code := ""
	switch sub {
	case "":
	case "cancel":
		if code, args = word(args); code == "" {
			c.fail("say which job: repochat jobs cancel <code>; `repochat jobs` lists them")
			return 2
		}
	default:
		c.fail("unknown jobs command %q: use `repochat jobs` or `repochat jobs cancel <code>`", sub)
		return 2
	}
	fs := flag.NewFlagSet("jobs", flag.ContinueOnError)
	fs.SetOutput(c.errw)
	var s session
	fs.StringVar(&s.Root, "root", "", "repository (default: the one containing the current directory)")
	if code, ok := parseOptions(c, fs, args); !ok {
		return code
	}
	ctx, stop := signalContext()
	defer stop()
	p, err := openPlace(ctx, c, &s)
	if err != nil {
		c.fail("%v", err)
		return 1
	}
	defer p.close()
	list, _, err := p.here()
	if err != nil {
		c.fail("%v", err)
		return 1
	}
	if sub == "cancel" {
		j, err := named(list, code)
		if err == nil && !j.State.Active() {
			err = fmt.Errorf("job %s is %s already", j.Code(), j.State)
		}
		if err == nil {
			j, err = p.store.Cancel(j.Session, j.ID)
		}
		if err != nil {
			c.fail("%v", err)
			return 1
		}
		if j.State.Active() {
			c.ok("Job %s was asked to stop.", j.Code())
		} else {
			c.ok("Job %s will not run.", j.Code())
		}
		return 0
	}
	if len(list) == 0 {
		fmt.Fprintln(c.out, "No jobs for this repository.")
		return 0
	}
	for _, j := range list {
		exit := ""
		if j.Result != nil && j.Result.Exited {
			exit = fmt.Sprintf(" exit %d", j.Result.Exit)
		}
		fmt.Fprintf(c.out, "%s  %s  %-11s %s @ %s, %s evidence%s\n", j.Code(), j.Created.Local().Format("2006-01-02 15:04"), j.State,
			repo.SanitizeLine(j.Action.Task), shortID(j.Action.Checkpoint), j.Action.Evidence, exit)
	}
	return 0
}

// cmdTasks is `repochat tasks [accept|revoke]`: the commands that the
// repository declares, and whether the owner accepted that exact file.
func cmdTasks(c *console, args []string) int {
	sub, args := word(args)
	if sub != "" && sub != "accept" && sub != "revoke" {
		c.fail("unknown tasks command %q: use `repochat tasks`, `repochat tasks accept` or `repochat tasks revoke`", sub)
		return 2
	}
	flags := flag.NewFlagSet("tasks", flag.ContinueOnError)
	flags.SetOutput(c.errw)
	var s session
	flags.StringVar(&s.Root, "root", "", "repository (default: the one containing the current directory)")
	if code, ok := parseOptions(c, flags, args); !ok {
		return code
	}
	if sub == "accept" && !c.tty {
		c.fail("tasks accept asks in a terminal, and there is none here; nothing can answer in its place")
		return 1
	}
	ctx, stop := signalContext()
	defer stop()
	p, err := openPlace(ctx, c, &s)
	if err != nil {
		c.fail("%v", err)
		return 1
	}
	defer p.close()
	if sub == "revoke" {
		if err := p.store.Revoke(p.ss.Owner()); err != nil {
			c.fail("%v", err)
			return 1
		}
		c.ok("No tasks of this repository are accepted any more.")
		return 0
	}
	whose := "the commit the open session started at"
	data, commit, err := p.ss.Base(ctx, "", jobs.TasksFile)
	if errors.Is(err, repo.ErrNoSession) {
		whose = "your checkout's last commit"
		data, commit, err = p.ss.Next(ctx, jobs.TasksFile)
	}
	if errors.Is(err, fs.ErrNotExist) {
		c.say("%s (%s) has no %s, so there are no tasks.", whose, shortID(commit), jobs.TasksFile)
		return 1
	}
	if err != nil {
		c.fail("%v", err)
		return 1
	}
	tasks, err := jobs.ParseTasks(data)
	if err != nil {
		c.fail("%v", err)
		return 1
	}
	accepted, err := p.store.Accepted(p.ss.Owner(), data)
	if err != nil {
		c.fail("%v", err)
		return 1
	}
	c.say("%s in %s (%s):", jobs.TasksFile, whose, shortID(commit))
	for _, l := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		c.say("  %s", repo.SanitizeLine(l))
	}
	switch {
	case accepted:
		c.ok("You accepted exactly this file.")
		return 0
	case sub == "":
		c.say("You have not accepted this file: `repochat tasks accept`.")
		return 0
	}
	c.say("Accepting it lets ChatGPT ask for these commands. Each run still needs `repochat approve`.")
	for _, t := range tasks {
		if t.Modules {
			c.warn("modules = \"cache\": a job can read, and print to ChatGPT, the source of every module in your go.sum, private ones too, and those that you add to it and the session then gets with update_session")
			break
		}
	}
	if !c.confirm("Accept exactly this file?", false) {
		if c.interrupted {
			return 130
		}
		c.say("Nothing was accepted.")
		return 1
	}
	if err := p.store.Accept(p.ss.Owner(), data); err != nil {
		c.fail("%v", err)
		return 1
	}
	c.ok("Accepted. If the file changes, you are asked again.")
	return 0
}

// sayChecks shows, before a merge in the terminal, what ran on it. The owner
// decides: a missing required check is a warning here.
func sayChecks(ctx context.Context, c *console, ss *repo.Sessions, info *repo.SessionInfo) {
	dir, err := sessionsDir()
	if err != nil {
		c.warn("which checks ran could not be read: %v", err)
		return
	}
	runner := &jobs.Runner{Sessions: ss}
	gate, gateErr := runner.Gate(ctx, info.SessionID)
	_, err = os.Lstat(filepath.Join(filepath.Dir(dir), "jobs", info.SessionID))
	asked := !errors.Is(err, fs.ErrNotExist)
	if !asked && gateErr == nil && len(gate.Requires()) == 0 {
		return // a repository without tasks, or one that asks for none
	}
	store, err := openJobs()
	var list []*jobs.Job
	if err == nil {
		list, err = store.Of(info.SessionID)
	}
	if err != nil {
		c.warn("which checks ran could not be read: %v", err)
		if gateErr != nil || len(gate.Requires()) > 0 {
			c.warn("the owner's tasks file may require checks that did not pass on this checkpoint")
		}
		return
	}
	if asked {
		var required []string
		if gateErr == nil {
			required = gate.Requires()
		}
		c.say("%s", repo.Sanitize(strings.TrimSpace(jobs.Checks(list, info.Head, required...))))
	}
	if gateErr == nil {
		gateErr = gate.Check(store, info.SessionID, info.Head)
	}
	if gateErr != nil {
		c.warn("%v", gateErr)
	}
}

// checkExecution runs a harmless program the way a job runs.
func checkExecution(ctx context.Context) error {
	store, err := openJobs()
	if err != nil {
		return err
	}
	return (&jobs.Runner{Store: store}).Check(ctx, "go")
}
