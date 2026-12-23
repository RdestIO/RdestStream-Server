// Package api implements the HTTP API described in docs/api.md.
package api

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/config"
	"github.com/RdestIO/RdestStream-Server/internal/store"
	"github.com/RdestIO/RdestStream-Server/internal/usage"
	"github.com/RdestIO/RdestStream-Server/internal/zitadel"
	"github.com/RdestIO/RdestStream-Server/web"
)

// Store is the persistence interface the handlers depend on. *store.Store
// implements it; tests use a fake.
type Store interface {
	Ping(ctx context.Context) error

	CreateStream(ctx context.Context, name, path, publishUser, publishPass, kind string) (store.Stream, error)
	// maxStreams > 0 caps the team's streams (store.ErrLimit).
	CreateTeamStream(ctx context.Context, name, path, publishUser, publishPass, kind, teamID string, maxStreams int) (store.Stream, error)
	ListStreams(ctx context.Context) ([]store.StreamWithDevice, error)
	DeleteStream(ctx context.Context, id string) (bool, error)
	GetStreamByPath(ctx context.Context, path string) (store.Stream, bool, error)

	CreatePin(ctx context.Context, streamID, pin string, expiresAt time.Time) (bool, error)
	RedeemPin(ctx context.Context, pin, tokenHash, deviceName string) (store.Stream, error)

	TouchDeviceByTokenHash(ctx context.Context, tokenHash string) (store.Stream, bool, error)
	TouchDeviceAuth(ctx context.Context, tokenHash string) (store.DeviceAuth, bool, error)
	TouchDeviceState(ctx context.Context, tokenHash string) (store.DeviceState, bool, error)
	SetDeviceStopRequested(ctx context.Context, streamID string) (bool, error)
	DeleteDevice(ctx context.Context, id string) (bool, error)
	UnpairDevice(ctx context.Context, deviceID, newPublishPass string) (string, bool, error)

	// Stop reason shown to viewers of an offline stream.
	GetStopStates(ctx context.Context, paths []string) (map[string]store.StopState, error)
	MarkPublished(ctx context.Context, path string) error
	RecordDeviceStop(ctx context.Context, tokenHash, reason string, stoppedAt time.Time) (store.DeviceRef, bool, error)
	SetStopReason(ctx context.Context, streamID, reason string) error
	ClearStopReasonIf(ctx context.Context, streamID, reason string) error

	GetStreamByID(ctx context.Context, id string) (store.Stream, bool, error)
	// Lead unpair: UnpairDevice by stream, only while it is in teamID.
	UnpairStreamDevice(ctx context.Context, streamID, teamID, newPublishPass string) (path, deviceID string, found bool, err error)

	// Stage 3: teams.
	CreateTeam(ctx context.Context, name string) (store.Team, error)
	ListTeams(ctx context.Context) ([]store.TeamWithCounts, error)
	GetTeam(ctx context.Context, id string) (store.Team, bool, error)
	SetTeamColor(ctx context.Context, id, color string) (store.Team, bool, error)
	DeleteTeam(ctx context.Context, id string) (bool, error)
	AddTeamMember(ctx context.Context, teamID, userSub, role, addedBy string) error
	RemoveTeamMember(ctx context.Context, teamID, userSub string) error
	ListTeamStreams(ctx context.Context, teamID string) ([]store.Stream, error)
	ListTeamsForUser(ctx context.Context, userSub string) ([]store.TeamMembership, error)
	ListTeamMembersDetailed(ctx context.Context, teamID string) ([]store.TeamMemberDetail, error)
	RenameTeam(ctx context.Context, id, name string) (store.Team, bool, error)
	IsTeamMember(ctx context.Context, teamID, userSub string) (bool, error)
	SetStreamTeam(ctx context.Context, streamID string, teamID *string) (store.Stream, *store.TeamRef, bool, error)
	ListStreamsForUser(ctx context.Context, userSub string) ([]store.StreamWithDevice, error)

	// Phase 4: team leads.
	GetTeamMemberRole(ctx context.Context, teamID, sub string) (string, bool, error)
	SetTeamMemberRole(ctx context.Context, teamID, sub, role string) (bool, error)
	IsLeadOfAnyTeam(ctx context.Context, sub string) (bool, error)

	// User management: local users cache (mirror of the Zitadel directory).
	UpsertUsers(ctx context.Context, users []store.User, updateAdmin bool) error
	// Spares rows created at or after createdBefore (newAccountGrace).
	MarkUsersDeletedExcept(ctx context.Context, presentSubs []string, createdBefore, listedAt time.Time, spacing time.Duration) (int64, error)
	LatestFirstMiss(ctx context.Context) (time.Time, error)
	SearchUsers(ctx context.Context, q store.UserQuery) ([]store.UserWithTeams, int, error)
	GetUser(ctx context.Context, sub string) (store.User, bool, error)

	// Stage 5: per-stream recording.
	SetStreamRecordEnabled(ctx context.Context, streamID string, enabled bool) (store.Stream, *store.TeamRef, bool, error)
	// maxPerTeam > 0 caps the recording streams of the stream's team (store.ErrLimit).
	SetStreamRecordEnabledCapped(ctx context.Context, streamID string, enabled bool, maxPerTeam int) (store.Stream, *store.TeamRef, bool, error)
	SetStreamComment(ctx context.Context, streamID, comment string) (store.Stream, *store.TeamRef, bool, error)
	ListRecordingPaths(ctx context.Context) ([]string, error)
	// Logged record_enabled changes: a switch-off separates recordings.
	ListRecordChanges(ctx context.Context, streamID string, since time.Time) ([]store.RecordChange, error)
	PruneRecordChanges(ctx context.Context, before time.Time) error

	// Restream: per-stream read key for live playback
	// outside the panel; '' = disabled. Kept out of store.Stream on purpose.
	GetRestreamKey(ctx context.Context, streamID string) (store.Stream, string, bool, error)
	GetRestreamKeyByPath(ctx context.Context, path string) (string, bool, error)
	SetRestreamKey(ctx context.Context, streamID, key string) (store.Stream, bool, error)

	// Nameable recordings: admin-set labels, one row per start of every file
	// of every piece of a recording; viewers see them in the recordings list.
	SetRecordingLabels(ctx context.Context, streamID string, starts []time.Time, name string) error
	DeleteRecordingLabels(ctx context.Context, streamID string, starts []time.Time) error
	ListRecordingLabels(ctx context.Context, streamID string) ([]store.RecordingLabel, error)
	PruneRecordingLabels(ctx context.Context, before time.Time) error
	// RETENTION_DAYS: audit entries, ended sessions and daily statistics.
	PruneRetention(ctx context.Context, before time.Time, beforeDay string) (store.RetentionCounts, error)

	// Recordings uploaded by the Android app, owned by the stream.
	CreateUpload(ctx context.Context, in store.NewUpload, maxUnfinished int) (store.Upload, bool, []store.UploadRef, error)
	GetUpload(ctx context.Context, streamID, id string) (store.Upload, bool, error)
	DeleteUpload(ctx context.Context, streamID, id string) (bool, error)
	SetUploadReceived(ctx context.Context, id string, received int64) (bool, error)
	CompleteUpload(ctx context.Context, id, sha256 string, durationMs int64) (bool, error)
	ListStreamUploads(ctx context.Context, streamID string) ([]store.Upload, error)
	SetUploadName(ctx context.Context, streamID, id, name string) (bool, error)
	DeleteExpiredUploads(ctx context.Context, completedBefore, idleBefore time.Time) ([]store.UploadRef, error)
	ExistingUploadIDs(ctx context.Context, ids []string) (map[string]bool, error)
	UploadsTotalBytes(ctx context.Context) (int64, error)

	// Stage 4: saved grid views (private per owner_sub).
	CreateView(ctx context.Context, ownerSub, name string, streamIDs []string) (store.View, error)
	ListViews(ctx context.Context, ownerSub string) ([]store.ViewSummary, error)
	GetView(ctx context.Context, id, ownerSub string) (store.View, bool, error)
	ListViewStreams(ctx context.Context, viewID string) ([]store.ViewStream, error)
	UpdateView(ctx context.Context, id, ownerSub string, name *string, streamIDs []string) (bool, error)
	DeleteView(ctx context.Context, id, ownerSub string) (bool, error)

	// View sharing: a view can be shared read-only with whole teams.
	SetViewTeams(ctx context.Context, viewID, ownerSub string, teamIDs []string, sharedBy string) (bool, error)
	ListViewTeams(ctx context.Context, viewID string) ([]store.TeamRef, error)
	GetViewShared(ctx context.Context, id, userSub string) (store.View, bool, error)
	ListSharedViews(ctx context.Context, userSub string) ([]store.SharedViewSummary, error)

	// Public view links: password-protected, anonymous read-only access to
	// one view via an unguessable slug.
	SetViewPublicLink(ctx context.Context, viewID, ownerSub, slug, passwordHash, createdBy string) (bool, error)
	DeleteViewPublicLink(ctx context.Context, viewID, ownerSub string) (bool, error)
	GetViewPublicLink(ctx context.Context, viewID string) (store.ViewPublicLink, bool, error)
	GetViewByPublicSlug(ctx context.Context, slug string) (store.View, store.ViewPublicLink, bool, error)

	// Phase 2: audit trail of admin mutations.
	AppendAudit(ctx context.Context, actorSub, action, target string, details map[string]any) error
	ListAudit(ctx context.Context, q store.AuditQuery) ([]store.AuditEntry, error)

	// Phase 3: account lifecycle (denylist + guards).
	SetUserBlocked(ctx context.Context, sub string, blocked bool) (bool, error)
	SetUserState(ctx context.Context, sub, state string) (bool, error)
	SetUserUnlocked(ctx context.Context, sub string) (bool, error)
	SetUserAdminFlag(ctx context.Context, sub string, isAdmin bool) (bool, error)
	ListBlockedSubs(ctx context.Context) ([]string, error)
	CountActiveAdmins(ctx context.Context) (int, error)
	RemoveUserMemberships(ctx context.Context, sub string) (int64, error)
	DeleteViewsByOwner(ctx context.Context, sub string) (int64, error)

	// Purge removes a deleted-user cache row and records the sub as revoked
	// for store.RevokedSubjectHold.
	PurgeUser(ctx context.Context, sub string) (store.User, bool, error)
	SubjectRevoked(ctx context.Context, sub string) (bool, error)

	// Org invites: admin-issued single-use links that register a new lead +
	// team (docs/api.md "Organization invites").
	CreateOrgInvite(ctx context.Context, token, note, createdBy string, expiresAt time.Time) (store.OrgInvite, error)
	ListOrgInvites(ctx context.Context, limit int) ([]store.OrgInvite, error)
	GetOrgInviteByToken(ctx context.Context, token string) (store.OrgInvite, error)
	RevokeOrgInvite(ctx context.Context, id string) (store.OrgInvite, error)
	RedeemOrgInvite(ctx context.Context, token, teamName, teamColor string,
		register func(ctx context.Context) (string, error)) (store.OrgInvite, store.Team, error)
	// Registration attempts per invite (inviteEmailTakenMax).
	ReserveInviteAttempt(ctx context.Context, id string, max int) (bool, error)
	ReleaseInviteAttempt(ctx context.Context, id string) error

	// App usage statistics: written only from the usage writer's goroutine;
	// UnpairedActivityInstalls is read once, while the server is built.
	UnpairedActivityInstalls(ctx context.Context, day time.Time) ([]string, error)
	UpsertAppActivity(ctx context.Context, a usage.Activity, at time.Time) error
	SetDeviceAppInfo(ctx context.Context, tokenHash string, info usage.AppInfo) error
	AddAppDownload(ctx context.Context, day time.Time, version string, versionCode int, client string) error

	// Stream sessions: called only from the session recorder's goroutine.
	LookupSessionStream(ctx context.Context, path string) (usage.SessionStream, bool, error)
	SaveSession(ctx context.Context, s usage.Session) error
	PrepareOpenSessions(ctx context.Context, staleBefore time.Time) ([]usage.Session, error)
	LateStopReport(ctx context.Context, path, reason string, stoppedAt time.Time) (bool, error)

	// Usage statistics reads: GET /admin/app-stats.
	ListAppActivity(ctx context.Context, fromDay time.Time) ([]usage.ActivityRow, error)
	ListAppDownloads(ctx context.Context, fromDay time.Time) ([]usage.DownloadRow, error)
	ListSessionsSince(ctx context.Context, from time.Time) ([]usage.Session, error)
	UsageFirstData(ctx context.Context) (usage.FirstData, error)
}

