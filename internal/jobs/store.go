package jobs

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Lifetime is how long a request waits for an answer, and how long an
// approval waits for its job.
const Lifetime = 10 * time.Minute

// State is where a job stands.
type State string

// The states of a job. Completed means that the program exited with 0 and
// nothing more. Unconfirmed: the approval was spent and no start was recorded,
// so the job may or may not have run. Lost: it ran and its end is unknown.
const (
	Waiting     State = "waiting"
	Approved    State = "approved"
	Denied      State = "denied"
	Expired     State = "expired"
	Spent       State = "spent"
	Running     State = "running"
	Completed   State = "completed"
	Failed      State = "failed"
	TimedOut    State = "timed_out"
	Cancelled   State = "cancelled"
	Lost        State = "lost"
	Unconfirmed State = "unconfirmed"
)

// Active reports whether the job can still run or is running.
func (s State) Active() bool {
	return s == Waiting || s == Approved || s == Spent || s == Running
}

// Store keeps jobs under the state directory, as
// jobs/<session ID>/<job ID>/. A job never changes a file: each step of its
// life creates one that must not exist yet, and its state is read from which
// files are there. Only Prune deletes them, long after their session ended.
type Store struct {
	dir  string
	now  func() time.Time
	boot func() (id string, up time.Duration, err error)
}

// moment is a point in time on two clocks: the wall clock, and the time since
// this start of the computer, which nobody can set back.
type moment struct {
	Wall time.Time
	Boot string
	Up   time.Duration
}

func (s *Store) moment() (moment, error) {
	id, up, err := s.boot()
	return moment{s.now().UTC(), id, up}, err
}

// valid reports whether less than Lifetime has passed since m, on both clocks.
func (s *Store) valid(m moment) (bool, error) {
	now, err := s.moment()
	wall, up := now.Wall.Sub(m.Wall), now.Up-m.Up
	return err == nil && now.Boot == m.Boot && wall >= 0 && wall < Lifetime && up >= 0 && up < Lifetime, err
}

const (
	actionFile   = "action"   // the record's bytes
	requestFile  = "request"  // asked for by the model
	approvedFile = "approved" // the owner said yes
	deniedFile   = "denied"   // the owner said no, it was cancelled, or the session ended
	cancelFile   = "cancel"   // a running job is to stop
	spentFile    = "spent"    // a supervisor took the approval
	runningFile  = "running"  // the program started
	outputFile   = "output"   // what it printed, masked
	resultFile   = "result"   // its end was seen
	aliveFile    = "alive"    // locked while its supervisor lives
	lockFile     = "lock"     // serializes the steps of one session
	closedFile   = "closed"   // the session ended
)

// Job is one request and what became of it.
type Job struct {
	ID, Session string
	Operation   string
	Digest      string // of the record's bytes
	Created     time.Time
	State       State
	Result      *Result // once its end is known
	Action      *Action
	Ask         Ask
	Inputs      Inputs // as they were when it was asked for
	Why         string // Denied: the reason
	// Modules from the module cache that the job can read, for the owner's
	// terminal. They stay out of everything that ChatGPT gets.
	Modules []string
}

// Ask is what the model asked for. It decides nothing: the record is built
// from it once for the owner, and again before the start to compare.
type Ask struct {
	Session, Checkpoint string
	Operation, Task     string
	Args                map[string][]string
	Pinned              bool // run it with the owner's pinned files
}

// Code is the short name the owner types.
func (j *Job) Code() string { return j.ID[:8] }

// Result is what the supervisor saw at the end.
type Result struct {
	State   State // Completed, Failed, TimedOut or Cancelled
	Started bool
	Exited  bool // by itself: Exit says nothing about any other end
	Exit    int
	Detail  string `json:",omitempty"` // a signal, or why it could not start
	Ended   time.Time

	Elapsed     time.Duration
	Dropped     int64 // bytes of output past the limit
	OutputMasks int   // values masked in the output
	Inputs      Inputs
}

// Inputs say what the job's files were, apart from the checkpoint itself.
type Inputs struct {
	Files, Masked, MaskedFiles int
	Omitted                    map[string]int // reason → files left out
	// For pinned evidence: the owner's files, those among them that the
	// session had changed or removed, and those it had added under the same
	// patterns, which the job did not see.
	Pinned, Replaced, LeftOut []string
}

