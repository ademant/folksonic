package scanner

import (
	"encoding/binary"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/tsirysndr/tinysonic/internal/logging"
)

// The tag library keeps one value per field: the last one of repeated Vorbis
// fields, and all values of an ID3 frame joined without a separator (#292). Here
// the fields that can hold several are read with every value, in file order
// (#265). A value is never split: "AC/DC" and "Simon & Garfunkel" are one.

// tagValues are the values per field, under the names Vorbis comments use.
type tagValues map[string][]string

// tagFields are the names, by the frames and atoms of the other formats.
var tagFields = map[string]string{
	"TIT2": "TITLE", "TALB": "ALBUM", "TPE1": "ARTIST", "TPE2": "ALBUMARTIST", "TCON": "GENRE", "TCMP": "COMPILATION",
	"TT2": "TITLE", "TAL": "ALBUM", "TP1": "ARTIST", "TP2": "ALBUMARTIST", "TCO": "GENRE", "TCP": "COMPILATION",
	"\xa9nam": "TITLE", "\xa9alb": "ALBUM", "\xa9ART": "ARTIST", "aART": "ALBUMARTIST", "\xa9gen": "GENRE", "cpil": "COMPILATION",
}

// freeFields are fields that ID3 and MP4 hold by a description instead. Vorbis
// comments use the names on the right.
var freeFields = map[string]string{
	"ARTISTS": "ARTISTS", "ALBUMARTISTS": "ALBUMARTISTS", "ALBUM ARTISTS": "ALBUMARTISTS",
	"MUSICBRAINZ ARTIST ID": "MUSICBRAINZ_ARTISTID", "MUSICBRAINZ ALBUM ARTIST ID": "MUSICBRAINZ_ALBUMARTISTID",
}

// maxTextFrame bounds one text field, maxTagFrames how many fields are looked
// at, so a damaged size cannot make the scanner read or loop for long.
const (
	maxTextFrame = 64 << 10
	maxTagFrames = 10_000
)

func (v tagValues) add(field, value string) {
	value = strings.TrimSpace(strings.Trim(value, "\ufeff\x00"))
	if field == "" || value == "" {
		return
	}
	if !slices.ContainsFunc(v[field], func(o string) bool { return strings.EqualFold(o, value) }) {
		v[field] = append(v[field], value)
	}
}

// readTagValues reads the fields of the file at path. Formats without a reader
// have none, and neither have fields that cannot be read this way.
func readTagValues(path, suffix string) tagValues {
	v := tagValues{}
	if comments, err := readVorbisComments(path, suffix); err == nil {
		for _, c := range comments {
			v.add(c.Name, c.Value)
		}
		return v
	}
	f, err := os.Open(path)
	if err != nil {
		return v
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return v
	}
	if head, err := readBytes(f, 4, 4); err == nil && string(head) == "ftyp" {
		v.readMP4(f, st.Size())
	} else if err := v.readID3(f); err != nil {
		logging.Debugf("scan %s: ID3 values: %v", path, err)
	}
	return v
}

// readID3 reads an ID3v2 tag at the start of r. An unsynchronised tag is left to
// the tag library.
func (v tagValues) readID3(r io.ReaderAt) error {
	h, err := readBytes(r, 0, 10)
	if err != nil || string(h[:3]) != "ID3" || h[3] < 2 || h[3] > 4 || h[5]&0x80 != 0 {
		return nil
	}
	version := h[3]
	end := min(id3v2End(r, 0), maxTagBytes)
	at := int64(10)
	if version > 2 && h[5]&0x40 != 0 { // extended header
		b, err := readBytes(r, at, 4)
		if err != nil {
			return err
		}
		if version == 3 {
			at += 4 + int64(binary.BigEndian.Uint32(b))
		} else {
			at += syncsafe(b)
		}
	}
	idLen, headLen := 4, int64(10)
	if version == 2 {
		idLen, headLen = 3, 6
	}
	for range maxTagFrames {
		if at+headLen > end {
			return nil
		}
		b, err := readBytes(r, at, int(headLen))
		if err != nil {
			return err
		}
		if b[0] == 0 { // padding
			return nil
		}
		id := string(b[:idLen])
		var size int64
		skip := int64(0)
		usable := true
		switch version {
		case 2:
			size = int64(b[3])<<16 | int64(b[4])<<8 | int64(b[5])
		case 3:
			size = int64(binary.BigEndian.Uint32(b[4:]))
			usable = b[9] == 0
		case 4:
			size = syncsafe(b[4:8])
			// Old versions of iTunes wrote plain sizes. They differ from 128 on;
			// the one that leads to another frame or the end is right.
			if plain := int64(binary.BigEndian.Uint32(b[4:])); plain != size && !frameAt(r, at+headLen+size, end) && frameAt(r, at+headLen+plain, end) {
				size = plain
			}
			usable = b[9]&^0x41 == 0 // no compression, encryption or unsynchronisation
			if b[9]&0x40 != 0 {      // grouping byte
				skip++
			}
			if b[9]&0x01 != 0 { // data length
				skip += 4
			}
		}
		body := at + headLen
		at = body + size
		if at > end {
			return errTagDamaged
		}
		free := id == "TXXX" || id == "TXX"
		if !usable || size <= skip || size > maxTextFrame || !free && tagFields[id] == "" {
			continue
		}
		text, err := readBytes(r, body+skip, int(size-skip))
		if err != nil {
			return err
		}
		values := id3Text(text)
		field := tagFields[id]
		if free {
			if len(values) == 0 {
				continue
			}
			field, values = freeFields[strings.ToUpper(strings.TrimPrefix(values[0], "\ufeff"))], values[1:]
		}
		for _, s := range values {
			if field == "GENRE" {
				s = genreName(s)
			}
			v.add(field, s)
		}
	}
	return nil
}

