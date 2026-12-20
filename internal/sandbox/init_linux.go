//go:build amd64 || arm64

package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"unsafe"
)

const (
	capSetpcap  = 8
	capNetAdmin = 12
	capSysAdmin = 21

	mountAttrRdonly = 0x1
	mountAttrNosuid = 0x2
	mountAttrNodev  = 0x4
	mountAttrNoexec = 0x8

	prSetDumpable     = 4
	prCapbsetDrop     = 24
	prSetNoNewPrivs   = 38
	prCapAmbient      = 47
	prCapAmbientClear = 4

	maxFiles = 4096
)

// Standard input, output and error come first; then these.
const (
	requestFD = 3
	statusFD  = 4
	upFD      = 5 // the job only: a byte when it is up, another when it fails, and the end at exec
)

// This executable is also init and the job. Both are recognised by their name
// here, before main and before anything else of repochat runs.
func init() {
	if len(os.Args) == 0 || os.Args[0] != initName && os.Args[0] != jobName {
		return
	}
	// The main goroutine stays on the main thread: confinement is per thread.
	runtime.LockOSThread()
	syscall.CloseOnExec(requestFD)
	syscall.CloseOnExec(statusFD)
	if os.Args[0] == jobName {
		syscall.CloseOnExec(upFD)
		syscall.Write(upFD, []byte{1})
	}
	requests, status := os.NewFile(requestFD, "request"), os.NewFile(statusFD, "status")
	var req request
	err := json.NewDecoder(requests).Decode(&req)
	if err == nil {
		if os.Args[0] == initName {
			go func() {
				// Nothing more is sent: the end means that the supervisor died.
				io.Copy(io.Discard, requests)
				os.Exit(1)
			}()
			err = runInit(&req, status)
		} else {
			err = runJob(&req, status)
		}
	}
	var le *LayerError
	if !errors.As(err, &le) {
		le = &LayerError{"launcher", err}
	}
	json.NewEncoder(status).Encode(report{Layer: le.Layer, Error: le.Err.Error()})
	if os.Args[0] == jobName {
		syscall.Write(upFD, []byte{1})
	}
	os.Exit(1)
}

// runInit builds the job's world, lets the job go, and reaps until it ends.
// It returns only to report a failure.
func runInit(req *request, status *os.File) error {
	if err := prctl(prSetDumpable, 0); err != nil { // keeps /proc/1 closed to the job
		return layer("process 1", err)
	}
	if req.Skip != "cgroup" {
		if err := syscall.Unshare(syscall.CLONE_NEWCGROUP); err != nil {
			return layer("cgroup namespace", err)
		}
	}
	syscall.Umask(0o022)
	// The job starts now, while this executable and its libraries can still
	// be found, and waits for its request until the new root is in place.
	var p, up [2]int
	if err := errors.Join(syscall.Pipe2(p[:], syscall.O_CLOEXEC), syscall.Pipe2(up[:], syscall.O_CLOEXEC)); err != nil {
		return err
	}
	job, err := syscall.ForkExec("/proc/self/exe", []string{jobName}, &syscall.ProcAttr{
		Dir: "/", Env: []string{}, Files: []uintptr{0, 1, 2, uintptr(p[0]), statusFD, uintptr(up[1])},
	})
	if err != nil {
		return layer("process 1", err)
	}
	syscall.Close(p[0])
	syscall.Close(up[1])
	if n, err := readByte(up[0]); n != 1 {
		return layer("process 1", errors.Join(err, errors.New("the job's process did not come up")))
	}
	if err := buildRoot(req); err != nil {
		return err
	}
	if req.Spec.Loopback {
		if err := loopbackUp(); err != nil {
			return layer("net namespace", err)
		}
	}
	if err := syscall.Sethostname([]byte("job")); err != nil {
		return layer("uts namespace", err)
	}
	if err := dropCaps(); err != nil {
		return layer("capabilities", err)
	}
	w := os.NewFile(uintptr(p[1]), "job request")
	if err := json.NewEncoder(w).Encode(req); err != nil {
		return err
	}
	w.Close()
	for i := range 3 {
		syscall.Close(i)
	}
	if n, err := readByte(up[0]); n == 0 && err == nil {
		json.NewEncoder(status).Encode(report{Running: true})
	}
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, 0, nil)
		if err == syscall.EINTR || err == nil && pid != job {
			continue
		}
		if err != nil {
			return err
		}
		rep := report{Ended: true, Exit: ws.ExitStatus()}
		if ws.Signaled() {
			rep.Exit, rep.Signal = 0, ws.Signal().String()
		}
		json.NewEncoder(status).Encode(rep)
		os.Exit(0) // and the kernel kills whatever the job left running
	}
}

