package recmux

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
)

// Piece is one publisher session of a recording: its segment files, oldest
// first.
type Piece struct {
	Files []string
}

// MismatchError reports a file that cannot go into the joined MP4: its tracks
// differ from the head's, it does not continue the previous file of its
// piece, or its piece has no video sample.
type MismatchError struct {
	Piece  int // index in the piece list
	File   string
	Reason string
}

func (e *MismatchError) Error() string {
	return fmt.Sprintf("recmux: piece %d (%s) cannot be joined: %s", e.Piece, e.File, e.Reason)
}

// FileError is a failure reading one segment file of a piece: its header or
// parts do not parse, or reading it failed (Err then wraps an *fs.PathError).
type FileError struct {
	Piece int // index in the piece list
	Path  string
	Err   error
}

func (e *FileError) Error() string {
	return fmt.Sprintf("recmux: piece %d: %s: %v", e.Piece, e.Path, e.Err)
}

func (e *FileError) Unwrap() error { return e.Err }

// ErrTooLarge is returned instead of an MP4 above maxOutputSize: pmp4 keeps
// sample offsets and the mdat size in 32 bits and would wrap them.
var ErrTooLarge = errors.New("recmux: MP4 larger than 4 GiB")

// NoCut as the cut of BuildPieces and WritePiecesMP4 keeps every sample.
const NoCut = time.Duration(math.MaxInt64)

// maxOutputSize is the largest MP4 the muxer writes (SetMaxOutputSize in
// tests).
var maxOutputSize int64 = math.MaxUint32

// WritePiecesMP4 writes the pieces joined into one MP4. The tracks are those
// of the first file of the first piece (the head). Every later piece starts
// where the longest track of the output so far ends (video by presentation
// time), so the timeline runs on without the gaps between the sessions.
// Samples whose output decode time is at or after cut, less one tick of the
// track (pieceCutMargin), are left out, as are pieces that would start at
// the cut. The first file of a later piece must match
// the head under policy; a later file of a piece must continue the previous
// one (same mtxi stream, next segment number) and match the head under
// ParamsSameCodec. A piece without a video sample before the cut, or a
// mismatch, is a *MismatchError; an output above 4 GiB is ErrTooLarge. Each
// file is read up to its size when opened; a part not completely on disk by
// then is left out.
func WritePiecesMP4(pieces []Piece, cut time.Duration, policy ParamPolicy, w io.Writer) error {
	_, err := joinPieces(pieces, cut, policy, &muxerMP4{w: w}, readPayload)
	return err
}

// BuildPieces computes the layout of the MP4 that WritePiecesMP4 writes for
// the same arguments, without reading sample data. The files are closed
// before it returns.
func BuildPieces(pieces []Piece, cut time.Duration, policy ParamPolicy) (*Layout, error) {
	return BuildPiecesContext(context.Background(), pieces, cut, policy)
}

// BuildPiecesContext is BuildPieces that stops with ctx's error, checked
// before every file and every moof, once ctx is done.
func BuildPiecesContext(ctx context.Context, pieces []Piece, cut time.Duration, policy ParamPolicy) (*Layout, error) {
	rec := newLayoutRecorder()
	m := rec.muxer()
	m.ctx = ctx
	segments, err := joinPieces(pieces, cut, policy, m, rec.payload)
	if err != nil {
		return nil, err
	}
	return rec.layout(segments)
}

