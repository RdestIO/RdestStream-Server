package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// audit records an admin mutation in the audit log with the caller's sub as
// actor. Best-effort: a failed append is logged and never fails the request
// (the mutation already succeeded).
func (s *server) audit(r *http.Request, action, target string, details map[string]any) {
	s.auditAs(r.Context(), claimsFrom(r.Context()).Subject, action, target, details)
}

// auditAs is audit with an explicit actor — for public endpoints that act
// on behalf of an identity that is not in the request context (the invite
// registration acts as the freshly created user).
func (s *server) auditAs(ctx context.Context, actorSub, action, target string, details map[string]any) {
	// The mutation already happened — the audit write must not die with the
	// client connection. Strip cancellation (but keep any values) so a client
	// that drops the connection right after the response can't evade the log.
	ctx = context.WithoutCancel(ctx)
	if err := s.st.AppendAudit(ctx, actorSub, action, target, details); err != nil {
		s.log.Error("audit append failed", "action", action, "target", target, "err", err)
	}
}

// --- GET /api/v1/admin/audit ---

func (s *server) handleListAudit(w http.ResponseWriter, r *http.Request) {
	q := store.AuditQuery{
		Actor:  strings.TrimSpace(r.URL.Query().Get("actor")),
		Action: strings.TrimSpace(r.URL.Query().Get("action")),
		Target: strings.TrimSpace(r.URL.Query().Get("target")),
		Limit:  intQueryParam(r, "limit", 50),
	}
	q.Limit = max(1, min(q.Limit, 200))
	if v := r.URL.Query().Get("before"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "invalid_before", "before must be a positive integer id")
			return
		}
		q.Before = n
	}
	for name, dst := range map[string]**time.Time{"from": &q.From, "to": &q.To} {
		if v := r.URL.Query().Get(name); v != "" {
			ts, err := time.Parse(time.RFC3339, v)
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid_time", name+" must be an RFC 3339 timestamp")
				return
			}
			*dst = &ts
		}
	}

	entries, err := s.st.ListAudit(r.Context(), q)
	if err != nil {
		s.internalError(w, "list audit", err)
		return
	}

	type entryBody struct {
		ID        int64          `json:"id"`
		At        string         `json:"at"`
		ActorSub  string         `json:"actor_sub"`
		ActorName string         `json:"actor_name,omitempty"`
		Action    string         `json:"action"`
		Target    string         `json:"target"`
		Details   map[string]any `json:"details"`
	}
	out := make([]entryBody, 0, len(entries))
	for _, e := range entries {
		out = append(out, entryBody{
			ID: e.ID, At: e.At.UTC().Format(time.RFC3339), ActorSub: e.ActorSub, ActorName: e.ActorName,
			Action: e.Action, Target: e.Target, Details: e.Details,
		})
	}
	var next *int64
	if len(entries) == q.Limit {
		last := entries[len(entries)-1].ID
		next = &last
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": out, "next_before": next})
}
