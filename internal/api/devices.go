package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/store"
	"github.com/RdestIO/RdestStream-Server/internal/usage"
)

var pinRe = regexp.MustCompile(`^[0-9]{6}$`)

// maxDeviceNameRunes caps the client-supplied device_name; longer names are
// silently truncated.
const maxDeviceNameRunes = 64

// capRunes truncates s to at most n runes (not bytes), so multi-byte
// characters are never split.
func capRunes(s string, n int) string {
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}

type pairRequest struct {
	Pin        string `json:"pin"`
	DeviceName string `json:"device_name"`
}

// Per client address bucket (ipKey), at most pairFailMax failed redemptions
// (unknown, expired or exhausted PIN) count within pairFailWindow; further
// pairing requests from that bucket get 429 without reaching the store.
// Below store.PinMaxAttempts, so one bucket alone cannot exhaust a PIN. The
// guess bound itself is the store's per-PIN attempt count; this cap only
// keeps a single address from burning other people's PINs. In memory, per
// process.
const (
	pairFailMax    = 10
	pairFailWindow = 15 * time.Minute
)

// handlePair redeems a PIN. Before the store it applies the per-address
// request limit (10/min) and the per-address failure cap; the store counts
// a failed attempt against every open PIN (store.PinMaxAttempts). A successful
// pairing rotates the stream's publish password and drops the publisher
// session opened before it (kickStalePublisher).
func (s *server) handlePair(w http.ResponseWriter, r *http.Request) {
	addr := clientIP(r)
	if !s.rl.allow(addr) {
		s.logRateLimited(r, "pair")
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many pairing attempts, try again later")
		return
	}

	var req pairRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	if !pinRe.MatchString(req.Pin) {
		writeError(w, http.StatusBadRequest, "invalid_pin_format", "pin must be exactly 6 digits")
		return
	}
	if wait := s.pairFails.retryAfter(addr); wait > 0 {
		s.logRateLimited(r, "pair_failures")
		w.Header().Set("Retry-After", retryAfterSeconds(wait))
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many failed pairing attempts from this address, try again later")
		return
	}
	token, err := auth.NewDeviceToken()
	if err != nil {
		s.internalError(w, "generate device token", err)
		return
	}

	hash := auth.HashToken(token)
	var st store.Stream
	err = s.pairDB.do(r.Context(), gateKey(addr), func() (err error) {
		st, err = s.st.RedeemPin(r.Context(), req.Pin, hash, capRunes(strings.TrimSpace(req.DeviceName), maxDeviceNameRunes))
		return err
	})
	switch {
	case errors.Is(err, errGateBusy):
		writeBusy(w)
		return
	case errors.Is(err, store.ErrPinNotFound):
		s.pairFails.record(addr)
		writeError(w, http.StatusNotFound, "pin_not_found", "unknown or already-used pin")
		return
	case errors.Is(err, store.ErrPinExpired):
		s.pairFails.record(addr)
		writeError(w, http.StatusGone, "pin_expired", "pin has expired, request a new one")
		return
	case errors.Is(err, store.ErrPinExhausted):
		s.pairFails.record(addr)
		writeError(w, http.StatusGone, "pin_expired", "pin is no longer valid after too many attempts, request a new one")
		return
	case err != nil:
		s.internalError(w, "redeem pin", err)
		return
	}
	// The password the replaced device holds no longer authenticates; drop
	// the session it may still be publishing over. Runs in the background so
	// the answer never waits on MediaMTX; the new device's session (opened
	// after this point, with the new password) is never touched.
	s.kickStalePublisher(st.Path, time.Now())
	// The new device row gets the app fields; the request itself was made
	// before pairing.
	markUsageDevice(r, usageDevice{TokenHash: hash})

	// The replaced device can no longer report its stop (its token is gone),
	// so a stream that is live right now gets `unpaired` up front; the next
	// publish clears it. Its open session ends as `unpaired` too, without
	// blocking its publisher; the publisher is being kicked anyway, and a
	// phone that re-paired while live reconnects with the new password and
	// opens the new device's session. An offline stream drops a stored
	// `unpaired` (the new device has not been unpaired) and keeps any other
	// reason. Reads the liveness snapshot without waiting on a MediaMTX
	// fetch; with no fresh sample all of this is skipped. Best-effort.
	ctx := context.WithoutCancel(r.Context())
	alive, fresh := s.live.snapshot()
	switch {
	case !fresh:
		s.log.Warn("pair: no fresh liveness sample; stop reason left as is", "path", st.Path)
	case alive[st.Path]:
		if err := s.st.SetStopReason(ctx, st.ID, "unpaired"); err != nil {
			s.log.Error("pair: set stop reason failed", "stream", st.ID, "err", err)
		}
		s.sessionRepaired(st.Path)
	default:
		if err := s.st.ClearStopReasonIf(ctx, st.ID, "unpaired"); err != nil {
			s.log.Error("pair: clear stop reason failed", "stream", st.ID, "err", err)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"device_token": token,
		"stream":       s.effectiveStreamBody(st),
	})
}

