//go:build !unix

package analysis

import "os"

// peakRSSBytes is unknown on this platform.
func peakRSSBytes(*os.ProcessState) int64 { return 0 }
