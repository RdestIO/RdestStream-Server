package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
)

func TestLeadRestreamParity(t *testing.T) {
	fs := leadFixture() // streamA (team A, led by lead-1) starts disabled
	h, iss := newZitadelTestServer(t, fs)
	lead := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})}
	url := "/api/v1/teams/" + teamAID + "/streams/" + streamA + "/restream"

	rec := doJSON(t, h, http.MethodGet, url, nil, lead)
	if rec.Code != http.StatusOK || decodeRestream(t, rec) != (restreamResp{Enabled: false, Path: "s-aaa111"}) {
		t.Fatalf("get disabled: %d %q", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodPut, url, map[string]any{"enabled": true}, lead)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable: %d %q", rec.Code, rec.Body.String())
	}
	on := decodeRestream(t, rec)
	if !on.Enabled || on.Username != "restream" || !restreamKeyRe.MatchString(on.Key) {
		t.Fatalf("enabled body = %+v", on)
	}
	if e := fs.lastAudit(t); e.Action != "stream.restream.enable" || e.ActorSub != "lead-1" || e.Target != streamA || len(e.Details) != 0 {
		t.Fatalf("enable audit = %+v", e)
	}

	// Idempotent enable: same key, no audit entry.
	rec = doJSON(t, h, http.MethodPut, url, map[string]any{"enabled": true}, lead)
	if rec.Code != http.StatusOK || decodeRestream(t, rec).Key != on.Key {
		t.Fatalf("re-enable: %d %q", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodPost, url+"/rotate", nil, lead)
	if rec.Code != http.StatusOK {
		t.Fatalf("rotate: %d %q", rec.Code, rec.Body.String())
	}
	if rot := decodeRestream(t, rec); rot.Key == on.Key || !restreamKeyRe.MatchString(rot.Key) {
		t.Fatalf("rotated key = %q (old %q)", rot.Key, on.Key)
	}
	if e := fs.lastAudit(t); e.Action != "stream.restream.rotate" || e.ActorSub != "lead-1" {
		t.Fatalf("rotate audit = %+v", e)
	}

	rec = doJSON(t, h, http.MethodPut, url, map[string]any{"enabled": false}, lead)
	if rec.Code != http.StatusOK || decodeRestream(t, rec).Enabled {
		t.Fatalf("disable: %d %q", rec.Code, rec.Body.String())
	}
	if e := fs.lastAudit(t); e.Action != "stream.restream.disable" || e.ActorSub != "lead-1" {
		t.Fatalf("disable audit = %+v", e)
	}

	rec = doJSON(t, h, http.MethodPost, url+"/rotate", nil, lead)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "restream_disabled" {
		t.Fatalf("rotate disabled: %d %q", rec.Code, rec.Body.String())
	}
	// Exactly enable + rotate + disable were audited.
	if len(fs.auditLog) != 3 {
		t.Fatalf("audit entries = %d, want 3: %+v", len(fs.auditLog), fs.auditLog)
	}
}

