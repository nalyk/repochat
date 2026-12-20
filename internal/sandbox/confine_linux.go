//go:build amd64 || arm64

package sandbox

import (
	"errors"
	"fmt"
	"slices"
	"syscall"
	"unsafe"
)

// Landlock, the second line behind the mounts.

const (
	llExecute   = 1 << 0
	llWriteFile = 1 << 1
	llReadFile  = 1 << 2
	llReadDir   = 1 << 3
	llMakeChar  = 1 << 6
	llMakeBlock = 1 << 11

	// The first version with which files can be moved between directories.
	minLandlock = 2
)

// handledFiles are all rights on files that version abi knows.
func handledFiles(abi int) uint64 {
	switch {
	case abi >= 5:
		return 1<<16 - 1 // with device ioctls
	case abi >= 3:
		return 1<<15 - 1 // with truncation
	}
	return 1<<14 - 1
}

func restrictFiles(s *Spec) error {
	v, _, e := syscall.RawSyscall(sysLandlockCreateRuleset, 0, 0, 1)
	if e != 0 {
		return e
	}
	abi := int(v)
	if abi < minLandlock {
		return fmt.Errorf("version %d is too old; %d is needed", abi, minLandlock)
	}
	attr := struct{ files, net, scoped uint64 }{files: handledFiles(abi)}
	size := uintptr(8)
	if abi >= 4 {
		size = 16
		if !s.Loopback {
			attr.net = 1<<2 - 1 // TCP bind and connect, with no rule that allows them
		}
	}
	if abi >= 6 {
		size = 24
		attr.scoped = 1<<2 - 1 // abstract sockets and signals stay in the job
	}
	fd, _, e := syscall.RawSyscall(sysLandlockCreateRuleset, uintptr(unsafe.Pointer(&attr)), size, 0)
	if e != 0 {
		return e
	}
	defer syscall.Close(int(fd))
	const read = llReadFile | llReadDir
	write := attr.files &^ (llMakeChar | llMakeBlock | 1<<15)
	rules := map[string]uint64{WorkDir: write, "/tmp": write, "/proc": read, "/dev": read | llWriteFile}
	for _, b := range s.ReadOnly {
		rules[b.Job] = read | llExecute
	}
	for dir, allowed := range rules {
		const oPath = 0x200000
		d, err := syscall.Open(dir, oPath|syscall.O_CLOEXEC, 0)
		if err != nil {
			return fmt.Errorf("%s: %w", dir, err)
		}
		// The kernel's struct is packed: 8 bytes of rights, 4 of descriptor.
		rule := [3]uint32{uint32(allowed), uint32(allowed >> 32), uint32(d)}
		_, _, e := syscall.RawSyscall6(sysLandlockAddRule, fd, 1, uintptr(unsafe.Pointer(&rule)), 0, 0, 0)
		syscall.Close(d)
		if e != 0 {
			return fmt.Errorf("%s: %w", dir, e)
		}
	}
	if _, _, e := syscall.RawSyscall(sysLandlockRestrictSelf, fd, 0, 0); e != 0 {
		return e
	}
	return nil
}

// seccomp, the last layer: which calls reach the kernel at all.

const (
	bpfLoad  = syscall.BPF_LD | syscall.BPF_W | syscall.BPF_ABS
	bpfEqual = syscall.BPF_JMP | syscall.BPF_JEQ | syscall.BPF_K
	bpfAtMin = syscall.BPF_JMP | syscall.BPF_JGE | syscall.BPF_K
	bpfAbove = syscall.BPF_JMP | syscall.BPF_JGT | syscall.BPF_K
	bpfBits  = syscall.BPF_JMP | syscall.BPF_JSET | syscall.BPF_K
	bpfRet   = syscall.BPF_RET | syscall.BPF_K

	retAllow = 0x7fff0000
	retErrno = 0x00050000
	retKill  = 0x80000000

	// Offsets in struct seccomp_data; both architectures are little-endian.
	offCall = 0
	offArch = 4
	offArg0 = 16
	offArg1 = 24

	newNamespaces = syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWPID | syscall.CLONE_NEWIPC |
		syscall.CLONE_NEWUTS | syscall.CLONE_NEWNET | 0x02000000 /* cgroup */ | 0x80 /* time */
)

