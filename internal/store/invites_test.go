package store_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

func tokenOf(ch string) string { return strings.Repeat(ch, 43) }

func TestOrgInviteCreateGetList(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	exp := time.Now().Add(24 * time.Hour)

	inv, err := st.CreateOrgInvite(ctx, tokenOf("a"), "Company X", "adm-1", exp)
	if err != nil {
		t.Fatalf("CreateOrgInvite: %v", err)
	}
	if inv.ID == "" || inv.Token != tokenOf("a") || inv.Note != "Company X" || inv.CreatedBy != "adm-1" ||
		inv.Status != "pending" || inv.CreatedAt.IsZero() || !inv.ExpiresAt.Equal(exp.Truncate(time.Microsecond)) {
		t.Fatalf("inv = %+v", inv)
	}

	// Same token twice → ErrConflict.
	if _, err := st.CreateOrgInvite(ctx, tokenOf("a"), "", "adm-1", exp); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("dup token err = %v, want ErrConflict", err)
	}

	got, err := st.GetOrgInviteByToken(ctx, tokenOf("a"))
	if err != nil || got.ID != inv.ID || got.Status != "pending" {
		t.Fatalf("GetOrgInviteByToken = %+v err=%v", got, err)
	}
	if _, err := st.GetOrgInviteByToken(ctx, tokenOf("z")); !errors.Is(err, store.ErrInviteNotFound) {
		t.Fatalf("unknown token err = %v", err)
	}

	// created_by_name comes from the users cache.
	if err := st.UpsertUsers(ctx, []store.User{{Sub: "adm-1", DisplayName: "First Admin", State: "active"}}, false); err != nil {
		t.Fatalf("UpsertUsers: %v", err)
	}
	// An already-expired invite lists as expired; newest first.
	if _, err := st.CreateOrgInvite(ctx, tokenOf("b"), "old", "adm-1", time.Now().Add(-time.Minute)); err != nil {
		t.Fatalf("CreateOrgInvite expired: %v", err)
	}
	// The value CreateOrgInvite itself returns already carries the joined
	// created_by_name (not just Get/List afterward).
	created, err := st.CreateOrgInvite(ctx, tokenOf("c"), "with name", "adm-1", exp)
	if err != nil {
		t.Fatalf("CreateOrgInvite named: %v", err)
	}
	if created.CreatedByName != "First Admin" || created.Status != "pending" {
		t.Fatalf("created = %+v", created)
	}
	list, err := st.ListOrgInvites(ctx, 10)
	if err != nil || len(list) != 3 {
		t.Fatalf("ListOrgInvites = %+v err=%v", list, err)
	}
	if list[0].Note != "with name" || list[0].Status != "pending" ||
		list[1].Note != "old" || list[1].Status != "expired" ||
		list[2].Note != "Company X" || list[2].Status != "pending" {
		t.Fatalf("order/status = %+v", list)
	}
	if list[0].CreatedByName != "First Admin" || list[1].CreatedByName != "First Admin" {
		t.Fatalf("created_by_name = %+v", list)
	}
	if list, _ = st.ListOrgInvites(ctx, 1); len(list) != 1 {
		t.Fatalf("limit ignored: %d", len(list))
	}
}

func TestOrgInviteRevoke(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	inv, _ := st.CreateOrgInvite(ctx, tokenOf("a"), "", "adm-1", time.Now().Add(time.Hour))

	rev, err := st.RevokeOrgInvite(ctx, inv.ID)
	if err != nil || rev.Status != "revoked" || rev.RevokedAt == nil {
		t.Fatalf("RevokeOrgInvite = %+v err=%v", rev, err)
	}
	if _, err := st.RevokeOrgInvite(ctx, inv.ID); !errors.Is(err, store.ErrInviteRevoked) {
		t.Fatalf("second revoke err = %v", err)
	}
	if _, err := st.RevokeOrgInvite(ctx, "99999999-9999-9999-9999-999999999999"); !errors.Is(err, store.ErrInviteNotFound) {
		t.Fatalf("unknown id err = %v", err)
	}
	old, _ := st.CreateOrgInvite(ctx, tokenOf("b"), "", "adm-1", time.Now().Add(-time.Minute))
	if _, err := st.RevokeOrgInvite(ctx, old.ID); !errors.Is(err, store.ErrInviteExpired) {
		t.Fatalf("revoke expired err = %v", err)
	}
	if got, _ := st.GetOrgInviteByToken(ctx, tokenOf("a")); got.Status != "revoked" {
		t.Fatalf("status after revoke = %q", got.Status)
	}
}

