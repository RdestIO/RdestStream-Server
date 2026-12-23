package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// rawColumn reads one credential column as stored.
func rawColumn(t *testing.T, pool *pgxpool.Pool, query, id string) string {
	t.Helper()
	var v string
	if err := pool.QueryRow(context.Background(), query, id).Scan(&v); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return v
}

// wantSealed fails unless the stored value is the encrypted form of plain.
func wantSealed(t *testing.T, what, stored, plain string) {
	t.Helper()
	if !strings.HasPrefix(stored, auth.SealedPrefix) || strings.Contains(stored, plain) {
		t.Fatalf("%s stored as %q, want an %q value without the plaintext", what, stored, auth.SealedPrefix)
	}
}

// Every write of a publish password or restream key stores ciphertext, and
// every method returning a stream gives the plaintext back.
func TestCredentialsStoredEncrypted(t *testing.T) {
	st := newTestStore(t)
	pool := st.PoolForTest()
	ctx := context.Background()
	const passA, passB, key = "AAAApublishPasswordAAAAA", "BBBBpublishPasswordBBBBB", "KKKKrestreamKeyKKKKKKKKK"

	a, err := st.CreateStream(ctx, "A", "s-aaaaaa", "s-aaaaaa", passA, "device")
	if err != nil || a.PublishPass != passA {
		t.Fatalf("CreateStream: %+v %v", a, err)
	}
	team, err := st.CreateTeam(ctx, "Team")
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.CreateTeamStream(ctx, "B", "s-bbbbbb", "s-bbbbbb", passB, "device", team.ID, 0)
	if err != nil || b.PublishPass != passB {
		t.Fatalf("CreateTeamStream: %+v %v", b, err)
	}
	const passQ = `SELECT publish_pass FROM streams WHERE id = $1::uuid`
	wantSealed(t, "CreateStream publish_pass", rawColumn(t, pool, passQ, a.ID), passA)
	wantSealed(t, "CreateTeamStream publish_pass", rawColumn(t, pool, passQ, b.ID), passB)

	check := func(name, got, want string) {
		t.Helper()
		if got != want {
			t.Fatalf("%s: publish password %q, want %q", name, got, want)
		}
	}
	if s, _, err := st.GetStreamByID(ctx, a.ID); err != nil {
		t.Fatal(err)
	} else {
		check("GetStreamByID", s.PublishPass, passA)
	}
	if s, _, err := st.GetStreamByPath(ctx, "s-bbbbbb"); err != nil {
		t.Fatal(err)
	} else {
		check("GetStreamByPath", s.PublishPass, passB)
	}
	all, err := st.ListStreams(ctx)
	if err != nil || len(all) != 2 {
		t.Fatalf("ListStreams: %d %v", len(all), err)
	}
	for _, s := range all {
		check("ListStreams "+s.Path, s.PublishPass, map[string]string{"s-aaaaaa": passA, "s-bbbbbb": passB}[s.Path])
	}
	if err := st.AddTeamMember(ctx, team.ID, "u-1", "member", "admin"); err != nil {
		t.Fatal(err)
	}
	mine, err := st.ListStreamsForUser(ctx, "u-1")
	if err != nil || len(mine) != 1 {
		t.Fatalf("ListStreamsForUser: %d %v", len(mine), err)
	}
	check("ListStreamsForUser", mine[0].PublishPass, passB)
	ts, err := st.ListTeamStreams(ctx, team.ID)
	if err != nil || len(ts) != 1 {
		t.Fatalf("ListTeamStreams: %d %v", len(ts), err)
	}
	check("ListTeamStreams", ts[0].PublishPass, passB)
	if s, _, _, err := st.SetStreamTeam(ctx, a.ID, &team.ID); err != nil {
		t.Fatal(err)
	} else {
		check("SetStreamTeam", s.PublishPass, passA)
	}
	if s, _, _, err := st.SetStreamComment(ctx, a.ID, "c"); err != nil {
		t.Fatal(err)
	} else {
		check("SetStreamComment", s.PublishPass, passA)
	}
	if s, _, _, err := st.SetStreamRecordEnabledCapped(ctx, a.ID, true, 0); err != nil {
		t.Fatal(err)
	} else {
		check("SetStreamRecordEnabledCapped", s.PublishPass, passA)
	}

	// Restream key: sealed when set, '' when disabled, plaintext on read.
	const keyQ = `SELECT restream_key FROM streams WHERE id = $1::uuid`
	if s, _, err := st.SetRestreamKey(ctx, a.ID, key); err != nil {
		t.Fatal(err)
	} else {
		check("SetRestreamKey", s.PublishPass, passA)
	}
	wantSealed(t, "restream_key", rawColumn(t, pool, keyQ, a.ID), key)
	if s, k, _, err := st.GetRestreamKey(ctx, a.ID); err != nil || k != key {
		t.Fatalf("GetRestreamKey: %q %v", k, err)
	} else {
		check("GetRestreamKey", s.PublishPass, passA)
	}
	if k, _, err := st.GetRestreamKeyByPath(ctx, "s-aaaaaa"); err != nil || k != key {
		t.Fatalf("GetRestreamKeyByPath: %q %v", k, err)
	}
	if _, _, err := st.SetRestreamKey(ctx, a.ID, ""); err != nil {
		t.Fatal(err)
	}
	if v := rawColumn(t, pool, keyQ, a.ID); v != "" {
		t.Fatalf("disabled restream_key stored as %q, want ''", v)
	}

	// Pairing rotates the password: the new one is sealed and returned in clear.
	mustCreatePin(t, st, a.ID, "123456", time.Now().Add(10*time.Minute))
	paired, err := st.RedeemPin(ctx, "123456", auth.HashToken("device-token-a"), "Phone")
	if err != nil {
		t.Fatalf("RedeemPin: %v", err)
	}
	if paired.PublishPass == passA || paired.PublishPass == "" || auth.IsSealed(paired.PublishPass) {
		t.Fatalf("RedeemPin returned %q, want a fresh plaintext password", paired.PublishPass)
	}
	wantSealed(t, "RedeemPin publish_pass", rawColumn(t, pool, passQ, a.ID), paired.PublishPass)
	if s, ok, err := st.TouchDeviceByTokenHash(ctx, auth.HashToken("device-token-a")); err != nil || !ok {
		t.Fatalf("TouchDeviceByTokenHash: %v %v", ok, err)
	} else {
		check("TouchDeviceByTokenHash", s.PublishPass, paired.PublishPass)
	}
	if da, ok, err := st.TouchDeviceAuth(ctx, auth.HashToken("device-token-a")); err != nil || !ok {
		t.Fatalf("TouchDeviceAuth: %v %v", ok, err)
	} else {
		check("TouchDeviceAuth", da.Stream.PublishPass, paired.PublishPass)
	}

	// Unpairing stores the new password sealed.
	if _, _, _, err := st.UnpairStreamDevice(ctx, a.ID, team.ID, "UUUUnewPasswordUUUUUUUUU"); err != nil {
		t.Fatalf("UnpairStreamDevice: %v", err)
	}
	wantSealed(t, "UnpairStreamDevice publish_pass", rawColumn(t, pool, passQ, a.ID), "UUUUnewPasswordUUUUUUUUU")
	if s, _, _ := st.GetStreamByID(ctx, a.ID); s.PublishPass != "UUUUnewPasswordUUUUUUUUU" {
		t.Fatalf("after UnpairStreamDevice: %q", s.PublishPass)
	}
	mustCreatePin(t, st, b.ID, "654321", time.Now().Add(10*time.Minute))
	if _, err := st.RedeemPin(ctx, "654321", auth.HashToken("device-token-b"), "Phone B"); err != nil {
		t.Fatal(err)
	}
	da, _, _ := st.TouchDeviceAuth(ctx, auth.HashToken("device-token-b"))
	if _, _, err := st.UnpairDevice(ctx, da.DeviceID, "VVVVnewPasswordVVVVVVVVV"); err != nil {
		t.Fatalf("UnpairDevice: %v", err)
	}
	wantSealed(t, "UnpairDevice publish_pass", rawColumn(t, pool, passQ, b.ID), "VVVVnewPasswordVVVVVVVVV")
}

