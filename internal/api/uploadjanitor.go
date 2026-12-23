package api

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	uploadJanitorEvery = time.Hour
	uploadKeepComplete = 30 * 24 * time.Hour // from completed_at
	uploadKeepIdle     = 7 * 24 * time.Hour  // unfinished, from updated_at
	uploadOrphanMinAge = time.Hour
)

// runUploadJanitor sweeps at once, then every uploadJanitorEvery, until ctx ends.
func (s *server) runUploadJanitor(ctx context.Context) {
	s.sweepUploads(ctx, time.Now())
	t := time.NewTicker(uploadJanitorEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			s.sweepUploads(ctx, now)
		}
	}
}

// uploadFileID returns the upload id of a "<uuid>.mp4" or "<uuid>.mp4.part"
// file name.
func uploadFileID(name string) (string, bool) {
	id, ok := strings.CutSuffix(name, ".mp4.part")
	if !ok {
		id, ok = strings.CutSuffix(name, ".mp4")
	}
	return id, ok && uuidRe.MatchString(id)
}

// sweepUploads deletes expired upload rows with their files, then files
// without a row (orphans). Errors are logged and the pass continues.
func (s *server) sweepUploads(ctx context.Context, now time.Time) {
	refs, err := s.st.DeleteExpiredUploads(ctx, now.Add(-uploadKeepComplete), now.Add(-uploadKeepIdle))
	if err != nil {
		s.log.Warn("upload cleanup: delete expired rows", "err", err)
	}
	for _, ref := range refs {
		s.removeUploadFiles(ref)
	}
	if len(refs) > 0 {
		s.log.Info("upload cleanup: expired uploads removed", "count", len(refs))
	}
	s.sweepOrphanUploads(ctx, now)
}

type orphanCandidate struct {
	path string
	id   string
}

// sweepOrphanUploads lists the disk first and asks the database second, so a
// row created after the listing can never lose its file. Only
// <UploadsDir>/<uuid>/<uuid>.mp4[.part] files are considered; anything else
// is left alone.
func (s *server) sweepOrphanUploads(ctx context.Context, now time.Time) {
	cutoff := now.Add(-uploadOrphanMinAge)
	roots, err := os.ReadDir(s.cfg.UploadsDir)
	if err != nil {
		if !os.IsNotExist(err) {
			s.log.Warn("upload cleanup: read uploads dir", "err", err)
		}
		return
	}
	var dirs []string
	var cands []orphanCandidate
	var ids []string
	seen := map[string]bool{}
	for _, d := range roots {
		if !d.IsDir() || !uuidRe.MatchString(d.Name()) {
			continue
		}
		dir := filepath.Join(s.cfg.UploadsDir, d.Name())
		dirs = append(dirs, dir)
		files, err := os.ReadDir(dir)
		if err != nil {
			s.log.Warn("upload cleanup: read stream dir", "dir", dir, "err", err)
			continue
		}
		for _, f := range files {
			id, ok := uploadFileID(f.Name())
			if !ok || !f.Type().IsRegular() {
				continue
			}
			info, err := f.Info()
			if err != nil || !info.ModTime().Before(cutoff) {
				continue
			}
			cands = append(cands, orphanCandidate{path: filepath.Join(dir, f.Name()), id: id})
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}

	if len(cands) > 0 {
		existing, err := s.st.ExistingUploadIDs(ctx, ids)
		if err != nil {
			s.log.Warn("upload cleanup: look up upload ids", "err", err)
			return
		}
		removed := 0
		for _, c := range cands {
			if existing[c.id] {
				continue
			}
			if err := os.Remove(c.path); err != nil {
				if !os.IsNotExist(err) {
					s.log.Warn("upload cleanup: remove orphan", "path", c.path, "err", err)
				}
				continue
			}
			removed++
		}
		if removed > 0 {
			s.log.Info("upload cleanup: orphan files removed", "count", removed)
		}
	}

	for _, dir := range dirs {
		info, err := os.Stat(dir)
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		left, err := os.ReadDir(dir)
		if err != nil || len(left) > 0 {
			continue
		}
		if err := os.Remove(dir); err != nil && !os.IsNotExist(err) {
			s.log.Warn("upload cleanup: remove stream dir", "dir", dir, "err", err)
		}
	}
}
