package api

import (
	"net/http"

	"github.com/RdestIO/RdestStream-Server/internal/usage"
)

// --- GET /api/v1/admin/app-stats (requireAdmin) ---

// handleAdminAppStats answers the app usage statistics of the last days
// calendar days in STATS_TZ, today included: ?days=7, 30 or 90, 30 when
// absent or empty. Registered only with statistics on (cfg.StatsLocation).
func (s *server) handleAdminAppStats(w http.ResponseWriter, r *http.Request) {
	var days int
	switch r.URL.Query().Get("days") {
	case "", "30":
		days = 30
	case "7":
		days = 7
	case "90":
		days = 90
	default:
		writeError(w, http.StatusBadRequest, "invalid_request", "days must be 7, 30 or 90")
		return
	}
	now := s.usageNow()
	firstDay, from := usage.PeriodStart(now, s.usageLoc, days)
	ctx := r.Context()

	activity, err := s.st.ListAppActivity(ctx, firstDay)
	if err != nil {
		s.internalError(w, "app stats: list activity", err)
		return
	}
	sessions, err := s.st.ListSessionsSince(ctx, from)
	if err != nil {
		s.internalError(w, "app stats: list sessions", err)
		return
	}
	downloads, err := s.st.ListAppDownloads(ctx, firstDay)
	if err != nil {
		s.internalError(w, "app stats: list downloads", err)
		return
	}
	first, err := s.st.UsageFirstData(ctx)
	if err != nil {
		s.internalError(w, "app stats: first rows", err)
		return
	}
	writeJSON(w, http.StatusOK, usage.Aggregate(usage.StatsInput{
		Now: now, Loc: s.usageLoc, Days: days,
		Activity: activity, Sessions: sessions, Downloads: downloads, First: first,
	}))
}
