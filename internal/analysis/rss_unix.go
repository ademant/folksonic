//go:build unix

package analysis

import (
	"os"
	"runtime"
	"syscall"
)

// peakRSSBytes is the largest resident size of a finished child, 0 when it is
// unknown. Maxrss is in kilobytes on Linux and in bytes on macOS.
func peakRSSBytes(ps *os.ProcessState) int64 {
	if ps == nil {
		return 0
	}
	ru, ok := ps.SysUsage().(*syscall.Rusage)
	if !ok {
		return 0
	}
	if runtime.GOOS == "darwin" {
		return int64(ru.Maxrss)
	}
	return int64(ru.Maxrss) * 1024
}
