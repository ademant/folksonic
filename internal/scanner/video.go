package scanner

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"slices"
)

// errVideo is an MP4 file with a video track (#281).
var errVideo = errors.New("video file")

var errMP4 = errors.New("damaged MP4")

// mp4Boxes calls fn for each box between start and end with its type and the
// range of its content.
func mp4Boxes(r io.ReaderAt, start, end int64, fn func(kind string, from, to int64) error) error {
	// A real file has a few boxes per level; fragmented ones some thousand.
	for n := 0; start+8 <= end; n++ {
		if n > 1_000_000 {
			return errMP4
		}
		b, err := readBytes(r, start, 8)
		if err != nil {
			return err
		}
		size, head := int64(binary.BigEndian.Uint32(b)), int64(8)
		switch size {
		case 0: // to the end
			size = end - start
		case 1: // 64-bit size
			l, err := readBytes(r, start+8, 8)
			if err != nil {
				return err
			}
			size, head = int64(binary.BigEndian.Uint64(l)), 16
		}
		if size < head || size > end-start {
			return errMP4
		}
		if err := fn(string(b[4:]), start+head, start+size); err != nil {
			return err
		}
		start += size
	}
	return nil
}

// mp4Track is what tells a film from the chapter images of an audiobook.
type mp4Track struct {
	id      uint32
	handler string   // vide, soun, text, …
	codec   string   // of the first sample description
	still   bool     // images, by the object type of an mp4v track or a single frame
	chapter []uint32 // tracks that hold this track's chapters
}

// stillCodecs are image formats; a track of them is no film.
var stillCodecs = []string{"jpeg", "mjpa", "mjpb", "png ", "tiff", "gif "}

// hasVideoTrack reports whether an MP4 has a film in it. Covers are metadata
// and no track. Chapter images are a video track too, but of still images, or
// named as chapters by another track. A damaged header is no video.
func hasVideoTrack(r io.ReaderAt, size int64) bool {
	var tracks []mp4Track
	err := mp4Boxes(r, 0, size, func(kind string, from, to int64) error {
		if kind != "moov" {
			return nil
		}
		return mp4Boxes(r, from, to, func(kind string, from, to int64) error {
			if kind != "trak" {
				return nil
			}
			var t mp4Track
			if err := t.read(r, from, to); err != nil {
				return err
			}
			tracks = append(tracks, t)
			return nil
		})
	})
	if err != nil && len(tracks) == 0 {
		return false
	}
	var chapters []uint32
	for _, t := range tracks {
		chapters = append(chapters, t.chapter...)
	}
	return slices.ContainsFunc(tracks, func(t mp4Track) bool {
		return t.handler == "vide" && !t.still && !slices.Contains(stillCodecs, t.codec) && !slices.Contains(chapters, t.id)
	})
}

// read fills t from the boxes of a trak box.
func (t *mp4Track) read(r io.ReaderAt, from, to int64) error {
	return mp4Boxes(r, from, to, func(kind string, from, to int64) error {
		switch kind {
		case "mdia", "minf", "stbl", "tref":
			return t.read(r, from, to)
		case "tkhd":
			b, err := readBytes(r, from, 24)
			if err != nil {
				return err
			}
			if b[0] == 1 { // 64-bit times
				t.id = binary.BigEndian.Uint32(b[20:])
			} else {
				t.id = binary.BigEndian.Uint32(b[12:])
			}
		case "hdlr":
			// minf has a handler of its own in QuickTime files, after the one
			// of the media.
			if b, err := readBytes(r, from, 12); err == nil && t.handler == "" {
				t.handler = string(b[8:])
			}
		case "stsd":
			if b, err := readBytes(r, from, 16); err == nil {
				t.codec = string(b[12:])
			}
			if t.codec == "mp4v" {
				b, _ := readBytes(r, from, int(min(to-from, 4096)))
				t.still = t.still || imageObject(b)
			}
		case "stsz":
			if b, err := readBytes(r, from, 12); err == nil && binary.BigEndian.Uint32(b[8:]) == 1 {
				t.still = true
			}
		case "chap":
			for ; from+4 <= to && len(t.chapter) < 64; from += 4 {
				b, err := readBytes(r, from, 4)
				if err != nil {
					return err
				}
				t.chapter = append(t.chapter, binary.BigEndian.Uint32(b))
			}
		}
		return nil
	})
}

// imageObject reports whether an mp4v sample description holds JPEG or PNG
// images, which is how ffmpeg stores them. The type is in the esds box: an ES
// descriptor (tag 3) with a decoder configuration (tag 4) that starts with it.
func imageObject(stsd []byte) bool {
	_, b, ok := bytes.Cut(stsd, []byte("esds"))
	if !ok || len(b) < 4 {
		return false
	}
	b = b[4:]
	descriptor := func(tag byte) bool {
		if len(b) == 0 || b[0] != tag {
			return false
		}
		b = b[1:]
		for len(b) > 0 && b[0]&0x80 != 0 { // length, 7 bits per byte
			b = b[1:]
		}
		if len(b) > 0 {
			b = b[1:]
		}
		return true
	}
	if !descriptor(3) || len(b) < 3 {
		return false
	}
	b = b[3:]
	return descriptor(4) && len(b) > 0 && (b[0] == 0x6C || b[0] == 0x6D)
}

func isVideo(path string, size int64) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	return hasVideoTrack(f, size), nil
}
