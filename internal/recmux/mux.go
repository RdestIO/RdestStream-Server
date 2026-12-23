// Ported from MediaMTX v1.21.4 (internal/playback/on_get.go, internal/playback/segment_fmp4.go, internal/playback/muxer_mp4.go), MIT License (see LICENSE.mediamtx), Copyright (c) 2019 aler9.

package recmux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"reflect"
	"time"

	amp4 "github.com/abema/go-mp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/pmp4"
)

const (
	sampleFlagIsNonSyncSample = 1 << 16
	concatenationTolerance    = 1 * time.Second
)

var errTerminated = errors.New("terminated")

// payloadFunc returns the GetPayload function of the sample stored at
// sampleOffset with sampleSize bytes in file r of segment seg. MediaMTX reads
// the sample there (readPayload); Build only records where it is.
type payloadFunc func(seg int, r io.ReaderAt, sampleOffset uint64, sampleSize uint32) func() ([]byte, error)

func readPayload(_ int, r io.ReaderAt, sampleOffset uint64, sampleSize uint32) func() ([]byte, error) {
	return func() ([]byte, error) {
		payload := make([]byte, sampleSize)
		n, err2 := r.ReadAt(payload, int64(sampleOffset))
		if err2 != nil {
			return nil, err2
		}
		if n != int(sampleSize) {
			return nil, fmt.Errorf("partial read")
		}

		return payload, nil
	}
}

// WriteMP4 writes what MediaMTX's playback server returns from
// /get?start=&duration=&format=mp4 for the segments in dir.
func WriteMP4(dir string, start time.Time, duration time.Duration, w io.Writer) error {
	segments, err := findSegments(dir, start, start.Add(duration))
	if err != nil {
		return err
	}

	return seekAndMux(segments, start, duration, &muxerMP4{w: w}, readPayload)
}

// seekAndMux is MediaMTX's seekAndMux for the fMP4 record format, with the
// payload getter of each sample supplied by payload.
func seekAndMux(
	segments []*segment,
	start time.Time,
	duration time.Duration,
	m *muxerMP4,
	payload payloadFunc,
) error {
	f, err := os.Open(segments[0].fpath)
	if err != nil {
		return err
	}
	defer f.Close()

	firstInit, _, err := segmentFMP4ReadHeader(f)
	if err != nil {
		return err
	}

	m.writeInit(&fmp4.Init{
		Tracks: firstInit.Tracks,
	})

	firstMtxi := findMtxi(firstInit.UserData)
	startOffset := segments[0].start.Sub(start) // this is negative
	dts := startOffset
	prevInit := firstInit

	segmentDuration, err := segmentFMP4MuxParts(f, dts, duration, firstInit.Tracks, m, 0, payload, nil)
	if err != nil {
		return err
	}

	segmentEnd := segments[0].start.Add(segmentDuration)

	for i, seg := range segments[1:] {
		if err := m.cancelled(); err != nil {
			return err
		}
		f, err = os.Open(seg.fpath)
		if err != nil {
			return err
		}
		defer f.Close()

		var init *fmp4.Init
		init, _, err = segmentFMP4ReadHeader(f)
		if err != nil {
			return err
		}

		if !segmentFMP4CanBeConcatenated(prevInit, segmentEnd, init, seg.start) {
			break
		}

		if firstMtxi != nil {
			mtxi := findMtxi(init.UserData)
			dts = time.Duration(mtxi.DTS-firstMtxi.DTS) + startOffset
		} else { // legacy method
			dts = seg.start.Sub(start) // this is positive
		}

		segmentDuration, err = segmentFMP4MuxParts(f, dts, duration, firstInit.Tracks, m, i+1, payload, nil)
		if err != nil {
			return err
		}

		segmentEnd = seg.start.Add(segmentDuration)
		prevInit = init
	}

	err = m.flush()
	if err != nil {
		return err
	}

	return nil
}

func durationGoToMp4(v time.Duration, timeScale uint32) int64 {
	timeScale64 := int64(timeScale)
	secs := v / time.Second
	dec := v % time.Second
	return int64(secs)*timeScale64 + int64(dec)*timeScale64/int64(time.Second)
}

