package jobs

import (
	"fmt"
	"syscall"
)

// localFilesystems are those on which creating a file exclusively and
// flushing it are known to hold across processes and crashes.
var localFilesystems = map[uint32]string{
	0xef53: "ext", 0x58465342: "xfs", 0x9123683e: "btrfs", 0x01021994: "tmpfs", 0x794c7630: "overlay",
	0xf2f52010: "f2fs", 0x2fc12fc1: "zfs", 0xca451a4e: "bcachefs",
}

func checkFilesystem(dir string) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return fmt.Errorf("%s: %w", dir, err)
	}
	if localFilesystems[uint32(st.Type)] == "" {
		return fmt.Errorf("%s is on a filesystem (type %#x) where an approval could be used twice", dir, uint32(st.Type))
	}
	return nil
}
