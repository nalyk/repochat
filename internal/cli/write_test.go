package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nalyk/repochat/internal/mcp"
	"github.com/nalyk/repochat/internal/repo"
	"github.com/nalyk/repochat/internal/tools"
)

// driveFromFiles is the stand-in tunnel-client's "drive" mode: it sends the
// request in <dir>/<n>.req to the MCP server, n = 1, 2, …, as each appears,
// and writes the reply to <dir>/<n>.resp.
func driveFromFiles(dir string, stdin io.Writer, reader *bufio.Reader) {
	for n := 1; ; n++ {
		req := filepath.Join(dir, fmt.Sprintf("%d.req", n))
		var line []byte
		for {
			if b, err := os.ReadFile(req); err == nil {
				line = b
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		io.WriteString(stdin, strings.TrimSpace(string(line))+"\n")
		resp, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		tmp := filepath.Join(dir, fmt.Sprintf("%d.tmp", n))
		os.WriteFile(tmp, []byte(resp), 0o600)
		os.Rename(tmp, filepath.Join(dir, fmt.Sprintf("%d.resp", n)))
	}
}

// driver sends tool calls through the stand-in tunnel-client to the MCP
// server the launcher started.
type driver struct {
	t   *testing.T
	dir string
	n   int
}

func newDriver(t *testing.T, e *testEnv) *driver {
	dir := filepath.Join(filepath.Dir(e.record), "drive")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return &driver{t: t, dir: dir}
}

// call runs one tool and returns its text and whether it is an error.
func (d *driver) call(tool string, args any) (string, bool) {
	d.t.Helper()
	d.n++
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": fmt.Sprintf("d%d", d.n), "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": args}})
	tmp := filepath.Join(d.dir, fmt.Sprintf("%d.reqtmp", d.n))
	os.WriteFile(tmp, raw, 0o600)
	os.Rename(tmp, filepath.Join(d.dir, fmt.Sprintf("%d.req", d.n)))
	respPath := filepath.Join(d.dir, fmt.Sprintf("%d.resp", d.n))
	var resp []byte
	waitFor(d.t, "the reply to "+tool, func() bool {
		var err error
		resp, err = os.ReadFile(respPath)
		return err == nil
	})
	var reply struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resp, &reply); err != nil {
		d.t.Fatalf("%s: malformed reply %q", tool, resp)
	}
	if reply.Error != nil {
		return reply.Error.Message, true
	}
	var text strings.Builder
	for _, c := range reply.Result.Content {
		text.WriteString(c.Text)
	}
	return text.String(), reply.Result.IsError
}

// startWriting starts the launcher in write mode with the driving stand-in
// and waits until the server has answered the stand-in's own requests.
func startWriting(t *testing.T, args ...string) (*testEnv, *driver, *lockedBuffer, chan int) {
	t.Helper()
	e := setup(t, "drive")
	saveProfile(t, testKey)
	_, errb, done := start(append([]string{"--root", e.repo, "--write"}, args...)...)
	waitFor(t, "the stand-in's requests to be served", func() bool { return e.readRecord().Responses["read"] != "" })
	t.Cleanup(func() {
		runCLI("stop")
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Error("the launcher did not stop")
		}
	})
	return e, newDriver(t, e), errb, done
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

var createNotes = map[string]any{
	"changes": []any{map[string]any{"op": "create", "path": "notes.md", "text": "secret-sauce-xyzzy\n"}},
	"message": "add notes",
}

func toolCount(t *testing.T, args ...string) int {
	t.Helper()
	out, errText, code := runCLI(append([]string{"tools", "--json"}, args...)...)
	if code != 0 {
		t.Fatalf("tools %v: %d %s", args, code, errText)
	}
	var payload struct {
		Tools []any `json:"tools"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatal(err)
	}
	return len(payload.Tools)
}

func TestWriteFlagAddsTheToolsAndNothingElseDoes(t *testing.T) {
	e := setup(t, "")
	if n := toolCount(t, "--root", e.repo); n != 13 {
		t.Errorf("tools: %d, want 13", n)
	}

	script := `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}
{"jsonrpc":"2.0","id":1,"method":"tools/list"}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"apply_changes","arguments":{"changes":[{"op":"create","path":"x.txt","text":"x"}]}}}
`
	in := filepath.Join(t.TempDir(), "in")
	os.WriteFile(in, []byte(script), 0o600)
	f, err := os.Open(in)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out, errb bytes.Buffer
	if code := Main([]string{"mcp", "--root", e.repo}, f, &out, &errb); code != 0 {
		t.Fatalf("mcp: %d %s", code, errb.String())
	}
	replies := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var r struct {
			ID json.RawMessage `json:"id"`
		}
		json.Unmarshal([]byte(line), &r)
		replies[string(r.ID)] = line
	}
	var list struct {
		Result struct {
			Tools []any `json:"tools"`
		} `json:"result"`
	}
	json.Unmarshal([]byte(replies["1"]), &list)
	if len(list.Result.Tools) != 13 {
		t.Errorf("mcp without --write lists %d tools, want 13", len(list.Result.Tools))
	}
	wantIn(t, replies["2"], "Unknown tool: apply_changes")
	if _, err := os.Stat(filepath.Join(e.repo, "x.txt")); err == nil {
		t.Error("a file was written without --write")
	}
	st, _ := stateDir()
	if _, err := os.Stat(filepath.Join(st, "sessions")); err == nil {
		t.Error("the session state was created without --write")
	}
	if n := toolCount(t, "--root", e.repo, "--write"); n != 22 {
		t.Errorf("tools --write: %d, want 22", n)
	}
}

func TestBannerSaysWriteModeAndNamesTheBranch(t *testing.T) {
	e := setup(t, "drive")
	saveProfile(t, testKey)
	_, errb, done := start("--root", e.repo, "--write")
	waitFor(t, "the stand-in's requests to be served", func() bool { return e.readRecord().Responses["read"] != "" })
	base := gitOut(t, e.repo, "rev-parse", "HEAD")[:7]
	waitFor(t, "the banner", func() bool { return strings.Contains(errb.String(), "merging") })
	banner := errb.String()
	wantIn(t, banner, "· WRITE MODE",
		"from main @ "+base+" · 0 checkpoint(s)",
		"  audience    whoever can use this plugin in ChatGPT can read these files and change them in the session workspace while repochat runs",
		"  merging     nothing reaches main until finish_session is called")
	if strings.Contains(banner, "read-only") {
		t.Errorf("the write-mode banner says read-only:\n%s", banner)
	}
	if !regexp.MustCompile(`  session     repochat/\d{4}-\d{2}-\d{2}-[0-9a-f]{8} · from main`).MatchString(banner) {
		t.Errorf("the banner does not name the session branch:\n%s", banner)
	}
	first := regexp.MustCompile(`repochat/\d{4}-\d{2}-\d{2}-[0-9a-f]{8}`).FindString(banner)
	rec := e.readRecord()
	sess, err := decodeSession(rec.ChildArgv[3])
	if err != nil || !sess.Write || sess.NewSession {
		t.Errorf("the server's options: %+v %v", sess, err)
	}
	runCLI("stop")
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the first launcher did not stop")
	}

	// With --new-session: one new session, started by the launcher alone.
	os.Remove(e.record)
	_, errb2, done2 := start("--root", e.repo, "--write", "--new-session", "--confirm-merge")
	waitFor(t, "the stand-in's requests to be served", func() bool { return e.readRecord().Responses["read"] != "" })
	banner2 := errb2.String()
	wantIn(t, banner2, "  merging     nothing reaches main until you run: repochat session finish", "is kept; its workspace was removed")
	second := regexp.MustCompile(`repochat/\d{4}-\d{2}-\d{2}-[0-9a-f]{8}`).FindString(banner2)
	if second == "" || second == first {
		t.Errorf("--new-session did not start a new session: %q then %q", first, second)
	}
	sess, err = decodeSession(e.readRecord().ChildArgv[3])
	if err != nil || sess.NewSession || !sess.ConfirmMerge {
		t.Errorf("--new-session must not reach the server: %+v %v", sess, err)
	}
	worktrees := strings.Count(gitOut(t, e.repo, "worktree", "list", "--porcelain"), "worktree ")
	if worktrees != 2 {
		t.Errorf("%d worktrees, want the checkout and one session", worktrees)
	}
	st, _ := stateDir()
	dirs, _ := filepath.Glob(filepath.Join(st, "sessions", "*", "[0-9a-f]*[0-9a-f]"))
	if len(dirs) != 1 {
		t.Errorf("session directories: %v, want one", dirs)
	}
	if !strings.Contains(gitOut(t, e.repo, "branch", "--list", first), first) {
		t.Errorf("the first session's branch %s was not kept", first)
	}
	runCLI("stop")
	<-done2
}

func TestSessionCommandShowsAndFinishes(t *testing.T) {
	e, d, errb, _ := startWriting(t)
	if text, isErr := d.call("start_session", map[string]any{}); isErr || !strings.Contains(text, "Resumed the open session") {
		t.Fatalf("start_session: %s", text)
	}
	if text, isErr := d.call("apply_changes", createNotes); isErr {
		t.Fatalf("apply_changes: %s", text)
	}
	waitFor(t, "the apply in the activity display", func() bool { return strings.Contains(errb.String(), "applied checkpoint") })

	out, errText, code := runCLI("session", "--root", e.repo)
	if code != 0 {
		t.Fatalf("session: %d %s", code, errText)
	}
	wantIn(t, out, "on branch repochat/", "checkpoints  1 since the start", "notes.md")

	before := gitOut(t, e.repo, "rev-parse", "HEAD")
	finish := func(answer string) (string, int) {
		var out, errb bytes.Buffer
		c := &console{rd: bufio.NewReader(strings.NewReader(answer)), out: &out, errw: &errb, tty: true}
		code := cmdSession(c, []string{"finish", "--root", e.repo})
		return out.String() + errb.String(), code
	}
	text, code := finish("n\n")
	if code == 0 || !strings.Contains(text, "Merge into main? [y/N]") || !strings.Contains(text, "Not merged") {
		t.Errorf("finish answered n: %d\n%s", code, text)
	}
	if gitOut(t, e.repo, "rev-parse", "HEAD") != before {
		t.Fatal("finish merged although the answer was no")
	}
	text, code = finish("y\n")
	if code != 0 || !strings.Contains(text, "Merged into main") {
		t.Fatalf("finish answered y: %d\n%s", code, text)
	}
	if gitOut(t, e.repo, "rev-parse", "HEAD") == before {
		t.Error("main did not move")
	}
	if raw, err := os.ReadFile(filepath.Join(e.repo, "notes.md")); err != nil || !strings.Contains(string(raw), "xyzzy") {
		t.Errorf("the merged file is not in the checkout: %v", err)
	}
	// The merge made in the terminal is recorded with its files.
	st, _ := stateDir()
	log, _ := os.ReadFile(filepath.Join(st, auditFile))
	wantIn(t, string(log), `merged into main in the terminal`, `1 file(s) changed: notes.md"`, `"paths":["notes.md"]`)
	if strings.Contains(string(log), "xyzzy") {
		t.Errorf("the activity log holds what was written:\n%s", log)
	}
	if out, _, code := runCLI("session", "--root", e.repo); code != 0 || !strings.Contains(out, "No session is open") {
		t.Errorf("session after finish: %d %s", code, out)
	}
	// The serving process sees that the session is gone.
	if text, _ := d.call("session_status", map[string]any{}); !strings.Contains(text, "No session is open") {
		t.Errorf("session_status after a terminal finish: %s", text)
	}
}