func durationMp4ToGo(v int64, timeScale uint32) time.Duration {
	timeScale64 := int64(timeScale)
	secs := v / timeScale64
	dec := v % timeScale64
	return time.Duration(secs)*time.Second + time.Duration(dec)*time.Second/time.Duration(timeScale64)
}

func findInitTrack(tracks []*fmp4.InitTrack, id int) *fmp4.InitTrack {
	for _, track := range tracks {
		if track.ID == id {
			return track
		}
	}
	return nil
}

func findMtxi(userData []amp4.IBox) *Mtxi {
	for _, box := range userData {
		if i, ok := box.(*Mtxi); ok {
			return i
		}
	}
	return nil
}

func segmentFMP4TracksAreEqual(tracks1 []*fmp4.InitTrack, tracks2 []*fmp4.InitTrack) bool {
	if len(tracks1) != len(tracks2) {
		return false
	}

	for i, track1 := range tracks1 {
		track2 := tracks2[i]

		if track1.ID != track2.ID ||
			track1.TimeScale != track2.TimeScale ||
			reflect.TypeOf(track1.Codec) != reflect.TypeOf(track2.Codec) {
			return false
		}
	}

	return true
}

func segmentFMP4CanBeConcatenated(
	prevInit *fmp4.Init,
	prevEnd time.Time,
	curInit *fmp4.Init,
	curStart time.Time,
) bool {
	mtxi1 := findMtxi(prevInit.UserData)
	mtxi2 := findMtxi(curInit.UserData)

	switch {
	case mtxi1 == nil && mtxi2 != nil:
		return false

	case mtxi1 != nil && mtxi2 == nil:
		return false

	case mtxi1 == nil && mtxi2 == nil: // legacy method
		return segmentFMP4TracksAreEqual(prevInit.Tracks, curInit.Tracks) &&
			!curStart.Before(prevEnd.Add(-concatenationTolerance)) &&
			!curStart.After(prevEnd.Add(concatenationTolerance))

	default:
		return bytes.Equal(mtxi1.StreamID[:], mtxi2.StreamID[:]) &&
			(mtxi1.SegmentNumber+1) == mtxi2.SegmentNumber
	}
}

// pieceCutMargin is how many ticks before the cut piece mode already leaves
// samples out. MediaMTX rounds the base time of every part on its own, so a
// part can start one tick before the previous one ends (-1 to +1 observed);
// with the margin a part appended after the cut was chosen never adds a
// sample, even when the cut falls exactly on the end of the last part.
const pieceCutMargin = 1