func readByte(fd int) (n int, err error) {
	for {
		if n, err = syscall.Read(fd, make([]byte, 1)); err != syscall.EINTR {
			return n, err
		}
	}
}

var devices = []string{"null", "zero", "full", "random", "urandom"}

// buildRoot mounts everything the job will see on an empty file system in
// memory, makes that the root, and lets go of the host's.
func buildRoot(req *request) error {
	fail := func(what string, err error) error { return layer("mnt namespace", fmt.Errorf("%s: %w", what, err)) }
	if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		return fail("private mounts", err)
	}
	s := &req.Spec
	// /sys is there on every system, the job has no use for it, and only this
	// mount namespace sees what is put over it: nothing is left to clean up.
	const root = "/sys"
	tmpfs := func(dir, opts string) error {
		return syscall.Mount("tmpfs", dir, "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV, opts)
	}
	if err := tmpfs(root, "size=1m,nr_inodes=1k,mode=755"); err != nil {
		return fail("root", err)
	}
	at := func(p string) string { return filepath.Join(root, p) }
	for _, d := range []string{"proc", "dev", WorkDir, "tmp", oldRoot} {
		if err := os.Mkdir(at(d), 0o755); err != nil {
			return fail("root", err)
		}
	}
	if err := os.WriteFile(at(canary), []byte("x"), 0o644); err != nil {
		return fail("root", err)
	}
	for _, b := range s.ReadOnly {
		if err := os.MkdirAll(at(b.Job), 0o755); err != nil {
			return fail("root", err)
		}
		// Not recursive: a directory with other mounts below it is refused.
		if err := syscall.Mount(b.Host, at(b.Job), "", syscall.MS_BIND, ""); err != nil {
			return fail(b.Job, err)
		}
		if req.Skip != "read-only" {
			if err := mountAttr(at(b.Job), mountAttrRdonly|mountAttrNosuid|mountAttrNodev); err != nil {
				return fail(b.Job, err)
			}
		}
	}
	if err := tmpfs(at("dev"), "size=64k,nr_inodes=64,mode=755"); err != nil {
		return fail("/dev", err)
	}
	for _, d := range devices {
		if err := os.WriteFile(at("dev/"+d), nil, 0o600); err != nil {
			return fail("/dev", err)
		}
		if err := syscall.Mount("/dev/"+d, at("dev/"+d), "", syscall.MS_BIND, ""); err != nil {
			return fail("/dev/"+d, err)
		}
		if err := mountAttr(at("dev/"+d), mountAttrNosuid|mountAttrNoexec); err != nil {
			return fail("/dev/"+d, err)
		}
	}
	for name, to := range map[string]string{"fd": "/proc/self/fd", "stdin": "/proc/self/fd/0", "stdout": "/proc/self/fd/1", "stderr": "/proc/self/fd/2"} {
		if err := os.Symlink(to, at("dev/"+name)); err != nil {
			return fail("/dev", err)
		}
	}
	if err := mountAttr(at("dev"), mountAttrRdonly|mountAttrNosuid|mountAttrNodev|mountAttrNoexec); err != nil {
		return fail("/dev", err)
	}
	if err := syscall.Mount("proc", at("proc"), "proc", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, "subset=pid"); err != nil {
		return fail("/proc", err)
	}
	writable := fmt.Sprintf("size=%d,nr_inodes=%d,mode=755", s.Limits.Disk, s.Limits.Inodes)
	for _, d := range []string{WorkDir, "tmp"} {
		if err := tmpfs(at(d), writable); err != nil {
			return fail("/"+d, err)
		}
	}
	if err := os.Mkdir(at(HomeDir), 0o755); err != nil {
		return fail(HomeDir, err)
	}
	if err := copyTree(s.Work, at(WorkDir)); err != nil {
		return fmt.Errorf("copying the job's files: %w", err)
	}
	if req.Skip == "root" {
		return nil
	}
	if err := syscall.PivotRoot(root, at(oldRoot)); err != nil {
		return fail("new root", err)
	}
	if err := os.Chdir("/"); err != nil {
		return fail("new root", err)
	}
	if err := syscall.Unmount("/"+oldRoot, syscall.MNT_DETACH); err != nil {
		return fail("old root", err)
	}
	if err := os.Remove("/" + oldRoot); err != nil {
		return fail("old root", err)
	}
	if err := mountAttr("/", mountAttrRdonly|mountAttrNosuid|mountAttrNodev); err != nil {
		return fail("read-only root", err)
	}
	return nil
}

