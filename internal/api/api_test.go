package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/config"
	"github.com/RdestIO/RdestStream-Server/internal/store"
	"github.com/RdestIO/RdestStream-Server/internal/usage"
)

// fakeStore is a configurable in-memory implementation of the Store interface.
type fakeStore struct {
	// streamsMu guards streams and streamByPath in the mutators and in
	// ListRecordingPaths, which the reconciler goroutine calls; the other
	// readers run on the request goroutine, like the mutators.
	streamsMu    sync.RWMutex
	streamByPath map[string]store.Stream

	redeemStream  store.Stream
	redeemErr     error
	redeemedPins  []string
	redeemedNames []string // device_name passed to RedeemPin, in call order

	touchStream store.Stream
	touchFound  bool

	createdStream store.Stream
	streams       []store.StreamWithDevice
	streamSeq     int // CreateTeamStream id generator

	createPinFound bool
	deleteFound    bool
	unpairPath     string

	// Remote stop-stream command.
	stateStopAt        *time.Time                  // returned by TouchDeviceState
	stateFound         bool                        // found flag for TouchDeviceState
	stateRecordEnabled bool                        // record_enabled returned by TouchDeviceState
	stateRef           store.DeviceRef             // stream path and team returned by TouchDeviceState
	devicesByHash      map[string]store.DeviceAuth // token hash -> device, for TouchDeviceAuth
	stopHasDevice      bool                        // SetDeviceStopRequested return
	stopRequestedForID string                      // records the stream id passed to SetDeviceStopRequested

	// Stop reason.
	published     []string                   // paths passed to MarkPublished, in call order
	stopReports   []fakeStopReport           // RecordDeviceStop calls that reached the store
	stopFound     bool                       // found flag for RecordDeviceStop
	stopRef       store.DeviceRef            // stream path and team returned by RecordDeviceStop
	stopReasons   map[string]string          // stream id -> reason from SetStopReason
	stopStates    map[string]store.StopState // path -> state returned by GetStopStates
	stopStatesErr error                      // scripts a GetStopStates failure
	stopClears    []string                   // "id:reason" passed to ClearStopReasonIf, in call order
	// Context MarkPublished last ran under, and when it was called.
	publishedAt          time.Time
	publishedDeadline    time.Time
	publishedHasDeadline bool
	publishedCtxErr      error

	// Store and MediaMTX calls in order, for order checks; written through
	// recordCall because a fake MediaMTX handler appends from its own goroutine.
	calls   []string
	callsMu sync.Mutex

	// Stage 3: teams (functional in-memory model).
	teams   []store.Team
	members map[string][]store.TeamMemberDetail // team id -> members

	// User management: users cache (functional in-memory model). Guarded by
	// usersMu: unlike the real store (Postgres transactions), this map can be
	// touched concurrently by a foreground request and the background
	// userSyncer loop started in New().
	users    map[string]store.User
	usersMu  sync.Mutex
	purgeErr error // scripts a PurgeUser store-layer failure
	// firstMissErr scripts a LatestFirstMiss failure; guarded by usersMu.
	firstMissErr error
	// Mirrors of revoked_subjects, users.missed_passes, first_missed_at,
	// state_set_at, admin_set_at and locked_set_at; guarded by usersMu.
	revokedSubs map[string]time.Time
	missed      map[string]int
	firstMissed map[string]time.Time
	stateSetAt  map[string]time.Time
	adminSetAt  map[string]time.Time
	lockedSetAt map[string]time.Time

	// Stage 4: views (functional in-memory model).
	views       []store.View
	viewStreams map[string][]string // view id -> stream ids in position order
	viewSeq     int

	// View sharing: view id -> team ids it is shared with.
	viewTeams map[string][]string

	// Public view links: view id -> link.
	viewPublicLinks map[string]store.ViewPublicLink

	// Nameable recordings: stream id -> file start (unix nanos) -> name.
	recLabels map[string]map[int64]string

	// Logged record_enabled changes: stream id -> changes, oldest first
	// (SetStreamRecordEnabled appends on a real change), and the cutoff of
	// the last PruneRecordChanges.
	recordChanges             map[string][]store.RecordChange
	recordChangesPrunedBefore time.Time

	// Phase 2: audit trail. Protected by the existing pattern — audit is
	// written only by foreground handlers, never the background syncer, so
	// it needs no mutex.
	auditLog []store.AuditEntry

	// Org invites (functional in-memory model). redeemInviteErr scripts a
	// post-register store failure (the OrphanAccountError path).
	invites         []store.OrgInvite
	inviteSeq       int
	redeemInviteErr error

	// Restream: stream id -> read key ('' or absent = disabled).
	restreamKeys map[string]string
	// Paths passed to GetRestreamKeyByPath, in call order (lets tests prove
	// a request was rejected before reaching the store).
	restreamPathLookups []string

	// Recordings uploaded by the app (functional in-memory model, methods and
	// helpers in fakestore_uploads_test.go). Guarded by uploadsMu: concurrent
	// chunk requests touch it from several goroutines.
	uploadsMu          sync.Mutex
	uploads            map[string]*store.Upload // upload id -> row
	uploadSeq          int                      // upload id generator
	uploadsTotal       int64                    // UploadsTotalBytes result
	getUploadHook      func()                   // run by GetUpload first (e.g. the client leaves mid-request)
	completeUploadHook func() error             // run by CompleteUpload first; an error is returned as the store's

	// App usage statistics (methods in fakestore_usage_test.go). Guarded by
	// usageMu: the usage writer calls them from its own goroutine. Calls are
	// counted on entry, before usageBlock; rows only on success.
	usageMu         sync.Mutex
	activityRows    []usage.Activity         // UpsertAppActivity rows, in call order
	activityCalls   int                      // UpsertAppActivity calls
	deviceInfos     map[string]usage.AppInfo // token hash -> last SetDeviceAppInfo info
	deviceInfoCalls int                      // SetDeviceAppInfo calls
	downloads       []fakeDownload           // AddAppDownload rows, in call order
	downloadCalls   int                      // AddAppDownload calls
	usageErr        error                    // returned by every statistics method
	usageBlock      chan struct{}            // when set, statistics methods wait for it to close (or ctx)
	// The server-start read of the daily cap; same mutex, neither usageErr
	// nor usageBlock.
	unpairedInstalls []string    // UnpairedActivityInstalls result
	unpairedErr      error       // returned by UnpairedActivityInstalls
	unpairedDays     []time.Time // day of each UnpairedActivityInstalls call
	// Stream sessions, called by the session recorder; same mutex, error and
	// block as above.
	sessionRows        map[string]usage.Session       // SaveSession rows by ID
	sessionStreams     map[string]usage.SessionStream // LookupSessionStream answers by path
	lookupCalls        map[string]int                 // LookupSessionStream calls by path
	sessionCalls       int                            // calls of the four session methods
	sessionDeadlines   []time.Duration                // per session call, time left to its ctx deadline; 0 = none
	prepareCalls       int                            // PrepareOpenSessions calls
	openAtStart        []usage.Session                // PrepareOpenSessions result
	prepareStaleBefore time.Time                      // staleBefore of the last PrepareOpenSessions
	lateStops          []fakeLateStop                 // LateStopReport calls, in call order
	saveErr            error                          // returned by SaveSession
	sessionPanic       any                            // when set, the session methods panic with it
	// Statistics reads of GET /admin/app-stats; same mutex, neither usageErr
	// nor usageBlock.
	statsActivity      []usage.ActivityRow // ListAppActivity result
	statsDownloads     []usage.DownloadRow // ListAppDownloads result
	statsSessions      []usage.Session     // ListSessionsSince result
	statsFirst         usage.FirstData     // UsageFirstData result
	statsActivityErr   error               // returned by ListAppActivity
	statsDownloadsErr  error               // returned by ListAppDownloads
	statsSessionsErr   error               // returned by ListSessionsSince
	statsFirstErr      error               // returned by UsageFirstData
	statsReads         int                 // calls of the four reads
	statsActivityFrom  time.Time           // fromDay of the last ListAppActivity
	statsDownloadsFrom time.Time           // fromDay of the last ListAppDownloads
	statsSessionsFrom  time.Time           // from of the last ListSessionsSince
}

func (f *fakeStore) Ping(context.Context) error { return nil }

func (f *fakeStore) CreateStream(_ context.Context, name, path, user, pass, kind string) (store.Stream, error) {
	f.createdStream = store.Stream{ID: "11111111-1111-1111-1111-111111111111", Name: name, Path: path, PublishUser: user, PublishPass: pass, Kind: kind}
	return f.createdStream, nil
}