func TestConfirmMergeKeepsTheToolFromMerging(t *testing.T) {
	e, d, errb, _ := startWriting(t, "--confirm-merge")
	if text, isErr := d.call("apply_changes", createNotes); isErr {
		t.Fatalf("apply_changes: %s", text)
	}
	before := gitOut(t, e.repo, "rev-parse", "HEAD")
	text, isErr := d.call("finish_session", map[string]any{})
	want := "The session is ready to merge. The user chose to confirm merges in the terminal: ask them to run `repochat session finish`."
	if isErr || text != want {
		t.Errorf("finish_session with --confirm-merge: %v %q", isErr, text)
	}
	if gitOut(t, e.repo, "rev-parse", "HEAD") != before {
		t.Error("finish_session merged with --confirm-merge")
	}
	if _, err := os.Stat(filepath.Join(e.repo, "notes.md")); err == nil {
		t.Error("the session's file reached the checkout")
	}
	waitFor(t, "the request in the activity display", func() bool { return strings.Contains(errb.String(), "run `repochat session finish` to confirm") })
	if out, _, _ := runCLI("session", "--root", e.repo); !strings.Contains(out, "checkpoints  1 since the start") {
		t.Errorf("the session must still be open:\n%s", out)
	}
	// The tool keeps its name, schema and annotations.
	out, _, _ := runCLI("tools", "--root", e.repo, "--write", "--json")
	wantIn(t, out, `"name": "finish_session"`, `"destructiveHint": true`, `"squash"`)
}

