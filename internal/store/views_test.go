package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

func TestViewCRUDAndOrdering(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	s1 := mustCreateStream(t, st, "Desk 1", "s-aaa111")
	s2 := mustCreateStream(t, st, "Desk 2", "s-bbb222")
	s3 := mustCreateStream(t, st, "Desk 3", "s-ccc333")

	// Create preserves the slice order as position.
	v, err := st.CreateView(ctx, "user-1", "Wall", []string{s2.ID, s3.ID, s1.ID})
	if err != nil {
		t.Fatalf("CreateView: %v", err)
	}
	if v.ID == "" || v.OwnerSub != "user-1" || v.Name != "Wall" || v.CreatedAt.IsZero() {
		t.Fatalf("view = %+v", v)
	}

	streams, err := st.ListViewStreams(ctx, v.ID)
	if err != nil {
		t.Fatalf("ListViewStreams: %v", err)
	}
	if len(streams) != 3 || streams[0].ID != s2.ID || streams[1].ID != s3.ID || streams[2].ID != s1.ID {
		t.Fatalf("stream order = %+v", streams)
	}
	if streams[0].Name != "Desk 2" || streams[0].Path != "s-bbb222" || streams[0].TeamID != nil {
		t.Fatalf("stream fields = %+v", streams[0])
	}

	// List is owner-scoped and carries stream counts.
	views, err := st.ListViews(ctx, "user-1")
	if err != nil || len(views) != 1 || views[0].ID != v.ID || views[0].StreamCount != 3 {
		t.Fatalf("ListViews = %+v err=%v", views, err)
	}
	if views, err := st.ListViews(ctx, "user-2"); err != nil || len(views) != 0 {
		t.Fatalf("ListViews(user-2) = %+v err=%v", views, err)
	}

	// Get is owner-scoped.
	if got, found, err := st.GetView(ctx, v.ID, "user-1"); err != nil || !found || got.Name != "Wall" {
		t.Fatalf("GetView owner = %+v found=%v err=%v", got, found, err)
	}
	if _, found, err := st.GetView(ctx, v.ID, "user-2"); err != nil || found {
		t.Fatalf("GetView foreign owner: found=%v err=%v, want not found", found, err)
	}

	// Unknown stream in create → ErrStreamNotFound, nothing persisted.
	missing := "99999999-9999-9999-9999-999999999999"
	if _, err := st.CreateView(ctx, "user-1", "Broken", []string{s1.ID, missing}); !errors.Is(err, store.ErrStreamNotFound) {
		t.Fatalf("CreateView with missing stream err = %v, want ErrStreamNotFound", err)
	}
	if views, _ := st.ListViews(ctx, "user-1"); len(views) != 1 {
		t.Fatalf("failed create leaked a view: %+v", views)
	}

	// Update: rename only, then reorder streams, both owner-scoped.
	newName := "Wall 2"
	if found, err := st.UpdateView(ctx, v.ID, "user-2", &newName, nil); err != nil || found {
		t.Fatalf("UpdateView foreign owner: found=%v err=%v", found, err)
	}
	if found, err := st.UpdateView(ctx, v.ID, "user-1", &newName, nil); err != nil || !found {
		t.Fatalf("UpdateView rename: found=%v err=%v", found, err)
	}
	got, _, _ := st.GetView(ctx, v.ID, "user-1")
	if got.Name != "Wall 2" {
		t.Fatalf("name after rename = %q", got.Name)
	}
	if streams, _ := st.ListViewStreams(ctx, v.ID); len(streams) != 3 {
		t.Fatalf("rename must not touch streams, got %+v", streams)
	}

	if found, err := st.UpdateView(ctx, v.ID, "user-1", nil, []string{s1.ID, s2.ID}); err != nil || !found {
		t.Fatalf("UpdateView streams: found=%v err=%v", found, err)
	}
	streams, _ = st.ListViewStreams(ctx, v.ID)
	if len(streams) != 2 || streams[0].ID != s1.ID || streams[1].ID != s2.ID {
		t.Fatalf("streams after replace = %+v", streams)
	}
	if found, err := st.UpdateView(ctx, v.ID, "user-1", nil, []string{s1.ID, missing}); !errors.Is(err, store.ErrStreamNotFound) || found {
		t.Fatalf("UpdateView missing stream: found=%v err=%v", found, err)
	}
	// The failed update must not have clobbered the stream set (tx rollback).
	if streams, _ := st.ListViewStreams(ctx, v.ID); len(streams) != 2 {
		t.Fatalf("streams after failed update = %+v", streams)
	}

	// Delete is owner-scoped and idempotent-ish (second call reports false).
	if ok, err := st.DeleteView(ctx, v.ID, "user-2"); err != nil || ok {
		t.Fatalf("DeleteView foreign owner = %v err=%v", ok, err)
	}
	if ok, err := st.DeleteView(ctx, v.ID, "user-1"); err != nil || !ok {
		t.Fatalf("DeleteView = %v err=%v", ok, err)
	}
	if ok, err := st.DeleteView(ctx, v.ID, "user-1"); err != nil || ok {
		t.Fatalf("DeleteView again = %v err=%v", ok, err)
	}
	if streams, err := st.ListViewStreams(ctx, v.ID); err != nil || len(streams) != 0 {
		t.Fatalf("view_streams survived view delete: %+v err=%v", streams, err)
	}
}