// UsersDirectory is the Zitadel directory client surface the server needs.
// Implemented by *zitadel.Client; nil = directory not configured. GET
// /admin/users keeps serving the local cache (degraded, never refreshed);
// only POST /admin/users/sync answers 503.
type UsersDirectory interface {
	ListUsers(ctx context.Context) (zitadel.Listing, error)
	ListAdminSubs(ctx context.Context) ([]string, error)

	// Phase 3: account lifecycle + role writes. nil UsersDirectory (Zitadel
	// PAT not configured) makes every handler that needs these answer 503
	// zitadel_write_unavailable.
	CreateHumanUser(ctx context.Context, email, displayName, password string, invite bool) (string, bool, error)
	DeactivateUser(ctx context.Context, sub string) error
	ReactivateUser(ctx context.Context, sub string) error
	UnlockUser(ctx context.Context, sub string) error
	DeleteUser(ctx context.Context, sub string) error
	GrantAdmin(ctx context.Context, sub string) error
	RevokeAdmin(ctx context.Context, sub string) error

	// Org invites: self-service account with the user's own password and an
	// unverified e-mail (Zitadel sends the code, asks for it at first login).
	RegisterHumanUser(ctx context.Context, email, displayName, password string) (string, error)
}

type server struct {
	cfg                 *config.Config
	st                  Store
	verifier            TokenVerifier  // nil when Zitadel is not configured
	users               UsersDirectory // nil when the Zitadel user directory is not configured
	log                 *slog.Logger
	rl                  *rateLimiter
	globalRL            *rateLimiter
	pubViewRL           *rateLimiter    // per-client-bucket throttle on POST /public/views/{slug}/session
	pubInviteRL         *rateLimiter    // per-client-bucket throttle on POST /public/invites/{token}/register
	leadInviteRL        *rateLimiter    // per-lead throttle on POST /teams/{id}/invites (LEAD_INVITES_PER_DAY per 24 h); nil = no limit
	pubViewGuard        *pinGuard       // failed-password guard on the same endpoint, per (slug, client bucket)
	pubViewSlugGuard    *pinGuard       // failed-password ceiling on the same endpoint, per slug across all clients
	pubRestreamStatusRL *rateLimiter    // per-client-bucket throttle on POST /public/restream/{path}/status (embed status poll, offline and live, 600/min)
	pubRestreamRL       *rateLimiter    // per-client-bucket throttle on POST /public/restream/{path}/playback (no per-path lockout, by design)
	pairFails           *failureCounter // failed PIN redemptions per client bucket (pairFailMax per pairFailWindow)
	proxies             *trustedProxies // TRUSTED_PROXIES; nil trusts no peer's X-Forwarded-For
	hookPub             *dbGate         // MediaMTX hook publish lookups at once (dbGateSizes)
	hookRead            *dbGate         // MediaMTX hook restream read lookups at once
	pairDB              *dbGate         // PIN redemptions at once
	restreamDB          *dbGate         // public restream routes' database calls at once
	restreamStatus      *restreamCache  // embed status answers per path for restreamStatusTTL
	rateLog             *logSampler     // one "rate limited" line per client bucket and minute
	health              healthCache     // last database ping answered to callers other than loopback
	mtx                 *mtxClient
	mtxAPIPass          string    // auth.MediaMTXAPIPassword: the server's credential at MediaMTX's HTTP servers
	live                *liveness // shared online state of every MediaMTX path
	playback            *playbackClient
	recLayouts          *recLayoutCache // built MP4 layouts of recordings (Range support)
	recFiles            *recFileCache   // header and parts of recording files, by path, size and mtime
	reconcile           *reconciler
	thumbs              *thumbCache
	bitrate             *bitrateTracker
	probes              *probeCache
	userSync            *userSyncer
	deny                *denylist
	apkHash             fileHashCache   // sha256 of the served APK, cached by path/size/modtime with a TTL
	apkVersion          apkVersionCache // version label and code of the served APK, cached the same way
	changelog           changelogCache  // parsed release notes, cached the same way
	uploadLimits        uploadLimits
	uploadFree          func(dir string) int64         // free bytes for app uploads (statfs; 0 on error)
	uploadLocks         *keyedMutex                    // per upload id: one writer at a time
	uploadCreateFile    func(path string) error        // creates the empty .part file of a new upload
	uploadPublishFile   func(part, final string) error // renames a verified .part file to .mp4

	// App usage statistics; all nil when cfg.StatsLocation is nil (test
	// configs), which turns collection off. usageNow is always set.
	usageNow    func() time.Time        // clock of the statistics: request days, download days, the app-stats period; swappable for tests
	usageLoc    *time.Location          // STATS_TZ: calendar days of the statistics
	usageWriter *asyncWriter            // the only path from requests to the statistics tables
	activity    *usage.ActivityThrottle // which daily activity writes reach the store
	activityCap *usage.ActivityCap      // installations a day recorded by requests without a device token
	deviceInfo  *deviceInfoCache        // app fields last queued per device token
	sessions    *sessionRecorder        // stream sessions from liveness samples and handler events
	statsCtx    context.Context         // the two workers' context; flushStatistics ends it (statsStop)
	statsStop   context.CancelFunc
	flushOnce   sync.Once

	// kickCtx bounds every kickStalePublisher run; stopKicks cancels it
	// (under kickMu, so no run starts after) and waits for the runs (kicks).
	kickMu   sync.Mutex
	kickCtx  context.Context
	kickStop context.CancelFunc
	kicks    sync.WaitGroup

	// Signs and checks the pv_session_<slug> cookies (key derived from
	// PLAYBACK_SECRET).
	pubViewSessions *auth.PublicViewVerifier

	docsIntegrationHTML []byte // docs/integration.md rendered once at construction
}

