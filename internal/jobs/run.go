package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nalyk/repochat/internal/repo"
	"github.com/nalyk/repochat/internal/sandbox"
)

// Runner asks for the jobs of one repository's session and supervises them.
type Runner struct {
	Store    *Store
	Sessions *repo.Sessions
}

// limits are the same for every task, apart from the time. The job's files
// count as memory.
func limits(t time.Duration) []string {
	return []string{
		"memory=" + strconv.Itoa(4<<30), "disk=" + strconv.Itoa(2<<30), "inodes=200000", "pids=1024",
		"cpus=" + strconv.Itoa(runtime.NumCPU()), "time=" + t.String(), "output=" + strconv.Itoa(8<<20),
	}
}

func parseLimits(list []string) (l sandbox.Limits, err error) {
	whole := map[string]*int64{"memory": &l.Memory, "disk": &l.Disk, "inodes": &l.Inodes}
	for _, s := range list {
		name, v, _ := strings.Cut(s, "=")
		var e error
		switch name {
		case "pids":
			l.PIDs, e = strconv.Atoi(v)
		case "output":
			l.Output, e = strconv.Atoi(v)
		case "cpus":
			l.CPUs, e = strconv.ParseFloat(v, 64)
		case "time":
			l.Time, e = time.ParseDuration(v)
		default:
			to := whole[name]
			if to == nil {
				return l, fmt.Errorf("unknown limit %q", s)
			}
			*to, e = strconv.ParseInt(v, 10, 64)
		}
		if e != nil {
			return l, fmt.Errorf("limit %q: %w", s, e)
		}
	}
	return l, nil // sandbox.Run refuses one that is not set
}

// spec is the job that the record describes, on the files in work.
func (a *Action) spec(work string) (s sandbox.Spec, err error) {
	s = sandbox.Spec{Argv: a.Argv, Env: a.Env, Work: work, Loopback: a.Network == NetworkJobLocal}
	if a.Network != NetworkNone && a.Network != NetworkJobLocal {
		return s, fmt.Errorf("unknown network %q", a.Network)
	}
	if len(a.Toolchain)%4 != 0 {
		return s, errors.New("the record's toolchain is incomplete")
	}
	for i := 0; i < len(a.Toolchain); i += 4 {
		s.ReadOnly = append(s.ReadOnly, sandbox.Bind{Host: a.Toolchain[i], Job: a.Toolchain[i+1]})
	}
	s.Limits, err = parseLimits(a.Limits)
	return s, err
}

// runnerDigest identifies this build of repochat.
var runnerDigest = sync.OnceValues(func() (string, error) {
	f, err := os.Open("/proc/self/exe")
	if errors.Is(err, fs.ErrNotExist) {
		var exe string
		if exe, err = os.Executable(); err == nil {
			f, err = os.Open(exe)
		}
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), err
})

// Why a session has no tasks.
var (
	ErrNoTasks     = errors.New("nothing to run")
	ErrNotAccepted = errors.New("the owner has not accepted the tasks")
)

// Tasks returns the tasks the owner accepted, read from the commit the
// session started at.
func (r *Runner) Tasks(ctx context.Context, session string) (map[string]*Task, error) {
	data, commit, err := r.Sessions.Base(ctx, session, TasksFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("there is %w: no %s in the commit this session started at", ErrNoTasks, TasksFile)
	}
	if err != nil {
		return nil, err
	}
	if ok, err := r.Store.Accepted(r.Sessions.Owner(), data); err != nil {
		return nil, err
	} else if !ok {
		return nil, fmt.Errorf("%w: %s as it is in commit %.12s. Ask the user to review it with `repochat tasks accept` in a terminal, in this repository", ErrNotAccepted, TasksFile, commit)
	}
	return ParseTasks(data)
}