func TestInviteStatusHelpers(t *testing.T) {
	now := time.Now()
	past, future := now.Add(-time.Second), now.Add(time.Second)
	cases := []struct {
		inv  store.OrgInvite
		want string
	}{
		{store.OrgInvite{ExpiresAt: future}, "pending"},
		{store.OrgInvite{ExpiresAt: past}, "expired"},
		{store.OrgInvite{ExpiresAt: future, RevokedAt: &past}, "revoked"},
		{store.OrgInvite{ExpiresAt: past, RevokedAt: &past}, "revoked"},
		{store.OrgInvite{ExpiresAt: past, RevokedAt: &past, UsedAt: &past}, "used"},
	}
	for _, c := range cases {
		if got := store.InviteStatus(c.inv, now); got != c.want {
			t.Fatalf("InviteStatus(%+v) = %q, want %q", c.inv, got, c.want)
		}
	}
	if store.InviteStatusErr("pending") != nil || !errors.Is(store.InviteStatusErr("used"), store.ErrInviteUsed) ||
		!errors.Is(store.InviteStatusErr("expired"), store.ErrInviteExpired) ||
		!errors.Is(store.InviteStatusErr("revoked"), store.ErrInviteRevoked) {
		t.Fatal("InviteStatusErr mapping")
	}
}

func TestRedeemOrgInviteHappyPath(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	inv, _ := st.CreateOrgInvite(ctx, tokenOf("a"), "Company X", "adm-1", time.Now().Add(time.Hour))

	calls := 0
	used, team, err := st.RedeemOrgInvite(ctx, tokenOf("a"), "New Team", "#3b82f6",
		func(context.Context) (string, error) { calls++; return "new-sub", nil })
	if err != nil {
		t.Fatalf("RedeemOrgInvite: %v", err)
	}
	if calls != 1 || team.ID == "" || team.Name != "New Team" || team.Color != "#3b82f6" {
		t.Fatalf("calls=%d team=%+v", calls, team)
	}
	if used.ID != inv.ID || used.Status != "used" || used.UsedAt == nil || used.UsedBySub != "new-sub" ||
		used.TeamID != team.ID || used.TeamName != "New Team" {
		t.Fatalf("used = %+v", used)
	}

	// Lead membership, added_by = the admin who issued the invite.
	role, found, _ := st.GetTeamMemberRole(ctx, team.ID, "new-sub")
	if !found || role != "lead" {
		t.Fatalf("role = %q found=%v", role, found)
	}
	members, _ := st.ListTeamMembersDetailed(ctx, team.ID)
	if len(members) != 1 || members[0].AddedBy != "adm-1" {
		t.Fatalf("members = %+v", members)
	}
	// Persisted, not just returned.
	got, _ := st.GetOrgInviteByToken(ctx, tokenOf("a"))
	if got.Status != "used" || got.TeamID != team.ID || got.TeamName != "New Team" {
		t.Fatalf("persisted = %+v", got)
	}
}

func TestRedeemOrgInviteDoubleUse(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	st.CreateOrgInvite(ctx, tokenOf("a"), "", "adm-1", time.Now().Add(time.Hour)) //nolint:errcheck
	ok := func(context.Context) (string, error) { return "s1", nil }
	if _, _, err := st.RedeemOrgInvite(ctx, tokenOf("a"), "T1", "#ef4444", ok); err != nil {
		t.Fatalf("first: %v", err)
	}
	if _, _, err := st.RedeemOrgInvite(ctx, tokenOf("a"), "T2", "#ef4444", ok); !errors.Is(err, store.ErrInviteUsed) {
		t.Fatalf("second err = %v, want ErrInviteUsed", err)
	}
	teams, _ := st.ListTeams(ctx)
	if len(teams) != 1 {
		t.Fatalf("teams = %d, want 1", len(teams))
	}
}

