package recmux

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	amp4 "github.com/abema/go-mp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
)

// TrackSpan is what one segment file holds of one track, in track ticks from
// the file's zero (the base decode times of its parts).
type TrackSpan struct {
	// End is the largest DTS + presentation offset + duration of a sample;
	// the offset counts as 0 for sync samples, as the muxer writes them.
	End int64
	// NextDTS is the DTS of the last sample plus its duration.
	NextDTS int64
}

// FileInfo is what the header and the parts of one segment file say.
type FileInfo struct {
	Path  string
	Start time.Time // from the file name
	Size  int64     // from the one Stat taken when the file was opened
	// Tracks and Mtxi come from the init (Mtxi nil: legacy segment).
	Tracks []*fmp4.InitTrack
	Mtxi   *Mtxi
	// Spans has an entry for every track with at least one sample.
	Spans map[int]TrackSpan
}

// ReadFileInfo reads the init and the parts of a segment file, up to the size
// it has when opened. A part not completely on disk yet (a box, or the sample
// data of a moof, past that size) ends the file without an error and none of
// its samples count. It reads the top-level box headers of the parts and
// parses only the last moofs, as far back as tailSpans needs; the result is
// that of parsing every part (scanParts).
func ReadFileInfo(path string) (FileInfo, error) {
	return readFileInfo(path, -1, tailSpans)
}

// spansFunc returns the spans of the parts from off to size.
type spansFunc func(r io.ReaderAt, off, size int64, tracks []*fmp4.InitTrack) (map[int]TrackSpan, error)

// fullSpans parses every part.
func fullSpans(r io.ReaderAt, off, size int64, tracks []*fmp4.InitTrack) (map[int]TrackSpan, error) {
	spans, _, err := scanParts(r, off, size, tracks)
	return spans, err
}