// build writes the job's files into work and returns the record of the job as
// it would be started now, and the names of the modules it can read. Until
// release is called, the copies of modules stay.
func (r *Runner) build(ctx context.Context, ask Ask, work string) (_ *Action, _ *repo.Projection, modules []string, release func(), err error) {
	release = func() {}
	defer func() {
		if err != nil {
			release()
			release = func() {}
		}
	}()
	if !idRe.MatchString(ask.Session) {
		return nil, nil, nil, release, errors.New("give the 32-character session_id that session_status shows; a session from an older repochat has a shorter one and cannot run tasks")
	}
	tasks, err := r.Tasks(ctx, ask.Session)
	if err != nil {
		return nil, nil, nil, release, err
	}
	task := tasks[ask.Task]
	if task == nil {
		return nil, nil, nil, release, fmt.Errorf("there is no task %q", ask.Task)
	}
	argv, err := task.Command(ask.Args)
	if err != nil {
		return nil, nil, nil, release, err
	}
	o := repo.ProjectOptions{Session: ask.Session, Checkpoint: ask.Checkpoint}
	evidence := EvidenceSession
	if ask.Pinned {
		if len(task.Pinned) == 0 {
			return nil, nil, nil, release, fmt.Errorf("the task %s names no pinned files, so it has no pinned run", task.Name)
		}
		o.Pinned, o.Guarded, o.ModuleVendor, evidence = task.Pinned, toolGuards[argv[0]], argv[0] == "go", EvidencePinned
	}
	merge := MergeOptional
	if task.Required && ask.Pinned {
		usual, err := task.Command(nil) // a required task has defaults
		if err != nil {
			return nil, nil, nil, release, err
		}
		if slices.Equal(argv, usual) {
			merge = MergeRequired
		}
	}
	p, err := r.Sessions.Project(ctx, o, work)
	if err != nil {
		return nil, nil, nil, release, err
	}
	find := tools[argv[0]]
	if find == nil {
		return nil, nil, nil, release, fmt.Errorf("the task %s uses %s, which jobs cannot run; they can run go", task.Name, argv[0])
	}
	t, err := find(ctx)
	if err != nil {
		return nil, nil, nil, release, err
	}
	if task.Modules {
		entry, names, held, err := r.modules(ctx, ask.Session)
		if err != nil {
			return nil, nil, nil, release, err
		}
		modules, release = names, held // only a lock that was taken
		t.withModules(entry)
	}
	argv[0] = t.program
	runner, err := runnerDigest()
	if err != nil {
		return nil, nil, nil, release, err
	}
	a := &Action{
		RepoID: r.Sessions.Owner(), SessionID: ask.Session, Checkpoint: p.Checkpoint, Projection: p.Digest,
		Task: task.Name, TaskDigest: task.Digest(), Argv: argv,
		Env: append([]string{
			"HOME=" + sandbox.HomeDir, "LANG=C.UTF-8", "PATH=" + filepath.Dir(t.program), "TMPDIR=/tmp", "TZ=UTC",
		}, t.env...),
		Network: task.Network, Limits: limits(task.Timeout), Runner: runner, Toolchain: t.dirs,
		Evidence: evidence, Pinned: p.PinnedDigest, Merge: merge,
	}
	s, err := a.spec(work)
	if err != nil {
		return nil, nil, nil, release, err
	}
	if a.Policy = sandbox.Policy(s); a.Policy == "" {
		return nil, nil, nil, release, errors.New("isolated execution needs Linux on amd64 or arm64")
	}
	return a, p, modules, release, nil
}

// Check runs the program of a task, doing nothing, the way a job would run.
// Nothing about this machine is inferred: an error is why jobs cannot run.
func (r *Runner) Check(ctx context.Context, program string) error {
	find := tools[program]
	if find == nil {
		return fmt.Errorf("jobs cannot run %s; they can run go", program)
	}
	t, err := find(ctx)
	if err != nil {
		return err
	}
	work, done, err := r.Store.scratch()
	if err != nil {
		return err
	}
	defer done()
	a := &Action{
		Argv: append([]string{t.program}, t.check...), Env: append([]string{"HOME=" + sandbox.HomeDir, "TMPDIR=/tmp"}, t.env...),
		Network: NetworkNone, Limits: limits(time.Minute), Toolchain: t.dirs,
	}
	s, err := a.spec(work)
	if err != nil {
		return err
	}
	res, err := sandbox.Run(ctx, s)
	if err != nil {
		return err
	}
	if !res.OK() {
		return fmt.Errorf("%s does not work in a job: exit %d %s", program, res.ExitCode, res.Signal)
	}
	return nil
}

const scratchPrefix = ".files-"

// scratch makes a directory for a job's files. done removes it. One that a
// killed supervisor left behind is removed by the next.
func (s *Store) scratch() (dir string, done func(), err error) {
	old, _ := filepath.Glob(filepath.Join(s.dir, scratchPrefix+"*"))
	for _, d := range old {
		if fi, err := os.Lstat(d); err != nil || time.Since(fi.ModTime()) < time.Minute {
			continue // it may have been made just now and not be locked yet
		}
		if f, err := os.Open(d); err == nil {
			if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
				os.RemoveAll(d)
			}
			f.Close()
		}
	}
	top, err := os.MkdirTemp(s.dir, scratchPrefix+"*")
	if err != nil {
		return "", nil, err
	}
	f, err := os.Open(top)
	if err == nil {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	dir = filepath.Join(top, "work")
	if err = errors.Join(err, os.Mkdir(dir, 0o700)); err != nil {
		os.RemoveAll(top)
		return "", nil, err
	}
	return dir, func() { os.RemoveAll(top); f.Close() }, nil
}

