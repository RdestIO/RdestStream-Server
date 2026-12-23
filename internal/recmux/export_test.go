package recmux

import "testing"

// SetMaxOutputSize sets the largest MP4 the muxer writes for the rest of the
// test.
func SetMaxOutputSize(t testing.TB, n int64) {
	old := maxOutputSize
	maxOutputSize = n
	t.Cleanup(func() { maxOutputSize = old })
}

// ReadFileInfoPrefix is ReadFileInfo on the first size bytes of path, as if
// the file ended there; full parses every part instead (the reference the
// header walk must match).
func ReadFileInfoPrefix(path string, size int64, full bool) (FileInfo, error) {
	if full {
		return readFileInfo(path, size, fullSpans)
	}
	return readFileInfo(path, size, tailSpans)
}
