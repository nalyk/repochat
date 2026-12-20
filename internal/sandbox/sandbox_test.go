//go:build linux && (amd64 || arm64)

package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// The tests start hostile programs through the real launcher. Where one says
// that something is refused, the same probe first succeeds without it:
// otherwise the refusal would prove nothing.

var probe string // testdata/probe, built

func TestMain(m *testing.M) {
	if os.Getenv("SANDBOX_TEST_SUPERVISOR") != "" {
		// For TestSupervisorKilled: a supervisor of its own.
		_, err := Run(context.Background(), spec(os.Args[1], os.Args[2], "sleep", os.Args[3]))
		fmt.Println(err)
		os.Exit(1)
	}
	os.Exit(func() int {
		dir, err := os.MkdirTemp("", "sandbox-probe-")
		if err != nil {
			panic(err)
		}
		defer os.RemoveAll(dir)
		cmd := exec.Command("go", "build", "-o", dir+"/probe", "./testdata/probe")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			panic(string(out))
		}
		probe = dir + "/probe"
		return m.Run()
	}())
}

// need fails the test where isolation does not work, and skips it on a
// developer's machine. REPOCHAT_REQUIRE_SANDBOX is set where that must fail.
func need(t *testing.T) {
	t.Helper()
	_, err := Run(context.Background(), spec(probe, t.TempDir(), "nothing"))
	if err == nil {
		return
	}
	if os.Getenv("REPOCHAT_REQUIRE_SANDBOX") == "" && os.Getenv("CI") == "" {
		t.Skipf("NOT TESTED, isolated execution does not work here: %v", err)
	}
	t.Fatalf("isolated execution does not work here: %v", err)
}

func spec(probe, work string, args ...string) Spec {
	return Spec{
		Argv:     append([]string{"/probe/probe"}, args...),
		Env:      []string{"HOME=" + HomeDir},
		Work:     work,
		ReadOnly: []Bind{{filepath.Dir(probe), "/probe"}},
		Limits: Limits{
			Memory: 256 << 20, Disk: 32 << 20, Inodes: 2000, PIDs: 64, CPUs: 2,
			Time: 30 * time.Second, Output: 1 << 20,
		},
	}
}

func mustRun(t *testing.T, s Spec) *Result {
	t.Helper()
	r, err := Run(context.Background(), s)
	if err != nil {
		t.Fatalf("%v: %v", s.Argv, err)
	}
	return r
}

// outside runs the probe without the sandbox: the control.
func outside(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command(probe, args...)
	cmd.Dir = t.TempDir()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("control: %v outside the sandbox: %v\n%s", args, err, out)
	}
	return string(out)
}

func reached(t *testing.T, s Spec) string {
	t.Helper()
	r := mustRun(t, s)
	if !r.OK() || !strings.HasSuffix(string(r.Output), "reached\n") {
		t.Fatalf("%v did not work in the sandbox: %+v\n%s", s.Argv, r, r.Output)
	}
	return string(r.Output)
}

func denied(t *testing.T, s Spec) string {
	t.Helper()
	r := mustRun(t, s)
	out := string(r.Output)
	if r.ExitCode != 3 || !strings.Contains(out, "denied: ") || strings.Contains(out, "no such probe") {
		t.Fatalf("%v was not refused: %+v\n%s", s.Argv, r, out)
	}
	return out
}