// joinPieces muxes the pieces (see WritePiecesMP4) and returns the files in
// the order of the segment indexes passed to payload.
func joinPieces(pieces []Piece, cut time.Duration, policy ParamPolicy, m *muxerMP4, payload payloadFunc) ([]*segment, error) {
	if len(pieces) == 0 {
		return nil, ErrNotFound
	}

	// The payload getters of WritePiecesMP4 read in m.flush.
	var open []*os.File
	defer func() {
		for _, f := range open {
			f.Close()
		}
	}()

	var head []*fmp4.InitTrack
	var segments []*segment

	for k, p := range pieces {
		base := map[int]int64{}
		if k > 0 {
			base = m.nextBase()
			if m.pastCut(base, cut) {
				break // this piece and the later ones would be cut whole
			}
		}
		if len(p.Files) == 0 {
			return nil, &MismatchError{Piece: k, Reason: "no files"}
		}
		videoBefore := m.videoSamples()

		var first, prev *Mtxi
		for j, fpath := range p.Files {
			if err := m.cancelled(); err != nil {
				return nil, err
			}
			f, err := os.Open(fpath)
			if err != nil {
				return nil, err
			}
			open = append(open, f)
			fi, err := f.Stat()
			if err != nil {
				return nil, err
			}
			r := io.NewSectionReader(f, 0, fi.Size())

			init, _, err := segmentFMP4ReadHeader(r)
			if err != nil {
				return nil, &FileError{Piece: k, Path: fpath, Err: err}
			}
			mtxi := findMtxi(init.UserData)

			var reason string
			switch {
			case k == 0 && j == 0:
				head = init.Tracks
				m.writeInit(&fmp4.Init{Tracks: head})
			case j == 0:
				reason = Mismatch(policy, head, init.Tracks)
			default:
				reason = Mismatch(ParamsSameCodec, head, init.Tracks)
			}
			switch {
			case reason != "":
			case mtxi == nil && len(p.Files) > 1:
				reason = "no mtxi box in a piece of several files"
			case j > 0 && (!bytes.Equal(mtxi.StreamID[:], prev.StreamID[:]) || mtxi.SegmentNumber != prev.SegmentNumber+1):
				reason = fmt.Sprintf("does not continue the previous file (stream %x segment %d after stream %x segment %d)",
					mtxi.StreamID, mtxi.SegmentNumber, prev.StreamID, prev.SegmentNumber)
			}
			if reason != "" {
				return nil, &MismatchError{Piece: k, File: fpath, Reason: reason}
			}
			if j == 0 {
				first = mtxi
			}
			prev = mtxi

			var offset time.Duration
			if j > 0 {
				offset = time.Duration(mtxi.DTS - first.DTS)
			}

			// Read only the parts completely on disk, as ReadFileInfo counts them.
			partsAt, err := r.Seek(0, io.SeekCurrent)
			if err != nil {
				return nil, err
			}
			end, err := partsEnd(r, partsAt, fi.Size(), init.Tracks)
			if err != nil {
				return nil, &FileError{Piece: k, Path: fpath, Err: err}
			}

			_, err = segmentFMP4MuxParts(io.NewSectionReader(f, 0, end), offset, cut, head, m, len(segments), payload, base)
			if err != nil {
				return nil, &FileError{Piece: k, Path: fpath, Err: err}
			}
			segments = append(segments, &segment{fpath: fpath})
		}

		if m.videoSamples() == videoBefore {
			return nil, &MismatchError{Piece: k, File: p.Files[0], Reason: "no video samples"}
		}
	}

	if err := m.flush(); err != nil {
		return nil, err
	}
	return segments, nil
}

// partsEnd returns where the parts of a segment file that are completely on
// disk end, as scanParts does. A file whose top-level boxes after off all end
// within size, the last not a moof (whose mdat is still to come), is complete:
// every closed file passes with one header read per box and ends at size
// without its moofs being parsed twice.
func partsEnd(r io.ReaderAt, off, size int64, tracks []*fmp4.InitTrack) (int64, error) {
	var hdr [8]byte
	lastMoof := false
	for pos := off; ; {
		if pos == size {
			if !lastMoof {
				return size, nil
			}
			break
		}
		if size-pos < 8 {
			break
		}
		if _, err := r.ReadAt(hdr[:], pos); err != nil {
			return 0, err
		}
		n := int64(binary.BigEndian.Uint32(hdr[:4]))
		if n < 8 || n > size-pos { // 64-bit or open-ended size, or not on disk yet
			break
		}
		lastMoof = string(hdr[4:8]) == "moof"
		pos += n
	}
	_, end, err := scanParts(r, off, size, tracks)
	return end, err
}
