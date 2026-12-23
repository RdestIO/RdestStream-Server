package recmux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"time"
)

// Layout is the byte layout of the MP4 file WriteMP4 would write: the
// ftyp+moov+mdat header, kept in memory, followed by the samples, located in
// the segment files. It is immutable and safe for concurrent use.
type Layout struct {
	header  []byte
	files   []string
	extents []extent
	samples int
	size    int64
}

// extent is a run of consecutive output samples stored contiguously in one
// segment file.
type extent struct {
	out  int64  // offset in the output
	off  int64  // offset in the file
	size uint32 // bytes
	file uint32 // index in Layout.files
}

type sampleRef struct {
	seg    int
	offset uint64
	size   uint32
}

// Build computes the layout of the MP4 that WriteMP4 writes for the same
// arguments, running the same muxer without reading sample data. The segment
// files are closed before it returns.
func Build(dir string, start time.Time, duration time.Duration) (*Layout, error) {
	return BuildContext(context.Background(), dir, start, duration)
}

// BuildContext is Build that stops with ctx's error, checked before every
// segment and every moof, once ctx is done.
func BuildContext(ctx context.Context, dir string, start time.Time, duration time.Duration) (*Layout, error) {
	segments, err := findSegments(dir, start, start.Add(duration))
	if err != nil {
		return nil, err
	}

	rec := newLayoutRecorder()
	m := rec.muxer()
	m.ctx = ctx
	err = seekAndMux(segments, start, duration, m, rec.payload)
	if err != nil {
		return nil, err
	}
	return rec.layout(segments)
}

// layoutRecorder runs the muxer for a Layout: it keeps the bytes the muxer
// writes before the first payload and where every sample is.
type layoutRecorder struct {
	header     bytes.Buffer
	headerSize int
	refs       []sampleRef
}

func newLayoutRecorder() *layoutRecorder { return &layoutRecorder{headerSize: -1} }

func (lr *layoutRecorder) muxer() *muxerMP4 { return &muxerMP4{w: &lr.header} }

// payload is the payloadFunc that records the sample instead of reading it.
func (lr *layoutRecorder) payload(seg int, _ io.ReaderAt, sampleOffset uint64, sampleSize uint32) func() ([]byte, error) {
	return func() ([]byte, error) {
		if lr.headerSize < 0 {
			lr.headerSize = lr.header.Len()
		}
		lr.refs = append(lr.refs, sampleRef{seg: seg, offset: sampleOffset, size: sampleSize})
		return nil, nil
	}
}

// layout returns the Layout of the recorded run; segments are the files the
// segment indexes passed to payload refer to.
func (lr *layoutRecorder) layout(segments []*segment) (*Layout, error) {
	// pmp4 writes ftyp+moov and the mdat header, then only payloads.
	if lr.headerSize != lr.header.Len() {
		return nil, fmt.Errorf("recmux: %d bytes written after the first sample", lr.header.Len()-lr.headerSize)
	}
	return newLayout(bytes.Clone(lr.header.Bytes()), segments, lr.refs)
}

