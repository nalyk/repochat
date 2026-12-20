package repo

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// movedSession is a session that took two checkpoints after its start. A call
// that still believes the session is at first is made against one that has
// moved on to second.
type movedSession struct {
	c             *changeFixture
	first, second string
}

func newMovedSession(t *testing.T) *movedSession {
	t.Helper()
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n"}, nil)
	c.replaceLine(t, "a.txt", 1, "A")
	first := c.head(t)
	c.replaceLine(t, "b.txt", 1, "B")
	return &movedSession{c: c, first: first, second: c.head(t)}
}

// callKinds runs each of the four mutating calls with the given Call. Every
// one would change the session if it were let through.
var callKinds = []struct {
	name string
	// prep makes the call do something when it is allowed to.
	prep func(t *testing.T, c *changeFixture)
	run  func(c *changeFixture, m *movedSession, call Call) error
}{
	{
		name: "apply",
		run: func(c *changeFixture, m *movedSession, call Call) error {
			_, err := c.s.ApplyCall(bg, call, "", []Change{{Op: "create", Path: "c.txt", Text: "C"}}, "C")
			return err
		},
	},
	{
		name: "undo",
		run: func(c *changeFixture, m *movedSession, call Call) error {
			_, err := c.s.UndoToCall(bg, call, m.first[:12])
			return err
		},
	},
	{
		name: "update",
		prep: func(t *testing.T, c *changeFixture) {
			write(t, c.f.dir, "owner.txt", "owner\n")
			commit(t, c.f.dir, "owner's own")
		},
		run: func(c *changeFixture, m *movedSession, call Call) error {
			_, err := c.s.UpdateCall(bg, call)
			return err
		},
	},
	{
		name: "finish",
		run: func(c *changeFixture, m *movedSession, call Call) error {
			_, err := c.s.FinishCall(bg, call, false, "")
			return err
		},
	},
}

func TestExpectedCheckpointRefusesAMovedSession(t *testing.T) {
	for _, k := range callKinds {
		t.Run(k.name, func(t *testing.T) {
			m := newMovedSession(t)
			c := m.c
			if k.prep != nil {
				k.prep(t, c)
			}
			ownerTip := gitCmd(t, c.f.dir, "rev-parse", "refs/heads/main")
			ownerBefore := ownerState(t, c.f.dir, "a.txt", "b.txt", "owner.txt", "c.txt")
			wsBefore := wsState(t, c.ws.Root)
			info := c.info(t)

			err := k.run(c, m, Call{Expect: m.first[:12]})
			if err == nil || !strings.Contains(err.Error(), "the session moved") {
				t.Fatalf("%s with a stale checkpoint: %v; want a refusal saying the session moved", k.name, err)
			}
			// Only a change set speaks of "the whole change set".
			var ce *ChangeError
			if isChangeSet := errors.As(err, &ce); isChangeSet != (k.name == "apply") {
				t.Errorf("the refusal is a %T for %s", err, k.name)
			}
			if k.name != "apply" && strings.Contains(err.Error(), "change set") {
				t.Errorf("the refusal speaks of a change set: %v", err)
			}
			mustContain(t, err.Error(), "it is at checkpoint "+m.second[:12], "not "+m.first[:12], "session_status")
			if c.head(t) != m.second {
				t.Errorf("a refused call moved the branch to %s, from %s", c.head(t), m.second)
			}
			if got := wsState(t, c.ws.Root); got != wsBefore {
				t.Errorf("a refused call changed the workspace:\n%s\nwas:\n%s", got, wsBefore)
			}
			if exists(filepath.Join(c.ws.Root, "c.txt")) {
				t.Error("part of the refused change is on disk")
			}
			if got := gitCmd(t, c.f.dir, "rev-parse", "refs/heads/main"); got != ownerTip {
				t.Errorf("the owner's branch is at %s, was %s", got, ownerTip)
			}
			if got := ownerState(t, c.f.dir, "a.txt", "b.txt", "owner.txt", "c.txt"); got != ownerBefore {
				t.Errorf("a refused call changed the owner's checkout:\n%s\nwas:\n%s", got, ownerBefore)
			}
			if now := c.info(t); now.Head != info.Head || !exists(info.Workspace) {
				t.Errorf("a refused call changed the session: %+v, was %+v", now, info)
			}
			if !strings.Contains(branches(t, c.f.dir), info.Branch) {
				t.Error("a refused call deleted the session branch")
			}
		})
	}
}

// A call that names another session does nothing; the same call that names the
// open one, or none, goes through.
func TestSessionIDIsCheckedByEveryCall(t *testing.T) {
	kinds := append(callKinds[:len(callKinds):len(callKinds)], callKinds[0])
	kinds[len(kinds)-1].name = "abandon"
	kinds[len(kinds)-1].run = func(c *changeFixture, _ *movedSession, call Call) error {
		_, err := c.s.AbandonCall(bg, call, true)
		return err
	}
	for _, k := range kinds {
		t.Run(k.name, func(t *testing.T) {
			m := newMovedSession(t)
			c := m.c
			if k.prep != nil {
				k.prep(t, c)
			}
			info := c.info(t)
			if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(info.SessionID) || info.SessionID[:8] != info.ID {
				t.Fatalf("session_id %q of session %s", info.SessionID, info.ID)
			}
			ownerTip := gitCmd(t, c.f.dir, "rev-parse", "refs/heads/main")
			wsBefore := wsState(t, c.ws.Root)
			for _, other := range []string{strings.Repeat("0", 32), info.ID + strings.Repeat("0", 24), info.ID} {
				err := k.run(c, m, Call{Session: other, Op: "op-other-session", Digest: strings.Repeat("a", 16)})
				if err == nil || !strings.Contains(err.Error(), "another session is open") {
					t.Fatalf("a call for session %s: %v", other, err)
				}
				if strings.Contains(err.Error(), info.SessionID) {
					t.Errorf("the refusal names the open session: %v", err)
				}
			}
			for _, bad := range []string{"x", strings.ToUpper(info.SessionID[:31]) + "G", info.SessionID + "0", "../" + info.ID} {
				if err := k.run(c, m, Call{Session: bad}); err == nil || !strings.Contains(err.Error(), "is not a session id") {
					t.Errorf("session_id %q: %v", bad, err)
				}
			}
			if c.head(t) != m.second || wsState(t, c.ws.Root) != wsBefore || gitCmd(t, c.f.dir, "rev-parse", "refs/heads/main") != ownerTip {
				t.Error("a refused call changed something")
			}
			if err := k.run(c, m, Call{Session: info.SessionID}); err != nil {
				t.Errorf("a call for the open session: %v", err)
			}
		})
	}
}

// A start that names a session acts on that one or on none.
func TestStartNamingASession(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	info := c.info(t)
	other := Call{Session: strings.Repeat("0", 32)}
	for _, fresh := range []bool{false, true} {
		if _, err := c.s.StartCall(bg, other, fresh); err == nil || !strings.Contains(err.Error(), "another session is open") {
			t.Errorf("fresh=%v for another session: %v", fresh, err)
		}
	}
	if now := c.info(t); now.SessionID != info.SessionID {
		t.Fatalf("session %s was replaced by %s", info.SessionID, now.SessionID)
	}
	if got, err := c.s.StartCall(bg, Call{Session: info.SessionID}, false); err != nil || !got.Resumed || got.SessionID != info.SessionID {
		t.Errorf("resume by name: %+v, %v", got, err)
	}
	next, err := c.s.StartCall(bg, Call{Session: info.SessionID}, true)
	if err != nil || next.SessionID == info.SessionID {
		t.Fatalf("replace by name: %+v, %v", next, err)
	}
	if err := c.s.Abandon(bg, false); err != nil {
		t.Fatal(err)
	}
	for _, fresh := range []bool{false, true} {
		if got, err := c.s.StartCall(bg, Call{Session: next.SessionID}, fresh); err == nil || !strings.Contains(err.Error(), "is not open") {
			t.Errorf("fresh=%v for a closed session: %+v, %v", fresh, got, err)
		}
	}
	if _, err := c.s.Current(bg); !errors.Is(err, ErrNoSession) {
		t.Errorf("a refused start opened a session: %v", err)
	}
}