func TestViewStreamDeleteCascade(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	s1 := mustCreateStream(t, st, "Desk 1", "s-aaa111")
	s2 := mustCreateStream(t, st, "Desk 2", "s-bbb222")

	v, err := st.CreateView(ctx, "user-1", "Wall", []string{s1.ID, s2.ID})
	if err != nil {
		t.Fatalf("CreateView: %v", err)
	}

	// Deleting a stream cascades out of the view; the view itself stays.
	if ok, err := st.DeleteStream(ctx, s1.ID); err != nil || !ok {
		t.Fatalf("DeleteStream = %v err=%v", ok, err)
	}
	streams, err := st.ListViewStreams(ctx, v.ID)
	if err != nil || len(streams) != 1 || streams[0].ID != s2.ID {
		t.Fatalf("view streams after stream delete = %+v err=%v", streams, err)
	}
	views, err := st.ListViews(ctx, "user-1")
	if err != nil || len(views) != 1 || views[0].StreamCount != 1 {
		t.Fatalf("ListViews after cascade = %+v err=%v", views, err)
	}

	// TeamID is exposed for accessibility checks.
	team, err := st.CreateTeam(ctx, "Team A")
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	if _, _, _, err := st.SetStreamTeam(ctx, s2.ID, &team.ID); err != nil {
		t.Fatalf("SetStreamTeam: %v", err)
	}
	streams, _ = st.ListViewStreams(ctx, v.ID)
	if len(streams) != 1 || streams[0].TeamID == nil || *streams[0].TeamID != team.ID {
		t.Fatalf("view stream team = %+v", streams)
	}
}