// StatsFlushBound bounds the statistics flush at shutdown (NewWithFlush).
const StatsFlushBound = 5 * time.Second

// New builds the chi router with all routes and middleware. verifier may be
// nil (Zitadel disabled): then only the static ADMIN_TOKEN authenticates.
// users may be nil: then GET /admin/users still serves the local cache
// (degraded), and only POST /admin/users/sync answers 503 zitadel_pat_missing.
func New(cfg *config.Config, st Store, verifier TokenVerifier, users UsersDirectory, logger *slog.Logger) http.Handler {
	h, _ := NewWithFlush(cfg, st, verifier, users, logger)
	return h
}

// StatsShutdown ends the usage statistics at shutdown (NewWithFlush). Without
// statistics both functions do nothing.
type StatsShutdown struct {
	// Begin marks the start of the shutdown, before the HTTP server stops:
	// from then on a statistic that fails to reach the store is counted in
	// Flush's line, not logged on its own.
	Begin func()
	// Flush writes what the statistics workers hold within ctx (main's ends
	// after StatsFlushBound), then stops them and logs the outcome
	// (flushStatistics). It also ends the background kicks of previous
	// publishers (stopKicks), with or without statistics.
	Flush func(ctx context.Context)
}

// NewWithFlush is New that also returns the statistics' shutdown, for main:
// Begin when the shutdown begins, Flush once the HTTP server has shut down.
func NewWithFlush(cfg *config.Config, st Store, verifier TokenVerifier, users UsersDirectory, logger *slog.Logger) (http.Handler, StatsShutdown) {
	s, h := newServer(cfg, st, verifier, users, logger)
	if cfg.UploadsDir != "" {
		go s.runUploadJanitor(context.Background())
	}
	if cfg.RetentionDays > 0 {
		go s.runRetentionJanitor(context.Background())
	}
	if s.sessions != nil {
		go s.sessions.run(s.statsCtx)
	}
	return h, StatsShutdown{Begin: s.beginStatsShutdown, Flush: func(ctx context.Context) {
		s.flushStatistics(ctx)
		s.stopKicks(ctx)
	}}
}