// readFileInfo is ReadFileInfo with the file cut at limit bytes (-1: its
// size) and the parts read by spans.
func readFileInfo(path string, limit int64, spans spansFunc) (info FileInfo, err error) {
	defer func() {
		if r := recover(); r != nil {
			info, err = FileInfo{}, fmt.Errorf("recmux: %s: parser panic: %v", path, r)
		}
	}()

	start, ok := ParseFilename(filepath.Base(path))
	if !ok {
		return FileInfo{}, fmt.Errorf("recmux: %s: not a segment file name", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return FileInfo{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return FileInfo{}, err
	}
	size := fi.Size()
	if limit >= 0 && limit < size {
		size = limit
	}
	r := io.NewSectionReader(f, 0, size)

	init, _, err := segmentFMP4ReadHeader(r)
	if err != nil {
		return FileInfo{}, fmt.Errorf("recmux: %s: %w", path, err)
	}
	partsAt, err := r.Seek(0, io.SeekCurrent) // right after ftyp+moov
	if err != nil {
		return FileInfo{}, err
	}
	sp, err := spans(r, partsAt, size, init.Tracks)
	if err != nil {
		return FileInfo{}, fmt.Errorf("recmux: %s: %w", path, err)
	}
	return FileInfo{
		Path:   path,
		Start:  start,
		Size:   size,
		Tracks: init.Tracks,
		Mtxi:   findMtxi(init.UserData),
		Spans:  sp,
	}, nil
}

// tailJitter bounds, in track ticks, how far a part's base decode time lies
// past the end of the previous part's last sample of the track: MediaMTX
// rounds the base time of every part on its own (-1 to +1 observed).
const tailJitter = 2

// tailSpans is fullSpans without parsing every part. It walks the top-level
// box headers (seeking over the sample data), then parses the moofs from the
// last one whose sample data is on disk backwards. A track's NextDTS is that
// of its last run; its End is the largest run end over the parsed moofs.
// Parsing stops once every track of the init is settled: seen, and its End
// at least tailJitter + the largest composition offset seen past the first
// decode time of the earliest run parsed. Any earlier sample ends before
// that, given composition offsets no larger than those of the parsed parts
// (MediaMTX's are bounded by the reordering depth; 0 without B-frames). A
// track of the init without samples is never settled, so every moof is then
// parsed and which tracks have samples is exact. Should a moof found while
// walking back have its data past the walk's end (not a moof+mdat layout),
// the parts are parsed in full.
func tailSpans(r io.ReaderAt, off, size int64, tracks []*fmp4.InitTrack) (map[int]TrackSpan, error) {
	type box struct{ start, size int64 }
	var moofs []box
	end, err := walkBoxes(r, off, size, func(start, n int64, typ string) error {
		if typ == "moof" {
			moofs = append(moofs, box{start, n})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	type trackTail struct {
		span           TrackSpan
		minDTS, maxOff int64
	}
	seen := map[int]*trackTail{}
	settled := func() bool {
		for _, t := range tracks {
			st := seen[t.ID]
			if st == nil || st.span.End < st.minDTS+st.maxOff+tailJitter {
				return false
			}
		}
		return true
	}
	committed := false // a moof with its data on disk was found
	for k := len(moofs) - 1; k >= 0; k-- {
		m, err := readMoof(io.NewSectionReader(r, moofs[k].start, moofs[k].size), moofs[k].start, tracks)
		if err != nil {
			return nil, err
		}
		if m.dataEnd > end {
			if committed {
				return fullSpans(r, off, size, tracks)
			}
			continue // its sample data is not on disk yet
		}
		committed = true
		for i := len(m.runs) - 1; i >= 0; i-- {
			run := m.runs[i]
			st := seen[run.track]
			if st == nil {
				seen[run.track] = &trackTail{span: TrackSpan{End: run.end, NextDTS: run.nextDTS}, minDTS: run.firstDTS, maxOff: run.maxOff}
				continue
			}
			st.span.End = max(st.span.End, run.end)
			st.minDTS = min(st.minDTS, run.firstDTS)
			st.maxOff = max(st.maxOff, run.maxOff)
		}
		if settled() {
			break
		}
	}
	spans := make(map[int]TrackSpan, len(seen))
	for id, st := range seen {
		spans[id] = st.span
	}
	return spans, nil
}

// walkBoxes visits the top-level boxes from off to size and returns where it
// stopped: size, or the start of the first box not completely on disk.
func walkBoxes(r io.ReaderAt, off, size int64, visit func(start, size int64, typ string) error) (int64, error) {
	var hdr [16]byte
	for off < size {
		if size-off < 8 {
			break
		}
		if _, err := r.ReadAt(hdr[:8], off); err != nil {
			return 0, err
		}
		boxSize := int64(binary.BigEndian.Uint32(hdr[0:4]))
		hdrSize := int64(8)
		switch boxSize {
		case 0: // extends to the end of the file
			boxSize = size - off
		case 1:
			if size-off < 16 {
				return off, nil
			}
			if _, err := r.ReadAt(hdr[8:16], off+8); err != nil {
				return 0, err
			}
			large := binary.BigEndian.Uint64(hdr[8:16])
			if large > uint64(size) {
				boxSize = size + 1 // past the end
			} else {
				boxSize = int64(large)
			}
			hdrSize = 16
		}
		if boxSize < hdrSize {
			return 0, fmt.Errorf("box %q at %d: size %d", hdr[4:8], off, boxSize)
		}
		if boxSize > size-off {
			break // still being written
		}
		if err := visit(off, boxSize, string(hdr[4:8])); err != nil {
			return 0, err
		}
		off += boxSize
	}
	return off, nil
}

// trackRun is what one trun adds to a track.
type trackRun struct {
	track    int
	end      int64
	nextDTS  int64
	firstDTS int64 // decode time of its first sample
	maxOff   int64 // largest presentation offset of its samples, at least 0
}

// moofRuns are the runs of one moof, where the moof starts and where its
// sample data ends.
type moofRuns struct {
	runs    []trackRun
	start   int64
	dataEnd int64
}

// scanParts walks the top-level boxes from off to size. The runs of a moof
// count once every box holding its sample data lies within size. end is
// where the parts that count end: the start of the first moof that does not
// count, or where the walk stopped.
func scanParts(r io.ReaderAt, off, size int64, tracks []*fmp4.InitTrack) (spans map[int]TrackSpan, end int64, err error) {
	spans = map[int]TrackSpan{}
	var pending []moofRuns
	commit := func(upTo int64) {
		for len(pending) > 0 && pending[0].dataEnd <= upTo {
			for _, run := range pending[0].runs {
				sp, seen := spans[run.track]
				if !seen || run.end > sp.End {
					sp.End = run.end
				}
				sp.NextDTS = run.nextDTS
				spans[run.track] = sp
			}
			pending = pending[1:]
		}
	}

	end, err = walkBoxes(r, off, size, func(start, n int64, typ string) error {
		commit(start)
		if typ != "moof" {
			return nil
		}
		m, err := readMoof(io.NewSectionReader(r, start, n), start, tracks)
		if err != nil {
			return err
		}
		m.start = start
		pending = append(pending, m)
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	commit(end)
	if len(pending) > 0 {
		return spans, pending[0].start, nil
	}
	return spans, end, nil
}

// readMoof reads the runs of the moof box r, found at moofOffset in the file,
// with the fields and rules of segmentFMP4MuxParts and muxerMP4.writeSample.
func readMoof(r io.ReadSeeker, moofOffset int64, tracks []*fmp4.InitTrack) (moofRuns, error) {
	var (
		m    moofRuns
		tfhd *amp4.Tfhd
		tfdt *amp4.Tfdt
	)
	_, err := amp4.ReadBoxStructure(r, func(h *amp4.ReadHandle) (any, error) {
		switch h.BoxInfo.Type.String() {
		case "moof", "traf":
			return h.Expand()

		case "tfhd":
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			tfhd, tfdt = box.(*amp4.Tfhd), nil

		case "tfdt":
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			tfdt = box.(*amp4.Tfdt)

		case "trun":
			if tfhd == nil || tfdt == nil {
				return nil, fmt.Errorf("trun without tfhd and tfdt")
			}
			if findInitTrack(tracks, int(tfhd.TrackID)) == nil {
				return nil, fmt.Errorf("invalid track ID: %v", tfhd.TrackID)
			}
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			trun := box.(*amp4.Trun)
			if len(trun.Entries) == 0 {
				return nil, nil
			}

			dts := int64(tfdt.BaseMediaDecodeTimeV1)
			run := trackRun{track: int(tfhd.TrackID), firstDTS: dts}
			dataEnd := moofOffset + int64(trun.DataOffset)
			for i, e := range trun.Entries {
				ptsOffset := int64(e.SampleCompositionTimeOffsetV1)
				if e.SampleFlags&sampleFlagIsNonSyncSample == 0 {
					ptsOffset = 0
				}
				run.maxOff = max(run.maxOff, ptsOffset)
				if end := dts + ptsOffset + int64(e.SampleDuration); i == 0 || end > run.end {
					run.end = end
				}
				dataEnd += int64(e.SampleSize)
				dts += int64(e.SampleDuration)
			}
			run.nextDTS = dts
			m.runs = append(m.runs, run)
			m.dataEnd = max(m.dataEnd, dataEnd)
		}
		return nil, nil
	})
	return m, err
}

// PieceLength returns how long the files of one piece (one publisher
// session, oldest first) play. File j starts mtxi.DTS_j − mtxi.DTS_0 after
// the first (0 when either has no mtxi), in the time scales of the first
// file's tracks. longest is the largest track end: the piece's length in a
// joined output and the base of the next piece. shortest is the smallest
// next DTS over the first file's tracks, a track without samples counting as
// 0: a cut there leaves out every sample appended later.
func PieceLength(files []FileInfo) (longest, shortest time.Duration) {
	if len(files) == 0 {
		return 0, 0
	}
	head := files[0].Tracks
	scales := make(map[int]uint32, len(head))
	for _, tr := range head {
		scales[tr.ID] = tr.TimeScale
	}

	ends := map[int]int64{}
	next := map[int]int64{}
	for j, f := range files {
		var off time.Duration
		if j > 0 && files[0].Mtxi != nil && f.Mtxi != nil {
			off = time.Duration(f.Mtxi.DTS - files[0].Mtxi.DTS)
		}
		for id, sp := range f.Spans {
			scale, ok := scales[id]
			if !ok {
				continue
			}
			o := durationGoToMp4(off, scale)
			if e, seen := ends[id]; !seen || o+sp.End > e {
				ends[id] = o + sp.End
			}
			next[id] = o + sp.NextDTS
		}
	}

	if len(ends) > 0 {
		id, ticks := longestEnd(ends, scales)
		longest = durationMp4ToGo(ticks, scales[id])
	}
	for i, tr := range head {
		var d time.Duration
		if n, ok := next[tr.ID]; ok {
			d = durationMp4ToGo(n, tr.TimeScale)
		}
		if i == 0 || d < shortest {
			shortest = d
		}
	}
	return longest, shortest
}

// longestEnd returns the track whose end (ticks of its own time scale) is the
// latest, compared exactly, and that end; ties go to the lowest track ID.
func longestEnd(ends map[int]int64, scales map[int]uint32) (id int, ticks int64) {
	ids := make([]int, 0, len(ends))
	for i := range ends {
		ids = append(ids, i)
	}
	slices.Sort(ids)
	for n, i := range ids {
		// ends[i]/scales[i] > ends[id]/scales[id]
		if n == 0 || ends[i]*int64(scales[id]) > ends[id]*int64(scales[i]) {
			id = i
		}
	}
	return id, ends[id]
}

// HasVideoSamples reports whether any of the files holds a sample of a video
// track.
func HasVideoSamples(files []FileInfo) bool {
	for _, f := range files {
		for _, tr := range f.Tracks {
			if _, ok := f.Spans[tr.ID]; ok && tr.Codec != nil && tr.Codec.IsVideo() {
				return true
			}
		}
	}
	return false
}