func (s *server) handleMeConfig(w http.ResponseWriter, r *http.Request) {
	token, ok := bearerToken(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "invalid_token", "missing or invalid device token")
		return
	}
	hash := auth.HashToken(token)
	st, found, err := s.st.TouchDeviceByTokenHash(r.Context(), hash)
	if err != nil {
		s.internalError(w, "lookup device", err)
		return
	}
	if !found {
		writeError(w, http.StatusUnauthorized, "invalid_token", "missing or invalid device token")
		return
	}
	markUsageDevice(r, usageDevice{TokenHash: hash, TeamID: st.TeamID, Paired: true})
	writeJSON(w, http.StatusOK, map[string]any{"stream": s.effectiveStreamBody(st)})
}

// handleMeState is polled by the phone every ~10s while streaming. It returns
// the device's pending remote-stop marker; the app stops its session when this
// value changes versus the baseline captured at stream start (a value-compare,
// immune to phone/server clock skew). Also refreshes last_seen_at. A valid
// source or local_recording parameter is queued for the stream's session;
// the answer does not depend on them.
func (s *server) handleMeState(w http.ResponseWriter, r *http.Request) {
	token, ok := bearerToken(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "invalid_token", "missing or invalid device token")
		return
	}
	hash := auth.HashToken(token)
	state, found, err := s.st.TouchDeviceState(r.Context(), hash)
	if err != nil {
		s.internalError(w, "lookup device state", err)
		return
	}
	if !found {
		writeError(w, http.StatusUnauthorized, "invalid_token", "missing or invalid device token")
		return
	}
	markUsageDevice(r, usageDevice{TokenHash: hash, TeamID: state.TeamID, Paired: true})
	if source, localRecording := usage.ParseSourceReport(r.URL.Query()); source != "" || localRecording != nil {
		s.sessionReported(state.StreamPath, source, localRecording)
	}
	var stopStr *string
	if state.StopRequestedAt != nil {
		ts := state.StopRequestedAt.UTC().Format(time.RFC3339Nano)
		stopStr = &ts
	}
	writeJSON(w, http.StatusOK, map[string]any{"stop_requested_at": stopStr, "record_enabled": s.recordingOn(state.RecordEnabled)})
}

// deviceFromToken resolves the Bearer device token (refreshing last_seen_at)
// and marks it for the request's usage statistics. On a missing or unknown
// token it writes 401 invalid_token, on a store error 500, and returns
// ok=false; the caller must then just return.
func (s *server) deviceFromToken(w http.ResponseWriter, r *http.Request) (store.DeviceAuth, bool) {
	token, ok := bearerToken(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "invalid_token", "missing or invalid device token")
		return store.DeviceAuth{}, false
	}
	hash := auth.HashToken(token)
	dev, found, err := s.st.TouchDeviceAuth(r.Context(), hash)
	if err != nil {
		s.internalError(w, "lookup device", err)
		return store.DeviceAuth{}, false
	}
	if !found {
		writeError(w, http.StatusUnauthorized, "invalid_token", "missing or invalid device token")
		return store.DeviceAuth{}, false
	}
	markUsageDevice(r, usageDevice{TokenHash: hash, TeamID: dev.Stream.TeamID, Paired: true})
	return dev, true
}

