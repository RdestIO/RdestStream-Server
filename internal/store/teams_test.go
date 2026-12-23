package store_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// newTestStore creates a fresh throwaway database on the Postgres instance
// pointed to by TEST_DB_URL, runs migrations and returns a Store. Without
// TEST_DB_URL the test is skipped (these tests run in Docker against the
// compose Postgres; see README).
func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	dsn := newTestDBURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := store.New(ctx, dsn, testCredentialSecret)
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

// newTestDBURL creates a fresh, empty throwaway database (dropped at the
// end of the test) and returns its URL.
func newTestDBURL(t *testing.T) string {
	t.Helper()
	adminDSN := os.Getenv("TEST_DB_URL")
	if adminDSN == "" {
		t.Skip("TEST_DB_URL not set; run store tests in Docker against the compose Postgres")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatalf("rand: %v", err)
	}
	dbName := "ss_test_" + hex.EncodeToString(suffix[:])

	admin, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+dbName); err != nil {
		_ = admin.Close(ctx)
		t.Fatalf("create database: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = admin.Exec(ctx, "DROP DATABASE "+dbName+" WITH (FORCE)")
		_ = admin.Close(ctx)
	})

	u, err := url.Parse(adminDSN)
	if err != nil {
		t.Fatalf("parse TEST_DB_URL: %v", err)
	}
	u.Path = "/" + dbName
	return u.String()
}

func mustCreateStream(t *testing.T, st *store.Store, name, path string) store.Stream {
	t.Helper()
	s, err := st.CreateStream(context.Background(), name, path, path, "pw-"+path, "device")
	if err != nil {
		t.Fatalf("CreateStream(%s): %v", name, err)
	}
	return s
}

func TestTeamCRUD(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	team, err := st.CreateTeam(ctx, "Team A")
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	if team.ID == "" || team.Name != "Team A" || team.CreatedAt.IsZero() {
		t.Fatalf("team = %+v", team)
	}

	// Duplicate name → ErrConflict.
	if _, err := st.CreateTeam(ctx, "Team A"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate CreateTeam err = %v, want ErrConflict", err)
	}

	got, found, err := st.GetTeam(ctx, team.ID)
	if err != nil || !found || got.ID != team.ID || got.Name != "Team A" {
		t.Fatalf("GetTeam = %+v found=%v err=%v", got, found, err)
	}

	teams, err := st.ListTeams(ctx)
	if err != nil || len(teams) != 1 || teams[0].MemberCount != 0 || teams[0].StreamCount != 0 {
		t.Fatalf("ListTeams = %+v err=%v", teams, err)
	}

	ok, err := st.DeleteTeam(ctx, team.ID)
	if err != nil || !ok {
		t.Fatalf("DeleteTeam = %v err=%v", ok, err)
	}
	ok, err = st.DeleteTeam(ctx, team.ID)
	if err != nil || ok {
		t.Fatalf("DeleteTeam again = %v err=%v, want false", ok, err)
	}
	if _, found, _ := st.GetTeam(ctx, team.ID); found {
		t.Fatal("team still present after delete")
	}
}

