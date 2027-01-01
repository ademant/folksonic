package scanner

import (
	"io/fs"
	"syscall"
)

// changeTime is the file's change time (ctime) in nanoseconds. Programs cannot
// set it, unlike the modification time. ok is false where it is not known.
func changeTime(info fs.FileInfo) (ns int64, ok bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return st.Ctim.Nano(), true
}
