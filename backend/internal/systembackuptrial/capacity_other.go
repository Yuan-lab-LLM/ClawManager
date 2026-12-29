//go:build !linux

package systembackuptrial

import "os"

func importCapacity(_ *os.Root) (*volumeCapacity, error) { return nil, errConfig }

func archiveCapacity(_ *os.Root) (*volumeCapacity, error) { return nil, errConfig }
