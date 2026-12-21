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
		if err := gate.Check(p.Store, p.info.SessionID, p.info.Head); err == nil || !strings.Contains(err.Error(), `requires the pinned checks of the task "test"`) {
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
	j, _ = p.run(ask, Completed)
	if j.Action.Merge != MergeOptional || strings.Contains(Checks([]*Job{j}, p.info.Head), "Required") {
		t.Errorf("a run with other arguments is told as the required one: %s", j.Action.Merge)
	}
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
	if err := gate.Check(p.Store, p.info.SessionID, p.info.Head); err != nil {
		t.Error(err)
	}
	jobs, err := p.Store.Of(p.info.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if s := Checks(jobs, p.info.Head); !strings.Contains(s, "pinned checks passed") || !strings.Contains(s, "command completed, exit 0") {
		t.Errorf("%s", s)
	}
	if err := gate.Check(p.Store, strings.Repeat("0", 32), p.info.Head); err == nil {
		t.Error("a gate of another session let a merge through")
	}
	if err := (&Gate{session: p.info.SessionID}).Check(p.Store, strings.Repeat("0", 32), p.info.Head); err == nil {
		t.Error("a gate that requires nothing let another session's merge through")
	}
	now := *gate.required[0]
	now.Timeout++
	if err := (&Gate{session: p.info.SessionID, required: []*Task{&now}}).Check(p.Store, p.info.SessionID, p.info.Head); err == nil {
		t.Error("a run of the task as it was before was enough")
	}
	p.edit(map[string]string{"limit.go": limitGo + "\n// edited\n"})
	refused("a run on an earlier checkpoint")
	if s := Checks(jobs, p.info.Head); s != "Checks: none on record for this checkpoint.\n" {
		t.Errorf("%s", s)
	}
}

// Every required task has its own receipt, the one that satisfies it, and other
// runs do not hide it.
func TestChecksNameEachRequiredRun(t *testing.T) {
	var jobs []*Job
	add := func(id, task, checkpoint, evidence, merge string, s State) {
		j := &Job{ID: id, State: s, Action: &Action{Task: task, Checkpoint: checkpoint, Evidence: evidence, Merge: merge}}
		if s != Lost {
			j.Result = &Result{State: s, Started: true, Exited: true}
		}
		jobs = append(jobs, j)
	}
	add("lint-old", "lint", "c1", EvidencePinned, MergeRequired, Completed)
	add("unit-ok", "unit", "c2", EvidencePinned, MergeRequired, Completed)
	add("lint-ok", "lint", "c2", EvidencePinned, MergeRequired, Completed)
	add("lint-own", "lint", "c2", EvidenceSession, MergeOptional, Completed)
	add("unit-part", "unit", "c2", EvidencePinned, MergeOptional, Completed)
	add("unit-later", "unit", "c2", EvidencePinned, MergeRequired, Failed)
	add("e2e-lost", "e2e", "c2", EvidencePinned, MergeRequired, Lost)
	for _, required := range [][]string{nil, {"e2e", "lint", "unit"}} {
		got := Checks(jobs, "c2", required...)
		at := 0
		for _, want := range []string{
			"Required check e2e: NOT satisfied", "Job e2e-lost,",
			"Required check lint, satisfied", "Job lint-ok,",
			"Required check unit, satisfied", "Job unit-ok,",
			"Other runs", "Job lint-own,", "Job unit-part,", "Job unit-later,",
		} {
			i := strings.Index(got[at:], want)
			if i < 0 {
				t.Fatalf("no %q where it belongs in\n%s", want, got)
			}
			at += i
		}
		if strings.Count(got, "Job ") != 6 {
			t.Errorf("a run is told twice, or one of another checkpoint is told:\n%s", got)
		}
	}
	if got := Checks(jobs, "c3", "unit"); got != "Required check unit: none on record for this checkpoint.\n" {
		t.Error(got)
	}
}

// A receipt gives an exit status only for a program that exited by itself, and
// claims nothing was checked by one that never started.
func TestReceiptWithoutExit(t *testing.T) {
	a := &Action{Task: "test", Checkpoint: "abc", Evidence: EvidencePinned}
	for _, r := range []Result{
		{State: Failed, Detail: "it did not start: x"}, {State: Cancelled, Detail: "it did not start: x"},
		{State: Failed, Started: true, Detail: "killed"}, {State: Failed, Started: true, Detail: "it ran out of memory"},
		{State: TimedOut, Started: true}, {State: Cancelled, Started: true},
	} {
		got := (&Job{Action: a, State: r.State, Result: &r}).Receipt()
		if strings.Contains(got, "exit") {
			t.Errorf("%+v:\n%s", r, got)
		}
		if ran := strings.Contains(got, "checked on") && strings.Contains(got, "evidence:"); ran != r.Started {
			t.Errorf("%+v:\n%s", r, got)
		}
	}
	r := Result{State: Failed, Started: true, Exited: true, Exit: 7}
	if got := (&Job{Action: a, State: Failed, Result: &r}).Receipt(); !strings.Contains(got, "command failed, exit 7") {
		t.Error(got)
	}
}

// A supervisor takes over the session's jobs that the last one left.
func TestResume(t *testing.T) {
	need(t)
	p := newProject(t, nil)
	j := p.approved(p.ask("quick"))
	v := p.supervisor(nil)
	if err := v.Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(time.Minute); ; time.Sleep(50 * time.Millisecond) {
		now, err := p.Store.Find(j.Session, j.ID)
		if err != nil {
			t.Fatal(err)
		}
		if now.State == Completed {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("still %s", now.State)
		}
	}
}

// What an unreadable tasks file requires is not known, so nothing is merged.
func TestGateUnreadable(t *testing.T) {
	p := newProject(t, map[string]string{TasksFile: "[task.test\n"})
	if g, err := p.Gate(t.Context(), p.info.SessionID); err == nil || g != nil {
		t.Errorf("%+v, %v", g, err)
	}
}

// A damaged job is an error, and no reason to forget the others or to panic.
func TestResumeDamaged(t *testing.T) {
	need(t)
	p := newProject(t, nil)
	j := p.approved(p.ask("quick"))
	at := filepath.Join(p.state, "jobs", j.Session, j.ID, "request")
	if err := errors.Join(os.Chmod(at, 0o600), os.Truncate(at, 0)); err != nil {
		t.Fatal(err)
	}
	if err := p.supervisor(nil).Resume(t.Context()); err == nil {
		t.Error("a damaged job was not noticed")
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
