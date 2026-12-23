package store_test

import (
	"context"
	"testing"
)

func TestRestreamKey(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	const (
		unknownID = "99999999-9999-9999-9999-999999999999"
		key       = "AbCdEfGhIjKlMnOpQrStUvWx"
	)
	s := mustCreateStream(t, st, "Desk 1", "s-a1b2c3")

	// Migration 0017 default: every stream starts disabled ('').
	got, k, found, err := st.GetRestreamKey(ctx, s.ID)
	if err != nil || !found {
		t.Fatalf("GetRestreamKey: found=%v err=%v", found, err)
	}
	if k != "" {
		t.Fatalf("fresh stream key = %q, want empty (disabled)", k)
	}
	if got.ID != s.ID || got.Name != "Desk 1" || got.Path != "s-a1b2c3" || got.Kind != "device" || got.PublishPass != "pw-s-a1b2c3" {
		t.Fatalf("GetRestreamKey stream = %+v", got)
	}
	if k, found, err := st.GetRestreamKeyByPath(ctx, "s-a1b2c3"); err != nil || !found || k != "" {
		t.Fatalf("GetRestreamKeyByPath (disabled): key=%q found=%v err=%v", k, found, err)
	}

	// Enable: the updated stream comes back, both reads see the key.
	updated, found, err := st.SetRestreamKey(ctx, s.ID, key)
	if err != nil || !found {
		t.Fatalf("SetRestreamKey enable: found=%v err=%v", found, err)
	}
	if updated.ID != s.ID || updated.Name != "Desk 1" || updated.Path != "s-a1b2c3" {
		t.Fatalf("SetRestreamKey stream = %+v", updated)
	}
	if _, k, _, err := st.GetRestreamKey(ctx, s.ID); err != nil || k != key {
		t.Fatalf("GetRestreamKey after enable: key=%q err=%v", k, err)
	}
	if k, found, err := st.GetRestreamKeyByPath(ctx, "s-a1b2c3"); err != nil || !found || k != key {
		t.Fatalf("GetRestreamKeyByPath after enable: key=%q found=%v err=%v", k, found, err)
	}

	// Disable clears the key but the stream is still found.
	if _, found, err := st.SetRestreamKey(ctx, s.ID, ""); err != nil || !found {
		t.Fatalf("SetRestreamKey disable: found=%v err=%v", found, err)
	}
	if k, found, err := st.GetRestreamKeyByPath(ctx, "s-a1b2c3"); err != nil || !found || k != "" {
		t.Fatalf("GetRestreamKeyByPath after disable: key=%q found=%v err=%v", k, found, err)
	}

	// Unknown id / path: found=false, no error.
	if _, found, err := st.SetRestreamKey(ctx, unknownID, key); err != nil || found {
		t.Fatalf("SetRestreamKey unknown: found=%v err=%v", found, err)
	}
	if _, _, found, err := st.GetRestreamKey(ctx, unknownID); err != nil || found {
		t.Fatalf("GetRestreamKey unknown: found=%v err=%v", found, err)
	}
	if _, found, err := st.GetRestreamKeyByPath(ctx, "s-000000"); err != nil || found {
		t.Fatalf("GetRestreamKeyByPath unknown: found=%v err=%v", found, err)
	}

	// Deleting the stream removes the key with the row.
	if _, _, err := st.SetRestreamKey(ctx, s.ID, key); err != nil {
		t.Fatalf("SetRestreamKey re-enable: %v", err)
	}
	if ok, err := st.DeleteStream(ctx, s.ID); err != nil || !ok {
		t.Fatalf("DeleteStream: ok=%v err=%v", ok, err)
	}
	if _, found, err := st.GetRestreamKeyByPath(ctx, "s-a1b2c3"); err != nil || found {
		t.Fatalf("GetRestreamKeyByPath after delete: found=%v err=%v", found, err)
	}
}