func TestTeamMembership(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	team, err := st.CreateTeam(ctx, "Team A")
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}

	// Idempotent add.
	for i := 0; i < 2; i++ {
		if err := st.AddTeamMember(ctx, team.ID, "user-1", "member", "test-admin"); err != nil {
			t.Fatalf("AddTeamMember (try %d): %v", i, err)
		}
	}
	if err := st.AddTeamMember(ctx, team.ID, "user-2", "member", "test-admin"); err != nil {
		t.Fatalf("AddTeamMember user-2: %v", err)
	}
	// Missing team → ErrTeamNotFound.
	if err := st.AddTeamMember(ctx, "99999999-9999-9999-9999-999999999999", "user-1", "member", "test-admin"); !errors.Is(err, store.ErrTeamNotFound) {
		t.Fatalf("AddTeamMember missing team err = %v, want ErrTeamNotFound", err)
	}

	members, err := st.ListTeamMembers(ctx, team.ID)
	if err != nil || len(members) != 2 {
		t.Fatalf("ListTeamMembers = %+v err=%v", members, err)
	}

	if ok, err := st.IsTeamMember(ctx, team.ID, "user-1"); err != nil || !ok {
		t.Fatalf("IsTeamMember(user-1) = %v err=%v, want true", ok, err)
	}
	if ok, err := st.IsTeamMember(ctx, team.ID, "stranger"); err != nil || ok {
		t.Fatalf("IsTeamMember(stranger) = %v err=%v, want false", ok, err)
	}

	// ListTeamsForUser.
	userTeams, err := st.ListTeamsForUser(ctx, "user-1")
	if err != nil || len(userTeams) != 1 || userTeams[0].ID != team.ID {
		t.Fatalf("ListTeamsForUser = %+v err=%v", userTeams, err)
	}
	if userTeams, err := st.ListTeamsForUser(ctx, "stranger"); err != nil || len(userTeams) != 0 {
		t.Fatalf("ListTeamsForUser(stranger) = %+v err=%v", userTeams, err)
	}

	// Counts reflect membership.
	teams, err := st.ListTeams(ctx)
	if err != nil || len(teams) != 1 || teams[0].MemberCount != 2 {
		t.Fatalf("ListTeams = %+v err=%v", teams, err)
	}

	// Remove (idempotent).
	for i := 0; i < 2; i++ {
		if err := st.RemoveTeamMember(ctx, team.ID, "user-2"); err != nil {
			t.Fatalf("RemoveTeamMember (try %d): %v", i, err)
		}
	}
	if ok, _ := st.IsTeamMember(ctx, team.ID, "user-2"); ok {
		t.Fatal("user-2 still a member after removal")
	}

	// Deleting the team cascades memberships.
	if _, err := st.DeleteTeam(ctx, team.ID); err != nil {
		t.Fatalf("DeleteTeam: %v", err)
	}
	if userTeams, _ := st.ListTeamsForUser(ctx, "user-1"); len(userTeams) != 0 {
		t.Fatalf("membership survived team deletion: %+v", userTeams)
	}
}

func TestStreamTeamAssignment(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	team, err := st.CreateTeam(ctx, "Team A")
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	stream := mustCreateStream(t, st, "Desk 1", "s-aaa111")
	if stream.TeamID != nil {
		t.Fatalf("new stream must be unassigned, got %v", *stream.TeamID)
	}

	// Assign.
	updated, ref, found, err := st.SetStreamTeam(ctx, stream.ID, &team.ID)
	if err != nil || !found {
		t.Fatalf("SetStreamTeam: found=%v err=%v", found, err)
	}
	if updated.TeamID == nil || *updated.TeamID != team.ID || ref == nil || ref.Name != "Team A" {
		t.Fatalf("assigned stream = %+v ref=%+v", updated, ref)
	}
	got, _, err := st.GetStreamByID(ctx, stream.ID)
	if err != nil || got.TeamID == nil || *got.TeamID != team.ID {
		t.Fatalf("GetStreamByID after assign = %+v err=%v", got, err)
	}

	// Team detail helpers.
	teamStreams, err := st.ListTeamStreams(ctx, team.ID)
	if err != nil || len(teamStreams) != 1 || teamStreams[0].ID != stream.ID {
		t.Fatalf("ListTeamStreams = %+v err=%v", teamStreams, err)
	}
	teams, err := st.ListTeams(ctx)
	if err != nil || teams[0].StreamCount != 1 {
		t.Fatalf("ListTeams stream count = %+v err=%v", teams, err)
	}

	// Missing team → ErrTeamNotFound.
	missing := "99999999-9999-9999-9999-999999999999"
	if _, _, _, err := st.SetStreamTeam(ctx, stream.ID, &missing); !errors.Is(err, store.ErrTeamNotFound) {
		t.Fatalf("SetStreamTeam missing team err = %v, want ErrTeamNotFound", err)
	}
	// Missing stream → found=false.
	if _, _, found, err := st.SetStreamTeam(ctx, missing, &team.ID); err != nil || found {
		t.Fatalf("SetStreamTeam missing stream: found=%v err=%v", found, err)
	}

	// Unassign.
	updated, ref, found, err = st.SetStreamTeam(ctx, stream.ID, nil)
	if err != nil || !found || updated.TeamID != nil || ref != nil {
		t.Fatalf("unassign = %+v ref=%+v found=%v err=%v", updated, ref, found, err)
	}

	// ON DELETE SET NULL: deleting the team unassigns, not deletes, streams.
	if _, _, _, err := st.SetStreamTeam(ctx, stream.ID, &team.ID); err != nil {
		t.Fatalf("re-assign: %v", err)
	}
	if _, err := st.DeleteTeam(ctx, team.ID); err != nil {
		t.Fatalf("DeleteTeam: %v", err)
	}
	got, found2, err := st.GetStreamByID(ctx, stream.ID)
	if err != nil || !found2 || got.TeamID != nil {
		t.Fatalf("stream after team delete = %+v found=%v err=%v", got, found2, err)
	}
}

