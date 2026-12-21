//go:build amd64 || arm64

package sandbox

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const cgroupMount = "/sys/fs/cgroup"

// CgroupPrefix starts the name of every job's cgroup. The process id of its
// supervisor follows.
const CgroupPrefix = "repochat-job-"

// cgroup is the control group of one job. The job cannot reach it: no cgroup
// file system is mounted where it runs.
type cgroup struct {
	path string
	dir  *os.File
}

func newCgroup(l Limits) (*cgroup, error) {
	parent, err := delegated()
	if err != nil {
		return nil, err
	}
	sweep(parent)
	var id [8]byte
	rand.Read(id[:])
	c := &cgroup{path: filepath.Join(parent, fmt.Sprintf("%s%d-%x", CgroupPrefix, os.Getpid(), id))}
	if err := os.Mkdir(c.path, 0o755); err != nil {
		return nil, err
	}
	const period = 100000
	for _, set := range [][2]string{
		{"memory.max", strconv.FormatInt(l.Memory&^4095, 10)},
		{"memory.swap.max", "0"},
		{"memory.oom.group", "1"},
		{"pids.max", strconv.Itoa(l.PIDs)},
		{"cpu.max", fmt.Sprintf("%d %d", int(l.CPUs*period), period)},
	} {
		// Read back: a limit that did not take is a missing layer.
		if skipLayer != "limits" {
			err = os.WriteFile(filepath.Join(c.path, set[0]), []byte(set[1]), 0)
		}
		if err == nil {
			var got string
			if got, err = c.read(set[0]); err == nil && got != set[1] {
				err = fmt.Errorf("%s is %q, not %q", set[0], got, set[1])
			}
		}
		if err != nil {
			os.Remove(c.path)
			return nil, err
		}
	}
	if _, err := os.Stat(filepath.Join(c.path, "cgroup.kill")); err != nil {
		os.Remove(c.path)
		return nil, err
	}
	if c.dir, err = os.Open(c.path); err != nil {
		os.Remove(c.path)
		return nil, err
	}
	return c, nil
}

// delegated finds the nearest cgroup above this process in which this user may
// create others with memory, process and processor limits.
func delegated() (string, error) {
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return "", err
	}
	own, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "0::")
	if !ok || strings.Contains(own, "\n") {
		return "", errors.New("this system does not use cgroup v2 alone")
	}
	for dir := filepath.Dir(filepath.Join(cgroupMount, own)); within(dir, cgroupMount); dir = filepath.Dir(dir) {
		const write = 2
		if syscall.Access(dir, write) != nil || syscall.Access(filepath.Join(dir, "cgroup.procs"), write) != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, "cgroup.subtree_control"))
		if err != nil {
			return "", err
		}
		have := strings.Fields(string(b))
		if slices.Contains(have, "memory") && slices.Contains(have, "pids") && slices.Contains(have, "cpu") {
			return dir, nil
		}
	}
	return "", errors.New("no cgroup above this process is delegated to this user with the memory, pids and cpu controllers (systemd-run --user --scope starts a program in one)")
}

// sweep removes the empty cgroups of supervisors that were killed; their jobs
// died with them. The kernel refuses to remove one that is in use, and one
// that was made just now may belong to a job about to start.
func sweep(parent string) {
	left, _ := filepath.Glob(filepath.Join(parent, CgroupPrefix+"*"))
	for _, dir := range left {
		if fi, err := os.Stat(dir); err == nil && time.Since(fi.ModTime()) > time.Minute {
			os.Remove(dir)
		}
	}
}

func (c *cgroup) fd() int { return int(c.dir.Fd()) }

func (c *cgroup) read(name string) (string, error) {
	b, err := os.ReadFile(filepath.Join(c.path, name))
	return strings.TrimSpace(string(b)), err
}

func (c *cgroup) kill() {
	os.WriteFile(filepath.Join(c.path, "cgroup.kill"), []byte("1"), 0)
}

func (c *cgroup) ranOutOfMemory() bool {
	s, _ := c.read("memory.events")
	for line := range strings.Lines(s) {
		if n, ok := strings.CutPrefix(line, "oom_kill "); ok {
			return strings.TrimSpace(n) != "0"
		}
	}
	return false
}

func (c *cgroup) remove() {
	c.kill()
	c.dir.Close()
	for range 5000 { // the kernel frees the killed processes first
		if err := os.Remove(c.path); err == nil || errors.Is(err, os.ErrNotExist) {
			return
		}
		time.Sleep(time.Millisecond)
	}
}
