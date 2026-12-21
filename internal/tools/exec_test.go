package tools

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nalyk/repochat/internal/jobs"
	"github.com/nalyk/repochat/internal/mcp"
	"github.com/nalyk/repochat/internal/repo"
)

const execTasks = `[task.version]
argv = ["go", "version"]

[task.list]
argv = ["go", "list", "-json", "fmt", "net/http", "os", "strings"]

[task.test]
argv   = ["go", "test", "{packages}"]
pinned = ["*_test.go", "/go.mod"]
merge  = "required"

[task.again]
argv   = ["go", "test", "-run=Limit", "./..."]
pinned = ["*_test.go", "/go.mod"]
merge  = "required"

[task.test.args.packages]
type    = "go-packages"
default = "./..."
`

// execFixture is a writeFixture whose tools can run tasks.
func execFixture(t *testing.T) (*writeFixture, *jobs.Supervisor) {
	t.Helper()
	f := newWriteFixture(t, repo.Options{MaxOutputBytes: 16 << 10}, map[string]string{
		jobs.TasksFile: execTasks, "go.mod": "module example.test/m\n\ngo 1.25\n",
		"m.go":      "package m\n\nfunc Limit() int { return 3 }\n",
		"m_test.go": "package m\n\nimport \"testing\"\n\nfunc TestLimit(t *testing.T) {\n\tif Limit() != 3 {\n\t\tt.Fatal(\"wrong limit\")\n\t}\n}\n",
	})
	store, err := jobs.Open(filepath.Dir(f.state))
	if err != nil {
		t.Fatal(err)
	}
	v := jobs.NewSupervisor(&jobs.Runner{Store: store, Sessions: f.s}, nil)
	t.Cleanup(v.Close)
	f.tools = map[string]mcp.Tool{}
	for _, tool := range NewWrite(f.owner, f.s, WithJobs(v)) {
		f.tools[tool.Name] = tool
	}
	return f, v
}

// needExecution skips the test where isolation does not work: on a developer's
// machine, on another system, and in the CI containers with an old git, which
// say so with REPOCHAT_NO_SANDBOX. Anywhere else in CI it fails.
func needExecution(t *testing.T, v *jobs.Supervisor) {
	t.Helper()
	err := v.Check(t.Context(), "go")
	if err == nil {
		return
	}
	if runtime.GOOS != "linux" || os.Getenv("REPOCHAT_NO_SANDBOX") != "" || os.Getenv("REPOCHAT_REQUIRE_SANDBOX") == "" && os.Getenv("CI") == "" {
		t.Skipf("NOT TESTED, isolated execution does not work here: %v", err)
	}
	t.Fatal(err)
}

func TestExecToolsNeedTheOption(t *testing.T) {
	f, _ := execFixture(t)
	if plain := len(NewWrite(f.owner, f.s)); plain != 22 || len(f.tools) != 26 {
		t.Errorf("%d tools without, %d with", plain, len(f.tools))
	}
	for name, write := range map[string]bool{"list_tasks": false, "run_task": true, "job_status": false, "cancel_job": true} {
		if f.tools[name].Write != write {
			t.Errorf("%s: write %v", name, f.tools[name].Write)
		}
	}
	for name := range f.tools {
		if strings.Contains(name, "approve") || strings.Contains(name, "accept") {
			t.Errorf("a tool can approve: %s", name)
		}
	}
}