// segmentFMP4MuxParts muxes the parts of one segment file. base is nil on
// the MediaMTX path (seekAndMux). In piece mode (joinPieces) it holds, per
// track ID, the ticks added to every DTS; samples from pieceCutMargin ticks
// before the cut on are left out, and a run whose first sample is left out
// keeps the duration of the previous sample, so samples appended to the
// file later never change the output.
func segmentFMP4MuxParts(
	r readSeekerAt,
	startDTS time.Duration,
	duration time.Duration,
	tracks []*fmp4.InitTrack,
	m *muxerMP4,
	seg int,
	payload payloadFunc,
	base map[int]int64,
) (time.Duration, error) {
	var startDTSMP4 int64
	var durationMP4 int64
	moofOffset := uint64(0)
	var tfhd *amp4.Tfhd
	var tfdt *amp4.Tfdt
	var timeScale uint32
	var segmentDuration time.Duration
	breakAtNextMdat := false

	_, err := amp4.ReadBoxStructure(r, func(h *amp4.ReadHandle) (any, error) {
		switch h.BoxInfo.Type.String() {
		case "moof":
			if err := m.cancelled(); err != nil {
				return nil, err
			}
			moofOffset = h.BoxInfo.Offset
			return h.Expand()

		case "traf":
			return h.Expand()

		case "tfhd":
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			tfhd = box.(*amp4.Tfhd)

		case "tfdt":
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			tfdt = box.(*amp4.Tfdt)

			track := findInitTrack(tracks, int(tfhd.TrackID))
			if track == nil {
				return nil, fmt.Errorf("invalid track ID: %v", tfhd.TrackID)
			}

			m.setTrack(int(tfhd.TrackID))
			timeScale = track.TimeScale
			startDTSMP4 = durationGoToMp4(startDTS, track.TimeScale) + base[track.ID]
			durationMP4 = durationGoToMp4(duration, track.TimeScale)
			if base != nil {
				durationMP4 -= pieceCutMargin
			}

		case "trun":
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			trun := box.(*amp4.Trun)

			dataOffset := moofOffset + uint64(trun.DataOffset)
			dts := int64(tfdt.BaseMediaDecodeTimeV1) + startDTSMP4
			written := false

			for _, e := range trun.Entries {
				if dts >= durationMP4 {
					breakAtNextMdat = true
					break
				}

				sampleOffset := dataOffset
				sampleSize := e.SampleSize

				err = m.writeSample(
					dts,
					e.SampleCompositionTimeOffsetV1,
					(e.SampleFlags&sampleFlagIsNonSyncSample) != 0,
					e.SampleSize,
					payload(seg, r, sampleOffset, sampleSize),
				)
				if err != nil {
					return nil, err
				}

				dataOffset += uint64(e.SampleSize)
				dts += int64(e.SampleDuration)
				written = true
			}

			if base == nil || written {
				m.writeFinalDTS(dts)
			}

			segmentElapsed := durationMp4ToGo(dts-startDTSMP4, timeScale)

			if segmentElapsed > segmentDuration {
				segmentDuration = segmentElapsed
			}

		case "mdat":
			if breakAtNextMdat {
				return nil, errTerminated
			}
		}
		return nil, nil
	})
	if err != nil && !errors.Is(err, errTerminated) {
		return 0, err
	}

	return segmentDuration, nil
}

type readSeekerAt interface {
	io.Reader
	io.Seeker
	io.ReaderAt
}

type muxerMP4Track struct {
	pmp4.Track
	lastDTS int64

	// lastPTS is the presentation time of the last sample; ptsEnd the
	// largest presentation time + duration of any sample (track ticks).
	lastPTS int64
	ptsEnd  int64
}

// setLastDuration sets the duration of the last sample.
func (t *muxerMP4Track) setLastDuration(d int64) {
	t.Samples[len(t.Samples)-1].Duration = uint32(d)
	t.ptsEnd = max(t.ptsEnd, t.lastPTS+d)
}

func findTrackMP4(tracks []*muxerMP4Track, id int) *muxerMP4Track {
	for _, track := range tracks {
		if track.ID == id {
			return track
		}
	}
	return nil
}

type muxerMP4 struct {
	w io.Writer
	// ctx, when set, stops a run at the next segment, file or moof once it
	// is done (cancelled).
	ctx context.Context

	tracks   []*muxerMP4Track
	curTrack *muxerMP4Track
}

func (w *muxerMP4) writeInit(init *fmp4.Init) {
	w.tracks = make([]*muxerMP4Track, len(init.Tracks))

	for i, track := range init.Tracks {
		w.tracks[i] = &muxerMP4Track{
			Track: pmp4.Track{
				ID:        track.ID,
				TimeScale: track.TimeScale,
				Codec:     track.Codec,
			},
		}
	}
}

// cancelled returns the error of the run's context, nil while it may go on.
func (w *muxerMP4) cancelled() error {
	if w.ctx == nil {
		return nil
	}
	return w.ctx.Err()
}

func (w *muxerMP4) setTrack(trackID int) {
	w.curTrack = findTrackMP4(w.tracks, trackID)
}