func TestViewSharing(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	s1 := mustCreateStream(t, st, "Desk 1", "s-aaa111")

	teamA, err := st.CreateTeam(ctx, "Team A")
	if err != nil {
		t.Fatalf("CreateTeam A: %v", err)
	}
	teamB, err := st.CreateTeam(ctx, "Team B")
	if err != nil {
		t.Fatalf("CreateTeam B: %v", err)
	}
	if err := st.AddTeamMember(ctx, teamA.ID, "member-1", "member", "test-admin"); err != nil {
		t.Fatalf("AddTeamMember A: %v", err)
	}
	if err := st.AddTeamMember(ctx, teamB.ID, "member-2", "member", "test-admin"); err != nil {
		t.Fatalf("AddTeamMember B: %v", err)
	}

	v, err := st.CreateView(ctx, "owner-1", "Wall", []string{s1.ID})
	if err != nil {
		t.Fatalf("CreateView: %v", err)
	}

	// No shares yet: not shared to anyone.
	if teams, err := st.ListViewTeams(ctx, v.ID); err != nil || len(teams) != 0 {
		t.Fatalf("ListViewTeams before sharing = %+v err=%v", teams, err)
	}
	if _, found, err := st.GetViewShared(ctx, v.ID, "member-1"); err != nil || found {
		t.Fatalf("GetViewShared before sharing: found=%v err=%v", found, err)
	}

	// Owner mismatch: SetViewTeams reports found=false and leaves the view
	// unshared.
	if found, err := st.SetViewTeams(ctx, v.ID, "not-the-owner", []string{teamA.ID}, "not-the-owner"); err != nil || found {
		t.Fatalf("SetViewTeams owner mismatch: found=%v err=%v", found, err)
	}
	if teams, _ := st.ListViewTeams(ctx, v.ID); len(teams) != 0 {
		t.Fatalf("owner mismatch must not have shared: %+v", teams)
	}

	// Share to team A.
	found, err := st.SetViewTeams(ctx, v.ID, "owner-1", []string{teamA.ID}, "owner-1")
	if err != nil || !found {
		t.Fatalf("SetViewTeams share A: found=%v err=%v", found, err)
	}
	teams, err := st.ListViewTeams(ctx, v.ID)
	if err != nil || len(teams) != 1 || teams[0].ID != teamA.ID || teams[0].Name != "Team A" {
		t.Fatalf("ListViewTeams after share A = %+v err=%v", teams, err)
	}

	// GetViewShared: positive for a member of a sharing team, negative for a
	// non-member, negative for the owner themself (owner uses GetView).
	got, found, err := st.GetViewShared(ctx, v.ID, "member-1")
	if err != nil || !found || got.ID != v.ID || got.Name != "Wall" {
		t.Fatalf("GetViewShared member-1 = %+v found=%v err=%v", got, found, err)
	}
	if _, found, err := st.GetViewShared(ctx, v.ID, "member-2"); err != nil || found {
		t.Fatalf("GetViewShared non-member: found=%v err=%v", found, err)
	}
	if _, found, err := st.GetViewShared(ctx, v.ID, "owner-1"); err != nil || found {
		t.Fatalf("GetViewShared owner-self: found=%v err=%v, want not found", found, err)
	}

	// Replace-set: sharing to team B instead drops team A.
	found, err = st.SetViewTeams(ctx, v.ID, "owner-1", []string{teamB.ID}, "owner-1")
	if err != nil || !found {
		t.Fatalf("SetViewTeams replace B: found=%v err=%v", found, err)
	}
	teams, _ = st.ListViewTeams(ctx, v.ID)
	if len(teams) != 1 || teams[0].ID != teamB.ID {
		t.Fatalf("ListViewTeams after replace B = %+v", teams)
	}
	if _, found, _ := st.GetViewShared(ctx, v.ID, "member-1"); found {
		t.Fatal("member-1 must have lost access after replace")
	}
	if _, found, _ := st.GetViewShared(ctx, v.ID, "member-2"); !found {
		t.Fatal("member-2 must have gained access after replace")
	}

	// Bad team id → ErrTeamNotFound, existing share set untouched (rollback).
	missingTeam := "99999999-9999-9999-9999-999999999999"
	if found, err := st.SetViewTeams(ctx, v.ID, "owner-1", []string{teamA.ID, missingTeam}, "owner-1"); !errors.Is(err, store.ErrTeamNotFound) || found {
		t.Fatalf("SetViewTeams bad team: found=%v err=%v, want ErrTeamNotFound", found, err)
	}
	teams, _ = st.ListViewTeams(ctx, v.ID)
	if len(teams) != 1 || teams[0].ID != teamB.ID {
		t.Fatalf("failed share must not have clobbered state: %+v", teams)
	}

	// Unshare-all: empty teamIDs is valid and clears every share.
	found, err = st.SetViewTeams(ctx, v.ID, "owner-1", []string{}, "owner-1")
	if err != nil || !found {
		t.Fatalf("SetViewTeams unshare-all: found=%v err=%v", found, err)
	}
	if teams, _ := st.ListViewTeams(ctx, v.ID); len(teams) != 0 {
		t.Fatalf("ListViewTeams after unshare-all = %+v", teams)
	}
	if _, found, _ := st.GetViewShared(ctx, v.ID, "member-2"); found {
		t.Fatal("member-2 must have lost access after unshare-all")
	}
}

