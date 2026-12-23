package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/zitadel"
)

// postRegisterFrom posts the registration form from client address n, so
// the per-address limiter (5/min) does not decide the test.
func postRegisterFrom(t *testing.T, h http.Handler, n int) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(registerBody())
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/public/invites/"+okToken+"/register", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = fmt.Sprintf("198.51.100.%d:40000", n+1)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestInviteRegisterExistingEmailLimited: one invite answers email_taken at
// most inviteEmailTakenMax times, from any number of addresses; then it
// refuses registration (429 email_attempts_exhausted) without asking
// Zitadel, and stays pending.
func TestInviteRegisterExistingEmailLimited(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	dir := &fakeDir{registerErr: zitadel.ErrEmailTaken}
	h := newWriteTestServer(fs, dir)
	pendingInvite(t, fs, okToken)

	for i := 0; i < inviteEmailTakenMax; i++ {
		if rec := postRegisterFrom(t, h, i); rec.Code != http.StatusConflict || errCode(t, rec) != "email_taken" {
			t.Fatalf("attempt %d: %d %q", i, rec.Code, rec.Body.String())
		}
	}
	rec := postRegisterFrom(t, h, inviteEmailTakenMax)
	if rec.Code != http.StatusTooManyRequests || errCode(t, rec) != "email_attempts_exhausted" {
		t.Fatalf("past the cap: %d %q", rec.Code, rec.Body.String())
	}
	if dir.registerCalls != inviteEmailTakenMax {
		t.Fatalf("Zitadel calls = %d, want %d", dir.registerCalls, inviteEmailTakenMax)
	}
	if got, _ := fs.GetOrgInviteByToken(t.Context(), okToken); got.Status != "pending" {
		t.Fatalf("invite status = %q", got.Status)
	}
}

// TestInviteRegisterOtherFailuresDoNotCount: a refused password or a taken
// team name does not use up the invite's email_taken budget.
func TestInviteRegisterOtherFailuresDoNotCount(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	dir := &fakeDir{registerErr: &zitadel.PolicyError{Msg: "Password is too weak"}}
	h := newWriteTestServer(fs, dir)
	pendingInvite(t, fs, okToken)
	for i := 0; i < inviteEmailTakenMax+2; i++ {
		if rec := postRegisterFrom(t, h, i); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "password_policy") {
			t.Fatalf("attempt %d: %d %q", i, rec.Code, rec.Body.String())
		}
	}
	dir.registerErr = nil
	dir.createSub = "9000000001"
	if rec := postRegisterFrom(t, h, 100); rec.Code != http.StatusCreated {
		t.Fatalf("valid registration: %d %q", rec.Code, rec.Body.String())
	}
}

// TestInviteRegisterTimeoutReleasesSlot: a registration whose Zitadel call
// runs past the redeem deadline gives its email_taken slot back; the release
// runs on its own context, not on the expired one.
func TestInviteRegisterTimeoutReleasesSlot(t *testing.T) {
	prev := inviteRedeemTimeout
	inviteRedeemTimeout = 50 * time.Millisecond
	t.Cleanup(func() { inviteRedeemTimeout = prev })
	fs := &fakeStore{}
	seedAdmins(fs)
	dir := &fakeDir{registerBlock: true}
	h := newWriteTestServer(fs, dir)
	pendingInvite(t, fs, okToken)

	if rec := postRegisterFrom(t, h, 0); rec.Code < 500 {
		t.Fatalf("timed-out registration: %d %q, want 5xx", rec.Code, rec.Body.String())
	}
	got, _ := fs.GetOrgInviteByToken(t.Context(), okToken)
	if got.EmailTakenCount != 0 {
		t.Fatalf("email_taken_count = %d after a timed-out attempt, want 0", got.EmailTakenCount)
	}
}