func TestExecTools(t *testing.T) {
	f, v := execFixture(t)
	needExecution(t, v)
	if _, _, err := f.call(t, "start_session", nil); err != nil {
		t.Fatal(err)
	}
	info, err := f.s.Current(bg)
	if err != nil {
		t.Fatal(err)
	}
	id := info.SessionID
	text, _, err := f.call(t, "list_tasks", map[string]any{"session_id": id})
	if err != nil || !strings.Contains(text, "repochat tasks accept") {
		t.Fatalf("%s, %v", text, err)
	}
	run := func(op, task string, more map[string]any) map[string]any {
		a := map[string]any{"session_id": id, "checkpoint": f.head(t), "task": task, "operation_id": op}
		for k, x := range more {
			a[k] = x
		}
		return a
	}
	if _, _, err := f.call(t, "run_task", run("op-00001", "version", nil)); err == nil || !strings.Contains(err.Error(), "repochat tasks accept") {
		t.Fatalf("an unaccepted file: %v", err)
	}
	if err := v.Store.Accept(f.s.Owner(), []byte(execTasks)); err != nil {
		t.Fatal(err)
	}
	text, m, err := f.call(t, "list_tasks", map[string]any{"session_id": id})
	if err != nil || m["tasks"] != 4.0 || m["runnable"] != 4.0 || !strings.Contains(text, "finish_session requires") {
		t.Fatalf("%s, %v", text, err)
	}
	for why, a := range map[string]map[string]any{
		"operation_id needs":    run("x", "version", nil),
		"lists of strings":      run("op-00002", "test", map[string]any{"args": map[string]any{"packages": "./..."}}),
		"give packages":         run("op-00002", "test", map[string]any{"args": map[string]any{"packages": []any{"-exec=sh"}}}),
		"full commit ID":        run("op-00002", "version", map[string]any{"checkpoint": f.head(t)[:12]}),
		"no task \"deploy\"":    run("op-00002", "deploy", nil),
		"another session is op": run("op-00002", "version", map[string]any{"session_id": strings.Repeat("0", 32)}),
	} {
		if _, _, err := f.call(t, "run_task", a); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("want %q: %v", why, err)
		}
	}

	// approve answers the next job that waits, as the owner does elsewhere.
	approve := func(yes bool) {
		go func() {
			for {
				list, _ := v.Store.Of(id)
				for _, j := range list {
					if j.State == jobs.Waiting {
						if err := v.Store.Answer(j.Session, j.ID, j.Digest, yes); err != nil {
							t.Error(err)
						}
						return
					}
				}
				select {
				case <-t.Context().Done():
					return
				case <-time.After(20 * time.Millisecond):
				}
			}
		}()
	}
	// do calls run_task and, on a busy machine, waits on for the end.
	do := func(a map[string]any) (string, map[string]any, error) {
		text, m, err := f.call(t, "run_task", a)
		for err == nil && slices.Contains([]any{"waiting", "approved", "spent", "running"}, m["state"]) && t.Context().Err() == nil {
			text, m, err = f.call(t, "job_status", map[string]any{"session_id": id, "job_id": m["job_id"], "wait_seconds": 30})
		}
		return text, m, err
	}
	approve(true)
	a := run("op-00003", "list", nil)
	text, m, err = do(a)
	if err != nil || m["state"] != "completed" || !strings.Contains(text, "command completed, exit 0") || m["cursor"] == nil {
		t.Fatalf("%v\n%s", err, text)
	}
	_, again, err := f.call(t, "run_task", a)
	if err != nil || again["job_id"] != m["job_id"] {
		t.Errorf("the same call again: %v, %v", again, err)
	}
	// The pages put together are the output.
	page := func(s string) string {
		_, s, _ = strings.Cut(s, "untrusted text from the program:\n")
		s, _, _ = strings.Cut(s, "@meta ")
		s, _, _ = strings.Cut(s, "[more output")
		return s
	}
	all := page(text)
	for m["cursor"] != nil {
		if text, m, err = f.call(t, "job_status", map[string]any{"session_id": id, "job_id": m["job_id"], "cursor": m["cursor"]}); err != nil {
			t.Fatal(err)
		}
		all += page(text)
	}
	raw, err := v.Store.Output(id, m["job_id"].(string))
	if err != nil || strings.TrimSpace(all) != strings.TrimSpace(repo.Sanitize(string(raw))) {
		t.Errorf("%d bytes in pages, %d of output, %v", len(all), len(raw), err)
	}
	if _, _, err := f.call(t, "job_status", map[string]any{"session_id": id, "job_id": m["job_id"], "cursor": "out-99999999"}); err == nil {
		t.Error("a cursor past the end was accepted")
	}

	approve(false)
	text, m, err = do(run("op-00004", "version", nil))
	if err != nil || m["state"] != "denied" {
		t.Errorf("%v\n%s", err, text)
	}

	// The merge wants the owner's own test to pass on this very checkpoint.
	if _, _, err := f.call(t, "apply_changes", map[string]any{"changes": []any{
		map[string]any{"op": "create", "path": "more.go", "text": "package m\n"}}}); err != nil {
		t.Fatal(err)
	}
	last := ""
	head := func() string {
		if info, err := f.s.Current(bg); err == nil {
			last = info.Head
		}
		return last
	}
	finish := func() (string, error) {
		text, _, err := f.call(t, "finish_session", map[string]any{"expected_checkpoint": head(), "operation_id": "fin-" + head()[:8]})
		return text, err
	}
	if _, err := finish(); err == nil || !strings.Contains(err.Error(), "requires the pinned checks") {
		t.Fatalf("finish without the required check: %v", err)
	}
	approve(true)
	if text, m, err = do(run("op-00005", "test", nil)); err != nil || m["state"] != "completed" {
		t.Fatalf("%v\n%s", err, text)
	}
	if _, err := finish(); err == nil {
		t.Fatal("a run of the session's own tests was enough")
	}
	approve(true)
	if text, m, err = do(run("op-00006", "test", map[string]any{"pinned": true})); err != nil || m["state"] != "completed" {
		t.Fatalf("%v\n%s", err, text)
	}
	qualifying := []string{m["job_id"].(string)}
	if _, err := finish(); err == nil || !strings.Contains(err.Error(), `the task "again"`) || strings.Contains(err.Error(), `the task "test"`) {
		t.Fatalf("finish with one of two required checks: %v", err)
	}
	approve(true)
	if text, m, err = do(run("op-00007", "again", map[string]any{"pinned": true})); err != nil || m["state"] != "completed" {
		t.Fatalf("%v\n%s", err, text)
	}
	qualifying = append(qualifying, m["job_id"].(string))
	// The same call again tells the same, with the session gone.
	for range 2 {
		text, err = finish()
		for i, name := range []string{"test", "again"} {
			if !strings.Contains(text, "Required check "+name+", satisfied on this checkpoint by:\n  Job "+qualifying[i]+",") {
				t.Errorf("no receipt of %s for %s in\n%s", qualifying[i], name, text)
			}
		}
		if err != nil || !strings.Contains(text, "pinned checks passed") || !strings.Contains(text, "command completed, exit 0") {
			t.Errorf("%v\n%s", err, text)
		}
	}
}

