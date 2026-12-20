package jobs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"time"
)

// Receipt says what is known about a job, and no more than that.
func (j *Job) Receipt() string {
	a := j.Action
	var b strings.Builder
	line := func(format string, v ...any) { fmt.Fprintf(&b, format+"\n", v...) }
	line("Job %s, task %s: %s", j.ID, a.Task, j.State)
	line("command: %q", a.Argv)
	in := j.Inputs
	switch j.State {
	case Waiting:
		line("It waits for the user to approve it in a terminal, in this repository: repochat approve %s", j.Code())
	case Approved, Spent:
		line("The user approved it; it is about to start.")
	case Running:
		line("It is running.")
	case Denied:
		line("It did not run: %s.", j.Why)
	case Expired:
		line("It did not run: nobody approved it, or nothing started it, within %v. Ask again with a new operation_id.", Lifetime)
	case Unconfirmed:
		line("Its approval was used, and no start was recorded: it may or may not have run. It is not repeated; ask again with a new operation_id.")
	case Lost:
		line("It started, and repochat stopped before its end was seen: the result is unknown. It is not repeated; ask again with a new operation_id.")
	default:
		r := j.Result
		in = r.Inputs
		took := r.Elapsed.Round(10 * time.Millisecond)
		switch {
		case !r.Started:
			line("It did not run: %s.", strings.TrimPrefix(r.Detail, notStarted))
			line("record: %s", j.Digest)
			return b.String()
		case j.State == Completed && a.Evidence == EvidencePinned:
			line("pinned checks passed (exit 0, %v)", took)
		case j.State == Completed:
			line("command completed, exit 0 (%v)", took)
		case j.State == TimedOut:
			line("it was stopped at its time limit (%v)", took)
		case j.State == Cancelled:
			line("it was cancelled (%v)", took)
		case !r.Exited:
			line("it was ended by the system: %s (%v)", r.Detail, took)
		case r.Detail != "":
			line("it failed: %s (exit %d, %v)", r.Detail, r.Exit, took)
		default:
			line("command failed, exit %d (%v)", r.Exit, took)
		}
		line("checked on a sanitized projection of checkpoint %s", a.Checkpoint)
		if r.Dropped > 0 {
			line("output: %d bytes past the limit were dropped", r.Dropped)
		}
	}
	if !j.State.Active() && j.Result == nil {
		return b.String()
	}
	if a.Evidence == EvidencePinned {
		line("evidence: pinned. These files are the user's, from the commit the session started at: %s", some(in.Pinned))
		if len(in.Replaced) > 0 {
			line("since then these were changed or removed, and the job did not see that: %s", some(in.Replaced))
		}
		if len(in.LeftOut) > 0 {
			line("since then these were added under the same patterns, and the job did not see them: %s", some(in.LeftOut))
		}
		line("That they were there does not show that each of them ran: the command and its output tell.")
		line("This is evidence against mistakes and edited tests, not proof against code written to deceive: the code runs in the same process as its tests.")
	} else {
		line("evidence: session. The session's own tests and build files ran, and it can edit them.")
	}
	line("files in the copy: %d", in.Files)
	for i := 4; i+3 < len(a.Toolchain); i += 4 {
		line("also there, read-only: %s", a.Toolchain[i+2])
	}
	if in.Masked > 0 {
		line("MASKED: %d secret-looking value(s) in %d file(s) were replaced in the copy, which can change the outcome", in.Masked, in.MaskedFiles)
	}
	for _, why := range slices.Sorted(maps.Keys(in.Omitted)) {
		line("left out of the copy: %d, %s", in.Omitted[why], why)
	}
	line("record: %s", j.Digest)
	return b.String()
}

// some names the first files of a list.
func some(files []string) string {
	const most = 20
	if len(files) == 0 {
		return "none"
	}
	var b strings.Builder
	for i, f := range files[:min(len(files), most)] {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%q", f)
	}
	if n := len(files) - most; n > 0 {
		fmt.Fprintf(&b, " and %d more", n)
	}
	return b.String()
}