// beginStatsShutdown switches both statistics workers to counting, instead of
// logging, what fails to reach the store (their stopping flag).
func (s *server) beginStatsShutdown() {
	if s.usageWriter != nil {
		s.usageWriter.stopping.Store(true)
	}
	if s.sessions != nil {
		s.sessions.stopping.Store(true)
	}
}

// flushStatistics drains the statistics writer and the session recorder in
// parallel within ctx, counts what was queued to a worker after its drain
// ended, ends the workers' context, so a store call still running stops, and
// logs one line: the number of statistics that did not reach the store, or
// that all did. Only the first call does anything; without statistics
// nothing happens.
func (s *server) flushStatistics(ctx context.Context) {
	s.flushOnce.Do(func() {
		if s.usageWriter == nil && s.sessions == nil {
			return
		}
		var writes, sessions int
		var wg sync.WaitGroup
		if s.usageWriter != nil {
			wg.Go(func() { writes = s.usageWriter.drain(ctx) })
		}
		if s.sessions != nil {
			wg.Go(func() { sessions = s.sessions.drain(ctx) })
		}
		wg.Wait()
		dropped := writes + sessions
		if s.usageWriter != nil {
			dropped += s.usageWriter.dropQueued()
		}
		if s.sessions != nil {
			dropped += s.sessions.dropQueuedEvents()
		}
		s.statsStop()
		if dropped > 0 {
			s.log.Warn("statistics flush abandoned", "dropped", dropped)
		} else {
			s.log.Info("statistics flushed")
		}
	})
}

