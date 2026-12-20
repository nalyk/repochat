// Package sandbox runs one untrusted command inside every isolation layer the
// execution design asks for, or not at all. There is no weaker mode.
//
// EXPERIMENTAL: the launcher is this project's own security code and has had
// no outside review. Nothing in repochat uses it yet.
//
// The design: docs/superpowers/specs/2026-12-20-isolated-execution-design.md.
package sandbox

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"time"
)

// Where a job finds its files.
const (
	WorkDir = "/work" // the writable copy of Spec.Work
	HomeDir = "/tmp/home"
)

// Spec is one job. Nothing of the host reaches it that is not named here.
type Spec struct {
	// Argv is the program, as an absolute path inside the job, and its
	// arguments. There is no shell and no search in PATH.
	Argv []string
	// Env is the whole environment.
	Env []string
	// Work is a host directory of regular files, directories and symbolic
	// links. The job gets a copy of it; nothing is written back.
	Work string
	// Dir is the working directory, relative to the copy.
	Dir string
	// ReadOnly are host directories the job sees, such as a toolchain.
	ReadOnly []Bind
	// Loopback gives the job a loopback interface of its own. No setting
	// gives it any other network.
	Loopback bool
	Limits   Limits
	// OnStart is called when the program is seen to run. Run ends the job if
	// it returns an error, and reports the job as lost.
	OnStart func() error `json:"-"`
}

// Bind shows the host directory Host at the absolute path Job, read-only.
type Bind struct{ Host, Job string }

// Limits all have to be set.
type Limits struct {
	Memory int64         // bytes, the job's files included; swap is off
	Disk   int64         // bytes, for the work directory and for /tmp, each
	Inodes int64         // files, for each of the two
	PIDs   int           // processes and threads, about ten of the launcher's included
	CPUs   float64       // processors' worth of time
	Time   time.Duration // wall clock
	Output int           // bytes of output kept
}

// Result is how a job ended.
type Result struct {
	// Started is false when the program certainly did not run. It is true
	// from the moment the launcher was about to hand over to it.
	Started bool
	// Ended is true when the program's end was seen. ExitCode and Signal say
	// nothing without it.
	Ended       bool
	ExitCode    int    // when the program exited by itself
	Signal      string // when a signal ended it
	TimedOut    bool
	Cancelled   bool
	OutOfMemory bool
	Output      []byte // standard output and error, in the order written
	Dropped     int64  // bytes of output past the limit
	Elapsed     time.Duration
}

// OK reports whether the program ran to its end and exited with 0.
func (r *Result) OK() bool {
	return r.Started && r.Ended && r.ExitCode == 0 && r.Signal == "" && !r.TimedOut && !r.Cancelled && !r.OutOfMemory
}

// LayerError names the isolation layer that could not be set up or did not
// take effect. Nothing ran.
type LayerError struct {
	Layer string
	Err   error
}

func (e *LayerError) Error() string { return "isolation layer " + e.Layer + ": " + e.Err.Error() }
func (e *LayerError) Unwrap() error { return e.Err }

func layer(name string, err error) error {
	if err == nil {
		return nil
	}
	return &LayerError{name, err}
}

func (s *Spec) validate() error {
	if len(s.Argv) == 0 || !cleanAbs(s.Argv[0]) {
		return errors.New("the program must be an absolute path inside the job")
	}
	for _, a := range append(append([]string{}, s.Argv...), s.Env...) {
		if strings.ContainsRune(a, 0) {
			return errors.New("an argument or variable holds a NUL byte")
		}
	}
	for _, e := range s.Env {
		if i := strings.IndexByte(e, '='); i < 1 {
			return fmt.Errorf("environment entry %q is not NAME=value", e)
		}
	}
	if !path.IsAbs(s.Work) {
		return errors.New("the work directory must be an absolute host path")
	}
	if d := path.Join(WorkDir, s.Dir); path.IsAbs(s.Dir) || d != WorkDir && !strings.HasPrefix(d, WorkDir+"/") {
		return fmt.Errorf("the directory %q is outside the work directory", s.Dir)
	}
	taken := []string{"/proc", "/dev", WorkDir, "/tmp", "/" + oldRoot, "/" + canary}
	for _, b := range s.ReadOnly {
		if !path.IsAbs(b.Host) || !cleanAbs(b.Job) || b.Job == "/" {
			return fmt.Errorf("bad read-only directory %q at %q", b.Host, b.Job)
		}
		for _, t := range taken {
			if within(b.Job, t) || within(t, b.Job) {
				return fmt.Errorf("%s overlaps %s", b.Job, t)
			}
		}
		taken = append(taken, b.Job)
	}
	l := s.Limits
	if l.Memory <= 0 || l.Disk <= 0 || l.Inodes <= 0 || l.PIDs <= 0 || l.CPUs < 0.01 || l.Time <= 0 || l.Output <= 0 {
		return errors.New("every limit must be set")
	}
	return nil
}

func cleanAbs(p string) bool { return path.IsAbs(p) && path.Clean(p) == p }

func within(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }

const (
	oldRoot = ".old"
	canary  = ".denied" // a file no Landlock rule covers
)
