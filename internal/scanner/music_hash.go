package scanner

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"math"
	"os"
	"time"

	"github.com/tsirysndr/tinysonic/internal/logging"
)

// The music hash identifies the audio of a file without its tags (#282). It
// survives retagging, renaming and moving, and changes when the audio is
// another one. It is stored with its type, and only hashes of one type compare:
//
//	flac-md5:…  the MD5 of the decoded audio, which every FLAC file carries
//	sha256:…    SHA-256 over the encoded audio as it is in the file
//
// Formats without a reader, and files a reader does not understand, have none.

// errNoMusicHash is a file whose audio cannot be told from its tags.
var errNoMusicHash = errors.New("no music hash for this file")

// noMusicHash is stored for such a file, so it is not tried again until it
// changes. A song whose hash was not calculated yet has NULL.
const noMusicHash = ""

// musicHash calculates the music hash of the file at path. FLAC costs one short
// read, other formats are read in full.
func musicHash(ctx context.Context, path string) (h string, err error) {
	defer func() {
		if v := recover(); v != nil {
			h, err = "", fmt.Errorf("%w: %v", errNoMusicHash, v)
		}
	}()
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	r := ctxReaderAt{ctx, f}
	sum := sha256.New()
	switch sniffFormat(f) {
	case kindFLAC:
		md5, audio, err := flacAudio(r)
		if err != nil {
			return "", err
		}
		if md5 != "" {
			return "flac-md5:" + md5, nil
		}
		err = hashRange(sum, r, audio, trimTagsAtEnd(r, audio, st.Size()))
		if err != nil {
			return "", err
		}
	case kindMP3:
		start := skipTagsAtStart(r)
		if err := hashRange(sum, r, start, trimTagsAtEnd(r, start, st.Size())); err != nil {
			return "", err
		}
	case kindMP4:
		if err := hashMP4(sum, r, st.Size()); err != nil {
			return "", err
		}
	case kindWAV:
		if err := hashWAV(sum, r, st.Size()); err != nil {
			return "", err
		}
	case kindOggVorbis:
		if err := hashOggPackets(sum, io.NewSectionReader(r, 0, st.Size()), 3); err != nil {
			return "", err
		}
	case kindOggOpus:
		if err := hashOggPackets(sum, io.NewSectionReader(r, 0, st.Size()), 2); err != nil {
			return "", err
		}
	default:
		return "", errNoMusicHash
	}
	return "sha256:" + hex.EncodeToString(sum.Sum(nil)), nil
}

// ctxReaderAt stops reading once its context is done.
type ctxReaderAt struct {
	ctx context.Context
	r   io.ReaderAt
}

func (c ctxReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.ReadAt(p, off)
}

func readBytes(r io.ReaderAt, off int64, n int) ([]byte, error) {
	b := make([]byte, n)
	_, err := io.ReadFull(io.NewSectionReader(r, off, int64(n)), b)
	return b, err
}

// hashRange adds the bytes from start to end. An empty range is no audio.
func hashRange(h hash.Hash, r io.ReaderAt, start, end int64) error {
	if end <= start {
		return errNoMusicHash
	}
	_, err := io.CopyBuffer(h, io.NewSectionReader(r, start, end-start), make([]byte, 256<<10))
	return err
}

// id3v2End is where an ID3v2 tag at off ends, or off when there is none.
func id3v2End(r io.ReaderAt, off int64) int64 {
	h, err := readBytes(r, off, 10)
	if err != nil || string(h[:3]) != "ID3" {
		return off
	}
	end := off + 10 + (int64(h[6]&0x7f)<<21 | int64(h[7]&0x7f)<<14 | int64(h[8]&0x7f)<<7 | int64(h[9]&0x7f))
	if h[5]&0x10 != 0 { // footer
		end += 10
	}
	return end
}

// skipTagsAtStart is where the audio of an MP3 starts: after the ID3v2 tags and
// any zero bytes that editors leave behind them.
func skipTagsAtStart(r io.ReaderAt) int64 {
	off := int64(0)
	for range 8 {
		end := id3v2End(r, off)
		if end == off {
			break
		}
		off = end
	}
	br := bufio.NewReader(io.NewSectionReader(r, off, math.MaxInt64-off))
	for {
		b, err := br.ReadByte()
		if err != nil || b != 0 {
			return off
		}
		off++
	}
}

// trimTagsAtEnd is where the audio ends: before ID3v1 and APEv2 tags.
func trimTagsAtEnd(r io.ReaderAt, start, end int64) int64 {
	for range 8 {
		if b, err := readBytes(r, end-128, 3); end-128 >= start && err == nil && string(b) == "TAG" {
			end -= 128
			continue
		}
		b, err := readBytes(r, end-32, 32)
		if end-32 < start || err != nil || string(b[:8]) != "APETAGEX" {
			return end
		}
		size := int64(binary.LittleEndian.Uint32(b[12:])) // items and footer
		if binary.LittleEndian.Uint32(b[20:])&(1<<31) != 0 {
			size += 32 // header
		}
		if size < 32 || end-size < start {
			return end
		}
		end -= size
	}
	return end
}

// flacAudio returns the MD5 from STREAMINFO, empty when the encoder left it
// out, and where the audio frames start.
func flacAudio(r io.ReaderAt) (md5 string, audio int64, err error) {
	off := id3v2End(r, 0) + 4 // the fLaC marker
	for first := true; ; first = false {
		h, err := readBytes(r, off, 4)
		if err != nil {
			return "", 0, errNoMusicHash
		}
		size := int64(h[1])<<16 | int64(h[2])<<8 | int64(h[3])
		if first {
			if h[0]&0x7f != 0 || size < 34 {
				return "", 0, errNoMusicHash
			}
			info, err := readBytes(r, off+4, 34)
			if err != nil {
				return "", 0, errNoMusicHash
			}
			if sum := info[18:34]; !bytes.Equal(sum, make([]byte, 16)) {
				return hex.EncodeToString(sum), 0, nil
			}
		}
		off += 4 + size
		if h[0]&0x80 != 0 {
			return "", off, nil
		}
	}
}