// newServer is New, also returning the server (tests inspect its state).
func newServer(cfg *config.Config, st Store, verifier TokenVerifier, users UsersDirectory, logger *slog.Logger) (*server, http.Handler) {
	s := &server{
		cfg:                 cfg,
		st:                  st,
		verifier:            verifier,
		users:               users,
		log:                 logger,
		rl:                  newRateLimiter(10, time.Minute),
		globalRL:            newRateLimiter(cfg.RateLimitPerMin, time.Minute),
		pubViewRL:           newRateLimiter(10, time.Minute),
		pubInviteRL:         newRateLimiter(5, time.Minute),
		leadInviteRL:        newLeadInviteLimiter(cfg.LeadInvitesPerDay),
		pubViewGuard:        newPinGuard(publicViewFailMax, publicViewFailTTL),
		pubViewSlugGuard:    newPinGuard(publicViewSlugFailMax, publicViewFailTTL),
		pubViewSessions:     auth.NewPublicViewVerifier(cfg.PlaybackSecret, time.Now()),
		pubRestreamRL:       newRateLimiter(60, time.Minute),
		pubRestreamStatusRL: newRateLimiter(600, time.Minute),
		pairFails:           newFailureCounter(pairFailMax, pairFailWindow),
		proxies:             trustedProxiesFromConfig(cfg.TrustedProxies, nil, logger),
		restreamStatus:      newRestreamCache(),
		rateLog:             newLogSampler(time.Minute),
		mtxAPIPass:          auth.MediaMTXAPIPassword(cfg.PlaybackSecret),
		mtx:                 newMTXClient(cfg.MediaMTXAPIURL, auth.MediaMTXAPIPassword(cfg.PlaybackSecret)),
		playback:            newPlaybackClient(cfg.MediaMTXPlaybackURL, auth.MediaMTXAPIPassword(cfg.PlaybackSecret)),
		recLayouts:          newRecLayoutCache(),
		recFiles:            newRecFileCache(),
		thumbs:              newThumbCache(cfg.ThumbnailMaxConcurrent),
		bitrate:             newBitrateTracker(),
		probes:              newProbeCache(),
		uploadLimits:        defaultUploadLimits(),
		uploadFree:          uploadFreeBytes,
		uploadLocks:         newKeyedMutex(),
		uploadCreateFile:    createUploadFile,
		uploadPublishFile:   os.Rename,
		usageNow:            time.Now,

		docsIntegrationHTML: mustRenderIntegrationDoc(),
	}
	s.kickCtx, s.kickStop = context.WithCancel(context.Background())
	s.thumbs.onFailure = func(path string, err error) {
		if errors.Is(err, errThumbBusy) {
			s.log.Warn("thumbnail capture skipped: every capture slot busy", "path", path, "max", cap(s.thumbs.slots))
			return
		}
		s.log.Warn("thumbnail capture failed", "path", path, "err", err)
	}
	gates := newDBGateSizes(poolMaxConns(st), runtime.NumCPU())
	s.hookPub = newDBGate(gates.hookPublish, dbGateWait)
	s.hookRead = newDBGate(gates.hookRead, dbGateWait)
	s.pairDB = newDBGate(gates.pair, dbGateWait)
	s.restreamDB = newDBGate(gates.restream, dbGateWait)
	if _, err := os.Stat(cfg.RecordingsDir); err != nil {
		logger.Warn("recordings dir missing; recording seeking disabled, media falls back to MediaMTX proxy",
			"dir", cfg.RecordingsDir, "err", err)
	}
	if cfg.UploadsDir != "" {
		if _, err := os.Stat(cfg.UploadsDir); err != nil {
			logger.Warn("uploads dir missing; app recording uploads answer 507", "dir", cfg.UploadsDir, "err", err)
		}
	}
	s.live = newLiveness(s.mtx)
	s.live.log = logger
	// Probes are tied to the publisher session liveness sees, and run only
	// for a path live in a fresh snapshot.
	s.probes.session = s.live.publisherSession
	if cfg.StatsLocation != nil {
		s.statsCtx, s.statsStop = context.WithCancel(context.Background())
		// The hooks are set before the loop starts; NewWithFlush starts the
		// recorder.
		s.sessions = newSessionRecorder(st, logger)
		s.live.onSample, s.live.onFailure = s.sessions.sample, s.sessions.failed
	}
	go s.live.run(context.Background())

	// Keep MediaMTX per-path recording configs in sync with the DB. MediaMTX
	// config-API changes are in-memory only, so the loop reconciles on
	// startup (with retries — compose start order varies), on every toggle
	// and periodically.
	s.reconcile = newReconciler(st, s.mtx, logger)
	// Below RECORDINGS_MIN_FREE_MB free on the recordings volume, recording
	// is off for every path (recordFloor).
	s.reconcile.floor = newRecordFloor(cfg.RecordingsDir, int64(cfg.RecordingsMinFreeMB)<<20, diskUsage, logger)
	go s.reconcile.watchFloor(context.Background())
	go s.reconcile.run(context.Background())

	// Keep the local users cache in step with the Zitadel directory.
	s.userSync = newUserSyncer(users, st, logger)
	go s.userSync.run(context.Background())

	// Denylist of blocked subs: loaded once at startup, refreshed
	// periodically (other writers/replicas) and synchronously after every
	// local blocked-flag write.
	s.deny = newDenylist(st, logger)
	if err := s.deny.Refresh(context.Background()); err != nil {
		logger.Warn("initial denylist load failed", "err", err)
	}
	go s.deny.run(context.Background())

	if cfg.StatsLocation != nil {
		s.usageLoc = cfg.StatsLocation
		s.usageWriter = newAsyncWriter(logger, usageQueueSize)
		s.activity = usage.NewActivityThrottle()
		s.activityCap = usage.NewActivityCap(usage.UnpairedActivityLimit)
		s.seedActivityCap()
		s.deviceInfo = newDeviceInfoCache()
		go s.usageWriter.run(s.statsCtx)
	}

	// Bound the in-memory limiter/guard maps for keys that go quiet.
	go func() {
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		for range t.C {
			s.rl.sweep()
			s.globalRL.sweep()
			s.pubViewRL.sweep()
			s.pubInviteRL.sweep()
			if s.leadInviteRL != nil {
				s.leadInviteRL.sweep()
			}
			s.pubViewGuard.sweep()
			s.pubViewSlugGuard.sweep()
			s.pubRestreamRL.sweep()
			s.pubRestreamStatusRL.sweep()
			s.pairFails.sweep()
			s.rateLog.sweep()
			s.thumbs.sweep(time.Now())
			if s.activity != nil {
				s.activity.Sweep(time.Now())
			}
			if s.deviceInfo != nil {
				s.deviceInfo.sweep(time.Now())
			}
		}
	}()

	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	r.Use(s.clientAddr)                                  // client address for every limiter and log line
	r.Use(limitRequestBody(1<<20, isUploadChunkRequest)) // 1 MiB of JSON; upload chunks have their own limit
	r.Use(s.globalRateLimit)                             // per-client-bucket anti-abuse throttle
	r.Use(s.requestLogger)

	r.Route("/api/v1", func(r chi.Router) {
		r.Get("/healthz", s.handleHealthz)
		r.Get("/config", s.handlePublicConfig)

		// Routes the Android app calls, recorded by appUsage.
		r.Group(func(r chi.Router) {
			r.Use(s.appUsage)
			r.Get("/app", s.handleAppInfo)
			r.Get("/app/download", s.handleAppDownload)
			r.Get("/app/changelog", s.handleAppChangelog)

			r.Post("/devices/pair", s.handlePair)
			r.Get("/devices/me/config", s.handleMeConfig)
			r.Get("/devices/me/state", s.handleMeState)
			r.Put("/devices/me/recording", s.handleMeRecording)
			r.Post("/devices/me/stopped", s.handleMeStopped)
			// Recording uploads from the app. Without an uploads dir (test configs
			// only) the routes do not exist: 404/405 means "no upload support".
			if cfg.UploadsDir != "" {
				r.Post("/devices/me/uploads", s.handleUploadCreate)
				r.Get("/devices/me/uploads/{id}", s.handleUploadGet)
				r.Delete("/devices/me/uploads/{id}", s.handleUploadDelete)
				r.Put("/devices/me/uploads/{id}/chunk", s.handleUploadChunk)
				r.Post("/devices/me/uploads/{id}/complete", s.handleUploadComplete)
			}
		})

		// Public view links: anonymous, password-gated read-only access to a
		// single saved view via an unguessable slug. No auth middleware — the
		// slug + password (session cookie) IS the credential.
		r.Post("/public/views/{slug}/session", s.handlePublicViewSession)
		r.Get("/public/views/{slug}", s.handlePublicViewDetail)
		r.Post("/public/views/{slug}/streams/{sid}/playback", s.handlePublicViewPlayback)
		// Restream: trades a stream's restream key (JSON body, never
		// the URL) for a short-lived live-only WHEP token; used by /embed/*.
		// Their database calls run within restreamDB (dbGateSizes).
		r.Post("/public/restream/{path}/playback", s.handlePublicRestreamPlayback)
		r.Post("/public/restream/{path}/status", s.handlePublicRestreamStatus)
		r.Get("/public/invites/{token}", s.handlePublicInviteDetail)
		r.Post("/public/invites/{token}/register", s.handlePublicInviteRegister)

		r.Post("/mediamtx/auth", s.handleMediaMTXAuth)

		// Token-authenticated (query param) — the HTML5 <video> element
		// cannot send an Authorization header. Access is enforced by the
		// HMAC playback token issued by POST /streams/{id}/playback.
		r.Get("/streams/{id}/recordings/media", s.handleRecordingMedia)
		if cfg.UploadsDir != "" {
			r.Get("/streams/{id}/uploads/{uid}/media", s.handleUploadMedia)
		}

		r.Group(func(r chi.Router) {
			r.Use(s.requireUser)
			r.Get("/me", s.handleMe)
			r.Get("/streams", s.handleViewerStreams)
			r.Post("/streams/{id}/playback", s.handlePlayback)
			r.Get("/streams/{id}/thumbnail", s.handleStreamThumbnail)
			r.Get("/streams/stats", s.handleStreamsStats)
			r.Get("/streams/{id}/stats", s.handleStreamStats)
			r.Get("/streams/{id}/recordings", s.handleListRecordings)

			r.Get("/views", s.handleListViews)
			r.Post("/views", s.handleCreateView)
			r.Get("/views/{id}", s.handleGetView)
			r.Put("/views/{id}", s.handleUpdateView)
			r.Delete("/views/{id}", s.handleDeleteView)
			r.Get("/views/{id}/shares", s.handleGetViewShares)
			r.Put("/views/{id}/shares", s.handleSetViewShares)
			r.Put("/views/{id}/public", s.handleSetViewPublic)
			r.Get("/views/{id}/public", s.handleGetViewPublic)
			r.Delete("/views/{id}/public", s.handleDeleteViewPublic)

			// Phase 4: team-lead self-service (lead-only per team; enforced
			// inside each handler via requireTeamLead, not by a route-level
			// role check — leadership is per-team, not global).
			r.Get("/teams/{id}", s.handleLeadTeamDetail)
			r.Put("/teams/{id}/members", s.handleLeadAddMember)
			r.Delete("/teams/{id}/members/{sub}", s.handleLeadRemoveMember)
			r.Post("/teams/{id}/invites", s.handleLeadInviteUser)
			r.Get("/users", s.handleLeadUsersSearch)

			// Phase 5: team leads create, launch, stop, delete and toggle
			// recording for streams of their own team (cross-team
			// reassignment stays admin-only).
			r.Post("/teams/{id}/streams", s.handleLeadCreateStream)
			r.Get("/teams/{id}/streams/{sid}/credentials", s.handleLeadStreamCredentials)
			r.Post("/teams/{id}/streams/{sid}/pins", s.handleLeadCreatePin)
			r.Get("/teams/{id}/streams/{sid}/restream", s.handleLeadGetRestream)
			r.Put("/teams/{id}/streams/{sid}/restream", s.handleLeadSetRestream)
			r.Post("/teams/{id}/streams/{sid}/restream/rotate", s.handleLeadRotateRestream)
			r.Post("/teams/{id}/streams/{sid}/stop", s.handleLeadStopStream)
			r.Patch("/teams/{id}/streams/{sid}", s.handleLeadPatchStream)
			r.Delete("/teams/{id}/streams/{sid}", s.handleLeadDeleteStream)
			r.Delete("/teams/{id}/streams/{sid}/device", s.handleLeadUnpairDevice)
		})

		r.Route("/admin", func(r chi.Router) {
			r.Use(s.requireAdmin)
			r.Post("/streams", s.handleCreateStream)
			r.Get("/streams", s.handleListStreams)
			r.Get("/streams/{id}/credentials", s.handleStreamCredentials)
			r.Delete("/streams/{id}", s.handleDeleteStream)
			r.Patch("/streams/{id}", s.handlePatchStream)
			r.Put("/streams/{id}/recordings/label", s.handleSetRecordingLabel)
			r.Delete("/streams/{id}/recordings", s.handleDeleteRecording)
			if cfg.UploadsDir != "" {
				r.Put("/streams/{id}/uploads/{uid}/label", s.handleSetUploadLabel)
				r.Delete("/streams/{id}/uploads/{uid}", s.handleDeleteUpload)
			}
			r.Post("/streams/{id}/pins", s.handleCreatePin)
			r.Get("/streams/{id}/restream", s.handleGetRestream)
			r.Put("/streams/{id}/restream", s.handleSetRestream)
			r.Post("/streams/{id}/restream/rotate", s.handleRotateRestream)
			r.Post("/streams/{id}/stop", s.handleStopStream)
			r.Delete("/devices/{id}", s.handleDeleteDevice)

			r.Get("/stats", s.handleAdminStats)
			if cfg.StatsLocation != nil {
				r.Get("/app-stats", s.handleAdminAppStats)
			}

			r.Get("/users", s.handleAdminUsers)
			r.Post("/users/sync", s.handleUsersSync)
			r.Post("/users", s.handleCreateUser)
			r.Post("/users/{sub}/deactivate", s.handleDeactivateUser)
			r.Post("/users/{sub}/reactivate", s.handleReactivateUser)
			r.Post("/users/{sub}/unlock", s.handleUnlockUser)
			r.Delete("/users/{sub}", s.handleDeleteUser)
			r.Post("/users/{sub}/purge", s.handlePurgeUser)
			r.Post("/users/{sub}/admin", s.handleGrantAdmin)
			r.Delete("/users/{sub}/admin", s.handleRevokeAdmin)
			r.Post("/teams", s.handleCreateTeam)
			r.Get("/teams", s.handleListTeams)
			r.Get("/teams/{id}", s.handleGetTeam)
			r.Patch("/teams/{id}", s.handlePatchTeam)
			r.Delete("/teams/{id}", s.handleDeleteTeam)
			r.Post("/invites", s.handleCreateInvite)
			r.Get("/invites", s.handleListInvites)
			r.Delete("/invites/{id}", s.handleRevokeInvite)
			r.Put("/teams/{id}/members", s.handleAddTeamMember)
			r.Delete("/teams/{id}/members/{sub}", s.handleRemoveTeamMember)
			r.Patch("/teams/{id}/members/{sub}", s.handlePatchTeamMemberRole)

			r.Get("/audit", s.handleListAudit)
		})
	})

	// Public integration guide (no auth), compiled into the binary. Must be
	// registered before the SPA wildcard below.
	r.Get("/docs/integration", s.handleDocsIntegration)
	r.Get("/docs/integration.md", s.handleDocsIntegrationMarkdown)

	// Everything outside /api/v1 serves the embedded web UI. Static routes
	// take priority over the wildcard in chi, so the API is unaffected; the
	// SPA handler falls back to index.html for client-side routes
	// (/auth/callback, /watch/:id).
	r.Handle("/*", web.Handler())

	return s, r
}

