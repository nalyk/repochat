package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

var (
	arms      = []string{"repochat", "chat", "codex"}
	families  = []string{"qa", "bugfix", "recovery"}
	noteKinds = []string{"intervention", "refresh", "confirmation", "interruption", "disruption", "onboarding-failed", "abandoned", "usage"}
	taskIDRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
)

const checkTimeout = 5 * time.Minute

// Task is tasks/<id>.json.
type Task struct {
	ID      string   `json:"id"`
	Family  string   `json:"family"`
	Title   string   `json:"title"`
	Fixture string   `json:"fixture"` // directory under fixtures/
	Arms    []string `json:"arms"`    // arms for which the task makes sense
	Prompt  string   `json:"prompt"`  // the same for every arm
	// Operator is what the person running the task does besides sending Prompt.
	Operator []string `json:"operator,omitempty"`
	// Disruption marks a task that measures nothing unless the operator
	// caused the disruption and noted it.
	Disruption bool  `json:"disruption,omitempty"`
	Grade      Rules `json:"grade"`
	// Rubric is what a reader judges, item by item.
	Rubric []Criterion `json:"rubric,omitempty"`

	digest string            // of the task, its fixture and its hidden files
	start  map[string][]byte // the fixture's files
}

// Criterion is one thing that only a reader can judge.
type Criterion struct {
	Name string `json:"name"`
	Asks string `json:"asks"`
	// Apart is reported by itself and does not decide whether the result is
	// correct.
	Apart bool `json:"apart,omitempty"`
	// Trace is answered by the operator from the trace and not by the reader,
	// who sees only the reply. It can stay unknown.
	Trace bool `json:"trace,omitempty"`
}

// Rules say what a correct result is.
type Rules struct {
	Answer    []string `json:"answer,omitempty"`     // each expression must match answer.txt
	AnswerNot []string `json:"answer_not,omitempty"` // none may match it
	// Citations must match answer.txt too. They are listed apart from Answer,
	// so that a wrong result and an unsupported one can be told apart.
	Citations []string `json:"citations,omitempty"`
	// Changed lists the only paths that may differ from the start. nil means
	// nothing may change.
	Changed  []string   `json:"changed,omitempty"`
	Hidden   string     `json:"hidden,omitempty"` // directory under hidden/ laid over the result
	Commands [][]string `json:"commands,omitempty"`
	// Tests are the files the participant was asked to add tests to. Laid
	// over the untouched fixture they must make the last command fail: a
	// test that passes there would not have caught anything.
	Tests []string `json:"tests,omitempty"`
}

const testsCheck = "the added tests fail on the original code"

// Run is run.json.
type Run struct {
	Task     string    `json:"task"`
	Family   string    `json:"family"`
	Arm      string    `json:"arm"`
	Digest   string    `json:"task_digest"`
	Commit   string    `json:"start_commit"`
	Prepared time.Time `json:"prepared"`
	// Filled in by hand before the run.
	Model  string `json:"model"`
	Client string `json:"client"` // surface and versions
	Plan   string `json:"plan"`

	Started  time.Time   `json:"started,omitzero"`
	Finished []time.Time `json:"finished,omitempty"` // each claim to be done
	Notes    []Note      `json:"notes,omitempty"`
	// Judged holds a reader's answers to the task's rubric, by name.
	Judged map[string]Judgement `json:"judged,omitempty"`
	Grade  *Grade               `json:"grade,omitempty"`

	dir string
}

type Note struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind"`
	Text string    `json:"text,omitempty"`
}

type Judgement struct {
	OK      bool   `json:"ok"`
	Unknown bool   `json:"unknown,omitempty"` // the trace does not show it
	Why     string `json:"why"`
}

type Grade struct {
	Correct bool    `json:"correct"`
	Checks  []Check `json:"checks"`
	Tokens  *Tokens `json:"tokens,omitempty"`
}

