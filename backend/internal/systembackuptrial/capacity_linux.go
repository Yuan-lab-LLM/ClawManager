package systembackuptrial

import (
	"golang.org/x/sys/unix"
	"os"
)

func archiveCapacity(root *os.Root) (*volumeCapacity, error) {
	return mountedCapacity(root, true)
}

func importCapacity(root *os.Root) (*volumeCapacity, error) { return mountedCapacity(root, false) }

func mountedCapacity(root *os.Root, requireWrite bool) (*volumeCapacity, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	var fs unix.Statfs_t
	if err := unix.Fstatfs(int(dir.Fd()), &fs); err != nil || fs.Bsize <= 0 || requireWrite && fs.Flags&unix.ST_RDONLY != 0 {
		return nil, errConfig
	}
	return volumeSizes(uint64(fs.Blocks), uint64(fs.Bavail), uint64(fs.Bsize))
}