func (w *muxerMP4) writeSample(
	dts int64,
	ptsOffset int32,
	isNonSyncSample bool,
	payloadSize uint32,
	getPayload func() ([]byte, error),
) error {
	// remove GOPs before the GOP of the first sample
	if (dts < 0 || (dts >= 0 && w.curTrack.lastDTS < 0)) && !isNonSyncSample {
		w.curTrack.Samples = w.curTrack.Samples[:0]
	}

	if len(w.curTrack.Samples) == 0 {
		if dts > math.MaxInt32 || dts < math.MinInt32 {
			return fmt.Errorf("recmux: track %d starts at %d ticks, beyond the 32-bit MP4 time offset", w.curTrack.ID, dts)
		}
		w.curTrack.TimeOffset = int32(dts)
	} else {
		w.curTrack.setLastDuration(max(dts-w.curTrack.lastDTS, 0))
	}

	// prevent warning "edit list: 1 Missing key frame while searching for timestamp: 0"
	if !isNonSyncSample {
		ptsOffset = 0
	}
	w.curTrack.lastPTS = dts + int64(ptsOffset)

	w.curTrack.Samples = append(w.curTrack.Samples, &pmp4.Sample{
		PTSOffset:       ptsOffset,
		IsNonSyncSample: isNonSyncSample,
		PayloadSize:     payloadSize,
		GetPayload:      getPayload,
	})
	w.curTrack.lastDTS = dts

	return nil
}

func (w *muxerMP4) writeFinalDTS(dts int64) {
	if len(w.curTrack.Samples) != 0 {
		w.curTrack.setLastDuration(max(dts-w.curTrack.lastDTS, 0))
	}
}

// nextBase returns, per track ID, the zero of the next piece: the largest
// presentation end of the tracks so far, exact in the ticks of the track that
// has it and rounded up in the others (longestEnd decides, as for the piece
// lengths on the list).
func (w *muxerMP4) nextBase() map[int]int64 {
	ends := make(map[int]int64, len(w.tracks))
	scales := make(map[int]uint32, len(w.tracks))
	for _, t := range w.tracks {
		scales[t.ID] = t.TimeScale
		if len(t.Samples) != 0 {
			ends[t.ID] = t.ptsEnd
		}
	}
	base := make(map[int]int64, len(w.tracks))
	if len(ends) == 0 {
		return base
	}
	id, ticks := longestEnd(ends, scales)
	for _, t := range w.tracks {
		if t.ID == id {
			base[t.ID] = ticks
			continue
		}
		den := int64(scales[id])
		base[t.ID] = (ticks*int64(t.TimeScale) + den - 1) / den
	}
	return base
}

// pastCut reports whether every sample of a piece starting at base would be
// cut: from pieceCutMargin ticks before the cut on, as segmentFMP4MuxParts
// cuts.
func (w *muxerMP4) pastCut(base map[int]int64, cut time.Duration) bool {
	for _, t := range w.tracks {
		if base[t.ID] < durationGoToMp4(cut, t.TimeScale)-pieceCutMargin {
			return false
		}
	}
	return true
}

// videoSamples is the number of video samples so far.
func (w *muxerMP4) videoSamples() int {
	n := 0
	for _, t := range w.tracks {
		if t.Codec != nil && t.Codec.IsVideo() {
			n += len(t.Samples)
		}
	}
	return n
}

func (w *muxerMP4) flush() error {
	if w.curTrack == nil || len(w.curTrack.Samples) == 0 || w.curTrack.lastDTS < 0 {
		return ErrNotFound
	}

	var tracks []*pmp4.Track
	var data int64
	for _, track := range w.tracks {
		if len(track.Samples) != 0 {
			tracks = append(tracks, &track.Track)
			for _, sa := range track.Samples {
				data += int64(sa.PayloadSize)
			}
		}
	}
	// pmp4 keeps offsets and the mdat size in 32 bits and wraps silently.
	if data > maxOutputSize {
		return ErrTooLarge
	}

	h := pmp4.Presentation{
		Tracks: tracks,
	}

	return h.Marshal(&sizeGuard{w: w.w, data: data})
}

// sizeGuard refuses the first write, ftyp+moov, when it plus the mdat header
// and data would exceed maxOutputSize; nothing is written then.
type sizeGuard struct {
	w       io.Writer
	data    int64
	checked bool
}

func (g *sizeGuard) Write(p []byte) (int, error) {
	if !g.checked {
		if int64(len(p))+8+g.data > maxOutputSize {
			return 0, ErrTooLarge
		}
		g.checked = true
	}
	return g.w.Write(p)
}
