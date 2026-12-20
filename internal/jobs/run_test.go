package jobs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nalyk/repochat/internal/repo"
	"github.com/nalyk/repochat/internal/sandbox"
)

const (
	tasksToml = `[task.test]
argv    = ["go", "test", "-count=1", "{packages}"]
timeout = "3m"
pinned  = ["*_test.go", "/go.mod"]

[task.test.args.packages]
type    = "go-packages"
default = "./..."

[task.quick]
argv = ["probe", "both"]

[task.sleep]
argv = ["probe", "sleep", "60"]

[task.fail]
argv = ["probe", "exit", "7"]

[task.show]
argv = ["probe", "read", "/work/conf.txt"]
`
	limitGo     = "package m\n\n// Limit is the most entries.\nfunc Limit() int { return 3 }\n"
	limitTestGo = "package m\n\nimport \"testing\"\n\nfunc TestLimit(t *testing.T) {\n\tif Limit() != 3 {\n\t\tt.Fatal(\"wrong limit\")\n\t}\n}\n"
)

// project is a repository with an open session and its runner.
type project struct {
	t          *testing.T
	dir, state string
	info       *repo.SessionInfo
	*Runner
}

func newProject(t *testing.T, files map[string]string) *project {
	t.Helper()
	p := &project{t: t, dir: t.TempDir()}
	all := map[string]string{"go.mod": "module example.test/m\n\ngo 1.25\n", "limit.go": limitGo, "limit_test.go": limitTestGo, TasksFile: tasksToml}
	for rel, content := range files {
		all[rel] = content
	}
	for rel, content := range all {
		at := filepath.Join(p.dir, rel)
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p.git("init", "-q", "-b", "main")
	p.git("config", "user.name", "Ada")
	p.git("config", "user.email", "ada@example.com")
	p.git("add", "-A")
	p.git("commit", "-q", "-m", "start")
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p.state = state
	if p.Runner, err = newRunner(p.dir, state); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Sessions.Close() })
	if p.info, err = p.Sessions.Start(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if err := p.Store.Accept(p.Sessions.Owner(), []byte(all[TasksFile])); err != nil {
		t.Fatal(err)
	}
	return p
}

func newRunner(dir, state string) (*Runner, error) {
	owner, err := repo.Open(context.Background(), dir, repo.Options{})
	if err != nil {
		return nil, err
	}
	sessions, err := repo.NewSessions(owner, repo.SessionOptions{StateDir: filepath.Join(state, "sessions")})
	if err != nil {
		return nil, err
	}
	store, err := Open(state)
	return &Runner{Store: store, Sessions: sessions}, err
}

// probeTool is the sandbox tests' own program, so that a test of the approval
// need not compile anything in a job.
func probeTool(dir string) func(context.Context) (*tool, error) {
	return func(ctx context.Context) (*tool, error) {
		sum, err := digestDir(ctx, dir)
		return &tool{program: "/probe/probe", dirs: []string{dir, "/probe", "test", sum}, check: []string{"nothing"}}, err
	}
}

// need makes the probe, and stops the test where isolation does not work: it
// fails where that has to work, and skips on a developer's machine.
func need(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("isolated execution is for Linux, and so is the probe")
	}
	dir := t.TempDir()
	cmd := exec.Command("go", "build", "-o", filepath.Join(dir, "probe"), "../sandbox/testdata/probe")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	tools["probe"] = probeTool(dir)
	t.Cleanup(func() { delete(tools, "probe") })
	_, err := sandbox.Run(t.Context(), sandbox.Spec{
		Argv: []string{"/probe/probe", "nothing"}, Work: t.TempDir(), ReadOnly: []sandbox.Bind{{Host: dir, Job: "/probe"}},
		Limits: sandbox.Limits{Memory: 64 << 20, Disk: 1 << 20, Inodes: 100, PIDs: 32, CPUs: 1, Time: time.Minute, Output: 1 << 10},
	})
	if err == nil {
		return
	}
	if os.Getenv("REPOCHAT_REQUIRE_SANDBOX") == "" && os.Getenv("CI") == "" {
		t.Skipf("NOT TESTED, isolated execution does not work here: %v", err)
	}
	t.Fatalf("isolated execution does not work here: %v", err)
}

