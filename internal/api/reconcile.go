package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// --- MediaMTX control-API: per-path config management (Stage 5) ---
//
// Endpoints verified against bluenviron/mediamtx 1.19.3:
//   GET    /v3/config/paths/list                 -> {"itemCount":n,"items":[{"name":...,"record":bool,...}]}
//   POST   /v3/config/paths/add/{name}  {"record":true}
//   PATCH  /v3/config/paths/patch/{name} {"record":bool}
//   DELETE /v3/config/paths/delete/{name}
//
// These changes live only in MediaMTX's memory (the mounted mediamtx.yml is
// read-only), hence the reconciler below re-applies them on startup and
// periodically.

// pathConfig is the subset of a MediaMTX path configuration we manage.
type pathConfig struct {
	Name   string `json:"name"`
	Record bool   `json:"record"`
}

// listPathConfigs returns the explicit path configurations currently known
// to MediaMTX (including the static "all_others" from mediamtx.yml).
func (c *mtxClient) listPathConfigs(ctx context.Context) ([]pathConfig, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.base+"/v3/config/paths/list?itemsPerPage=500", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("mediamtx config paths list: status %d", resp.StatusCode)
	}
	var body struct {
		Items []pathConfig `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	return body.Items, nil
}

// mutatePathConfig issues a config mutation (add/patch/delete) for one path.
func (c *mtxClient) mutatePathConfig(ctx context.Context, method, op, name string, body any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/v3/config/paths/"+op+"/"+name, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("mediamtx config paths %s %s: status %d (%s)", op, name, resp.StatusCode, bytes.TrimSpace(msg))
	}
	return nil
}

func (c *mtxClient) addRecordingPath(ctx context.Context, name string) error {
	return c.mutatePathConfig(ctx, http.MethodPost, "add", name, map[string]any{"record": true})
}

func (c *mtxClient) patchRecordingPath(ctx context.Context, name string, record bool) error {
	return c.mutatePathConfig(ctx, http.MethodPatch, "patch", name, map[string]any{"record": record})
}

func (c *mtxClient) deletePathConfig(ctx context.Context, name string) error {
	return c.mutatePathConfig(ctx, http.MethodDelete, "delete", name, nil)
}

// --- Reconciler ---

// recordingPathsLister is the slice of the Store the reconciler needs.
type recordingPathsLister interface {
	ListRecordingPaths(ctx context.Context) ([]string, error)
}

// staticPathName is the catch-all path from mediamtx.yml; never touched by
// the reconciler.
const staticPathName = "all_others"

// reconciler keeps MediaMTX's in-memory per-path configs in sync with the
// record_enabled column: every stream with recording enabled gets an explicit
// path config with {"record": true}; explicit configs for anything else are
// removed. MediaMTX API changes do not survive its restarts, so the loop
// re-reconciles on startup, on every toggle (Kick) and periodically.
type reconciler struct {
	st    recordingPathsLister
	mtx   *mtxClient
	log   *slog.Logger
	kick  chan struct{}
	floor *recordFloor // nil: no free-space floor

	resyncEvery time.Duration
	maxBackoff  time.Duration
}

// recordFloorCheckEvery is how often watchFloor measures the recordings
// volume between reconciles.
const recordFloorCheckEvery = 10 * time.Second

// recordFloor pauses recording while the recordings volume has less than
// floor bytes free for an unprivileged writer, and resumes it once free
// space reaches 1.5 times the floor. A failed measurement (total 0) keeps
// the current state.
type recordFloor struct {
	dir   string
	floor int64 // bytes; 0 = off
	usage func(dir string) (total, free int64)
	log   *slog.Logger

	mu       sync.Mutex
	isPaused bool
}

func newRecordFloor(dir string, floor int64, usage func(string) (int64, int64), log *slog.Logger) *recordFloor {
	return &recordFloor{dir: dir, floor: floor, usage: usage, log: log}
}

// check measures the volume, updates the paused state and reports whether
// it changed.
func (f *recordFloor) check() bool {
	if f == nil || f.floor <= 0 {
		return false
	}
	total, free := f.usage(f.dir)
	if total <= 0 {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case !f.isPaused && free < f.floor:
		f.isPaused = true
		f.log.Warn("recordings volume below RECORDINGS_MIN_FREE_MB; recording paused for every stream",
			"free_bytes", free, "floor_bytes", f.floor)
		return true
	case f.isPaused && free >= f.floor+f.floor/2:
		f.isPaused = false
		f.log.Info("recordings volume has free space again; recording resumes",
			"free_bytes", free, "floor_bytes", f.floor)
		return true
	}
	return false
}

// paused reports whether recording is paused for lack of space.
func (f *recordFloor) paused() bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.isPaused
}

// watchFloor measures the recordings volume every recordFloorCheckEvery and
// kicks a reconcile when the paused state changes.
func (r *reconciler) watchFloor(ctx context.Context) {
	if r.floor == nil || r.floor.floor <= 0 {
		return
	}
	t := time.NewTicker(recordFloorCheckEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if r.floor.check() {
				r.Kick()
			}
		}
	}
}

func newReconciler(st recordingPathsLister, mtx *mtxClient, log *slog.Logger) *reconciler {
	return &reconciler{
		st:          st,
		mtx:         mtx,
		log:         log,
		kick:        make(chan struct{}, 1),
		resyncEvery: time.Minute,
		maxBackoff:  time.Minute,
	}
}

// Kick asks the loop to reconcile as soon as possible (non-blocking).
func (r *reconciler) Kick() {
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

// run loops forever: reconcile, then wait for a kick, a retry backoff (on
// failure) or the periodic resync. Startup failures are expected (compose may
// still be starting MediaMTX) and retried with backoff.
func (r *reconciler) run(ctx context.Context) {
	failures := 0
	for {
		var wait time.Duration
		if err := r.reconcile(ctx); err != nil {
			failures++
			wait = min(r.maxBackoff, time.Duration(1<<min(failures, 6))*time.Second)
			r.log.Warn("mediamtx recording reconcile failed; will retry",
				"attempt", failures, "retry_in", wait.String(), "err", err)
		} else {
			failures = 0
			wait = r.resyncEvery
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		case <-r.kick:
		}
	}
}

// reconcile makes MediaMTX's explicit path configs match the desired state.
// It is idempotent: when everything matches it performs no mutations. While
// the recordings floor is paused, configs of record-enabled streams are kept
// with record:false and none is added.
func (r *reconciler) reconcile(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	r.floor.check()
	paused := r.floor.paused()

	paths, err := r.st.ListRecordingPaths(ctx)
	if err != nil {
		return fmt.Errorf("list desired recording paths: %w", err)
	}
	desired := make(map[string]bool, len(paths))
	for _, p := range paths {
		desired[p] = true
	}

	current, err := r.mtx.listPathConfigs(ctx)
	if err != nil {
		return fmt.Errorf("list mediamtx path configs: %w", err)
	}

	seen := map[string]bool{}
	for _, pc := range current {
		if pc.Name == staticPathName {
			continue
		}
		seen[pc.Name] = true
		switch {
		case !desired[pc.Name]:
			if err := r.mtx.deletePathConfig(ctx, pc.Name); err != nil {
				return err
			}
			r.log.Info("mediamtx recording path removed", "path", pc.Name)
		case paused && pc.Record:
			if err := r.mtx.patchRecordingPath(ctx, pc.Name, false); err != nil {
				return err
			}
			r.log.Info("mediamtx recording paused on path (low disk space)", "path", pc.Name)
		case !paused && !pc.Record:
			if err := r.mtx.patchRecordingPath(ctx, pc.Name, true); err != nil {
				return err
			}
			r.log.Info("mediamtx recording re-enabled on path", "path", pc.Name)
		}
	}
	for p := range desired {
		if seen[p] || paused {
			continue
		}
		if err := r.mtx.addRecordingPath(ctx, p); err != nil {
			return err
		}
		r.log.Info("mediamtx recording path added", "path", p)
	}
	return nil
}
