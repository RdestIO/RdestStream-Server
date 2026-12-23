package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// newPGStore creates a throwaway database on the Postgres at TEST_DB_URL
// (CI's go job sets it) and returns a migrated store; without TEST_DB_URL
// the test is skipped, like the store package's tests.
func newPGStore(t *testing.T) *store.Store {
	t.Helper()
	adminDSN := os.Getenv("TEST_DB_URL")
	if adminDSN == "" {
		t.Skip("TEST_DB_URL not set; run in Docker against a Postgres")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatalf("rand: %v", err)
	}
	dbName := "ss_api_test_" + hex.EncodeToString(suffix[:])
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
	st, err := store.New(ctx, u.String(), testConfig().PlaybackSecret)
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

// The whole re-pairing path against Postgres: the handler pairs, the
// MediaMTX hook accepts the paired credentials, and after a re-pairing the
// first phone's password is refused at once while the new one works. The
// old password is checked right before the re-pairing, so a cached hook
// answer would show here.
func TestRepairOldPublishPassRejected(t *testing.T) {
	st := newPGStore(t)
	ctx := context.Background()
	s, err := st.CreateStream(ctx, "Desk 1", "s-ab12cd", "s-ab12cd", "created-pass-0123456789ab", "device")
	if err != nil {
		t.Fatalf("CreateStream: %v", err)
	}
	_, h := newKickServer(t, testConfig(), st, nil)

	pair := func(pin string) (user, pass string) {
		t.Helper()
		if ok, err := st.CreatePin(ctx, s.ID, pin, time.Now().Add(10*time.Minute)); err != nil || !ok {
			t.Fatalf("CreatePin: ok=%v err=%v", ok, err)
		}
		rec := doJSON(t, h, http.MethodPost, "/api/v1/devices/pair", map[string]string{"pin": pin, "device_name": "Pixel"}, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("pair %s: status = %d body %q", pin, rec.Code, rec.Body.String())
		}
		var resp struct {
			Stream struct {
				PublishUsername string `json:"publish_username"`
				PublishPassword string `json:"publish_password"`
				RTSPURL         string `json:"rtsp_url"`
			} `json:"stream"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		wantURL := "rtsp://" + resp.Stream.PublishUsername + ":" + resp.Stream.PublishPassword + "@stream.example.com:8554/s-ab12cd"
		if resp.Stream.RTSPURL != wantURL {
			t.Fatalf("rtsp_url = %q, want the new credentials in it", resp.Stream.RTSPURL)
		}
		return resp.Stream.PublishUsername, resp.Stream.PublishPassword
	}
	hook := func(user, pass string) int {
		t.Helper()
		return doJSON(t, h, http.MethodPost, "/api/v1/mediamtx/auth", map[string]any{
			"user": user, "password": pass, "action": "publish", "path": "s-ab12cd", "protocol": "rtsp",
		}, nil).Code
	}

	user1, pass1 := pair("314159")
	if pass1 == "created-pass-0123456789ab" {
		t.Fatal("first pairing kept the password shown at stream creation")
	}
	if code := hook(user1, pass1); code != http.StatusOK {
		t.Fatalf("first phone publishes: hook = %d, want 200", code)
	}
	if code := hook(user1, "created-pass-0123456789ab"); code != http.StatusUnauthorized {
		t.Fatalf("creation-time password after pairing: hook = %d, want 401", code)
	}

	if code := hook(user1, pass1); code != http.StatusOK {
		t.Fatalf("first phone right before re-pairing: hook = %d, want 200", code)
	}
	user2, pass2 := pair("271828")
	if pass2 == pass1 {
		t.Fatal("re-pairing returned the previous password")
	}
	if code := hook(user1, pass1); code != http.StatusUnauthorized {
		t.Fatalf("old phone's password after re-pairing: hook = %d, want 401", code)
	}
	if code := hook(user2, pass2); code != http.StatusOK {
		t.Fatalf("new phone's password: hook = %d, want 200", code)
	}
}

// The attempt cap end to end: wrong guesses spread over many client
// addresses exhaust the open PIN, and its right value then answers 410
// without replacing the paired device.
func TestPairAttemptCapAcrossAddresses(t *testing.T) {
	st := newPGStore(t)
	ctx := context.Background()
	s, err := st.CreateStream(ctx, "Desk 1", "s-cd34ef", "s-cd34ef", "created-pass-0123456789ab", "device")
	if err != nil {
		t.Fatalf("CreateStream: %v", err)
	}
	_, h := newKickServer(t, testConfig(), st, nil)
	if ok, err := st.CreatePin(ctx, s.ID, "111111", time.Now().Add(10*time.Minute)); err != nil || !ok {
		t.Fatalf("CreatePin: ok=%v err=%v", ok, err)
	}
	if rec := doJSON(t, h, http.MethodPost, "/api/v1/devices/pair", map[string]string{"pin": "111111"}, nil); rec.Code != http.StatusOK {
		t.Fatalf("first pairing: %d", rec.Code)
	}
	paired, _, _ := st.GetStreamByPath(ctx, s.Path)

	if ok, err := st.CreatePin(ctx, s.ID, "222222", time.Now().Add(10*time.Minute)); err != nil || !ok {
		t.Fatalf("CreatePin: ok=%v err=%v", ok, err)
	}
	for i := 0; i < store.PinMaxAttempts; i++ {
		guess := []byte("900000")
		guess[4], guess[5] = byte('0'+i/10), byte('0'+i%10)
		addr := "198.51.100." + strconv.Itoa(10+i) + ":4000"
		if rec := pairFrom(t, h, string(guess), addr, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("guess %d from %s: status = %d, want 404", i+1, addr, rec.Code)
		}
	}
	rec := pairFrom(t, h, "222222", "203.0.113.200:4000", "")
	if rec.Code != http.StatusGone || errCode(t, rec) != "pin_expired" {
		t.Fatalf("right PIN after %d guesses: status = %d body %q, want 410 pin_expired", store.PinMaxAttempts, rec.Code, rec.Body.String())
	}
	after, _, _ := st.GetStreamByPath(ctx, s.Path)
	if after.PublishPass != paired.PublishPass {
		t.Fatal("an exhausted PIN rotated the publish password")
	}
}
