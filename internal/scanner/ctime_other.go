//go:build !linux

package scanner

import "io/fs"

// changeTime is not read on this platform; size and modification time decide
// whether a file changed.
func changeTime(fs.FileInfo) (ns int64, ok bool) { return 0, false }
