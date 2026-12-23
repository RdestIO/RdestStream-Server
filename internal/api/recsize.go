package api

import "path/filepath"

// recordingsDirFor is the on-disk directory of one stream's segments:
// /recordings/{path}/%Y-%m-%d_%H-%M-%S-%f.mp4 (%f = microseconds, container
// clock = UTC), mounted read-only into the server.
func (s *server) recordingsDirFor(path string) string {
	return filepath.Join(s.cfg.RecordingsDir, path)
}