func TestCreateTeamStream(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	team, err := st.CreateTeam(ctx, "Team A")
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}

	s, err := st.CreateTeamStream(ctx, "Desk 1", "s-lead111", "s-lead111", "pw-lead111", "device", team.ID, 0)
	if err != nil {
		t.Fatalf("CreateTeamStream: %v", err)
	}
	if s.ID == "" || s.Name != "Desk 1" || s.Path != "s-lead111" || s.Kind != "device" {
		t.Fatalf("stream = %+v", s)
	}
	if s.TeamID == nil || *s.TeamID != team.ID {
		t.Fatalf("stream team_id = %v, want %s", s.TeamID, team.ID)
	}
	got, found, err := st.GetStreamByID(ctx, s.ID)
	if err != nil || !found || got.TeamID == nil || *got.TeamID != team.ID {
		t.Fatalf("GetStreamByID after CreateTeamStream = %+v found=%v err=%v", got, found, err)
	}
	teamStreams, err := st.ListTeamStreams(ctx, team.ID)
	if err != nil || len(teamStreams) != 1 || teamStreams[0].ID != s.ID {
		t.Fatalf("ListTeamStreams = %+v err=%v", teamStreams, err)
	}

	// Duplicate path → ErrConflict.
	if _, err := st.CreateTeamStream(ctx, "Desk 2", "s-lead111", "s-lead111", "pw2", "device", team.ID, 0); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate path err = %v, want ErrConflict", err)
	}

	// Missing team → ErrTeamNotFound.
	missing := "99999999-9999-9999-9999-999999999999"
	if _, err := st.CreateTeamStream(ctx, "Desk 3", "s-lead222", "s-lead222", "pw3", "device", missing, 0); !errors.Is(err, store.ErrTeamNotFound) {
		t.Fatalf("missing team err = %v, want ErrTeamNotFound", err)
	}
}

func TestVisibilityQueries(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	teamA, _ := st.CreateTeam(ctx, "Team A")
	teamB, _ := st.CreateTeam(ctx, "Team B")

	sA := mustCreateStream(t, st, "Desk A", "s-aaa111")
	sB := mustCreateStream(t, st, "Desk B", "s-bbb222")
	mustCreateStream(t, st, "No team", "s-ccc333") // stays unassigned

	if _, _, _, err := st.SetStreamTeam(ctx, sA.ID, &teamA.ID); err != nil {
		t.Fatalf("assign A: %v", err)
	}
	if _, _, _, err := st.SetStreamTeam(ctx, sB.ID, &teamB.ID); err != nil {
		t.Fatalf("assign B: %v", err)
	}
	if err := st.AddTeamMember(ctx, teamA.ID, "member-1", "member", "test-admin"); err != nil {
		t.Fatalf("add member: %v", err)
	}

	// Member sees only own-team streams; null-team streams are excluded.
	visible, err := st.ListStreamsForUser(ctx, "member-1")
	if err != nil {
		t.Fatalf("ListStreamsForUser: %v", err)
	}
	if len(visible) != 1 || visible[0].ID != sA.ID {
		t.Fatalf("member-1 sees %+v, want only stream A", visible)
	}
	if visible[0].Team == nil || visible[0].Team.Name != "Team A" {
		t.Fatalf("team ref = %+v", visible[0].Team)
	}

	// Stranger sees nothing.
	if visible, err := st.ListStreamsForUser(ctx, "stranger"); err != nil || len(visible) != 0 {
		t.Fatalf("stranger sees %+v err=%v", visible, err)
	}

	// Admin listing returns everything incl. team refs.
	all, err := st.ListStreams(ctx)
	if err != nil || len(all) != 3 {
		t.Fatalf("ListStreams = %d err=%v, want 3", len(all), err)
	}
	var withTeam, withoutTeam int
	for _, sw := range all {
		if sw.Team != nil {
			withTeam++
		} else {
			withoutTeam++
		}
	}
	if withTeam != 2 || withoutTeam != 1 {
		t.Fatalf("team refs: with=%d without=%d", withTeam, withoutTeam)
	}
}