func copyTree(from, to string) error {
	if fi, err := os.Lstat(from); err != nil || !fi.IsDir() {
		return errors.Join(err, fmt.Errorf("%s is not a directory", from))
	}
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, p)
		if err != nil || rel == "." {
			return err
		}
		dst := filepath.Join(to, rel)
		switch d.Type() {
		case fs.ModeDir:
			return os.Mkdir(dst, 0o755)
		case fs.ModeSymlink:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(target, dst)
		case 0:
		default:
			return fmt.Errorf("%s is not a file, a directory or a symbolic link", rel)
		}
		in, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		defer in.Close()
		fi, err := in.Stat()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o444|fi.Mode().Perm()&0o311)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		return errors.Join(err, out.Close())
	})
}

// runJob confines the main thread, checks every layer from the inside and
// becomes the program. It returns only to report a failure.
func runJob(req *request, status *os.File) error {
	s := &req.Spec
	for name := range namespaces {
		now, err := os.Readlink("/proc/self/ns/" + name)
		if err == nil && now == req.Hosts[name] {
			err = errors.New("the job would share it with the host")
		}
		if err != nil {
			return layer(name+" namespace", err)
		}
	}
	if err := checkRoot(s); err != nil {
		return layer("mnt namespace", err)
	}
	if err := os.Chdir(filepath.Join(WorkDir, s.Dir)); err != nil {
		return err
	}
	for what, lim := range map[int]uint64{syscall.RLIMIT_CORE: 0, syscall.RLIMIT_NOFILE: maxFiles} {
		if err := syscall.Setrlimit(what, &syscall.Rlimit{Cur: lim, Max: lim}); err != nil {
			return layer("limits", err)
		}
	}
	if req.Skip != "capabilities" {
		if err := dropCaps(); err != nil {
			return layer("capabilities", err)
		}
	}
	if req.Skip != "no_new_privs" {
		if err := prctl(prSetNoNewPrivs, 1); err != nil {
			return layer("no_new_privs", err)
		}
	}
	if req.Skip != "landlock" {
		if err := restrictFiles(s); err != nil {
			return layer("landlock", err)
		}
	}
	// Whatever else is open closes on exec.
	const onExec = 1 << 2
	if _, _, e := syscall.RawSyscall(sysCloseRange, 3, ^uintptr(0)>>32, onExec); e != 0 {
		return layer("descriptors", e)
	}
	if req.Skip != "seccomp" {
		if err := restrictCalls(s.Loopback); err != nil {
			return layer("seccomp", err)
		}
	}
	if err := checkConfined(); err != nil {
		return err
	}
	if err := json.NewEncoder(status).Encode(report{Starting: true}); err != nil {
		return err
	}
	env := s.Env
	if env == nil {
		env = []string{}
	}
	return layer("program", syscall.Exec(s.Argv[0], s.Argv, env))
}

