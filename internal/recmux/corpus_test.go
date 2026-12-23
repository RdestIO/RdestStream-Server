package recmux_test

// TestCorpusJoin and TestCorpusScale run on real MediaMTX 1.22.1 recordings,
// sets a–d made by scripts/recjoin-corpus (each set: segment files and the
// /list response as list.json). They are skipped unless RECJOIN_CORPUS names
// the corpus directory. RECJOIN_OUT, when set, receives b-relaxed.mp4 and
// b-relaxed.txt (piece starts in output seconds) for the browser check.

import (
	"bytes"
	"crypto/sha1"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/pmp4"

	"github.com/RdestIO/RdestStream-Server/internal/recmux"
)

func corpusDir(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("RECJOIN_CORPUS")
	if dir == "" {
		t.Skip("RECJOIN_CORPUS not set")
	}
	return dir
}

// corpusPiece is one /list entry of a corpus set with its files.
type corpusPiece struct {
	start   time.Time
	listDur time.Duration
	files   []recmux.FileInfo
}

func (p corpusPiece) paths() []string {
	out := make([]string, len(p.files))
	for i, f := range p.files {
		out[i] = f.Path
	}
	return out
}

// corpusPieces returns the pieces of a set with video samples, oldest first:
// the file named after the /list start and the following files that continue
// it by mtxi, before the next start.
func corpusPieces(t *testing.T, dir string) []corpusPiece {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "list.json"))
	if err != nil {
		t.Fatal(err)
	}
	var list []struct {
		Start    time.Time `json:"start"`
		Duration float64   `json:"duration"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatal(err)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Start.Before(list[j].Start) })

	names, err := filepath.Glob(filepath.Join(dir, "*.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(names) // the names sort by start time
	var files []recmux.FileInfo
	for _, n := range names {
		files = append(files, readFileInfo(t, n))
	}

	var out []corpusPiece
	for k, e := range list {
		p := corpusPiece{start: e.Start, listDur: time.Duration(e.Duration * float64(time.Second))}
		for i, f := range files {
			if !f.Start.Equal(e.Start) {
				continue
			}
			p.files = append(p.files, f)
			for _, g := range files[i+1:] {
				prev := p.files[len(p.files)-1]
				if k+1 < len(list) && !g.Start.Before(list[k+1].Start) || g.Mtxi == nil || prev.Mtxi == nil ||
					g.Mtxi.StreamID != prev.Mtxi.StreamID || g.Mtxi.SegmentNumber != prev.Mtxi.SegmentNumber+1 {
					break
				}
				p.files = append(p.files, g)
			}
			break
		}
		if len(p.files) == 0 {
			t.Fatalf("no file starts at %s", e.Start.Format(time.RFC3339Nano))
		}
		if !recmux.HasVideoSamples(p.files) {
			t.Logf("piece %s has no video samples: left out", e.Start.Format(time.RFC3339Nano))
			continue
		}
		out = append(out, p)
	}
	return out
}

func toPieces(cps []corpusPiece) []recmux.Piece {
	out := make([]recmux.Piece, len(cps))
	for i, p := range cps {
		out[i] = recmux.Piece{Files: p.paths()}
	}
	return out
}

// readParts reads the init and the parts of a segment file with mediacommon.
func readParts(t *testing.T, path string) fmp4.Parts {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ftyp := binary.BigEndian.Uint32(b[0:4])
	moov := binary.BigEndian.Uint32(b[ftyp : ftyp+4])
	var parts fmp4.Parts
	if err := parts.Unmarshal(b[ftyp+moov:]); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return parts
}

// sourceHashes are the SHA-1 of every sample payload of the pieces' files,
// per track ID, in file order.
func sourceHashes(t *testing.T, cps []corpusPiece) map[int][][20]byte {
	t.Helper()
	out := map[int][][20]byte{}
	for _, p := range cps {
		for _, path := range p.paths() {
			for _, part := range readParts(t, path) {
				for _, pt := range part.Tracks {
					for _, sa := range pt.Samples {
						out[pt.ID] = append(out[pt.ID], sha1.Sum(sa.Payload))
					}
				}
			}
		}
	}
	return out
}

func firstVideoPayload(t *testing.T, p corpusPiece) []byte {
	t.Helper()
	for _, path := range p.paths() {
		for _, part := range readParts(t, path) {
			for _, pt := range part.Tracks {
				if pt.ID == 1 && len(pt.Samples) > 0 {
					return pt.Samples[0].Payload
				}
			}
		}
	}
	t.Fatalf("piece %s: no video payload", p.start.Format(time.RFC3339Nano))
	return nil
}

func sumLongest(t *testing.T, cps []corpusPiece) time.Duration {
	t.Helper()
	var sum time.Duration
	for _, p := range cps {
		l, _ := recmux.PieceLength(p.files)
		sum += l
	}
	return sum
}

// checkRanges compares reads of the layout around marks, and random ones,
// with the full output.
func checkRanges(t *testing.T, l *recmux.Layout, full []byte, marks []int64) {
	t.Helper()
	r, err := l.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	size := l.Size()
	n := 0
	check := func(off, length int64) {
		t.Helper()
		if off < 0 || length <= 0 || off+length > size {
			return
		}
		if _, err := r.Seek(off, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, length)
		if _, err := io.ReadFull(r, buf); err != nil {
			t.Fatalf("ReadFull(%d, %d): %v", off, length, err)
		}
		if !bytes.Equal(buf, full[off:off+length]) {
			t.Fatalf("range %d+%d differs from the full output", off, length)
		}
		n++
	}
	for _, m := range marks {
		check(m-1, 2)
		check(m-37, 100)
		check(m, 1)
		check(m-4096, 8192)
	}
	rng := rand.New(rand.NewSource(20261216))
	for range 2000 {
		off := rng.Int63n(size)
		check(off, 1+rng.Int63n(min(size-off, 1<<20)))
	}
	check(0, size)
	t.Logf("%d range reads (%d marks, 2000 random, 1 full) equal the full output", n, len(marks))
}

// checkJoin runs the joined-output checks on a set that joins whole.
func checkJoin(t *testing.T, cps []corpusPiece) {
	pieces := toPieces(cps)
	l, err := recmux.BuildPieces(pieces, recmux.NoCut, recmux.ParamsIdentical)
	if err != nil {
		t.Fatalf("BuildPieces: %v", err)
	}
	var buf bytes.Buffer
	if err := recmux.WritePiecesMP4(pieces, recmux.NoCut, recmux.ParamsIdentical, &buf); err != nil {
		t.Fatalf("WritePiecesMP4: %v", err)
	}
	full := buf.Bytes()
	if got := readAll(t, l); !bytes.Equal(got, full) {
		t.Fatalf("layout output (%d bytes) differs from WritePiecesMP4 (%d bytes)", len(got), len(full))
	}

	// Every source sample once and in order; decode times strictly increasing.
	var p pmp4.Presentation
	if err := p.Unmarshal(bytes.NewReader(full)); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	want := sourceHashes(t, cps)
	tracks := map[int]*pmp4.Track{}
	for _, tr := range p.Tracks {
		tracks[tr.ID] = tr
		w := want[tr.ID]
		if len(tr.Samples) != len(w) {
			t.Fatalf("track %d: %d samples, the sources have %d", tr.ID, len(tr.Samples), len(w))
		}
		for i, sa := range tr.Samples {
			pl, err := sa.GetPayload()
			if err != nil {
				t.Fatal(err)
			}
			if sha1.Sum(pl) != w[i] {
				t.Fatalf("track %d sample %d differs from the source sample", tr.ID, i)
			}
			if sa.Duration == 0 && i != len(tr.Samples)-1 {
				t.Fatalf("track %d sample %d: duration 0, DTS not strictly increasing", tr.ID, i)
			}
		}
		t.Logf("track %d: %d samples equal the sources in order, durations > 0", tr.ID, len(tr.Samples))
	}

	// Range reads around the first video sample of every piece.
	marks := []int64{headerSize(t, full)}
	for _, cp := range cps {
		off := int64(bytes.Index(full, firstVideoPayload(t, cp)))
		if off < marks[0] {
			t.Fatalf("piece %s: first video payload not found", cp.start.Format(time.RFC3339Nano))
		}
		marks = append(marks, off)
	}
	checkRanges(t, l, full, marks)

	sum := sumLongest(t, cps)
	end := outputEnd(tracks)
	if d := end - sum; d < 0 || d > time.Duration(len(cps)-1)*21*time.Microsecond {
		t.Fatalf("output end %v - sum of piece lengths %v = %v, want [0, %d × 21µs]", end, sum, d, len(cps)-1)
	}
	t.Logf("%d pieces, %d bytes, %d samples; output end %v, sum of piece lengths %v (+%v)",
		len(cps), l.Size(), l.SampleCount(), end, sum, end-sum)

	// Cut at the summed lengths (what the list reports): nothing is lost.
	lc, err := recmux.BuildPieces(pieces, sum, recmux.ParamsIdentical)
	if err != nil {
		t.Fatalf("BuildPieces(cut = sum): %v", err)
	}
	if lc.SampleCount() != l.SampleCount() {
		t.Fatalf("cut at the summed lengths: %d samples, uncut %d", lc.SampleCount(), l.SampleCount())
	}
}

// moofBox is where a top-level moof box of a file starts, and its size.
type moofBox struct{ off, size int64 }

// moofBoxes returns the top-level moof boxes of a file.
func moofBoxes(t *testing.T, path string) []moofBox {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []moofBox
	for off := int64(0); off+8 <= int64(len(b)); {
		size := int64(binary.BigEndian.Uint32(b[off : off+4]))
		if size < 8 {
			t.Fatalf("%s: box size %d at %d", path, size, off)
		}
		if string(b[off+4:off+8]) == "moof" {
			out = append(out, moofBox{off, size})
		}
		off += size
	}
	return out
}

// layoutHeader reads ftyp+moov+the mdat header of a layout.
func layoutHeader(t *testing.T, l *recmux.Layout) []byte {
	t.Helper()
	r, err := l.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	head := make([]byte, 8)
	if _, err := io.ReadFull(r, head); err != nil {
		t.Fatal(err)
	}
	ftyp := int64(binary.BigEndian.Uint32(head))
	buf := make([]byte, ftyp+8)
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(r, buf); err != nil {
		t.Fatal(err)
	}
	moov := int64(binary.BigEndian.Uint32(buf[ftyp:]))
	out := make([]byte, ftyp+moov+8)
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(r, out); err != nil {
		t.Fatal(err)
	}
	return out
}

// checkFreeze plays the last file of every later piece as if it were still
// being written: cut short inside each of its parts (right after the moof,
// and inside the moof), the piece cut at its shortest length (as the list
// reports a piece in progress) must give the same layout as the complete
// file under the same cut.
func checkFreeze(t *testing.T, cps []corpusPiece) {
	tmp := t.TempDir()
	checked, changed := 0, 0
	for k := 1; k < len(cps); k++ {
		prev, cur := cps[k-1], cps[k]
		la, _ := recmux.PieceLength(prev.files)
		full := cur.files[len(cur.files)-1].Path
		data, err := os.ReadFile(full)
		if err != nil {
			t.Fatal(err)
		}
		short := filepath.Join(tmp, filepath.Base(full))
		if err := os.WriteFile(short, data, 0o644); err != nil {
			t.Fatal(err)
		}
		moofs := moofBoxes(t, full)
		curShort := append(cur.paths()[:len(cur.files)-1:len(cur.files)-1], short)
		var sizes []int64 // longest first: the copy only shrinks
		for i := len(moofs) - 1; i >= 1; i-- {
			m := moofs[i]
			sizes = append(sizes, m.off+m.size, m.off+min(100, m.size/2))
		}
		for i, size := range sizes {
			if err := os.Truncate(short, size); err != nil {
				t.Fatal(err)
			}
			var files []recmux.FileInfo
			for _, p := range curShort {
				files = append(files, readFileInfo(t, p))
			}
			_, sb := recmux.PieceLength(files)
			cut := la + sb
			l1, err := recmux.BuildPieces([]recmux.Piece{{Files: prev.paths()}, {Files: curShort}}, cut, recmux.ParamsIdentical)
			if err != nil {
				t.Fatalf("piece %d, file cut at %d: %v", k, size, err)
			}
			l2, err := recmux.BuildPieces([]recmux.Piece{{Files: prev.paths()}, {Files: cur.paths()}}, cut, recmux.ParamsIdentical)
			if err != nil {
				t.Fatalf("piece %d, file complete (cut at %d): %v", k, size, err)
			}
			checked++
			if l1.Size() != l2.Size() || l1.SampleCount() != l2.SampleCount() || !bytes.Equal(layoutHeader(t, l1), layoutHeader(t, l2)) {
				changed++
				t.Errorf("piece %d, file cut at %d (point %d, cut %v): %d bytes / %d samples, complete file %d bytes / %d samples",
					k, size, i, cut, l1.Size(), l1.SampleCount(), l2.Size(), l2.SampleCount())
			}
		}
	}
	t.Logf("freeze: %d cut points, %d changed layouts", checked, changed)
}

func TestCorpusJoin(t *testing.T) {
	corpus := corpusDir(t)
	set := func(t *testing.T, name string) (string, []corpusPiece) {
		dir := filepath.Join(corpus, name)
		return dir, corpusPieces(t, dir)
	}

	t.Run("a", func(t *testing.T) {
		_, cps := set(t, "a")
		checkJoin(t, cps)
		checkFreeze(t, cps)
	})

	// Set b changes the picture size at Q03 (1280x720 -> 960x540 -> 1280x720):
	// refused under RECORDING_JOIN_PARAMS=identical, joined under same-codec,
	// the default.
	t.Run("b", func(t *testing.T) {
		_, cps := set(t, "b")
		pieces := toPieces(cps)
		_, err := recmux.BuildPieces(pieces, recmux.NoCut, recmux.ParamsIdentical)
		wantMismatch(t, err, 2)
		t.Logf("ParamsIdentical: %v", err)

		var buf bytes.Buffer
		if err := recmux.WritePiecesMP4(pieces, recmux.NoCut, recmux.ParamsSameCodec, &buf); err != nil {
			t.Fatalf("ParamsSameCodec: %v", err)
		}
		var starts []string
		var at time.Duration
		for _, cp := range cps {
			starts = append(starts, strconv.FormatFloat(at.Seconds(), 'f', 3, 64))
			l, _ := recmux.PieceLength(cp.files)
			at += l
		}
		t.Logf("ParamsSameCodec: %d bytes, piece starts at %s s, end %.3f s", buf.Len(), strings.Join(starts, ", "), at.Seconds())
		if out := os.Getenv("RECJOIN_OUT"); out != "" {
			if err := os.WriteFile(filepath.Join(out, "b-relaxed.mp4"), buf.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			txt := "piece starts (s): " + strings.Join(starts, " ") + "\nend (s): " + strconv.FormatFloat(at.Seconds(), 'f', 3, 64) + "\n"
			if err := os.WriteFile(filepath.Join(out, "b-relaxed.txt"), []byte(txt), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	})

	t.Run("c", func(t *testing.T) {
		_, cps := set(t, "c")
		for _, policy := range []recmux.ParamPolicy{recmux.ParamsIdentical, recmux.ParamsSameCodec} {
			_, err := recmux.BuildPieces(toPieces(cps), recmux.NoCut, policy)
			wantMismatch(t, err, 2)
			t.Logf("policy %d: %v", policy, err)
		}
	})

	t.Run("d", func(t *testing.T) {
		dir, cps := set(t, "d")
		checkJoin(t, cps)
		multi := 0
		for _, cp := range cps {
			if len(cp.files) < 2 {
				continue
			}
			multi++
			whole := writePiecesMP4(t, []recmux.Piece{{Files: cp.paths()}}, recmux.NoCut, recmux.ParamsIdentical)
			var today bytes.Buffer
			if err := recmux.WriteMP4(dir, cp.start, cp.listDur, &today); err != nil {
				t.Fatal(err)
			}
			nw, nt := sampleCount(t, whole), sampleCount(t, today.Bytes())
			if nw <= nt {
				t.Fatalf("piece %s (%d files): whole %d samples, WriteMP4 with the /list duration %d",
					cp.start.Format(time.RFC3339Nano), len(cp.files), nw, nt)
			}
			t.Logf("piece %s (%d files, /list %v): whole %d samples, /list cut %d (+%d)",
				cp.start.Format(time.RFC3339Nano), len(cp.files), cp.listDur, nw, nt, nw-nt)
		}
		if multi == 0 {
			t.Fatal("set d has no piece of several files")
		}
		checkFreeze(t, cps)
	})
}

func sampleCount(t *testing.T, b []byte) int {
	t.Helper()
	n := 0
	for _, tr := range unmarshal(t, b) {
		n += len(tr.Samples)
	}
	return n
}

// TestCorpusScale builds the layout of RECJOIN_SCALE pieces, the pieces of
// set a repeated, and reports time and memory. Run one size per process for
// a meaningful peak RSS.
func TestCorpusScale(t *testing.T) {
	corpus := corpusDir(t)
	n, _ := strconv.Atoi(os.Getenv("RECJOIN_SCALE"))
	if n <= 0 {
		t.Skip("RECJOIN_SCALE not set")
	}
	cps := corpusPieces(t, filepath.Join(corpus, "a"))
	pieces := make([]recmux.Piece, n)
	var media time.Duration
	for i := range pieces {
		cp := cps[i%len(cps)]
		pieces[i] = recmux.Piece{Files: cp.paths()}
		l, _ := recmux.PieceLength(cp.files)
		media += l
	}

	runtime.GC()
	var m0, m1, m2 runtime.MemStats
	runtime.ReadMemStats(&m0)
	t0 := time.Now()
	l, err := recmux.BuildPieces(pieces, recmux.NoCut, recmux.ParamsIdentical)
	elapsed := time.Since(t0)
	if err != nil {
		t.Fatalf("BuildPieces: %v", err)
	}
	runtime.ReadMemStats(&m1)
	runtime.GC()
	runtime.ReadMemStats(&m2)
	runtime.KeepAlive(l)
	rss := "n/a"
	var ru syscall.Rusage
	if runtime.GOOS == "linux" && syscall.Getrusage(syscall.RUSAGE_SELF, &ru) == nil {
		rss = fmt.Sprintf("%.1f MB", float64(ru.Maxrss)/1024)
	}
	t.Logf("pieces=%d media=%v size=%.3f GB samples=%d build=%v allocated=%.1f MB retained=%.1f MB MemSize=%.2f MB peakRSS=%s",
		n, media.Round(time.Second), float64(l.Size())/1e9, l.SampleCount(), elapsed.Round(time.Millisecond),
		float64(m1.TotalAlloc-m0.TotalAlloc)/1e6, (float64(m2.HeapAlloc)-float64(m0.HeapAlloc))/1e6,
		float64(l.MemSize())/1e6, rss)
}
