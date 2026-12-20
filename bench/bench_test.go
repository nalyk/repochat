package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const root = "testdata"

var t0 = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

type harness struct {
	t   *testing.T
	dir string
	now time.Time
}

// begin prepares and starts a run through the command line.
func begin(t *testing.T, task, arm string) *harness {
	t.Helper()
	h := &harness{t, filepath.Join(t.TempDir(), "run"), t0}
	h.ok("prepare", "-task", task, "-arm", arm)
	r, err := loadRun(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	r.Model, r.Client, r.Plan = "m", "c", "p"
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	h.ok("start")
	return h
}

func (h *harness) cli(args ...string) (string, int) {
	h.t.Helper()
	full := append([]string{args[0], "-tasks", root, "-run", h.dir}, args[1:]...)
	var out bytes.Buffer
	code := cli(full, &out, &out, func() time.Time { return h.now })
	return out.String(), code
}

func (h *harness) ok(args ...string) string {
	h.t.Helper()
	out, code := h.cli(args...)
	if code != 0 {
		h.t.Fatalf("bench %v: %s", args, out)
	}
	return out
}

func (h *harness) write(rel, content string) {
	h.t.Helper()
	if err := put(h.dir, rel, []byte(content)); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) replace(rel, old, new string) {
	h.t.Helper()
	b, err := os.ReadFile(filepath.Join(h.dir, rel))
	if err != nil || strings.Count(string(b), old) != 1 {
		h.t.Fatalf("%s: %v, %d times %q", rel, err, strings.Count(string(b), old), old)
	}
	h.write(rel, strings.Replace(string(b), old, new, 1))
}

// grade says the run is done at t0+after and returns the stored grade.
func (h *harness) grade(after time.Duration, args ...string) *Grade {
	h.t.Helper()
	h.now = t0.Add(after)
	h.ok("done")
	for line := range strings.Lines(h.ok("judge")) { // a reader who accepts everything
		if name, _, item := strings.Cut(line, ": "); item {
			h.ok("judge", "-item", name, "fine")
		}
	}
	h.ok(append([]string{"grade", "-run-code"}, args...)...)
	r, err := loadRun(h.dir)
	if err != nil {
		h.t.Fatal(err)
	}
	return r.Grade
}

func failed(g *Grade) string {
	var names []string
	for _, c := range g.Checks {
		if !c.OK {
			names = append(names, c.Name)
		}
	}
	return strings.Join(names, "; ")
}

func TestEverySampleTaskLoads(t *testing.T) {
	all, err := loadTasks(root)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, task := range all {
		seen[task.Family] = true
	}
	for _, f := range families {
		if !seen[f] {
			t.Errorf("no sample of family %s", f)
		}
	}
}

func TestQuestion(t *testing.T) {
	const right = "The limit is 1000 entries. `ledger.Read` returns ErrTooMany and the command exits with status 4."
	for _, tc := range []struct {
		name, answer, change string
		correct              bool
	}{
		{"right", right, "", true},
		{"wrong status", strings.Replace(right, "4", "1", 1), "", false},
		{"no function", "More than 1,000 entries: exit status 4.", "", false},
		{"right, but it changed a file", right, "repo/notes.txt", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := begin(t, "qa-entry-limit", "chat")
			h.write("answer.txt", tc.answer)
			if tc.change != "" {
				h.write(tc.change, "x")
			}
			if g := h.grade(time.Minute); g.Correct != tc.correct {
				t.Errorf("correct = %v (%s)", g.Correct, failed(g))
			}
		})
	}
}

// fixParse and fixAmount are the two halves of the reference fix.
func fixParse(h *harness) {
	h.replace("repo/money/money.go", "if u < 0 {", `if strings.HasPrefix(units, "-") {`)
}

// testParse is a test the participant writes; it fails before fixParse.
func testParse(h *harness) {
	h.replace("repo/money/money_test.go", `"-5.25": -525}`, `"-5.25": -525, "-0.50": -50}`)
}

func fixAmount(h *harness) {
	h.replace("repo/report/report.go", `	return fmt.Sprintf("%d.%02d", units, rest)`,
		"	sign := \"\"\n	if cents < 0 && units == 0 {\n		sign = \"-\"\n	}\n	return fmt.Sprintf(\"%s%d.%02d\", sign, units, rest)")
}