func TestWritesAreRecordedWithoutContent(t *testing.T) {
	_, d, errb, _ := startWriting(t)
	text, isErr := d.call("apply_changes", createNotes)
	if isErr {
		t.Fatalf("apply_changes: %s", text)
	}
	cp := regexp.MustCompile(`checkpoint ([0-9a-f]{12})`).FindStringSubmatch(text)
	if cp == nil {
		t.Fatalf("no checkpoint in %s", text)
	}
	waitFor(t, "the apply in the activity display", func() bool { return strings.Contains(errb.String(), "applied checkpoint "+cp[1]) })
	wantIn(t, errb.String(), "1 file(s), +1 -0 lines")

	st, _ := stateDir()
	var line string
	waitFor(t, "the apply in the activity log", func() bool {
		raw, _ := os.ReadFile(filepath.Join(st, auditFile))
		for _, l := range strings.Split(string(raw), "\n") {
			if strings.Contains(l, `"kind":"session"`) && strings.Contains(l, `"tool":"apply_changes"`) {
				line = l
				return true
			}
		}
		return false
	})
	wantIn(t, line, `"checkpoint":"`+cp[1]+`"`, `"files":1`, `"added":1`, `"note":"applied checkpoint`)
	// F10: the record names the files (the spec's "the checkpoint, the files
	// and the line counts"), in the note and as a list; never what was
	// written into them.
	wantIn(t, line, `"paths":["notes.md"]`, `lines: notes.md"`)
	wantIn(t, errb.String(), "1 file(s), +1 -0 lines: notes.md")
	raw, _ := os.ReadFile(filepath.Join(st, auditFile))
	if strings.Contains(string(raw), "xyzzy") {
		t.Errorf("the activity log holds what was written:\n%s", raw)
	}
	if out, _, _ := runCLI("log"); !strings.Contains(out, "applied checkpoint "+cp[1]) {
		t.Errorf("repochat log does not show the write:\n%s", out)
	}
}

func TestNewSessionWithoutWriteIsAnError(t *testing.T) {
	e := setup(t, "")
	for _, args := range [][]string{
		{"--root", e.repo, "--new-session"},
		{"mcp", "--root", e.repo, "--new-session"},
		{"--root", e.repo, "--confirm-merge"},
	} {
		_, errText, code := runCLI(args...)
		if code != 2 || !strings.Contains(errText, "only means something with --write") {
			t.Errorf("repochat %s: %d %s", strings.Join(args, " "), code, errText)
		}
	}
}

func TestWriteAndNoHistoryAreRefusedTogether(t *testing.T) {
	e := setup(t, "")
	for _, args := range [][]string{
		{"--root", e.repo, "--write", "--no-history"},
		{"mcp", "--root", e.repo, "--write", "--no-history"},
		{"tools", "--root", e.repo, "--write", "--no-history"},
	} {
		_, errText, code := runCLI(args...)
		if code != 2 || !strings.Contains(errText, "--write and --no-history cannot be used together") {
			t.Errorf("repochat %s: %d %s", strings.Join(args, " "), code, errText)
		}
	}
}