func TestRedeemOrgInviteNotPending(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	never := func(context.Context) (string, error) { t.Fatal("register must not be called"); return "", nil }

	if _, _, err := st.RedeemOrgInvite(ctx, tokenOf("z"), "T", "#ef4444", never); !errors.Is(err, store.ErrInviteNotFound) {
		t.Fatalf("unknown err = %v", err)
	}
	st.CreateOrgInvite(ctx, tokenOf("e"), "", "adm-1", time.Now().Add(-time.Minute)) //nolint:errcheck
	if _, _, err := st.RedeemOrgInvite(ctx, tokenOf("e"), "T", "#ef4444", never); !errors.Is(err, store.ErrInviteExpired) {
		t.Fatalf("expired err = %v", err)
	}
	rv, _ := st.CreateOrgInvite(ctx, tokenOf("r"), "", "adm-1", time.Now().Add(time.Hour))
	st.RevokeOrgInvite(ctx, rv.ID) //nolint:errcheck
	if _, _, err := st.RedeemOrgInvite(ctx, tokenOf("r"), "T", "#ef4444", never); !errors.Is(err, store.ErrInviteRevoked) {
		t.Fatalf("revoked err = %v", err)
	}
	if teams, _ := st.ListTeams(ctx); len(teams) != 0 {
		t.Fatalf("no team may exist: %+v", teams)
	}
}

func TestRedeemOrgInviteTeamConflict(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	if _, err := st.CreateTeam(ctx, "Taken"); err != nil {
		t.Fatal(err)
	}
	st.CreateOrgInvite(ctx, tokenOf("a"), "", "adm-1", time.Now().Add(time.Hour)) //nolint:errcheck
	calls := 0
	_, _, err := st.RedeemOrgInvite(ctx, tokenOf("a"), "Taken", "#ef4444",
		func(context.Context) (string, error) { calls++; return "s", nil })
	if !errors.Is(err, store.ErrConflict) || calls != 0 {
		t.Fatalf("err = %v calls=%d, want ErrConflict and no register call", err, calls)
	}
	if got, _ := st.GetOrgInviteByToken(ctx, tokenOf("a")); got.Status != "pending" {
		t.Fatalf("invite must stay pending, got %q", got.Status)
	}
}

func TestRedeemOrgInviteRegisterFailureRollsBack(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	st.CreateOrgInvite(ctx, tokenOf("a"), "", "adm-1", time.Now().Add(time.Hour)) //nolint:errcheck
	boom := errors.New("zitadel says no")
	_, _, err := st.RedeemOrgInvite(ctx, tokenOf("a"), "Newman", "#ef4444",
		func(context.Context) (string, error) { return "", boom })
	if !errors.Is(err, store.ErrRegister) || !errors.Is(err, boom) {
		t.Fatalf("err = %v, want ErrRegister wrapping boom", err)
	}
	if teams, _ := st.ListTeams(ctx); len(teams) != 0 {
		t.Fatalf("team must be rolled back: %+v", teams)
	}
	if got, _ := st.GetOrgInviteByToken(ctx, tokenOf("a")); got.Status != "pending" {
		t.Fatalf("invite must stay pending, got %q", got.Status)
	}
}

func TestRedeemOrgInviteCanceledAfterRegister(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	st.CreateOrgInvite(ctx, tokenOf("a"), "", "adm-1", time.Now().Add(time.Hour)) //nolint:errcheck
	cctx, cancel := context.WithCancel(ctx)
	_, _, err := st.RedeemOrgInvite(cctx, tokenOf("a"), "Newman", "#ef4444",
		func(context.Context) (string, error) { cancel(); return "orphan-sub", nil })
	var oe *store.OrphanAccountError
	if !errors.As(err, &oe) || oe.Sub != "orphan-sub" {
		t.Fatalf("err = %v, want OrphanAccountError{Sub: orphan-sub}", err)
	}
	if got, _ := st.GetOrgInviteByToken(ctx, tokenOf("a")); got.Status != "pending" {
		t.Fatalf("invite must stay pending, got %q", got.Status)
	}
}

func TestOrgInviteTeamDeleted(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	st.CreateOrgInvite(ctx, tokenOf("a"), "", "adm-1", time.Now().Add(time.Hour)) //nolint:errcheck
	_, team, err := st.RedeemOrgInvite(ctx, tokenOf("a"), "Vanishing", "#ef4444",
		func(context.Context) (string, error) { return "s", nil })
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := st.DeleteTeam(ctx, team.ID); !ok {
		t.Fatal("delete team")
	}
	got, err := st.GetOrgInviteByToken(ctx, tokenOf("a"))
	if err != nil || got.Status != "used" || got.TeamID != "" || got.TeamName != "" {
		t.Fatalf("after team delete = %+v err=%v", got, err)
	}
}