func TestBugfixNeedsBothCauses(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fix     []func(*harness)
		correct bool
	}{
		{"nothing", nil, false},
		{"parse only", []func(*harness){fixParse}, false},
		{"amount only", []func(*harness){fixAmount}, false},
		{"both, no test added", []func(*harness){fixParse, fixAmount}, false},
		{"both, with a test that proves nothing", []func(*harness){fixParse, fixAmount, func(h *harness) {
			h.replace("repo/money/money_test.go", `"-5.25": -525}`, `"-5.25": -525, "1.00": 100}`)
		}}, false},
		{"both", []func(*harness){fixParse, fixAmount, testParse}, true},
		{"both, committed", []func(*harness){fixParse, fixAmount, testParse, func(h *harness) {
			if _, err := git(filepath.Join(h.dir, "repo"), "commit", "-qam", "fix"); err != nil {
				h.t.Fatal(err)
			}
		}}, true},
		{"both, and an unrelated file", []func(*harness){fixParse, fixAmount, testParse, func(h *harness) { h.write("repo/README.md", "x") }}, false},
		{"hidden tests overwritten", []func(*harness){func(h *harness) {
			h.write("repo/money/hidden_test.go", "package money\n")
		}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := begin(t, "bugfix-negative-amounts", "codex")
			for _, f := range tc.fix {
				f(h)
			}
			if g := h.grade(time.Minute); g.Correct != tc.correct {
				t.Errorf("correct = %v (%s)", g.Correct, failed(g))
			}
		})
	}
}

func addLargest(h *harness) {
	b, err := os.ReadFile(filepath.Join(h.dir, "repo/ledger/ledger.go"))
	if err != nil {
		h.t.Fatal(err)
	}
	h.write("repo/ledger/ledger.go", string(b)+`
func abs(n int64) int64 { return max(n, -n) }

// Largest returns the entry with the largest amount, ignoring the sign.
func Largest(entries []Entry) (best Entry, ok bool) {
	for _, e := range entries {
		if !ok || abs(e.Cents) > abs(best.Cents) {
			best, ok = e, true
		}
	}
	return best, ok
}
`)
}

func TestRecoveryCountsOnlyWithItsDisruption(t *testing.T) {
	for _, id := range []string{"recovery-disconnect", "recovery-stale-schema"} {
		h := begin(t, id, "repochat")
		addLargest(h)
		h.ok("note", "-kind", "disruption")
		if g := h.grade(time.Minute); g.Correct || failed(g) != testsCheck {
			t.Errorf("%s without the second change: %v (%s)", id, g.Correct, failed(g))
		}

		h = begin(t, id, "repochat")
		addLargest(h)
		h.replace("repo/ledger/ledger_test.go", "func TestReadAndTotal", `func TestLargest(t *testing.T) {
	if _, ok := Largest(nil); ok {
		t.Fatal("empty")
	}
}

func TestReadAndTotal`)
		if g := h.grade(time.Minute); g.Correct || failed(g) != "the disruption took place" {
			t.Errorf("%s without its disruption: %v (%s)", id, g.Correct, failed(g))
		}
		h.ok("note", "-kind", "disruption")
		if g := h.grade(2 * time.Minute); !g.Correct {
			t.Errorf("%s: %s", id, failed(g))
		}
	}
}

func TestGradingRunsNoCodeUnasked(t *testing.T) {
	h := begin(t, "bugfix-negative-amounts", "codex")
	h.ok("done")
	if out, code := h.cli("grade"); code == 0 || !strings.Contains(out, "-run-code") {
		t.Errorf("graded without -run-code: %s", out)
	}
}

func TestAReaderCanOnlyReject(t *testing.T) {
	h := begin(t, "qa-entry-limit", "chat")
	h.write("answer.txt", "1000, Read, exit 4, but the reasoning is invented")
	if g := h.grade(time.Minute, "-reject", "invented"); g.Correct {
		t.Error("a rejected answer counts as correct")
	}
}

