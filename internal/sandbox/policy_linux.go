//go:build amd64 || arm64

package sandbox

import (
	"fmt"
	"runtime"
	"strings"
)

// Policy is everything Run enforces on s that does not come from s itself, as
// text: the owner approves it, and any change to the rules changes it. The
// last part is the seccomp filter, instruction by instruction.
func Policy(s Spec) string {
	var b strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	line("repochat-sandbox-v1 linux/%s", runtime.GOARCH)
	line("namespaces: user, mount, process, IPC, host name, network, cgroup; every one its own")
	line("user: %d, with no capabilities and no way to gain any", jobID)
	line("files: a new root in memory. Writable: %s and /tmp, gone at the end. Read-only: the directories listed, /dev (%s), /proc of its own processes", WorkDir, strings.Join(devices, ", "))
	line("landlock: version %d or later, for the same files", minLandlock)
	if s.Loopback {
		line("network: a loopback interface of its own, nothing else")
	} else {
		line("network: none")
	}
	line("cgroup: limits on memory without swap, processes and processor time; the whole job is killed at its end")
	line("open files: at most %d; no core dumps", maxFiles)
	line("devices: ioctl %x; prctl %x", ioctls, prctls)
	line("seccomp: what is not allowed is refused")
	for _, i := range seccompFilter(s.Loopback) {
		fmt.Fprintf(&b, "%04x %08x %d %d\n", i.Code, i.K, i.Jt, i.Jf)
	}
	return b.String()
}
