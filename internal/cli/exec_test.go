package cli

import (
	"bufio"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nalyk/repochat/internal/jobs"
)

const versionTask = "[task.version]\nargv = [\"go\", \"version\"]\n"

func withTasks(t *testing.T, e *testEnv, content string) {
	t.Helper()
	at := filepath.Join(e.repo, jobs.TasksFile)
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOut(t, e.repo, "add", "-A")
	gitOut(t, e.repo, "-c", "user.name=A", "-c", "user.email=a@example.com", "commit", "-q", "-m", "tasks")
}

func TestTasksAreAcceptedInATerminal(t *testing.T) {
	e := setup(t, "")
	if _, errs, code := runCLI("tasks", "--root", e.repo); code != 1 || !strings.Contains(errs, "there are no tasks") {
		t.Errorf("%d %s", code, errs)
	}
	withTasks(t, e, versionTask+"# \x1b[2Jhidden\n")
	if _, errs, code := runCLI("tasks", "accept", "--root", e.repo); code != 1 || !strings.Contains(errs, "needs") && !strings.Contains(errs, "there is none here") {
		t.Errorf("without a terminal: %d %s", code, errs)
	}
	if _, errs, code := runCLI("tasks", "accept", "--yes", "--root", e.repo); code != 2 {
		t.Errorf("--yes exists: %d %s", code, errs)
	}
	for answer, want := range map[string]int{"\n": 1, "n\n": 1} {
		c, errb := ttyConsole(answer)
		if code := cmdTasks(c, []string{"accept", "--root", e.repo}); code != want || !strings.Contains(errb.String(), "Nothing was accepted") || strings.Contains(errb.String(), "\x1b[2J") {
			t.Errorf("%q: %d %s", answer, code, errb)
		}
	}
	c, errb := ttyConsole("y\n")
	if code := cmdTasks(c, []string{"accept", "--root", e.repo}); code != 0 {
		t.Fatalf("%d %s", code, errb)
	}
	if _, errs, _ := runCLI("tasks", "--root", e.repo); !strings.Contains(errs, "You accepted exactly this file") {
		t.Errorf("%s", errs)
	}
	withTasks(t, e, versionTask+"# changed\n")
	if _, errs, _ := runCLI("tasks", "--root", e.repo); !strings.Contains(errs, "You have not accepted this file") {
		t.Errorf("a changed file: %s", errs)
	}
	if _, errs, code := runCLI("tasks", "revoke", "--root", e.repo); code != 0 {
		t.Errorf("%d %s", code, errs)
	}
}

func TestExecNeedsWrite(t *testing.T) {
	e := setup(t, "")
	if _, errs, code := runCLI("tools", "--exec", "--root", e.repo); code != 2 || !strings.Contains(errs, "--write") {
		t.Errorf("%d %s", code, errs)
	}
	if n := toolCount(t, "--write", "--exec", "--root", e.repo); n != 26 {
		t.Errorf("%d tools", n)
	}
	if n := toolCount(t, "--write", "--root", e.repo); n != 22 {
		t.Errorf("%d tools without --exec", n)
	}
}

func needExecution(t *testing.T) {
	t.Helper()
	if err := checkExecution(t.Context()); err != nil {
		if runtime.GOOS != "linux" || os.Getenv("REPOCHAT_REQUIRE_SANDBOX") == "" && os.Getenv("CI") == "" {
			t.Skipf("NOT TESTED, isolated execution does not work here: %v", err)
		}
		t.Fatal(err)
	}
}

