package mp4probe_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/mp4probe"
	"github.com/RdestIO/RdestStream-Server/internal/recmux/recmuxtest"
)

const (
	minDuration = 1900 * time.Millisecond
	maxDuration = 2100 * time.Millisecond
)

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func probeFile(t *testing.T, name string) (time.Duration, error) {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	return mp4probe.Duration(f)
}

// topLevelOffsets returns the offset of the first top-level box of each type.
func topLevelOffsets(t *testing.T, data []byte) map[string]uint64 {
	t.Helper()
	offsets := map[string]uint64{}
	for off := uint64(0); off < uint64(len(data)); {
		if uint64(len(data))-off < 8 {
			t.Fatalf("short box header at offset %d", off)
		}
		size := uint64(binary.BigEndian.Uint32(data[off:]))
		typ := string(data[off+4 : off+8])
		switch size {
		case 0:
			size = uint64(len(data)) - off
		case 1:
			size = binary.BigEndian.Uint64(data[off+8:])
		}
		if size < 8 {
			t.Fatalf("%s box at offset %d has size %d", typ, off, size)
		}
		if _, ok := offsets[typ]; !ok {
			offsets[typ] = off
		}
		off += size
	}
	return offsets
}

func TestDurationMoovAtEnd(t *testing.T) {
	offsets := topLevelOffsets(t, readFixture(t, "moov_end.mp4"))
	moov, okMoov := offsets["moov"]
	mdat, okMdat := offsets["mdat"]
	if !okMoov || !okMdat || moov <= mdat {
		t.Fatalf("moov_end.mp4 top-level offsets %v: want moov after mdat", offsets)
	}

	d, err := probeFile(t, "moov_end.mp4")
	if err != nil {
		t.Fatalf("Duration: %v", err)
	}
	if d < minDuration || d > maxDuration {
		t.Fatalf("Duration = %v, want [%v, %v]", d, minDuration, maxDuration)
	}
}

func TestDurationMoovAtFront(t *testing.T) {
	d, err := probeFile(t, "moov_front.mp4")
	if err != nil {
		t.Fatalf("Duration: %v", err)
	}
	if d < minDuration || d > maxDuration {
		t.Fatalf("Duration = %v, want [%v, %v]", d, minDuration, maxDuration)
	}
}

// TestDurationHeaderVariants: moov_end.mp4 with box headers a muxer may
// write instead of the plain 32-bit size.
func TestDurationHeaderVariants(t *testing.T) {
	moovEnd := readFixture(t, "moov_end.mp4")
	offsets := topLevelOffsets(t, moovEnd)
	free, mdat, moov := offsets["free"], offsets["mdat"], offsets["moov"]
	if free+8 != mdat || mdat >= moov || moov+uint64(binary.BigEndian.Uint32(moovEnd[moov:])) != uint64(len(moovEnd)) {
		t.Fatalf("moov_end.mp4 top-level offsets %v: want an 8-byte free box right before mdat, then moov as the last box", offsets)
	}

	// The free box and the mdat header become one 16-byte largesize mdat
	// header, so the payload keeps its offset.
	largeMdat := bytes.Clone(moovEnd)
	binary.BigEndian.PutUint32(largeMdat[free:], 1)
	copy(largeMdat[free+4:], "mdat")
	binary.BigEndian.PutUint64(largeMdat[free+8:], moov-free)

	moovToEOF := bytes.Clone(moovEnd)
	binary.BigEndian.PutUint32(moovToEOF[moov:], 0)

	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"64-bit largesize mdat", largeMdat},
		{"size-0 moov as the last box", moovToEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, err := mp4probe.Duration(bytes.NewReader(tc.data))
			if err != nil {
				t.Fatalf("Duration: %v", err)
			}
			if d < minDuration || d > maxDuration {
				t.Fatalf("Duration = %v, want [%v, %v]", d, minDuration, maxDuration)
			}
		})
	}
}

