package audioinfo

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"math"
	"os"
)

// Duration readers for AIFF, WavPack, raw AAC and WMA (#274). They read the
// headers with positioned reads of a few bytes and return 0 for anything they
// do not understand.

// maxChunks bounds how many chunks, blocks or objects a reader walks in search
// of the one it needs, so a damaged file cannot keep the scan busy.
const maxChunks = 10_000

// readAt reads exactly n bytes at off.
func readAt(r io.ReaderAt, off int64, n int) ([]byte, bool) {
	b := make([]byte, n)
	if _, err := io.ReadFull(io.NewSectionReader(r, off, int64(n)), b); err != nil {
		return nil, false
	}
	return b, true
}

// samplesToMs converts a number of samples, or returns 0 when the values make
// no sense.
func samplesToMs(samples uint64, rate float64) int64 {
	if rate < 1 || math.IsInf(rate, 0) || math.IsNaN(rate) {
		return 0
	}
	ms := float64(samples) * 1000 / rate
	if ms > math.MaxInt32*1000 { // some 68 years: a damaged header
		return 0
	}
	return int64(ms)
}

// probeAIFF reads the number of frames and the sample rate from the COMM chunk.
func probeAIFF(f io.ReaderAt) int64 {
	head, ok := readAt(f, 0, 12)
	if !ok || string(head[:4]) != "FORM" || string(head[8:11]) != "AIF" {
		return 0
	}
	off := int64(12)
	for range maxChunks {
		h, ok := readAt(f, off, 8)
		if !ok {
			return 0
		}
		size := int64(binary.BigEndian.Uint32(h[4:]))
		if string(h[:4]) == "COMM" {
			c, ok := readAt(f, off+8, 18)
			if !ok {
				return 0
			}
			return samplesToMs(uint64(binary.BigEndian.Uint32(c[2:])), extendedFloat(c[8:18]))
		}
		off += 8 + size + size&1 // chunks are padded to an even length
	}
	return 0
}

// extendedFloat decodes the 80-bit floating point number AIFF uses for the
// sample rate.
func extendedFloat(b []byte) float64 {
	exp := int(binary.BigEndian.Uint16(b) & 0x7fff)
	return math.Ldexp(float64(binary.BigEndian.Uint64(b[2:])), exp-16383-63)
}

var wavPackRates = [15]float64{6000, 8000, 9600, 11025, 12000, 16000, 22050, 24000,
	32000, 44100, 48000, 64000, 88200, 96000, 192000}

const wavPackHeader = 32

// probeWavPack reads the total samples and the sample rate from the first
// audio block. An encoder that wrote to a pipe leaves the total unknown; the
// block headers are then walked to the last one. DSD files count differently
// and give 0.
func probeWavPack(f io.ReaderAt) int64 {
	var rate float64
	var end uint64 // of the last block seen
	off := int64(0)
	for n := 0; ; n++ {
		h, ok := readAt(f, off, wavPackHeader)
		if !ok || string(h[:4]) != "wvpk" {
			break
		}
		size := int64(binary.LittleEndian.Uint32(h[4:]))
		if size < wavPackHeader-8 {
			break
		}
		if samples := binary.LittleEndian.Uint32(h[20:]); samples > 0 {
			if rate == 0 {
				flags := binary.LittleEndian.Uint32(h[24:])
				if flags&(1<<31) != 0 {
					return 0
				}
				if i := flags >> 23 & 0xf; i < 15 {
					rate = wavPackRates[i]
				} else if rate = wavPackCustomRate(f, off+wavPackHeader, off+8+size); rate == 0 {
					return 0
				}
				if low := binary.LittleEndian.Uint32(h[12:]); low != math.MaxUint32 {
					high := uint64(h[11])
					return samplesToMs(uint64(low)+high<<32-high, rate)
				}
			}
			end = uint64(h[10])<<32 + uint64(binary.LittleEndian.Uint32(h[16:])) + uint64(samples)
		} else if rate == 0 && n > maxChunks {
			break
		}
		off += 8 + size
	}
	return samplesToMs(end, rate)
}