type request struct {
	Ask
	Inputs  Inputs
	Modules []string `json:",omitempty"`
	Digest  string
	Created moment
}

type answer struct {
	Digest string
	At     moment
	Why    string `json:",omitempty"`
}

type spending struct {
	Digest, Job string
	PID         int
	At          time.Time
}

var idRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// step is a test seam, called around everything that reaches the disk.
var step = func(string) {}

// Open prepares the store. It refuses a filesystem on which an approval
// could be spent twice.
func Open(stateDir string) (*Store, error) {
	s := &Store{dir: filepath.Join(stateDir, "jobs"), now: time.Now, boot: bootClock}
	if err := s.mkdir(s.dir); err != nil {
		return nil, err
	}
	if err := checkFilesystem(s.dir); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) mkdir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err == nil {
		return syncDir(filepath.Dir(dir))
	} else if !errors.Is(err, fs.ErrExist) {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s is not a directory of the owner alone", dir)
	}
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// create makes dir/name with all of data, durably, or fails with
// fs.ErrExist when the name is taken. A hard link is as exclusive as O_EXCL
// and never shows a file that is half written.
func create(dir, name string, data []byte) error {
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	step(name + ": write")
	if _, err := f.Write(data); err != nil {
		return err
	}
	step(name + ": flush")
	if err := f.Sync(); err != nil {
		return err
	}
	step(name + ": create")
	if err := os.Link(f.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	step(name + ": flush directory")
	if err := syncDir(dir); err != nil {
		return err
	}
	step(name + ": done")
	return nil
}

func createJSON(dir, name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return create(dir, name, b)
}

func read(dir, name string) ([]byte, error) {
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// readJSON reads a step's file into v. It reports false when there is none;
// one that cannot be read is an error, never a missing step.
func readJSON(dir, name string, v any) (bool, error) {
	b, err := read(dir, name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err == nil {
		err = json.Unmarshal(b, v)
	}
	if err != nil {
		return false, fmt.Errorf("the job's %s file: %w", name, err)
	}
	return true, nil
}

func exists(dir, name string) (bool, error) {
	_, err := os.Lstat(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func flock(path string, how int) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), how)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// session returns the directory of an open session, locked.
func (s *Store) session(id string) (dir string, unlock func(), err error) {
	if !idRe.MatchString(id) {
		return "", nil, errors.New("this session has no full session_id; finish or abandon it and start a new one")
	}
	dir = filepath.Join(s.dir, id)
	if err := s.mkdir(dir); err != nil {
		return "", nil, err
	}
	f, err := flock(filepath.Join(dir, lockFile), syscall.LOCK_EX)
	if err != nil {
		return "", nil, err
	}
	return dir, func() { f.Close() }, nil
}

func (s *Store) open(id string) (dir string, unlock func(), err error) {
	dir, unlock, err = s.session(id)
	if err != nil {
		return "", nil, err
	}
	closed, err := exists(dir, closedFile)
	if err == nil && closed {
		err = errors.New("the session has ended")
	}
	if err != nil {
		unlock()
		return "", nil, err
	}
	return dir, unlock, nil
}

// Request stores what the model asks for, to wait for the owner. The same
// operation with the same record returns the job it made before.
func (s *Store) Request(ask Ask, a *Action, in Inputs, modules ...string) (*Job, error) {
	operation := ask.Operation
	if err := a.complete(); err != nil {
		return nil, err
	}
	if operation == "" || len(operation) > 200 {
		return nil, errors.New("operation_id needs 1 to 200 bytes")
	}
	dir, unlock, err := s.open(a.SessionID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	record := a.Encode()
	jobs, err := s.jobs(a.SessionID)
	if err != nil {
		return nil, err
	}
	for _, j := range jobs {
		if j.Operation == operation {
			if j.Digest != digest(record) {
				return nil, fmt.Errorf("operation_id %q was used for another action, job %s", operation, j.ID)
			}
			return j, nil
		}
	}
	for _, j := range jobs {
		if j.State.Active() {
			return nil, fmt.Errorf("job %s of this session is %s; one job at a time", j.ID, j.State)
		}
	}
	var b [16]byte
	rand.Read(b[:])
	id := hex.EncodeToString(b[:])
	jobDir := filepath.Join(dir, id)
	if err := s.mkdir(jobDir); err != nil {
		return nil, err
	}
	if err := create(jobDir, actionFile, record); err != nil {
		return nil, err
	}
	now, err := s.moment()
	if err != nil {
		return nil, err
	}
	if err := createJSON(jobDir, requestFile, request{ask, in, modules, digest(record), now}); err != nil {
		return nil, err
	}
	return s.load(a.SessionID, id)
}

// jobs lists a session's jobs, oldest first. A directory without a request
// is one whose creation was cut short, and is not a job.
func (s *Store) jobs(session string) ([]*Job, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir, session))
	if err != nil {
		return nil, err
	}
	var jobs []*Job
	for _, e := range entries {
		if !idRe.MatchString(e.Name()) {
			continue
		}
		if ok, err := exists(filepath.Join(s.dir, session, e.Name()), requestFile); err != nil {
			return nil, err
		} else if !ok {
			continue
		}
		j, err := s.load(session, e.Name())
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	slices.SortStableFunc(jobs, func(a, b *Job) int { return a.Created.Compare(b.Created) })
	return jobs, nil
}

// Of returns the jobs of one session, oldest first.
func (s *Store) Of(session string) ([]*Job, error) {
	if !idRe.MatchString(session) {
		return nil, nil // a session from before there were such names has none
	}
	jobs, err := s.jobs(session)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return jobs, err
}

// List returns every job, by session and then by age.
func (s *Store) List() ([]*Job, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var all []*Job
	for _, e := range entries {
		if idRe.MatchString(e.Name()) {
			jobs, err := s.jobs(e.Name())
			if err != nil {
				return nil, err
			}
			all = append(all, jobs...)
		}
	}
	return all, nil
}

// Find returns the job of a session, by its full ID.
func (s *Store) Find(session, id string) (*Job, error) {
	if !idRe.MatchString(session) || !idRe.MatchString(id) {
		return nil, errors.New("no such job")
	}
	if ok, err := exists(filepath.Join(s.dir, session, id), requestFile); err != nil {
		return nil, err
	} else if !ok {
		return nil, errors.New("no such job in this session")
	}
	return s.load(session, id)
}

func (s *Store) load(session, id string) (*Job, error) {
	dir := filepath.Join(s.dir, session, id)
	var r request
	if ok, err := readJSON(dir, requestFile, &r); err != nil || !ok {
		return nil, errors.Join(err, fmt.Errorf("job %s cannot be read", id))
	}
	record, err := read(dir, actionFile)
	if err != nil {
		return nil, err
	}
	if digest(record) != r.Digest {
		return nil, fmt.Errorf("the record of job %s is not the one that was requested", id)
	}
	a, err := DecodeAction(record)
	if err != nil {
		return nil, err
	}
	if a.SessionID != session {
		return nil, fmt.Errorf("the record of job %s belongs to another session", id)
	}
	j := &Job{ID: id, Session: session, Operation: r.Operation, Digest: r.Digest, Created: r.Created.Wall, Action: a, Ask: r.Ask, Inputs: r.Inputs, Modules: r.Modules}
	return j, s.state(dir, j, r.Created)
}

// state reads how far the job came.
func (s *Store) state(dir string, j *Job, since moment) error {
	ended := func() (bool, error) {
		var r Result
		ok, err := readJSON(dir, resultFile, &r)
		if ok {
			switch r.State {
			case Completed, Failed, TimedOut, Cancelled:
				j.State, j.Result = r.State, &r
			default:
				return false, fmt.Errorf("the result of job %s is not one", j.ID)
			}
		}
		return ok, err
	}
	if ok, err := ended(); ok || err != nil {
		return err
	}
	if spent, err := exists(dir, spentFile); err != nil {
		return err
	} else if spent {
		alive := false
		f, err := flock(filepath.Join(dir, aliveFile), syscall.LOCK_SH|syscall.LOCK_NB)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			alive = true
		} else if err != nil {
			return err
		} else {
			f.Close()
			// It may have ended between the two looks.
			if ok, err := ended(); ok || err != nil {
				return err
			}
		}
		started, err := exists(dir, runningFile)
		if err != nil {
			return err
		}
		switch {
		case alive && started:
			j.State = Running
		case alive:
			j.State = Spent
		case started:
			j.State = Lost
		default:
			j.State = Unconfirmed
		}
		return nil
	}
	var a answer
	if denied, err := readJSON(dir, deniedFile, &a); err != nil {
		return err
	} else if denied {
		j.State, j.Why = Denied, a.Why
		return nil
	}
	ok, err := readJSON(dir, approvedFile, &a)
	if err != nil {
		return err
	}
	j.State = Waiting
	if ok {
		if a.Digest != j.Digest {
			return fmt.Errorf("the approval of job %s is for another record", j.ID)
		}
		since = a.At
		j.State = Approved
	}
	valid, err := s.valid(since)
	if !valid {
		j.State = Expired
	}
	return err
}

// Answer stores the owner's answer to the record with the given digest, which
// is the one they were shown.
func (s *Store) Answer(session, id, shown string, yes bool) error {
	_, unlock, err := s.open(session)
	if err != nil {
		return err
	}
	defer unlock()
	j, err := s.Find(session, id)
	if err != nil {
		return err
	}
	if j.State != Waiting {
		return fmt.Errorf("job %s is %s; there is nothing to answer", j.Code(), j.State)
	}
	if shown != j.Digest {
		return fmt.Errorf("job %s is not the one that was shown", j.Code())
	}
	dir := filepath.Join(s.dir, session, id)
	now, err := s.moment()
	if err != nil {
		return err
	}
	if !yes {
		return createJSON(dir, deniedFile, answer{shown, now, "the owner said no"})
	}
	return createJSON(dir, approvedFile, answer{Digest: shown, At: now})
}

// Refuse gives up an approved job that cannot start any more. It leaves alone
// one that another supervisor has taken since.
func (s *Store) Refuse(session, id, why string) error {
	_, unlock, err := s.session(session)
	if err != nil {
		return err
	}
	defer unlock()
	j, err := s.Find(session, id)
	if err != nil || j.State != Approved {
		return err
	}
	return createJSON(filepath.Join(s.dir, session, id), deniedFile, answer{Digest: j.Digest, Why: why})
}

// Claim is a spent approval. It lets its holder start one job.
type Claim struct {
	Action *Action // decoded from the approved bytes; launch from nothing else
	dir    string
	alive  *os.File
	now    func() time.Time
}

// Spend uses up an approval. present is the record as it would be built now;
// any difference refuses the launch, and the approval stays unspent. Once
// Spend has begun to write, the approval is gone whatever happens next.
func (s *Store) Spend(session, id string, present *Action) (*Claim, error) {
	_, unlock, err := s.open(session)
	if err != nil {
		return nil, err
	}
	defer unlock()
	j, err := s.Find(session, id)
	if err != nil {
		return nil, err
	}
	if j.State != Approved {
		return nil, fmt.Errorf("job %s is %s and cannot start", j.ID, j.State)
	}
	if d := j.Action.Differences(present); d != nil {
		return nil, fmt.Errorf("changed since the owner approved it: %s; ask again", strings.Join(d, ", "))
	}
	dir := filepath.Join(s.dir, session, id)
	alive, err := flock(filepath.Join(dir, aliveFile), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		return nil, fmt.Errorf("job %s has a supervisor: %w", j.ID, err)
	}
	if err := createJSON(dir, spentFile, spending{j.Digest, j.ID, os.Getpid(), s.now().UTC()}); err != nil {
		alive.Close()
		return nil, fmt.Errorf("the approval could not be spent: %w", err)
	}
	return &Claim{Action: j.Action, dir: dir, alive: alive, now: s.now}, nil
}

// Started records that the program runs.
func (c *Claim) Started() error {
	return createJSON(c.dir, runningFile, spending{At: c.now().UTC(), PID: os.Getpid()})
}

// Finish records the end that was seen.
func (c *Claim) Finish(r Result) error {
	started, err := exists(c.dir, runningFile)
	if err != nil {
		return err
	}
	if r.State == Completed && (!started || !r.Exited || r.Exit != 0) {
		return errors.New("only a program that was seen to start and exit with 0 has completed")
	}
	r.Ended = c.now().UTC()
	return createJSON(c.dir, resultFile, r)
}

// Close gives up the claim. A job without a result is lost or unconfirmed
// from here on.
func (c *Claim) Close() error { return c.alive.Close() }

// CloseSession ends a session: what waits is denied, approvals are void and
// nothing new is accepted. It returns the jobs that still run, for the caller
// to stop.
func (s *Store) CloseSession(id string) ([]*Job, error) {
	dir, unlock, err := s.session(id)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := create(dir, closedFile, nil); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	jobs, err := s.jobs(id)
	if err != nil {
		return nil, err
	}
	var running []*Job
	for _, j := range jobs {
		switch j.State {
		case Waiting, Approved:
			err := createJSON(filepath.Join(dir, j.ID), deniedFile, answer{Digest: j.Digest, Why: "the session ended"})
			if err != nil {
				return nil, err
			}
		case Spent, Running:
			if err := s.stop(filepath.Join(dir, j.ID)); err != nil {
				return nil, err
			}
			running = append(running, j)
		}
	}
	return running, nil
}

// EndSession is CloseSession for whoever does not know whether the session
// had jobs: one without any leaves nothing behind.
func (s *Store) EndSession(id string) error {
	if jobs, err := s.Of(id); err != nil || len(jobs) == 0 {
		return err
	}
	_, err := s.CloseSession(id)
	return err
}

// Prune removes the jobs of sessions that ended before the given time.
// Nothing can start in them any more: their approvals were void from then on.
func (s *Store) Prune(before time.Time) error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		dir := filepath.Join(s.dir, e.Name())
		if !idRe.MatchString(e.Name()) {
			continue
		}
		fi, err := os.Lstat(filepath.Join(dir, closedFile))
		if err != nil || !fi.ModTime().Before(before) {
			continue
		}
		jobs, err := s.jobs(e.Name())
		if err != nil || slices.ContainsFunc(jobs, func(j *Job) bool { return j.State.Active() }) {
			continue
		}
		// The sign that it ended goes last, so that a cut-off removal
		// leaves nothing that could be started.
		rest, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, r := range rest {
			if r.Name() != closedFile {
				err = errors.Join(err, os.RemoveAll(filepath.Join(dir, r.Name())))
			}
		}
		if err = errors.Join(err, os.RemoveAll(dir)); err != nil {
			return err
		}
	}
	return s.pruneModules(before)
}