// hashMP4 adds the content of every mdat box, which holds the audio.
func hashMP4(h hash.Hash, r io.ReaderAt, size int64) error {
	found := false
	for off := int64(0); off+8 <= size; {
		b, err := readBytes(r, off, 8)
		if err != nil {
			return err
		}
		n, head := int64(binary.BigEndian.Uint32(b)), int64(8)
		switch n {
		case 0: // to the end of the file
			n = size - off
		case 1: // 64-bit size
			l, err := readBytes(r, off+8, 8)
			if err != nil {
				return err
			}
			n, head = int64(binary.BigEndian.Uint64(l)), 16
		}
		if n < head || n > size-off {
			return errNoMusicHash
		}
		if string(b[4:]) == "mdat" && n > head {
			if err := hashRange(h, r, off+head, off+n); err != nil {
				return err
			}
			found = true
		}
		off += n
	}
	if !found {
		return errNoMusicHash
	}
	return nil
}

// hashWAV adds the data chunk.
func hashWAV(h hash.Hash, r io.ReaderAt, size int64) error {
	for off := int64(12); off+8 <= size; {
		b, err := readBytes(r, off, 8)
		if err != nil {
			return err
		}
		n := int64(binary.LittleEndian.Uint32(b[4:]))
		if string(b[:4]) == "data" {
			if n == 0 || n == math.MaxUint32 { // written to a pipe
				n = size
			}
			return hashRange(h, r, off+8, min(off+8+n, size))
		}
		off += 8 + n + n&1
	}
	return errNoMusicHash
}

// hashOggPackets adds the packets after the first skip ones, which hold the
// tags. Larger tags move the audio to other pages with other numbers, so the
// pages themselves are left out. Files with several streams have no hash.
func hashOggPackets(h hash.Hash, r io.Reader, skip int) error {
	br := bufio.NewReaderSize(r, 256<<10)
	var serial uint32
	var segments [255]byte
	data := make([]byte, 255*255)
	any := false
	for page := 0; ; page++ {
		var hdr [27]byte
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			if any && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)) {
				return nil
			}
			return errNoMusicHash
		}
		if string(hdr[:4]) != "OggS" {
			return errNoMusicHash
		}
		id := binary.LittleEndian.Uint32(hdr[14:])
		if page == 0 {
			serial = id
		} else if id != serial {
			return errNoMusicHash
		}
		table := segments[:hdr[26]]
		if _, err := io.ReadFull(br, table); err != nil {
			return errNoMusicHash
		}
		for _, n := range table {
			if _, err := io.ReadFull(br, data[:n]); err != nil {
				return errNoMusicHash
			}
			if skip == 0 {
				h.Write(data[:n])
				any = any || n > 0
			} else if n < 255 {
				skip--
			}
		}
	}
}

// HashPending calculates the missing music hashes one song after the other. It
// rests as long as it worked, so it stays in the background, and returns when a
// scan starts: the scan is followed by another call. A call while another one
// runs makes that one look again.
func HashPending(ctx context.Context, pool *sql.DB, progress *Progress) error {
	progress.hashAgain.Store(true)
	for progress.hashAgain.Load() && progress.hashing.CompareAndSwap(false, true) {
		progress.hashAgain.Store(false)
		err := hashPending(ctx, pool, progress)
		progress.hashing.Store(false)
		if err != nil || ctx.Err() != nil {
			return err
		}
	}
	return nil
}

func hashPending(ctx context.Context, pool *sql.DB, progress *Progress) error {
	type pending struct {
		id, path      string
		size, mtimeMs int64
	}
	var todo []pending
	rows, err := pool.QueryContext(ctx, `SELECT id, path, file_size, file_mtime_ms FROM songs
		WHERE music_hash IS NULL AND file_size IS NOT NULL AND file_mtime_ms IS NOT NULL ORDER BY path`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var p pending
		if err := rows.Scan(&p.id, &p.path, &p.size, &p.mtimeMs); err != nil {
			return err
		}
		todo = append(todo, p)
	}
	if err := rows.Err(); err != nil || len(todo) == 0 {
		return err
	}
	logging.Infof("music hash: %d songs without one", len(todo))
	done := 0
	for _, p := range todo {
		if progress.Running() {
			logging.Infof("music hash: %d of %d done, paused for a scan", done, len(todo))
			return nil
		}
		start := time.Now()
		st, err := os.Stat(p.path)
		if err != nil || st.Size() != p.size || st.ModTime().UnixMilli() != p.mtimeMs {
			continue // changed or away: the next scan deals with it
		}
		h, err := musicHash(ctx, p.path)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			if !errors.Is(err, errNoMusicHash) {
				logging.Warnf("music hash: %s: %v", p.path, err)
				continue // perhaps a passing read error
			}
			h = noMusicHash
		}
		if _, err := pool.ExecContext(ctx, `UPDATE songs SET music_hash = ? WHERE id = ? AND path = ?
			AND file_size = ? AND file_mtime_ms = ?`, h, p.id, p.path, p.size, p.mtimeMs); err != nil {
			return err
		}
		done++
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Since(start)):
		}
	}
	logging.Infof("music hash: done, %d of %d calculated", done, len(todo))
	return nil
}