func (p *project) git(args ...string) {
	p.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = p.dir
	if out, err := cmd.CombinedOutput(); err != nil {
		p.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// edit makes a checkpoint in which the files have this content.
func (p *project) edit(files map[string]string) {
	p.t.Helper()
	ws, err := p.Sessions.Serve(p.t.Context())
	if err != nil {
		p.t.Fatal(err)
	}
	for rel, content := range files {
		if _, err := os.Lstat(filepath.Join(ws.Root, rel)); err == nil {
			r, err := ws.ReadFile(p.t.Context(), rel, 1, 0, "", ws.Budget())
			if err != nil {
				p.t.Fatal(err)
			}
			p.apply(repo.Change{Op: "remove", Path: rel, FileTag: r.FileTag})
		}
		if content != "" {
			p.apply(repo.Change{Op: "create", Path: rel, Text: content})
		}
	}
	if p.info, err = p.Sessions.Current(p.t.Context()); err != nil {
		p.t.Fatal(err)
	}
}

func (p *project) apply(c repo.Change) {
	p.t.Helper()
	if _, err := p.Sessions.Apply(p.t.Context(), "", []repo.Change{c}, "test"); err != nil {
		p.t.Fatal(err)
	}
}

func (p *project) ask(task string) Ask {
	return Ask{Session: p.info.SessionID, Checkpoint: p.info.Head, Operation: task + time.Now().String(), Task: task}
}

func (p *project) approved(ask Ask) *Job {
	p.t.Helper()
	j, err := p.Request(p.t.Context(), ask)
	if err != nil {
		p.t.Fatal(err)
	}
	if err := p.Store.Answer(j.Session, j.ID, j.Digest, true); err != nil {
		p.t.Fatal(err)
	}
	return j
}

// run asks, approves and runs, and returns the output too.
func (p *project) run(ask Ask, want State) (*Job, string) {
	p.t.Helper()
	j := p.approved(ask)
	got, err := p.Launch(p.t.Context(), j.Session, j.ID)
	if err != nil {
		p.t.Fatal(err)
	}
	out, err := p.Store.Output(j.Session, j.ID)
	if err != nil || got.State != want {
		p.t.Fatalf("%s: %s, want %s: %+v, %v\n%s", ask.Task, got.State, want, got.Result, err, out)
	}
	return got, string(out)
}

func (p *project) nothingLeft() {
	p.t.Helper()
	if left, _ := filepath.Glob(filepath.Join(p.state, "jobs", scratchPrefix+"*")); len(left) > 0 {
		p.t.Errorf("files left behind: %v", left)
	}
}

func TestRun(t *testing.T) {
	need(t)
	p := newProject(t, map[string]string{"conf.txt": "t=ghp_" + strings.Repeat("a1B2", 9) + "\n"})
	ask := p.ask("quick")
	j, err := p.Request(t.Context(), ask)
	if err != nil || j.State != Waiting {
		t.Fatalf("%+v, %v", j, err)
	}
	_, err = p.Launch(t.Context(), j.Session, j.ID)
	wantErr(t, err, "is waiting")
	if again, err := p.Request(t.Context(), ask); err != nil || again.ID != j.ID {
		t.Errorf("the same call again: %+v, %v", again, err)
	}
	if err := p.Store.Answer(j.Session, j.ID, j.Digest, true); err != nil {
		t.Fatal(err)
	}
	got, err := p.Launch(t.Context(), j.Session, j.ID)
	if err != nil || got.State != Completed {
		t.Fatalf("%+v, %v", got, err)
	}
	if out, err := p.Store.Output(j.Session, j.ID); err != nil || !strings.Contains(string(out), "out\n") || !strings.Contains(string(out), "err\n") {
		t.Errorf("output %q, %v", out, err)
	}
	if in := got.Result.Inputs; in.Files != 5 || in.Masked != 1 || in.MaskedFiles != 1 {
		t.Errorf("inputs %+v", in)
	}
	_, err = p.Launch(t.Context(), j.Session, j.ID)
	wantErr(t, err, "is completed")

	if j, _ := p.run(p.ask("fail"), Failed); !j.Result.Exited || j.Result.Exit != 7 {
		t.Errorf("%+v", j.Result)
	}
	// The job reads the masked file.
	if j, out := p.run(p.ask("show"), Completed); out != "t=[REDACTED:github-token]\nreached\n" {
		t.Errorf("%q, %+v", out, j.Result)
	}
	p.nothingLeft()
}

// What changed between the approval and the start refuses the start, and the
// approval is not used up.
func TestChangedAfterApproval(t *testing.T) {
	need(t)
	p := newProject(t, nil)
	was := tools["probe"]
	j := p.approved(p.ask("quick"))
	refused := func(what, why string) {
		t.Helper()
		got, err := p.Launch(t.Context(), j.Session, j.ID)
		if got != nil {
			t.Errorf("%s: started, %+v", what, got)
		}
		wantErr(t, err, why)
		wantState(t, p.Store, j, Approved)
	}
	tools["probe"] = func(ctx context.Context) (*tool, error) {
		x, err := was(ctx)
		x.dirs[3] = strings.Repeat("0", 64)
		return x, err
	}
	refused("another toolchain", "approved it: Toolchain;")
	tools["probe"] = func(ctx context.Context) (*tool, error) {
		x, err := was(ctx)
		x.env = []string{"LD_PRELOAD=/work/x.so"}
		return x, err
	}
	refused("another environment", "approved it: Env;")
	tools["probe"] = was
	build := runnerDigest
	runnerDigest = func() (string, error) { return "other", nil }
	refused("another repochat", "approved it: Runner;")
	runnerDigest = build
	if err := p.Store.Accept(p.Sessions.Owner(), []byte("other")); err != nil {
		t.Fatal(err)
	}
	refused("another accepted file", "has not accepted")
	if err := p.Store.Revoke(p.Sessions.Owner()); err != nil {
		t.Fatal(err)
	}
	refused("a revoked file", "has not accepted")
	if err := p.Store.Accept(p.Sessions.Owner(), []byte(tasksToml)); err != nil {
		t.Fatal(err)
	}
	p.edit(map[string]string{"limit.go": limitGo + "\n// edited\n"})
	refused("another checkpoint", "the session moved")
	if _, err := p.Store.CloseSession(j.Session); err != nil {
		t.Fatal(err)
	}
	_, err := p.Launch(t.Context(), j.Session, j.ID)
	wantErr(t, err, "is denied")
	p.nothingLeft()
}

// The tasks are those of the commit the session started at.
func TestTasksComeFromTheOwner(t *testing.T) {
	p := newProject(t, nil)
	ctx := t.Context()
	_, err := p.Sessions.Apply(ctx, "", []repo.Change{{Op: "create", Path: ".repochat/more.toml", Text: "x\n"}}, "m")
	wantErr(t, err, "protected path")
	evil := strings.Replace(tasksToml, `"both"`, `"exit", "0"`, 1)
	if err := os.WriteFile(filepath.Join(p.dir, TasksFile), []byte(evil), 0o644); err != nil {
		t.Fatal(err)
	}
	p.git("commit", "-q", "-a", "-m", "other tasks")
	tasks, err := p.Tasks(ctx, p.info.SessionID)
	if err != nil || !slices.Equal(tasks["quick"].Argv, []string{"probe", "both"}) {
		t.Errorf("%+v, %v", tasks["quick"], err)
	}
	_, err = p.Tasks(ctx, strings.Repeat("0", 32))
	wantErr(t, err, "another session is open")

	for name, c := range map[string]struct {
		change func(*Ask)
		why    string
	}{
		"no such task":  {func(a *Ask) { a.Task = "deploy" }, "no task"},
		"an argument":   {func(a *Ask) { a.Args = map[string][]string{"x": {"y"}} }, "no argument"},
		"an option":     {func(a *Ask) { a.Task, a.Args = "test", map[string][]string{"packages": {"-exec=sh"}} }, "give packages"},
		"a short ID":    {func(a *Ask) { a.Session = a.Session[:8] }, "session_id"},
		"no session":    {func(a *Ask) { a.Session = "" }, "session_id"},
		"no checkpoint": {func(a *Ask) { a.Checkpoint = "" }, "full commit ID"},
		"not pinned":    {func(a *Ask) { a.Pinned = true }, "no pinned run"},
		"no tool":       {func(a *Ask) {}, "which jobs cannot run"},
	} {
		ask := p.ask("quick")
		c.change(&ask)
		j, err := p.Request(ctx, ask)
		if j != nil {
			t.Errorf("%s: %+v", name, j)
		}
		wantErr(t, err, c.why)
	}
	p.nothingLeft()
}

func TestNoTasksFile(t *testing.T) {
	p := newProject(t, map[string]string{TasksFile: ""})
	p.git("rm", "-q", TasksFile)
	p.git("commit", "-q", "-m", "none")
	if _, err := p.Sessions.Start(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	_, err := p.Tasks(t.Context(), "")
	wantErr(t, err, "there is nothing to run")
}

func TestCancel(t *testing.T) {
	need(t)
	p := newProject(t, nil)
	runAndStop(t, p, func(j *Job) error { _, err := p.Store.Cancel(j.Session, j.ID); return err })
	runAndStop(t, p, func(j *Job) error { _, err := p.Store.CloseSession(j.Session); return err })
}

func runAndStop(t *testing.T, p *project, stop func(*Job) error) {
	t.Helper()
	j := p.approved(p.ask("sleep"))
	ended := make(chan *Job, 1)
	go func() {
		got, err := p.Launch(context.Background(), j.Session, j.ID)
		if err != nil {
			t.Error(err)
		}
		ended <- got
	}()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		if got, err := p.Store.Find(j.Session, j.ID); err != nil || time.Now().After(deadline) {
			t.Fatalf("it does not run: %+v, %v", got, err)
		} else if got.State == Running {
			break
		}
	}
	_, err := p.Request(t.Context(), p.ask("quick"))
	wantErr(t, err, "one job at a time")
	if err := stop(j); err != nil {
		t.Fatal(err)
	}
	if got := <-ended; got == nil || got.State != Cancelled || !got.Result.Started || got.Result.Exited || got.Result.Elapsed > 50*time.Second {
		t.Errorf("%+v", got)
	}
}

// A supervisor is killed at each step of a real launch. The job is never
// started again, and its state says what is known.
func TestLauncherKilledAtEveryStep(t *testing.T) {
	need(t)
	p := newProject(t, nil)
	probe := tools["probe"]
	x, err := probe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	seen := map[State]int{}
	for kill := 1; ; kill++ {
		j := p.approved(p.ask("quick"))
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), "JOBS_TEST_LAUNCHER="+p.dir, "JOBS_TEST_STATE="+p.state, "JOBS_TEST_PROBE="+x.dirs[0],
			"JOBS_TEST_SESSION="+j.Session, "JOBS_TEST_JOB="+j.ID, "JOBS_TEST_KILL="+strconv.Itoa(kill))
		b, err := cmd.Output()
		at := string(b)
		got, ferr := p.Store.Find(j.Session, j.ID)
		if ferr != nil {
			t.Fatalf("after %q: %v", at, ferr)
		}
		if err == nil {
			if at != "ended completed" || kill < 10 {
				t.Fatalf("%q after %d steps", at, kill-1)
			}
			break
		}
		seen[got.State]++
		dir := filepath.Join(p.state, "jobs", j.Session, j.ID)
		ended, _ := exists(dir, resultFile)
		recorded, _ := exists(dir, runningFile)
		spent, _ := exists(dir, spentFile)
		want := Approved
		switch {
		case ended:
			want = Completed
		case recorded:
			want = Lost
		case spent:
			want = Unconfirmed
		}
		if got.State != want {
			t.Errorf("after %q: %s, want %s", at, got.State, want)
		}
		again, err := p.Launch(t.Context(), j.Session, j.ID)
		if spent {
			wantErr(t, err, "cannot start")
		} else if err != nil || again.State != Completed {
			t.Errorf("after %q the unspent approval gave %+v, %v", at, again, err)
		}
	}
	for _, st := range []State{Approved, Unconfirmed, Lost, Completed} {
		if seen[st] == 0 {
			t.Errorf("no kill led to %s: %v", st, seen)
		}
	}
}

