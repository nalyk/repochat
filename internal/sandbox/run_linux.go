//go:build amd64 || arm64

package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// The launcher has three processes: the supervisor, which is repochat itself;
// init, which is process 1 of the job's namespaces and builds its file system;
// and the job, which confines itself, checks that every layer took effect and
// then becomes the program. The last two are this same executable, started
// under these names (see init_linux.go).
const (
	initName = "repochat-sandbox-init"
	jobName  = "repochat-sandbox-job"
)

// request is what the supervisor sends to init, and init to the job.
type request struct {
	Spec  Spec
	Hosts map[string]string // the supervisor's namespaces, none of which the job may share
	Skip  string            // tests only: a layer to leave out, which has to be noticed
}

// report is one message on the status pipe.
type report struct {
	Layer, Error string // why nothing ran
	Starting     bool   // the next step is exec
	Running      bool   // exec succeeded; init says so
	Ended        bool
	Exit         int
	Signal       string
}

var namespaces = map[string]uintptr{
	"user": syscall.CLONE_NEWUSER, "mnt": syscall.CLONE_NEWNS, "pid": syscall.CLONE_NEWPID,
	"ipc": syscall.CLONE_NEWIPC, "uts": syscall.CLONE_NEWUTS, "net": syscall.CLONE_NEWNET,
	"cgroup": 0, // made by init, once it is in its cgroup
}

// skipLayer is a test seam; see request.Skip.
var skipLayer string

// jobID is the user and group of the job inside its user namespace. It is not
// 0, because programs take 0 to mean that nothing is refused to them.
const jobID = 1000

// Run runs one job and waits for it. An error means that the program did not
// start, except when the Result is not nil: then the job was lost, and how it
// ended is unknown.
func Run(ctx context.Context, s Spec) (*Result, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cg, err := newCgroup(s.Limits)
	if err != nil {
		return nil, layer("cgroup", err)
	}
	defer cg.remove()

	req := request{Spec: s, Hosts: map[string]string{}, Skip: skipLayer}
	var flags uintptr
	for name, flag := range namespaces {
		if req.Hosts[name], err = os.Readlink("/proc/self/ns/" + name); err != nil {
			return nil, layer(name+" namespace", err)
		}
		if name != skipLayer {
			flags |= flag
		}
	}

	var ours []*os.File // ends the children must not keep open
	closeAll := func(fs []*os.File) {
		for _, f := range fs {
			f.Close()
		}
	}
	defer func() { closeAll(ours) }()
	var theirs []*os.File
	pipe := func(childReads bool) (*os.File, error) {
		r, w, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		if childReads {
			r, w = w, r
		}
		ours, theirs = append(ours, r), append(theirs, w)
		return r, nil
	}
	stdin, err1 := pipe(true)
	output, err2 := pipe(false)
	reqw, err3 := pipe(true)
	status, err4 := pipe(false)
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		closeAll(theirs)
		return nil, err
	}
	stdin.Close()

	cmd := &exec.Cmd{
		Path: "/proc/self/exe", Args: []string{initName}, Env: []string{}, Dir: "/",
		Stdin: theirs[0], Stdout: theirs[1], Stderr: theirs[1], ExtraFiles: theirs[2:],
		SysProcAttr: &syscall.SysProcAttr{
			Cloneflags:  flags,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: jobID, HostID: os.Getuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: jobID, HostID: os.Getgid(), Size: 1}},
			AmbientCaps: []uintptr{capSetpcap, capNetAdmin, capSysAdmin}, // inside its own user namespace
			UseCgroupFD: true, CgroupFD: cg.fd(),
			Setsid:    true,
			Pdeathsig: syscall.SIGKILL,
		},
	}
	began := time.Now()
	startErr := make(chan error)
	waited := make(chan error, 1)
	go func() {
		// Pdeathsig follows the thread, so the thread has to outlive init.
		runtime.LockOSThread()
		err := cmd.Start()
		startErr <- err
		if err == nil {
			waited <- cmd.Wait()
		}
		runtime.UnlockOSThread()
	}()
	err = <-startErr
	closeAll(theirs)
	if err != nil {
		return nil, layer("namespaces", err)
	}

	kept := make(chan capture, 1)
	go func() { kept <- readCapped(output, s.Limits.Output) }()
	reports := make(chan report, 1)
	var notRecorded error // set before reports has anything
	go func() {
		reports <- readReports(status, func() {
			if s.OnStart != nil {
				if notRecorded = s.OnStart(); notRecorded != nil {
					cg.kill()
				}
			}
		})
	}()
	// The pipe stays open: init exits when it closes, with the whole job.
	sendErr := json.NewEncoder(reqw).Encode(req)

	res := &Result{}
	timer := time.NewTimer(s.Limits.Time)
	defer timer.Stop()
	if sendErr != nil {
		cg.kill()
	}
	select {
	case <-waited:
	case <-timer.C:
		res.TimedOut = true
		cg.kill()
		<-waited
	case <-ctx.Done():
		res.Cancelled = true
		cg.kill()
		<-waited
	}
	// Process 1 is gone, and the kernel has ended everything else in the
	// process namespace before saying so: both pipes are at their end.
	rep, out := <-reports, <-kept
	res.Elapsed = time.Since(began)
	res.Output, res.Dropped = out.kept, out.dropped
	res.OutOfMemory = cg.ranOutOfMemory()
	res.Started, res.Ended, res.ExitCode, res.Signal = rep.Starting, rep.Ended, rep.Exit, rep.Signal
	switch {
	case notRecorded != nil:
		res.Ended = false
		return res, fmt.Errorf("the job was stopped, because its start could not be recorded: %w", notRecorded)
	case rep.Error != "":
		return nil, &LayerError{rep.Layer, errors.New(rep.Error)}
	case !res.Started && res.OutOfMemory:
		return nil, errors.New("the job's files do not fit in its memory limit")
	case !res.Started && (res.TimedOut || res.Cancelled):
		return nil, errors.New("stopped before the program started")
	case !res.Started:
		return nil, fmt.Errorf("the launcher ended early: %s", strings.TrimSpace(string(tail(res.Output, 500))))
	case !rep.Ended && !res.TimedOut && !res.Cancelled && !res.OutOfMemory:
		return res, errors.New("the job was lost: it started, and how it ended is unknown")
	}
	return res, nil
}

func tail(b []byte, n int) []byte { return b[max(0, len(b)-n):] }

type capture struct {
	kept    []byte
	dropped int64
}

func readCapped(r io.Reader, limit int) (c capture) {
	c.kept, _ = io.ReadAll(io.LimitReader(r, int64(limit)))
	c.dropped, _ = io.Copy(io.Discard, r)
	return c
}

func readReports(r io.Reader, running func()) (all report) {
	dec := json.NewDecoder(r)
	for {
		var m report
		if dec.Decode(&m) != nil {
			return all
		}
		if m.Error != "" && all.Error == "" {
			all.Layer, all.Error = m.Layer, m.Error
		}
		all.Starting = all.Starting || m.Starting
		if m.Running {
			running()
		}
		if m.Ended {
			all.Ended, all.Exit, all.Signal = true, m.Exit, m.Signal
		}
	}
}
