// Package mp4probe checks that a file is a plain, playable MP4, such as the
// ones Android MediaMuxer writes (moov after mdat), and reads its duration.
package mp4probe

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	amp4 "github.com/abema/go-mp4"
)

// ErrInvalid is wrapped by every error Duration returns.
var ErrInvalid = errors.New("mp4probe: not a playable MP4")

// maxTopLevelBoxes bounds the walk over top-level boxes (one seek and read
// each): a plain MP4 has a handful, a hostile file of 8-byte boxes millions.
const maxTopLevelBoxes = 1024

// maxMoovBytes bounds the moov box: go-mp4 reads each extracted box payload
// into memory (a hdlr name runs to the end of its box), so a crafted moov
// would cost memory in proportion to the file.
const maxMoovBytes = 64 << 20

// Duration returns the movie duration of the MP4 read from r. The file must
// start with ftyp, its top-level boxes (at most maxTopLevelBoxes) must cover
// it exactly, and it must hold exactly one moov of at most maxMoovBytes,
// before or after mdat, with at least one video track and an mvhd whose time
// scale and duration are non-zero (a fragmented MP4 has duration 0 and is
// rejected).
func Duration(r io.ReadSeeker) (time.Duration, error) {
	moov, err := findMoov(r)
	if err != nil {
		return 0, err
	}

	boxes, err := amp4.ExtractBoxesWithPayload(r, moov, []amp4.BoxPath{
		{amp4.BoxTypeMvhd()},
		{amp4.BoxTypeTrak(), amp4.BoxTypeMdia(), amp4.BoxTypeHdlr()},
	})
	if err != nil {
		return 0, fmt.Errorf("%w: moov: %w", ErrInvalid, err)
	}
	var mvhds []*amp4.Mvhd
	video := false
	for _, b := range boxes {
		switch p := b.Payload.(type) {
		case *amp4.Mvhd:
			mvhds = append(mvhds, p)
		case *amp4.Hdlr:
			if string(p.HandlerType[:]) == "vide" {
				video = true
			}
		}
	}

	if len(mvhds) != 1 {
		return 0, fmt.Errorf("%w: %d mvhd boxes in moov, want 1", ErrInvalid, len(mvhds))
	}
	scale, dur := uint64(mvhds[0].Timescale), mvhds[0].GetDuration()
	if scale == 0 || dur == 0 {
		return 0, fmt.Errorf("%w: mvhd time scale %d, duration %d", ErrInvalid, scale, dur)
	}
	secs := dur / scale
	if secs >= math.MaxInt64/uint64(time.Second) {
		return 0, fmt.Errorf("%w: mvhd duration %d/%d s is out of range", ErrInvalid, dur, scale)
	}
	if !video {
		return 0, fmt.Errorf("%w: no video track", ErrInvalid)
	}
	return time.Duration(secs)*time.Second + time.Duration(dur%scale)*time.Second/time.Duration(scale), nil
}

// findMoov walks the top-level boxes of r and returns the only moov.
func findMoov(r io.ReadSeeker) (*amp4.BoxInfo, error) {
	end, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if end == 0 {
		return nil, fmt.Errorf("%w: empty file", ErrInvalid)
	}
	fileSize := uint64(end)

	var moov *amp4.BoxInfo
	var hdr [amp4.LargeHeaderSize]byte
	for off, n := uint64(0), 0; off < fileSize; n++ {
		if n == maxTopLevelBoxes {
			return nil, fmt.Errorf("%w: more than %d top-level boxes", ErrInvalid, maxTopLevelBoxes)
		}
		left := fileSize - off
		if left < amp4.SmallHeaderSize {
			return nil, fmt.Errorf("%w: %d trailing bytes at offset %d", ErrInvalid, left, off)
		}
		if _, err := r.Seek(int64(off), io.SeekStart); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		if _, err := io.ReadFull(r, hdr[:amp4.SmallHeaderSize]); err != nil {
			return nil, fmt.Errorf("%w: box header at offset %d: %w", ErrInvalid, off, err)
		}
		bi := &amp4.BoxInfo{
			Offset:     off,
			Size:       uint64(binary.BigEndian.Uint32(hdr[0:4])),
			HeaderSize: amp4.SmallHeaderSize,
			Type:       amp4.BoxType{hdr[4], hdr[5], hdr[6], hdr[7]},
		}
		switch bi.Size {
		case 0: // extends to the end of the file, so it is the last box
			bi.Size = left
			bi.ExtendToEOF = true
		case 1: // 64-bit largesize follows the type
			if left < amp4.LargeHeaderSize {
				return nil, fmt.Errorf("%w: %d trailing bytes at offset %d", ErrInvalid, left, off)
			}
			if _, err := io.ReadFull(r, hdr[amp4.SmallHeaderSize:]); err != nil {
				return nil, fmt.Errorf("%w: box header at offset %d: %w", ErrInvalid, off, err)
			}
			bi.Size = binary.BigEndian.Uint64(hdr[amp4.SmallHeaderSize:])
			bi.HeaderSize = amp4.LargeHeaderSize
		}

		if off == 0 && bi.Type != amp4.BoxTypeFtyp() {
			return nil, fmt.Errorf("%w: first box is %q, not ftyp", ErrInvalid, bi.Type)
		}
		if bi.Size < bi.HeaderSize || bi.Size > left {
			return nil, fmt.Errorf("%w: %q box at offset %d has size %d, %d bytes left in the file", ErrInvalid, bi.Type, off, bi.Size, left)
		}
		if bi.Type == amp4.BoxTypeMoov() {
			if moov != nil {
				return nil, fmt.Errorf("%w: second moov at offset %d", ErrInvalid, off)
			}
			if bi.Size > maxMoovBytes {
				return nil, fmt.Errorf("%w: moov of %d bytes, more than %d", ErrInvalid, bi.Size, maxMoovBytes)
			}
			moov = bi
		}
		off += bi.Size
	}
	if moov == nil {
		return nil, fmt.Errorf("%w: no moov", ErrInvalid)
	}
	return moov, nil
}