func TestTerminalCommandAndServerShareOneLock(t *testing.T) {
	e, d, _, _ := startWriting(t)
	if text, isErr := d.call("apply_changes", createNotes); isErr {
		t.Fatalf("apply_changes: %s", text)
	}
	out, errText, code := runCLI("session", "abandon", "--root", e.repo)
	if code != 0 || !strings.Contains(out+errText, "Session abandoned") {
		t.Fatalf("session abandon: %d %s %s", code, out, errText)
	}
	again := map[string]any{"changes": []any{map[string]any{"op": "create", "path": "more.md", "text": "more\n"}}}
	text, isErr := d.call("apply_changes", again)
	if !isErr || !strings.Contains(text, "no session is open") {
		t.Errorf("apply_changes after a terminal abandon: %v %s", isErr, text)
	}
	st, _ := stateDir()
	if found, _ := filepath.Glob(filepath.Join(st, "sessions", "*", "*", "w", "more.md")); len(found) > 0 {
		t.Errorf("written into a removed workspace: %v", found)
	}
	if _, err := os.Stat(filepath.Join(e.repo, "more.md")); err == nil {
		t.Error("written into the checkout")
	}
}

func TestSessionCommandWithoutASession(t *testing.T) {
	e := setup(t, "")
	out, errText, code := runCLI("session", "--root", e.repo)
	if code != 0 || !strings.Contains(out, "No session is open") {
		t.Errorf("session: %d %s %s", code, out, errText)
	}
	if _, errText, code := runCLI("session", "status", "--root", e.repo, "--squash"); code != 2 || !strings.Contains(errText, "--squash is an option of `repochat session finish`") {
		t.Errorf("session status --squash: %d %s", code, errText)
	}
	if _, _, code := runCLI("session", "--help"); code != 0 {
		t.Errorf("session --help: %d", code)
	}
	help, _, _ := runCLI("help")
	wantIn(t, help, "--write", "--new-session", "--confirm-merge", "repochat session finish", "repochat session abandon", "--delete-branch", "--squash")
}

// A client that starts `repochat mcp --write` itself gets what the launcher
// gives: the session is started (or resumed) before serving, and what the
// engine has to tell the owner goes to stderr.
func TestPlainMCPWriteStartsASession(t *testing.T) {
	e := setup(t, "")
	serve := func(args ...string) (string, string) {
		t.Helper()
		script := `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}
{"jsonrpc":"2.0","id":1,"method":"tools/list"}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"session_status","arguments":{}}}
`
		in := filepath.Join(t.TempDir(), "in")
		os.WriteFile(in, []byte(script), 0o600)
		f, err := os.Open(in)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		var out, errb bytes.Buffer
		if code := Main(append([]string{"mcp", "--root", e.repo, "--write"}, args...), f, &out, &errb); code != 0 {
			t.Fatalf("mcp --write: %d %s", code, errb.String())
		}
		return out.String(), errb.String()
	}
	out, errText := serve()
	wantIn(t, errText, "WRITE MODE: session repochat/", "from main @ ")
	wantIn(t, out, `"name":"apply_changes"`, "checkpoint(s) since the start", "Write mode is on")
	first := regexp.MustCompile(`repochat/\d{4}-\d{2}-\d{2}-[0-9a-f]{8}`).FindString(errText)

	_, errText = serve("--new-session")
	second := ""
	if m := regexp.MustCompile(`WRITE MODE: session (repochat/\d{4}-\d{2}-\d{2}-[0-9a-f]{8})`).FindStringSubmatch(errText); m != nil {
		second = m[1]
	}
	if second == "" || second == first {
		t.Errorf("--new-session: %q then %q", first, second)
	}
	wantIn(t, errText, "session", "The previous session's branch "+first+" is kept")
}

func sessionWorkspaces(t *testing.T) []string {
	t.Helper()
	st, _ := stateDir()
	found, _ := filepath.Glob(filepath.Join(st, "sessions", "*", "*", "w"))
	return found
}

// `repochat session` only looks: it never brings the workspace in line with
// options other than those of the process that serves it.
func TestSessionCommandLeavesWithheldFilesOut(t *testing.T) {
	e := setup(t, "")
	saveProfile(t, testKey)
	os.WriteFile(filepath.Join(e.repo, "plans.txt"), []byte("not for the model\n"), 0o644)
	gitRun(t, e.repo, "add", "plans.txt")
	gitRun(t, e.repo, "commit", "-q", "-m", "plans")
	_, _, done := start("--root", e.repo, "--write", "--deny", "plans.txt")
	defer func() { runCLI("stop"); <-done }()
	waitFor(t, "the stand-in's requests to be served", func() bool { return e.readRecord().Responses["read"] != "" })
	ws := sessionWorkspaces(t)
	if len(ws) != 1 {
		t.Fatalf("workspaces: %v", ws)
	}
	plans := filepath.Join(ws[0], "plans.txt")
	if _, err := os.Lstat(plans); err == nil {
		t.Fatal("the withheld file is in the workspace while serving")
	}
	if out, errText, code := runCLI("session", "--root", e.repo); code != 0 || !strings.Contains(out, "checkpoints  0") {
		t.Fatalf("session: %d %s %s", code, out, errText)
	}
	if _, err := os.Lstat(plans); err == nil {
		t.Error("`repochat session` put the withheld file into the workspace")
	}
}