func TestListSharedViews(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	s1 := mustCreateStream(t, st, "Desk 1", "s-aaa111")
	s2 := mustCreateStream(t, st, "Desk 2", "s-bbb222")

	teamA, err := st.CreateTeam(ctx, "Team A")
	if err != nil {
		t.Fatalf("CreateTeam A: %v", err)
	}
	teamB, err := st.CreateTeam(ctx, "Team B")
	if err != nil {
		t.Fatalf("CreateTeam B: %v", err)
	}
	if err := st.AddTeamMember(ctx, teamA.ID, "member-1", "member", "test-admin"); err != nil {
		t.Fatalf("AddTeamMember A: %v", err)
	}
	if err := st.AddTeamMember(ctx, teamB.ID, "member-1", "member", "test-admin"); err != nil {
		t.Fatalf("AddTeamMember B: %v", err)
	}
	if err := st.UpsertUsers(ctx, []store.User{{Sub: "owner-1", DisplayName: "Olive Owner", State: "active"}}, true); err != nil {
		t.Fatalf("UpsertUsers: %v", err)
	}

	// A view shared to BOTH of member-1's teams must appear once, with both
	// teams listed.
	vBoth, err := st.CreateView(ctx, "owner-1", "Shared", []string{s1.ID, s2.ID})
	if err != nil {
		t.Fatalf("CreateView vBoth: %v", err)
	}
	if _, err := st.SetViewTeams(ctx, vBoth.ID, "owner-1", []string{teamA.ID, teamB.ID}, "owner-1"); err != nil {
		t.Fatalf("SetViewTeams vBoth: %v", err)
	}

	// A view shared to a team member-1 does NOT belong to must not appear.
	teamC, err := st.CreateTeam(ctx, "Team C")
	if err != nil {
		t.Fatalf("CreateTeam C: %v", err)
	}
	vForeign, err := st.CreateView(ctx, "owner-1", "Foreign", []string{s1.ID})
	if err != nil {
		t.Fatalf("CreateView vForeign: %v", err)
	}
	if _, err := st.SetViewTeams(ctx, vForeign.ID, "owner-1", []string{teamC.ID}, "owner-1"); err != nil {
		t.Fatalf("SetViewTeams vForeign: %v", err)
	}

	// member-1's own view must never show up in their own shared list.
	vOwn, err := st.CreateView(ctx, "member-1", "Mine", []string{s1.ID})
	if err != nil {
		t.Fatalf("CreateView vOwn: %v", err)
	}
	if _, err := st.SetViewTeams(ctx, vOwn.ID, "member-1", []string{teamA.ID}, "member-1"); err != nil {
		t.Fatalf("SetViewTeams vOwn: %v", err)
	}

	shared, err := st.ListSharedViews(ctx, "member-1")
	if err != nil {
		t.Fatalf("ListSharedViews: %v", err)
	}
	if len(shared) != 1 {
		t.Fatalf("ListSharedViews = %+v, want exactly vBoth", shared)
	}
	got := shared[0]
	if got.ID != vBoth.ID || got.StreamCount != 2 || got.OwnerName != "Olive Owner" {
		t.Fatalf("shared view summary = %+v", got)
	}
	if len(got.Teams) != 2 {
		t.Fatalf("shared view teams = %+v, want both teamA and teamB", got.Teams)
	}
	gotIDs := map[string]bool{got.Teams[0].ID: true, got.Teams[1].ID: true}
	if !gotIDs[teamA.ID] || !gotIDs[teamB.ID] {
		t.Fatalf("shared view teams = %+v, want teamA+teamB", got.Teams)
	}

	// A user with no cache row: OwnerName falls back to ''.
	if err := st.AddTeamMember(ctx, teamA.ID, "member-3", "member", "test-admin"); err != nil {
		t.Fatalf("AddTeamMember member-3: %v", err)
	}
	vNoOwnerCache, err := st.CreateView(ctx, "ghost-owner", "Phantom", []string{s1.ID})
	if err != nil {
		t.Fatalf("CreateView vNoOwnerCache: %v", err)
	}
	if _, err := st.SetViewTeams(ctx, vNoOwnerCache.ID, "ghost-owner", []string{teamA.ID}, "ghost-owner"); err != nil {
		t.Fatalf("SetViewTeams vNoOwnerCache: %v", err)
	}
	shared, err = st.ListSharedViews(ctx, "member-3")
	if err != nil {
		t.Fatalf("ListSharedViews member-3: %v", err)
	}
	var ghostEntry *store.SharedViewSummary
	for i := range shared {
		if shared[i].ID == vNoOwnerCache.ID {
			ghostEntry = &shared[i]
		}
	}
	if ghostEntry == nil || ghostEntry.OwnerName != "" {
		t.Fatalf("ListSharedViews member-3 ghost entry = %+v, want OwnerName=''", ghostEntry)
	}
}
