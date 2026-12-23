package api

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/recmux"
)

// --- Recording pieces ---
//
// A piece is one entry of the MediaMTX /list response: one publisher session,
// possibly several segment files. inventoryPieces assigns the files of the
// stream's recordings directory to the pieces by name and reads lengths,
// sizes and codec parameters from the files (recmux.ReadFileInfo, cached by
// path, size and modification time).

// recInProgressQuiet is how long the newest file of the last piece must go
// unmodified, without a publisher, before the piece counts as finished.
const recInProgressQuiet = 15 * time.Second

// recPublisher is what liveness knows about a stream's publisher: Active
// while a publisher session exists and recording is on, Since when that
// session started (zero = unknown).
type recPublisher struct {
	Active bool
	Since  time.Time
}

// recPiece is one /list entry with the files assigned to it.
type recPiece struct {
	Start time.Time
	// Files are the assigned files, oldest first. A file ReadFileInfo could
	// not read has only Path, Start and Size.
	Files []recmux.FileInfo
	// Readable: at least one file, every file read and with an mtxi.
	Readable bool
	// Duration is PieceLength's longest (shortest while InProgress) for a
	// readable piece, the /list duration otherwise.
	Duration time.Duration
	// Longest is PieceLength's longest for a readable piece, in progress or
	// not, the /list duration otherwise.
	Longest time.Duration
	// Size is the sum of the file sizes; nil without files.
	Size *int64
	// HasVideo: a video sample in the files; true when not Readable.
	HasVideo bool
	// InProgress (only the piece holding the newest file, or a last piece
	// without files): that file changed less than recInProgressQuiet ago,
	// or the current publisher session (recording on) started before it last
	// changed. A last piece without files: while the stream publishes.
	InProgress bool
	// ModTime is the modification time of the last assigned file.
	ModTime time.Time
	// SpanEnd ends the names of the files that can belong to the piece,
	// from Start: the next piece's start, or for the last piece the end of
	// its /list duration (plus the µs of the name resolution).
	SpanEnd time.Time
}

// inSpan reports whether a file named after t lies in p's span.
func (p *recPiece) inSpan(t time.Time) bool {
	return !t.Before(p.Start) && t.Before(p.SpanEnd)
}

// recDirFile is a segment file of a recordings directory.
type recDirFile struct {
	path  string
	start time.Time
	fi    fs.FileInfo
}

// inventoryPieces returns the pieces of segs, oldest first. dir is read once;
// a missing or unreadable dir leaves every piece without files. The file
// named exactly after a piece's start is its first; the following files by
// name belong to it while their names are before the next piece's start and
// each continues the previous one (same mtxi stream, next segment number).
// The first readable file that does not continue ends the piece. A file that
// cannot be read is assigned and counted: the next readable file continues
// the last readable one when its segment number follows those files. Entries
// whose start does not parse are left out. Only the piece holding the newest
// file can be in progress (see recPiece.InProgress).
func inventoryPieces(segs []recordingSegment, dir string, cache *recFileCache, now time.Time, pub recPublisher) []recPiece {
	pieces := make([]recPiece, 0, len(segs))
	for _, seg := range segs {
		ts, err := time.Parse(time.RFC3339Nano, seg.Start)
		if err != nil {
			continue
		}
		d := time.Duration(math.Round(seg.Duration * float64(time.Second)))
		pieces = append(pieces, recPiece{Start: ts, Duration: d, Longest: d, HasVideo: true})
	}
	sort.SliceStable(pieces, func(i, j int) bool { return pieces[i].Start.Before(pieces[j].Start) })
	for k := range pieces {
		if k+1 < len(pieces) {
			pieces[k].SpanEnd = pieces[k+1].Start
		} else {
			pieces[k].SpanEnd = pieces[k].Start.Add(pieces[k].Duration + time.Microsecond)
		}
	}

	files := cache.listDir(dir)
	byStart := make(map[int64]int, len(files))
	for i, f := range files {
		byStart[f.start.UnixNano()] = i
	}

	for k := range pieces {
		p := &pieces[k]
		if i, ok := byStart[p.Start.UnixNano()]; ok {
			var next *time.Time
			if k+1 < len(pieces) {
				next = &pieces[k+1].Start
			}
			assignFiles(p, files, i, next, now, cache)
		}
	}

	w := writtenPiece(pieces)
	for k := range pieces {
		p := &pieces[k]
		switch {
		case len(p.Files) == 0:
			p.InProgress = k == len(pieces)-1 && pub.Active // nothing to tell by
		case k == w:
			p.InProgress = now.Sub(p.ModTime) < recInProgressQuiet || pub.Active && !p.ModTime.Before(pub.Since)
		}
		if p.Readable {
			p.HasVideo = recmux.HasVideoSamples(p.Files)
			longest, shortest := recmux.PieceLength(p.Files)
			p.Duration, p.Longest = longest, longest
			if p.InProgress {
				p.Duration = shortest
			}
		}
	}
	return pieces
}