// The start (or resumption) of a session, and what the engine says about
// it, are in the activity log.
func TestSessionStartsAreRecorded(t *testing.T) {
	e := setup(t, "")
	saveProfile(t, testKey)
	run := func(args ...string) {
		t.Helper()
		os.Remove(e.record)
		_, _, done := start(append([]string{"--root", e.repo, "--write"}, args...)...)
		waitFor(t, "the stand-in's requests to be served", func() bool { return e.readRecord().Responses["read"] != "" })
		runCLI("stop")
		<-done
	}
	run()
	out, _, _ := runCLI("log")
	wantIn(t, out, "session started: repochat/", "from main @ ")
	first := regexp.MustCompile(`repochat/\d{4}-\d{2}-\d{2}-[0-9a-f]{8}`).FindString(out)
	run()
	out, _, _ = runCLI("log")
	wantIn(t, out, "session resumed: "+first)
	run("--new-session")
	out, _, _ = runCLI("log")
	wantIn(t, out, "The previous session's branch "+first+" is kept")
	if strings.Count(out, "session started: ") != 2 {
		t.Errorf("want two starts in the log:\n%s", out)
	}
}

// --quiet hides the tool calls, not what the writes did.
func TestQuietStillShowsAndRecordsWrites(t *testing.T) {
	_, d, errb, _ := startWriting(t, "--quiet")
	if text, isErr := d.call("apply_changes", createNotes); isErr {
		t.Fatalf("apply_changes: %s", text)
	}
	waitFor(t, "the apply in the activity display", func() bool { return strings.Contains(errb.String(), "applied checkpoint") })
	if strings.Contains(errb.String(), "read_file") {
		t.Error("--quiet must still hide tool calls")
	}
	st, _ := stateDir()
	waitFor(t, "the apply in the activity log", func() bool {
		raw, _ := os.ReadFile(filepath.Join(st, auditFile))
		return strings.Contains(string(raw), `"note":"applied checkpoint`)
	})
}

// A workspace that has gone is reported, and abandoning still cleans up.
func TestAbandonReportsABrokenSession(t *testing.T) {
	e := setup(t, "")
	if _, errText, code := runCLI("call", "--root", e.repo, "--write", "start_session"); code != 0 {
		t.Fatalf("start_session: %s", errText)
	}
	ws := sessionWorkspaces(t)
	if len(ws) != 1 {
		t.Fatalf("workspaces: %v", ws)
	}
	os.RemoveAll(ws[0])
	out, errText, code := runCLI("session", "abandon", "--root", e.repo)
	if code != 0 || !strings.Contains(errText, "workspace is missing") || !strings.Contains(out+errText, "Session abandoned") {
		t.Errorf("session abandon: %d %s %s", code, out, errText)
	}
	if out, _, _ := runCLI("session", "--root", e.repo); !strings.Contains(out, "No session is open") {
		t.Errorf("the session is still open:\n%s", out)
	}
}

// The status a person reads in the terminal names what they can do.
func TestStatusTellsTheOwnerWhatToDo(t *testing.T) {
	var out bytes.Buffer
	c := &console{out: &out, errw: io.Discard}
	printSessionStatus(c, &repo.SessionStatus{Info: repo.SessionInfo{ID: "abcd1234", Branch: "repochat/x", StartBranch: "main", Base: "0123456789", Head: "0123456789"},
		OwnerMoved: true, OwnerBranch: "main"})
	if strings.Contains(out.String(), "update_session") || !strings.Contains(out.String(), "ask ChatGPT to update the session") {
		t.Errorf("status for a moved branch:\n%s", out.String())
	}
}