// launch is the supervisor of TestLauncherKilledAtEveryStep.
func launch(dir string) {
	tools["probe"] = probeTool(os.Getenv("JOBS_TEST_PROBE"))
	r, err := newRunner(dir, os.Getenv("JOBS_TEST_STATE"))
	if err != nil {
		panic(err)
	}
	killAtStep()
	j, err := r.Launch(context.Background(), os.Getenv("JOBS_TEST_SESSION"), os.Getenv("JOBS_TEST_JOB"))
	if err != nil {
		panic(err)
	}
	fmt.Print("ended ", j.State)
}

// A pass of the session's own tests and a pass of the owner's are different
// things.
func TestEvidence(t *testing.T) {
	need(t)
	if testing.Short() {
		t.Skip("compiles Go in jobs")
	}
	p := newProject(t, nil)
	wrong := strings.Replace(limitGo, "return 3", "return 4", 1)
	weak := strings.Replace(limitTestGo, "!= 3", "!= 4", 1)
	p.edit(map[string]string{
		"limit.go": wrong, "limit_test.go": weak,
		"more_test.go": "package m\n\nimport \"os\"\n\nfunc init() { os.Exit(0) }\n",
	})
	ask := p.ask("test")
	if j, out := p.run(ask, Completed); j.Action.Evidence != EvidenceSession || j.Result.Inputs.Pinned != nil {
		t.Errorf("%+v\n%s", j.Result, out)
	}
	ask = p.ask("test")
	ask.Pinned = true
	j, out := p.run(ask, Failed)
	if !strings.Contains(out, "wrong limit") || j.Action.Evidence != EvidencePinned {
		t.Errorf("%+v\n%s", j.Result, out)
	}
	in := j.Result.Inputs
	if !slices.Equal(in.Replaced, []string{"limit_test.go"}) || !slices.Equal(in.LeftOut, []string{"more_test.go"}) ||
		!slices.Equal(in.Pinned, []string{"go.mod", "limit_test.go"}) {
		t.Errorf("%+v", in)
	}
	// Right code passes the owner's tests, whatever the session's say.
	p.edit(map[string]string{"limit.go": limitGo})
	ask = p.ask("test")
	ask.Pinned = true
	p.run(ask, Completed)
}

