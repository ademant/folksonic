package audioinfo

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func be(v any) []byte { b, _ := binary.Append(nil, binary.BigEndian, v); return b }
func le(v any) []byte { b, _ := binary.Append(nil, binary.LittleEndian, v); return b }

func join(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

// aiff has a chunk of odd length before COMM; 44100 Hz as an 80-bit float.
func aiff(frames uint32) []byte {
	rate := join(be(uint16(16383+15)), be(uint64(44100)<<48))
	return join([]byte("FORM"), be(uint32(100)), []byte("AIFF"),
		[]byte("NAME"), be(uint32(3)), []byte("abc\x00"),
		[]byte("COMM"), be(uint32(18)), be(uint16(2)), be(frames), be(uint16(16)), rate)
}

func wvBlock(total, index, samples, flags uint32, meta ...byte) []byte {
	return join([]byte("wvpk"), le(uint32(24+len(meta))), le(uint16(0x410)), []byte{0, 0},
		le(total), le(index), le(samples), le(flags), le(uint32(0)), meta)
}

// adtsFrame is a 44.1 kHz frame of n bytes.
func adtsFrame(n int) []byte {
	f := make([]byte, n)
	copy(f, []byte{0xFF, 0xF1, 0x50, byte(n >> 11 & 3), byte(n >> 3), byte(n << 5), 0xFC})
	return f
}

func asf(play100ns, prerollMs uint64, flags uint32) []byte {
	props := join(make([]byte, 40), le(play100ns), le(uint64(0)), le(prerollMs), le(flags), make([]byte, 12))
	other := join(make([]byte, 16), le(uint64(24+5)), make([]byte, 5))
	return join(asfHeaderGUID, le(uint64(0)), le(uint32(2)), []byte{1, 2},
		other, asfFileGUID, le(uint64(24+len(props))), props)
}

func probeBytes(t *testing.T, suffix string, data []byte) int64 {
	t.Helper()
	p := filepath.Join(t.TempDir(), "a."+suffix)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return Probe(p, suffix, int64(len(data))).DurationMs
}

func TestHeaderDurations(t *testing.T) {
	const rate44, custom = 9 << 23, 15 << 23
	id3 := join([]byte("ID3\x04\x00\x00\x00\x00\x00\x14"), bytes.Repeat([]byte{0xFF}, 20))
	frames := bytes.Repeat(adtsFrame(50), 441) // 1024 samples each
	for _, c := range []struct {
		name, suffix string
		data         []byte
		want         int64
	}{
		{"aiff", "aiff", aiff(44100 * 5), 5000},
		{"aif", "aif", aiff(22050), 500},
		{"wavpack", "wv", wvBlock(44100*5, 0, 22050, rate44), 5000},
		{"wavpack without a total", "wv", join(wvBlock(math.MaxUint32, 0, 22050, rate44), wvBlock(math.MaxUint32, 22050, 22050, rate44)), 1000},
		{"wavpack, first block without audio", "wv", join(wvBlock(math.MaxUint32, 0, 0, rate44, 1, 1, 0, 0), wvBlock(44100, 0, 22050, rate44)), 1000},
		{"wavpack, custom rate", "wv", wvBlock(50000, 0, 100, custom, 0x21, 1, 9, 9, 0x27, 2, 0x50, 0xC3, 0, 0), 1000},
		{"wavpack, custom rate missing", "wv", wvBlock(50000, 0, 100, custom), 0},
		{"wavpack dsd", "wv", wvBlock(44100, 0, 100, rate44|1<<31), 0},
		{"adts", "aac", frames, 10240},
		{"adts behind an ID3 tag", "aac", join(id3, frames), 10240},
		{"adts with a damaged part", "aac", join(frames[:50*200], []byte("garbage"), frames[50*200:]), 10240},
		{"adts cut off", "aac", frames[:len(frames)-10], 10216},
		{"wma", "wma", asf(66_000_000, 1600, 2), 5000},
		{"wma broadcast", "wma", asf(66_000_000, 1600, 1), 0},
		{"wma shorter than its preroll", "wma", asf(10_000, 1600, 0), 0},
	} {
		if got := probeBytes(t, c.suffix, c.data); got != c.want {
			t.Errorf("%s: %d ms, want %d", c.name, got, c.want)
		}
	}
}

// Truncated and damaged files give some number without a panic or a long read.
func TestHeaderDurationsOfDamagedFiles(t *testing.T) {
	start := time.Now()
	for suffix, data := range map[string][]byte{
		"aiff": aiff(44100), "wv": wvBlock(44100, 0, 100, 15<<23, 0x27, 2, 0x50, 0xC3, 0, 0),
		"aac": bytes.Repeat(adtsFrame(30), 3), "wma": asf(66_000_000, 1600, 2),
	} {
		p := filepath.Join(t.TempDir(), "a."+suffix)
		try := func(b []byte) {
			if err := os.WriteFile(p, b, 0o644); err != nil {
				t.Fatal(err)
			}
			if d := Probe(p, suffix, int64(len(b))).DurationMs; d < 0 {
				t.Errorf("%s: negative duration %d for % x", suffix, d, b)
			}
		}
		for i := range data {
			try(data[:i])
			for _, v := range []byte{0x00, 0x7F, 0xFF} {
				b := bytes.Clone(data)
				b[i] = v
				try(b)
			}
		}
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("took %s", d)
	}
}

// Files written by a real encoder, where ffmpeg is installed.
func TestDurationsOfRealFiles(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	for _, c := range []struct{ suffix, format string }{
		{"aiff", "aiff"}, {"wv", "wv"}, {"aac", "adts"}, {"wma", "asf"}, {"aac", "mp4"},
	} {
		for _, rate := range []string{"44100", "22050"} {
			p := filepath.Join(t.TempDir(), "a."+c.suffix)
			if out, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "sine=d=5:r="+rate, "-f", c.format, p).CombinedOutput(); err != nil {
				t.Logf("this ffmpeg cannot write %s: %v: %s", c.format, err, out)
				continue
			}
			st, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			// Encoders add up to some frames of padding.
			if got := Probe(p, c.suffix, st.Size()); got.DurationMs < 4900 || got.DurationMs > 5200 || got.BitrateKbps == 0 {
				t.Errorf("%s in %s at %s Hz: %+v, want about 5000 ms", c.suffix, c.format, rate, got)
			}
		}
	}
}