// Invite tokens: sealed for redisplay, looked up by their SHA-256.
func TestInviteTokenStoredSealedAndHashed(t *testing.T) {
	st := newTestStore(t)
	pool := st.PoolForTest()
	ctx := context.Background()
	const token = "AAAAAAAAAAAAAAAAAAAAinviteTokenAAAAAAAAAAA"

	inv, err := st.CreateOrgInvite(ctx, token, "n", "admin", time.Now().Add(time.Hour))
	if err != nil || inv.Token != token {
		t.Fatalf("CreateOrgInvite: %+v %v", inv, err)
	}
	wantSealed(t, "org_invites.token", rawColumn(t, pool, `SELECT token FROM org_invites WHERE id = $1::uuid`, inv.ID), token)
	if h := rawColumn(t, pool, `SELECT token_hash FROM org_invites WHERE id = $1::uuid`, inv.ID); h != auth.HashToken(token) {
		t.Fatalf("token_hash = %q, want SHA-256 of the token", h)
	}
	list, err := st.ListOrgInvites(ctx, 10)
	if err != nil || len(list) != 1 || list[0].Token != token {
		t.Fatalf("ListOrgInvites: %+v %v", list, err)
	}
	got, err := st.GetOrgInviteByToken(ctx, token)
	if err != nil || got.ID != inv.ID || got.Token != token {
		t.Fatalf("GetOrgInviteByToken: %+v %v", got, err)
	}
	if _, err := st.GetOrgInviteByToken(ctx, rawColumn(t, pool, `SELECT token FROM org_invites WHERE id = $1::uuid`, inv.ID)); !errors.Is(err, store.ErrInviteNotFound) {
		t.Fatalf("lookup by the stored ciphertext: err = %v, want ErrInviteNotFound", err)
	}
	_, _, err = st.RedeemOrgInvite(ctx, token, "New team", "", func(context.Context) (string, error) { return "u-new", nil })
	if err != nil {
		t.Fatalf("RedeemOrgInvite: %v", err)
	}
}