// stop asks the job's supervisor to end it.
func (s *Store) stop(dir string) error {
	if err := create(dir, cancelFile, nil); !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

// Cancel denies a job that has not started, and has one that has stopped by
// its supervisor. It returns before that happens.
func (s *Store) Cancel(session, id string) (*Job, error) {
	_, unlock, err := s.session(session)
	if err != nil {
		return nil, err
	}
	defer unlock()
	j, err := s.Find(session, id)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(s.dir, session, id)
	switch j.State {
	case Waiting, Approved:
		err = createJSON(dir, deniedFile, answer{Digest: j.Digest, Why: "it was cancelled"})
	case Spent, Running:
		err = s.stop(dir)
	}
	if err != nil {
		return nil, err
	}
	return s.Find(session, id)
}

// Output returns what a job printed, masked as files are.
func (s *Store) Output(session, id string) ([]byte, error) {
	j, err := s.Find(session, id)
	if err != nil {
		return nil, err
	}
	if j.Result == nil {
		return nil, fmt.Errorf("job %s is %s and has no output to show", id, j.State)
	}
	b, err := read(filepath.Join(s.dir, session, id), outputFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

// Accept stores that the owner accepted this content of a repository's tasks
// file. It takes the place of what was accepted before.
func (s *Store) Accept(repoID string, tasks []byte) error {
	dir, name, err := s.accepted(repoID)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := f.WriteString(digest(tasks)); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	return syncDir(dir)
}

// Revoke forgets what was accepted for a repository.
func (s *Store) Revoke(repoID string) error {
	dir, name, err := s.accepted(repoID)
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return syncDir(dir)
}

// Accepted reports whether this is the content the owner accepted.
func (s *Store) Accepted(repoID string, tasks []byte) (bool, error) {
	dir, name, err := s.accepted(repoID)
	if err != nil {
		return false, err
	}
	b, err := read(dir, name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil && string(b) == digest(tasks), err
}

var repoIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func (s *Store) accepted(repoID string) (dir, name string, err error) {
	if !repoIDRe.MatchString(repoID) {
		return "", "", errors.New("this repository has no usable ID")
	}
	dir = filepath.Join(s.dir, "accepted")
	return dir, repoID, s.mkdir(dir)
}
