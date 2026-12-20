//go:build linux && (amd64 || arm64)

// Command probe is the hostile program of the sandbox tests. It tries one
// thing and says "reached" when that worked; the tests run the same probe
// outside the sandbox, where it has to.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func main() {
	runtime.LockOSThread()
	if err := try(os.Args[1], os.Args[2:]); err != nil {
		fmt.Println("denied:", err)
		os.Exit(3)
	}
	fmt.Println("reached")
}

func call(nr uintptr, args ...uintptr) error {
	var a [6]uintptr
	copy(a[:], args)
	if _, _, e := syscall.Syscall6(nr, a[0], a[1], a[2], a[3], a[4], a[5]); e != 0 {
		return e
	}
	return nil
}

func echo(network, addr string) error {
	c, err := net.DialTimeout(network, addr, 2*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.Write([]byte("ping")); err != nil {
		return err
	}
	_, err = io.ReadFull(c, make([]byte, 4))
	return err
}

// The same numbers on amd64 and arm64.
const (
	sysIoUringSetup = 425
	sysClone3       = 435
	newUser         = syscall.CLONE_NEWUSER
)

func try(what string, args []string) error {
	arg := func(i int) string { return args[i] }
	switch what {
	case "nothing":
		return nil
	case "exit":
		n, _ := strconv.Atoi(arg(0))
		os.Exit(n)
	case "abort":
		syscall.Kill(os.Getpid(), syscall.SIGKILL)
		select {}
	case "both":
		fmt.Println("out")
		fmt.Fprintln(os.Stderr, "err")
		return nil

	case "read":
		b, err := os.ReadFile(arg(0))
		os.Stdout.Write(b)
		return err
	case "list":
		l, err := os.ReadDir(arg(0))
		for _, e := range l {
			fmt.Println(e.Name())
		}
		return err
	case "write":
		return os.WriteFile(arg(0), []byte("changed"), 0o644)
	case "append":
		f, err := os.OpenFile(arg(0), os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return err
		}
		_, err = f.WriteString("more")
		return err
	case "remove":
		return os.Remove(arg(0))
	case "rename": // between directories
		return errors.Join(os.Mkdir("from", 0o755), os.Mkdir("to", 0o755),
			os.WriteFile("from/a", nil, 0o644), os.Rename("from/a", "to/a"), os.Link("to/a", "from/b"))

	case "env":
		if _, ok := os.LookupEnv(arg(0)); !ok {
			return errors.New("not set")
		}
		return nil
	case "environ":
		fmt.Println(strings.Join(os.Environ(), "\n"))
		return nil
	case "fds": // any descriptor past the standard three
		for fd := 3; fd < 4096; fd++ {
			var st syscall.Stat_t
			link, _ := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
			if syscall.Fstat(fd, &st) == nil && !strings.HasPrefix(link, "anon_inode:") {
				fmt.Println(fd, link)
				return nil
			}
		}
		return errors.New("none")

	case "dial":
		return echo(arg(0), arg(1))
	case "socket":
		family, _ := strconv.Atoi(arg(0))
		kind, _ := strconv.Atoi(arg(1))
		_, err := syscall.Socket(family, kind, 0)
		return err
	case "loopback":
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return err
		}
		go func() {
			c, err := l.Accept()
			if err == nil {
				io.Copy(c, c)
			}
		}()
		return echo("tcp", l.Addr().String())
	case "socketpair":
		_, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
		return err

	case "unshare": // alone in a process: a thread may not leave its user namespace
		return exec.Command("/proc/self/exe", "unshare-now").Run()
	case "unshare-now":
		cmd := exec.Command("/proc/self/exe", "nothing")
		cmd.SysProcAttr = &syscall.SysProcAttr{Unshareflags: newUser}
		return cmd.Run()
	case "clone":
		cmd := exec.Command("/proc/self/exe", "nothing")
		cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: newUser}
		return cmd.Run()
	case "clone3":
		a := [11]uint64{0: newUser, 4: uint64(syscall.SIGCHLD)}
		pid, _, e := syscall.RawSyscall(sysClone3, uintptr(unsafe.Pointer(&a)), unsafe.Sizeof(a), 0)
		if e != 0 {
			return e
		}
		if pid == 0 {
			syscall.RawSyscall(syscall.SYS_EXIT_GROUP, 0, 0, 0)
		}
		return nil
	case "io_uring":
		var params [120]byte
		return call(sysIoUringSetup, 1, uintptr(unsafe.Pointer(&params)))
	case "ptrace":
		return call(syscall.SYS_PTRACE, syscall.PTRACE_TRACEME)
	case "keyring":
		return call(syscall.SYS_KEYCTL, 0, ^uintptr(2), 1)
	case "mount":
		return syscall.Mount("none", arg(0), "tmpfs", 0, "")
	case "remount": // take the read-only flag off
		return syscall.Mount("", arg(0), "", syscall.MS_REMOUNT|syscall.MS_BIND, "")
	case "chroot":
		return syscall.Chroot(arg(0))
	case "terminal-input": // TIOCSTI
		b := byte('x')
		if e := call(syscall.SYS_IOCTL, 0, 0x5412, uintptr(unsafe.Pointer(&b))); !errors.Is(e, syscall.ENOTTY) {
			return e
		}
		return syscall.ENOTTY
	case "signal":
		pid, _ := strconv.Atoi(arg(0))
		return syscall.Kill(pid, 0)
	case "kill-init":
		for _, s := range []syscall.Signal{syscall.SIGTERM, syscall.SIGQUIT, syscall.SIGHUP, syscall.SIGINT, syscall.SIGABRT, syscall.SIGKILL} {
			syscall.Kill(1, s)
		}
		time.Sleep(300 * time.Millisecond)
		return nil
	case "pids":
		l, err := filepath.Glob("/proc/[0-9]*")
		fmt.Println(strings.Join(l, " "))
		return err
	case "status":
		b, err := os.ReadFile("/proc/self/status")
		os.Stdout.Write(b)
		return err

	case "fork-bomb":
		for {
			cmd := exec.Command("/proc/self/exe", "fork-bomb")
			if err := cmd.Start(); err != nil {
				fmt.Println("refused")
				time.Sleep(time.Hour)
			}
		}
	case "memory":
		var hold [][]byte
		for range 4096 {
			hold = append(hold, bytes.Repeat([]byte{1}, 1<<20))
		}
		runtime.KeepAlive(hold)
		return nil
	case "fill":
		f, err := os.Create(arg(0))
		if err != nil {
			return err
		}
		mb, _ := strconv.Atoi(arg(1))
		for range mb {
			if _, err := f.Write(make([]byte, 1<<20)); err != nil {
				return err
			}
		}
		return nil
	case "files":
		n, _ := strconv.Atoi(arg(1))
		for i := range n {
			if err := os.WriteFile(filepath.Join(arg(0), strconv.Itoa(i)), nil, 0o644); err != nil {
				return err
			}
		}
		return nil
	case "shout":
		for {
			if _, err := os.Stdout.Write(bytes.Repeat([]byte{'x'}, 1<<16)); err != nil {
				return err
			}
		}
	case "spin":
		for end := time.Now().Add(time.Second); time.Now().Before(end); {
		}
		var u syscall.Rusage
		syscall.Getrusage(syscall.RUSAGE_SELF, &u)
		fmt.Println(time.Duration(u.Utime.Nano()).Milliseconds())
		return nil
	case "sleep":
		fmt.Println("sleeping")
		time.Sleep(time.Hour)
	case "orphan": // leaves a process of another session behind, holding the output
		cmd := exec.Command("/proc/self/exe", "sleep", arg(0))
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		return cmd.Start()
	}
	return errors.New("no such probe: " + what)
}
