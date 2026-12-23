package recmux_test

import (
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/recmux"
)

func TestParseFilename(t *testing.T) {
	ts, ok := recmux.ParseFilename("2026-07-23_13-36-25-506595.mp4")
	if !ok {
		t.Fatal("expected filename to parse")
	}
	want := time.Date(2026, 7, 23, 13, 36, 25, 506595000, time.UTC)
	if !ts.Equal(want) {
		t.Fatalf("got %v, want %v", ts, want)
	}

	for _, name := range []string{
		"2026-07-23_13-36-25-506595.mkv", // wrong extension
		"2026-07-23_13-36-25.mp4",        // missing microseconds
		"2026-07-23_13-36-25-5065.mp4",   // microseconds not 6 digits
		"2026-13-23_13-36-25-506595.mp4", // invalid month
		"garbage.mp4",
		".mp4",
		"2026-07-23_13-36-25-abcdef.mp4", // non-numeric microseconds
	} {
		if _, ok := recmux.ParseFilename(name); ok {
			t.Errorf("expected %q not to parse", name)
		}
	}
}
