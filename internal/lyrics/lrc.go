// Package lyrics reads the LRC format: lyrics with a time per line.
package lyrics

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Line is one line of lyrics. StartMs is 0 in untimed lyrics.
type Line struct {
	StartMs int64
	Text    string
}

var (
	timeMark = regexp.MustCompile(`^\[(?:(\d{1,2}):)?(\d{1,3}):([0-5]?\d)(?:\.(\d{1,3}))?\]`)
	wordMark = regexp.MustCompile(`<(?:\d{1,2}:)?\d{1,3}:[0-5]?\d(?:\.\d{1,3})?>`)
	metaLine = regexp.MustCompile(`^\[([A-Za-z#][A-Za-z_]*):(.*)\]$`)
)

// Parse splits text into lines. synced reports whether they are timed; then they
// are in order of time, lines such as [ar:…] are left out, and [offset:…] is
// taken into account. A line without a time among timed ones gets that of the
// line before. Untimed lyrics are returned as they are, line by line.
func Parse(text string) (lines []Line, synced bool) {
	raw := strings.Split(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), "\n")
	var timed []Line
	var offset, last int64
	for _, l := range raw {
		rest := strings.TrimSpace(strings.TrimPrefix(l, "\ufeff"))
		var starts []int64
		for {
			m := timeMark.FindStringSubmatch(rest)
			if m == nil {
				break
			}
			starts = append(starts, markMs(m))
			rest = strings.TrimSpace(rest[len(m[0]):])
		}
		if len(starts) == 0 {
			if m := metaLine.FindStringSubmatch(rest); m != nil {
				if strings.EqualFold(m[1], "offset") {
					offset, _ = strconv.ParseInt(strings.TrimSpace(m[2]), 10, 32)
				}
				continue
			}
			if rest == "" {
				continue
			}
			starts = []int64{last}
		} else {
			synced = true
			last = starts[len(starts)-1]
		}
		rest = strings.Join(strings.Fields(wordMark.ReplaceAllString(rest, " ")), " ")
		for _, ms := range starts {
			timed = append(timed, Line{StartMs: ms, Text: rest})
		}
	}
	if !synced {
		for _, l := range raw {
			lines = append(lines, Line{Text: l})
		}
		return lines, false
	}
	// A positive offset shows the lyrics earlier.
	for i := range timed {
		timed[i].StartMs = max(0, timed[i].StartMs-offset)
	}
	sort.SliceStable(timed, func(i, j int) bool { return timed[i].StartMs < timed[j].StartMs })
	return timed, true
}

// Plain is text without time marks. Untimed lyrics are not changed.
func Plain(text string) string {
	lines, synced := Parse(text)
	if !synced {
		return text
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = l.Text
	}
	return strings.Join(out, "\n")
}

// markMs is the time of a timeMark match: hours, minutes, seconds, fraction.
func markMs(m []string) int64 {
	n := func(s string) int64 { v, _ := strconv.ParseInt(s, 10, 64); return v }
	frac := m[4]
	for len(frac) < 3 {
		frac += "0"
	}
	return ((n(m[1])*60+n(m[2]))*60+n(m[3]))*1000 + n(frac)
}
