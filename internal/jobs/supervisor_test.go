package jobs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (p *project) supervisor(report func(*Job)) *Supervisor {
	v := NewSupervisor(p.Runner, report)
	p.t.Cleanup(v.Close)
	return v
}

func (p *project) wait(v *Supervisor, j *Job) *Job {
	p.t.Helper()
	got, err := v.Wait(p.t.Context(), j.Session, j.ID, time.Now().Add(time.Minute))
	if err != nil {
		p.t.Fatal(err)
	}
	return got
}

func (p *project) answer(j *Job, yes bool) {
	p.t.Helper()
	if err := p.Store.Answer(j.Session, j.ID, j.Digest, yes); err != nil {
		p.t.Fatal(err)
	}
}

// An approved job is started by whichever supervisor sees it, once.
func TestSupervisor(t *testing.T) {
	need(t)
	p := newProject(t, nil)
	told := make(chan *Job, 10)
	one, two := p.supervisor(func(j *Job) { told <- j }), p.supervisor(func(j *Job) { told <- j })
	ask := p.ask("quick")
	j, err := one.Request(t.Context(), ask)
	if err != nil {
		t.Fatal(err)
	}
	one.Attend(j)
	one.Attend(j)
	two.Attend(j)
	if now, err := one.Wait(t.Context(), j.Session, j.ID, time.Now().Add(time.Second)); err != nil || now.State != Waiting {
		t.Fatalf("without an answer: %+v, %v", now, err)
	}
	p.answer(j, true)
	if got := p.wait(one, j); got.State != Completed {
		t.Fatalf("%s %s", got.State, got.Why)
	}
	for _, want := range []State{Waiting, Waiting, Completed, Completed} {
		if got := <-told; got.State != want {
			t.Errorf("told %s, want %s", got.State, want)
		}
	}
	// The same call later, with the session elsewhere, is the same job.
	p.edit(map[string]string{"limit.go": limitGo + "\n// edited\n"})
	if again, err := one.Request(t.Context(), ask); err != nil || again.ID != j.ID {
		t.Errorf("the same call again: %+v, %v", again, err)
	}

	no, err := one.Request(t.Context(), p.ask("quick"))
	if err != nil {
		t.Fatal(err)
	}
	p.answer(no, false)
	if got := p.wait(one, no); got.State != Denied || !strings.Contains(got.Receipt(), "It did not run: the owner said no.") {
		t.Errorf("%s", got.Receipt())
	}
}

// A job that cannot start any more says why, and the next can be asked for.
func TestSupervisorRefuses(t *testing.T) {
	need(t)
	p := newProject(t, nil)
	v := p.supervisor(nil)
	j := p.approved(p.ask("quick"))
	p.edit(map[string]string{"limit.go": limitGo + "\n// edited\n"})
	if got := p.wait(v, j); got.State != Denied || !strings.Contains(got.Why, "the session moved") {
		t.Fatalf("%s %q", got.State, got.Why)
	}
	if _, err := v.Request(t.Context(), p.ask("quick")); err != nil {
		t.Error(err)
	}
}