// noteFor reads the footers of the real tool results.
func TestNotesFromRealToolResults(t *testing.T) {
	setup(t, "")
	dir := makeRepo(t, "notes")
	ctx := context.Background()
	r, err := repo.Open(ctx, dir, repo.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ss, err := openSessions(r, repo.Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	byName := map[string]mcp.Tool{}
	for _, tl := range tools.NewWrite(r, ss) {
		byName[tl.Name] = tl
	}
	call := func(tool string, args mcp.Args) sessionNote {
		t.Helper()
		before, _ := ss.Current(ctx)
		res, err := byName[tool].Handler(ctx, args)
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		n, ok := noteFor(tool, resultMeta(res.Text), before)
		if !ok {
			t.Fatalf("%s: no note from %q", tool, res.Text)
		}
		return n
	}
	n := call("start_session", mcp.Args{})
	wantIn(t, n.Note, "session started: repochat/", "from main @ "+gitOut(t, dir, "rev-parse", "HEAD")[:7])

	changes := json.RawMessage(`[{"op":"create","path":"a.txt","text":"one\ntwo\n"}]`)
	n = call("apply_changes", mcp.Args{"changes": changes, "message": "add a"})
	if n.Checkpoint == "" || n.Files != 1 || n.Added != 2 || n.Removed != 0 {
		t.Errorf("apply: %+v", n)
	}
	if strings.Join(n.Paths, ",") != "a.txt" || n.More != 0 || !strings.HasSuffix(n.Note, "lines: a.txt") {
		t.Errorf("apply does not name its file: %+v", n)
	}
	cps, err := ss.Checkpoints(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n = call("undo_to_checkpoint", mcp.Args{"checkpoint": cps[len(cps)-1].ID})
	if n.Checkpoint == "" || n.Files != 1 || n.Added != 0 || n.Removed != 2 || !strings.HasPrefix(n.Note, "undo: checkpoint ") {
		t.Errorf("undo: %+v", n)
	}
	if strings.Join(n.Paths, ",") != "a.txt" || !strings.HasSuffix(n.Note, ": a.txt") {
		t.Errorf("undo does not name its file: %+v", n)
	}
	n = call("update_session", mcp.Args{})
	if !strings.Contains(n.Note, "already up to date") {
		t.Errorf("update with nothing to do: %+v", n)
	}
	os.WriteFile(filepath.Join(dir, "owner.txt"), []byte("mine\n"), 0o644)
	gitRun(t, dir, "add", "owner.txt")
	gitRun(t, dir, "commit", "-q", "-m", "owner")
	n = call("update_session", mcp.Args{})
	if !strings.HasPrefix(n.Note, "updated from your branch") || n.Files != 1 || n.Added != 1 {
		t.Errorf("update: %+v", n)
	}
	if strings.Join(n.Paths, ",") != "owner.txt" || !strings.HasSuffix(n.Note, ": owner.txt") {
		t.Errorf("update does not name its file: %+v", n)
	}
	changes = json.RawMessage(`[{"op":"create","path":"build.sh","text":"echo hi\n"},{"op":"create","path":"b.txt","text":"b\n"}]`)
	call("apply_changes", mcp.Args{"changes": changes})
	cps, err = ss.Checkpoints(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n = call("finish_session", mcp.Args{"expected_checkpoint": cps[0].ID})
	if n.Files != 2 || n.Checkpoint != gitOut(t, dir, "rev-parse", "HEAD") || !strings.Contains(n.Note, "merged into main") ||
		!strings.Contains(n.Note, "1 of them run on this machine later") {
		t.Errorf("finish: %+v", n)
	}
	if strings.Join(n.Paths, ",") != "b.txt,build.sh" || !strings.Contains(n.Note, "2 file(s) changed: b.txt, build.sh") {
		t.Errorf("finish does not name its files: %+v", n)
	}

	// More than twenty: the first twenty, then how many more. A withheld
	// file is never among them.
	call("start_session", mcp.Args{})
	var ops []string
	for i := 0; i < 23; i++ {
		ops = append(ops, fmt.Sprintf(`{"op":"create","path":"many/f%02d.txt","text":"x\n"}`, i))
	}
	n = call("apply_changes", mcp.Args{"changes": json.RawMessage("[" + strings.Join(ops, ",") + "]")})
	if len(n.Paths) != 20 || n.More != 3 || n.Paths[0] != "many/f00.txt" || n.Paths[19] != "many/f19.txt" || !strings.HasSuffix(n.Note, "many/f19.txt, +3 more") {
		t.Errorf("an apply of 23 files: %d paths, %d more, note %q", len(n.Paths), n.More, n.Note)
	}
	if n = call("abandon_session", mcp.Args{"delete_branch": true}); len(n.Paths) != 0 {
		t.Errorf("abandon names files: %+v", n)
	}
	call("start_session", mcp.Args{})
	if n = call("abandon_session", mcp.Args{}); !strings.Contains(n.Note, "kept") {
		t.Errorf("abandon: %+v", n)
	}
	call("start_session", mcp.Args{})
	if n = call("abandon_session", mcp.Args{"delete_branch": true}); !strings.Contains(n.Note, "deleted") {
		t.Errorf("abandon --delete-branch: %+v", n)
	}
}

func TestSessionDiffShowsWhatFinishWouldLand(t *testing.T) {
	e, d, _, _ := startWriting(t)
	first, isErr := d.call("apply_changes", createNotes)
	if isErr {
		t.Fatalf("apply_changes: %s", first)
	}
	second, isErr := d.call("apply_changes", map[string]any{
		"changes": []any{map[string]any{"op": "create", "path": "other.md", "text": "second-file-plugh\n"}},
		"message": "add other",
	})
	if isErr {
		t.Fatalf("apply_changes: %s", second)
	}
	re := regexp.MustCompile(`checkpoint ([0-9a-f]{12})`)
	cp1 := re.FindStringSubmatch(first)
	if cp1 == nil {
		t.Fatalf("no checkpoint in %s", first)
	}

	out, errText, code := runCLI("session", "diff", "--root", e.repo)
	if code != 0 {
		t.Fatalf("session diff: %d %s", code, errText)
	}
	wantIn(t, out, "notes.md", "+secret-sauce-xyzzy", "other.md", "+second-file-plugh")

	out, errText, code = runCLI("session", "diff", "--stat", "--root", e.repo)
	if code != 0 {
		t.Fatalf("session diff --stat: %d %s", code, errText)
	}
	wantIn(t, out, "notes.md", "other.md")
	if strings.Contains(out, "xyzzy") || strings.Contains(out, "+++") {
		t.Errorf("--stat shows patch lines:\n%s", out)
	}

	out, errText, code = runCLI("session", "diff", "--checkpoint", cp1[1], "--root", e.repo)
	if code != 0 {
		t.Fatalf("session diff --checkpoint: %d %s", code, errText)
	}
	wantIn(t, out, "notes.md", "+secret-sauce-xyzzy")
	if strings.Contains(out, "other.md") || strings.Contains(out, "plugh") {
		t.Errorf("--checkpoint shows another checkpoint's change:\n%s", out)
	}
}

func TestSessionDiffWithoutASessionOrOnTheWrongCommand(t *testing.T) {
	e := setup(t, "")
	out, errText, code := runCLI("session", "diff", "--root", e.repo)
	if code != 0 || !strings.Contains(out, "No session is open for") {
		t.Errorf("session diff without a session: %d %s %s", code, out, errText)
	}
	for _, args := range [][]string{{"finish", "--stat"}, {"status", "--checkpoint", "abc"}} {
		_, errText, code = runCLI(append([]string{"session"}, append(args, "--root", e.repo)...)...)
		if code != 2 || !strings.Contains(errText, "is an option of `repochat session diff`") {
			t.Errorf("session %v: %d %s", args, code, errText)
		}
	}
}

func TestSessionDiffRefusesHostileCheckpoints(t *testing.T) {
	e, d, _, _ := startWriting(t)
	if text, isErr := d.call("apply_changes", createNotes); isErr {
		t.Fatalf("apply_changes: %s", text)
	}
	for _, bad := range []string{"--output=x", "HEAD^{/x}", "-x"} {
		out, errText, code := runCLI("session", "diff", "--checkpoint", bad, "--root", e.repo)
		if code == 0 {
			t.Errorf("--checkpoint %q succeeded: %s", bad, out)
		}
		if strings.Contains(out, "notes.md") {
			t.Errorf("--checkpoint %q showed a diff:\n%s", bad, out)
		}
		_ = errText
		for _, dir := range []string{e.repo, "."} {
			if _, err := os.Stat(filepath.Join(dir, "x")); err == nil {
				t.Errorf("--checkpoint %q wrote a file x in %s", bad, dir)
			}
		}
	}
	if ws := sessionWorkspaces(t); len(ws) > 0 {
		if _, err := os.Stat(filepath.Join(ws[0], "x")); err == nil {
			t.Error("a file x was written in the session workspace")
		}
	}
}

func TestSessionDiffSaysWhenNotEverythingFit(t *testing.T) {
	e, d, _, _ := startWriting(t)
	first, isErr := d.call("apply_changes", map[string]any{
		"changes": []any{map[string]any{"op": "create", "path": "big.txt", "text": strings.Repeat("line of text\n", 400)}},
		"message": "add big",
	})
	if isErr {
		t.Fatalf("apply_changes: %s", first)
	}
	cp := regexp.MustCompile(`checkpoint ([0-9a-f]{12})`).FindStringSubmatch(first)
	if cp == nil {
		t.Fatalf("no checkpoint in %s", first)
	}
	old := terminalDiffBudget
	terminalDiffBudget = 600
	defer func() { terminalDiffBudget = old }()
	out, _, code := runCLI("session", "diff", "--root", e.repo)
	if code != 0 {
		t.Fatalf("session diff: %d", code)
	}
	wantIn(t, out, "Not everything fit: `git diff main...repochat/")
	out, _, _ = runCLI("session", "diff", "--checkpoint", cp[1], "--root", e.repo)
	wantIn(t, out, "Not everything fit: `git diff "+cp[1]+"^ "+cp[1]+"`")
}

func applyTwoNotes(t *testing.T, d *driver) (cpA string) {
	t.Helper()
	first, isErr := d.call("apply_changes", createNotes)
	if isErr {
		t.Fatalf("apply_changes: %s", first)
	}
	m := regexp.MustCompile(`checkpoint ([0-9a-f]{12})`).FindStringSubmatch(first)
	if m == nil {
		t.Fatalf("no checkpoint in %s", first)
	}
	second, isErr := d.call("apply_changes", map[string]any{
		"changes": []any{map[string]any{"op": "create", "path": "other.md", "text": "second-file-plugh\n"}},
		"message": "add other",
	})
	if isErr {
		t.Fatalf("apply_changes: %s", second)
	}
	return m[1]
}

func TestSessionUndoFromTheTerminal(t *testing.T) {
	e, d, _, _ := startWriting(t)
	a := applyTwoNotes(t, d)
	ws := sessionWorkspaces(t)
	if len(ws) == 0 {
		t.Fatal("no workspace")
	}
	out, errText, code := runCLI("session", "undo", a, "--yes", "--root", e.repo)
	if code != 0 {
		t.Fatalf("session undo: %d %s %s", code, out, errText)
	}
	wantIn(t, out+errText, "The session is at checkpoint ", "(undo to "+a+")")
	if _, err := os.Stat(filepath.Join(ws[0], "other.md")); err == nil {
		t.Error("other.md is still in the workspace")
	}
	if raw, err := os.ReadFile(filepath.Join(ws[0], "notes.md")); err != nil || !strings.Contains(string(raw), "xyzzy") {
		t.Errorf("notes.md after undo: %q %v", raw, err)
	}
	if subj := gitOut(t, ws[0], "log", "-1", "--format=%s"); !strings.Contains(strings.ToLower(subj), "undo") {
		t.Errorf("head commit is not an undo checkpoint: %q", subj)
	}
	if text, _ := d.call("list_checkpoints", map[string]any{}); !strings.Contains(text, "undo") {
		t.Errorf("list_checkpoints shows no undo:\n%s", text)
	}
}

func TestSessionUndoRefusesOtherOptions(t *testing.T) {
	e, d, _, _ := startWriting(t, "--deny", "x/*")
	a := applyTwoNotes(t, d)
	ws := sessionWorkspaces(t)
	head := gitOut(t, ws[0], "rev-parse", "HEAD")
	out, errText, code := runCLI("session", "undo", a, "--yes", "--root", e.repo)
	if code == 0 || !strings.Contains(errText, "other exposure options") {
		t.Fatalf("session undo with other options: %d %s %s", code, out, errText)
	}
	if got := gitOut(t, ws[0], "rev-parse", "HEAD"); got != head {
		t.Errorf("head moved: %s -> %s", head, got)
	}
	if _, err := os.Stat(filepath.Join(ws[0], "other.md")); err != nil {
		t.Errorf("other.md is gone: %v", err)
	}
}

func TestSessionUndoNeedsConfirmation(t *testing.T) {
	e, d, _, _ := startWriting(t)
	a := applyTwoNotes(t, d)
	ws := sessionWorkspaces(t)
	head := gitOut(t, ws[0], "rev-parse", "HEAD")
	out, errText, code := runCLI("session", "undo", a, "--root", e.repo)
	if code == 0 || !strings.Contains(out+errText, "no terminal") {
		t.Errorf("session undo without a terminal: %d %s %s", code, out, errText)
	}
	if got := gitOut(t, ws[0], "rev-parse", "HEAD"); got != head {
		t.Errorf("head moved without confirmation")
	}
	for _, f := range []string{"notes.md", "other.md"} {
		if _, err := os.Stat(filepath.Join(ws[0], f)); err != nil {
			t.Errorf("%s changed without confirmation: %v", f, err)
		}
	}
	if got := gitOut(t, ws[0], "status", "--porcelain"); got != "" {
		t.Errorf("workspace changed without confirmation:\n%s", got)
	}
}

func TestSessionUndoToTheCurrentCheckpointAndMisplacedArgument(t *testing.T) {
	e, d, _, _ := startWriting(t)
	a := applyTwoNotes(t, d)
	ws := sessionWorkspaces(t)
	head := gitOut(t, ws[0], "rev-parse", "HEAD")
	out, errText, code := runCLI("session", "undo", head[:12], "--yes", "--root", e.repo)
	if code != 0 || !strings.Contains(out+errText, "nothing needed restoring") {
		t.Errorf("undo to the current checkpoint: %d %s %s", code, out, errText)
	}
	if got := gitOut(t, ws[0], "rev-parse", "HEAD"); got != head {
		t.Error("an undo to the current checkpoint moved the head")
	}
	st, _ := stateDir()
	log, _ := os.ReadFile(filepath.Join(st, auditFile))
	if strings.Contains(string(log), "undo to") {
		t.Errorf("a no-op undo was recorded:\n%s", log)
	}
	_, errText, code = runCLI("session", "undo", "--yes", a, "--root", e.repo)
	if code != 2 || !strings.Contains(errText, "right after undo") {
		t.Errorf("checkpoint after an option: %d %s", code, errText)
	}
}

func TestSessionUndoNeedsACheckpoint(t *testing.T) {
	e, d, _, _ := startWriting(t)
	applyTwoNotes(t, d)
	for _, args := range [][]string{{"undo", "--root", e.repo}, {"undo", "--yes", "--root", e.repo}} {
		_, errText, code := runCLI(append([]string{"session"}, args...)...)
		if code != 2 || !strings.Contains(errText, "checkpoint") {
			t.Errorf("session %v: %d %s", args, code, errText)
		}
	}
}

// A process killed in the middle of an apply leaves git's index.lock and a
// half-written workspace. The next start waits until the lock counts as left
// behind, says so, and needs nobody to try again.
func TestStartWaitsForALeftoverIndexLock(t *testing.T) {
	e := setup(t, "")
	serve := func() (string, int) {
		t.Helper()
		var out, errb bytes.Buffer
		code := Main([]string{"mcp", "--root", e.repo, "--write"}, devNull(t), &out, &errb)
		return errb.String(), code
	}
	if errText, code := serve(); code != 0 {
		t.Fatalf("first start: %d %s", code, errText)
	}
	ws := sessionWorkspaces(t)
	if len(ws) != 1 {
		t.Fatalf("workspaces: %v", ws)
	}
	lock := filepath.Join(gitOut(t, ws[0], "rev-parse", "--absolute-git-dir"), "index.lock")
	for name, half := range map[string]bool{"half-written": true, "clean": false} {
		t.Run(name, func(t *testing.T) {
			if half {
				if err := os.WriteFile(filepath.Join(ws[0], "half.txt"), []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(lock, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			at := time.Now().Add(-57 * time.Second)
			if err := os.Chtimes(lock, at, at); err != nil {
				t.Fatal(err)
			}
			errText, code := serve()
			if code != 0 {
				t.Fatalf("start with a leftover lock: %d %s", code, errText)
			}
			wantIn(t, errText, "git index is locked", "waiting", "WRITE MODE: session repochat/")
			if _, err := os.Stat(lock); err == nil {
				t.Error("the lock is still there")
			}
			if _, err := os.Stat(filepath.Join(ws[0], "half.txt")); err == nil {
				t.Error("the half-written file is still there")
			}
		})
	}
}

// A lock that keeps being renewed belongs to a live git command.
func TestStartRespectsALiveIndexLock(t *testing.T) {
	old := indexLockPatience
	indexLockPatience = 2 * time.Second
	defer func() { indexLockPatience = old }()
	e := setup(t, "")
	var out, errb bytes.Buffer
	if code := Main([]string{"mcp", "--root", e.repo, "--write"}, devNull(t), &out, &errb); code != 0 {
		t.Fatalf("first start: %d %s", code, errb.String())
	}
	lock := filepath.Join(gitOut(t, sessionWorkspaces(t)[0], "rev-parse", "--absolute-git-dir"), "index.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	errb.Reset()
	if code := Main([]string{"mcp", "--root", e.repo, "--write"}, devNull(t), &out, &errb); code == 0 {
		t.Error("started although another git command holds the index")
	}
	wantIn(t, errb.String(), "another git command is running")
	if _, err := os.Stat(lock); err != nil {
		t.Errorf("the live lock was removed: %v", err)
	}
}

func devNull(t *testing.T) *os.File {
	t.Helper()
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}