var errTagDamaged = io.ErrUnexpectedEOF

func syncsafe(b []byte) int64 {
	return int64(b[0]&0x7f)<<21 | int64(b[1]&0x7f)<<14 | int64(b[2]&0x7f)<<7 | int64(b[3]&0x7f)
}

var frameID = regexp.MustCompile(`^[A-Z][A-Z0-9]{3}$`)

// frameAt reports whether a frame, the padding or the end of the tag is at off.
func frameAt(r io.ReaderAt, off, end int64) bool {
	if off >= end {
		return off == end
	}
	b, err := readBytes(r, off, 4)
	return err == nil && (b[0] == 0 || frameID.Match(b))
}

// id3Text decodes a text frame and splits it at the NUL between two values.
func id3Text(b []byte) []string {
	if len(b) < 2 {
		return nil
	}
	enc, b := b[0], b[1:]
	var s string
	switch enc {
	case 0:
		r := make([]rune, len(b))
		for i, c := range b {
			r[i] = rune(c)
		}
		s = string(r)
	case 1, 2:
		var order binary.ByteOrder = binary.BigEndian
		if enc == 1 && b[0] == 0xFF {
			order = binary.LittleEndian
		}
		u := make([]uint16, len(b)/2)
		for i := range u {
			u[i] = order.Uint16(b[2*i:])
		}
		s = string(utf16.Decode(u))
	case 3:
		s = strings.ToValidUTF8(string(b), "\ufffd")
	default:
		return nil
	}
	return strings.Split(s, "\x00")
}

var genreNumber = regexp.MustCompile(`^\(?(\d{1,3})\)?$`)

// genreName replaces a genre number, as in "17" or "(17)", by its name.
func genreName(s string) string {
	if m := genreNumber.FindStringSubmatch(strings.Trim(s, "\ufeff ")); m != nil {
		if n, _ := strconv.Atoi(m[1]); n < len(id3Genres) {
			return id3Genres[n]
		}
	}
	return s
}

// readMP4 reads moov/udta/meta/ilst, where each item holds its values as data
// boxes. Items named ---- have their name in a box of their own.
func (v tagValues) readMP4(r io.ReaderAt, size int64) {
	err := mp4Boxes(r, 0, size, func(kind string, from, to int64) error { return v.mp4Box(r, kind, from, to) })
	if err != nil {
		logging.Debugf("scan: MP4 values: %v", err)
	}
}

func (v tagValues) mp4Box(r io.ReaderAt, kind string, from, to int64) error {
	walk := func(from int64) error {
		return mp4Boxes(r, from, to, func(kind string, from, to int64) error { return v.mp4Box(r, kind, from, to) })
	}
	switch kind {
	case "moov", "udta":
		return walk(from)
	case "meta":
		return walk(from + 4) // version and flags
	case "ilst":
		return mp4Boxes(r, from, to, func(item string, from, to int64) error {
			field := tagFields[item]
			if field == "" && item != "----" {
				return nil
			}
			return mp4Boxes(r, from, to, func(kind string, from, to int64) error {
				if to-from < 4 || to-from > maxTextFrame || kind != "name" && kind != "data" {
					return nil
				}
				b, err := readBytes(r, from, int(to-from))
				if err != nil {
					return err
				}
				switch {
				case kind == "name":
					field = freeFields[strings.ToUpper(string(b[4:]))]
				case len(b) > 8 && item == "cpil":
					v.add(field, strconv.Itoa(int(b[8])))
				case len(b) > 8:
					v.add(field, strings.ToValidUTF8(string(b[8:]), "\ufffd"))
				}
				return nil
			})
		})
	}
	return nil
}

// first is the value for the single field: the first of several, else what the
// tag library read.
func (v tagValues) first(field, single string) string {
	if len(v[field]) > 1 {
		return v[field][0]
	}
	return single
}

// people are the artists of a song or album: the list field where there is one,
// for which the name field is the spelling to show ("A feat. B"), else the
// values of the name field.
func (v tagValues) people(listField, nameField, single string) []string {
	if l := v[listField]; len(l) > 0 {
		return l
	}
	if l := v[nameField]; len(l) > 1 {
		return l
	}
	if single == "" {
		return nil
	}
	return []string{single}
}

var uuidInText = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)

// ids are the MusicBrainz IDs of n artists, in their order. When their numbers
// differ it is not known which belongs to whom, and there are none.
func (v tagValues) ids(field string, n int) []string {
	out := uuidInText.FindAllString(strings.Join(v[field], "\x00"), -1)
	if len(out) != n {
		return make([]string, n)
	}
	for i := range out {
		out[i] = strings.ToLower(out[i])
	}
	return out
}

func (v tagValues) compilation() bool {
	return len(v["COMPILATION"]) > 0 && v["COMPILATION"][0] == "1"
}
