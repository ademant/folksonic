//go:build unix

package analysis

import (
	"os/exec"
	"testing"
)

// The peak resident size of a finished child is reported in bytes.
func TestPeakRSSOfChild(t *testing.T) {
	cmd := exec.Command("sh", "-c", "true")
	if err := cmd.Run(); err != nil {
		t.Skip("sh not available:", err)
	}
	if got := peakRSSBytes(cmd.ProcessState); got < 100<<10 {
		t.Fatalf("peak RSS of sh = %d bytes, want at least 100 KiB", got)
	}
	if got := peakRSSBytes(nil); got != 0 {
		t.Fatalf("nil state: %d, want 0", got)
	}
}