// handleMeRecording lets the paired phone switch server-side recording of its
// own stream on or off (same effects as the panel's record toggle).
func (s *server) handleMeRecording(w http.ResponseWriter, r *http.Request) {
	dev, ok := s.deviceFromToken(w, r)
	if !ok {
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	if req.Enabled == nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "enabled is required")
		return
	}
	if *req.Enabled && s.refuseRecordingPaused(w) {
		return
	}
	// The pairing does not record who created the PIN (an admin or a lead),
	// so the team cap leads have applies to every device.
	updated, _, found, err := s.st.SetStreamRecordEnabledCapped(r.Context(), dev.Stream.ID, *req.Enabled, s.cfg.LeadMaxRecordingStreamsPerTeam)
	if errors.Is(err, store.ErrLimit) {
		writeError(w, http.StatusConflict, "recording_limit_reached", "the team has reached its limit of recording streams")
		return
	}
	if err != nil {
		s.internalError(w, "set stream record_enabled", err)
		return
	}
	if !found {
		writeError(w, http.StatusUnauthorized, "invalid_token", "missing or invalid device token")
		return
	}
	s.reconcile.Kick()
	s.auditAs(r.Context(), "device:"+dev.DeviceID, "stream.record", dev.Stream.ID,
		map[string]any{"enabled": *req.Enabled, "device_name": dev.DeviceName})
	writeJSON(w, http.StatusOK, map[string]any{"record_enabled": s.recordingOn(updated.RecordEnabled)})
}

// recordingOn is record_enabled as devices and leads read it: the stream's
// flag, false while the free-space floor pauses recording. Admin reads keep
// the flag; the admin stats report the pause.
func (s *server) recordingOn(flag bool) bool {
	return flag && !s.reconcile.floor.paused()
}

// effectiveStreamBody is streamBody with record_enabled as recordingOn.
func (s *server) effectiveStreamBody(st store.Stream) streamBody {
	b := s.streamBody(st)
	b.RecordEnabled = s.recordingOn(st.RecordEnabled)
	return b
}

// refuseRecordingPaused answers 409 recording_paused while the free-space
// floor pauses recording: devices and leads cannot switch recording on then.
func (s *server) refuseRecordingPaused(w http.ResponseWriter) bool {
	if !s.reconcile.floor.paused() {
		return false
	}
	writeError(w, http.StatusConflict, "recording_paused", "recording is paused: the server is low on disk space")
	return true
}

// deviceStopReasons are the stop reasons a device may report. `unpaired` is
// written only by the server and `no_signal` is only derived, never stored.
var deviceStopReasons = map[string]bool{
	"device_stop":      true,
	"panel_stop":       true,
	"system_stop":      true,
	"usb_grabber_lost": true,
	"device_error":     true,
}

// maxStopReportAgeMs is the age past which a stop report is acknowledged but
// not stored.
const maxStopReportAgeMs = 600_000

type meStoppedRequest struct {
	Reason string `json:"reason"`
	// Raw so that a non-integer value is invalid_elapsed, not invalid_json.
	ElapsedMs json.RawMessage `json:"elapsed_ms"`
}

// handleMeStopped records why the device's stream stopped. elapsed_ms is the
// time between the stop and this attempt on the phone's monotonic clock, so
// the stop time does not depend on the phone's wall clock. The store skips a
// report about a session older than the stream's last publish; that and a
// report older than maxStopReportAgeMs still answer 204. A report of a known
// token at most maxStopReportAgeMs old, skipped or not, is also queued for
// the stream's session.
func (s *server) handleMeStopped(w http.ResponseWriter, r *http.Request) {
	token, ok := bearerToken(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "invalid_token", "missing or invalid device token")
		return
	}
	var req meStoppedRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	if !deviceStopReasons[req.Reason] {
		writeError(w, http.StatusBadRequest, "invalid_reason", "unknown stop reason")
		return
	}
	var elapsedMs int64
	if raw := strings.TrimSpace(string(req.ElapsedMs)); raw != "" && raw != "null" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "invalid_elapsed", "elapsed_ms must be a non-negative integer")
			return
		}
		elapsedMs = n
	}
	if elapsedMs > maxStopReportAgeMs {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	stoppedAt := time.Now().Add(-time.Duration(elapsedMs) * time.Millisecond)
	hash := auth.HashToken(token)
	ref, found, err := s.st.RecordDeviceStop(r.Context(), hash, req.Reason, stoppedAt)
	if err != nil {
		s.internalError(w, "record device stop", err)
		return
	}
	if !found {
		writeError(w, http.StatusUnauthorized, "invalid_token", "missing or invalid device token")
		return
	}
	markUsageDevice(r, usageDevice{TokenHash: hash, TeamID: ref.TeamID, Paired: true})
	s.sessionStopped(ref.StreamPath, req.Reason, stoppedAt)
	w.WriteHeader(http.StatusNoContent)
}

func isConflict(err error) bool {
	return errors.Is(err, store.ErrConflict)
}