// A job that was asked for and approved while no server ran is started by the
// next one, without any call.
func TestServerTakesOverJobs(t *testing.T) {
	needExecution(t)
	e := setup(t, "drive")
	withTasks(t, e, versionTask)
	saveProfile(t, testKey)
	if _, errs, code := runCLI("call", "--write", "--root", e.repo, "start_session", "{}"); code != 0 {
		t.Fatal(errs)
	}
	c, out := ttyConsole("y\n")
	if code := cmdTasks(c, []string{"accept", "--root", e.repo}); code != 0 {
		t.Fatal(out)
	}
	c, _ = ttyConsole("")
	p, err := openPlace(t.Context(), c, &session{Root: e.repo})
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	info, err := p.ss.Current(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	j, err := (&jobs.Runner{Store: p.store, Sessions: p.ss}).Request(t.Context(), jobs.Ask{Session: info.SessionID, Checkpoint: info.Head, Task: "version", Operation: "op-00001"})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.store.Answer(j.Session, j.ID, j.Digest, true); err != nil {
		t.Fatal(err)
	}
	_, _, done := start("--root", e.repo, "--write", "--exec")
	t.Cleanup(func() { runCLI("stop"); <-done })
	waitFor(t, "the approved job to end", func() bool {
		now, err := p.store.Find(j.Session, j.ID)
		if err == nil && !now.State.Active() && now.State != jobs.Completed {
			t.Fatalf("%s: %s", now.State, now.Receipt())
		}
		return err == nil && now.State == jobs.Completed
	})
}

// The whole way, through the launcher and its server: ChatGPT asks, the owner
// decides in another terminal, the server runs it, and the end of the session
// voids what is left.
func TestApproveAndRun(t *testing.T) {
	needExecution(t)
	e := setup(t, "drive")
	withTasks(t, e, versionTask)
	saveProfile(t, testKey)
	_, errb, done := start("--root", e.repo, "--write", "--exec")
	waitFor(t, "the stand-in's requests to be served", func() bool { return e.readRecord().Responses["read"] != "" })
	t.Cleanup(func() { runCLI("stop"); <-done })
	d := newDriver(t, e)
	c, out := ttyConsole("y\n")
	if code := cmdTasks(c, []string{"accept", "--root", e.repo}); code != 0 {
		t.Fatal(out)
	}
	text, _ := d.call("session_status", map[string]any{})
	m := resultMeta(text)
	ask := func(op string) map[string]any {
		return map[string]any{"session_id": m["session_id"], "checkpoint": m["head"], "task": "version", "operation_id": op}
	}
	answer := func(reply string) string {
		t.Helper()
		waitFor(t, "a job that waits", func() bool {
			out, _, _ := runCLI("jobs", "--root", e.repo)
			return strings.Contains(out, "waiting")
		})
		if _, errs, code := runCLI("approve", "--root", e.repo); code != 1 || !strings.Contains(errs, "there is none here") {
			t.Errorf("approved without a terminal: %d %s", code, errs)
		}
		c, out := ttyConsole(reply)
		if code := cmdApprove(c, []string{"--root", e.repo, "--full"}); code != 0 {
			t.Errorf("%d %s", code, out)
		}
		return out.String()
	}
	shown := make(chan string, 1)
	go func() { shown <- answer("y\n") }()
	text, isErr := d.call("run_task", ask("op-00001"))
	if isErr || !strings.Contains(text, "command completed, exit 0") || !strings.Contains(text, "go version go") {
		t.Errorf("%s", text)
	}
	saw := <-shown
	for _, want := range []string{`"/go/bin/go" "version"`, m["head"].(string), "network      none", "GOPROXY=off", "seccomp", "Run this once? [y/N]"} {
		if !strings.Contains(saw, want) {
			t.Errorf("the owner was not shown %q:\n%s", want, saw)
		}
	}
	waitFor(t, "the notes in the terminal", func() bool {
		return strings.Contains(errb.String(), "repochat approve ") && strings.Contains(errb.String(), ": completed")
	})
	go func() { shown <- answer("\n") }()
	if text, _ := d.call("run_task", ask("op-00002")); !strings.Contains(text, "the owner said no") {
		t.Errorf("the default answer: %s", text)
	}
	<-shown

	// The session ends while a job waits: nobody can approve it any more.
	got := make(chan string, 1)
	go func() { text, _ := d.call("run_task", ask("op-00003")); got <- text }()
	waitFor(t, "a job that waits", func() bool {
		out, _, _ := runCLI("jobs", "--root", e.repo)
		return strings.Contains(out, "waiting")
	})
	if _, errs, code := runCLI("session", "abandon", "--root", e.repo); code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	select {
	case text := <-got:
		if !strings.Contains(text, "the session ended") {
			t.Errorf("%s", text)
		}
	case <-time.After(time.Minute):
		t.Error("the call did not return")
	}
	c, out = ttyConsole("y\n")
	if code := cmdApprove(c, []string{"--root", e.repo}); code != 0 || !strings.Contains(out.String(), "No job of this repository waits") {
		t.Errorf("%d %s", code, out)
	}
}

// hook acts once, when the question is being answered, and answers yes.
type hook struct{ act func() }

func (h *hook) Read(b []byte) (int, error) {
	if h.act != nil {
		h.act()
		h.act = nil
	}
	return copy(b, "y\n"), nil
}

// The terminal says that a required check is missing even when no job was ever
// asked for, and merges only the checkpoint it showed.
func TestFinishInTheTerminal(t *testing.T) {
	e := setup(t, "")
	withTasks(t, e, "[task.test]\nargv = [\"go\", \"test\", \"./...\"]\npinned = [\"*_test.go\"]\nmerge = \"required\"\n")
	call := func(tool, args string) {
		t.Helper()
		if out, errs, code := runCLI("call", "--write", "--root", e.repo, tool, args); code != 0 {
			t.Fatal(out, errs)
		}
	}
	call("start_session", "{}")
	edit := func(n string) {
		call("apply_changes", `{"changes":[{"op":"create","path":"new`+n+`.txt","text":"x\n"}]}`)
	}
	edit("1")
	c, out := ttyConsole("")
	c.rd = bufio.NewReader(&hook{act: func() { edit("2") }})
	if code := cmdSession(c, []string{"finish", "--root", e.repo}); code != 1 {
		t.Errorf("%d: a checkpoint that was not shown was merged\n%s", code, out)
	}
	if !strings.Contains(out.String(), "requires the pinned checks") {
		t.Errorf("no warning:\n%s", out)
	}
	for _, n := range []string{"1", "2"} {
		if _, err := os.Stat(filepath.Join(e.repo, "new"+n+".txt")); err == nil {
			t.Errorf("new%s.txt was merged", n)
		}
	}
	c, out = ttyConsole("y\n")
	if code := cmdSession(c, []string{"finish", "--root", e.repo}); code != 0 {
		t.Errorf("%d\n%s", code, out)
	}
}

// A module that takes the place of another leaves their number as it was: the
// owner sees its name when asked to approve, and ChatGPT does not.
func TestApproveNamesNewModules(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("jobs need Linux")
	}
	e := setup(t, "")
	cache := t.TempDir()
	t.Setenv("GOMODCACHE", cache)
	at := filepath.Join(cache, "cache", "download", "example.test", "private", "@v")
	if err := os.MkdirAll(at, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"v1.0.0.mod", "v1.0.0.zip", "v1.1.0.mod", "v1.1.0.zip"} {
		if err := os.WriteFile(filepath.Join(at, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sum := func(version string) {
		t.Helper()
		line := "example.test/private " + version
		if err := os.WriteFile(filepath.Join(e.repo, "go.sum"), []byte(line+" h1:x=\n"+line+"/go.mod h1:y=\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gitOut(t, e.repo, "add", "-A")
		gitOut(t, e.repo, "-c", "user.name=A", "-c", "user.email=a@example.com", "commit", "-q", "-m", "modules")
	}
	sum("v1.0.0")
	withTasks(t, e, "[task.test]\nargv = [\"go\", \"test\", \"./...\"]\nmodules = \"cache\"\n")
	call := func(tool string) {
		t.Helper()
		if out, errs, code := runCLI("call", "--write", "--root", e.repo, tool, "{}"); code != 0 {
			t.Fatal(out, errs)
		}
	}
	call("start_session")
	c, out := ttyConsole("y\n")
	if code := cmdTasks(c, []string{"accept", "--root", e.repo}); code != 0 {
		t.Fatal(out)
	}
	// approve asks for a run, answers yes, and uses the approval up.
	approve := func(op string, options ...string) string {
		t.Helper()
		c, _ := ttyConsole("")
		p, err := openPlace(t.Context(), c, &session{Root: e.repo})
		if err != nil {
			t.Fatal(err)
		}
		defer p.close()
		info, err := p.ss.Current(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		j, err := (&jobs.Runner{Store: p.store, Sessions: p.ss}).Request(t.Context(), jobs.Ask{Session: info.SessionID, Checkpoint: info.Head, Operation: op, Task: "test"})
		if err != nil {
			t.Fatal(err)
		}
		if r := j.Receipt(); strings.Contains(r, "example.test") {
			t.Errorf("ChatGPT is told the module:\n%s", r)
		}
		c, out := ttyConsole("y\n")
		if code := cmdApprove(c, append([]string{"--root", e.repo}, options...)); code != 0 {
			t.Fatal(out)
		}
		claim, err := p.store.Spend(j.Session, j.ID, j.Action)
		if err != nil {
			t.Fatal(err)
		}
		claim.Close()
		return out.String()
	}
	const number = "1 module(s) from your module cache, private ones too"
	for _, step := range []struct {
		say, not string
		got      string
	}{
		{"all of them are new", "example.test", approve("first")},
		{"None is new since", "v1.1.0", approve("same", "--full")},
	} {
		if !strings.Contains(step.got, step.say) || !strings.Contains(step.got, number) || strings.Contains(step.got, step.not) {
			t.Errorf("want %q and not %q:\n%s", step.say, step.not, step.got)
		}
	}
	sum("v1.1.0")
	call("update_session")
	if got := approve("updated"); !strings.Contains(got, number) || !strings.Contains(got, "New since") || !strings.Contains(got, "example.test/private v1.1.0") {
		t.Errorf("the new module is not named:\n%s", got)
	}
}