// CreateTeamStream mirrors CreateStream but assigns the team directly and —
// unlike CreateStream — registers the new stream in streamByPath and streams
// so a follow-up lookup (GetStreamByID, ListTeamStreams, ListStreams...)
// finds it, mirroring an INSERT ... RETURNING against a real team_id FK.
func (f *fakeStore) CreateTeamStream(ctx context.Context, name, path, user, pass, kind, teamID string, maxStreams int) (store.Stream, error) {
	f.streamsMu.Lock()
	defer f.streamsMu.Unlock()
	if _, found, _ := f.GetTeam(ctx, teamID); !found {
		return store.Stream{}, store.ErrTeamNotFound
	}
	if maxStreams > 0 {
		n := 0
		for _, s := range f.streams {
			if s.TeamID != nil && *s.TeamID == teamID {
				n++
			}
		}
		if n >= maxStreams {
			return store.Stream{}, store.ErrLimit
		}
	}
	if _, exists := f.streamByPath[path]; exists {
		return store.Stream{}, store.ErrConflict
	}
	f.streamSeq++
	tid := teamID
	st := store.Stream{
		ID:   fmt.Sprintf("dddddddd-0000-0000-0000-%012d", f.streamSeq),
		Name: name, Path: path, PublishUser: user, PublishPass: pass, Kind: kind,
		TeamID: &tid, CreatedAt: time.Now(),
	}
	f.createdStream = st
	if f.streamByPath == nil {
		f.streamByPath = map[string]store.Stream{}
	}
	f.streamByPath[path] = st
	team, _, _ := f.GetTeam(ctx, teamID)
	f.streams = append(f.streams, store.StreamWithDevice{
		Stream: st,
		Team:   &store.TeamRef{ID: team.ID, Name: team.Name, Color: team.Color},
	})
	return st, nil
}

func (f *fakeStore) ListStreams(context.Context) ([]store.StreamWithDevice, error) {
	return f.streams, nil
}
func (f *fakeStore) DeleteStream(context.Context, string) (bool, error) { return f.deleteFound, nil }
func (f *fakeStore) GetStreamByPath(_ context.Context, path string) (store.Stream, bool, error) {
	st, ok := f.streamByPath[path]
	return st, ok, nil
}
func (f *fakeStore) CreatePin(context.Context, string, string, time.Time) (bool, error) {
	return f.createPinFound, nil
}
func (f *fakeStore) RedeemPin(_ context.Context, pin, _, deviceName string) (store.Stream, error) {
	f.redeemedPins = append(f.redeemedPins, pin)
	f.redeemedNames = append(f.redeemedNames, deviceName)
	if f.redeemErr != nil {
		return store.Stream{}, f.redeemErr
	}
	return f.redeemStream, nil
}
func (f *fakeStore) TouchDeviceByTokenHash(context.Context, string) (store.Stream, bool, error) {
	return f.touchStream, f.touchFound, nil
}
func (f *fakeStore) TouchDeviceAuth(_ context.Context, tokenHash string) (store.DeviceAuth, bool, error) {
	dev, ok := f.devicesByHash[tokenHash]
	if !ok {
		return store.DeviceAuth{}, false, nil
	}
	// Re-read the stream by path so record_enabled is current.
	if st, ok := f.streamByPath[dev.Stream.Path]; ok {
		dev.Stream = st
	}
	return dev, true, nil
}
func (f *fakeStore) TouchDeviceState(context.Context, string) (store.DeviceState, bool, error) {
	return store.DeviceState{DeviceRef: f.stateRef, StopRequestedAt: f.stateStopAt, RecordEnabled: f.stateRecordEnabled}, f.stateFound, nil
}
func (f *fakeStore) SetDeviceStopRequested(_ context.Context, streamID string) (bool, error) {
	f.stopRequestedForID = streamID
	return f.stopHasDevice, nil
}
func (f *fakeStore) DeleteDevice(context.Context, string) (bool, error) { return f.deleteFound, nil }

func (f *fakeStore) UnpairDevice(_ context.Context, _, _ string) (string, bool, error) {
	f.recordCall("UnpairDevice")
	return f.unpairPath, f.deleteFound, nil
}

// fakeStopReport is one RecordDeviceStop call.
type fakeStopReport struct {
	tokenHash, reason string
	stoppedAt         time.Time
}

func (f *fakeStore) recordCall(name string) {
	f.callsMu.Lock()
	defer f.callsMu.Unlock()
	f.calls = append(f.calls, name)
}

func (f *fakeStore) callLog() []string {
	f.callsMu.Lock()
	defer f.callsMu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeStore) GetStopStates(_ context.Context, paths []string) (map[string]store.StopState, error) {
	if f.stopStatesErr != nil {
		return nil, f.stopStatesErr
	}
	out := map[string]store.StopState{}
	for _, p := range paths {
		if ss, ok := f.stopStates[p]; ok {
			out[p] = ss
		}
	}
	return out, nil
}

func (f *fakeStore) MarkPublished(ctx context.Context, path string) error {
	f.published = append(f.published, path)
	f.publishedAt = time.Now()
	f.publishedDeadline, f.publishedHasDeadline = ctx.Deadline()
	f.publishedCtxErr = ctx.Err()
	return nil
}

func (f *fakeStore) RecordDeviceStop(_ context.Context, tokenHash, reason string, stoppedAt time.Time) (store.DeviceRef, bool, error) {
	if !f.stopFound {
		return store.DeviceRef{}, false, nil
	}
	f.stopReports = append(f.stopReports, fakeStopReport{tokenHash: tokenHash, reason: reason, stoppedAt: stoppedAt})
	return f.stopRef, true, nil
}

func (f *fakeStore) SetStopReason(_ context.Context, streamID, reason string) error {
	if f.stopReasons == nil {
		f.stopReasons = map[string]string{}
	}
	f.stopReasons[streamID] = reason
	return nil
}

// ClearStopReasonIf models the store's conditional clear on stopReasons.
func (f *fakeStore) ClearStopReasonIf(_ context.Context, streamID, reason string) error {
	f.stopClears = append(f.stopClears, streamID+":"+reason)
	if f.stopReasons[streamID] == reason {
		delete(f.stopReasons, streamID)
	}
	return nil
}

func (f *fakeStore) GetStreamByID(_ context.Context, id string) (store.Stream, bool, error) {
	for _, st := range f.streamByPath {
		if st.ID == id {
			return st, true, nil
		}
	}
	return store.Stream{}, false, nil
}

// --- Stage 3: teams ---

func (f *fakeStore) SetTeamColor(_ context.Context, id, color string) (store.Team, bool, error) {
	for i, t := range f.teams {
		if t.ID == id {
			f.teams[i].Color = color
			return f.teams[i], true, nil
		}
	}
	return store.Team{}, false, nil
}

func (f *fakeStore) CreateTeam(_ context.Context, name string) (store.Team, error) {
	for _, t := range f.teams {
		if t.Name == name {
			return store.Team{}, store.ErrConflict
		}
	}
	t := store.Team{
		ID:        fmt.Sprintf("aaaaaaaa-0000-0000-0000-%012d", len(f.teams)+1),
		Name:      name,
		CreatedAt: time.Now(),
	}
	f.teams = append(f.teams, t)
	return t, nil
}

func (f *fakeStore) ListTeams(_ context.Context) ([]store.TeamWithCounts, error) {
	out := make([]store.TeamWithCounts, 0, len(f.teams))
	for _, t := range f.teams {
		tc := store.TeamWithCounts{Team: t, MemberCount: len(f.members[t.ID])}
		for _, sw := range f.streams {
			if sw.TeamID != nil && *sw.TeamID == t.ID {
				tc.StreamCount++
			}
		}
		out = append(out, tc)
	}
	return out, nil
}

func (f *fakeStore) GetTeam(_ context.Context, id string) (store.Team, bool, error) {
	for _, t := range f.teams {
		if t.ID == id {
			return t, true, nil
		}
	}
	return store.Team{}, false, nil
}

