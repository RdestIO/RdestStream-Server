// Ported from MediaMTX v1.21.4 (internal/recordstore/segment.go, internal/recordstore/segment_fmp4.go), MIT License (see LICENSE.mediamtx), Copyright (c) 2019 aler9.

package recmux

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	amp4 "github.com/abema/go-mp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
)

// ErrNotFound is returned when no segment, or no sample after cutting, falls
// in the requested range (MediaMTX: recordstore.ErrNoSegmentsFound).
var ErrNotFound = errors.New("recmux: no recording in range")

// ParseFilename parses a MediaMTX segment filename like
// "2026-07-23_13-36-25-506595.mp4" (%Y-%m-%d_%H-%M-%S-%f.mp4, container
// clock = UTC) into its UTC start timestamp.
func ParseFilename(name string) (time.Time, bool) {
	base, ok := strings.CutSuffix(name, ".mp4")
	if !ok {
		return time.Time{}, false
	}
	i := strings.LastIndexByte(base, '-')
	if i < 0 {
		return time.Time{}, false
	}
	microStr := base[i+1:]
	if len(microStr) != 6 {
		return time.Time{}, false
	}
	micro, err := strconv.Atoi(microStr)
	if err != nil || micro < 0 {
		return time.Time{}, false
	}
	ts, err := time.Parse("2006-01-02_15-04-05", base[:i])
	if err != nil {
		return time.Time{}, false
	}
	return ts.Add(time.Duration(micro) * time.Microsecond), true
}

// segment is a recording segment.
type segment struct {
	fpath string
	start time.Time
}

// findSegments returns the segments of dir that may contain [start, end].
// MediaMTX walks its record path; here the segments of one path are the
// files of one flat directory, and entries ParseFilename rejects are skipped.
func findSegments(dir string, start time.Time, end time.Time) ([]*segment, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	var segments []*segment

	for _, e := range entries {
		if !e.IsDir() {
			segStart, ok := ParseFilename(e.Name())

			// gather all segments that start before the end of the playback
			if ok && !end.Before(segStart) {
				segments = append(segments, &segment{
					fpath: filepath.Join(dir, e.Name()),
					start: segStart,
				})
			}
		}
	}

	if segments == nil {
		return nil, ErrNotFound
	}

	sort.Slice(segments, func(i, j int) bool {
		return segments[i].start.Before(segments[j].start)
	})

	if start.Before(segments[0].start) {
		return segments, nil
	}

	// find the segment that may contain the start of the playback and remove all previous ones
	found := false
	for i := 0; i < len(segments)-1; i++ {
		if !start.Before(segments[i].start) && start.Before(segments[i+1].start) {
			segments = segments[i:]
			found = true
			break
		}
	}

	// otherwise, keep the last segment only and check if it may contain the start of the playback
	if !found {
		segments = segments[len(segments)-1:]
		if segments[len(segments)-1].start.After(start) {
			return nil, ErrNotFound
		}
	}

	return segments, nil
}

// segmentFMP4ReadHeader reads the header of a recording segment in fMP4 format.
func segmentFMP4ReadHeader(r io.ReadSeeker) (*fmp4.Init, time.Duration, error) {
	// check and skip ftyp

	buf := make([]byte, 8)
	_, err := io.ReadFull(r, buf)
	if err != nil {
		return nil, 0, err
	}

	if !bytes.Equal(buf[4:], []byte{'f', 't', 'y', 'p'}) {
		return nil, 0, fmt.Errorf("ftyp box not found")
	}

	ftypSize := uint32(buf[0])<<24 | uint32(buf[1])<<16 | uint32(buf[2])<<8 | uint32(buf[3])

	_, err = r.Seek(int64(ftypSize), io.SeekStart)
	if err != nil {
		return nil, 0, err
	}

	// check moov

	_, err = io.ReadFull(r, buf)
	if err != nil {
		return nil, 0, err
	}

	if !bytes.Equal(buf[4:], []byte{'m', 'o', 'o', 'v'}) {
		return nil, 0, fmt.Errorf("moov box not found")
	}

	moovSize := uint32(buf[0])<<24 | uint32(buf[1])<<16 | uint32(buf[2])<<8 | uint32(buf[3])

	// skip moov header

	_, err = r.Seek(8, io.SeekCurrent)
	if err != nil {
		return nil, 0, err
	}

	// read mvhd

	var mvhd amp4.Mvhd
	_, err = amp4.Unmarshal(r, uint64(moovSize-8), &mvhd, amp4.Context{})
	if err != nil {
		return nil, 0, err
	}

	d := time.Duration(mvhd.DurationV0) * time.Second / time.Duration(mvhd.Timescale)

	// read ftyp and moov

	_, err = r.Seek(0, io.SeekStart)
	if err != nil {
		return nil, 0, err
	}

	buf = make([]byte, uint64(ftypSize+moovSize))

	_, err = io.ReadFull(r, buf)
	if err != nil {
		return nil, 0, err
	}

	// pass ftyp and moov to fmp4.Init

	var init fmp4.Init
	err = init.Unmarshal(bytes.NewReader(buf))
	if err != nil {
		return nil, 0, err
	}

	return &init, d, nil
}