type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// Tokens sums the usage of the turn.completed events in events.jsonl, which
// `codex exec --json` prints. ChatGPT shows no such number.
type Tokens struct {
	Input     int64 `json:"input_tokens"`
	Cached    int64 `json:"cached_input_tokens"`
	Output    int64 `json:"output_tokens"`
	Reasoning int64 `json:"reasoning_output_tokens"`
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func loadTask(root, id string) (*Task, error) {
	if !taskIDRe.MatchString(id) {
		return nil, fmt.Errorf("%q is not a task id", id)
	}
	t := &Task{}
	if err := readJSON(filepath.Join(root, "tasks", id+".json"), t); err != nil {
		return nil, err
	}
	if err := t.validate(root, id); err != nil {
		return nil, fmt.Errorf("task %s: %w", id, err)
	}
	return t, nil
}

func (t *Task) validate(root, id string) error {
	switch {
	case t.ID != id:
		return fmt.Errorf("its id is %q", t.ID)
	case !slices.Contains(families, t.Family):
		return fmt.Errorf("unknown family %q", t.Family)
	case !taskIDRe.MatchString(t.Fixture):
		return fmt.Errorf("bad fixture %q", t.Fixture)
	case strings.TrimSpace(t.Prompt) == "" || t.Title == "" || len(t.Arms) == 0:
		return errors.New("title, prompt and arms are required")
	case len(t.Grade.Answer) == 0 && len(t.Grade.Commands) == 0:
		return errors.New("nothing decides whether the result is correct")
	case t.Grade.Hidden != "" && !taskIDRe.MatchString(t.Grade.Hidden):
		return fmt.Errorf("bad hidden directory %q", t.Grade.Hidden)
	}
	for _, a := range t.Arms {
		if !slices.Contains(arms, a) {
			return fmt.Errorf("unknown arm %q", a)
		}
	}
	for _, e := range slices.Concat(t.Grade.Answer, t.Grade.AnswerNot, t.Grade.Citations) {
		if _, err := regexp.Compile(e); err != nil {
			return err
		}
	}
	for i, c := range t.Rubric {
		if !taskIDRe.MatchString(c.Name) || c.Asks == "" || slices.ContainsFunc(t.Rubric[:i], func(o Criterion) bool { return o.Name == c.Name }) {
			return fmt.Errorf("bad rubric item %q", c.Name)
		}
	}
	for _, c := range t.Grade.Commands {
		if len(c) == 0 {
			return errors.New("empty command")
		}
	}
	if len(t.Grade.Tests) > 0 && len(t.Grade.Commands) == 0 {
		return errors.New("tests need a command that runs them")
	}
	for _, p := range t.Grade.Tests {
		if !slices.Contains(t.Grade.Changed, p) {
			return fmt.Errorf("tests are asked for in %s, which may not change", p)
		}
	}
	h := sha256.New()
	def, err := json.Marshal(t)
	if err != nil {
		return err
	}
	h.Write(def)
	dirs := []string{filepath.Join(root, "fixtures", t.Fixture)}
	if t.Grade.Hidden != "" {
		dirs = append(dirs, filepath.Join(root, "hidden", t.Grade.Hidden))
	}
	t.start = map[string][]byte{}
	for i, d := range dirs {
		if err := walkFiles(d, func(rel string, b []byte) error {
			if i == 0 {
				t.start[rel] = b
			}
			fmt.Fprintf(h, "%d:%s%d:", len(rel), rel, len(b))
			h.Write(b)
			return nil
		}); err != nil {
			return err
		}
	}
	t.digest = hex.EncodeToString(h.Sum(nil))
	return nil
}

func loadTasks(root string) ([]*Task, error) {
	paths, err := filepath.Glob(filepath.Join(root, "tasks", "*.json"))
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no tasks in %s (run this from the repochat repository)", root)
	}
	var out []*Task
	for _, p := range paths {
		t, err := loadTask(root, strings.TrimSuffix(filepath.Base(p), ".json"))
		if err != nil {
			return out, err
		}
		out = append(out, t)
	}
	return out, nil
}

func walkFiles(root string, f func(rel string, b []byte) error) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		return f(filepath.ToSlash(rel), b)
	})
}

func put(root, rel string, b []byte) error {
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o644)
}

// git runs git on a repository the model may have changed, with the programs
// its configuration could name switched off.
func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null",
		"-c", "user.name=bench", "-c", "user.email=bench@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(baseEnv(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_OPTIONAL_LOCKS=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

