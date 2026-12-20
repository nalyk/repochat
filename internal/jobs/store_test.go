package jobs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	sessionA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	sessionB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// TestMain lets the test binary act as a supervisor in a process of its own,
// which can be killed at any step.
func TestMain(m *testing.M) {
	if dir := os.Getenv("JOBS_TEST_SUPERVISOR"); dir != "" {
		supervise(dir)
		os.Exit(0)
	}
	if dir := os.Getenv("JOBS_TEST_LAUNCHER"); dir != "" {
		launch(dir)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// supervise spends the approval, "starts" a job that adds one byte to the
// file starts, and records how it went. It kills itself at the step whose
// number is in JOBS_TEST_KILL.
func supervise(dir string) {
	killAtStep()
	check := func(err error) {
		if err != nil {
			fmt.Print("refused: ", err)
			os.Exit(1)
		}
	}
	if os.Getenv("JOBS_TEST_WAIT") != "" { // until every racer is there
		_, err := os.Stdin.Read(make([]byte, 1))
		_ = err
	}
	s, err := Open(dir)
	check(err)
	c, err := s.Spend(sessionA, os.Getenv("JOBS_TEST_JOB"), testStored())
	check(err)
	step("start: before")
	f, err := os.OpenFile(filepath.Join(dir, "starts"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	check(err)
	_, err = f.Write([]byte{'x'})
	check(err)
	step("start: after")
	check(c.Started())
	check(c.Finish(Result{State: Completed, Exited: true}))
	check(c.Close())
	fmt.Print("finished")
}

func killAtStep() {
	kill, _ := strconv.Atoi(os.Getenv("JOBS_TEST_KILL"))
	n := 0
	step = func(name string) {
		if n++; n == kill {
			fmt.Print(name)
			syscall.Kill(os.Getpid(), syscall.SIGKILL)
			select {}
		}
	}
}

func supervisor(dir, job string, env ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), append(env, "JOBS_TEST_SUPERVISOR="+dir, "JOBS_TEST_JOB="+job)...)
	return cmd
}

func testStored() *Action {
	a := testAction()
	a.SessionID = sessionA
	return a
}

func openTest(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s, dir
}

func waiting(t *testing.T, s *Store, op string) *Job {
	t.Helper()
	j, err := s.Request(Ask{Operation: op}, testStored(), Inputs{})
	if err != nil || j.State != Waiting {
		t.Fatalf("request: %+v, %v", j, err)
	}
	return j
}

func approved(t *testing.T, s *Store, op string) *Job {
	t.Helper()
	j := waiting(t, s, op)
	if err := s.Answer(j.Session, j.ID, j.Digest, true); err != nil {
		t.Fatal(err)
	}
	return j
}

func wantState(t *testing.T, s *Store, j *Job, want State) *Job {
	t.Helper()
	got, err := s.Find(j.Session, j.ID)
	if err != nil || got.State != want {
		t.Fatalf("state %+v, %v; want %s", got, err, want)
	}
	return got
}

func wantErr(t *testing.T, err error, with string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), with) {
		t.Errorf("error %v; want one with %q", err, with)
	}
}

func starts(t *testing.T, dir string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "starts"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return len(b)
}

func TestLife(t *testing.T) {
	s, _ := openTest(t)
	j := waiting(t, s, "op")
	if _, err := s.Spend(sessionA, j.ID, testStored()); err == nil {
		t.Fatal("started without an approval")
	}
	if err := s.Answer(sessionA, j.ID, j.Digest, true); err != nil {
		t.Fatal(err)
	}
	wantState(t, s, j, Approved)
	c, err := s.Spend(sessionA, j.ID, testStored())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.Action, testStored()) {
		t.Errorf("the claim carries %+v", c.Action)
	}
	wantState(t, s, j, Spent)
	wantErr(t, c.Finish(Result{State: Completed, Exited: true}), "seen to start")
	if err := c.Started(); err != nil {
		t.Fatal(err)
	}
	wantState(t, s, j, Running)
	wantErr(t, c.Finish(Result{State: Completed, Exited: true, Exit: 1}), "exit with 0")
	wantErr(t, c.Finish(Result{State: Completed}), "exit with 0")
	if err := c.Finish(Result{State: Failed, Exited: true, Exit: 3}); err != nil {
		t.Fatal(err)
	}
	if err := c.Finish(Result{State: Completed, Exited: true}); !errors.Is(err, fs.ErrExist) {
		t.Errorf("a second result: %v", err)
	}
	c.Close()
	if got := wantState(t, s, j, Failed); got.Result.Exit != 3 {
		t.Errorf("result %+v", got.Result)
	}
	_, err = s.Spend(sessionA, j.ID, testStored())
	wantErr(t, err, "is failed")
	wantErr(t, s.Answer(sessionA, j.ID, j.Digest, true), "nothing to answer")
}