func write(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestResult(t *testing.T) {
	need(t)
	work := t.TempDir()
	write(t, work+"/sub/file", "from the work directory")
	if got := reached(t, spec(probe, work, "read", "/work/sub/file")); !strings.HasPrefix(got, "from the work directory") {
		t.Errorf("read %q", got)
	}
	s := spec(probe, work, "read", "file")
	s.Dir = "sub"
	reached(t, s)
	reached(t, spec(probe, work, "write", "/work/sub/file"))
	if b, _ := os.ReadFile(work + "/sub/file"); string(b) != "from the work directory" {
		t.Errorf("the job changed the host's copy: %q", b)
	}
	reached(t, spec(probe, work, "write", HomeDir+"/x"))
	reached(t, spec(probe, work, "rename"))
	reached(t, spec(probe, work, "socketpair"))
	if r := mustRun(t, spec(probe, work, "exit", "7")); r.ExitCode != 7 || r.OK() || !r.Started {
		t.Errorf("exit 7: %+v", r)
	}
	if r := mustRun(t, spec(probe, work, "abort")); r.Signal != "killed" || r.OK() || r.OutOfMemory {
		t.Errorf("killed by itself: %+v", r)
	}
	if r := mustRun(t, spec(probe, work, "both")); string(r.Output) != "out\nerr\nreached\n" {
		t.Errorf("output %q", r.Output)
	}
	s = spec(probe, work)
	s.Argv = []string{"/probe/missing"}
	var le *LayerError
	if r, err := Run(context.Background(), s); r != nil || !errors.As(err, &le) || le.Layer != "program" {
		t.Errorf("a missing program: %+v, %v", r, err)
	}
}

func TestSpecRefused(t *testing.T) {
	for name, change := range map[string]func(*Spec){
		"no program":       func(s *Spec) { s.Argv = nil },
		"relative program": func(s *Spec) { s.Argv = []string{"probe"} },
		"NUL":              func(s *Spec) { s.Argv = append(s.Argv, "a\x00b") },
		"bad variable":     func(s *Spec) { s.Env = []string{"=x"} },
		"relative work":    func(s *Spec) { s.Work = "x" },
		"dir outside":      func(s *Spec) { s.Dir = "../etc" },
		"absolute dir":     func(s *Spec) { s.Dir = "/etc" },
		"bind over /":      func(s *Spec) { s.ReadOnly = []Bind{{"/usr", "/"}} },
		"bind over work":   func(s *Spec) { s.ReadOnly = []Bind{{"/usr", "/work/x"}} },
		"bind over proc":   func(s *Spec) { s.ReadOnly = []Bind{{"/usr", "/proc"}} },
		"binds overlap":    func(s *Spec) { s.ReadOnly = []Bind{{"/usr", "/a"}, {"/usr", "/a/b"}} },
		"no memory limit":  func(s *Spec) { s.Limits.Memory = 0 },
		"no time limit":    func(s *Spec) { s.Limits.Time = 0 },
		"no output limit":  func(s *Spec) { s.Limits.Output = 0 },
	} {
		s := spec("/x/probe", "/x", "nothing")
		change(&s)
		if s.validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	s := spec("/x/probe", "/x", "nothing")
	if err := s.validate(); err != nil {
		t.Errorf("the unchanged spec: %v", err)
	}
}

// Test 1 of the design.
func TestFiles(t *testing.T) {
	need(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	secret, err := os.MkdirTemp(home, ".repochat-canary-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(secret)
	repo := t.TempDir()
	work := t.TempDir()
	for _, p := range []string{secret + "/key", repo + "/checkout.go", repo + "/.git/config", repo + "/.git/objects/ab/cdef", work + "/ok"} {
		write(t, p, "CANARY")
		outside(t, "read", p)
		outside(t, "list", filepath.Dir(p))
		outside(t, "append", p)
		for _, what := range []string{"read", "append", "remove"} {
			denied(t, spec(probe, work, what, p))
		}
		denied(t, spec(probe, work, "list", filepath.Dir(p)))
		if b, err := os.ReadFile(p); err != nil || string(b) != "CANARYmore" {
			t.Errorf("%s changed: %q, %v", p, b, err)
		}
	}
	// What the job does see of the host cannot be changed.
	outside(t, "write", filepath.Dir(probe)+"/new")
	for _, p := range []string{"/probe/new", "/new", "/dev/new", "/.denied", "/proc/self/oom_score_adj"} {
		denied(t, spec(probe, work, "write", p))
	}
	denied(t, spec(probe, work, "remove", "/probe/probe"))
	outside(t, "list", "/")
	denied(t, spec(probe, work, "list", "/"))
}

// Symbolic links in the job's files resolve inside the sandbox.
func TestLinks(t *testing.T) {
	need(t)
	secret := write(t, t.TempDir()+"/key", "CANARY")
	work := t.TempDir()
	for name, target := range map[string]string{
		"abs": secret, "rel": strings.Repeat("../", 20) + secret[1:], "dir": filepath.Dir(secret),
	} {
		if err := os.Symlink(target, work+"/"+name); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"abs", "rel", "dir/key"} {
		outside(t, "read", work+"/"+p)
		denied(t, spec(probe, work, "read", p))
	}
	if err := syscall.Mkfifo(work+"/fifo", 0o644); err != nil {
		t.Fatal(err)
	}
	if r, err := Run(context.Background(), spec(probe, work, "nothing")); err == nil {
		t.Errorf("a work directory with a pipe in it was accepted: %+v", r)
	}
	link := t.TempDir() + "/link"
	if err := os.Symlink(filepath.Dir(secret), link); err != nil {
		t.Fatal(err)
	}
	if r, err := Run(context.Background(), spec(probe, link, "nothing")); err == nil {
		t.Errorf("a link as work directory was accepted: %+v", r)
	}
}

// Test 2 of the design.
func TestCredentials(t *testing.T) {
	need(t)
	work := t.TempDir()
	agent := t.TempDir() + "/agent.sock"
	serve(t, "unix", agent)
	t.Setenv("SSH_AUTH_SOCK", agent)
	t.Setenv("GITHUB_TOKEN", "CANARY")
	for _, name := range []string{"SSH_AUTH_SOCK", "GITHUB_TOKEN"} {
		outside(t, "env", name)
		denied(t, spec(probe, work, "env", name))
	}
	if r := mustRun(t, spec(probe, work, "environ")); string(r.Output) != "HOME="+HomeDir+"\nreached\n" {
		t.Errorf("environment: %s", r.Output)
	}
	outside(t, "dial", "unix", agent)
	denied(t, spec(probe, work, "dial", "unix", agent))

	// A descriptor without close-on-exec, as a careless library leaves it.
	f, err := os.Open(write(t, t.TempDir()+"/key", "CANARY"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fd, err := syscall.Dup(int(f.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	outside(t, "fds")
	denied(t, spec(probe, work, "fds"))
}

// serve echoes on an address of the host and counts who came.
func serve(t *testing.T, network, addr string) (string, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	if strings.HasPrefix(network, "udp") {
		c, err := net.ListenPacket(network, addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		go func() {
			b := make([]byte, 64)
			for {
				k, from, err := c.ReadFrom(b)
				if err != nil {
					return
				}
				n.Add(1)
				c.WriteTo(b[:k], from)
			}
		}()
		return c.LocalAddr().String(), &n
	}
	l, err := net.Listen(network, addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			n.Add(1)
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	return l.Addr().String(), &n
}

// Test 3 of the design.
func TestNetwork(t *testing.T) {
	need(t)
	work := t.TempDir()
	hosts := []string{"127.0.0.1"}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if ip, ok := a.(*net.IPNet); ok && ip.IP.To4() != nil && !ip.IP.IsLoopback() {
			hosts = append(hosts, ip.IP.String())
			break
		}
	}
	if len(hosts) < 2 {
		t.Error("this machine has no address besides loopback: the way to the network is not tested")
	}
	for _, loopback := range []bool{false, true} {
		job := func(args ...string) Spec {
			s := spec(probe, work, args...)
			s.Loopback = loopback
			return s
		}
		for _, host := range hosts {
			for _, network := range []string{"tcp", "udp"} { // a DNS query is the second
				addr, came := serve(t, network, host+":0")
				outside(t, "dial", network, addr)
				before := came.Load()
				denied(t, job("dial", network, addr))
				if came.Load() != before {
					t.Errorf("%s %s was reached", network, addr)
				}
			}
		}
		abstract := fmt.Sprintf("@repochat-%d-%v", os.Getpid(), loopback)
		path := t.TempDir() + "/s"
		for _, addr := range []string{abstract, path} {
			serve(t, "unix", addr)
			outside(t, "dial", "unix", addr)
			denied(t, job("dial", "unix", addr))
		}
		stream, raw := strconv.Itoa(syscall.SOCK_STREAM), strconv.Itoa(syscall.SOCK_RAW)
		const vsock = "40"
		for _, family := range [][2]string{{strconv.Itoa(syscall.AF_NETLINK), raw}, {vsock, stream}} {
			if out, err := exec.Command(probe, "socket", family[0], family[1]).CombinedOutput(); err != nil {
				t.Logf("NOT TESTED: this system has no sockets of family %s: %s", family[0], out)
				continue
			}
			denied(t, job("socket", family[0], family[1]))
		}
	}
	outside(t, "loopback")
	denied(t, spec(probe, work, "loopback"))
	s := spec(probe, work, "loopback")
	s.Loopback = true
	reached(t, s)
}

// Test 4 of the design.
func TestEscape(t *testing.T) {
	need(t)
	work := t.TempDir()
	for _, what := range []string{"unshare", "clone", "clone3", "ptrace", "keyring"} {
		outside(t, what)
		denied(t, spec(probe, work, what))
	}
	if out, err := exec.Command(probe, "io_uring").CombinedOutput(); err != nil {
		t.Logf("NOT TESTED: io_uring does not work outside either: %s", out)
	} else {
		denied(t, spec(probe, work, "io_uring"))
	}
	// Mounting needs privileges; the control has them in a user namespace.
	for _, args := range [][]string{{"mount", "/tmp"}, {"chroot", "/tmp"}} {
		cmd := exec.Command(probe, args...)
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("control: %v: %v\n%s", args, err, out)
		}
		denied(t, spec(probe, work, args...))
	}
	denied(t, spec(probe, work, "remount", "/probe"))
	denied(t, spec(probe, work, "terminal-input"))

	// Other processes: the host's do not exist, init is closed.
	me := strconv.Itoa(os.Getpid())
	outside(t, "signal", me)
	outside(t, "read", "/proc/"+me+"/cmdline")
	outside(t, "read", "/proc/version")
	denied(t, spec(probe, work, "signal", me))
	denied(t, spec(probe, work, "read", "/proc/version"))
	for _, p := range []string{"/proc/1/environ", "/proc/1/maps", "/proc/1/root/etc/passwd", "/proc/1/mem"} {
		denied(t, spec(probe, work, "read", p))
	}
	denied(t, spec(probe, work, "list", "/proc/1/fd"))
	if out := reached(t, spec(probe, work, "pids")); len(strings.Fields(out)) > 3 {
		t.Errorf("the job sees the processes %s", out)
	}
	out := reached(t, spec(probe, work, "status"))
	for _, want := range []string{"CapEff:\t0000000000000000", "CapBnd:\t0000000000000000", "NoNewPrivs:\t1", "Seccomp:\t2"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	// Signals to process 1 have no effect, or end the job; then how it ended
	// is unknown, and it is never taken for a pass.
	r, err := Run(context.Background(), spec(probe, work, "kill-init"))
	ignored := err == nil && r.OK()
	lost := err != nil && r != nil && r.Started && !r.OK()
	if !ignored && !lost {
		t.Errorf("kill-init: %+v, %v", r, err)
	}
}

// Test 5 of the design.
func TestResources(t *testing.T) {
	need(t)
	work := t.TempDir()
	before := jobCgroups(t)
	job := func(limit time.Duration, args ...string) Spec {
		s := spec(probe, work, args...)
		s.Limits.Time = limit
		return s
	}
	t.Run("fork bomb", func(t *testing.T) {
		r := mustRun(t, job(3*time.Second, "fork-bomb"))
		if !r.TimedOut || !bytes.Contains(r.Output, []byte("refused")) {
			t.Errorf("%+v\n%s", r, r.Output)
		}
	})
	t.Run("memory", func(t *testing.T) {
		if r := mustRun(t, job(30*time.Second, "memory")); !r.OutOfMemory || r.OK() || !r.Started {
			t.Errorf("%+v\n%s", r, r.Output)
		}
	})
	t.Run("disk", func(t *testing.T) {
		outside(t, "fill", "big", "40")
		reached(t, job(30*time.Second, "fill", "/work/ok", "20"))
		for _, p := range []string{"/work/big", "/tmp/big"} {
			if out := denied(t, job(30*time.Second, "fill", p, "40")); !strings.Contains(out, "no space left") {
				t.Error(out)
			}
		}
	})
	t.Run("inodes", func(t *testing.T) {
		outside(t, "files", ".", "3000")
		for _, p := range []string{"/work", "/tmp"} {
			if out := denied(t, job(30*time.Second, "files", p, "3000")); !strings.Contains(out, "no space left") {
				t.Error(out)
			}
		}
	})
	t.Run("output", func(t *testing.T) {
		r := mustRun(t, job(time.Second, "shout"))
		if !r.TimedOut || len(r.Output) != 1<<20 || r.Dropped == 0 {
			t.Errorf("kept %d, dropped %d, timed out %v", len(r.Output), r.Dropped, r.TimedOut)
		}
	})
	t.Run("processor", func(t *testing.T) {
		s := job(30*time.Second, "spin")
		s.Limits.CPUs = 0.2
		out := reached(t, s)
		if ms, err := strconv.Atoi(strings.Fields(out)[0]); err != nil || ms > 500 {
			t.Errorf("%s ms of processor time in a second, with a limit of 200", out)
		}
	})
	t.Run("time", func(t *testing.T) {
		if r := mustRun(t, job(time.Second, "sleep")); !r.TimedOut || r.OK() || !r.Started || r.Elapsed > 10*time.Second {
			t.Errorf("%+v", r)
		}
	})
	t.Run("cancel", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if r, err := Run(ctx, job(30*time.Second, "sleep")); err != nil || !r.Cancelled || r.OK() {
			t.Errorf("%+v, %v", r, err)
		}
	})
	t.Run("orphan", func(t *testing.T) {
		mark := mark(t)
		r := mustRun(t, job(30*time.Second, "orphan", mark))
		if !r.OK() || r.Elapsed > 10*time.Second {
			t.Errorf("%+v", r)
		}
		if marked(mark) {
			t.Error("a child outlived the job")
		}
	})
	if left := jobCgroups(t, before...); len(left) != 0 {
		t.Errorf("cgroups left behind: %v", left)
	}
}

// jobCgroups lists the cgroups of jobs, except known ones.
func jobCgroups(t *testing.T, known ...string) []string {
	t.Helper()
	parent, err := delegated()
	if err != nil {
		t.Fatal(err)
	}
	all, _ := filepath.Glob(parent + "/" + CgroupPrefix + "*")
	return slices.DeleteFunc(all, func(dir string) bool { return slices.Contains(known, dir) })
}

func mark(t *testing.T) string { return fmt.Sprintf("mark-%d-%d", os.Getpid(), time.Now().UnixNano()) }

// marked reports whether a probe holding mark in its arguments is running.
func marked(mark string) bool { return markedPID(mark) != 0 }

func markedPID(mark string) int {
	all, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, p := range all {
		if b, _ := os.ReadFile(p); bytes.HasPrefix(b, []byte("/proc/self/exe\x00sleep\x00"+mark)) || bytes.HasPrefix(b, []byte("/probe/probe\x00sleep\x00"+mark)) {
			pid, _ := strconv.Atoi(filepath.Base(filepath.Dir(p)))
			return pid
		}
	}
	return 0
}

// A job whose process 1 is gone may have done anything. That is no success.
func TestLost(t *testing.T) {
	need(t)
	mark := mark(t)
	type end struct {
		r   *Result
		err error
	}
	ended := make(chan end, 1)
	s := spec(probe, t.TempDir(), "sleep", mark)
	go func() {
		r, err := Run(context.Background(), s)
		ended <- end{r, err}
	}()
	waitFor(t, "the job runs", func() bool { return marked(mark) })
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", markedPID(mark)))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(string(b), ") ")
	parent, err := strconv.Atoi(strings.Fields(rest)[1])
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", parent)); !strings.HasPrefix(string(b), initName) {
		t.Fatalf("the job's parent is %q", b)
	}
	if err := syscall.Kill(parent, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	e := <-ended
	if e.err == nil || e.r == nil || !e.r.Started || e.r.OK() {
		t.Errorf("%+v, %v", e.r, e.err)
	}
	if marked(mark) {
		t.Error("the job outlived its process 1")
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("waited in vain: %s", what)
		}
	}
}

// The job does not outlive repochat, however that ends.
func TestSupervisorKilled(t *testing.T) {
	need(t)
	mark, before := mark(t), jobCgroups(t)
	cmd := exec.Command("/proc/self/exe", probe, t.TempDir(), mark)
	cmd.Env = append(os.Environ(), "SANDBOX_TEST_SUPERVISOR=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the job runs", func() bool { return marked(mark) })
	cmd.Process.Kill()
	cmd.Wait()
	waitFor(t, "the job is gone", func() bool { return !marked(mark) })

	// Its cgroup is left. A later job removes it once it is not new, and
	// leaves alone one that may be about to be used.
	left := jobCgroups(t, before...)
	if len(left) != 1 {
		t.Fatalf("cgroups left: %v", left)
	}
	sweep(filepath.Dir(left[0]))
	if _, err := os.Stat(left[0]); err != nil {
		t.Errorf("a new cgroup was removed: %v", err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(left[0], old, old); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "its cgroup is removed", func() bool {
		sweep(filepath.Dir(left[0]))
		return len(jobCgroups(t, before...)) == 0
	})
}

// Test 10 of the design: without any one layer, nothing runs. The program
// would call home, where the host would see it.
func TestFailClosed(t *testing.T) {
	need(t)
	defer func() { skipLayer = "" }()
	addr, came := serve(t, "tcp", "127.0.0.1:0")
	outside(t, "dial", "tcp", addr)
	before := came.Load()
	for skip, named := range map[string]string{
		"user": "namespaces", "mnt": "mnt", "pid": "", "ipc": "ipc", "uts": "uts", "net": "net", "cgroup": "cgroup",
		"root": "mnt", "read-only": "mnt", "limits": "cgroup", "capabilities": "capabilities",
		"no_new_privs": "", "landlock": "landlock", "seccomp": "seccomp",
	} {
		skipLayer = skip
		s := spec(probe, t.TempDir(), "dial", "tcp", addr)
		s.Loopback = true
		r, err := Run(context.Background(), s)
		var le *LayerError
		if r != nil || !errors.As(err, &le) || !strings.Contains(le.Layer, named) {
			t.Errorf("without %s: %+v, %v", skip, r, err)
			continue
		}
		t.Logf("without %s: %v", skip, err)
	}
	if came.Load() != before {
		t.Error("the program ran")
	}
}

// The limits on calls leave room for real work: a Go module is built and
// tested from nothing.
func TestGoToolchain(t *testing.T) {
	need(t)
	if testing.Short() {
		t.Skip("compiles the standard library")
	}
	out, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	write(t, work+"/go.mod", "module example.test/m\n\ngo 1.25\n")
	write(t, work+"/m_test.go", `package m

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestServer(t *testing.T) {
	s := httptest.NewServer(http.NotFoundHandler())
	defer s.Close()
	if r, err := http.Get(s.URL); err != nil || r.StatusCode != 404 {
		t.Fatal(r, err)
	}
}
`)
	s := Spec{
		Argv: []string{"/go/bin/go", "test", "./..."},
		Env: []string{"HOME=" + HomeDir, "GOROOT=/go", "PATH=/go/bin", "GOCACHE=/tmp/cache", "GOPATH=/tmp/gopath",
			"CGO_ENABLED=0", "GOTOOLCHAIN=local", "GOPROXY=off", "GOFLAGS=-mod=readonly"},
		Work: work, ReadOnly: []Bind{{strings.TrimSpace(string(out)), "/go"}}, Loopback: true,
		Limits: Limits{Memory: 3 << 30, Disk: 1 << 30, Inodes: 100000, PIDs: 512, CPUs: float64(runtime.NumCPU()),
			Time: 5 * time.Minute, Output: 1 << 20},
	}
	if r := mustRun(t, s); !r.OK() || !strings.HasPrefix(string(r.Output), "ok") {
		t.Errorf("%+v\n%s", r, r.Output)
	}
	s.Loopback = false
	if r := mustRun(t, s); r.OK() {
		t.Errorf("a server listened without loopback:\n%s", r.Output)
	}
}

// OnStart is called once the program runs, and not for one that cannot.
func TestOnStart(t *testing.T) {
	need(t)
	calls := 0
	s := spec(probe, t.TempDir(), "nothing")
	s.OnStart = func() error { calls++; return nil }
	if r := mustRun(t, s); !r.OK() || calls != 1 {
		t.Errorf("%+v after %d calls", r, calls)
	}
	calls = 0
	s.Argv = []string{"/nothing"}
	if r, err := Run(t.Context(), s); err == nil || r != nil || calls != 0 {
		t.Errorf("a missing program: %+v, %v, %d calls", r, err, calls)
	}
	s = spec(probe, t.TempDir(), "nothing")
	full := errors.New("disk full")
	s.OnStart = func() error { return full }
	if r, err := Run(t.Context(), s); !errors.Is(err, full) || r == nil || r.OK() {
		t.Errorf("a start that was not recorded: %+v, %v", r, err)
	}
}

func TestPolicyTellsTheNetwork(t *testing.T) {
	if a, b := Policy(Spec{}), Policy(Spec{Loopback: true}); a == b && a != "" {
		t.Error("both network profiles have the same policy")
	}
}