func newLayout(header []byte, segments []*segment, refs []sampleRef) (*Layout, error) {
	l := &Layout{
		header:  header,
		samples: len(refs),
		size:    int64(len(header)),
	}

	total := l.size
	for _, ref := range refs {
		total += int64(ref.size)
	}
	if total > maxOutputSize {
		return nil, ErrTooLarge
	}

	// Only files holding samples belong to the layout; seekAndMux also opens
	// the segment it stops at.
	fileOf := make(map[int]uint32)
	var fileSizes []int64

	for _, ref := range refs {
		file, ok := fileOf[ref.seg]
		if !ok {
			fpath := segments[ref.seg].fpath
			fi, err := os.Stat(fpath)
			if err != nil {
				return nil, err
			}
			file = uint32(len(l.files))
			fileOf[ref.seg] = file
			l.files = append(l.files, fpath)
			fileSizes = append(fileSizes, fi.Size())
		}

		// WriteMP4 fails reading such a sample ("partial read"); the file is
		// still being written.
		if int64(ref.offset)+int64(ref.size) > fileSizes[file] {
			return nil, fmt.Errorf("recmux: %s: sample at %d (%d bytes) past end of file",
				l.files[file], ref.offset, ref.size)
		}

		if n := len(l.extents); n != 0 {
			last := &l.extents[n-1]
			if last.file == file && last.off+int64(last.size) == int64(ref.offset) &&
				uint64(last.size)+uint64(ref.size) <= 1<<32-1 {
				last.size += ref.size
				l.size += int64(ref.size)
				continue
			}
		}

		l.extents = append(l.extents, extent{
			out:  l.size,
			off:  int64(ref.offset),
			size: ref.size,
			file: file,
		})
		l.size += int64(ref.size)
	}

	return l, nil
}

// Size is the size of the MP4 file in bytes.
func (l *Layout) Size() int64 { return l.size }

// SampleCount is the number of samples in the MP4 file.
func (l *Layout) SampleCount() int { return l.samples }

// MemSize is about how many bytes the layout keeps in memory: the header,
// the extents and the file paths.
func (l *Layout) MemSize() int64 {
	n := int64(len(l.header)) + 24*int64(len(l.extents))
	for _, f := range l.files {
		n += int64(len(f))
	}
	return n
}

// Open opens the segment files of the layout for reading.
func (l *Layout) Open() (*Reader, error) {
	files := make([]*os.File, 0, len(l.files))
	for _, fpath := range l.files {
		f, err := os.Open(fpath)
		if err != nil {
			for _, f := range files {
				f.Close()
			}
			return nil, err
		}
		files = append(files, f)
	}
	return &Reader{l: l, files: files}, nil
}

// Reader reads the MP4 file of a Layout. It is not safe for concurrent use.
type Reader struct {
	l     *Layout
	files []*os.File
	pos   int64
}

// Read implements io.Reader.
func (r *Reader) Read(p []byte) (int, error) {
	if r.files == nil {
		return 0, os.ErrClosed
	}
	if r.pos >= r.l.size {
		return 0, io.EOF
	}
	n, err := r.readAt(p, r.pos)
	r.pos += int64(n)
	return n, err
}

// readAt fills p from offset off, stopping only at the end of the file.
func (r *Reader) readAt(p []byte, off int64) (int, error) {
	l := r.l
	n := 0

	if off < int64(len(l.header)) {
		n = copy(p, l.header[off:])
		off += int64(n)
	}

	// first extent ending after off
	i := sort.Search(len(l.extents), func(i int) bool {
		return l.extents[i].out+int64(l.extents[i].size) > off
	})

	for ; n < len(p) && i < len(l.extents); i++ {
		e := l.extents[i]
		skip := off - e.out
		chunk := p[n:]
		if rest := int64(e.size) - skip; int64(len(chunk)) > rest {
			chunk = chunk[:rest]
		}

		m, err := r.files[e.file].ReadAt(chunk, e.off+skip)
		n += m
		off += int64(m)
		if m < len(chunk) {
			if err == nil || errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return n, err
		}
	}

	return n, nil
}

// Seek implements io.Seeker. Seeking past the end is allowed; Read then
// returns io.EOF.
func (r *Reader) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		offset += r.pos
	case io.SeekEnd:
		offset += r.l.size
	default:
		return 0, errors.New("recmux: invalid whence")
	}
	if offset < 0 {
		return 0, errors.New("recmux: negative position")
	}
	r.pos = offset
	return offset, nil
}

// Close closes the segment files.
func (r *Reader) Close() error {
	var errs []error
	for _, f := range r.files {
		errs = append(errs, f.Close())
	}
	r.files = nil
	return errors.Join(errs...)
}