// Checks tells what ran on a checkpoint: one receipt for each required task,
// the run that satisfies it if there is one, and apart from them the latest of
// the other runs. required names the tasks that a merge needs, where that is
// known; those that a job was recorded for are known from the jobs.
func Checks(jobs []*Job, checkpoint string, required ...string) string {
	type kind struct{ task, evidence, merge string }
	need, last := map[string]*Job{}, map[kind]*Job{}
	for _, name := range required {
		need[name] = nil
	}
	for _, j := range jobs {
		a := j.Action
		if a.Checkpoint != checkpoint || j.Result == nil && j.State != Lost && j.State != Unconfirmed {
			continue
		}
		last[kind{a.Task, a.Evidence, a.Merge}] = j
		if a.Merge == MergeRequired {
			if best := need[a.Task]; best == nil || best.State != Completed || j.State == Completed {
				need[a.Task] = j
			}
		}
	}
	var b strings.Builder
	receipt := func(j *Job) {
		for _, l := range strings.Split(strings.TrimSpace(j.Receipt()), "\n") {
			fmt.Fprintf(&b, "  %s\n", l)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(need)) {
		switch j := need[name]; {
		case j == nil:
			fmt.Fprintf(&b, "Required check %s: none on record for this checkpoint.\n", name)
		case j.State == Completed:
			fmt.Fprintf(&b, "Required check %s, satisfied on this checkpoint by:\n", name)
			receipt(j)
		default:
			fmt.Fprintf(&b, "Required check %s: NOT satisfied on this checkpoint. The latest attempt:\n", name)
			receipt(j)
		}
	}
	others := 0
	for _, j := range jobs {
		a := j.Action
		if last[kind{a.Task, a.Evidence, a.Merge}] != j || need[a.Task] == j {
			continue
		}
		if others++; others == 1 {
			b.WriteString("Other runs on this checkpoint, the latest of each task and kind of evidence:\n")
		}
		receipt(j)
	}
	if b.Len() == 0 {
		return "Checks: none on record for this checkpoint.\n"
	}
	return b.String()
}

// Gate is what the owner's tasks file asks of a merge.
type Gate struct {
	session  string
	required []*Task
}

// Gate reads what a merge of this session requires. A tasks file that cannot
// be read is an error: what it requires is then not known. One that the owner
// has not accepted requires what it says all the same; it can only refuse.
func (r *Runner) Gate(ctx context.Context, session string) (*Gate, error) {
	g := &Gate{session: session}
	data, _, err := r.Sessions.Base(ctx, session, TasksFile)
	if errors.Is(err, fs.ErrNotExist) {
		return g, nil
	}
	if err != nil {
		return nil, err
	}
	tasks, err := ParseTasks(data)
	if err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(tasks)) {
		if tasks[name].Required {
			g.required = append(g.required, tasks[name])
		}
	}
	return g, nil
}

// Requires names the tasks whose pinned runs a merge needs.
func (g *Gate) Requires() (names []string) {
	for _, t := range g.required {
		names = append(names, t.Name)
	}
	return names
}

// Check refuses a merge of this commit unless every required task has a
// completed pinned run on it, with the default arguments. Nothing else counts.
// The error names every task that misses one.
func (g *Gate) Check(store *Store, session, checkpoint string) error {
	if session != g.session {
		return errors.New("another session was opened meanwhile")
	}
	jobs, err := store.Of(session)
	if err != nil {
		return err
	}
	var missing []error
	for _, t := range g.required {
		argv, err := t.Command(nil)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(jobs, func(j *Job) bool {
			a := j.Action
			return j.State == Completed && a.Evidence == EvidencePinned && a.Merge == MergeRequired && a.Checkpoint == checkpoint &&
				a.Task == t.Name && a.TaskDigest == t.Digest() && slices.Equal(a.Argv[1:], argv[1:])
		}) {
			missing = append(missing, fmt.Errorf("the owner requires the pinned checks of the task %q, and they have not passed on checkpoint %s. Run it with run_task, pinned=true and no args", t.Name, checkpoint))
		}
	}
	return errors.Join(missing...)
}