// --- DELETE /api/v1/teams/{id}/streams/{sid}/device ---

// handleLeadUnpairDevice is the team lead's unpair of a stream of their own
// team, with the admin's DELETE /admin/devices/{id} effect: the device token
// is revoked, the stream's publish password rotated and its stop reason set
// to `unpaired` in one transaction scoped to the team, the publisher session
// dropped and the open session ended. 404 device_not_found when nothing is
// paired.
func (s *server) handleLeadUnpairDevice(w http.ResponseWriter, r *http.Request) {
	teamID := chi.URLParam(r, "id")
	st, ok := s.requireLeadOwnedStream(w, r, teamID, chi.URLParam(r, "sid"))
	if !ok {
		return
	}
	newPass, err := auth.NewPublishPassword()
	if err != nil {
		s.internalError(w, "generate publish password", err)
		return
	}
	path, deviceID, found, err := s.st.UnpairStreamDevice(r.Context(), st.ID, teamID, newPass)
	if err != nil {
		s.internalError(w, "unpair stream device", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "device_not_found", "stream has no paired device")
		return
	}
	s.kickStalePublisher(path, time.Now())
	s.sessionEnded(path, "unpaired")
	s.audit(r, "device.unpair", deviceID, map[string]any{"path": path, "stream_id": st.ID, "team_id": teamID})
	w.WriteHeader(http.StatusNoContent)
}

// Bounds of kickStalePublisher: the whole run, how long it keeps watching
// after cutoff, and the pause before the next round while a stale publisher
// or a MediaMTX failure is pending and while nothing stale is seen. Every
// round on a path nobody publishes makes MediaMTX log "path not found", so
// the watch looks only every staleKickIdlePause then.
const (
	staleKickBound = 30 * time.Second
	// staleKickGrace outlasts MediaMTX's default read timeout and WebRTC
	// handshake timeout (10 s each): a publisher that authenticated just
	// before cutoff but was not yet the path's source becomes it within that
	// time or is dropped by MediaMTX.
	staleKickGrace     = 15 * time.Second
	staleKickPause     = 500 * time.Millisecond
	staleKickIdlePause = 3 * time.Second
)

// kickStalePublisher drops, in the background, path's publisher if its
// session or connection was created before cutoff: one that authenticated
// with a publish password rotated at cutoff. A session created later
// authenticated with the new password and is left alone, so a device paired
// at cutoff is never kicked however slow MediaMTX is. Rounds repeat for
// staleKickGrace after cutoff, so a stale publisher that becomes the source
// only after cutoff is caught too, and then until no stale publisher is left
// or staleKickBound passes (MediaMTX unreachable), which is logged. Assumes
// the server's and MediaMTX's clocks agree (one host).
//
// Runs end early when the server stops (stopKicks), and none starts after.
func (s *server) kickStalePublisher(path string, cutoff time.Time) {
	s.runKickRounds(path, cutoff, s.kickStaleOnce,
		"kick of the previous publisher failed; retrying",
		"previous publisher may still be publishing: MediaMTX did not confirm the kick")
}

// kickRestreamReaders drops, in the background, the readers of path that
// authenticated before cutoff with the restream key changed at cutoff: user
// auth.RestreamUser (the key) or auth.EmbedUser (an embed token signed with
// it). Panel viewers and the server's own reads (auth.PlaybackUser) stay.
// Rounds as in kickStalePublisher, so a reader that authenticated just
// before cutoff and joins the path later is caught too.
func (s *server) kickRestreamReaders(path string, cutoff time.Time) {
	s.runKickRounds(path, cutoff, s.kickRestreamReadersOnce,
		"kick of a restream reader failed; retrying",
		"restream readers may still be watching with the previous key: MediaMTX did not confirm the kick")
}

// runKickRounds runs once in the background until it reports done and
// staleKickGrace has passed since cutoff, pausing staleKickPause between
// rounds while something is pending and staleKickIdlePause while nothing
// is; staleKickBound ends it (gaveUp is logged then). Runs end early when the
// server stops (stopKicks), and none starts after.
func (s *server) runKickRounds(path string, cutoff time.Time, once func(context.Context, string, time.Time) (bool, error), retry, gaveUp string) {
	s.kickMu.Lock()
	defer s.kickMu.Unlock()
	if s.kickCtx.Err() != nil {
		return
	}
	s.kicks.Go(func() {
		ctx, cancel := context.WithTimeout(s.kickCtx, staleKickBound)
		defer cancel()
		for {
			done, err := once(ctx, path, cutoff)
			if done && time.Since(cutoff) >= staleKickGrace {
				return
			}
			if err != nil && s.kickCtx.Err() == nil { // not when stopKicks cut the call short
				s.log.Warn(retry, "path", path, "err", err)
			}
			pause := staleKickPause
			if done {
				pause = staleKickIdlePause
			}
			select {
			case <-ctx.Done():
				if !done && s.kickCtx.Err() == nil {
					s.log.Error(gaveUp, "path", path)
				}
				return
			case <-time.After(pause):
			}
		}
	})
}