func TestTeamMembersDetailedAndRoles(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	team, err := st.CreateTeam(ctx, "Team A")
	if err != nil {
		t.Fatalf("team: %v", err)
	}
	if err := st.UpsertUsers(ctx, []store.User{{Sub: "u-1", DisplayName: "Anna", Email: "a@x", State: "active"}}, true); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if err := st.AddTeamMember(ctx, team.ID, "u-1", "lead", "admin-1"); err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := st.AddTeamMember(ctx, team.ID, "ghost-1", "member", "admin-1"); err != nil {
		t.Fatalf("add ghost: %v", err)
	}
	// Idempotent re-add keeps the original role.
	if err := st.AddTeamMember(ctx, team.ID, "u-1", "member", "admin-2"); err != nil {
		t.Fatalf("re-add: %v", err)
	}

	got, err := st.ListTeamMembersDetailed(ctx, team.ID)
	if err != nil || len(got) != 2 {
		t.Fatalf("detailed = %+v err %v", got, err)
	}
	m := got[0] // added first
	if m.UserSub != "u-1" || m.Role != "lead" || m.AddedBy != "admin-1" || m.AddedAt.IsZero() {
		t.Fatalf("member = %+v", m)
	}
	if m.DisplayName != "Anna" || m.Email != "a@x" || m.State != "active" {
		t.Fatalf("cache join = %+v", m)
	}
	if got[1].UserSub != "ghost-1" || got[1].State != "" || got[1].DisplayName != "" {
		t.Fatalf("ghost = %+v", got[1])
	}

	// ListTeamsForUser now carries the role.
	teams, err := st.ListTeamsForUser(ctx, "u-1")
	if err != nil || len(teams) != 1 || teams[0].Role != "lead" || teams[0].Name != "Team A" {
		t.Fatalf("teams for user = %+v err %v", teams, err)
	}
}

func TestRenameTeam(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	a, _ := st.CreateTeam(ctx, "Team A")
	if _, err := st.CreateTeam(ctx, "Team B"); err != nil {
		t.Fatalf("team b: %v", err)
	}

	got, found, err := st.RenameTeam(ctx, a.ID, "Team A2")
	if err != nil || !found || got.Name != "Team A2" {
		t.Fatalf("rename = %+v found=%v err=%v", got, found, err)
	}
	if _, _, err := st.RenameTeam(ctx, a.ID, "Team B"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("dup rename err = %v, want ErrConflict", err)
	}
	if _, found, err := st.RenameTeam(ctx, "99999999-9999-9999-9999-999999999999", "X"); err != nil || found {
		t.Fatalf("missing team: found=%v err=%v", found, err)
	}
}

func TestMemberRoles(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	team, _ := st.CreateTeam(ctx, "Team R")
	if err := st.AddTeamMember(ctx, team.ID, "u-lead", "lead", "adm"); err != nil {
		t.Fatalf("add lead: %v", err)
	}
	if err := st.AddTeamMember(ctx, team.ID, "u-mem", "member", "adm"); err != nil {
		t.Fatalf("add member: %v", err)
	}

	role, found, err := st.GetTeamMemberRole(ctx, team.ID, "u-lead")
	if err != nil || !found || role != "lead" {
		t.Fatalf("lead role = %q/%v err %v", role, found, err)
	}
	if _, found, _ = st.GetTeamMemberRole(ctx, team.ID, "ghost"); found {
		t.Fatal("ghost must not be found")
	}

	if ok, err := st.IsLeadOfAnyTeam(ctx, "u-lead"); err != nil || !ok {
		t.Fatalf("is lead = %v err %v", ok, err)
	}
	if ok, _ := st.IsLeadOfAnyTeam(ctx, "u-mem"); ok {
		t.Fatal("member is not a lead")
	}

	if found, err := st.SetTeamMemberRole(ctx, team.ID, "u-mem", "lead"); err != nil || !found {
		t.Fatalf("set role: %v %v", found, err)
	}
	if role, _, _ = st.GetTeamMemberRole(ctx, team.ID, "u-mem"); role != "lead" {
		t.Fatalf("after set = %q", role)
	}
	if found, _ := st.SetTeamMemberRole(ctx, team.ID, "ghost", "lead"); found {
		t.Fatal("set on ghost must be found=false")
	}
}