// What a program may ask of a descriptor: its terminal (there is none), its
// flags, and how much can be read.
var ioctls = []uint32{0x5401 /* TCGETS */, 0x5413 /* TIOCGWINSZ */, 0x541b /* FIONREAD */, 0x5421 /* FIONBIO */, 0x5450 /* FIONCLEX */, 0x5451 /* FIOCLEX */}

var prctls = []uint32{
	1 /* SET_PDEATHSIG */, 2 /* GET_PDEATHSIG */, 3 /* GET_DUMPABLE */, 4 /* SET_DUMPABLE */, 15 /* SET_NAME */, 16, /* GET_NAME */
	21 /* GET_SECCOMP */, 23 /* CAPBSET_READ */, 36 /* SET_CHILD_SUBREAPER */, 38 /* SET_NO_NEW_PRIVS */, 39 /* GET_NO_NEW_PRIVS */, 0x53564d41, /* SET_VMA */
}

func seccompFilter(loopback bool) []syscall.SockFilter {
	var p []syscall.SockFilter
	add := func(code uint16, k uint32, yes, no uint8) {
		p = append(p, syscall.SockFilter{Code: code, K: k, Jt: yes, Jf: no})
	}
	errno := func(e syscall.Errno) uint32 { return retErrno | uint32(e) }
	add(bpfLoad, offArch, 0, 0)
	add(bpfEqual, auditArch, 1, 0)
	add(bpfRet, retKill, 0, 0)
	add(bpfLoad, offCall, 0, 0)
	// onArg decides call by one argument: allowed when it is in ok.
	onArg := func(call, offset uint32, ok []uint32, otherwise syscall.Errno) {
		add(bpfEqual, call, 0, uint8(2*len(ok)+2))
		add(bpfLoad, offset, 0, 0)
		for _, v := range ok {
			add(bpfEqual, v, 0, 1)
			add(bpfRet, retAllow, 0, 0)
		}
		add(bpfRet, errno(otherwise), 0, 0)
	}
	add(bpfEqual, sysClone, 0, 4)
	add(bpfLoad, offArg0, 0, 0)
	add(bpfBits, newNamespaces, 0, 1)
	add(bpfRet, errno(syscall.EPERM), 0, 0)
	add(bpfRet, retAllow, 0, 0)
	onArg(sysIoctl, offArg1, ioctls, syscall.ENOTTY)
	onArg(sysPrctl, offArg0, prctls, syscall.EINVAL)
	onArg(sysSocketpair, offArg0, []uint32{syscall.AF_UNIX}, syscall.EAFNOSUPPORT)
	calls := slices.Clone(sysAllowed)
	if loopback {
		onArg(sysSocket, offArg0, []uint32{syscall.AF_UNIX, syscall.AF_INET, syscall.AF_INET6}, syscall.EAFNOSUPPORT)
		calls = append(calls, sysLoopback...)
	} else {
		onArg(sysSocket, offArg0, nil, syscall.EAFNOSUPPORT)
	}
	in := func(calls []uint32, ret uint32) {
		slices.Sort(calls)
		for i := 0; i < len(calls); {
			j := i
			for j+1 < len(calls) && calls[j+1] <= calls[j]+1 {
				j++
			}
			add(bpfAtMin, calls[i], 0, 2)
			add(bpfAbove, calls[j], 1, 0)
			add(bpfRet, ret, 0, 0)
			i = j + 1
		}
	}
	in(calls, retAllow)
	in(slices.Clone(sysRefused), errno(syscall.EPERM))
	add(bpfRet, errno(syscall.ENOSYS), 0, 0) // clone3 too: libraries then use clone
	return p
}

func restrictCalls(loopback bool) error {
	f := seccompFilter(loopback)
	if len(f) > 4096 {
		return errors.New("the filter is too long")
	}
	prog := syscall.SockFprog{Len: uint16(len(f)), Filter: &f[0]}
	const setFilter = 1
	if _, _, e := syscall.RawSyscall(sysSeccomp, setFilter, 0, uintptr(unsafe.Pointer(&prog))); e != 0 {
		return e
	}
	return nil
}