// A session opened by a version without session ids goes by its short one.
func TestSessionWithoutASessionID(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	info := c.info(t)
	file := filepath.Join(c.s.dir, sessionFile)
	set := func(v any) {
		t.Helper()
		var rec map[string]any
		if err := json.Unmarshal([]byte(mustRead(t, file)), &rec); err != nil {
			t.Fatal(err)
		}
		if rec["session_id"] = v; v == nil {
			delete(rec, "session_id")
		}
		b, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	set(nil)
	if now := c.info(t); now.SessionID != info.ID {
		t.Errorf("session_id %q, want %q", now.SessionID, info.ID)
	}
	if _, err := c.s.UpdateCall(bg, Call{Session: info.ID}); err != nil {
		t.Errorf("a call by the short id: %v", err)
	}
	if _, err := c.s.UpdateCall(bg, Call{Session: info.SessionID}); err == nil {
		t.Error("an id the record does not hold was accepted")
	}
	for _, bad := range []string{"x", strings.Repeat("0", 32)} { // the second does not start with the ID
		set(bad)
		if _, err := c.s.Current(bg); !errors.Is(err, errDamagedRecord) {
			t.Errorf("session_id %q in the record: %v", bad, err)
		}
	}
}

func TestExpectedCheckpointAcceptsAnyPrefixForm(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	forms := []struct {
		name string
		of   func(head string) string
	}{
		{"7 characters", func(h string) string { return h[:7] }},
		{"12 characters", func(h string) string { return h[:12] }},
		{"40 characters", func(h string) string { return h }},
		{"12 upper-case characters", func(h string) string { return strings.ToUpper(h[:12]) }},
	}
	for i, form := range forms {
		before := c.head(t)
		path := fmt.Sprintf("n%d.txt", i)
		a, err := c.s.ApplyCall(bg, Call{Expect: form.of(before)}, "", []Change{{Op: "create", Path: path, Text: "x"}}, "new")
		if err != nil {
			t.Fatalf("ApplyCall expecting %s: %v", form.name, err)
		}
		after := c.head(t)
		if after == before || a.Checkpoint.ID != after[:12] {
			t.Errorf("%s: head %s, was %s, checkpoint %+v", form.name, after, before, a.Checkpoint)
		}
		if mustRead(t, filepath.Join(c.ws.Root, path)) != "x\n" {
			t.Errorf("%s: %s was not written", form.name, path)
		}
	}
}

func TestExpectedCheckpointIsAcceptedByEveryCallWhenTheSessionIsThere(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n"}, nil)
	c.replaceLine(t, "a.txt", 1, "A")
	head := c.head(t)

	u, err := c.s.UpdateCall(bg, Call{Expect: head[:12]})
	if err != nil {
		t.Fatalf("UpdateCall at the session's checkpoint: %v", err)
	}
	if u.Checkpoint.ID != head[:12] || c.head(t) != head {
		t.Errorf("an update with nothing to merge made a checkpoint: %+v", u.Checkpoint)
	}
	if _, err := c.s.UndoToCall(bg, Call{Expect: head[:12]}, head[:12]); err != nil {
		t.Fatalf("UndoToCall at the session's checkpoint: %v", err)
	}
	if c.head(t) != head {
		t.Error("an undo to the current checkpoint moved the branch")
	}
	// An undo that does restore files, then the finish that lands them.
	base := c.base(t)
	undone, err := c.s.UndoToCall(bg, Call{Expect: strings.ToUpper(head[:7])}, base[:12])
	if err != nil {
		t.Fatalf("UndoToCall to the start: %v", err)
	}
	if c.head(t) == head || undone.Checkpoint.Kind != "undo" {
		t.Errorf("the undo did not restore: %+v", undone.Checkpoint)
	}
	c.replaceLine(t, "b.txt", 1, "B")
	head = c.head(t)
	info := c.info(t)
	fin, err := c.s.FinishCall(bg, Call{Expect: head}, false, "")
	if err != nil {
		t.Fatalf("FinishCall at the session's checkpoint: %v", err)
	}
	if got := gitCmd(t, c.f.dir, "rev-parse", "refs/heads/main"); got != head || fin.Commit != head {
		t.Errorf("main is at %s, Finished.Commit %s; want %s", got, fin.Commit, head)
	}
	c.sessionDone(t, info)
}

func TestExpectedCheckpointRejectsMalformed(t *testing.T) {
	for _, bad := range []string{"zzzzzzz", "abc", strings.Repeat("a", 65), "0123456 ", "0x01234567"} {
		for _, k := range callKinds {
			t.Run(fmt.Sprintf("%s/%q", k.name, bad), func(t *testing.T) {
				m := newMovedSession(t)
				c := m.c
				wsBefore := wsState(t, c.ws.Root)
				ownerTip := gitCmd(t, c.f.dir, "rev-parse", "refs/heads/main")

				// The session lock is held here, so a call that reads the
				// expected checkpoint only after taking it would not return.
				release, err := c.s.acquire()
				if err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() { done <- k.run(c, m, Call{Expect: bad}) }()
				select {
				case err = <-done:
				case <-time.After(10 * time.Second):
					release()
					<-done
					t.Fatalf("%s waited for the session lock to refuse a malformed checkpoint", k.name)
				}
				release()

				if err == nil || !strings.Contains(err.Error(), "expected checkpoint") {
					t.Fatalf("%s expecting %q: %v; want a refusal naming the expected checkpoint", k.name, bad, err)
				}
				if strings.Contains(err.Error(), "the session moved") {
					t.Errorf("a malformed checkpoint was compared with the head: %v", err)
				}
				if c.head(t) != m.second {
					t.Errorf("the branch moved to %s", c.head(t))
				}
				if got := wsState(t, c.ws.Root); got != wsBefore {
					t.Errorf("the workspace changed:\n%s\nwas:\n%s", got, wsBefore)
				}
				if got := gitCmd(t, c.f.dir, "rev-parse", "refs/heads/main"); got != ownerTip {
					t.Errorf("the owner's branch moved to %s", got)
				}
				if _, err := os.Stat(c.info(t).Workspace); err != nil {
					t.Errorf("the session workspace is gone: %v", err)
				}
			})
		}
	}
}

func TestExpectedCheckpointPatterns(t *testing.T) {
	for _, ok := range []string{"0123456", "abcdef0123456789", "ABCDEF0", strings.Repeat("f", 40), strings.Repeat("f", 64)} {
		if !ExpectRe.MatchString(ok) {
			t.Errorf("ExpectRe refuses %q", ok)
		}
	}
	for _, bad := range []string{"", "abc", "012345", "zzzzzzz", strings.Repeat("a", 65), "0123456\n"} {
		if ExpectRe.MatchString(bad) {
			t.Errorf("ExpectRe accepts %q", bad)
		}
	}
	for _, ok := range []string{"abcdefgh", "a-b_c.d1234", strings.Repeat("x", 64)} {
		if !OperationIDRe.MatchString(ok) {
			t.Errorf("OperationIDRe refuses %q", ok)
		}
	}
	for _, bad := range []string{"", "short", strings.Repeat("x", 65), "has space 1234", "slash/slash1", "line\nbreak123"} {
		if OperationIDRe.MatchString(bad) {
			t.Errorf("OperationIDRe accepts %q", bad)
		}
	}
}

func TestCheckExpected(t *testing.T) {
	head := "0123456789abcdef0123456789abcdef01234567"
	if err := checkExpected(head, ""); err != nil {
		t.Errorf("no expectation: %v", err)
	}
	if err := checkExpected(head, "0123456"); err != nil {
		t.Errorf("a prefix of the head: %v", err)
	}
	if err := checkExpected(head, "0123457"); err == nil {
		t.Error("a checkpoint that is not the head was accepted")
	} else {
		var ce *ChangeError
		if !errors.As(err, &ce) {
			t.Fatalf("%T is not a *ChangeError", err)
		}
		want := "the session moved: it is at checkpoint 0123456789ab, not 0123457; another conversation may be editing it. Call session_status, read the files again and retry with the new checkpoint"
		if ce.Reason != want {
			t.Errorf("Reason:\n%s\nwant:\n%s", ce.Reason, want)
		}
	}
}

func opCall(op, digest string) Call { return Call{Op: op, Digest: digest} }

func createC(c *changeFixture, call Call) (*Applied, error) {
	return c.s.ApplyCall(bg, call, "", []Change{{Op: "create", Path: "c.txt", Text: "C"}}, "C")
}

func TestOperationReplayReturnsTheSameCheckpoint(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	call := opCall("op-aaaa1111", "d1d1d1d1d1d1d1d1")
	first, err := createC(c, call)
	if err != nil {
		t.Fatal(err)
	}
	if first.Replayed || first.Checkpoint.Operation != "op-aaaa1111" {
		t.Errorf("first call: %+v", first)
	}
	head := c.head(t)
	second, err := createC(c, call)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !second.Replayed || second.Checkpoint.ID != first.Checkpoint.ID {
		t.Errorf("replay: %+v, first %+v", second, first)
	}
	if c.head(t) != head || len(c.checkpoints(t)) != 2 {
		t.Errorf("the replay wrote: head %s, was %s; %d checkpoints", c.head(t), head, len(c.checkpoints(t)))
	}
}

func TestOperationReuseWithOtherArgumentsIsRefused(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	if _, err := createC(c, opCall("op-aaaa1111", "d1d1d1d1d1d1d1d1")); err != nil {
		t.Fatal(err)
	}
	head := c.head(t)
	_, err := c.s.ApplyCall(bg, opCall("op-aaaa1111", "d2d2d2d2d2d2d2d2"), "", []Change{{Op: "create", Path: "d.txt", Text: "D"}}, "D")
	if err == nil || !strings.Contains(err.Error(), "different call") {
		t.Fatalf("got %v; want a refusal naming a different call", err)
	}
	if c.head(t) != head || exists(filepath.Join(c.ws.Root, "d.txt")) {
		t.Error("the refused call changed the session")
	}
}

func TestOperationSurvivesRestart(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	call := opCall("op-aaaa1111", "d1d1d1d1d1d1d1d1")
	first, err := createC(c, call)
	if err != nil {
		t.Fatal(err)
	}
	c.s.Close()
	s2, _ := c.f.start(t, Options{})
	if _, err := s2.Serve(bg); err != nil {
		t.Fatal(err)
	}
	c.s = s2
	again, err := createC(c, call)
	if err != nil {
		t.Fatalf("replay after restart: %v", err)
	}
	if !again.Replayed || again.Checkpoint.ID != first.Checkpoint.ID {
		t.Errorf("after restart: %+v, first %+v", again, first)
	}
}

func TestOperationReplayWinsOverExpect(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	before := c.head(t)
	call := opCall("op-aaaa1111", "d1d1d1d1d1d1d1d1")
	call.Expect = before[:12]
	first, err := createC(c, call)
	if err != nil {
		t.Fatal(err)
	}
	again, err := createC(c, call)
	if err != nil || !again.Replayed || again.Checkpoint.ID != first.Checkpoint.ID {
		t.Fatalf("retry with the old Expect: %+v, %v", again, err)
	}
}

func TestStoredPlanReplayWinsOverExpect(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	before := c.head(t)
	plan := c.accept(t, Change{Op: "create", Path: "c.txt", Text: "C"})
	call := Call{Expect: before[:12]}
	first, err := c.s.ApplyCall(bg, call, plan.ID, nil, "C")
	if err != nil {
		t.Fatal(err)
	}
	again, err := c.s.ApplyCall(bg, call, plan.ID, nil, "C")
	if err != nil {
		t.Fatalf("retry of an applied plan with the old Expect: %v", err)
	}
	if again.Checkpoint.ID != first.Checkpoint.ID || len(c.checkpoints(t)) != 2 {
		t.Errorf("replay %+v, first %+v", again.Checkpoint, first.Checkpoint)
	}
	// A plan not applied yet is still held to Expect.
	plan2 := c.accept(t, Change{Op: "create", Path: "e.txt", Text: "E"})
	if _, err := c.s.ApplyCall(bg, call, plan2.ID, nil, "E"); err == nil || !strings.Contains(err.Error(), "the session moved") {
		t.Errorf("an unapplied plan with a stale Expect: %v", err)
	}
}

func TestConcurrentSameOperationAppliesOnce(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	call := opCall("op-aaaa1111", "d1d1d1d1d1d1d1d1")
	res := make([]*Applied, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range res {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res[i], errs[i] = createC(c, call)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if res[0].Replayed == res[1].Replayed {
		t.Errorf("Replayed: %v and %v; want exactly one", res[0].Replayed, res[1].Replayed)
	}
	if res[0].Checkpoint.ID != res[1].Checkpoint.ID || len(c.checkpoints(t)) != 2 {
		t.Errorf("%s and %s; %d checkpoints", res[0].Checkpoint.ID, res[1].Checkpoint.ID, len(c.checkpoints(t)))
	}
}

func TestOperationFromAnAbandonedSessionIsNotReplayed(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	c.replaceLine(t, "a.txt", 1, "A")
	call := opCall("op-aaaa1111", "d1d1d1d1d1d1d1d1")
	changes := []Change{{Op: "replace", Path: "a.txt", From: c.anchor(t, "a.txt", 1), To: c.anchor(t, "a.txt", 1), Text: "AA\n"}}
	if _, err := c.s.ApplyCall(bg, call, "", changes, "AA"); err != nil {
		t.Fatal(err)
	}
	if err := c.s.Abandon(bg, false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.s.Start(bg, false); err != nil {
		t.Fatal(err)
	}
	ws, err := c.s.Serve(bg)
	if err != nil {
		t.Fatal(err)
	}
	c.ws = ws
	head := c.head(t)
	a, err := c.s.ApplyCall(bg, call, "", changes, "AA")
	if err == nil || (a != nil && a.Replayed) {
		t.Fatalf("the old call in a new session: %+v, %v; want a refusal for stale anchors", a, err)
	}
	if c.head(t) != head {
		t.Error("the refused call moved the branch")
	}
	fresh := []Change{{Op: "create", Path: "c.txt", Text: "C"}}
	a, err = c.s.ApplyCall(bg, call, "", fresh, "C")
	if err != nil || a.Replayed {
		t.Fatalf("op reused with fresh anchors: %+v, %v", a, err)
	}
}

func TestUndoAndUpdateCarryOperations(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n"}, nil)
	c.replaceLine(t, "a.txt", 1, "A")
	first := c.head(t)
	c.replaceLine(t, "b.txt", 1, "B")

	undo := opCall("op-undo0001", "a1a1a1a1a1a1a1a1")
	u1, err := c.s.UndoToCall(bg, undo, first[:12])
	if err != nil {
		t.Fatal(err)
	}
	head := c.head(t)
	u2, err := c.s.UndoToCall(bg, undo, first[:12])
	if err != nil || !u2.Replayed || u2.Checkpoint.ID != u1.Checkpoint.ID || c.head(t) != head {
		t.Fatalf("undo replay: %+v, %v", u2, err)
	}
	if u1.Checkpoint.Operation != "op-undo0001" {
		t.Errorf("undo checkpoint: %+v", u1.Checkpoint)
	}

	write(t, c.f.dir, "owner.txt", "owner\n")
	commit(t, c.f.dir, "owner's own")
	up := opCall("op-updt0001", "b1b1b1b1b1b1b1b1")
	m1, err := c.s.UpdateCall(bg, up)
	if err != nil || m1.Checkpoint.Kind != "update" {
		t.Fatalf("update: %+v, %v", m1, err)
	}
	head = c.head(t)
	m2, err := c.s.UpdateCall(bg, up)
	if err != nil || !m2.Replayed || m2.Checkpoint.ID != m1.Checkpoint.ID || c.head(t) != head {
		t.Fatalf("update replay: %+v, %v", m2, err)
	}
	if _, err := c.s.UpdateCall(bg, opCall("op-updt0001", "c0c0c0c0c0c0c0c0")); err == nil || !strings.Contains(err.Error(), "different call") {
		t.Errorf("update with another digest: %v", err)
	}
}

func TestCheckpointMessagesHideTheOperationTrailer(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	if _, err := createC(c, opCall("op-aaaa1111", "d1d1d1d1d1d1d1d1")); err != nil {
		t.Fatal(err)
	}
	cp := c.checkpoints(t)[0]
	if cp.Message != "C" || cp.Operation != "op-aaaa1111" || cp.Kind != "change" {
		t.Errorf("%+v", cp)
	}
}

func TestTwoTrailerCheckpointsStillParse(t *testing.T) {
	kind, text, op, _ := checkpointKind("hand\n\nMade-through: repochat\nRepochat-Kind: change\n")
	if kind != "change" || text != "hand" || op != "" {
		t.Errorf("%q %q %q", kind, text, op)
	}
	for _, bad := range []string{
		"x\n\nMade-through: repochat\nRepochat-Kind: change\nRepochat-Operation: short d\n",
		"x\n\nMade-through: repochat\nRepochat-Kind: change\nRepochat-Operation: op-aaaa1111\n",
		"x\n\nMade-through: repochat\nRepochat-Kind: change\nRepochat-Operation: op-aaaa1111 d1d1d1d1d1d1d1d1 extra\n",
		"x\n\nMade-through: repochat\nRepochat-Kind: change\nOther: op-aaaa1111 d1d1d1d1d1d1d1d1\n",
		"x\n\nMade-through: repochat\nRepochat-Kind: change\nRepochat-Operation: op-aaaa1111 d1d1d1d1d1d1d1d1\nMore: x\n",
	} {
		if k, _, _, _ := checkpointKind(bad); k != "unknown" {
			t.Errorf("%q parsed as %s", bad, k)
		}
	}
	// A commit made with the old two-trailer message, on a real session.
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	old := gitCmd(t, c.ws.Root, "commit-tree", "-p", "HEAD", "-m", "old\n\nMade-through: repochat\nRepochat-Kind: change", "HEAD^{tree}")
	gitCmd(t, c.ws.Root, "update-ref", "refs/heads/"+c.branch(t), old)
	cps := c.checkpoints(t)
	if cps[0].Kind != "change" || cps[0].Message != "old" || cps[0].Operation != "" {
		t.Errorf("%+v", cps[0])
	}
	_, msg := commitMessage("old", "change", Call{})
	if strings.Contains(string(msg), "Operation") {
		t.Errorf("a call without an operation wrote %q", msg)
	}
}

func TestDigestMustBeSixteenHexCharacters(t *testing.T) {
	for _, bad := range []string{"", "d1", "D1D1D1D1D1D1D1D1", "d1d1d1d1d1d1d1d1d", "d1d1d1d1d1d1d1\x1e1", "d1d1d1d1d1d1d1\x1f1", "d1d1d1d1d1d1d1\x001", "d1d1d1d1d1d1d1 1"} {
		if err := validateCall(Call{Op: "op-aaaa1111", Digest: bad}); err == nil {
			t.Errorf("digest %q was accepted", bad)
		}
	}
	if err := validateCall(Call{Op: "op-aaaa1111", Digest: "0123456789abcdef"}); err != nil {
		t.Error(err)
	}
}

func readReceipts(t *testing.T, s *Sessions) []receipt {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(s.dir, "operations.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rs []receipt
	if err := json.Unmarshal(data, &rs); err != nil {
		t.Fatalf("operations.json: %v", err)
	}
	return rs
}

func TestFinishReplayAfterTheSessionClosed(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	c.replaceLine(t, "a.txt", 1, "A")
	call := opCall("fin-aaaa1111", "f1f1f1f1f1f1f1f1")
	first, err := c.s.FinishCall(bg, call, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if first.Replayed {
		t.Error("the first call reports Replayed")
	}
	owner := ownerState(t, c.f.dir, "a.txt")
	second, err := c.s.FinishCall(bg, call, false, "")
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !second.Replayed || second.Commit != first.Commit || second.Head != first.Head || second.Base != first.Base {
		t.Errorf("replay %+v, first %+v", second, first)
	}
	if got := ownerState(t, c.f.dir, "a.txt"); got != owner {
		t.Errorf("the replay changed the owner's checkout:\n%s\nwas\n%s", got, owner)
	}
	other := opCall("fin-aaaa1111", "e2e2e2e2e2e2e2e2")
	if _, err := c.s.FinishCall(bg, other, false, ""); err == nil || !strings.Contains(err.Error(), "different call") {
		t.Errorf("other digest: %v", err)
	}
}

func TestFinishStartedReceiptRefuses(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	c.replaceLine(t, "a.txt", 1, "A")
	data, _ := json.Marshal([]receipt{{ID: "fin-xxxx1111", Tool: "finish", Digest: "f1f1f1f1f1f1f1f1", State: "started", Time: time.Now()}})
	if err := os.WriteFile(filepath.Join(c.s.dir, "operations.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	tip := gitCmd(t, c.f.dir, "rev-parse", "refs/heads/main")
	_, err := c.s.FinishCall(bg, opCall("fin-xxxx1111", "f1f1f1f1f1f1f1f1"), false, "")
	if err == nil || !strings.Contains(err.Error(), "did not report its outcome") {
		t.Fatalf("got %v", err)
	}
	if got := gitCmd(t, c.f.dir, "rev-parse", "refs/heads/main"); got != tip {
		t.Error("the owner's branch moved")
	}
}

func TestFinishWritesStartedBeforeTheMergeAndDoneAfter(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	c.replaceLine(t, "a.txt", 1, "A")
	var during []receipt
	c.s.beforeOwnerMerge = func() { during = readReceipts(t, c.s) }
	if _, err := c.s.FinishCall(bg, opCall("fin-aaaa1111", "f1f1f1f1f1f1f1f1"), false, ""); err != nil {
		t.Fatal(err)
	}
	if len(during) != 1 || during[0].State != "started" || during[0].Tool != "finish" {
		t.Errorf("at the merge: %+v", during)
	}
	if after := readReceipts(t, c.s); len(after) != 1 || after[0].State != "done" || after[0].Finished == nil {
		t.Errorf("after: %+v", after)
	}
}

func TestFinishRefusedBeforeTheMergeWritesNoReceipt(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	if _, err := c.s.FinishCall(bg, opCall("fin-aaaa1111", "f1f1f1f1f1f1f1f1"), false, ""); err == nil {
		t.Fatal("finish of an empty session succeeded")
	}
	if exists(filepath.Join(c.s.dir, "operations.json")) {
		t.Error("a refused finish left a receipt")
	}
}

func TestFinishReportsTheReviewedRevision(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	base := c.base(t)
	c.replaceLine(t, "a.txt", 1, "A")
	c.replaceLine(t, "a.txt", 1, "AA")
	head := c.head(t)
	fin, err := c.s.FinishCall(bg, Call{Expect: head}, true, "squashed")
	if err != nil {
		t.Fatal(err)
	}
	if fin.Head != head || fin.Base != base {
		t.Errorf("Base %s Head %s; want %s %s", fin.Base, fin.Head, base, head)
	}
	if fin.Commit == head {
		t.Error("a squash landed the session head itself")
	}
}

func TestStartFreshReplayDoesNotStartAThirdSession(t *testing.T) {
	f := newSessionFixture(t, nil)
	s, first := f.start(t, Options{})
	call := opCall("start-aaaa1111", "a1a1a1a1a1a1a1a1")
	a, err := s.StartCall(bg, call, true)
	if err != nil {
		t.Fatal(err)
	}
	if a.ID == first.ID || a.Replayed {
		t.Fatalf("fresh start: %+v, first %+v", a, first)
	}
	b, err := s.StartCall(bg, call, true)
	if err != nil {
		t.Fatal(err)
	}
	if b.ID != a.ID || !b.Replayed {
		t.Errorf("replay: %+v, want session %s replayed", b, a.ID)
	}
	if cur, err := s.Current(bg); err != nil || cur.ID != a.ID {
		t.Errorf("current: %+v, %v", cur, err)
	}
}

func TestAbandonReplay(t *testing.T) {
	f := newSessionFixture(t, nil)
	s, _ := f.start(t, Options{})
	call := opCall("aban-aaaa1111", "b1b1b1b1b1b1b1b1")
	if replayed, err := s.AbandonCall(bg, call, false); err != nil || replayed {
		t.Fatalf("first: %v, %v", replayed, err)
	}
	if replayed, err := s.AbandonCall(bg, call, false); err != nil || !replayed {
		t.Fatalf("second: %v, %v", replayed, err)
	}
	if _, err := s.AbandonCall(bg, opCall("aban-aaaa1111", "c1c1c1c1c1c1c1c1"), false); err == nil || !strings.Contains(err.Error(), "different call") {
		t.Errorf("other digest: %v", err)
	}
	if _, err := s.AbandonCall(bg, opCall("aban-bbbb2222", "b1b1b1b1b1b1b1b1"), false); !errors.Is(err, ErrNoSession) {
		t.Errorf("new op with no session: %v", err)
	}
}

func TestReceiptsKeepTheNewest64(t *testing.T) {
	f := newSessionFixture(t, nil)
	s, _ := f.start(t, Options{})
	for i := 0; i < 65; i++ {
		if _, err := s.AbandonCall(bg, opCall(fmt.Sprintf("aban-%04d", i), "b1b1b1b1b1b1b1b1"), false); err != nil {
			t.Fatalf("abandon %d: %v", i, err)
		}
		if _, err := s.StartCall(bg, opCall(fmt.Sprintf("start-%04d", i), "a1a1a1a1a1a1a1a1"), false); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
	}
	rs := readReceipts(t, s)
	if len(rs) != 64 {
		t.Fatalf("%d receipts, want 64", len(rs))
	}
	for _, r := range rs {
		if r.ID == "aban-0000" {
			t.Error("the oldest receipt is still there")
		}
	}
	if rs[63].ID != "start-0064" {
		t.Errorf("newest is %s", rs[63].ID)
	}
}

func TestDamagedOrUnreadableReceiptsRefuseAnOperationCall(t *testing.T) {
	f := newSessionFixture(t, nil)
	s, info := f.start(t, Options{})
	path := filepath.Join(s.dir, "operations.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := s.AbandonCall(bg, opCall("aban-aaaa1111", "b1b1b1b1b1b1b1b1"), false)
	if err == nil || !strings.Contains(err.Error(), "operations.json") || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("damaged file: %v", err)
	}
	if _, err := s.StartCall(bg, opCall("start-aaaa1111", "a1a1a1a1a1a1a1a1"), true); err == nil {
		t.Error("a fresh start ran on a damaged receipt file")
	}
	if cur, err := s.Current(bg); err != nil || cur.ID != info.ID {
		t.Errorf("the refused calls changed the session: %+v, %v", cur, err)
	}
	// A call without an operation id never reads the file.
	if _, err := s.Start(bg, false); err != nil {
		t.Errorf("Start without an op: %v", err)
	}
	// A directory where the file should be cannot be read.
	os.Remove(path)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartCall(bg, opCall("start-aaaa1111", "a1a1a1a1a1a1a1a1"), false); err == nil {
		t.Error("an unreadable receipt file did not refuse the call")
	}
	if err := s.Abandon(bg, false); err != nil {
		t.Errorf("Abandon without an op: %v", err)
	}
}

func TestStartedReceiptsAreNeverEvicted(t *testing.T) {
	f := newSessionFixture(t, nil)
	s := f.sessions(t, Options{})
	if err := s.putReceipt(opCall("fin-keepme01", "f1f1f1f1f1f1f1f1"), "s1", "finish", receiptStarted, nil, nil); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 70; i++ {
		if err := s.putReceipt(opCall(fmt.Sprintf("aban-%04d", i), "b1b1b1b1b1b1b1b1"), "s1", "abandon", receiptDone, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	rs := readReceipts(t, s)
	if len(rs) != 65 || rs[0].ID != "fin-keepme01" || rs[0].State != receiptStarted {
		t.Errorf("%d receipts, first %+v", len(rs), rs[0])
	}
}

func TestStartReceiptWithoutInfoRefuses(t *testing.T) {
	f := newSessionFixture(t, nil)
	s, info := f.start(t, Options{})
	data, _ := json.Marshal([]receipt{{ID: "start-aaaa1111", Tool: "start", Digest: "a1a1a1a1a1a1a1a1", State: "done", Time: time.Now()}})
	if err := os.WriteFile(filepath.Join(s.dir, "operations.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartCall(bg, opCall("start-aaaa1111", "a1a1a1a1a1a1a1a1"), true); err == nil {
		t.Fatal("a start receipt without a result started a session")
	}
	if cur, err := s.Current(bg); err != nil || cur.ID != info.ID {
		t.Errorf("session changed: %+v, %v", cur, err)
	}
}

func TestAbandonWithBranchDeletionFailureStillLeavesAReceipt(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	c.replaceLine(t, "a.txt", 1, "A")
	branch := c.branch(t)
	other := filepath.Join(t.TempDir(), "other")
	gitCmd(t, c.f.dir, "worktree", "add", "-q", "--force", other, branch)
	call := opCall("aban-aaaa1111", "b1b1b1b1b1b1b1b1")
	if _, err := c.s.AbandonCall(bg, call, true); err == nil || !strings.Contains(err.Error(), "branch was not deleted") {
		t.Fatalf("got %v; want the branch-deletion failure", err)
	}
	if rs := readReceipts(t, c.s); len(rs) != 1 || rs[0].State != "done" {
		t.Errorf("receipts: %+v", rs)
	}
	// The retry reports the same failure, not a success.
	if replayed, err := c.s.AbandonCall(bg, call, true); !replayed || err == nil || !strings.Contains(err.Error(), "branch was not deleted") {
		t.Errorf("retry: %v, %v; want the failure reported again", replayed, err)
	}
}

func TestPartlyUpdatedFinishKeepsItsStartedReceipt(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n"}, nil)
	c.replaceLine(t, "a.txt", 1, "A")
	call := opCall("fin-aaaa1111", "f1f1f1f1f1f1f1f1")
	lock := filepath.Join(c.f.dir, ".git", "index.lock")
	c.s.beforeOwnerMerge = func() {
		write(t, c.f.dir, ".git/index.lock", "")
		write(t, c.f.dir, "b.txt", "half\n")
	}
	_, err := c.s.FinishCall(bg, call, false, "")
	os.Remove(lock)
	if err == nil || !strings.Contains(err.Error(), "partly updated") {
		t.Fatalf("got %v", err)
	}
	if rs := readReceipts(t, c.s); len(rs) != 1 || rs[0].State != "started" {
		t.Fatalf("receipts: %+v", rs)
	}
	c.s.beforeOwnerMerge = nil
	if _, err := c.s.FinishCall(bg, call, false, ""); err == nil || !strings.Contains(err.Error(), "did not report its outcome") {
		t.Errorf("retry: %v", err)
	}
}

func TestFinishRefusedByTheMergeCanBeRetried(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	if _, err := createC(c, Call{}); err != nil {
		t.Fatal(err)
	}
	call := opCall("fin-aaaa1111", "f1f1f1f1f1f1f1f1")
	// A file of the owner's appears where the merge adds one, after the
	// last check and before the merge: git refuses, touching nothing.
	c.s.beforeOwnerMerge = func() { write(t, c.f.dir, "c.txt", "mine\n") }
	if _, err := c.s.FinishCall(bg, call, false, ""); err == nil {
		t.Fatal("finish succeeded over the owner's file")
	}
	if rs := readReceipts(t, c.s); len(rs) != 0 {
		t.Fatalf("a clean refusal left receipts: %+v", rs)
	}
	c.s.beforeOwnerMerge = nil
	os.Remove(filepath.Join(c.f.dir, "c.txt"))
	if fin, err := c.s.FinishCall(bg, call, false, ""); err != nil || fin.Replayed {
		t.Fatalf("retry: %+v, %v", fin, err)
	}
}

func TestExpectedCheckpointMatchesA64HexHead(t *testing.T) {
	head := strings.Repeat("ab12", 16)
	for _, expect := range []string{head, head[:12], head[:7], strings.ToUpper(head)} {
		if err := validateCall(Call{Expect: expect}); err != nil {
			t.Errorf("validateCall(%q): %v", expect, err)
		}
		if err := checkExpected(head, expect); err != nil {
			t.Errorf("checkExpected refuses %q: %v", expect, err)
		}
	}
	if err := checkExpected(head, strings.Repeat("c", 64)); err == nil {
		t.Error("checkExpected accepts another 64-hex checkpoint")
	}
}

func TestExpectedFullHeadInASHA256Repository(t *testing.T) {
	dir := newDirPath(t)
	t.Setenv("HOME", t.TempDir())
	cmd := exec.Command("git", "init", "-q", "--object-format=sha256", "-b", "main", dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("this git has no sha256 repositories: %v %s", err, out)
	}
	gitCmd(t, dir, "config", "user.name", "Ada")
	gitCmd(t, dir, "config", "user.email", "ada@example.com")
	write(t, dir, "notes.txt", "hello\n")
	commit(t, dir, "start")
	state, _ := filepath.EvalSymlinks(t.TempDir())
	owner := open(t, dir, Options{})
	s, err := NewSessions(owner, SessionOptions{StateDir: filepath.Join(state, "sessions")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	info, err := s.Start(bg, false)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(info.Head) != 64 {
		t.Fatalf("head %q is not 64 characters", info.Head)
	}
	for i, cut := range []int{64, 12} {
		st, err := s.Status(bg)
		if err != nil {
			t.Fatal(err)
		}
		expect := st.Info.Head[:cut]
		if _, err := s.ApplyCall(bg, Call{Expect: expect}, "", []Change{{Op: "create", Path: fmt.Sprintf("n%d.txt", i), Text: "x\n"}}, "add"); err != nil {
			t.Errorf("ApplyCall with expect %q: %v", expect, err)
		}
	}
}

// I2: a receipt belongs to the session it was made in.

func TestAbandonIDFromAnEarlierSessionIsRefused(t *testing.T) {
	f := newSessionFixture(t, nil)
	s, _ := f.start(t, Options{})
	call := opCall("aban-reuse-01", "b1b1b1b1b1b1b1b1")
	if replayed, err := s.AbandonCall(bg, call, false); err != nil || replayed {
		t.Fatalf("first: %v, %v", replayed, err)
	}
	b, err := s.Start(bg, false)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := s.AbandonCall(bg, call, false)
	if err == nil || replayed || !strings.Contains(err.Error(), "belongs to an earlier session") || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("reuse in a later session: replayed=%v, %v", replayed, err)
	}
	if cur, err := s.Current(bg); err != nil || cur.ID != b.ID {
		t.Errorf("the later session did not stay open: %+v, %v", cur, err)
	}
	// With no session open, the id is the earlier call's retry: replayed.
	if err := s.Abandon(bg, false); err != nil {
		t.Fatal(err)
	}
	if replayed, err := s.AbandonCall(bg, call, false); err != nil || !replayed {
		t.Errorf("retry with no session open: %v, %v", replayed, err)
	}
}

func TestStartIDFromAnEarlierSessionIsRefused(t *testing.T) {
	f := newSessionFixture(t, nil)
	s := f.sessions(t, Options{})
	call := opCall("start-reuse-1", "a1a1a1a1a1a1a1a1")
	a, err := s.StartCall(bg, call, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Abandon(bg, false); err != nil {
		t.Fatal(err)
	}
	// No session open: the receipt's session is closed, so nothing is
	// replayed and nothing is started.
	info, err := s.StartCall(bg, call, false)
	if err == nil || !strings.Contains(err.Error(), "belongs to an earlier session") {
		t.Fatalf("reuse after the session closed: %+v, %v", info, err)
	}
	if _, err := s.Current(bg); !errors.Is(err, ErrNoSession) {
		t.Errorf("a session was opened: %v", err)
	}
	// Another session open: refused, and that session stays.
	b, err := s.Start(bg, false)
	if err != nil {
		t.Fatal(err)
	}
	if b.ID == a.ID {
		t.Fatal("the new session has the old id")
	}
	if info, err := s.StartCall(bg, call, false); err == nil || !strings.Contains(err.Error(), "belongs to an earlier session") {
		t.Fatalf("reuse while another session is open: %+v, %v", info, err)
	}
	if cur, err := s.Current(bg); err != nil || cur.ID != b.ID {
		t.Errorf("current: %+v, %v", cur, err)
	}
}

func TestFinishIDFromAnEarlierSessionIsRefused(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	c.replaceLine(t, "a.txt", 1, "A")
	call := opCall("fin-reuse-001", "f1f1f1f1f1f1f1f1")
	if _, err := c.s.FinishCall(bg, call, false, ""); err != nil {
		t.Fatal(err)
	}
	b, err := c.s.Start(bg, false)
	if err != nil {
		t.Fatal(err)
	}
	if fin, err := c.s.FinishCall(bg, call, false, ""); err == nil || !strings.Contains(err.Error(), "belongs to an earlier session") {
		t.Fatalf("reuse in a later session: %+v, %v", fin, err)
	}
	if cur, err := c.s.Current(bg); err != nil || cur.ID != b.ID {
		t.Errorf("the later session did not stay open: %+v, %v", cur, err)
	}
}

func TestReceiptWithoutASessionMatchesNoOpenSession(t *testing.T) {
	f := newSessionFixture(t, nil)
	s, info := f.start(t, Options{})
	put := func(rs ...receipt) {
		t.Helper()
		data, _ := json.Marshal(rs)
		if err := os.WriteFile(filepath.Join(s.dir, "operations.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stored := *info
	put(receipt{ID: "aban-old-0001", Tool: "abandon", Digest: "b1b1b1b1b1b1b1b1", State: "done", Time: time.Now()},
		receipt{ID: "start-old-001", Tool: "start", Digest: "a1a1a1a1a1a1a1a1", State: "done", Time: time.Now(), Info: &stored},
		receipt{ID: "fin-old-00001", Tool: "finish", Digest: "f1f1f1f1f1f1f1f1", State: "done", Time: time.Now(), Finished: &Finished{Commit: info.Base}})
	if _, err := s.AbandonCall(bg, opCall("aban-old-0001", "b1b1b1b1b1b1b1b1"), false); err == nil || !strings.Contains(err.Error(), "belongs to an earlier session") {
		t.Errorf("old abandon receipt with a session open: %v", err)
	}
	if _, err := s.StartCall(bg, opCall("start-old-001", "a1a1a1a1a1a1a1a1"), false); err == nil || !strings.Contains(err.Error(), "belongs to an earlier session") {
		t.Errorf("old start receipt with a session open: %v", err)
	}
	if _, err := s.FinishCall(bg, opCall("fin-old-00001", "f1f1f1f1f1f1f1f1"), false, ""); err == nil || !strings.Contains(err.Error(), "belongs to an earlier session") {
		t.Errorf("old finish receipt with a session open: %v", err)
	}
	if cur, err := s.Current(bg); err != nil || cur.ID != info.ID {
		t.Fatalf("the session changed: %+v, %v", cur, err)
	}
	if err := s.Abandon(bg, false); err != nil {
		t.Fatal(err)
	}
	// With none open they are replayed, as before.
	if replayed, err := s.AbandonCall(bg, opCall("aban-old-0001", "b1b1b1b1b1b1b1b1"), false); err != nil || !replayed {
		t.Errorf("old abandon receipt with no session: %v, %v", replayed, err)
	}
	if fin, err := s.FinishCall(bg, opCall("fin-old-00001", "f1f1f1f1f1f1f1f1"), false, ""); err != nil || !fin.Replayed {
		t.Errorf("old finish receipt with no session: %+v, %v", fin, err)
	}
}

func TestReceiptsRecordTheirSession(t *testing.T) {
	f := newSessionFixture(t, nil)
	s := f.sessions(t, Options{})
	a, err := s.StartCall(bg, opCall("start-rec-001", "a1a1a1a1a1a1a1a1"), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AbandonCall(bg, opCall("aban-rec-0001", "b1b1b1b1b1b1b1b1"), false); err != nil {
		t.Fatal(err)
	}
	for _, r := range readReceipts(t, s) {
		if r.Session != a.ID {
			t.Errorf("receipt %s has session %q, want %s", r.ID, r.Session, a.ID)
		}
	}
}

// m1: a zero-byte receipt file is what a crash before the first write can
// leave: it holds no receipts. Anything else that does not parse still
// refuses.
func TestEmptyReceiptFileHoldsNone(t *testing.T) {
	f := newSessionFixture(t, nil)
	s := f.sessions(t, Options{})
	path := filepath.Join(s.dir, "operations.json")
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartCall(bg, opCall("start-empty-1", "a1a1a1a1a1a1a1a1"), false); err != nil {
		t.Fatalf("start with an empty receipt file: %v", err)
	}
	if rs := readReceipts(t, s); len(rs) != 1 {
		t.Errorf("receipts: %+v", rs)
	}
	if err := os.WriteFile(path, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartCall(bg, opCall("start-empty-2", "a1a1a1a1a1a1a1a1"), false); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("a receipt file holding only a newline: %v", err)
	}
}

// m2: a start receipt that cannot be written is a note of the result.
func TestStartReceiptFailureIsANote(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not bind root")
	}
	f := newSessionFixture(t, nil)
	s, _ := f.start(t, Options{})
	if err := os.Chmod(s.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(s.dir, 0o700) })
	info, err := s.StartCall(bg, opCall("start-nowrite", "a1a1a1a1a1a1a1a1"), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Notes) != 1 || !strings.Contains(info.Notes[0], "receipt") || !strings.Contains(info.Notes[0], "not recognised") {
		t.Errorf("notes: %q", info.Notes)
	}
}

// m3: the receipt says whether the start resumed the open session.
func TestStartReceiptKnowsItResumed(t *testing.T) {
	f := newSessionFixture(t, nil)
	s := f.sessions(t, Options{})
	a, err := s.StartCall(bg, opCall("start-new-001", "a1a1a1a1a1a1a1a1"), false)
	if err != nil || a.Resumed {
		t.Fatalf("new start: %+v, %v", a, err)
	}
	b, err := s.StartCall(bg, opCall("start-res-001", "a1a1a1a1a1a1a1a1"), false)
	if err != nil || !b.Resumed {
		t.Fatalf("resume: %+v, %v", b, err)
	}
	for op, want := range map[string]bool{"start-new-001": false, "start-res-001": true} {
		r, err := s.StartCall(bg, opCall(op, "a1a1a1a1a1a1a1a1"), false)
		if err != nil || !r.Replayed || r.Resumed != want {
			t.Errorf("replay of %s: %+v, %v; want Resumed=%v", op, r, err, want)
		}
	}
}

// I1: the finish records where the owner's branch was before the merge.
func TestFinishRecordsTheBranchBeforeTheMerge(t *testing.T) {
	for _, squash := range []bool{false, true} {
		c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
		before := gitCmd(t, c.f.dir, "rev-parse", "refs/heads/main")
		c.replaceLine(t, "a.txt", 1, "A")
		fin, err := c.s.FinishCall(bg, Call{}, squash, "squashed")
		if err != nil {
			t.Fatal(err)
		}
		if fin.Before != before {
			t.Errorf("squash=%v: Before %q, want %s", squash, fin.Before, before)
		}
		if diff := gitCmd(t, c.f.dir, "diff", fin.Before, fin.Commit); !strings.Contains(diff, "+A") {
			t.Errorf("squash=%v: git diff Before Commit:\n%s", squash, diff)
		}
	}
}

// An operation id names one call, whichever tool made it: the ids that
// checkpoints carry and the ids that receipts record are one namespace.
func TestOperationIDIsRefusedAcrossTools(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	if _, err := createC(c, opCall("shared-op-0001", "d1d1d1d1d1d1d1d1")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.s.AbandonCall(bg, opCall("shared-op-0001", "b1b1b1b1b1b1b1b1"), false); err == nil || !strings.Contains(err.Error(), "different call") {
		t.Fatalf("abandon with an apply's id: %v; want a refusal naming a different call", err)
	}
	if _, err := c.s.FinishCall(bg, opCall("shared-op-0001", "c1c1c1c1c1c1c1c1"), false, ""); err == nil || !strings.Contains(err.Error(), "different call") {
		t.Fatalf("finish with an apply's id: %v; want a refusal naming a different call", err)
	}
	if _, err := c.s.StartCall(bg, opCall("shared-op-0002", "a1a1a1a1a1a1a1a1"), false); err != nil {
		t.Fatal(err)
	}
	head := c.head(t)
	_, err := c.s.ApplyCall(bg, opCall("shared-op-0002", "d2d2d2d2d2d2d2d2"), "", []Change{{Op: "create", Path: "d.txt", Text: "D"}}, "D")
	if err == nil || !strings.Contains(err.Error(), "different call") {
		t.Fatalf("apply with a start's id: %v; want a refusal naming a different call", err)
	}
	if c.head(t) != head {
		t.Error("the refused apply changed the session")
	}
}

// An undo that had nothing to do still reserves its operation id: the same id
// with other arguments is refused, the same call runs again.
func TestNoopUndoReservesItsOperationID(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	if _, err := createC(c, Call{}); err != nil {
		t.Fatal(err)
	}
	head := c.head(t)
	call := opCall("undo-noop-0001", "e1e1e1e1e1e1e1e1")
	if _, err := c.s.UndoToCall(bg, call, head); err != nil {
		t.Fatalf("no-op undo: %v", err)
	}
	if _, err := c.s.UndoToCall(bg, opCall("undo-noop-0001", "e2e2e2e2e2e2e2e2"), head[:12]); err == nil || !strings.Contains(err.Error(), "different call") {
		t.Fatalf("reuse with other arguments: %v; want a refusal naming a different call", err)
	}
	if _, err := c.s.ApplyCall(bg, opCall("undo-noop-0001", "d9d9d9d9d9d9d9d9"), "", []Change{{Op: "create", Path: "d.txt", Text: "D"}}, "D"); err == nil || !strings.Contains(err.Error(), "different call") {
		t.Fatalf("apply with the undo's id: %v", err)
	}
	// The same call after another change reports the earlier no-op and does
	// not act on the change made since.
	if _, err := c.s.ApplyCall(bg, Call{}, "", []Change{{Op: "create", Path: "e.txt", Text: "E"}}, "E"); err != nil {
		t.Fatal(err)
	}
	after := c.head(t)
	again, err := c.s.UndoToCall(bg, call, head)
	if err != nil || !again.Replayed {
		t.Fatalf("the same call again: %+v, %v; want a replay", again, err)
	}
	if c.head(t) != after {
		t.Error("the replayed no-op undo acted")
	}
	if !strings.HasPrefix(head, again.Checkpoint.ID) {
		t.Errorf("the replay reports %s; want the checkpoint the no-op found, %s", again.Checkpoint.ID, head)
	}
}

// A receipt just written is never the one evicted, whatever "started" ones
// fill the file.
func TestTheNewestDoneReceiptIsKept(t *testing.T) {
	f := newSessionFixture(t, nil)
	s := f.sessions(t, Options{})
	for i := 0; i < 70; i++ {
		if err := s.putReceipt(opCall(fmt.Sprintf("fin-%04d-x", i), "f1f1f1f1f1f1f1f1"), "s1", "finish", receiptStarted, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 66; i++ {
		if err := s.putReceipt(opCall(fmt.Sprintf("aban-%04d", i), "b1b1b1b1b1b1b1b1"), "s1", "abandon", receiptDone, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	rs := readReceipts(t, s)
	if len(rs) != 70+64 || rs[len(rs)-1].ID != "aban-0065" {
		t.Errorf("%d receipts, newest %s", len(rs), rs[len(rs)-1].ID)
	}
}

// A fresh start that made its session but did not record its answer leaves a
// "started" receipt, and a retry is refused rather than run over the session.
func TestFreshStartRetryAfterACrashIsRefused(t *testing.T) {
	f := newSessionFixture(t, nil)
	s, _ := f.start(t, Options{})
	call := opCall("fresh-crash-0001", "a2a2a2a2a2a2a2a2")
	if err := s.putReceipt(call, "", "start", receiptStarted, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartCall(bg, call, true); err == nil || !strings.Contains(err.Error(), "did not report") {
		t.Fatalf("retry: %v; want a refusal", err)
	}
	// A fresh start that fails before making anything leaves no receipt.
	rs := readReceipts(t, s)
	for _, r := range rs {
		if r.ID == "fresh-ok-0001" {
			t.Fatal("unexpected")
		}
	}
	call2 := opCall("fresh-ok-0001", "a3a3a3a3a3a3a3a3")
	info, err := s.StartCall(bg, call2, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range readReceipts(t, s) {
		if r.ID == "fresh-ok-0001" && (r.State != receiptDone || r.Session != info.ID) {
			t.Errorf("receipt %+v", r)
		}
	}
}

// A call for another session does not even open this one's workspace, which
// would restore its files and remove those that no checkpoint holds.
func TestOtherSessionLeavesTheWorkspaceAlone(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n"}, nil)
	info := c.info(t)
	m := Change{Op: "create", Path: "b.txt", Text: "b\n"}
	write(t, info.Workspace, "stray.txt", "not in a checkpoint\n")
	write(t, info.Workspace, "a.txt", "changed behind repochat\n")
	before := wsState(t, info.Workspace)
	call := Call{Session: strings.Repeat("0", 32)}
	for name, run := range map[string]func(s *Sessions) error{
		"apply":   func(s *Sessions) error { _, err := s.ApplyCall(bg, call, "", []Change{m}, "m"); return err },
		"undo":    func(s *Sessions) error { _, err := s.UndoToCall(bg, call, info.Head); return err },
		"update":  func(s *Sessions) error { _, err := s.UpdateCall(bg, call); return err },
		"finish":  func(s *Sessions) error { _, err := s.FinishCall(bg, call, false, ""); return err },
		"abandon": func(s *Sessions) error { _, err := s.AbandonCall(bg, call, true); return err },
		"start":   func(s *Sessions) error { _, err := s.StartCall(bg, call, true); return err },
	} {
		s := c.f.sessions(t, Options{}) // a process that has not opened it yet
		if err := run(s); err == nil || !strings.Contains(err.Error(), "session") {
			t.Errorf("%s: %v", name, err)
		}
		if got := wsState(t, info.Workspace); got != before {
			t.Errorf("%s changed the workspace:\n%s\nwas\n%s", name, got, before)
		}
		s.Close()
	}
}
