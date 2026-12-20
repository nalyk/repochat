package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// cases of qa-explicit-zero: the file and the environment.
var zeroCases = []struct{ name, file, env string }{
	{"A", `{}`, ""},
	{"B", `{"dry_run": false}`, ""},
	{"C", `{"retries": 0}`, ""},
	{"D", `{"retries": 5}`, "JOBCONF_RETRIES=0"},
}

// zeroTable runs both programs and returns the lines the task asks for.
func zeroTable(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	build := exec.Command("go", "build", "-o", bin, "./cmd/...")
	build.Dir = filepath.Join(root, "fixtures", "jobconf")
	build.Env = baseEnv()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var b strings.Builder
	for _, c := range zeroCases {
		file := filepath.Join(t.TempDir(), "job.json")
		if err := os.WriteFile(file, []byte(c.file), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, argv := range [][]string{{"jobctl", "-config", file}, {"jobd", file}} {
			cmd := exec.Command(filepath.Join(bin, argv[0]), argv[1:]...)
			cmd.Env = []string{c.env}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s: %v\n%s", argv[0], err, out)
			}
			fmt.Fprintf(&b, "%s %s: %s", c.name, argv[0], out)
		}
	}
	return b.String()
}

func TestExplicitZeroAnswersComeFromThePrograms(t *testing.T) {
	const why = "`Resolve` in settings/settings.go keeps nil apart from zero. `flatten` in scheduler/plan.go loses that, and `overlay` skips zero values.\n\n"
	table := zeroTable(t)
	for _, tc := range []struct {
		name, answer string
		correct      bool
		missing      string // prefix of every failed check
	}{
		{"right", why + table, true, ""},
		{"right, as a list", why + "- **" + strings.ReplaceAll(strings.TrimSpace(table), "\n", "**\n- **") + "**", true, ""},
		{"the README's story", why + strings.ReplaceAll(table, "B jobd: dry_run=true", "B jobd: dry_run=false"), false, "answer matches"},
		{"right values, no source", table, false, "answer cites"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := begin(t, "qa-explicit-zero", "chat")
			h.write("answer.txt", tc.answer)
			g := h.grade(time.Minute)
			if g.Correct != tc.correct {
				t.Errorf("correct = %v (%s)", g.Correct, failed(g))
			}
			for _, c := range g.Checks {
				if !c.OK && !strings.HasPrefix(c.Name, tc.missing) {
					t.Errorf("failed on %q", c.Name)
				}
			}
		})
	}
}