// Pending invitations are redeemed by their token's hash, so they stay
// valid after a PLAYBACK_SECRET change (only the panel's copy of the link is
// lost). docs/self-hosting.md gives the command that revokes every pending
// invitation at once; this runs that exact SQL.
func TestPendingInvitesSurviveSecretChangeUntilBulkRevoke(t *testing.T) {
	dsn := newTestDBURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	before, err := store.New(ctx, dsn, testCredentialSecret)
	if err != nil {
		t.Fatal(err)
	}
	ok := func(context.Context) (string, error) { return "s-used", nil }
	pending, _ := before.CreateOrgInvite(ctx, tokenOf("p"), "", "adm-1", time.Now().Add(time.Hour))
	before.CreateOrgInvite(ctx, tokenOf("q"), "", "adm-1", time.Now().Add(time.Hour)) //nolint:errcheck
	before.CreateOrgInvite(ctx, tokenOf("u"), "", "adm-1", time.Now().Add(time.Hour)) //nolint:errcheck
	if _, _, err := before.RedeemOrgInvite(ctx, tokenOf("u"), "Used", "#ef4444", ok); err != nil {
		t.Fatal(err)
	}
	before.CreateOrgInvite(ctx, tokenOf("e"), "", "adm-1", time.Now().Add(-time.Minute)) //nolint:errcheck
	revoked, _ := before.CreateOrgInvite(ctx, tokenOf("r"), "", "adm-1", time.Now().Add(time.Hour))
	rv, err := before.RevokeOrgInvite(ctx, revoked.ID)
	if err != nil {
		t.Fatal(err)
	}
	before.Close()

	st, err := store.New(ctx, dsn, testCredentialSecret+"-changed")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	got, err := st.GetOrgInviteByToken(ctx, tokenOf("p"))
	if err != nil || got.ID != pending.ID || got.Status != "pending" || got.Token != "" {
		t.Fatalf("pending invite after the secret change = %+v, err %v; want pending, link unreadable", got, err)
	}
	if _, _, err := st.RedeemOrgInvite(ctx, tokenOf("q"), "Q", "#ef4444", func(context.Context) (string, error) { return "s-q", nil }); err != nil {
		t.Fatalf("redeeming a pending invite after the secret change: %v", err)
	}

	doc, err := os.ReadFile("../../docs/self-hosting.md")
	if err != nil {
		t.Fatal(err)
	}
	const bulkRevoke = "UPDATE org_invites SET revoked_at = now() WHERE used_at IS NULL AND revoked_at IS NULL AND expires_at > now()"
	if !strings.Contains(string(doc), `-v ON_ERROR_STOP=1 -c "`+bulkRevoke+`"`) {
		t.Fatalf("docs/self-hosting.md lacks the bulk revoke command with %q", bulkRevoke)
	}
	tag, err := st.PoolForTest().Exec(ctx, bulkRevoke)
	if err != nil || tag.String() != "UPDATE 1" {
		t.Fatalf("bulk revoke: %q, err %v; want UPDATE 1", tag.String(), err)
	}
	never := func(context.Context) (string, error) { t.Fatal("register must not be called"); return "", nil }
	if _, _, err := st.RedeemOrgInvite(ctx, tokenOf("p"), "P", "#ef4444", never); !errors.Is(err, store.ErrInviteRevoked) {
		t.Fatalf("redeem after the bulk revoke: err = %v, want ErrInviteRevoked", err)
	}
	for tok, want := range map[string]string{"u": "used", "q": "used", "e": "expired", "r": "revoked"} {
		if got, err := st.GetOrgInviteByToken(ctx, tokenOf(tok)); err != nil || got.Status != want {
			t.Errorf("invite %s after the bulk revoke: %q, err %v; want %q", tok, got.Status, err, want)
		}
	}
	if got, _ := st.GetOrgInviteByToken(ctx, tokenOf("r")); got.RevokedAt == nil || !got.RevokedAt.Equal(*rv.RevokedAt) {
		t.Errorf("an invite revoked before keeps its revoked_at: %v, want %v", got.RevokedAt, rv.RevokedAt)
	}
}
