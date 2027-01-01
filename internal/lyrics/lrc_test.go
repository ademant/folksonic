package lyrics

import (
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	for name, c := range map[string]struct {
		in     string
		synced bool
		want   []Line
	}{
		"plain":             {"One\r\n\r\n[Chorus]\nTwo", false, []Line{{0, "One"}, {0, ""}, {0, "[Chorus]"}, {0, "Two"}}},
		"plain with meta":   {"[ar:X]\nOne", false, []Line{{0, "[ar:X]"}, {0, "One"}}},
		"formats":           {"[00:01]a\n[00:02.5]b\n[00:03.25]c\n[00:04.125]d\n[01:00:05.00]e\n[0:06:50]f", true, []Line{{1000, "a"}, {2500, "b"}, {3250, "c"}, {4125, "d"}, {410000, "f"}, {3605000, "e"}}},
		"several times":     {"[00:10.00][00:30.00]Refrain\n[00:20.00]Verse", true, []Line{{10000, "Refrain"}, {20000, "Verse"}, {30000, "Refrain"}}},
		"meta and pause":    {"\ufeff[ar:A]\n[ti:T: U]\n\n[00:01.00] a \n[00:02.00]", true, []Line{{1000, "a"}, {2000, ""}}},
		"offset":            {"[offset:+500]\n[00:00.20]a\n[00:02.00]b", true, []Line{{0, "a"}, {1500, "b"}}},
		"negative offset":   {"[00:02.00]b\n[offset:-500]", true, []Line{{2500, "b"}}},
		"bad offset":        {"[offset:soon]\n[00:02.00]b", true, []Line{{2000, "b"}}},
		"words":             {"[00:01.00]<00:01.00>One <00:01.50>two<00:02.00>three", true, []Line{{1000, "One two three"}}},
		"line without time": {"[00:01.00]a\nmore\n[00:02.00]b", true, []Line{{1000, "a"}, {1000, "more"}, {2000, "b"}}},
		"malformed":         {"[00:99.00]a\n[xx:01]b\n[00:01.00", false, []Line{{0, "[00:99.00]a"}, {0, "[xx:01]b"}, {0, "[00:01.00"}}},
	} {
		got, synced := Parse(c.in)
		if synced != c.synced || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v %v, want %v %v", name, synced, got, c.synced, c.want)
		}
	}
}

func TestPlain(t *testing.T) {
	if got := Plain("a\r\n[x]"); got != "a\r\n[x]" {
		t.Errorf("untimed lyrics changed: %q", got)
	}
	if got := Plain("[ar:x]\n[00:01.00]a\n[00:02.00]b"); got != "a\nb" {
		t.Errorf("%q", got)
	}
}
