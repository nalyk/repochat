package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// cut waits until an edit of the run is on disk, then kills pid and everything
// it started. The edit has landed and, with luck, its confirmation has not been
// sent: the operator checks that. It returns what it saw.
func cut(ctx context.Context, r *Run, t *Task, pid int) (string, error) {
	if pid <= 1 || pid == os.Getpid() || pid == os.Getppid() {
		return "", fmt.Errorf("-pid %d is not a participant's process", pid)
	}
	seen, err := landed(r, t)
	if err != nil {
		return "", err
	}
	if seen != "" {
		return "", fmt.Errorf("an edit is there already: %s", seen)
	}
	procs, err := processTree(pid)
	if err != nil {
		return "", err
	}
	if slices.Contains(procs, os.Getpid()) {
		return "", fmt.Errorf("-pid %d started this command; it would kill itself", pid)
	}
	for listed := time.Now(); ; time.Sleep(200 * time.Microsecond) {
		if seen, err = landed(r, t); err != nil {
			return "", err
		}
		if seen != "" {
			break
		}
		if ctx.Err() != nil {
			return "", errors.New("stopped before any edit landed")
		}
		if time.Since(listed) > 250*time.Millisecond {
			if procs, err = processTree(pid); err != nil {
				return "", err
			}
			listed = time.Now()
		}
	}
	// Freeze before killing. The known ones stop at once, since listing takes
	// longer than an answer. Frozen, they keep their children, so the ones
	// started since the last listing can still be found.
	if err := signalAll(procs, syscall.SIGSTOP); err != nil {
		return "", err
	}
	for {
		now, err := processTree(pid)
		if err != nil {
			return "", errors.Join(err, signalAll(procs, syscall.SIGKILL))
		}
		fresh := slices.DeleteFunc(now, func(p int) bool { return slices.Contains(procs, p) })
		if len(fresh) == 0 {
			break
		}
		procs = append(procs, fresh...)
		if err := signalAll(fresh, syscall.SIGSTOP); err != nil {
			return "", errors.Join(err, signalAll(procs, syscall.SIGKILL))
		}
	}
	if err := signalAll(procs, syscall.SIGKILL); err != nil {
		return "", err
	}
	return "the connection was cut after this was on disk: " + seen, nil
}

func signalAll(pids []int, sig syscall.Signal) error {
	for _, p := range pids {
		if err := syscall.Kill(p, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("%v to process %d: %w", sig, p, err)
		}
	}
	return nil
}

// processTree returns pid and its descendants, children first: they hold the
// connection, and a parent must not see one die and answer for it.
func processTree(pid int) ([]int, error) {
	out, err := exec.Command("ps", "-A", "-o", "pid=,ppid=").Output()
	if err != nil {
		return nil, fmt.Errorf("ps: %w", err)
	}
	children := map[int][]int{}
	found := false
	for line := range strings.Lines(string(out)) {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		p, err1 := strconv.Atoi(f[0])
		pp, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			continue
		}
		children[pp] = append(children[pp], p)
		found = found || p == pid
	}
	if !found {
		return nil, fmt.Errorf("process %d is not running", pid)
	}
	tree := []int{pid}
	for i := 0; i < len(tree); i++ {
		tree = append(tree, children[tree[i]]...)
	}
	slices.Reverse(tree)
	return tree, nil
}

// landed names the first sign of an edit: a repochat session branch past the
// start commit, or an expected file that differs in the checkout. It reads
// files only, since running git would take longer than an answer does.
func landed(r *Run, t *Task) (string, error) {
	repo := filepath.Join(r.dir, "repo")
	refs := filepath.Join(repo, ".git", "refs", "heads", "repochat")
	var seen string
	err := filepath.WalkDir(refs, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(p, ".lock") {
			return err
		}
		b, err := os.ReadFile(p)
		if id := strings.TrimSpace(string(b)); err == nil && len(id) == len(r.Commit) && id != r.Commit {
			seen = "checkpoint " + id[:12] + " on repochat/" + filepath.Base(p)
			return fs.SkipAll
		}
		return err
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if seen != "" {
		return seen, nil
	}
	for _, rel := range t.Grade.Changed {
		now, err := os.ReadFile(filepath.Join(repo, rel))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if !bytes.Equal(now, t.start[rel]) {
			return "a change to " + rel, nil
		}
	}
	return "", nil
}
