package systembackuptrial

import (
	"context"
	"io"
	"math"
	"os"
	"strings"
)

// Count the logical bytes of actual archive files on this mount, including
// receipts and partly removed archives. Do not follow links or infer usage
// from historical sizes. An incomplete scan is never reported as zero.
func archiveUsage(ctx context.Context, root *os.Root) *uint64 {
	dir, err := root.Open(".")
	if err != nil {
		return nil
	}
	defer dir.Close()
	var total uint64
	for {
		names, err := dir.Readdirnames(128)
		if err == io.EOF {
			return &total
		}
		if err != nil || ctx.Err() != nil {
			return nil
		}
		for _, name := range names {
			id, suffix, ok := strings.Cut(name, ".")
			if !ok || !taskID.MatchString(id) || (suffix != "trial" && suffix != "lite" && suffix != "receipt") {
				continue
			}
			info, err := root.Lstat(name)
			if err != nil || !info.Mode().IsRegular() || info.Size() < 0 || uint64(info.Size()) > math.MaxUint64-total {
				return nil
			}
			total += uint64(info.Size())
		}
	}
}
