package config

import (
	"testing"
	"time"
)

func TestScanRules(t *testing.T) {
	for extra, ok := range map[string]bool{
		"": true, `scan_exclude = ["samples/", "x/live", "*.part.mp3", "a[bc]"]`: true, "scan_hidden = true": true,
		`scan_exclude = ["a["]`: false, `scan_exclude = [""]`: false, `scan_exclude = ["/x"]`: false, `scan_exclude = ["../x"]`: false, `scan_exclude = ["a/**"]`: false,
		`scan_interval = "0"`: true, `scan_interval = "5m"`: true, `scan_interval = "4m59s"`: false, `scan_interval = "-1h"`: false, `scan_interval = "daily"`: false,
	} {
		if _, err := loadWith(t, extra); (err == nil) != ok {
			t.Errorf("%s: %v", extra, err)
		}
	}
	c, err := loadWith(t, "scan_interval = \"6h\"\nscan_exclude = [\"samples/\"]")
	if err != nil || c.ScanEvery != 6*time.Hour || c.ScanExclude[0] != "samples" {
		t.Errorf("%v %+v", err, c)
	}
	if c, _ := loadWith(t, ""); c.ScanEvery != 0 {
		t.Errorf("scheduled by default: %s", c.ScanEvery)
	}
}