func TestSupervisorCloses(t *testing.T) {
	need(t)
	p := newProject(t, nil)
	v := p.supervisor(nil)
	j := p.approved(p.ask("sleep"))
	v.Attend(j)
	for {
		if now, err := p.Store.Find(j.Session, j.ID); err != nil || !now.State.Active() {
			t.Fatalf("%+v, %v", now, err)
		} else if now.State == Running {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	v.Close()
	wantState(t, p.Store, j, Cancelled)
	later := p.approved(p.ask("quick"))
	v.Attend(later)
	wantState(t, p.Store, later, Approved)
}

// Where isolation does not work, nobody is asked to approve anything.
func TestSupervisorCannotRun(t *testing.T) {
	p := newProject(t, nil)
	v := p.supervisor(nil)
	_, err := v.Request(t.Context(), p.ask("quick"))
	var cannot *CannotRunError
	if !errors.As(err, &cannot) {
		t.Fatalf("%v", err)
	}
	if jobs, err := p.Store.Of(p.info.SessionID); err != nil || len(jobs) > 0 {
		t.Errorf("%v, %v", jobs, err)
	}
}

func TestReceiptsAndGate(t *testing.T) {
	need(t)
	required := strings.Replace(tasksToml, "pinned  =", "merge   = \"required\"\npinned  =", 1)
	required = strings.Replace(required, `"go", "test", "-count=1"`, `"probe", "nothing"`, 1)
	p := newProject(t, map[string]string{TasksFile: required, "conf.txt": "t=ghp_" + strings.Repeat("a1B2", 9) + "\n"})
	p.edit(map[string]string{"limit_test.go": limitTestGo + "\n// weaker\n", "more_test.go": "package m\n"})
	gate, err := p.Gate(t.Context(), p.info.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	refused := func(what string) {
		t.Helper()
		if err := gate.Check(p.info.SessionID, p.info.Head); err == nil || !strings.Contains(err.Error(), `requires the pinned checks of the task "test"`) {
			t.Errorf("%s: %v", what, err)
		}
	}
	refused("nothing ran")
	ask := p.ask("test")
	j, _ := p.run(ask, Completed)
	if r := j.Receipt(); !strings.Contains(r, "command completed, exit 0") || strings.Contains(r, "checks passed") || !strings.Contains(r, "MASKED: 1 ") {
		t.Errorf("%s", r)
	}
	refused("a session run")
	ask = p.ask("test")
	ask.Pinned, ask.Args = true, map[string][]string{"packages": {"./other"}}
	p.run(ask, Completed)
	refused("a pinned run of something else")
	ask.Operation, ask.Args = "lost", nil
	lost := p.approved(ask)
	c, err := p.Store.Spend(lost.Session, lost.ID, lost.Action)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	refused("an unconfirmed run")
	if r := wantState(t, p.Store, lost, Unconfirmed).Receipt(); !strings.Contains(r, "may or may not have run") {
		t.Errorf("%s", r)
	}
	ask.Operation = "pinned"
	j, _ = p.run(ask, Completed)
	for _, want := range []string{"pinned checks passed (exit 0", "sanitized projection of checkpoint " + p.info.Head, `did not see that: "limit_test.go"`, `did not see them: "more_test.go"`, "not proof against"} {
		if !strings.Contains(j.Receipt(), want) {
			t.Errorf("no %q in\n%s", want, j.Receipt())
		}
	}
	if err := gate.Check(p.info.SessionID, p.info.Head); err != nil {
		t.Error(err)
	}
	jobs, err := p.Store.Of(p.info.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if s := Checks(jobs, p.info.Head); !strings.Contains(s, "pinned checks passed") || !strings.Contains(s, "command completed, exit 0") {
		t.Errorf("%s", s)
	}
	if err := gate.Check(strings.Repeat("0", 32), p.info.Head); err == nil {
		t.Error("a gate of another session let a merge through")
	}
	p.edit(map[string]string{"limit.go": limitGo + "\n// edited\n"})
	refused("a run on an earlier checkpoint")
	if s := Checks(jobs, p.info.Head); strings.Count(s, "none ran on this checkpoint") != 2 {
		t.Errorf("%s", s)
	}
}

func TestPrune(t *testing.T) {
	s, dir := openTest(t)
	waiting(t, s, "op")
	if err := s.EndSession(sessionB); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "jobs", sessionB)); err == nil {
		t.Error("a session without jobs left something behind")
	}
	future := time.Now().Add(time.Hour)
	if err := s.Prune(future); err != nil {
		t.Fatal(err)
	}
	if jobs, _ := s.Of(sessionA); len(jobs) != 1 {
		t.Fatal("the jobs of an open session were removed")
	}
	if err := s.EndSession(sessionA); err != nil {
		t.Fatal(err)
	}
	if err := s.Prune(time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if jobs, _ := s.Of(sessionA); len(jobs) != 1 || jobs[0].State != Denied || jobs[0].Why != "the session ended" {
		t.Fatalf("%+v", jobs)
	}
	if err := s.Prune(future); err != nil {
		t.Fatal(err)
	}
	if jobs, err := s.List(); err != nil || len(jobs) != 0 {
		t.Errorf("%v, %v", jobs, err)
	}
}