func (f *fakeStore) DeleteTeam(ctx context.Context, id string) (bool, error) {
	f.streamsMu.Lock()
	defer f.streamsMu.Unlock()
	for i, t := range f.teams {
		if t.ID == id {
			f.teams = append(f.teams[:i], f.teams[i+1:]...)
			delete(f.members, id)
			for j := range f.streams {
				if f.streams[j].TeamID != nil && *f.streams[j].TeamID == id {
					f.streams[j].TeamID = nil
					f.streams[j].Team = nil
				}
			}
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeStore) AddTeamMember(ctx context.Context, teamID, userSub, role, addedBy string) error {
	if _, found, _ := f.GetTeam(ctx, teamID); !found {
		return store.ErrTeamNotFound
	}
	for _, m := range f.members[teamID] {
		if m.UserSub == userSub {
			return nil // idempotent, keeps original role
		}
	}
	if f.members == nil {
		f.members = map[string][]store.TeamMemberDetail{}
	}
	d := store.TeamMemberDetail{UserSub: userSub, Role: role, AddedBy: addedBy, AddedAt: time.Now()}
	f.usersMu.Lock()
	if u, ok := f.users[userSub]; ok {
		d.DisplayName, d.Email, d.State = u.DisplayName, u.Email, u.State
	}
	f.usersMu.Unlock()
	f.members[teamID] = append(f.members[teamID], d)
	return nil
}

func (f *fakeStore) RemoveTeamMember(_ context.Context, teamID, userSub string) error {
	ms := f.members[teamID]
	for i, m := range ms {
		if m.UserSub == userSub {
			f.members[teamID] = append(ms[:i], ms[i+1:]...)
			return nil
		}
	}
	return nil
}

func (f *fakeStore) ListTeamMembersDetailed(_ context.Context, teamID string) ([]store.TeamMemberDetail, error) {
	out := append([]store.TeamMemberDetail{}, f.members[teamID]...)
	return out, nil
}

func (f *fakeStore) RenameTeam(_ context.Context, id, name string) (store.Team, bool, error) {
	for _, t := range f.teams {
		if t.Name == name && t.ID != id {
			return store.Team{}, false, store.ErrConflict
		}
	}
	for i, t := range f.teams {
		if t.ID == id {
			f.teams[i].Name = name
			return f.teams[i], true, nil
		}
	}
	return store.Team{}, false, nil
}

func (f *fakeStore) ListTeamStreams(_ context.Context, teamID string) ([]store.Stream, error) {
	out := []store.Stream{}
	for _, sw := range f.streams {
		if sw.TeamID != nil && *sw.TeamID == teamID {
			out = append(out, sw.Stream)
		}
	}
	return out, nil
}

func (f *fakeStore) ListTeamsForUser(_ context.Context, userSub string) ([]store.TeamMembership, error) {
	out := []store.TeamMembership{}
	for _, t := range f.teams {
		for _, m := range f.members[t.ID] {
			if m.UserSub == userSub {
				out = append(out, store.TeamMembership{Team: t, Role: m.Role})
				break
			}
		}
	}
	return out, nil
}

func (f *fakeStore) IsTeamMember(_ context.Context, teamID, userSub string) (bool, error) {
	for _, m := range f.members[teamID] {
		if m.UserSub == userSub {
			return true, nil
		}
	}
	return false, nil
}

// --- Phase 4: team leads ---

func (f *fakeStore) GetTeamMemberRole(_ context.Context, teamID, sub string) (string, bool, error) {
	for _, m := range f.members[teamID] {
		if m.UserSub == sub {
			return m.Role, true, nil
		}
	}
	return "", false, nil
}

func (f *fakeStore) SetTeamMemberRole(_ context.Context, teamID, sub, role string) (bool, error) {
	ms := f.members[teamID]
	for i, m := range ms {
		if m.UserSub == sub {
			ms[i].Role = role
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeStore) IsLeadOfAnyTeam(_ context.Context, sub string) (bool, error) {
	for _, ms := range f.members {
		for _, m := range ms {
			if m.UserSub == sub && m.Role == "lead" {
				return true, nil
			}
		}
	}
	return false, nil
}

func (f *fakeStore) SetStreamTeam(ctx context.Context, streamID string, teamID *string) (store.Stream, *store.TeamRef, bool, error) {
	f.streamsMu.Lock()
	defer f.streamsMu.Unlock()
	var team *store.Team
	if teamID != nil {
		t, found, _ := f.GetTeam(ctx, *teamID)
		if !found {
			return store.Stream{}, nil, false, store.ErrTeamNotFound
		}
		team = &t
	}
	apply := func(st *store.Stream) (store.Stream, *store.TeamRef) {
		st.TeamID = teamID
		if team != nil {
			return *st, &store.TeamRef{ID: team.ID, Name: team.Name}
		}
		return *st, nil
	}
	for i := range f.streams {
		if f.streams[i].ID == streamID {
			st, ref := apply(&f.streams[i].Stream)
			if ref != nil {
				f.streams[i].Team = ref
			} else {
				f.streams[i].Team = nil
			}
			// Keep the by-path index (used by GetStreamByID) in sync.
			if _, ok := f.streamByPath[st.Path]; ok {
				f.streamByPath[st.Path] = st
			}
			return st, ref, true, nil
		}
	}
	for path, st := range f.streamByPath {
		if st.ID == streamID {
			updated, ref := apply(&st)
			f.streamByPath[path] = st
			return updated, ref, true, nil
		}
	}
	return store.Stream{}, nil, false, nil
}

func (f *fakeStore) ListStreamsForUser(ctx context.Context, userSub string) ([]store.StreamWithDevice, error) {
	out := []store.StreamWithDevice{}
	for _, sw := range f.streams {
		if sw.TeamID == nil {
			continue
		}
		if ok, _ := f.IsTeamMember(ctx, *sw.TeamID, userSub); ok {
			out = append(out, sw)
		}
	}
	return out, nil
}

// --- users cache ---

func (f *fakeStore) ensureUsers() {
	if f.users == nil {
		f.users = map[string]store.User{}
	}
	if f.revokedSubs == nil {
		f.revokedSubs = map[string]time.Time{}
		f.missed = map[string]int{}
		f.firstMissed = map[string]time.Time{}
		f.stateSetAt = map[string]time.Time{}
		f.adminSetAt = map[string]time.Time{}
		f.lockedSetAt = map[string]time.Time{}
	}
}

// UpsertUsers mirrors store.Store.UpsertUsers: revoked subs are skipped, and
// state / is_admin written by the panel within store.PanelWriteHold stay.
func (f *fakeStore) UpsertUsers(_ context.Context, users []store.User, updateAdmin bool) error {
	f.usersMu.Lock()
	defer f.usersMu.Unlock()
	f.ensureUsers()
	now := time.Now()
	held := func(at map[string]time.Time, sub string) bool {
		t, ok := at[sub]
		return ok && now.Sub(t) < store.PanelWriteHold
	}
	for _, u := range users {
		if t, ok := f.revokedSubs[u.Sub]; ok && now.Sub(t) < store.RevokedSubjectHold {
			continue
		}
		prev, ok := f.users[u.Sub]
		if ok {
			u.Blocked = prev.Blocked
			u.InvitedBy = prev.InvitedBy // never touched by a re-upsert, mirrors the real store
			adminHeld := held(f.adminSetAt, u.Sub)
			if !updateAdmin || adminHeld {
				u.IsAdmin = prev.IsAdmin
			}
			if held(f.stateSetAt, u.Sub) {
				u.State = prev.State
			}
			if t, ok := f.lockedSetAt[u.Sub]; ok && now.Sub(t) < store.LockedWriteHold {
				u.Locked = prev.Locked
			}
			u.AdminKnown = prev.AdminKnown || (updateAdmin && !adminHeld)
			u.CreatedAt = prev.CreatedAt
		} else {
			u.AdminKnown = updateAdmin
			u.CreatedAt = now
		}
		u.SyncedAt = &now
		f.users[u.Sub] = u
		delete(f.missed, u.Sub)
		delete(f.firstMissed, u.Sub)
	}
	return nil
}

// MarkUsersDeletedExcept mirrors store.Store.MarkUsersDeletedExcept: a row
// is marked deleted at its second consecutive missed listing, counted only
// from spacing after the first.
func (f *fakeStore) MarkUsersDeletedExcept(_ context.Context, present []string, createdBefore, listedAt time.Time, spacing time.Duration) (int64, error) {
	f.usersMu.Lock()
	defer f.usersMu.Unlock()
	f.ensureUsers()
	keep := map[string]bool{}
	for _, s := range present {
		keep[s] = true
		delete(f.missed, s)
		delete(f.firstMissed, s)
	}
	var n int64
	for sub, u := range f.users {
		if keep[sub] || u.State == "deleted" {
			continue
		}
		if u.CreatedAt.Before(createdBefore) {
			switch {
			case f.missed[sub] == 0:
				f.missed[sub] = 1
				f.firstMissed[sub] = listedAt
			case !f.firstMissed[sub].After(listedAt.Add(-spacing)):
				f.missed[sub]++
			}
		}
		if f.missed[sub] >= 2 {
			u.State = "deleted"
			f.users[sub] = u
			n++
		}
	}
	return n, nil
}

// LatestFirstMiss mirrors store.Store.LatestFirstMiss.
func (f *fakeStore) LatestFirstMiss(context.Context) (time.Time, error) {
	f.usersMu.Lock()
	defer f.usersMu.Unlock()
	f.ensureUsers()
	if f.firstMissErr != nil {
		return time.Time{}, f.firstMissErr
	}
	var latest time.Time
	for sub, at := range f.firstMissed {
		if u, ok := f.users[sub]; ok && u.State != "deleted" && f.missed[sub] > 0 && at.After(latest) {
			latest = at
		}
	}
	return latest, nil
}

// SubjectRevoked mirrors store.Store.SubjectRevoked.
func (f *fakeStore) SubjectRevoked(_ context.Context, sub string) (bool, error) {
	f.usersMu.Lock()
	defer f.usersMu.Unlock()
	f.ensureUsers()
	t, ok := f.revokedSubs[sub]
	return ok && time.Since(t) < store.RevokedSubjectHold, nil
}

func (f *fakeStore) GetUser(_ context.Context, sub string) (store.User, bool, error) {
	f.usersMu.Lock()
	defer f.usersMu.Unlock()
	f.ensureUsers()
	u, ok := f.users[sub]
	return u, ok, nil
}

// user is a locked read of the users cache for test assertions. Tests that
// wire a live background userSyncer (New() with a non-nil UsersDirectory)
// must use this instead of indexing fs.users directly: the syncer goroutine
// writes that map through the locked methods above, so an unlocked direct
// read can race it (Go throws "fatal error: concurrent map read and map
// write" for that even without -race).
func (f *fakeStore) user(sub string) store.User {
	f.usersMu.Lock()
	defer f.usersMu.Unlock()
	return f.users[sub]
}

// PurgeUser mirrors store.Store.PurgeUser: deletes the cache row only when
// its state is "deleted", records the sub as revoked and returns the row that
// was removed. purgeErr, when set, scripts a store-layer failure (e.g. a
// transient DB error) instead.
func (f *fakeStore) PurgeUser(_ context.Context, sub string) (store.User, bool, error) {
	if f.purgeErr != nil {
		return store.User{}, false, f.purgeErr
	}
	f.usersMu.Lock()
	defer f.usersMu.Unlock()
	f.ensureUsers()
	u, ok := f.users[sub]
	if !ok || u.State != "deleted" {
		return store.User{}, false, nil
	}
	delete(f.users, sub)
	f.revokedSubs[sub] = time.Now()
	return u, true, nil
}

func (f *fakeStore) CreateOrgInvite(_ context.Context, token, note, createdBy string, expiresAt time.Time) (store.OrgInvite, error) {
	for _, i := range f.invites {
		if i.Token == token {
			return store.OrgInvite{}, store.ErrConflict
		}
	}
	f.inviteSeq++
	inv := store.OrgInvite{
		ID: fmt.Sprintf("aaaaaaaa-0000-0000-0000-%012d", f.inviteSeq), Token: token, Note: note,
		CreatedBy: createdBy, CreatedAt: time.Now(), ExpiresAt: expiresAt,
	}
	inv.Status = store.InviteStatus(inv, time.Now())
	f.invites = append(f.invites, inv)
	return f.inviteView(inv), nil
}

// inviteView refreshes derived fields the way the real store's JOINs do:
// Status, CreatedByName (from the users cache) and TeamName/TeamID.
func (f *fakeStore) inviteView(inv store.OrgInvite) store.OrgInvite {
	inv.Status = store.InviteStatus(inv, time.Now())
	f.usersMu.Lock()
	inv.CreatedByName = ""
	if u, ok := f.users[inv.CreatedBy]; ok {
		inv.CreatedByName = u.DisplayName
	}
	f.usersMu.Unlock()
	inv.TeamName = ""
	if inv.TeamID != "" {
		if t, found, _ := f.GetTeam(context.Background(), inv.TeamID); found {
			inv.TeamName = t.Name
		} else {
			inv.TeamID = "" // ON DELETE SET NULL
		}
	}
	return inv
}

func (f *fakeStore) ListOrgInvites(_ context.Context, limit int) ([]store.OrgInvite, error) {
	out := []store.OrgInvite{}
	for i := len(f.invites) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, f.inviteView(f.invites[i]))
	}
	return out, nil
}

func (f *fakeStore) GetOrgInviteByToken(_ context.Context, token string) (store.OrgInvite, error) {
	for _, i := range f.invites {
		if i.Token == token {
			return f.inviteView(i), nil
		}
	}
	return store.OrgInvite{}, store.ErrInviteNotFound
}

func (f *fakeStore) RevokeOrgInvite(_ context.Context, id string) (store.OrgInvite, error) {
	for idx, i := range f.invites {
		if i.ID != id {
			continue
		}
		if err := store.InviteStatusErr(store.InviteStatus(i, time.Now())); err != nil {
			return store.OrgInvite{}, err
		}
		now := time.Now()
		f.invites[idx].RevokedAt = &now
		return f.inviteView(f.invites[idx]), nil
	}
	return store.OrgInvite{}, store.ErrInviteNotFound
}

func (f *fakeStore) ReserveInviteAttempt(_ context.Context, id string, max int) (bool, error) {
	for idx := range f.invites {
		if f.invites[idx].ID == id && f.invites[idx].EmailTakenCount < max {
			f.invites[idx].EmailTakenCount++
			return true, nil
		}
	}
	return false, nil
}

// ReleaseInviteAttempt fails on an ended context, as a query would.
func (f *fakeStore) ReleaseInviteAttempt(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	for idx := range f.invites {
		if f.invites[idx].ID == id && f.invites[idx].EmailTakenCount > 0 {
			f.invites[idx].EmailTakenCount--
		}
	}
	return nil
}

func (f *fakeStore) RedeemOrgInvite(ctx context.Context, token, teamName, teamColor string,
	register func(ctx context.Context) (string, error)) (store.OrgInvite, store.Team, error) {
	idx := -1
	for i, inv := range f.invites {
		if inv.Token == token {
			idx = i
			break
		}
	}
	if idx < 0 {
		return store.OrgInvite{}, store.Team{}, store.ErrInviteNotFound
	}
	if err := store.InviteStatusErr(store.InviteStatus(f.invites[idx], time.Now())); err != nil {
		return store.OrgInvite{}, store.Team{}, err
	}
	for _, t := range f.teams {
		if t.Name == teamName {
			return store.OrgInvite{}, store.Team{}, store.ErrConflict
		}
	}
	sub, err := register(ctx)
	if err != nil {
		return store.OrgInvite{}, store.Team{}, fmt.Errorf("%w: %w", store.ErrRegister, err)
	}
	if f.redeemInviteErr != nil {
		return store.OrgInvite{}, store.Team{}, &store.OrphanAccountError{Sub: sub, Err: f.redeemInviteErr}
	}
	team, err := f.CreateTeam(ctx, teamName)
	if err != nil {
		return store.OrgInvite{}, store.Team{}, &store.OrphanAccountError{Sub: sub, Err: err}
	}
	team, _, _ = f.SetTeamColor(ctx, team.ID, teamColor)
	_ = f.AddTeamMember(ctx, team.ID, sub, "lead", f.invites[idx].CreatedBy)
	now := time.Now()
	f.invites[idx].UsedAt, f.invites[idx].UsedBySub, f.invites[idx].TeamID = &now, sub, team.ID
	return f.inviteView(f.invites[idx]), team, nil
}

// --- Phase 3: account lifecycle (denylist + guards) ---

// SetUserBlocked rejects an already-cancelled context (mirroring
// AppendAudit's pattern below) so tests can assert that handlers run their
// post-success bookkeeping on an uncancellable context
// (context.WithoutCancel), not the client-request context.
func (f *fakeStore) SetUserBlocked(ctx context.Context, sub string, blocked bool) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	f.usersMu.Lock()
	defer f.usersMu.Unlock()
	f.ensureUsers()
	u, ok := f.users[sub]
	if !ok {
		return false, nil
	}
	u.Blocked = blocked
	f.users[sub] = u
	return true, nil
}

func (f *fakeStore) SetUserState(_ context.Context, sub, state string) (bool, error) {
	f.usersMu.Lock()
	defer f.usersMu.Unlock()
	f.ensureUsers()
	u, ok := f.users[sub]
	if !ok {
		return false, nil
	}
	u.State = state
	f.users[sub] = u
	f.stateSetAt[sub] = time.Now()
	return true, nil
}

func (f *fakeStore) SetUserUnlocked(_ context.Context, sub string) (bool, error) {
	f.usersMu.Lock()
	defer f.usersMu.Unlock()
	f.ensureUsers()
	u, ok := f.users[sub]
	if !ok {
		return false, nil
	}
	u.Locked = false
	f.users[sub] = u
	f.lockedSetAt[sub] = time.Now()
	return true, nil
}

func (f *fakeStore) SetUserAdminFlag(_ context.Context, sub string, isAdmin bool) (bool, error) {
	f.usersMu.Lock()
	defer f.usersMu.Unlock()
	f.ensureUsers()
	u, ok := f.users[sub]
	if !ok {
		return false, nil
	}
	u.IsAdmin, u.AdminKnown = isAdmin, true
	f.users[sub] = u
	f.adminSetAt[sub] = time.Now()
	return true, nil
}

func (f *fakeStore) ListBlockedSubs(_ context.Context) ([]string, error) {
	f.usersMu.Lock()
	defer f.usersMu.Unlock()
	out := []string{}
	for sub, u := range f.users {
		if u.Blocked {
			out = append(out, sub)
		}
	}
	for sub, t := range f.revokedSubs {
		if time.Since(t) < store.RevokedSubjectHold {
			out = append(out, sub)
		}
	}
	return out, nil
}

func (f *fakeStore) CountActiveAdmins(_ context.Context) (int, error) {
	f.usersMu.Lock()
	defer f.usersMu.Unlock()
	n := 0
	for _, u := range f.users {
		if u.IsAdmin && u.State == "active" && !u.Blocked {
			n++
		}
	}
	return n, nil
}

// RemoveUserMemberships mirrors store.Store.RemoveUserMemberships over the
// in-memory members map (team id -> member details).
func (f *fakeStore) RemoveUserMemberships(_ context.Context, sub string) (int64, error) {
	var n int64
	for teamID, ms := range f.members {
		kept := ms[:0]
		for _, m := range ms {
			if m.UserSub == sub {
				n++
				continue
			}
			kept = append(kept, m)
		}
		f.members[teamID] = kept
	}
	return n, nil
}

// DeleteViewsByOwner mirrors store.Store.DeleteViewsByOwner over the
// in-memory views/viewStreams maps.
func (f *fakeStore) DeleteViewsByOwner(_ context.Context, sub string) (int64, error) {
	var n int64
	kept := f.views[:0]
	for _, v := range f.views {
		if v.OwnerSub == sub {
			n++
			delete(f.viewStreams, v.ID)
			delete(f.viewPublicLinks, v.ID)
			continue
		}
		kept = append(kept, v)
	}
	f.views = kept
	return n, nil
}

func (f *fakeStore) SearchUsers(ctx context.Context, q store.UserQuery) ([]store.UserWithTeams, int, error) {
	f.usersMu.Lock()
	defer f.usersMu.Unlock()
	f.ensureUsers()
	match := func(u store.User) bool {
		if q.State != "" && u.State != q.State {
			return false
		}
		if q.InvitedBy != "" && u.InvitedBy != q.InvitedBy {
			return false
		}
		if q.NoTeam {
			for _, ms := range f.members {
				for _, m := range ms {
					if m.UserSub == u.Sub {
						return false
					}
				}
			}
		}
		if q.Q == "" {
			return true
		}
		s := strings.ToLower(q.Q)
		return strings.Contains(strings.ToLower(u.DisplayName), s) ||
			strings.Contains(strings.ToLower(u.Email), s) ||
			strings.Contains(strings.ToLower(u.Username), s) ||
			strings.Contains(u.Sub, q.Q)
	}
	all := []store.UserWithTeams{}
	for _, u := range f.users {
		if !match(u) {
			continue
		}
		uw := store.UserWithTeams{User: u, Teams: []store.UserTeamRef{}}
		for tid, ms := range f.members {
			for _, m := range ms {
				if m.UserSub == u.Sub {
					team, _, _ := f.GetTeam(ctx, tid)
					uw.Teams = append(uw.Teams, store.UserTeamRef{ID: tid, Name: team.Name, Color: team.Color, Role: m.Role})
				}
			}
		}
		all = append(all, uw)
	}
	sort.Slice(all, func(i, j int) bool {
		a, b := strings.ToLower(all[i].DisplayName), strings.ToLower(all[j].DisplayName)
		if a != b {
			return a < b
		}
		return all[i].Sub < all[j].Sub
	})
	total := len(all)
	if q.Offset >= len(all) {
		return []store.UserWithTeams{}, total, nil
	}
	all = all[q.Offset:]
	if q.Limit > 0 && len(all) > q.Limit {
		all = all[:q.Limit]
	}
	return all, total, nil
}

// --- Stage 5: recording ---

// SetStreamRecordEnabledCapped mirrors the store: switching on a stream of a
// team with maxPerTeam recording streams (f.streams) is ErrLimit.
func (f *fakeStore) SetStreamRecordEnabledCapped(ctx context.Context, streamID string, enabled bool, maxPerTeam int) (store.Stream, *store.TeamRef, bool, error) {
	f.streamsMu.Lock()
	defer f.streamsMu.Unlock()
	if enabled && maxPerTeam > 0 {
		var team *string
		was := false
		for _, s := range f.streams {
			if s.ID == streamID {
				team, was = s.TeamID, s.RecordEnabled
			}
		}
		if team != nil && !was {
			n := 0
			for _, s := range f.streams {
				if s.TeamID != nil && *s.TeamID == *team && s.RecordEnabled {
					n++
				}
			}
			if n >= maxPerTeam {
				return store.Stream{}, nil, false, store.ErrLimit
			}
		}
	}
	return f.setStreamRecordEnabledLocked(ctx, streamID, enabled)
}

func (f *fakeStore) SetStreamRecordEnabled(ctx context.Context, streamID string, enabled bool) (store.Stream, *store.TeamRef, bool, error) {
	f.streamsMu.Lock()
	defer f.streamsMu.Unlock()
	return f.setStreamRecordEnabledLocked(ctx, streamID, enabled)
}

func (f *fakeStore) setStreamRecordEnabledLocked(ctx context.Context, streamID string, enabled bool) (store.Stream, *store.TeamRef, bool, error) {
	teamRefFor := func(st store.Stream) *store.TeamRef {
		if st.TeamID == nil {
			return nil
		}
		t, found, _ := f.GetTeam(ctx, *st.TeamID)
		if !found {
			return nil
		}
		return &store.TeamRef{ID: t.ID, Name: t.Name}
	}
	logChange := func(was bool) {
		if was == enabled {
			return
		}
		if f.recordChanges == nil {
			f.recordChanges = map[string][]store.RecordChange{}
		}
		f.recordChanges[streamID] = append(f.recordChanges[streamID], store.RecordChange{At: time.Now().UTC(), Enabled: enabled})
	}
	for i := range f.streams {
		if f.streams[i].ID == streamID {
			logChange(f.streams[i].RecordEnabled)
			f.streams[i].RecordEnabled = enabled
			st := f.streams[i].Stream
			if _, ok := f.streamByPath[st.Path]; ok {
				f.streamByPath[st.Path] = st
			}
			return st, teamRefFor(st), true, nil
		}
	}
	for path, st := range f.streamByPath {
		if st.ID == streamID {
			logChange(st.RecordEnabled)
			st.RecordEnabled = enabled
			f.streamByPath[path] = st
			return st, teamRefFor(st), true, nil
		}
	}
	return store.Stream{}, nil, false, nil
}

func (f *fakeStore) ListRecordChanges(_ context.Context, streamID string, since time.Time) ([]store.RecordChange, error) {
	out := []store.RecordChange{}
	for _, c := range f.recordChanges[streamID] {
		if !c.At.Before(since) {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *fakeStore) PruneRecordChanges(_ context.Context, before time.Time) error {
	f.recordChangesPrunedBefore = before
	for id, changes := range f.recordChanges {
		var kept []store.RecordChange
		for _, c := range changes {
			if !c.At.Before(before) {
				kept = append(kept, c)
			}
		}
		f.recordChanges[id] = kept
	}
	return nil
}

func (f *fakeStore) SetStreamComment(ctx context.Context, streamID, comment string) (store.Stream, *store.TeamRef, bool, error) {
	f.streamsMu.Lock()
	defer f.streamsMu.Unlock()
	teamRefFor := func(st store.Stream) *store.TeamRef {
		if st.TeamID == nil {
			return nil
		}
		t, found, _ := f.GetTeam(ctx, *st.TeamID)
		if !found {
			return nil
		}
		return &store.TeamRef{ID: t.ID, Name: t.Name}
	}
	for i := range f.streams {
		if f.streams[i].ID == streamID {
			f.streams[i].Comment = comment
			st := f.streams[i].Stream
			if _, ok := f.streamByPath[st.Path]; ok {
				f.streamByPath[st.Path] = st
			}
			return st, teamRefFor(st), true, nil
		}
	}
	for path, st := range f.streamByPath {
		if st.ID == streamID {
			st.Comment = comment
			f.streamByPath[path] = st
			return st, teamRefFor(st), true, nil
		}
	}
	return store.Stream{}, nil, false, nil
}

func (f *fakeStore) ListRecordingPaths(context.Context) ([]string, error) {
	f.streamsMu.RLock()
	defer f.streamsMu.RUnlock()
	out := []string{}
	seen := map[string]bool{}
	for _, sw := range f.streams {
		if sw.RecordEnabled {
			out = append(out, sw.Path)
			seen[sw.Path] = true
		}
	}
	for _, st := range f.streamByPath {
		if st.RecordEnabled && !seen[st.Path] {
			out = append(out, st.Path)
		}
	}
	return out, nil
}

// --- Nameable recordings ---

func (f *fakeStore) SetRecordingLabels(_ context.Context, streamID string, starts []time.Time, name string) error {
	if f.recLabels == nil {
		f.recLabels = map[string]map[int64]string{}
	}
	if f.recLabels[streamID] == nil {
		f.recLabels[streamID] = map[int64]string{}
	}
	for _, start := range starts {
		f.recLabels[streamID][start.UnixNano()] = name
	}
	return nil
}

func (f *fakeStore) DeleteRecordingLabels(_ context.Context, streamID string, starts []time.Time) error {
	for _, start := range starts {
		delete(f.recLabels[streamID], start.UnixNano())
	}
	return nil
}

func (f *fakeStore) ListRecordingLabels(_ context.Context, streamID string) ([]store.RecordingLabel, error) {
	out := []store.RecordingLabel{}
	for ns, name := range f.recLabels[streamID] {
		out = append(out, store.RecordingLabel{StartTS: time.Unix(0, ns).UTC(), Name: name})
	}
	return out, nil
}

func (f *fakeStore) PruneRecordingLabels(_ context.Context, before time.Time) error {
	cutoff := before.UnixNano()
	for _, labels := range f.recLabels {
		for ns := range labels {
			if ns < cutoff {
				delete(labels, ns)
			}
		}
	}
	return nil
}

// --- Stage 4: views ---

func (f *fakeStore) CreateView(ctx context.Context, ownerSub, name string, streamIDs []string) (store.View, error) {
	for _, sid := range streamIDs {
		if _, found, _ := f.GetStreamByID(ctx, sid); !found {
			return store.View{}, store.ErrStreamNotFound
		}
	}
	f.viewSeq++
	v := store.View{
		ID:        fmt.Sprintf("bbbbbbbb-0000-0000-0000-%012d", f.viewSeq),
		OwnerSub:  ownerSub,
		Name:      name,
		CreatedAt: time.Now(),
	}
	f.views = append(f.views, v)
	if f.viewStreams == nil {
		f.viewStreams = map[string][]string{}
	}
	f.viewStreams[v.ID] = append([]string(nil), streamIDs...)
	return v, nil
}

func (f *fakeStore) ListViews(_ context.Context, ownerSub string) ([]store.ViewSummary, error) {
	out := []store.ViewSummary{}
	for _, v := range f.views {
		if v.OwnerSub == ownerSub {
			out = append(out, store.ViewSummary{View: v, StreamCount: len(f.viewStreams[v.ID])})
		}
	}
	return out, nil
}

func (f *fakeStore) GetView(_ context.Context, id, ownerSub string) (store.View, bool, error) {
	for _, v := range f.views {
		if v.ID == id && v.OwnerSub == ownerSub {
			return v, true, nil
		}
	}
	return store.View{}, false, nil
}

func (f *fakeStore) ListViewStreams(ctx context.Context, viewID string) ([]store.ViewStream, error) {
	out := []store.ViewStream{}
	for i, sid := range f.viewStreams[viewID] {
		st, found, _ := f.GetStreamByID(ctx, sid)
		if !found {
			continue // deleted streams cascade out of the view
		}
		out = append(out, store.ViewStream{ID: st.ID, Name: st.Name, Path: st.Path, TeamID: st.TeamID, Position: i, Kind: st.Kind, Comment: st.Comment})
	}
	return out, nil
}

func (f *fakeStore) UpdateView(ctx context.Context, id, ownerSub string, name *string, streamIDs []string) (bool, error) {
	for i, v := range f.views {
		if v.ID != id || v.OwnerSub != ownerSub {
			continue
		}
		if streamIDs != nil {
			for _, sid := range streamIDs {
				if _, found, _ := f.GetStreamByID(ctx, sid); !found {
					return false, store.ErrStreamNotFound
				}
			}
			f.viewStreams[id] = append([]string(nil), streamIDs...)
		}
		if name != nil {
			f.views[i].Name = *name
		}
		return true, nil
	}
	return false, nil
}

func (f *fakeStore) DeleteView(_ context.Context, id, ownerSub string) (bool, error) {
	for i, v := range f.views {
		if v.ID == id && v.OwnerSub == ownerSub {
			f.views = append(f.views[:i], f.views[i+1:]...)
			delete(f.viewStreams, id)
			delete(f.viewTeams, id)
			delete(f.viewPublicLinks, id)
			return true, nil
		}
	}
	return false, nil
}

// --- View sharing ---

func (f *fakeStore) SetViewTeams(ctx context.Context, viewID, ownerSub string, teamIDs []string, _ string) (bool, error) {
	owned := false
	for _, v := range f.views {
		if v.ID == viewID && v.OwnerSub == ownerSub {
			owned = true
			break
		}
	}
	if !owned {
		return false, nil
	}
	for _, tid := range teamIDs {
		if _, found, _ := f.GetTeam(ctx, tid); !found {
			return false, store.ErrTeamNotFound
		}
	}
	if f.viewTeams == nil {
		f.viewTeams = map[string][]string{}
	}
	seen := map[string]bool{}
	uniq := make([]string, 0, len(teamIDs))
	for _, tid := range teamIDs {
		if !seen[tid] {
			seen[tid] = true
			uniq = append(uniq, tid)
		}
	}
	f.viewTeams[viewID] = uniq
	return true, nil
}

func (f *fakeStore) ListViewTeams(ctx context.Context, viewID string) ([]store.TeamRef, error) {
	out := []store.TeamRef{}
	for _, tid := range f.viewTeams[viewID] {
		if t, found, _ := f.GetTeam(ctx, tid); found {
			out = append(out, store.TeamRef{ID: t.ID, Name: t.Name, Color: t.Color})
		}
	}
	return out, nil
}

func (f *fakeStore) GetViewShared(ctx context.Context, id, userSub string) (store.View, bool, error) {
	for _, v := range f.views {
		if v.ID != id || v.OwnerSub == userSub {
			continue
		}
		for _, tid := range f.viewTeams[id] {
			if member, _ := f.IsTeamMember(ctx, tid, userSub); member {
				return v, true, nil
			}
		}
	}
	return store.View{}, false, nil
}

func (f *fakeStore) ListSharedViews(ctx context.Context, userSub string) ([]store.SharedViewSummary, error) {
	out := []store.SharedViewSummary{}
	for _, v := range f.views {
		if v.OwnerSub == userSub {
			continue
		}
		teams := []store.TeamRef{}
		for _, tid := range f.viewTeams[v.ID] {
			member, _ := f.IsTeamMember(ctx, tid, userSub)
			if !member {
				continue
			}
			if t, found, _ := f.GetTeam(ctx, tid); found {
				teams = append(teams, store.TeamRef{ID: t.ID, Name: t.Name, Color: t.Color})
			}
		}
		if len(teams) == 0 {
			continue
		}
		ownerName := ""
		if u, found, _ := f.GetUser(ctx, v.OwnerSub); found {
			ownerName = u.DisplayName
		}
		out = append(out, store.SharedViewSummary{
			View:        v,
			StreamCount: len(f.viewStreams[v.ID]),
			OwnerName:   ownerName,
			Teams:       teams,
		})
	}
	return out, nil
}

// --- Public view links ---

func (f *fakeStore) SetViewPublicLink(_ context.Context, viewID, ownerSub, slug, passwordHash, createdBy string) (bool, error) {
	owned := false
	for _, v := range f.views {
		if v.ID == viewID && v.OwnerSub == ownerSub {
			owned = true
			break
		}
	}
	if !owned {
		return false, nil
	}
	if f.viewPublicLinks == nil {
		f.viewPublicLinks = map[string]store.ViewPublicLink{}
	}
	f.viewPublicLinks[viewID] = store.ViewPublicLink{
		ViewID: viewID, Slug: slug, PasswordHash: passwordHash, CreatedBy: createdBy, CreatedAt: time.Now(),
	}
	return true, nil
}

func (f *fakeStore) DeleteViewPublicLink(_ context.Context, viewID, ownerSub string) (bool, error) {
	owned := false
	for _, v := range f.views {
		if v.ID == viewID && v.OwnerSub == ownerSub {
			owned = true
			break
		}
	}
	if !owned {
		return false, nil
	}
	if _, ok := f.viewPublicLinks[viewID]; !ok {
		return false, nil
	}
	delete(f.viewPublicLinks, viewID)
	return true, nil
}

func (f *fakeStore) GetViewPublicLink(_ context.Context, viewID string) (store.ViewPublicLink, bool, error) {
	l, ok := f.viewPublicLinks[viewID]
	return l, ok, nil
}

func (f *fakeStore) GetViewByPublicSlug(_ context.Context, slug string) (store.View, store.ViewPublicLink, bool, error) {
	for _, l := range f.viewPublicLinks {
		if l.Slug != slug {
			continue
		}
		for _, v := range f.views {
			if v.ID == l.ViewID {
				return v, l, true, nil
			}
		}
	}
	return store.View{}, store.ViewPublicLink{}, false, nil
}

// --- Restream ---

func (f *fakeStore) GetRestreamKey(ctx context.Context, streamID string) (store.Stream, string, bool, error) {
	st, found, _ := f.GetStreamByID(ctx, streamID)
	if !found {
		return store.Stream{}, "", false, nil
	}
	return st, f.restreamKeys[streamID], true, nil
}

func (f *fakeStore) GetRestreamKeyByPath(_ context.Context, path string) (string, bool, error) {
	f.restreamPathLookups = append(f.restreamPathLookups, path)
	st, ok := f.streamByPath[path]
	if !ok {
		return "", false, nil
	}
	return f.restreamKeys[st.ID], true, nil
}

func (f *fakeStore) SetRestreamKey(ctx context.Context, streamID, key string) (store.Stream, bool, error) {
	st, found, _ := f.GetStreamByID(ctx, streamID)
	if !found {
		return store.Stream{}, false, nil
	}
	if f.restreamKeys == nil {
		f.restreamKeys = map[string]string{}
	}
	f.restreamKeys[streamID] = key
	return st, true, nil
}

// --- audit ---

func (f *fakeStore) AppendAudit(ctx context.Context, actorSub, action, target string, details map[string]any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if details == nil {
		details = map[string]any{}
	}
	f.auditLog = append(f.auditLog, store.AuditEntry{
		ID: int64(len(f.auditLog) + 1), At: time.Now(),
		ActorSub: actorSub, Action: action, Target: target, Details: details,
	})
	return nil
}

func (f *fakeStore) ListAudit(_ context.Context, q store.AuditQuery) ([]store.AuditEntry, error) {
	out := []store.AuditEntry{}
	for i := len(f.auditLog) - 1; i >= 0; i-- {
		e := f.auditLog[i]
		if q.Before != 0 && e.ID >= q.Before {
			continue
		}
		if q.Actor != "" && !strings.Contains(strings.ToLower(e.ActorSub), strings.ToLower(q.Actor)) {
			continue
		}
		if q.Action != "" && !strings.HasPrefix(e.Action, q.Action) {
			continue
		}
		if q.Target != "" && !strings.Contains(strings.ToLower(e.Target), strings.ToLower(q.Target)) {
			continue
		}
		if q.From != nil && e.At.Before(*q.From) {
			continue
		}
		if q.To != nil && e.At.After(*q.To) {
			continue
		}
		out = append(out, e)
		if q.Limit > 0 && len(out) == q.Limit {
			break
		}
	}
	return out, nil
}

// lastAudit returns the most recent audit entry (test helper).
func (f *fakeStore) lastAudit(t *testing.T) store.AuditEntry {
	t.Helper()
	if len(f.auditLog) == 0 {
		t.Fatal("no audit entries recorded")
	}
	return f.auditLog[len(f.auditLog)-1]
}

func testConfig() *config.Config {
	return &config.Config{
		ListenAddr:     ":8080",
		DBURL:          "unused",
		AdminToken:     "test-admin-token",
		PublicRTSPHost: "stream.example.com",
		PublicRTSPPort: "8554",
		// Production default (THUMBNAIL_MAX_CONCURRENT).
		ThumbnailMaxConcurrent: 8,
		// Default off in production; on here so the existing assertions on
		// rtmp_url / srt_url keep their meaning.
		PublicRTMPEnabled: true,
		PublicSRTEnabled:  true,
		// Default off without SMTP_HOST; on here so the existing invite
		// tests keep their meaning.
		EmailEnabled: true,

		ZitadelIssuer:   "https://auth.example.com",
		ZitadelClientID: "client-1",
		PlaybackSecret:  "test-playback-secret",
		// Unreachable port: connection refused immediately → online=false.
		MediaMTXAPIURL:   "http://127.0.0.1:1",
		PublicWHEPBase:   "http://localhost:8889",
		WebRTCPublicBase: "http://localhost:8889",
		// Unreachable too: recordings endpoints answer 502 unless a test
		// points this at an httptest fake.
		MediaMTXPlaybackURL: "http://127.0.0.1:1",
	}
}

func newTestServer(fs *fakeStore) http.Handler {
	return New(testConfig(), fs, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func doJSON(t *testing.T, h http.Handler, method, path string, body any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rd)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func errCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var e struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("unmarshal error body %q: %v", rec.Body.String(), err)
	}
	return e.Error
}

// errMessage returns the "message" field of an error body.
func errMessage(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var e struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("unmarshal error body %q: %v", rec.Body.String(), err)
	}
	return e.Message
}

// --- MediaMTX auth hook ---

func TestMediaMTXAuth(t *testing.T) {
	fs := &fakeStore{
		streamByPath: map[string]store.Stream{
			"s-abc123": {ID: "id1", Name: "Desk 1", Path: "s-abc123", PublishUser: "s-abc123", PublishPass: "pubsecret"},
		},
	}
	h := newTestServer(fs)

	cases := []struct {
		name       string
		body       map[string]string
		wantStatus int
	}{
		{"publish correct", map[string]string{"action": "publish", "path": "s-abc123", "user": "s-abc123", "password": "pubsecret"}, 200},
		{"publish wrong password", map[string]string{"action": "publish", "path": "s-abc123", "user": "s-abc123", "password": "nope"}, 401},
		{"publish wrong user", map[string]string{"action": "publish", "path": "s-abc123", "user": "other", "password": "pubsecret"}, 401},
		{"publish unknown path", map[string]string{"action": "publish", "path": "s-zzzzzz", "user": "s-zzzzzz", "password": "pubsecret"}, 401},
		{"read as the former static viewer", map[string]string{"action": "read", "path": "s-abc123", "user": "viewer", "password": "viewer-secret"}, 401},
		{"playback without the server credential denied", map[string]string{"action": "playback", "user": "viewer", "password": "viewer-secret"}, 401},
		{"unknown action denied", map[string]string{"action": "other", "user": "server", "password": "x"}, 401},
		{"empty action denied", map[string]string{"user": "", "password": ""}, 401},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doJSON(t, h, http.MethodPost, "/api/v1/mediamtx/auth", tc.body, nil)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantStatus == 200 && rec.Body.Len() != 0 {
				t.Fatalf("allow response must have empty body, got %q", rec.Body.String())
			}
		})
	}
}