// Request builds the record of a job and stores it, to wait for the owner.
// Nothing runs. The same ask again returns the job it made, even when the
// session has moved since.
func (r *Runner) Request(ctx context.Context, ask Ask) (*Job, error) {
	if len(ask.Args) == 0 {
		ask.Args = nil
	}
	made, err := r.Store.Of(ask.Session)
	if err != nil {
		return nil, err
	}
	for _, j := range made {
		if j.Operation == ask.Operation && reflect.DeepEqual(j.Ask, ask) {
			return j, nil
		}
	}
	work, done, err := r.Store.scratch()
	if err != nil {
		return nil, err
	}
	defer done()
	a, p, modules, release, err := r.build(ctx, ask, work)
	defer release()
	if err != nil {
		return nil, err
	}
	return r.Store.Request(ask, a, inputs(p), modules...)
}

// Launch starts an approved job and returns when it has ended. An error means
// that it did not start. Otherwise the job's state tells how it went; a job
// that started and whose end was not seen is lost, and is not an error here.
// Ending ctx cancels the job.
func (r *Runner) Launch(ctx context.Context, session, id string) (*Job, error) {
	j, err := r.Store.Find(session, id)
	if err != nil {
		return nil, err
	}
	if j.State != Approved {
		return nil, fmt.Errorf("job %s is %s and cannot start", j.ID, j.State)
	}
	work, done, err := r.Store.scratch()
	if err != nil {
		return nil, err
	}
	defer done()
	present, p, _, release, err := r.build(ctx, j.Ask, work)
	defer release() // until the job has ended
	if err != nil {
		return nil, err
	}
	claim, err := r.Store.Spend(session, id, present)
	if err != nil {
		return nil, err
	}
	defer claim.Close()
	if err := r.supervise(ctx, claim, work, p); err != nil {
		return nil, err
	}
	claim.Close() // only then does a missing result read as lost
	return r.Store.Find(session, id)
}

func inputs(p *repo.Projection) Inputs {
	return Inputs{
		Files: len(p.Files), Masked: p.Masked, MaskedFiles: p.MaskedFiles, Omitted: p.Omitted,
		Pinned: p.Pinned, Replaced: p.Replaced, LeftOut: p.LeftOut,
	}
}

// notStarted begins Result.Detail of a job whose program never ran.
const notStarted = "it did not start: "

func (r *Runner) supervise(ctx context.Context, c *Claim, work string, p *repo.Projection) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go c.watch(ctx, cancel)
	end := Result{Inputs: inputs(p)}
	s, err := c.Action.spec(work)
	var res *sandbox.Result
	if err == nil {
		s.OnStart = c.Started
		res, err = sandbox.Run(ctx, s)
	}
	if err != nil {
		if res != nil {
			return nil // it started and its end is unknown: no result is recorded
		}
		end.State, end.Detail = Failed, notStarted+err.Error()
		if ctx.Err() != nil {
			end.State = Cancelled
		}
		return errors.Join(err, c.Finish(end))
	}
	end.Started, end.Exited = res.Started, res.Ended && res.Signal == ""
	end.Exit, end.Detail, end.Elapsed, end.Dropped = res.ExitCode, res.Signal, res.Elapsed, res.Dropped
	switch {
	case res.Cancelled:
		end.State = Cancelled
	case res.TimedOut:
		end.State = TimedOut
	case res.OK():
		end.State = Completed
	default:
		end.State = Failed
		if res.OutOfMemory {
			end.Detail = "it ran out of memory"
		}
	}
	ctx = context.WithoutCancel(ctx)
	out, masked, err := r.Sessions.MaskOutput(ctx, res.Output)
	if err == nil {
		end.OutputMasks = masked
		err = create(c.dir, outputFile, out)
	}
	if err != nil {
		end.Detail = strings.TrimPrefix(end.Detail+"; its output could not be kept: "+err.Error(), "; ")
	}
	return c.Finish(end)
}

// watch cancels the job once someone asks for it.
func (c *Claim) watch(ctx context.Context, cancel func()) {
	for {
		if asked, _ := exists(c.dir, cancelFile); asked {
			cancel()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(300 * time.Millisecond):
		}
	}
}