// TestDurationRejectsOversizedMoov: a moov one byte over the limit whose
// hdlr name fills it, playable otherwise. The file is sparse, so the test
// writes a few hundred bytes.
func TestDurationRejectsOversizedMoov(t *testing.T) {
	const moovSize = 64<<20 + 1
	moovEnd := readFixture(t, "moov_end.mp4")
	ftypSize := binary.BigEndian.Uint32(moovEnd)
	moovOff := topLevelOffsets(t, moovEnd)["moov"]
	mvhd := moovEnd[moovOff+8:]
	mvhd = mvhd[:binary.BigEndian.Uint32(mvhd)]
	if string(mvhd[4:8]) != "mvhd" {
		t.Fatalf("first moov child is %q, want mvhd", mvhd[4:8])
	}

	head := bytes.Clone(moovEnd[:ftypSize])
	appendHeader := func(size uint64, typ string) {
		head = binary.BigEndian.AppendUint32(head, uint32(size))
		head = append(head, typ...)
	}
	appendHeader(moovSize, "moov")
	head = append(head, mvhd...)
	left := uint64(moovSize - 8 - len(mvhd)) // trak runs to the end of moov
	appendHeader(left, "trak")
	appendHeader(left-8, "mdia")
	appendHeader(left-16, "hdlr")
	head = append(head, 0, 0, 0, 0) // version and flags
	head = append(head, 0, 0, 0, 0) // pre_defined
	head = append(head, "vide"...)
	head = append(head, make([]byte, 12)...) // reserved; the name follows

	f, err := os.Create(filepath.Join(t.TempDir(), "big_moov.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(head); err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(int64(ftypSize) + moovSize); err != nil {
		t.Fatal(err)
	}

	d, err := mp4probe.Duration(f)
	if !errors.Is(err, mp4probe.ErrInvalid) {
		t.Fatalf("Duration = %v, %v; want ErrInvalid", d, err)
	}
	if want := "more than 67108864"; !strings.Contains(err.Error(), want) {
		t.Fatalf("error %q does not contain %q", err, want)
	}
}

func TestDurationRejects(t *testing.T) {
	moovEnd := readFixture(t, "moov_end.mp4")
	moovOff := topLevelOffsets(t, moovEnd)["moov"]

	random := make([]byte, 4096)
	if _, err := rand.NewChaCha8([32]byte{1}).Read(random); err != nil {
		t.Fatal(err)
	}

	// The fixture with 1025 empty 8-byte free boxes after its ftyp: playable,
	// but walking it costs one seek and read per box.
	ftypSize := binary.BigEndian.Uint32(moovEnd)
	manyBoxes := bytes.Clone(moovEnd[:ftypSize])
	for range 1025 {
		manyBoxes = append(manyBoxes, 0, 0, 0, 8, 'f', 'r', 'e', 'e')
	}
	manyBoxes = append(manyBoxes, moovEnd[ftypSize:]...)
	// Exactly 1024 boxes are walked to the end: ftyp and 1023 free boxes.
	limitBoxes := bytes.Clone(moovEnd[:ftypSize])
	for range 1023 {
		limitBoxes = append(limitBoxes, 0, 0, 0, 8, 'f', 'r', 'e', 'e')
	}

	fmp4Path := recmuxtest.WriteSegment(t, t.TempDir(), recmuxtest.Segment{Start: time.Now(), Parts: 1})
	fmp4, err := os.ReadFile(fmp4Path)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name   string
		data   []byte
		reason string // substring of the error naming the rule that rejects it
	}{
		{"audio only", readFixture(t, "audio_only.mp4"), "no video track"},
		{"truncated by 16 bytes", moovEnd[:len(moovEnd)-16], "bytes left in the file"},
		{"free box before ftyp", append([]byte{0, 0, 0, 8, 'f', 'r', 'e', 'e'}, moovEnd...), "not ftyp"},
		{"random bytes", random, "not ftyp"},
		{"empty", nil, "empty file"},
		{"fragmented, mvhd duration 0", fmp4, "duration 0"},
		{"3 trailing bytes", append(bytes.Clone(moovEnd), 0, 0, 0), "3 trailing bytes"},
		{"1025 free boxes after ftyp", manyBoxes, "more than 1024 top-level boxes"},
		{"1024 boxes, no moov", limitBoxes, "no moov"},
		{"duplicated moov", append(bytes.Clone(moovEnd), moovEnd[moovOff:]...), "second moov"}, // moov is the last box
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, err := mp4probe.Duration(bytes.NewReader(tc.data))
			if !errors.Is(err, mp4probe.ErrInvalid) {
				t.Fatalf("Duration = %v, %v; want ErrInvalid", d, err)
			}
			if !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("error %q does not contain %q", err, tc.reason)
			}
		})
	}
}