// --- pair handler ---

func TestPairInvalidFormat(t *testing.T) {
	_, h := newKickServer(t, testConfig(), &fakeStore{}, nil)
	for _, pin := range []string{"", "12345", "1234567", "12a456", "12 456"} {
		rec := doJSON(t, h, http.MethodPost, "/api/v1/devices/pair", map[string]string{"pin": pin}, nil)
		if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_pin_format" {
			t.Fatalf("pin %q: status=%d code=%q, want 400 invalid_pin_format", pin, rec.Code, rec.Body.String())
		}
	}
}

func TestPairNotFound(t *testing.T) {
	_, h := newKickServer(t, testConfig(), &fakeStore{redeemErr: store.ErrPinNotFound}, nil)
	rec := doJSON(t, h, http.MethodPost, "/api/v1/devices/pair", map[string]string{"pin": "123456"}, nil)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "pin_not_found" {
		t.Fatalf("status=%d body=%q, want 404 pin_not_found", rec.Code, rec.Body.String())
	}
}

func TestPairExpired(t *testing.T) {
	_, h := newKickServer(t, testConfig(), &fakeStore{redeemErr: store.ErrPinExpired}, nil)
	rec := doJSON(t, h, http.MethodPost, "/api/v1/devices/pair", map[string]string{"pin": "123456"}, nil)
	if rec.Code != http.StatusGone || errCode(t, rec) != "pin_expired" {
		t.Fatalf("status=%d body=%q, want 410 pin_expired", rec.Code, rec.Body.String())
	}
}