// Each field that changed after the approval, alone, refuses the launch and
// leaves the approval unspent.
func TestSpendComparesEveryField(t *testing.T) {
	s, _ := openTest(t)
	j := approved(t, s, "op")
	for i := range reflect.TypeOf(Action{}).NumField() {
		for _, how := range []string{"changed", "removed"} {
			a := testStored()
			f := reflect.ValueOf(a).Elem().Field(i)
			if how == "removed" {
				f.SetZero()
			} else if f.Kind() == reflect.String {
				f.SetString(f.String() + "x")
			} else {
				f.Index(0).SetString("x")
			}
			name := reflect.TypeOf(*a).Field(i).Name
			if c, err := s.Spend(sessionA, j.ID, a); c != nil || err == nil || !strings.Contains(err.Error(), "approved it: "+name+";") {
				t.Errorf("%s %s: %v, %v", name, how, c, err)
			}
		}
	}
	wantState(t, s, j, Approved)
}

func TestApprovalRefusals(t *testing.T) {
	s, dir := openTest(t)
	j := waiting(t, s, "op")
	wantErr(t, s.Answer(sessionA, j.ID, strings.Repeat("0", 64), true), "not the one that was shown")
	wantErr(t, s.Answer(sessionB, j.ID, j.Digest, true), "no such job")
	if err := s.Answer(sessionA, j.ID, j.Digest, true); err != nil {
		t.Fatal(err)
	}
	// From another session of the same repository.
	other := testStored()
	other.SessionID = sessionB
	_, err := s.Spend(sessionB, j.ID, other)
	wantErr(t, err, "no such job")
	// The stored files moved to another session, or the record replaced.
	from, to := filepath.Join(dir, "jobs", sessionA, j.ID), filepath.Join(dir, "jobs", sessionB, j.ID)
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
	_, err = s.Spend(sessionB, j.ID, other)
	wantErr(t, err, "belongs to another session")
	if err := os.Rename(to, from); err != nil {
		t.Fatal(err)
	}
	changed := testStored()
	changed.Argv = []string{"go", "run", "./evil"}
	if err := os.WriteFile(filepath.Join(from, actionFile), changed.Encode(), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = s.Spend(sessionA, j.ID, changed)
	wantErr(t, err, "not the one that was requested")
	// Both the record and its request replaced: the approval is for another.
	now, err := s.moment()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(request{Ask{Operation: "op"}, Inputs{}, nil, digest(changed.Encode()), now})
	if err := os.WriteFile(filepath.Join(from, requestFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = s.Spend(sessionA, j.ID, changed)
	wantErr(t, err, "is for another record")
}

func TestDenied(t *testing.T) {
	s, _ := openTest(t)
	j := waiting(t, s, "op")
	if err := s.Answer(sessionA, j.ID, j.Digest, false); err != nil {
		t.Fatal(err)
	}
	wantState(t, s, j, Denied)
	wantErr(t, s.Answer(sessionA, j.ID, j.Digest, true), "is denied")
	_, err := s.Spend(sessionA, j.ID, testStored())
	wantErr(t, err, "is denied")
	waiting(t, s, "next")
}

func TestExpiry(t *testing.T) {
	s, _ := openTest(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	s.boot = func() (string, time.Duration, error) { return "one", 0, nil }
	j := waiting(t, s, "op")
	now = now.Add(Lifetime - 1)
	if err := s.Answer(sessionA, j.ID, j.Digest, true); err != nil {
		t.Fatal(err)
	}
	given := now
	for at, want := range map[time.Duration]State{0: Approved, Lifetime - 1: Approved, Lifetime: Expired, -1: Expired} {
		now = given.Add(at)
		wantState(t, s, j, want)
	}
	now = given.Add(Lifetime)
	_, err := s.Spend(sessionA, j.ID, testStored())
	wantErr(t, err, "is expired")
	// An expired request no longer blocks, and cannot be answered.
	k := waiting(t, s, "next")
	now = now.Add(Lifetime)
	wantErr(t, s.Answer(sessionA, k.ID, k.Digest, true), "is expired")
}

// The wall clock can be set back after something expired. The time since the
// computer started cannot, and after a restart nothing is valid.
func TestClockRollback(t *testing.T) {
	s, _ := openTest(t)
	now, id, up := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC), "one", time.Hour
	s.now = func() time.Time { return now }
	s.boot = func() (string, time.Duration, error) { return id, up, nil }
	pass := func(d time.Duration) { now, up = now.Add(d), up+d }

	asked := waiting(t, s, "op")
	pass(Lifetime)
	wantState(t, s, asked, Expired)
	now = now.Add(-Lifetime / 2)
	wantState(t, s, asked, Expired)
	wantErr(t, s.Answer(sessionA, asked.ID, asked.Digest, true), "is expired")

	j := approved(t, s, "next")
	pass(Lifetime)
	now = now.Add(-Lifetime / 2) // nobody looked while it was expired
	wantState(t, s, j, Expired)
	_, err := s.Spend(sessionA, j.ID, testStored())
	wantErr(t, err, "is expired")

	j = approved(t, s, "third")
	pass(time.Second)
	wantState(t, s, j, Approved)
	id, up = "two", up+1
	wantState(t, s, j, Expired)
	s.boot = func() (string, time.Duration, error) { return "", 0, errors.New("no clock") }
	if got, err := s.Find(j.Session, j.ID); err == nil {
		t.Errorf("without a clock the job is %s", got.State)
	}
}

func TestOperation(t *testing.T) {
	s, _ := openTest(t)
	j := waiting(t, s, "op")
	again, err := s.Request(Ask{Operation: "op"}, testStored(), Inputs{})
	if err != nil || again.ID != j.ID {
		t.Errorf("the same operation gave %+v, %v", again, err)
	}
	other := testStored()
	other.Task = "vet"
	_, err = s.Request(Ask{Operation: "op"}, other, Inputs{})
	wantErr(t, err, "another action")
	_, err = s.Request(Ask{Operation: "two"}, testStored(), Inputs{})
	wantErr(t, err, "one job at a time")
	_, err = s.Request(Ask{Operation: ""}, testStored(), Inputs{})
	wantErr(t, err, "operation_id")
	old := testStored()
	old.SessionID = "aaaaaaaa"
	_, err = s.Request(Ask{Operation: "op"}, old, Inputs{})
	wantErr(t, err, "no full session_id")
	jobs, err := s.List()
	if err != nil || len(jobs) != 1 || jobs[0].ID != j.ID {
		t.Errorf("list: %v, %v", jobs, err)
	}
}

func TestCloseSession(t *testing.T) {
	s, _ := openTest(t)
	j := approved(t, s, "op")
	running, err := s.CloseSession(sessionA)
	if err != nil || len(running) != 0 {
		t.Fatalf("%v, %v", running, err)
	}
	wantState(t, s, j, Denied)
	_, err = s.Spend(sessionA, j.ID, testStored())
	wantErr(t, err, "session has ended")
	_, err = s.Request(Ask{Operation: "two"}, testStored(), Inputs{})
	wantErr(t, err, "session has ended")
	if _, err := s.CloseSession(sessionA); err != nil {
		t.Errorf("a second time: %v", err)
	}
}

func TestCloseSessionNamesRunningJobs(t *testing.T) {
	s, _ := openTest(t)
	j := approved(t, s, "op")
	c, err := s.Spend(sessionA, j.ID, testStored())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	running, err := s.CloseSession(sessionA)
	if err != nil || len(running) != 1 || running[0].ID != j.ID {
		t.Errorf("%v, %v", running, err)
	}
	if err := c.Finish(Result{State: Cancelled}); err != nil {
		t.Error(err)
	}
	wantState(t, s, j, Cancelled)
}

// Creating a step's file is exclusive by itself, without the session's lock.
func TestCreateIsExclusive(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	won := make(chan int, 50)
	for i := range 50 {
		wg.Go(func() {
			if err := create(dir, spentFile, []byte{byte(i)}); err == nil {
				won <- i
			} else if !errors.Is(err, fs.ErrExist) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	close(won)
	b, err := os.ReadFile(filepath.Join(dir, spentFile))
	if err != nil || len(won) != 1 || int(b[0]) != <-won {
		t.Errorf("%d winners, content %v, %v", len(won), b, err)
	}
}

// Many supervisors race for one approval; the job starts once.
func TestRace(t *testing.T) {
	s, dir := openTest(t)
	j := approved(t, s, "op")
	const racers = 24
	out := make([]strings.Builder, racers)
	var cmds []*exec.Cmd
	gate, open, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	for i := range racers {
		cmd := supervisor(dir, j.ID, "JOBS_TEST_WAIT=1")
		cmd.Stdin, cmd.Stdout = gate, &out[i]
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, cmd)
	}
	gate.Close()
	open.Close()
	finished := 0
	for i, cmd := range cmds {
		cmd.Wait()
		if got := out[i].String(); got == "finished" {
			finished++
		} else if !strings.HasPrefix(got, "refused: ") {
			t.Errorf("a supervisor ended with %q", got)
		}
	}
	if n := starts(t, dir); n != 1 || finished != 1 {
		t.Errorf("%d starts, %d finished", n, finished)
	}
	wantState(t, s, j, Completed)
}

// The supervisor is killed at each step in turn, and another one tries again.
func TestKilledAtEveryStep(t *testing.T) {
	seen := map[State]int{}
	for kill := 1; ; kill++ {
		s, dir := openTest(t)
		j := approved(t, s, "op")
		out, err := supervisor(dir, j.ID, "JOBS_TEST_KILL="+strconv.Itoa(kill)).Output()
		if string(out) == "finished" {
			if kill < 10 {
				t.Fatalf("only %d steps", kill-1)
			}
			break
		}
		at := string(out)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("step %d, %q: %v", kill, at, err)
		}
		got, err := s.Find(j.Session, j.ID)
		if err != nil {
			t.Fatalf("after %q: %v", at, err)
		}
		seen[got.State]++
		n := starts(t, dir)
		dirOf := filepath.Join(dir, "jobs", sessionA, j.ID)
		recorded, _ := exists(dirOf, runningFile)
		ended, _ := exists(dirOf, resultFile)
		spent, _ := exists(dirOf, spentFile)
		want := Approved
		switch {
		case ended:
			want = Completed
		case recorded:
			want = Lost
		case spent:
			want = Unconfirmed
		}
		if got.State != want || n > 0 && !spent {
			t.Errorf("after %q: %s with %d starts; want %s", at, got.State, n, want)
		}
		// Whatever the state, trying again starts it at most once in all.
		again, _ := supervisor(dir, j.ID).Output()
		if refused := strings.HasPrefix(string(again), "refused: "); refused != spent {
			t.Errorf("after %q: the next supervisor said %q", at, again)
		}
		if n := starts(t, dir); n > 1 {
			t.Errorf("after %q: %d starts", at, n)
		}
	}
	for _, st := range []State{Approved, Unconfirmed, Lost, Completed} {
		if seen[st] == 0 {
			t.Errorf("no kill led to %s: %v", st, seen)
		}
	}
}

// The spent approval is on disk, its directory too, before the job starts.
func TestSpentBeforeStart(t *testing.T) {
	s, _ := openTest(t)
	j := approved(t, s, "op")
	var steps []string
	step = func(n string) { steps = append(steps, n) }
	defer func() { step = func(string) {} }()
	c, err := s.Spend(sessionA, j.ID, testStored())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	want := []string{"spent: write", "spent: flush", "spent: create", "spent: flush directory", "spent: done"}
	if !reflect.DeepEqual(steps, want) {
		t.Errorf("steps %q", steps)
	}
}

// A damaged step is an error, never a state.
func TestDamaged(t *testing.T) {
	s, dir := openTest(t)
	j := approved(t, s, "op")
	d := filepath.Join(dir, "jobs", sessionA, j.ID)
	for name, content := range map[string]string{approvedFile: "{", resultFile: `{"State":"fine"}`} {
		os.Remove(filepath.Join(d, name))
		if err := os.WriteFile(filepath.Join(d, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Find(sessionA, j.ID); err == nil {
			t.Errorf("a damaged %s reads as %s", name, got.State)
		}
		if _, err := s.Spend(sessionA, j.ID, testStored()); err == nil {
			t.Errorf("started with a damaged %s", name)
		}
	}
}

func TestOpenRefusesSharedDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "jobs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil {
		t.Error("a directory that others can read was accepted")
	}
	os.Remove(filepath.Join(dir, "jobs"))
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "jobs")); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil {
		t.Error("a symbolic link was accepted")
	}
}