// limitRequestBody caps request bodies so a malicious client cannot make the
// server buffer unbounded input. API bodies are small JSON and live media
// (WHIP/WHEP SDP) never traverses the Go server; requests matched by skip
// (upload chunks, streamed to disk under chunk_max_bytes) are not capped here.
func limitRequestBody(max int64, skip func(*http.Request) bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !skip(r) {
				r.Body = http.MaxBytesReader(w, r.Body, max)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// isUploadChunkRequest matches exactly PUT
// /api/v1/devices/me/uploads/{id}/chunk with one non-empty {id} segment, so
// only requests that reach handleUploadChunk (and its own limit) skip the
// 1 MiB body cap.
func isUploadChunkRequest(r *http.Request) bool {
	if r.Method != http.MethodPut {
		return false
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/devices/me/uploads/")
	if !ok {
		return false
	}
	seg, ok := strings.CutSuffix(rest, "/chunk")
	return ok && seg != "" && !strings.Contains(seg, "/")
}

// globalRateLimit throttles requests per client IP across the whole surface
// (SPA + API) to blunt bots, scrapers and brute-force scanners. It skips the
// health check and the MediaMTX auth hook — both are high-frequency internal
// callers on the compose network that share a single (proxy) IP bucket — and
// the embed status poll, which has its own per-client-bucket limiter
// (pubRestreamStatusRL) sized for many embeds behind one IP.
func (s *server) globalRateLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.RateLimitPerMin <= 0 ||
			r.URL.Path == "/api/v1/healthz" ||
			r.URL.Path == "/api/v1/mediamtx/auth" ||
			isRestreamStatusRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		if !s.globalRL.allow(clientIP(r)) {
			s.logRateLimited(r, "global")
			w.Header().Set("Retry-After", "60")
			writeError(w, http.StatusTooManyRequests, "rate_limited", "too many requests, slow down")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// logRateLimited logs a refused request, at most once per limiter, client
// bucket and minute: this middleware runs before requestLogger, so a flood
// would otherwise leave no trace, and a line per request would let it fill
// the log.
func (s *server) logRateLimited(r *http.Request, limiter string) {
	addr := clientIP(r)
	if s.rateLog == nil || !s.rateLog.allow(limiter+"|"+ipKey(addr)) {
		return
	}
	s.log.Warn("rate limited", "limiter", limiter, "remote", addr, "method", r.Method, "path", redactPath(r.URL.Path))
}

// Requests from the internet that need no account and use the database
// run within per-kind concurrency gates (dbGate), sized against the pool's
// maximum P (store.DefaultMaxConns unless DB_URL sets pool_max_conns) and
// C = max(4, CPUs), the pool maximum pgxpool chose before these gates, which
// any one flood could take whole:
//   - hookRead, P/8: the hook's restream key lookups (user "restream" with
//     the stream's key, or "embed" with an embed token);
//   - restream, P/8: the database calls of the public restream routes
//     (embed playback and status poll), never their MediaMTX fetch;
//   - pair, 1: PIN redemptions; they serialize on an advisory lock in the
//     database, so a second slot would only hold an idle connection;
//   - hookPublish, max(P/4, C), but at most what the other gates and the
//     reserve leave: the MediaMTX hook's publish lookups, one per publish
//     attempt with a user and a password, on any protocol.
//
// The reserve, max(4, P/4), is left for authenticated work (panel, device
// token lookups, usage writes, the directory sync, the reconciler, session
// records, the publish stamp), shared with the ungated routes below. Each
// gate gets at least one slot; together they stay below P for every pool
// store.New accepts (from store.MinMaxConns) and leave the whole reserve
// from P = 8. With the default P: hookRead and restream have 2 slots up to
// 5 CPUs, CPUs/2 on 6-9 and 5 from 10 (always fewer than C); hookPublish
// has at least C slots up to 19 CPUs (19 above); the reserve is 5 up to 5
// CPUs, the CPU count on 6-9 and 10 from 10. A larger pool_max_conns raises
// hookRead and restream (C slots from P = 8C) and the reserve; hookPublish
// has at least C slots from P = 2C + 3 at the latest; pair stays 1. One
// public client address holds at most half of a gate's slots, at least one;
// private addresses, usually a proxy, share the whole gate (dbGate,
// gateKey). The hook refuses publish attempts without a user or a
// password, and reads that the token check refused unless their user is
// "restream" or "embed" with a password, before any lookup; its api,
// playback, metrics and pprof actions compare the server's own credential
// and use no database connection.
//
// A request waits at most dbGateWait for a slot and is then refused: the
// HTTP routes with 503 busy, the hook with 503, which MediaMTX turns into an
// authentication failure of that one connection attempt. HTTP requests
// never take a hook slot; a flood of media connection attempts with
// well-formed wrong credentials from many sources still competes with
// publishers for hookPublish. Not gated, and limited only per client bucket:
// the public view and invite routes, device token lookups and the app usage
// writes.
type dbGateSizes struct {
	hookPublish, hookRead, restream, pair int
	reserve                               int // connections left outside the gates (from P = 8)
}

const dbGateWait = 2 * time.Second

// newDBGateSizes sizes the gates for a pool of poolMax connections on a host
// with cpus CPUs.
func newDBGateSizes(poolMax int32, cpus int) dbGateSizes {
	p := int(poolMax)
	g := dbGateSizes{
		hookRead: max(1, p/8),
		restream: max(1, p/8),
		pair:     1,
		reserve:  max(4, p/4),
	}
	g.hookPublish = max(1, min(max(p/4, max(4, cpus)), p-g.hookRead-g.restream-g.pair-g.reserve))
	return g
}

// poolMaxConns is st's pool maximum (*store.Store), otherwise
// store.DefaultMaxConns.
func poolMaxConns(st Store) int32 {
	if p, ok := st.(interface{ MaxConns() int32 }); ok {
		return p.MaxConns()
	}
	return store.DefaultMaxConns()
}

// writeBusy answers 503 busy: no gate slot within dbGateWait.
func writeBusy(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "1")
	writeError(w, http.StatusServiceUnavailable, "busy", "server busy, try again")
}

// Timeouts of the API's http.Server (NewHTTPServer).
const (
	// serverReadHeaderTimeout bounds reading the request line and headers.
	serverReadHeaderTimeout = 10 * time.Second
	// serverReadTimeout bounds reading a whole request, body included (JSON
	// bodies are at most 1 MiB), so a client cannot hold a connection by
	// trickling a body. Upload chunks are not bound by it: stallReader moves
	// the read deadline before every read of a chunk body. net/http clears
	// the read deadline once a body has been read, so it does not end a
	// long response either.
	serverReadTimeout = 30 * time.Second
	// serverIdleTimeout closes keep-alive connections idle that long. Longer
	// than Caddy's 2-minute upstream keep-alive, so Caddy closes an idle
	// connection first and never sends a request on one the server is
	// closing.
	serverIdleTimeout = 3 * time.Minute
)

// NewHTTPServer is the API's http.Server. It has no WriteTimeout: a write
// deadline covers the whole response and would cut recording downloads
// (Range included), uploaded-recording media and the APK download, all of
// which can outlast any fixed bound on slow links.
func NewHTTPServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: serverReadHeaderTimeout,
		ReadTimeout:       serverReadTimeout,
		IdleTimeout:       serverIdleTimeout,
	}
}

// isRestreamStatusRequest matches exactly POST
// /api/v1/public/restream/{path}/status with one non-empty {path} segment,
// so only requests that reach handlePublicRestreamStatus (and its own
// limiter) skip the global bucket.
func isRestreamStatusRequest(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/public/restream/")
	if !ok {
		return false
	}
	seg, ok := strings.CutSuffix(rest, "/status")
	return ok && seg != "" && !strings.Contains(seg, "/")
}

func (s *server) requestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		start := time.Now()
		quiet := new(quietMode)
		next.ServeHTTP(ww, r.WithContext(context.WithValue(r.Context(), quietKey{}, quiet)))
		if *quiet == silent || *quiet == quietUnlessFailed && ww.Status() < http.StatusBadRequest {
			return
		}
		s.log.Info("http",
			"method", r.Method,
			"path", redactPath(r.URL.Path),
			"status", ww.Status(),
			"duration", time.Since(start).Round(time.Microsecond).String(),
			"remote", clientIP(r),
		)
	})
}

