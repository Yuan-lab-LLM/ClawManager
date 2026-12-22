package systembackuptrial

import (
	"os"

	"golang.org/x/sys/unix"
)

func restoreMountReadOnly(root *os.Root) (bool, error) {
	dir, err := root.Open(".")
	if err != nil {
		return false, err
	}
	defer dir.Close()
	var stat unix.Statfs_t
	if err := unix.Fstatfs(int(dir.Fd()), &stat); err != nil {
		return false, err
	}
	return stat.Flags&unix.ST_RDONLY != 0, nil
}

func writableWorkspaceMount(root *os.Root) bool {
	dir, err := root.Open(".")
	if err != nil {
		return false
	}
	defer dir.Close()
	var info unix.Statx_t
	var fs unix.Statfs_t
	fd := int(dir.Fd())
	return unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_BASIC_STATS, &info) == nil &&
		info.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0 &&
		unix.Fstatfs(fd, &fs) == nil && fs.Flags&unix.ST_RDONLY == 0
}