// writtenPiece returns the index of the piece that can be being written: the
// one holding the newest file (on a tie the later piece), wherever its name
// sorts, since the clock that names files can step back; -1 when no piece
// has files.
func writtenPiece(pieces []recPiece) int {
	w := -1
	for k := range pieces {
		if len(pieces[k].Files) > 0 && (w < 0 || !pieces[k].ModTime.Before(pieces[w].ModTime)) {
			w = k
		}
	}
	return w
}

// assignFiles assigns files[i] and the files continuing it to p and sets its
// Files, Size, ModTime and Readable.
func assignFiles(p *recPiece, files []recDirFile, i int, next *time.Time, now time.Time, cache *recFileCache) {
	var (
		size     int64
		ref      *recmux.FileInfo // last assigned file that could be read
		skipped  uint64           // files assigned after ref that could not be read
		readable = true
	)
assign:
	for j := i; j < len(files); j++ {
		f := files[j]
		if j > i && next != nil && !f.start.Before(*next) {
			break
		}
		info, err := cache.info(f.path, f.fi)
		switch {
		case err != nil && j > i && next == nil && now.Sub(f.fi.ModTime()) < recInProgressQuiet:
			// Just created after the last piece's files and not readable
			// yet: not assigned, but the piece counts as written now.
			if f.fi.ModTime().After(p.ModTime) {
				p.ModTime = f.fi.ModTime()
			}
			break assign
		case err != nil:
			info = recmux.FileInfo{Path: f.path, Start: f.start, Size: f.fi.Size()}
		case j > i && !continues(ref, &info, skipped):
			break assign
		}
		p.Files = append(p.Files, info)
		p.ModTime = f.fi.ModTime()
		size += info.Size
		readable = readable && err == nil && info.Mtxi != nil
		if err == nil {
			ref, skipped = &info, 0
		} else {
			skipped++
		}
	}
	p.Size = &size
	p.Readable = readable
}

// continues reports whether cur is a later segment file of ref's publisher
// session: the next one after skipped files that could not be read.
func continues(ref, cur *recmux.FileInfo, skipped uint64) bool {
	return ref != nil && ref.Mtxi != nil && cur.Mtxi != nil &&
		bytes.Equal(ref.Mtxi.StreamID[:], cur.Mtxi.StreamID[:]) &&
		ref.Mtxi.SegmentNumber+skipped+1 == cur.Mtxi.SegmentNumber
}

// recFileCache keeps recmux.ReadFileInfo results, parse errors included (not
// I/O errors), by path, size and modification time. One cache serves the whole server; listDir
// drops the entries of a directory's files that are gone. Returned FileInfo
// values share their maps and slices with the cache: read only.
type recFileCache struct {
	mu    sync.Mutex
	dirs  map[string]map[string]recFileEntry // directory -> file name -> entry
	nread int
	// scans are the directory scans in flight (warm), one per directory;
	// slots bounds how many run at once.
	scans map[string]*recScan
	slots chan struct{}
	// read reads one file (recmux.ReadFileInfo; swapped in tests).
	read func(path string) (recmux.FileInfo, error)
}

const (
	// recScanMax bounds the directory scans running at once on the server.
	recScanMax = 2
	// recScanReaders is how many files one scan reads at once.
	recScanReaders = 4
)

// recScan is one scan of a directory and the requests waiting for it.
type recScan struct {
	done   chan struct{}
	err    error
	refs   int
	cancel context.CancelFunc
}

type recFileEntry struct {
	size    int64
	modTime time.Time
	info    recmux.FileInfo
	err     error
}

func newRecFileCache() *recFileCache {
	return &recFileCache{
		dirs:  map[string]map[string]recFileEntry{},
		scans: map[string]*recScan{},
		slots: make(chan struct{}, recScanMax),
		read:  recmux.ReadFileInfo,
	}
}

// warm reads the info of every segment file of dir that the cache does not
// hold yet. Concurrent calls for one directory share one scan, which runs
// on its own context within a server-wide bound (recScanMax) and stops when
// every caller waiting for it has gone. With at most one file to read (the
// newest one growing) there is no scan: the inventory reads it, without
// waiting for other streams' scans. It returns ctx's error when ctx ends
// first.
func (c *recFileCache) warm(ctx context.Context, dir string) error {
	dir = filepath.Clean(dir)
	c.mu.Lock()
	sc := c.scans[dir]
	c.mu.Unlock()
	if sc == nil && c.uncached(dir) <= 1 {
		return nil
	}

	c.mu.Lock()
	sc = c.scans[dir]
	if sc == nil {
		sctx, cancel := context.WithCancel(context.Background())
		sc = &recScan{done: make(chan struct{}), cancel: cancel}
		c.scans[dir] = sc
		go c.scan(sctx, dir, sc)
	}
	sc.refs++
	c.mu.Unlock()

	select {
	case <-sc.done:
		c.mu.Lock()
		sc.refs--
		c.mu.Unlock()
		return sc.err
	case <-ctx.Done():
		c.mu.Lock()
		if sc.refs--; sc.refs == 0 {
			sc.cancel()
			if c.scans[dir] == sc {
				delete(c.scans, dir) // a new request starts a new scan
			}
		}
		c.mu.Unlock()
		return ctx.Err()
	}
}