func TestLeadRestreamFence(t *testing.T) {
	fs := leadFixture()
	fs.restreamKeys = map[string]string{streamA: testRestreamKey, streamB: testRestreamKeyNT}
	h, iss := newZitadelTestServer(t, fs)
	tok := func(sub string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: sub})}
	}
	adminJWT := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{
		Subject: "admin-jwt", Roles: []string{"admin"},
	})}
	staticAdmin := map[string]string{"Authorization": "Bearer test-admin-token"}

	type call struct {
		method, path string
		body         any
	}
	callsFor := func(base string) []call {
		return []call{
			{http.MethodGet, base, nil},
			{http.MethodPut, base, map[string]any{"enabled": false}},
			{http.MethodPost, base + "/rotate", nil},
		}
	}

	// Not this team's lead — members, strangers and admins alike — → 403.
	own := "/api/v1/teams/" + teamAID + "/streams/" + streamA + "/restream"
	for name, hdr := range map[string]map[string]string{
		"member":       tok("member-1"),
		"stranger":     tok("stranger"),
		"jwt-admin":    adminJWT,
		"static-admin": staticAdmin,
	} {
		for _, c := range callsFor(own) {
			rec := doJSON(t, h, c.method, c.path, c.body, hdr)
			if rec.Code != http.StatusForbidden || errCode(t, rec) != "not_team_lead" {
				t.Fatalf("%s %s %s: %d %q, want 403 not_team_lead", name, c.method, c.path, rec.Code, rec.Body.String())
			}
		}
	}

	// Lead of team A, team B's stream through team A's path → 404, same as
	// an unknown id.
	for _, c := range callsFor("/api/v1/teams/" + teamAID + "/streams/" + streamB + "/restream") {
		rec := doJSON(t, h, c.method, c.path, c.body, tok("lead-1"))
		if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
			t.Fatalf("cross-team %s %s: %d %q, want 404 stream_not_found", c.method, c.path, rec.Code, rec.Body.String())
		}
	}
	// Lead of team A on team B's own path → 403 (not B's lead).
	rec := doJSON(t, h, http.MethodGet, "/api/v1/teams/"+teamBID+"/streams/"+streamB+"/restream", nil, tok("lead-1"))
	if rec.Code != http.StatusForbidden || errCode(t, rec) != "not_team_lead" {
		t.Fatalf("other team: %d %q", rec.Code, rec.Body.String())
	}
	// Unassigned stream via a team path → 404.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/teams/"+teamAID+"/streams/"+streamNT+"/restream", nil, tok("lead-1"))
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
		t.Fatalf("unassigned: %d %q", rec.Code, rec.Body.String())
	}
	// Unknown team → 404 team_not_found (existing fence).
	rec = doJSON(t, h, http.MethodGet, "/api/v1/teams/99999999-9999-9999-9999-999999999999/streams/"+streamA+"/restream", nil, tok("lead-1"))
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "team_not_found" {
		t.Fatalf("unknown team: %d %q", rec.Code, rec.Body.String())
	}

	if fs.restreamKeys[streamA] != testRestreamKey || fs.restreamKeys[streamB] != testRestreamKeyNT {
		t.Fatalf("fenced calls changed keys: %+v", fs.restreamKeys)
	}
	if len(fs.auditLog) != 0 {
		t.Fatalf("fenced calls audited: %+v", fs.auditLog)
	}
}

// Review Focus: a lead rotates right after losing the right to.
func TestLeadRestreamRotateAfterLosingTeam(t *testing.T) {
	fs := leadFixture()
	fs.restreamKeys = map[string]string{streamA: testRestreamKey}
	h, iss := newZitadelTestServer(t, fs)
	lead := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})}
	rotate := "/api/v1/teams/" + teamAID + "/streams/" + streamA + "/restream/rotate"
	ctx := context.Background()

	// Demoted to a plain member of team A → 403, key untouched.
	if ok, err := fs.SetTeamMemberRole(ctx, teamAID, "lead-1", "member"); err != nil || !ok {
		t.Fatalf("demote: ok=%v err=%v", ok, err)
	}
	rec := doJSON(t, h, http.MethodPost, rotate, nil, lead)
	if rec.Code != http.StatusForbidden || errCode(t, rec) != "not_team_lead" {
		t.Fatalf("demoted lead rotate: %d %q", rec.Code, rec.Body.String())
	}

	// Lead again, but an admin moved the stream to team B → 404.
	if ok, err := fs.SetTeamMemberRole(ctx, teamAID, "lead-1", "lead"); err != nil || !ok {
		t.Fatalf("re-promote: ok=%v err=%v", ok, err)
	}
	tb := teamBID
	if _, _, found, err := fs.SetStreamTeam(ctx, streamA, &tb); err != nil || !found {
		t.Fatalf("move stream: found=%v err=%v", found, err)
	}
	rec = doJSON(t, h, http.MethodPost, rotate, nil, lead)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
		t.Fatalf("moved stream rotate: %d %q", rec.Code, rec.Body.String())
	}

	if fs.restreamKeys[streamA] != testRestreamKey {
		t.Fatalf("key changed: %q", fs.restreamKeys[streamA])
	}
	if len(fs.auditLog) != 0 {
		t.Fatalf("rejected rotations audited: %+v", fs.auditLog)
	}
}