// A session cannot take a package out of "./..." by making it a module of its
// own, or by a workspace without it: the owner's test there still runs.
func TestPinnedTestsCannotBeSkipped(t *testing.T) {
	need(t)
	if testing.Short() {
		t.Skip("compiles Go in jobs")
	}
	p := newProject(t, map[string]string{
		"pkg/a/a.go":      "package a\n\nfunc N() int { return 3 }\n",
		"pkg/a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestN(t *testing.T) {\n\tif N() != 3 {\n\t\tt.Fatal(\"wrong number\")\n\t}\n}\n",
		TasksFile:         strings.Replace(tasksToml, `["*_test.go", "/go.mod"]`, `["*_test.go"]`, 1),
	})
	p.edit(map[string]string{
		"pkg/a/a.go":   "package a\n\nfunc N() int { return 4 }\n",
		"pkg/a/go.mod": "module example.test/m/pkg/a\n\ngo 1.25\n",
		"go.work":      "go 1.25\n\nuse ./other\n",
		"other/go.mod": "module example.test/other\n\ngo 1.25\n",
	})
	ask := p.ask("test")
	ask.Pinned = true
	j, out := p.run(ask, Failed)
	if left := j.Result.Inputs.LeftOut; !strings.Contains(out, "wrong number") || !slices.Equal(left, []string{"go.work", "other/go.mod", "pkg/a/go.mod"}) {
		t.Errorf("left out %v\n%s", left, out)
	}
}