func TestPairDeviceNameCapped(t *testing.T) {
	long := strings.Repeat("ą", 200)
	exact := strings.Repeat("ż", 64)
	cases := []struct {
		name, in, want string
	}{
		{"200 multi-byte runes capped to 64", long, strings.Repeat("ą", 64)},
		{"64 runes unchanged", exact, exact},
		{"whitespace trimmed before capping", "   " + long + " \t\n", strings.Repeat("ą", 64)},
		{"short name trimmed", "  Pixel 8  ", "Pixel 8"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs := &fakeStore{redeemStream: store.Stream{ID: "id1", Path: "s-1", PublishUser: "s-1", PublishPass: "PW"}}
			_, h := newKickServer(t, testConfig(), fs, nil)
			rec := doJSON(t, h, http.MethodPost, "/api/v1/devices/pair",
				map[string]string{"pin": "483920", "device_name": tc.in}, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
			}
			if len(fs.redeemedNames) != 1 {
				t.Fatalf("RedeemPin calls = %d, want 1", len(fs.redeemedNames))
			}
			got := fs.redeemedNames[0]
			if got != tc.want {
				t.Fatalf("device_name = %q (%d runes), want %q (%d runes)",
					got, len([]rune(got)), tc.want, len([]rune(tc.want)))
			}
		})
	}
}