// wavPackCustomRate finds the sample rate in the metadata of the block between
// off and end, for rates that are not in the table.
func wavPackCustomRate(f io.ReaderAt, off, end int64) float64 {
	const idSampleRate = 0x27
	for range maxChunks {
		h, ok := readAt(f, off, 2)
		if !ok || off >= end {
			return 0
		}
		id, size := h[0], int64(h[1])*2
		off += 2
		if id&0x80 != 0 { // large block: 24-bit size
			more, ok := readAt(f, off, 2)
			if !ok {
				return 0
			}
			size += int64(more[0])<<9 | int64(more[1])<<17
			off += 2
		}
		if id&0x3f == idSampleRate {
			b, ok := readAt(f, off, 3)
			if !ok || size < 4 {
				return 0
			}
			return float64(uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16)
		}
		off += size
	}
	return 0
}

// id3v2Len is the length of an ID3v2 tag at the start of the file, 0 without.
func id3v2Len(f io.ReaderAt) int64 {
	h, ok := readAt(f, 0, 10)
	if !ok || string(h[:3]) != "ID3" {
		return 0
	}
	n := 10 + (int64(h[6]&0x7f)<<21 | int64(h[7]&0x7f)<<14 | int64(h[8]&0x7f)<<7 | int64(h[9]&0x7f))
	if h[5]&0x10 != 0 { // footer
		n += 10
	}
	return n
}

// probeAAC handles .aac, which holds either raw AAC (ADTS) or an MP4 file.
func probeAAC(f *os.File) int64 {
	if h, ok := readAt(f, 4, 4); ok && string(h) == "ftyp" {
		return probeMP4(f)
	}
	return probeADTS(f)
}

var adtsRates = [13]int64{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}

// probeADTS adds up the samples of every frame, as the MP3 reader does: the
// format has no header for the whole file. Damaged parts are skipped.
func probeADTS(f io.ReaderAt) int64 {
	r := bufio.NewReaderSize(io.NewSectionReader(f, id3v2Len(f), math.MaxInt64/2), 64<<10)
	var samples [len(adtsRates)]int64 // by sample rate, which may change
	total := func() (ms int64) {
		for i, n := range samples {
			ms += n * 1000 / adtsRates[i]
		}
		return ms
	}
	for {
		h, err := r.Peek(7)
		if err != nil {
			return total()
		}
		blocks := int64(h[6]&3) + 1
		length := int(h[3]&3)<<11 | int(h[4])<<3 | int(h[5])>>5
		rate := int(h[2] >> 2 & 0xf)
		if h[0] != 0xff || h[1]&0xf6 != 0xf0 || rate >= len(adtsRates) || length < 7 {
			_, _ = r.Discard(1)
			continue
		}
		if n, err := r.Discard(length); err != nil && n < length {
			return total() // cut off inside this frame
		}
		samples[rate] += blocks * 1024
	}
}

var (
	asfHeaderGUID = []byte{0x30, 0x26, 0xB2, 0x75, 0x8E, 0x66, 0xCF, 0x11, 0xA6, 0xD9, 0x00, 0xAA, 0x00, 0x62, 0xCE, 0x6C}
	asfFileGUID   = []byte{0xA1, 0xDC, 0xAB, 0x8C, 0x47, 0xA9, 0xCF, 0x11, 0x8E, 0xE4, 0x00, 0xC0, 0x0C, 0x20, 0x53, 0x65}
)

// probeASF reads the play duration from the file properties object of a WMA
// file. It includes the preroll, which is buffering time and not music.
func probeASF(f io.ReaderAt) int64 {
	head, ok := readAt(f, 0, 30)
	if !ok || !bytes.Equal(head[:16], asfHeaderGUID) {
		return 0
	}
	off := int64(30)
	for range min(binary.LittleEndian.Uint32(head[24:]), maxChunks) {
		h, ok := readAt(f, off, 24)
		if !ok {
			return 0
		}
		size := binary.LittleEndian.Uint64(h[16:])
		if bytes.Equal(h[:16], asfFileGUID) {
			// File ID (16), size, creation time, packets, play duration in
			// 100 ns, send duration, preroll in ms, flags.
			p, ok := readAt(f, off+24, 68)
			if !ok || p[64]&1 != 0 { // broadcast: the values are not valid
				return 0
			}
			play := binary.LittleEndian.Uint64(p[40:]) / 10_000
			preroll := binary.LittleEndian.Uint64(p[56:])
			if play <= preroll || play > math.MaxInt32*1000 {
				return 0
			}
			return int64(play - preroll)
		}
		if size < 24 || size > math.MaxInt32 {
			return 0
		}
		off += int64(size)
	}
	return 0
}