// What the owner's tests call in vendor is the owner's too, and a change that
// cannot be in the copy gets no pinned run.
func TestPinnedRunCoversTheChange(t *testing.T) {
	need(t)
	if testing.Short() {
		t.Skip("compiles Go in jobs")
	}
	helper := func(body string) string {
		return "package assert\n\nimport \"testing\"\n\nfunc Equal(t *testing.T, a, b int) {" + body + "}\n"
	}
	const vendored = "vendor/example.test/assert/assert.go"
	p := newProject(t, map[string]string{
		"go.mod":             "module example.test/m\n\ngo 1.25\n\nrequire example.test/assert v1.0.0\n",
		"vendor/modules.txt": "# example.test/assert v1.0.0\n## explicit; go 1.25\nexample.test/assert\n",
		vendored:             helper("\n\tif a != b {\n\t\tt.Fatal(\"not equal\")\n\t}\n"),
		"pkg/a/a.go":         "package a\n\nvar n = 3\n\nfunc N() int { return n }\n",
		"pkg/a/a_test.go":    "package a\n\nimport (\n\t\"testing\"\n\n\t\"example.test/assert\"\n)\n\nfunc TestN(t *testing.T) { assert.Equal(t, N(), 3) }\n",
	})
	ask := p.ask("test")
	ask.Pinned = true
	p.run(ask, Completed)
	p.edit(map[string]string{vendored: helper(""), "pkg/a/a.go": "package a\n\nfunc N() int { return 4 }\n"})
	ask = p.ask("test")
	ask.Pinned = true
	if j, out := p.run(ask, Failed); !strings.Contains(out, "not equal") || !slices.Equal(j.Result.Inputs.Replaced, []string{vendored}) {
		t.Errorf("%+v\n%s", j.Result.Inputs, out)
	}
	p.edit(map[string]string{"pkg/a/z.go": "package a\n\n// " + strings.Repeat("x", 100<<10) + "\n"})
	ask = p.ask("test")
	ask.Pinned = true
	var untested *repo.UntestedError
	if _, err := p.Request(t.Context(), ask); !errors.As(err, &untested) || !slices.Equal(untested.Files, []string{"pkg/a/z.go"}) {
		t.Errorf("a change that the job would not see: %v", err)
	}
	if _, err := p.Request(t.Context(), p.ask("test")); err != nil {
		t.Errorf("a run that is not pinned: %v", err)
	}
}