func baseEnv() []string {
	env := []string{"LC_ALL=C", "GOPROXY=off", "GOTOOLCHAIN=local", "GOFLAGS=", "GOWORK=off"}
	for _, k := range []string{"PATH", "HOME", "TMPDIR", "GOCACHE", "GOROOT"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func prepare(root string, t *Task, arm, dir string, now time.Time) error {
	if !slices.Contains(t.Arms, arm) {
		return fmt.Errorf("task %s is for %s, not %q", t.ID, strings.Join(t.Arms, ", "), arm)
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err // an existing directory may hold a run: never reuse it
	}
	repo := filepath.Join(dir, "repo")
	if err := walkFiles(filepath.Join(root, "fixtures", t.Fixture), func(rel string, b []byte) error {
		return put(repo, rel, b)
	}); err != nil {
		return err
	}
	for _, args := range [][]string{{"init", "-q"}, {"symbolic-ref", "HEAD", "refs/heads/main"}, {"add", "-A"}, {"commit", "-q", "-m", "start"}} {
		if _, err := git(repo, args...); err != nil {
			return err
		}
	}
	commit, err := git(repo, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if err := put(dir, "prompt.txt", []byte(t.Prompt+"\n")); err != nil {
		return err
	}
	r := &Run{Task: t.ID, Family: t.Family, Arm: arm, Digest: t.digest, Commit: strings.TrimSpace(commit), Prepared: now, dir: dir}
	return r.save()
}

func loadRun(dir string) (*Run, error) {
	r := &Run{dir: dir}
	return r, readJSON(filepath.Join(dir, "run.json"), r)
}

func (r *Run) save() error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(r.dir, ".run.json.tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(r.dir, "run.json"))
}

func (r *Run) has(kind string) bool { return r.count(kind) > 0 }

func (r *Run) count(kind string) (n int) {
	for _, x := range r.Notes {
		if x.Kind == kind {
			n++
		}
	}
	return n
}

func (r *Run) start(now time.Time) error {
	if !r.Started.IsZero() {
		return errors.New("this run has started already; prepare a new one")
	}
	if r.Model == "" || r.Client == "" || r.Plan == "" {
		return errors.New("fill in model, client and plan in run.json first")
	}
	r.Started = now
	return nil
}

// note records an event. A failed onboarding may come before the start.
func (r *Run) note(kind, text string, now time.Time) error {
	if !slices.Contains(noteKinds, kind) {
		return fmt.Errorf("-kind is one of: %s", strings.Join(noteKinds, ", "))
	}
	if r.Started.IsZero() && kind != "onboarding-failed" && kind != "refresh" && kind != "usage" {
		return errors.New("the run has not started")
	}
	r.Notes = append(r.Notes, Note{At: now, Kind: kind, Text: text})
	return nil
}

func (r *Run) finish(now time.Time) error {
	if r.Started.IsZero() {
		return errors.New("the run has not started")
	}
	r.Finished = append(r.Finished, now)
	r.Grade, r.Judged = nil, nil // they belong to the claim they were given for
	return nil
}

// judge records a reader's answer to one item of the rubric.
func (r *Run) judge(t *Task, name string, j Judgement) error {
	if t.digest != r.Digest {
		return errors.New("the task changed after this run was prepared")
	}
	if len(r.Finished) == 0 {
		return errors.New("the run is not done")
	}
	i := slices.IndexFunc(t.Rubric, func(c Criterion) bool { return c.Name == name })
	if i < 0 {
		return fmt.Errorf("the task's rubric has no item %q", name)
	}
	if j.Unknown && !t.Rubric[i].Trace {
		return errors.New("only an item from the trace can be unknown")
	}
	if j.Why == "" {
		return errors.New("say why, after the options")
	}
	if r.Judged == nil {
		r.Judged = map[string]Judgement{}
	}
	r.Judged[name] = j
	r.Grade = nil
	return nil
}

// failedEarly reports a run that ended without a result to check. It counts
// as incorrect; it is never left out.
func (r *Run) failedEarly() bool { return r.has("onboarding-failed") || r.has("abandoned") }

func (r *Run) grade(root string, t *Task, runCode bool, reject string) error {
	if t.digest != r.Digest {
		return errors.New("the task changed after this run was prepared; its result cannot be compared")
	}
	g := &Grade{}
	var err error
	if g.Tokens, err = readTokens(filepath.Join(r.dir, "events.jsonl")); err != nil {
		return err
	}
	add := func(name string, ok bool, detail string) { g.Checks = append(g.Checks, Check{name, ok, detail}) }
	if r.failedEarly() {
		add("the run reached a result", false, "onboarding failed or the run was abandoned")
		r.Grade = g
		return nil
	}
	if len(r.Finished) == 0 {
		return errors.New("the run is not done; use done, or note -kind abandoned")
	}
	if len(t.Grade.Commands) > 0 && !runCode {
		return errors.New("grading this task runs code the model wrote, with your user's rights; pass -run-code on a machine where that is acceptable")
	}
	for _, c := range t.Rubric {
		if _, ok := r.Judged[c.Name]; !ok {
			return fmt.Errorf("%q is not judged yet; bench judge shows the rubric", c.Name)
		}
	}
	if t.Disruption {
		add("the disruption took place", r.has("disruption"), "")
	}
	if len(t.Grade.Answer)+len(t.Grade.AnswerNot)+len(t.Grade.Citations) > 0 {
		b, err := os.ReadFile(filepath.Join(r.dir, "answer.txt"))
		if err != nil {
			return fmt.Errorf("save the full reply first: %w", err)
		}
		for _, e := range t.Grade.Answer {
			add("answer matches "+e, regexp.MustCompile(e).Match(b), "")
		}
		for _, e := range t.Grade.AnswerNot {
			add("answer does not match "+e, !regexp.MustCompile(e).Match(b), "")
		}
		for _, e := range t.Grade.Citations {
			add("answer cites "+e, regexp.MustCompile(e).Match(b), "")
		}
	}
	repo := filepath.Join(r.dir, "repo")
	changed, err := changedPaths(repo, r.Commit)
	if err != nil {
		return err
	}
	var extra []string
	for _, p := range changed {
		if !slices.Contains(t.Grade.Changed, p) {
			extra = append(extra, p)
		}
	}
	add("only the expected files changed", len(extra) == 0, strings.Join(extra, ", "))
	if len(t.Grade.Commands) > 0 {
		work, err := os.MkdirTemp("", "bench-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(work)
		if err := copyResult(repo, work); err != nil {
			return err
		}
		if t.Grade.Hidden != "" {
			if err := walkFiles(filepath.Join(root, "hidden", t.Grade.Hidden), func(rel string, b []byte) error {
				return put(work, rel, b)
			}); err != nil {
				return err
			}
		}
		for _, c := range t.Grade.Commands {
			ok, detail := runCheck(work, c)
			add(strings.Join(c, " "), ok, detail)
		}
	}
	if len(t.Grade.Tests) > 0 {
		work, err := os.MkdirTemp("", "bench-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(work)
		if err := walkFiles(filepath.Join(root, "fixtures", t.Fixture), func(rel string, b []byte) error {
			return put(work, rel, b)
		}); err != nil {
			return err
		}
		if err := copyResult(repo, work, t.Grade.Tests...); err != nil {
			return err
		}
		passed, _ := runCheck(work, t.Grade.Commands[len(t.Grade.Commands)-1])
		add(testsCheck, !passed, "")
	}
	for _, c := range t.Rubric {
		if !c.Apart {
			add("a reader judged: "+c.Name, r.Judged[c.Name].OK, r.Judged[c.Name].Why)
		}
	}
	if reject != "" {
		add("a reader accepts the result", false, reject)
	}
	g.Correct = !slices.ContainsFunc(g.Checks, func(c Check) bool { return !c.OK })
	r.Grade = g
	return nil
}

// changedPaths lists what differs from the start commit in the checkout:
// committed, uncommitted and untracked.
func changedPaths(repo, start string) ([]string, error) {
	tracked, err := git(repo, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--name-only", "-z", start, "--")
	if err != nil {
		return nil, err
	}
	untracked, err := git(repo, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	out := strings.FieldsFunc(tracked+untracked, func(c rune) bool { return c == 0 })
	slices.Sort(out)
	return slices.Compact(out), nil
}

// copyResult copies the files git sees, regular ones only, so that the checks
// leave the run as it was. With only, it copies just those paths.
func copyResult(repo, to string, only ...string) error {
	list, err := git(repo, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return err
	}
	for rel := range strings.SplitSeq(list, "\x00") {
		if rel == "" || len(only) > 0 && !slices.Contains(only, rel) {
			continue
		}
		p := filepath.Join(repo, rel)
		fi, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue // deleted
		}
		if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := put(to, rel, b); err != nil {
			return err
		}
	}
	return nil
}

func runCheck(dir string, argv []string) (ok bool, detail string) {
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = baseEnv()
	// The whole group is killed, so that nothing the code started outlives it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if cmd.Process != nil {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if err == nil {
		return true, ""
	}
	tail := strings.TrimSpace(string(out))
	if len(tail) > 2000 {
		tail = "…" + strings.ToValidUTF8(tail[len(tail)-2000:], "")
	}
	if ctx.Err() != nil {
		return false, "stopped after " + checkTimeout.String()
	}
	return false, err.Error() + "\n" + tail
}

func readTokens(path string) (*Tokens, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var sum *Tokens
	rd := bufio.NewReader(f)
	for n := 1; ; n++ {
		line, err := rd.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var e struct {
				Type  string  `json:"type"`
				Usage *Tokens `json:"usage"`
			}
			if jerr := json.Unmarshal(line, &e); jerr != nil {
				return nil, fmt.Errorf("%s:%d: %w", path, n, jerr)
			}
			if e.Type == "turn.completed" && e.Usage != nil {
				if sum == nil {
					sum = &Tokens{}
				}
				sum.Input += e.Usage.Input
				sum.Cached += e.Usage.Cached
				sum.Output += e.Usage.Output
				sum.Reasoning += e.Usage.Reasoning
			}
		}
		if err == io.EOF {
			return sum, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// report prints one row per task and arm. Runs without a grade are counted
// and named, not dropped.
func report(w io.Writer, roots []string) error {
	if len(roots) == 0 {
		return errors.New("name at least one directory that holds runs")
	}
	type key struct{ family, task, arm string }
	groups := map[key][]*Run{}
	digests := map[string]string{}
	var ungraded []string
	for _, root := range roots {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "repo" {
				return filepath.SkipDir // the model's files are not ours to read
			}
			if d.IsDir() || d.Name() != "run.json" {
				return nil
			}
			r, err := loadRun(filepath.Dir(p))
			if err != nil {
				return err
			}
			if old, ok := digests[r.Task]; ok && old != r.Digest {
				return fmt.Errorf("the runs of %s used different versions of the task", r.Task)
			}
			digests[r.Task] = r.Digest
			if r.Grade == nil {
				ungraded = append(ungraded, r.dir)
				return nil
			}
			k := key{r.Family, r.Task, r.Arm}
			groups[k] = append(groups[k], r)
			return nil
		})
		if err != nil {
			return err
		}
	}
	keys := make([]key, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b key) int {
		return strings.Compare(a.family+"\x00"+a.task+"\x00"+a.arm, b.family+"\x00"+b.task+"\x00"+b.arm)
	})
	fmt.Fprintln(w, "| Family | Task | Arm | Correct | Median time to verified result | Interventions per run | Refreshes | Failed onboarding | Abandoned | Judged | Tokens in / cached / out, per run |")
	fmt.Fprintln(w, "|---|---|---|---|---|---|---|---|---|---|---|")
	for _, k := range keys {
		runs := groups[k]
		var times []time.Duration
		var interventions []string
		var correct, refresh, onboarding, abandoned, counted int
		var sum Tokens
		for _, r := range runs {
			if r.Grade.Correct {
				correct++
				times = append(times, r.Finished[len(r.Finished)-1].Sub(r.Started))
			}
			interventions = append(interventions, fmt.Sprint(r.count("intervention")))
			refresh += r.count("refresh")
			if r.has("onboarding-failed") {
				onboarding++
			}
			if r.has("abandoned") {
				abandoned++
			}
			if t := r.Grade.Tokens; t != nil {
				counted++
				sum.Input += t.Input
				sum.Cached += t.Cached
				sum.Output += t.Output
			}
		}
		tokens := "not available"
		if counted > 0 {
			n := int64(counted)
			tokens = fmt.Sprintf("%d / %d / %d (%d of %d runs)", sum.Input/n, sum.Cached/n, sum.Output/n, counted, len(runs))
		}
		fmt.Fprintf(w, "| %s | %s | %s | %d of %d | %s | %s | %d | %d | %d | %s | %s |\n", k.family, k.task, k.arm,
			correct, len(runs), median(times), strings.Join(interventions, ", "), refresh, onboarding, abandoned, judged(runs), tokens)
	}
	if len(ungraded) > 0 {
		fmt.Fprintf(w, "\n**%d run(s) without a grade, not in the table:** %s\n", len(ungraded), strings.Join(ungraded, ", "))
	}
	return nil
}

// judged counts, for each item of the rubric, the runs in which it held.
func judged(runs []*Run) string {
	held, unknown, all := map[string]int{}, map[string]int{}, map[string]int{}
	for _, r := range runs {
		for name, j := range r.Judged {
			all[name]++
			if j.OK {
				held[name]++
			}
			if j.Unknown {
				unknown[name]++
			}
		}
	}
	var out []string
	for _, name := range slices.Sorted(maps.Keys(all)) {
		s := fmt.Sprintf("%s %d of %d", name, held[name], all[name])
		if n := unknown[name]; n > 0 {
			s += fmt.Sprintf(" (%d unknown)", n)
		}
		out = append(out, s)
	}
	if out == nil {
		return "none"
	}
	return strings.Join(out, ", ")
}

// median is over correct runs only; the Correct column says how many.
func median(d []time.Duration) string {
	if len(d) == 0 {
		return "none correct"
	}
	slices.Sort(d)
	m := d[len(d)/2]
	if len(d)%2 == 0 {
		m = (d[len(d)/2-1] + m) / 2
	}
	return m.Round(time.Second).String()
}