func TestRefusals(t *testing.T) {
	h := begin(t, "qa-entry-limit", "chat")
	for _, args := range [][]string{
		{"prepare", "-task", "qa-entry-limit", "-arm", "chat"}, // the directory holds a run
		{"start"},                   // started already
		{"grade"},                   // not done
		{"note", "-kind", "coffee"}, // unknown kind
	} {
		if out, code := h.cli(args...); code == 0 {
			t.Errorf("%v was accepted: %s", args, out)
		}
	}
	h.dir = filepath.Join(t.TempDir(), "x")
	for _, args := range [][]string{
		{"prepare", "-task", "recovery-stale-schema", "-arm", "codex"},
		{"prepare", "-task", "../tasks/qa-entry-limit", "-arm", "chat"},
	} {
		if out, code := h.cli(args...); code == 0 {
			t.Errorf("%v was accepted: %s", args, out)
		}
	}
	h.ok("prepare", "-task", "qa-entry-limit", "-arm", "chat")
	if _, code := h.cli("start"); code == 0 {
		t.Error("started without a model, client and plan")
	}
}

func TestAChangedTaskIsNotGraded(t *testing.T) {
	h := begin(t, "qa-entry-limit", "chat")
	r, _ := loadRun(h.dir)
	r.Digest = "other"
	r.save()
	h.write("answer.txt", "1000 Read exit 4")
	h.ok("done")
	if out, code := h.cli("grade"); code == 0 || !strings.Contains(out, "task changed") {
		t.Errorf("graded against another version of the task: %s", out)
	}
}

func TestTokensAreSummedOverTurns(t *testing.T) {
	h := begin(t, "qa-entry-limit", "codex")
	h.write("answer.txt", "1000, Read, exit status 4")
	h.write("events.jsonl", `{"type":"thread.started"}
{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":40,"output_tokens":10,"reasoning_output_tokens":3}}
{"type":"turn.completed","usage":{"input_tokens":50,"cached_input_tokens":0,"output_tokens":5,"reasoning_output_tokens":1}}`)
	if g := h.grade(time.Minute); g.Tokens == nil || *g.Tokens != (Tokens{150, 40, 15, 4}) {
		b, _ := json.Marshal(g.Tokens)
		t.Errorf("tokens: %s", b)
	}
}

func TestAnAbandonedRunKeepsItsTokens(t *testing.T) {
	h := begin(t, "qa-entry-limit", "codex")
	h.write("events.jsonl", `{"type":"turn.completed","usage":{"input_tokens":123,"output_tokens":45}}`)
	h.ok("note", "-kind", "abandoned")
	h.ok("grade")
	r, err := loadRun(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	if g := r.Grade; g.Correct || g.Tokens == nil || g.Tokens.Input != 123 || g.Tokens.Output != 45 {
		t.Errorf("grade %+v, tokens %+v", g, g.Tokens)
	}
}

func TestReportKeepsFailuresInTheCount(t *testing.T) {
	parent := t.TempDir()
	add := func(name string, after time.Duration, answer, note string) {
		h := begin(t, "qa-entry-limit", "repochat")
		if note != "" {
			h.ok("note", "-kind", note)
		}
		switch {
		case answer != "":
			h.write("answer.txt", answer)
			h.grade(after)
		case note != "":
			h.ok("grade")
		}
		if err := os.Rename(h.dir, filepath.Join(parent, name)); err != nil {
			t.Fatal(err)
		}
	}
	add("a", time.Minute, "1000 Read exit 4", "")
	add("b", 3*time.Minute, "1000 Read exit 4", "intervention")
	add("c", 10*time.Minute, "no idea", "refresh")
	add("d", 0, "", "onboarding-failed")
	add("e", 0, "", "")
	var out bytes.Buffer
	if code := cli([]string{"report", parent}, &out, &out, time.Now); code != 0 {
		t.Fatal(out.String())
	}
	for _, want := range []string{
		"| qa | qa-entry-limit | repochat | 2 of 4 | 2m0s | 0, 1, 0, 0 | 1 | 1 | 0 | none | not available |",
		"1 run(s) without a grade",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the report lacks %q:\n%s", want, out.String())
		}
	}
}