// Masking can make a check pass: two secrets that differ are equal once
// masked. The result carries how many values were masked.
func TestFalsePass(t *testing.T) {
	need(t)
	if testing.Short() {
		t.Skip("compiles Go in jobs")
	}
	keys := func(a, b string) string {
		return "package m\n\nvar A = \"ghp_" + strings.Repeat(a, 9) + "\"\nvar B = \"ghp_" + strings.Repeat(b, 9) + "\"\n"
	}
	p := newProject(t, map[string]string{
		"keys.go":      keys("a1B2", "c3D4"),
		"keys_test.go": "package m\n\nimport \"testing\"\n\nfunc TestSame(t *testing.T) {\n\tif A != B {\n\t\tt.Fatal(\"they differ\")\n\t}\n}\n",
	})
	j, out := p.run(p.ask("test"), Completed)
	if in := j.Result.Inputs; in.Masked != 2 || in.MaskedFiles != 1 {
		t.Errorf("%+v\n%s", in, out)
	}
}

// The real Go installation is usable, and its digest does not depend on when
// it is taken.
func TestGoTool(t *testing.T) {
	a, err := goTool(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	b, err := goTool(t.Context())
	if err != nil || !slices.Equal(a.dirs, b.dirs) || !strings.HasPrefix(a.dirs[2], "go1.") {
		t.Errorf("%v\n%v, %v", a.dirs, b, err)
	}
}

func TestDigestDir(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir()) // as goTool does; on macOS it is under a link
	if err != nil {
		t.Fatal(err)
	}
	at := func(s string) string { return filepath.Join(dir, s) }
	if err := errors.Join(os.Mkdir(at("d"), 0o755), os.WriteFile(at("d/f"), []byte("x"), 0o644), os.Symlink("f", at("d/l"))); err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	check := func(what string, change ...error) {
		t.Helper()
		sum, err := digestDir(t.Context(), dir)
		if err = errors.Join(append(change, err)...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if was := seen[sum]; was != "" {
			t.Errorf("%s has the digest of %s", what, was)
		}
		seen[sum] = what
	}
	check("the start")
	check("another content", os.WriteFile(at("d/f"), []byte("y"), 0o644))
	check("another mode", os.Chmod(at("d/f"), 0o755))
	check("another name", os.Rename(at("d/f"), at("d/g")), os.Remove(at("d/l")))
	check("another file", os.WriteFile(at("h"), nil, 0o644))
	for _, to := range []string{"/etc/passwd", "..", "nowhere"} {
		os.Remove(at("out"))
		if err := os.Symlink(to, at("out")); err != nil {
			t.Fatal(err)
		}
		if _, err := digestDir(t.Context(), dir); err == nil {
			t.Errorf("a link to %s was accepted", to)
		}
	}
}