// testCredentialSecret is the PLAYBACK_SECRET of every test store
// (newTestStore).
const testCredentialSecret = "test-playback-secret-0123456789abcdef"

// Rows an earlier release wrote in clear are converted in place at start:
// every credential keeps working, a second run changes nothing, and a
// half-converted database reads correctly before and after.
func TestConvertCredentialsInPlace(t *testing.T) {
	dsn := newTestDBURL(t)
	if err := store.MigrateToForTest(dsn, 38); err != nil {
		t.Fatalf("migrate to 38: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	seed, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	const (
		idA, idB, idC = "bbbbbbbb-0000-0000-0000-00000000000a", "bbbbbbbb-0000-0000-0000-00000000000b", "bbbbbbbb-0000-0000-0000-00000000000c"
		passA, keyA   = "legacyPublishPasswordAAA", "legacyRestreamKeyAAAAAAA"
		passB         = "legacyPublishPasswordBBB"
		token         = "legacyInviteTokenAAAAAAAAAAAAAAAAAAAAAAAAA"
	)
	for _, q := range []string{
		`INSERT INTO streams (id, name, path, publish_user, publish_pass, restream_key) VALUES ('` + idA + `', 'A', 's-aaaaaa', 's-aaaaaa', '` + passA + `', '` + keyA + `')`,
		`INSERT INTO streams (id, name, path, publish_user, publish_pass) VALUES ('` + idB + `', 'B', 's-bbbbbb', 's-bbbbbb', '` + passB + `')`,
		`INSERT INTO org_invites (token, note, created_by, expires_at) VALUES ('` + token + `', '', 'admin', now() + interval '1 day')`,
	} {
		if _, err := seed.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	seed.Close()

	st, err := store.New(ctx, dsn, testCredentialSecret)
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer st.Close()
	pool := st.PoolForTest()

	// Half-converted (nothing converted yet): legacy values read as they are,
	// the invite is found by its hash from the migration.
	readAll := func(stage string) {
		t.Helper()
		if s, _, err := st.GetStreamByPath(ctx, "s-aaaaaa"); err != nil || s.PublishPass != passA {
			t.Fatalf("%s: publish password %q, %v", stage, s.PublishPass, err)
		}
		if k, _, err := st.GetRestreamKeyByPath(ctx, "s-aaaaaa"); err != nil || k != keyA {
			t.Fatalf("%s: restream key %q, %v", stage, k, err)
		}
		if s, _, err := st.GetStreamByPath(ctx, "s-bbbbbb"); err != nil || s.PublishPass != passB {
			t.Fatalf("%s: publish password B %q, %v", stage, s.PublishPass, err)
		}
		if inv, err := st.GetOrgInviteByToken(ctx, token); err != nil || inv.Token != token {
			t.Fatalf("%s: invite %+v, %v", stage, inv, err)
		}
	}
	readAll("before conversion")

	// One row converted by a concurrent writer first (half-converted).
	if _, _, err := st.SetRestreamKey(ctx, idB, "freshRestreamKeyBBBBBBBB"); err != nil {
		t.Fatal(err)
	}
	// A value sealed under another PLAYBACK_SECRET is reported, never changed.
	foreign, _ := auth.NewCredentialSealer(testCredentialSecret+"-other").Seal(auth.ColumnPublishPass, "foreignPasswordCCCCCCCCC")
	if _, err := pool.Exec(ctx, `INSERT INTO streams (id, name, path, publish_user, publish_pass) VALUES ($1, 'C', 's-cccccc', 's-cccccc', $2)`, idC, foreign); err != nil {
		t.Fatal(err)
	}

	res, err := st.ConvertCredentials(ctx)
	if err != nil {
		t.Fatalf("ConvertCredentials: %v", err)
	}
	if res.Converted != 4 || res.Undecryptable != 1 {
		t.Fatalf("first run = %+v, want 4 converted (2 passwords, 1 key, 1 token) and 1 undecryptable", res)
	}
	wantSealed(t, "publish_pass A", rawColumn(t, pool, `SELECT publish_pass FROM streams WHERE id = $1::uuid`, idA), passA)
	wantSealed(t, "publish_pass B", rawColumn(t, pool, `SELECT publish_pass FROM streams WHERE id = $1::uuid`, idB), passB)
	wantSealed(t, "restream_key A", rawColumn(t, pool, `SELECT restream_key FROM streams WHERE id = $1::uuid`, idA), keyA)
	var storedToken string
	if err := pool.QueryRow(ctx, `SELECT token FROM org_invites`).Scan(&storedToken); err != nil {
		t.Fatal(err)
	}
	wantSealed(t, "invite token", storedToken, token)
	if v := rawColumn(t, pool, `SELECT publish_pass FROM streams WHERE id = $1::uuid`, idC); v != foreign {
		t.Fatal("an undecryptable value was rewritten")
	}
	readAll("after conversion")
	if s, _, _ := st.GetStreamByPath(ctx, "s-cccccc"); s.PublishPass != "" {
		t.Fatalf("undecryptable publish password read as %q, want ''", s.PublishPass)
	}

	res, err = st.ConvertCredentials(ctx)
	if err != nil || res.Converted != 0 || res.Undecryptable != 1 {
		t.Fatalf("second run = %+v, %v; want nothing converted", res, err)
	}
	readAll("after the second run")
}