func TestPairSuccess(t *testing.T) {
	fs := &fakeStore{
		redeemStream: store.Stream{ID: "id1", Name: "Desk 1", Path: "s-7f3a2b", PublishUser: "s-7f3a2b", PublishPass: "PW"},
	}
	_, h := newKickServer(t, testConfig(), fs, nil)
	rec := doJSON(t, h, http.MethodPost, "/api/v1/devices/pair",
		map[string]string{"pin": "483920", "device_name": "Pixel 8"}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		DeviceToken string `json:"device_token"`
		Stream      struct {
			ID              string `json:"id"`
			Path            string `json:"path"`
			RTSPURL         string `json:"rtsp_url"`
			WHIPURL         string `json:"whip_url"`
			PublishUsername string `json:"publish_username"`
			PublishPassword string `json:"publish_password"`
		} `json:"stream"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(resp.DeviceToken) != 48 {
		t.Fatalf("device_token length = %d, want 48", len(resp.DeviceToken))
	}
	wantURL := "rtsp://s-7f3a2b:PW@stream.example.com:8554/s-7f3a2b"
	if resp.Stream.RTSPURL != wantURL {
		t.Fatalf("rtsp_url = %q, want %q", resp.Stream.RTSPURL, wantURL)
	}
	// The device publishes via WHIP to MediaMTX's WebRTC endpoint using the
	// same publish credentials (presented as HTTP Basic on the WHIP POST).
	wantWHIP := "http://localhost:8889/s-7f3a2b/whip"
	if resp.Stream.WHIPURL != wantWHIP {
		t.Fatalf("whip_url = %q, want %q", resp.Stream.WHIPURL, wantWHIP)
	}
	if len(fs.redeemedPins) != 1 || fs.redeemedPins[0] != "483920" {
		t.Fatalf("redeemed pins = %v", fs.redeemedPins)
	}
}

func TestPairRateLimited(t *testing.T) {
	_, h := newKickServer(t, testConfig(), &fakeStore{redeemErr: store.ErrPinNotFound}, nil)
	var last *httptest.ResponseRecorder
	for i := 0; i < 11; i++ { // limit is 10/min per IP; httptest uses a fixed RemoteAddr
		last = doJSON(t, h, http.MethodPost, "/api/v1/devices/pair", map[string]string{"pin": "123456"}, nil)
	}
	if last.Code != http.StatusTooManyRequests || errCode(t, last) != "rate_limited" {
		t.Fatalf("11th request: status=%d body=%q, want 429 rate_limited", last.Code, last.Body.String())
	}
}

// --- me/config ---

func TestMeConfig(t *testing.T) {
	fs := &fakeStore{
		touchStream: store.Stream{ID: "id1", Name: "Desk 1", Path: "s-7f3a2b", PublishUser: "s-7f3a2b", PublishPass: "PW"},
		touchFound:  true,
	}
	h := newTestServer(fs)

	rec := doJSON(t, h, http.MethodGet, "/api/v1/devices/me/config", nil,
		map[string]string{"Authorization": "Bearer " + strings.Repeat("x", 48)})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"rtsp_url"`) {
		t.Fatalf("response missing stream config: %q", rec.Body.String())
	}

	fs.touchFound = false
	rec = doJSON(t, h, http.MethodGet, "/api/v1/devices/me/config", nil,
		map[string]string{"Authorization": "Bearer garbage"})
	if rec.Code != http.StatusUnauthorized || errCode(t, rec) != "invalid_token" {
		t.Fatalf("status=%d body=%q, want 401 invalid_token", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodGet, "/api/v1/devices/me/config", nil, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing header: status = %d, want 401", rec.Code)
	}
}

// --- remote stop-stream ---

func TestMeState(t *testing.T) {
	stopAt := time.Date(2026, 7, 26, 12, 0, 0, 123456789, time.UTC)
	fs := &fakeStore{stateStopAt: &stopAt, stateFound: true}
	h := newTestServer(fs)
	authed := map[string]string{"Authorization": "Bearer " + strings.Repeat("x", 48)}

	// Pending command → the RFC3339Nano timestamp is returned.
	rec := doJSON(t, h, http.MethodGet, "/api/v1/devices/me/state", nil, authed)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
	}
	var body struct {
		StopRequestedAt *string `json:"stop_requested_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.StopRequestedAt == nil || *body.StopRequestedAt != stopAt.Format(time.RFC3339Nano) {
		t.Fatalf("stop_requested_at = %v, want %q", body.StopRequestedAt, stopAt.Format(time.RFC3339Nano))
	}

	// No pending command → explicit null.
	fs.stateStopAt = nil
	rec = doJSON(t, h, http.MethodGet, "/api/v1/devices/me/state", nil, authed)
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.StopRequestedAt != nil {
		t.Fatalf("stop_requested_at = %q, want null", *body.StopRequestedAt)
	}

	// Unknown/revoked token → 401.
	fs.stateFound = false
	rec = doJSON(t, h, http.MethodGet, "/api/v1/devices/me/state", nil,
		map[string]string{"Authorization": "Bearer garbage"})
	if rec.Code != http.StatusUnauthorized || errCode(t, rec) != "invalid_token" {
		t.Fatalf("status=%d body=%q, want 401 invalid_token", rec.Code, rec.Body.String())
	}
}

func TestAdminStopStream(t *testing.T) {
	const streamID = "11111111-1111-1111-1111-111111111111"
	fs := &fakeStore{
		streamByPath:  map[string]store.Stream{"s-abc123": {ID: streamID, Name: "Desk 1", Path: "s-abc123"}},
		stopHasDevice: true,
	}
	h := newTestServer(fs)
	admin := map[string]string{"Authorization": "Bearer test-admin-token"}

	// Stream with a paired device → 204 and the stop marker is set for it.
	rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/streams/"+streamID+"/stop", nil, admin)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
	}
	if fs.stopRequestedForID != streamID {
		t.Fatalf("SetDeviceStopRequested got %q, want %q", fs.stopRequestedForID, streamID)
	}

	// Stream without a paired device → 409 no_device.
	fs.stopHasDevice = false
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/streams/"+streamID+"/stop", nil, admin)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "no_device" {
		t.Fatalf("status=%d body=%q, want 409 no_device", rec.Code, rec.Body.String())
	}

	// Unknown stream → 404.
	const missing = "22222222-2222-2222-2222-222222222222"
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/streams/"+missing+"/stop", nil, admin)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown stream: status = %d, want 404", rec.Code)
	}

	// Non-admin → 401.
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/streams/"+streamID+"/stop", nil, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: status = %d, want 401", rec.Code)
	}
}

// --- team color ---

func TestAdminTeamColor(t *testing.T) {
	fs := &fakeStore{}
	h := newTestServer(fs)
	admin := map[string]string{"Authorization": "Bearer test-admin-token"}

	rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/teams", map[string]string{"name": "Team A"}, admin)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create team: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	// Valid color → 200 and the color is normalized to lowercase.
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/teams/"+created.ID, map[string]string{"color": "#3B82F6"}, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch color: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var patched struct {
		Color string `json:"color"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &patched); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if patched.Color != "#3b82f6" {
		t.Fatalf("color = %q, want #3b82f6", patched.Color)
	}

	// Empty string clears the color.
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/teams/"+created.ID, map[string]string{"color": ""}, admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"color":""`) {
		t.Fatalf("clear color: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Invalid color → 400.
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/teams/"+created.ID, map[string]string{"color": "blue"}, admin)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_color" {
		t.Fatalf("invalid color: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Unknown team → 404.
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/teams/22222222-2222-2222-2222-222222222222",
		map[string]string{"color": "#112233"}, admin)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown team: status = %d, want 404", rec.Code)
	}
}

// --- admin auth ---

func TestAdminAuth(t *testing.T) {
	h := newTestServer(&fakeStore{})

	rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/streams", nil, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: status = %d, want 401", rec.Code)
	}

	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/streams", nil,
		map[string]string{"Authorization": "Bearer wrong"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token: status = %d, want 401", rec.Code)
	}

	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/streams", nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusOK {
		t.Fatalf("valid token: status = %d, body %q", rec.Code, rec.Body.String())
	}
}

func TestAdminCreateStream(t *testing.T) {
	fs := &fakeStore{}
	h := newTestServer(fs)
	rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/streams",
		map[string]string{"name": "Desk 1"},
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		Path            string `json:"path"`
		PublishUsername string `json:"publish_username"`
		PublishPassword string `json:"publish_password"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.PublishUsername != resp.Path {
		t.Fatalf("publish_username %q must equal path %q", resp.PublishUsername, resp.Path)
	}
	if len(resp.PublishPassword) != 24 {
		t.Fatalf("publish_password length = %d, want 24", len(resp.PublishPassword))
	}
}

func (f *fakeStore) PruneRetention(context.Context, time.Time, string) (store.RetentionCounts, error) {
	return store.RetentionCounts{}, nil
}