// quietKey carries requestLogger's *quietMode for the request.
type quietKey struct{}

// quietMode says which requests requestLogger leaves out of the access log.
type quietMode int

const (
	_                 quietMode = iota // logged (the default)
	quietUnlessFailed                  // quietRequest
	silent                             // silenceRequest
)

// quietRequest leaves r out of the access log unless it fails.
func quietRequest(r *http.Request) {
	if q, ok := r.Context().Value(quietKey{}).(*quietMode); ok && *q < quietUnlessFailed {
		*q = quietUnlessFailed
	}
}

// silenceRequest leaves r out of the access log whatever its status; for
// refusals whose own log line is sampled.
func silenceRequest(r *http.Request) {
	if q, ok := r.Context().Value(quietKey{}).(*quietMode); ok {
		*q = silent
	}
}

// redactPath shortens the live organization-invite token (a 24 h
// single-use bearer secret) in request paths before they reach the access
// log: /api/v1/public/invites/<token>[/...] and the SPA route
// /invite/<token>. The token segment keeps its first 6 characters plus "…"
// (enough to correlate log lines); segments of 6 characters or fewer are
// left as is. Every other path — including the admin
// /api/v1/admin/invites/<uuid>, whose ids are not secrets — is untouched.
func redactPath(p string) string {
	var prefix string
	switch {
	case strings.HasPrefix(p, "/api/v1/public/invites/"):
		prefix = "/api/v1/public/invites/"
	case strings.HasPrefix(p, "/invite/"):
		prefix = "/invite/"
	default:
		return p
	}
	rest := p[len(prefix):]
	tok, tail, hasTail := strings.Cut(rest, "/")
	if len(tok) <= 6 {
		return p
	}
	if hasTail {
		tail = "/" + tail
	}
	return prefix + tok[:6] + "…" + tail
}

