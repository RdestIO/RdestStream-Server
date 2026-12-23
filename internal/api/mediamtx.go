package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// markPublishedTimeout bounds the publish hook's MarkPublished write.
const markPublishedTimeout = 2 * time.Second

// mtxAuthRequest is the body MediaMTX POSTs to the auth hook
// (authMethod: http). Fields we do not use are ignored.
type mtxAuthRequest struct {
	User     string `json:"user"`
	Password string `json:"password"`
	IP       string `json:"ip"`
	Action   string `json:"action"`
	Path     string `json:"path"`
	Protocol string `json:"protocol"`
}

// mediaMTXHookUser is the HTTP Basic user MediaMTX presents to the hook,
// with MEDIAMTX_HOOK_SECRET as password, when that is set.
const mediaMTXHookUser = "mediamtx"

// handleMediaMTXAuth answers MediaMTX authentication requests:
// 200 with empty body allows, any other status denies.
func (s *server) handleMediaMTXAuth(w http.ResponseWriter, r *http.Request) {
	if secret := s.cfg.MediaMTXHookSecret; secret != "" {
		// Only MediaMTX knows the secret: another client on the compose
		// network cannot use the hook to try credentials or to stamp
		// publish sessions. Both comparisons always run.
		user, pass, _ := r.BasicAuth()
		userOK := constEq(user, mediaMTXHookUser)
		passOK := constEq(pass, secret)
		if !userOK || !passOK {
			// Once per caller address and minute, this warning and the
			// access line: any container on the network can send these.
			if s.rateLog == nil || s.rateLog.allow("mediamtx-hook-secret|"+ipKey(clientIP(r))) {
				s.log.Warn("mediamtx auth: request without the hook secret refused", "remote", r.RemoteAddr)
			} else {
				silenceRequest(r)
			}
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
	}
	var req mtxAuthRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.log.Warn("mediamtx auth: bad request body", "err", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	switch req.Action {
	case "publish":
		// RTSP clients ask first without credentials, and no stream has an
		// empty publish user or password: refused without a lookup.
		if req.User == "" || req.Password == "" {
			break
		}
		// Every other attempt from the internet to publish reaches this
		// lookup, within a hookPub slot (held for the lookup only), so a
		// flood of them cannot hold the whole pool. No cache: a rotated
		// publish password must be refused at the next attempt.
		var st store.Stream
		var found bool
		err := s.hookPub.do(r.Context(), gateKey(req.IP), func() (err error) {
			st, found, err = s.st.GetStreamByPath(r.Context(), req.Path)
			return err
		})
		if errors.Is(err, errGateBusy) {
			s.log.Warn("mediamtx auth: busy, publish refused", "path", req.Path, "protocol", req.Protocol)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if err != nil {
			s.log.Error("mediamtx auth: stream lookup failed", "err", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		// Evaluate both comparisons unconditionally (constant-time).
		userOK := constEq(req.User, st.PublishUser)
		passOK := constEq(req.Password, st.PublishPass)
		if found && userOK && passOK {
			// Every authorized publish starts a new session: stamp it and
			// clear the previous stop reason. A failure never denies the
			// publish; the write is detached from the request so MediaMTX
			// hanging up cannot abort it, and bounded so a slow database
			// cannot hold the hook open. Only an authorized publish gets
			// here, after the hookPub slot was released.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), markPublishedTimeout)
			err := s.st.MarkPublished(ctx, req.Path)
			cancel()
			if err != nil {
				s.log.Error("mediamtx auth: mark published failed", "path", req.Path, "err", err)
			}
			w.WriteHeader(http.StatusOK)
			return
		}
	case "api", "playback", "metrics", "pprof":
		// MediaMTX's own HTTP servers (authHTTPExclude: [] in mediamtx.yml):
		// the control API, the recordings playback server, metrics and
		// pprof. Only the server's credential passes, without a lookup;
		// both comparisons always run. A success is left out of the access
		// log: the server calls the API several times a second.
		userOK := constEq(req.User, auth.MediaMTXAPIUser)
		passOK := constEq(req.Password, s.mtxAPIPass)
		if userOK && passOK && req.Password != "" {
			quietRequest(r)
			w.WriteHeader(http.StatusOK)
			return
		}
	case "read":
		// Short-lived playback token issued by POST /streams/{id}/playback
		// (authed, scope "all"), POST /public/views/{slug}/streams/{sid}/playback
		// or POST /public/restream/{path}/playback (both anonymous, scope
		// "live"). Required scope "live": every kind may watch live (an "all"
		// token satisfies "live" too — see VerifyPlaybackToken), but this is
		// the only place a "live" token verifies — it does not unlock the
		// recordings proxy (see recordings.go). WHEP requests carry the
		// Basic-auth user/password in the same hook fields (protocol
		// "webrtc"); the token also works for RTSP, RTMP and SRT reads. The server's
		// own thumbnails and probes read with such a token too
		// (internalRTSPURL).
		webUserOK := constEq(req.User, auth.PlaybackUser)
		tokenOK := auth.VerifyPlaybackToken(s.cfg.PlaybackSecret, req.Path, auth.PlaybackScopeLive, req.Password, time.Now())
		if webUserOK && tokenOK {
			w.WriteHeader(http.StatusOK)
			return
		}
		// Restream: user "restream" + this stream's own read key
		// (RTSP/RTSPS, SRT streamid, RTMP query, WHEP basic auth). Looked up
		// only after the check above failed, so panel viewers cost no DB
		// query and keep working while the DB is down.
		// Both comparisons always run (constant-time). An empty key means
		// restream is disabled and never matches, not even an empty
		// password. Read only: the publish branch above never consults it.
		// Embed-page tokens (user "embed", scope "live") are signed with
		// auth.RestreamPlaybackSecret(base secret, current key), so disabling
		// or rotating the key rejects them at the next connection attempt;
		// the key change also ends the sessions already open under either
		// user (kickRestreamReaders). Only those two users can match, and
		// never with an empty password: anything else is refused without a
		// lookup.
		restreamUserOK := constEq(req.User, auth.RestreamUser)
		embedUserOK := constEq(req.User, auth.EmbedUser)
		if req.Password == "" || (!restreamUserOK && !embedUserOK) {
			break
		}
		var key string
		var found bool
		err := s.hookRead.do(r.Context(), gateKey(req.IP), func() (err error) {
			key, found, err = s.st.GetRestreamKeyByPath(r.Context(), req.Path)
			return err
		})
		if errors.Is(err, errGateBusy) {
			s.log.Warn("mediamtx auth: busy, read refused", "path", req.Path, "protocol", req.Protocol)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if err != nil {
			s.log.Error("mediamtx auth: restream key lookup failed", "err", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		restreamKeyOK := constEq(req.Password, key)
		embedTokenOK := auth.VerifyPlaybackToken(auth.RestreamPlaybackSecret(s.cfg.PlaybackSecret, key), req.Path, auth.PlaybackScopeLive, req.Password, time.Now())
		if found && key != "" && ((restreamUserOK && restreamKeyOK) || (embedUserOK && embedTokenOK)) {
			w.WriteHeader(http.StatusOK)
			return
		}
	}

	// Never log credentials. Every RTSP client asks first without
	// credentials and sends them only after this refusal: that request is
	// left out of the warnings and the access log. Other refusals are
	// logged, with their access line, once per end client address (as
	// MediaMTX reports it) and minute: anyone on the internet can send them.
	switch {
	case req.Protocol == "rtsp" && req.User == "" && req.Password == "":
		silenceRequest(r)
		s.log.Debug("mediamtx auth: anonymous rtsp request refused", "ip", req.IP, "action", req.Action, "path", req.Path)
	case s.rateLog == nil || s.rateLog.allow("mediamtx-denied|"+ipKey(req.IP)):
		s.log.Warn("mediamtx auth denied",
			"ip", req.IP,
			"action", req.Action,
			"path", req.Path,
			"protocol", req.Protocol,
		)
	default:
		silenceRequest(r)
	}
	w.WriteHeader(http.StatusUnauthorized)
}