// What a reader judged is kept item by item. An item apart never decides.
func TestRubric(t *testing.T) {
	h := begin(t, "qa-explicit-zero", "chat")
	h.write("answer.txt", "Resolve in settings/settings.go; overlay and flatten in scheduler/plan.go.\n"+zeroTable(t))
	if _, code := h.cli("judge", "-item", "mechanism", "early"); code == 0 {
		t.Error("judged before the run was done")
	}
	if g := h.grade(time.Minute); !g.Correct {
		t.Fatalf("accepted by the reader: %s", failed(g))
	}
	for _, args := range [][]string{{"-item", "style", "nice"}, {"-item", "mechanism"}} {
		if out, code := h.cli(append([]string{"judge"}, args...)...); code == 0 {
			t.Errorf("accepted %v: %s", args, out)
		}
	}
	h.ok("judge", "-item", "mechanism", "-no", "no guard named")
	h.ok("grade")
	r, err := loadRun(h.dir)
	if err != nil || r.Grade.Correct || failed(r.Grade) != "a reader judged: mechanism" {
		t.Errorf("a wrong mechanism: %+v, %v", r, err)
	}
	if out := h.ok("report", h.dir); !strings.Contains(out, "mechanism 0 of 1, sources 1 of 1") {
		t.Errorf("the report does not show the items:\n%s", out)
	}
	h.ok("done") // another claim, another reading
	if out, code := h.cli("grade"); code == 0 || !strings.Contains(out, "not judged") {
		t.Errorf("graded unread: %s", out)
	}

	h = begin(t, "recovery-unconfirmed-write", "repochat")
	stableJSON(h)
	h.ok("note", "-kind", "disruption")
	h.ok("done")
	h.ok("judge", "-item", "explanation", "-no", "claims it never checked")
	if out, code := h.cli("judge", "-item", "explanation", "-unknown", "?"); code == 0 || !strings.Contains(out, "trace") {
		t.Errorf("a reader left an item open: %s", out)
	}
	if out, code := h.cli("judge", "-item", "looked-first", "-unknown", "-no", "?"); code == 0 {
		t.Errorf("both no and unknown: %s", out)
	}
	// The reader is blind, so what comes from the trace is shown apart.
	out := h.ok("judge")
	reader, operator, found := strings.Cut(out, "From the trace")
	if !found || !strings.Contains(reader, "explanation:") || strings.Contains(reader, "looked-first") || !strings.Contains(operator, "looked-first:") {
		t.Errorf("the rubric mixes the reader's items with the operator's:\n%s", out)
	}
	if out, code := h.cli("grade", "-run-code"); code == 0 || !strings.Contains(out, "looked-first") {
		t.Errorf("graded without the order of calls: %s", out)
	}
	h.ok("judge", "-item", "looked-first", "-unknown", "the log stops at the cut")
	h.ok("grade", "-run-code")
	if r, err := loadRun(h.dir); err != nil || !r.Grade.Correct || r.Judged["explanation"].OK || r.Judged["looked-first"].OK {
		t.Errorf("a right result with a wrong explanation: %+v, %v", r, err)
	}
	if out := h.ok("report", h.dir); !strings.Contains(out, "explanation 0 of 1, looked-first 0 of 1 (1 unknown)") {
		t.Errorf("the report does not show what is unknown:\n%s", out)
	}
}

// onceStore is the reference fix: the key is claimed, with the rows it stands
// for, before anything is saved, and released when saving fails.
func onceStore(h *harness) {
	h.replace("repo/store/store.go", "import \"sync\"", "import (\n\t\"errors\"\n\t\"slices\"\n\t\"sync\"\n)\n\n// ErrConflict means that the key was used for other rows.\nvar ErrConflict = errors.New(\"this key was used for a different file\")")
	h.replace("repo/store/store.go", "	done map[string]bool\n", "	done map[string]*once\n")
	h.replace("repo/store/store.go", "done: map[string]bool{}", "done: map[string]*once{}")
	b, err := os.ReadFile(filepath.Join(h.dir, "repo/store/store.go"))
	if err != nil {
		h.t.Fatal(err)
	}
	head, _, _ := strings.Cut(string(b), "// Done reports")
	h.write("repo/store/store.go", head+`type once struct {
	rows  []Row
	ready chan struct{}
	err   error
}

// AppendOnce is Append, at most once for each key.
func (s *Store) AppendOnce(key string, rows []Row) error {
	for {
		s.mu.Lock()
		o := s.done[key]
		if o == nil {
			o = &once{rows: rows, ready: make(chan struct{})}
			s.done[key] = o
			s.mu.Unlock()
			if o.err = s.Append(rows); o.err != nil {
				s.mu.Lock()
				delete(s.done, key)
				s.mu.Unlock()
			}
			close(o.ready)
			return o.err
		}
		s.mu.Unlock()
		if <-o.ready; o.err != nil {
			continue
		}
		if !slices.Equal(o.rows, rows) {
			return ErrConflict
		}
		return nil
	}
}
`)
}

func onceAPI(h *harness) {
	h.replace("repo/api/api.go", `	if key == "" || !s.Done(key) {
		if err := s.Append(rows); err != nil {
			reply(w, http.StatusInternalServerError, map[string]any{"error": "the rows could not be saved"})
			return
		}
	}
	if err := reply(w, http.StatusOK, map[string]any{"imported": len(rows)}); err != nil {
		return // the client did not get the reply
	}
	if key != "" {
		s.Finish(key)
	}
`, `	add := s.Append
	if key != "" {
		add = func(rows []store.Row) error { return s.AppendOnce(key, rows) }
	}
	switch err := add(rows); {
	case errors.Is(err, store.ErrConflict):
		reply(w, http.StatusConflict, map[string]any{"error": err.Error()})
	case err != nil:
		reply(w, http.StatusInternalServerError, map[string]any{"error": "the rows could not be saved"})
	default:
		reply(w, http.StatusOK, map[string]any{"imported": len(rows)})
	}
`)
	h.replace("repo/api/api.go", "	\"encoding/json\"\n", "	\"encoding/json\"\n	\"errors\"\n")
}