// handleHealthz answers 200 when the database answers a ping. The compose
// healthcheck (loopback peer) pings on every call; every other caller,
// Caddy forwarding the internet included, shares one ping per
// healthCacheTTL, so a flood of health checks cannot hold pool connections.
func (s *server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	var err error
	if isLoopbackPeer(r) {
		err = s.st.Ping(r.Context())
	} else {
		err = s.health.ping(r.Context(), s.st.Ping)
	}
	if err != nil {
		s.log.Error("healthz: db ping failed", "err", err)
		writeError(w, http.StatusInternalServerError, "db_unavailable", "database is unreachable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// healthCacheTTL is how long a ping result answers callers other than
// loopback; healthPingTimeout bounds that shared ping.
const (
	healthCacheTTL    = 5 * time.Second
	healthPingTimeout = 2 * time.Second
)

// healthCache holds the last shared ping result.
type healthCache struct {
	mu  sync.Mutex
	at  time.Time
	err error
}

// ping returns the last result while it is younger than healthCacheTTL,
// otherwise pings once (concurrent callers wait for that ping).
func (h *healthCache) ping(ctx context.Context, ping func(context.Context) error) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.at.IsZero() && time.Since(h.at) < healthCacheTTL {
		return h.err
	}
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), healthPingTimeout)
	h.err = ping(pctx)
	cancel()
	h.at = time.Now()
	return h.err
}

// isLoopbackPeer reports whether the request's direct peer is loopback.
func isLoopbackPeer(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	a, err := netip.ParseAddr(host)
	return err == nil && a.Unmap().IsLoopback()
}