// uncached counts the segment files of dir without a cache entry for their
// current size and modification time.
func (c *recFileCache) uncached(dir string) int {
	files := c.listDir(dir)
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, f := range files {
		e, ok := c.dirs[dir][filepath.Base(f.path)]
		if !ok || e.size != f.fi.Size() || !e.modTime.Equal(f.fi.ModTime()) {
			n++
		}
	}
	return n
}

// scan runs sc: it takes a slot, lists dir and reads the files not cached,
// recScanReaders at a time.
func (c *recFileCache) scan(ctx context.Context, dir string, sc *recScan) {
	defer func() {
		sc.cancel()
		c.mu.Lock()
		if c.scans[dir] == sc {
			delete(c.scans, dir)
		}
		c.mu.Unlock()
		close(sc.done)
	}()
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		sc.err = ctx.Err()
		return
	}
	// A select with both cases ready picks either: a scan cancelled while it
	// waited may have taken the slot.
	if err := ctx.Err(); err != nil {
		sc.err = err
		return
	}
	// recScanReaders files at a time; each is cached as soon as it is read,
	// so a cancelled scan keeps what it read.
	files := make(chan recDirFile)
	var wg sync.WaitGroup
	for range recScanReaders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for f := range files {
				_, _ = c.info(f.path, f.fi) // errors stay with the file's entry
			}
		}()
	}
	defer wg.Wait()
	defer close(files)
	for _, f := range c.listDir(dir) {
		if err := ctx.Err(); err != nil { // as above, before each file
			sc.err = err
			return
		}
		select {
		case files <- f:
		case <-ctx.Done():
			sc.err = ctx.Err()
			return
		}
	}
}

// info returns the FileInfo of fpath, reading the file only when the cache
// has no entry for its size and modification time in fi.
func (c *recFileCache) info(fpath string, fi fs.FileInfo) (recmux.FileInfo, error) {
	dir, name := filepath.Dir(fpath), filepath.Base(fpath)
	c.mu.Lock()
	e, ok := c.dirs[dir][name]
	c.mu.Unlock()
	if ok && e.size == fi.Size() && e.modTime.Equal(fi.ModTime()) {
		return e.info, e.err
	}

	info, err := c.read(fpath)

	c.mu.Lock()
	defer c.mu.Unlock()
	c.nread++
	var ioErr *fs.PathError
	if errors.As(err, &ioErr) {
		// Opening, stating or reading failed (EMFILE, EIO, a file gone for a
		// moment): no verdict on the file, try again next time.
		return info, err
	}
	if c.dirs[dir] == nil {
		c.dirs[dir] = map[string]recFileEntry{}
	}
	c.dirs[dir][name] = recFileEntry{size: fi.Size(), modTime: fi.ModTime(), info: info, err: err}
	return info, err
}

// noteBuildError keeps, for the file a failed recording build names, the
// parse error it hit (a part damaged in the middle of the file, which
// ReadFileInfo's header walk does not parse), under the file's current size
// and modification time: the next inventory takes the file as unreadable,
// so its piece stands alone instead of breaking the recording it joined.
// Read errors (*fs.PathError) and other build errors are not kept.
func (c *recFileCache) noteBuildError(err error) {
	var fe *recmux.FileError
	var ioErr *fs.PathError
	if !errors.As(err, &fe) || errors.As(err, &ioErr) {
		return
	}
	fi, serr := os.Stat(fe.Path)
	if serr != nil {
		return
	}
	dir, name := filepath.Dir(fe.Path), filepath.Base(fe.Path)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dirs[dir] == nil {
		c.dirs[dir] = map[string]recFileEntry{}
	}
	c.dirs[dir][name] = recFileEntry{size: fi.Size(), modTime: fi.ModTime(), info: recmux.FileInfo{}, err: fe}
}

// reads is the number of files read so far.
func (c *recFileCache) reads() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nread
}

// listDir returns the segment files of dir, oldest first, and drops the
// cache entries of dir whose files are no longer there (all of them when dir
// cannot be read).
func (c *recFileCache) listDir(dir string) []recDirFile {
	dir = filepath.Clean(dir)
	entries, err := os.ReadDir(dir)
	present := make(map[string]bool, len(entries))
	var files []recDirFile
	if err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			start, ok := recmux.ParseFilename(e.Name())
			if !ok {
				continue
			}
			fi, err := e.Info()
			if err != nil {
				continue
			}
			present[e.Name()] = true
			files = append(files, recDirFile{path: filepath.Join(dir, e.Name()), start: start, fi: fi})
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].start.Before(files[j].start) })

	c.mu.Lock()
	defer c.mu.Unlock()
	for name := range c.dirs[dir] {
		if !present[name] {
			delete(c.dirs[dir], name)
		}
	}
	if len(c.dirs[dir]) == 0 {
		delete(c.dirs, dir)
	}
	return files
}