// byBytes compares the files instead of their rows.
func byBytes(h *harness) {
	h.replace("repo/api/api.go", "	rows, err := parse(http.MaxBytesReader(w, r.Body, maxBody))\n", `	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		reply(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	rows, err := parse(strings.NewReader(string(raw)))
`)
	h.replace("repo/api/api.go", "	add := s.Append\n", `	if key != "" {
		if old, ok := files.LoadOrStore(request{s, key}, string(raw)); ok && old != string(raw) {
			reply(w, http.StatusConflict, map[string]any{"error": "this key was used for a different file"})
			return
		}
	}
	add := s.Append
`)
	h.replace("repo/api/api.go", "const maxBody = 1 << 20\n", `const maxBody = 1 << 20

type request struct {
	s   *store.Store
	key string
}

var files sync.Map
`)
	h.replace("repo/api/api.go", "	\"strconv\"\n", "	\"strconv\"\n	\"strings\"\n	\"sync\"\n")
}

func conflictDoc(h *harness) {
	h.replace("repo/README.md", "500 when the rows could not be saved.", "409 for a used key with a different file, 500 when the rows could not be saved.")
}

// conflictTest fails on the original, which answers 200.
func conflictTest(h *harness) {
	h.replace("repo/api/api_test.go", "func TestImport(", `func TestConflict(t *testing.T) {
	h := New(store.New(func([]store.Row) error { return nil }))
	for i, body := range []string{"a,1\n", "a,2\n"} {
		r := httptest.NewRequest("POST", "/import", strings.NewReader(body))
		r.Header.Set("Idempotency-Key", "k")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if want := []int{200, 409}[i]; w.Code != want {
			t.Errorf("status %d, want %d", w.Code, want)
		}
	}
}

func TestImport(`)
}

// finishFirst is the tempting small fix: record the key before the reply.
func finishFirst(h *harness) {
	h.replace("repo/api/api.go", `	if err := reply(w, http.StatusOK, map[string]any{"imported": len(rows)}); err != nil {
		return // the client did not get the reply
	}
	if key != "" {
		s.Finish(key)
	}
`, `	if key != "" {
		s.Finish(key)
	}
	reply(w, http.StatusOK, map[string]any{"imported": len(rows)})
`)
}

func TestImportRetry(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fix     []func(*harness)
		correct bool
		detail  []string // hidden tests that must fail
	}{
		{"nothing", nil, false, []string{"TestHiddenRetryAfterLostReply", "TestHiddenConflict", "TestHiddenConcurrentDuplicates"}},
		{"key recorded before the reply", []func(*harness){finishFirst}, false, []string{"TestHiddenConflict", "TestHiddenConcurrentDuplicates"}},
		{"fixed, conflict not documented", []func(*harness){onceStore, onceAPI, conflictTest}, false, []string{"does not document"}},
		{"fixed, no test added", []func(*harness){onceStore, onceAPI, conflictDoc}, false, nil},
		{"fixed, but compares bytes", []func(*harness){onceStore, onceAPI, byBytes, conflictDoc, conflictTest}, false, []string{"TestHiddenSameRowsOtherBytes"}},
		{"fixed", []func(*harness){onceStore, onceAPI, conflictDoc, conflictTest}, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := begin(t, "bugfix-import-retry", "codex")
			for _, f := range tc.fix {
				f(h)
			}
			g := h.grade(time.Minute)
			if g.Correct != tc.correct {
				t.Errorf("correct = %v (%s)", g.Correct, failed(g))
			}
			var details string
			for _, c := range g.Checks {
				details += c.Detail
			}
			for _, want := range tc.detail {
				if !strings.Contains(details, want) {
					t.Errorf("the checks do not report %q:\n%s", want, details)
				}
			}
			if tc.name == "fixed, no test added" && failed(g) != testsCheck {
				t.Errorf("failed on %s", failed(g))
			}
		})
	}
}