// A job is attended even when its caller has gone: the owner is told, and an
// approval is followed by a start.
func TestRunTaskAttendsWithoutItsCaller(t *testing.T) {
	f, v := execFixture(t)
	needExecution(t, v)
	if _, _, err := f.call(t, "start_session", nil); err != nil {
		t.Fatal(err)
	}
	if err := v.Store.Accept(f.s.Owner(), []byte(execTasks)); err != nil {
		t.Fatal(err)
	}
	info, err := f.s.Current(bg)
	if err != nil {
		t.Fatal(err)
	}
	told := make(chan *jobs.Job, 4)
	v.Report = func(j *jobs.Job) { told <- j }
	c := &catalog{owner: f.owner, s: f.s, jobs: v}
	if _, err := c.startTask(t.Context(), jobs.Ask{Session: info.SessionID, Checkpoint: info.Head, Operation: "op-00001", Task: "version"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []jobs.State{jobs.Waiting, jobs.Completed} {
		select {
		case j := <-told:
			if j.State != want {
				t.Fatalf("%s, want %s", j.State, want)
			}
			if want == jobs.Waiting {
				if err := v.Store.Answer(j.Session, j.ID, j.Digest, true); err != nil {
					t.Fatal(err)
				}
			}
		case <-time.After(time.Minute):
			t.Fatalf("never told of %s", want)
		}
	}
}

func TestCancelTool(t *testing.T) {
	f, v := execFixture(t)
	needExecution(t, v)
	if _, _, err := f.call(t, "start_session", nil); err != nil {
		t.Fatal(err)
	}
	if err := v.Store.Accept(f.s.Owner(), []byte(execTasks)); err != nil {
		t.Fatal(err)
	}
	info, _ := f.s.Current(bg)
	j, err := v.Request(t.Context(), jobs.Ask{Session: info.SessionID, Checkpoint: info.Head, Operation: "op-00001", Task: "version"})
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"session_id": info.SessionID, "job_id": j.ID}
	if text, m, err := f.call(t, "job_status", args); err != nil || m["state"] != "waiting" || !strings.Contains(text, "repochat approve "+j.Code()) {
		t.Errorf("%v\n%s", err, text)
	}
	if text, m, err := f.call(t, "cancel_job", args); err != nil || m["state"] != "denied" || !strings.Contains(text, "it was cancelled") {
		t.Errorf("%v\n%s", err, text)
	}
}