// checkRoot makes sure that the root holds what buildRoot put there and
// nothing else, and that what must not change cannot.
func checkRoot(s *Spec) error {
	want := []string{"proc", "dev", WorkDir[1:], "tmp", canary}
	for _, b := range s.ReadOnly {
		first, _, _ := strings.Cut(b.Job[1:], "/")
		want = append(want, first)
	}
	list, err := os.ReadDir("/")
	if err != nil {
		return err
	}
	for _, e := range list {
		if !slices.Contains(want, e.Name()) {
			return errors.New("the job would see the host's files")
		}
	}
	fixed := []string{"/", "/dev"}
	for _, b := range s.ReadOnly {
		fixed = append(fixed, b.Job)
	}
	for _, dir := range fixed {
		var st syscall.Statfs_t
		if err := syscall.Statfs(dir, &st); err != nil {
			return err
		}
		const flags = syscall.MS_RDONLY | syscall.MS_NOSUID | syscall.MS_NODEV // as ST_ flags
		if st.Flags&flags != flags {
			return fmt.Errorf("%s is not read-only", dir)
		}
	}
	return nil
}

// checkConfined asks the kernel what holds for this thread. It does not trust
// that a call which returned no error had its effect.
func checkConfined() error {
	b, err := os.ReadFile("/proc/thread-self/status")
	if err != nil {
		return layer("landlock", err)
	}
	const none = "0000000000000000"
	want := map[string][2]string{
		"CapInh": {"capabilities", none}, "CapPrm": {"capabilities", none}, "CapEff": {"capabilities", none},
		"CapBnd": {"capabilities", none}, "CapAmb": {"capabilities", none},
		"NoNewPrivs": {"no_new_privs", "1"}, "Seccomp": {"seccomp", "2"},
	}
	for line := range strings.Lines(string(b)) {
		name, got, _ := strings.Cut(line, ":")
		if w, ok := want[name]; ok {
			if got = strings.TrimSpace(got); got != w[1] {
				return layer(w[0], fmt.Errorf("%s is %s after setting it up", name, got))
			}
			delete(want, name)
		}
	}
	for name, w := range want {
		return layer(w[0], fmt.Errorf("the kernel does not report %s", name))
	}
	if _, err := os.ReadFile("/" + canary); !errors.Is(err, syscall.EACCES) {
		return layer("landlock", fmt.Errorf("a file outside the rules was not refused (%v)", err))
	}
	return nil
}

func prctl(op, arg uintptr) error {
	if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, op, arg, 0, 0, 0, 0); e != 0 {
		return e
	}
	return nil
}

// dropCaps gives up every capability of this thread for good. The rest of a
// launcher process holds them only inside the job's own user namespace.
func dropCaps() error {
	for c := uintptr(0); ; c++ {
		if err := prctl(prCapbsetDrop, c); err == syscall.EINVAL && c > 0 {
			break // past the last one this kernel knows
		} else if err != nil {
			return err
		}
	}
	if err := prctl(prCapAmbient, prCapAmbientClear); err != nil {
		return err
	}
	header := struct {
		version uint32
		pid     int32
	}{version: 0x20080522}
	var none [6]uint32
	if _, _, e := syscall.RawSyscall(syscall.SYS_CAPSET, uintptr(unsafe.Pointer(&header)), uintptr(unsafe.Pointer(&none)), 0); e != 0 {
		return e
	}
	return nil
}

func mountAttr(path string, set uint64) error {
	p, err := syscall.BytePtrFromString(path)
	if err != nil {
		return err
	}
	attr := struct{ set, clr, propagation, userns uint64 }{set: set}
	const cwd = -100
	at := cwd
	if _, _, e := syscall.Syscall6(sysMountSetattr, uintptr(at), uintptr(unsafe.Pointer(p)), 0, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr), 0); e != 0 {
		return e
	}
	return nil
}

func loopbackUp() error {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	ifreq := struct {
		name  [syscall.IFNAMSIZ]byte
		flags uint16
		_     [22]byte
	}{flags: syscall.IFF_UP}
	copy(ifreq.name[:], "lo")
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.SIOCSIFFLAGS, uintptr(unsafe.Pointer(&ifreq))); e != 0 {
		return e
	}
	return nil
}
