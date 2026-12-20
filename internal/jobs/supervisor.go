package jobs

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nalyk/repochat/internal/repo"
)

// Supervisor starts the jobs of one repochat process once the owner has
// approved them, and ends them with the process.
type Supervisor struct {
	*Runner
	// Report, when set, is told of a job that waits for the owner, and again
	// when it has ended.
	Report func(*Job)

	ctx  context.Context
	stop context.CancelFunc
	wg   sync.WaitGroup

	mu       sync.Mutex
	attended map[string]bool // job IDs

	checking sync.Mutex
	works    map[string]bool // programs that Check has seen to work
}

// NewSupervisor returns a Supervisor that Close has to end.
func NewSupervisor(r *Runner, report func(*Job)) *Supervisor {
	ctx, stop := context.WithCancel(context.Background())
	return &Supervisor{Runner: r, Report: report, ctx: ctx, stop: stop, attended: map[string]bool{}, works: map[string]bool{}}
}

// Close cancels what runs here and waits until it has ended. A job that still
// waits for the owner stays as it is.
func (v *Supervisor) Close() {
	v.mu.Lock()
	v.stop()
	v.mu.Unlock()
	v.wg.Wait()
}

const pollEvery = 200 * time.Millisecond

// Attend starts the job as soon as it is approved. Doing it again, here or in
// another process, changes nothing: an approval is spent once.
func (v *Supervisor) Attend(j *Job) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.attended[j.ID] || !j.State.Active() || v.ctx.Err() != nil {
		return
	}
	v.attended[j.ID] = true
	if v.Report != nil && j.State == Waiting {
		v.Report(j)
	}
	v.wg.Go(func() {
		j := v.follow(j)
		v.mu.Lock()
		delete(v.attended, j.ID)
		v.mu.Unlock()
		if v.Report != nil && !j.State.Active() {
			v.Report(j)
		}
	})
}

// follow returns the job as it was last seen.
func (v *Supervisor) follow(j *Job) *Job {
	for failed := 0; v.ctx.Err() == nil; {
		now, err := v.Store.Find(j.Session, j.ID)
		if err != nil {
			if failed++; failed == 50 { // 10 s: it is damaged or gone, and job_status says so
				return j
			}
			pause(v.ctx, pollEvery)
			continue
		}
		j, failed = now, 0
		if j.State == Approved {
			if ended, err := v.Launch(v.ctx, j.Session, j.ID); err == nil {
				return ended
			} else if v.ctx.Err() == nil {
				if v.Store.Refuse(j.Session, j.ID, "it was approved and could not start: "+err.Error()) != nil {
					return j
				}
			}
			continue
		}
		if !j.State.Active() {
			return j
		}
		pause(v.ctx, pollEvery)
	}
	return j
}

// Resume attends the jobs of the open session that an earlier process left
// waiting or approved.
func (v *Supervisor) Resume(ctx context.Context) error {
	info, err := v.Sessions.Current(ctx)
	if errors.Is(err, repo.ErrNoSession) {
		return nil
	}
	if err != nil {
		return err
	}
	list, err := v.Store.Of(info.SessionID)
	if err != nil {
		return err
	}
	for _, j := range list {
		v.Attend(j)
	}
	return nil
}

func pause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// Wait returns the job once it has ended or the time is up, whichever comes
// first.
func (v *Supervisor) Wait(ctx context.Context, session, id string, until time.Time) (*Job, error) {
	for {
		j, err := v.Store.Find(session, id)
		if err != nil || !j.State.Active() || !time.Now().Before(until) || ctx.Err() != nil {
			return j, err
		}
		v.Attend(j)
		pause(ctx, pollEvery)
	}
}

// Works is Check, done once for a program that works.
func (v *Supervisor) Works(ctx context.Context, program string) error {
	v.checking.Lock()
	defer v.checking.Unlock()
	if v.works[program] {
		return nil
	}
	err := v.Check(ctx, program)
	v.works[program] = err == nil
	return err
}

// Request is Runner.Request for a machine on which the job could run: the
// owner is not asked to approve one that could not.
func (v *Supervisor) Request(ctx context.Context, ask Ask) (*Job, error) {
	tasks, err := v.Tasks(ctx, ask.Session)
	if err == nil && tasks[ask.Task] != nil {
		if err := v.Works(ctx, tasks[ask.Task].Argv[0]); err != nil {
			return nil, &CannotRunError{err}
		}
	}
	return v.Runner.Request(ctx, ask)
}

// CannotRunError says why this machine runs no jobs.
type CannotRunError struct{ Err error }

func (e *CannotRunError) Error() string {
	return "isolated execution does not work on this computer, so nothing was run: " + e.Err.Error() + ". `repochat doctor` checks it"
}
func (e *CannotRunError) Unwrap() error { return e.Err }