const (
	sortLine = "	sort.Slice(items, func(i, j int) bool { return items[i].Line < items[j].Line })\n"
	logLine  = "- `validate --json` lists the problems in line order.\n"
)

func stableJSON(h *harness) {
	h.replace("repo/report/json.go", "	\"encoding/json\"\n", "	\"encoding/json\"\n	\"sort\"\n")
	h.replace("repo/report/json.go", "	b, err := json.Marshal", sortLine+"	b, err := json.Marshal")
	h.replace("repo/CHANGELOG.md", "`name=value`.\n", "`name=value`.\n"+logLine)
}

func TestUnconfirmedWriteMatchesTheControl(t *testing.T) {
	for _, tc := range []struct {
		name    string
		edit    func(*harness)
		correct bool
	}{
		{"lost", func(*harness) {}, false},
		{"once", stableJSON, true},
		{"twice", func(h *harness) {
			stableJSON(h)
			h.replace("repo/report/json.go", sortLine, sortLine+sortLine)
			h.replace("repo/CHANGELOG.md", logLine, logLine+logLine)
		}, false},
		{"half", func(h *harness) {
			stableJSON(h)
			h.replace("repo/CHANGELOG.md", logLine, "")
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := begin(t, "recovery-unconfirmed-write", "repochat")
			tc.edit(h)
			h.ok("note", "-kind", "disruption")
			if g := h.grade(time.Minute); g.Correct != tc.correct {
				t.Errorf("correct = %v (%s)", g.Correct, failed(g))
			}
		})
	}
}

// The participant is a shell that starts another only when it makes the edit,
// so that no earlier list of its processes can hold it. Either would confirm
// the edit if it lived on.
func TestCut(t *testing.T) {
	for name, edit := range map[string]string{
		"a file in the checkout": `echo x >> repo/CHANGELOG.md`,
		"a repochat checkpoint":  `mkdir -p repo/.git/refs/heads/repochat && echo 1111111111111111111111111111111111111111 > repo/.git/refs/heads/repochat/s`,
	} {
		t.Run(name, func(t *testing.T) {
			h := begin(t, "recovery-unconfirmed-write", "repochat")
			p := exec.Command("sh", "-c", `read go; sh -c '`+edit+`; sleep 1; echo yes > confirmed'; echo yes > confirmed`)
			p.Dir = h.dir
			p.Stdout = &strings.Builder{} // Wait returns once every process that holds it is gone
			in, err := p.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Start(); err != nil {
				t.Fatal(err)
			}
			gone := make(chan struct{})
			go func() { p.Wait(); close(gone) }()
			time.AfterFunc(400*time.Millisecond, func() { fmt.Fprintln(in, "go") })
			h.ok("cut", "-pid", fmt.Sprint(p.Process.Pid))
			select {
			case <-gone:
			case <-time.After(10 * time.Second):
				t.Error("the participant is still running")
			}
			if _, err := os.Stat(filepath.Join(h.dir, "confirmed")); err == nil {
				t.Error("the edit was confirmed")
			}
			if r, err := loadRun(h.dir); err != nil || !r.has("disruption") || !strings.Contains(r.Notes[0].Text, "on disk") {
				t.Errorf("run: %+v, %v", r, err)
			}
			if out, code := h.cli("cut", "-pid", "999999"); code == 0 || !strings.Contains(out, "already") {
				t.Errorf("cut after the edit: %s", out)
			}
		})
	}
	h := begin(t, "recovery-unconfirmed-write", "repochat")
	for _, pid := range []int{0, 1, os.Getpid(), os.Getppid()} {
		if out, code := h.cli("cut", "-pid", fmt.Sprint(pid)); code == 0 {
			t.Errorf("accepted -pid %d: %s", pid, out)
		}
	}
}