// stopKicks cancels every kickStalePublisher run and waits for them to end,
// or for ctx.
func (s *server) stopKicks(ctx context.Context) {
	s.kickMu.Lock()
	s.kickStop()
	s.kickMu.Unlock()
	done := make(chan struct{})
	go func() {
		s.kicks.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// kickStaleOnce looks at path's publisher and kicks it if it predates
// cutoff. done reports that no publisher from before cutoff remains.
func (s *server) kickStaleOnce(ctx context.Context, path string, cutoff time.Time) (done bool, err error) {
	p, found, err := s.mtx.getPath(ctx, path)
	if err != nil {
		return false, err
	}
	if !found || p.Source.ID == "" {
		return true, nil
	}
	collection, known := sourceKickPath[p.Source.Type]
	if !known {
		return true, nil // not a publisher session MediaMTX can kick
	}
	sess, err := s.mtxSession(ctx, collection, p.Source.ID)
	if err != nil {
		return false, err
	}
	if !sess.Created.Before(cutoff) {
		return true, nil
	}
	if err := s.mtxKick(ctx, collection, p.Source.ID); err != nil {
		return false, err
	}
	// Confirmed by the next round's look at the path.
	return false, nil
}

// kickRestreamReadersOnce kicks path's readers that authenticated with the
// restream key before cutoff (kickRestreamReaders). done reports that none
// is left.
func (s *server) kickRestreamReadersOnce(ctx context.Context, path string, cutoff time.Time) (done bool, err error) {
	p, found, err := s.mtx.getPath(ctx, path)
	if err != nil {
		return false, err
	}
	if !found {
		return true, nil
	}
	done = true
	for _, rd := range p.Readers {
		collection, known := sourceKickPath[rd.Type]
		if !known {
			continue
		}
		sess, err := s.mtxSession(ctx, collection, rd.ID)
		if errors.Is(err, errMTXSessionGone) {
			continue // left since the path was read
		}
		if err != nil {
			return false, err
		}
		if (sess.User != auth.RestreamUser && sess.User != auth.EmbedUser) || !sess.Created.Before(cutoff) {
			continue
		}
		if err := s.mtxKick(ctx, collection, rd.ID); err != nil {
			return false, err
		}
		done = false // confirmed by the next round's look at the path
	}
	return done, nil
}

// errMTXSessionGone: MediaMTX does not know the session or connection.
var errMTXSessionGone = errors.New("mediamtx session gone")

// mtxSessionInfo is what the server reads of a MediaMTX session or
// connection: when it was created and the user it authenticated as.
type mtxSessionInfo struct {
	Created time.Time `json:"created"`
	User    string    `json:"user"`
}

// mtxSession reads a MediaMTX session or connection; errMTXSessionGone when
// MediaMTX answers 404.
func (s *server) mtxSession(ctx context.Context, collection, id string) (mtxSessionInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.mtx.base+"/v3/"+collection+"/get/"+id, nil)
	if err != nil {
		return mtxSessionInfo{}, err
	}
	resp, err := s.mtx.hc.Do(req)
	if err != nil {
		return mtxSessionInfo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return mtxSessionInfo{}, fmt.Errorf("%w: %s %s", errMTXSessionGone, collection, id)
	}
	if resp.StatusCode != http.StatusOK {
		return mtxSessionInfo{}, fmt.Errorf("mediamtx %s get: status %d", collection, resp.StatusCode)
	}
	var body mtxSessionInfo
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return mtxSessionInfo{}, err
	}
	return body, nil
}

// mtxKick asks MediaMTX to drop a session or connection. The answer is not
// checked: callers confirm by looking at the path again.
func (s *server) mtxKick(ctx context.Context, collection, id string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.mtx.base+"/v3/"+collection+"/kick/"+id, nil)
	if err != nil {
		return err
	}
	resp, err := s.mtx.hc.Do(req)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}
