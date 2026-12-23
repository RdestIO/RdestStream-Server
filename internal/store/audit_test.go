package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

func TestAuditAppendAndList(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	if err := st.UpsertUsers(ctx, []store.User{{Sub: "admin-1", DisplayName: "Ala Admin", State: "active"}}, true); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	entries := []struct{ actor, action, target string }{
		{"admin-1", "team.create", "t-1"},
		{"admin-1", "team.member.add", "u-9"},
		{"static-admin", "stream.delete", "s-1"},
	}
	for _, e := range entries {
		if err := st.AppendAudit(ctx, e.actor, e.action, e.target, map[string]any{"k": "v"}); err != nil {
			t.Fatalf("append %s: %v", e.action, err)
		}
	}

	// Newest first, actor name joined from the users cache.
	got, err := st.ListAudit(ctx, store.AuditQuery{Limit: 10})
	if err != nil || len(got) != 3 {
		t.Fatalf("list = %d err %v", len(got), err)
	}
	if got[0].Action != "stream.delete" || got[2].Action != "team.create" {
		t.Fatalf("order: %s .. %s", got[0].Action, got[2].Action)
	}
	if got[2].ActorName != "Ala Admin" || got[0].ActorName != "" {
		t.Fatalf("actor names: %q / %q", got[2].ActorName, got[0].ActorName)
	}
	if got[0].Details["k"] != "v" || got[0].At.IsZero() || got[0].ID == 0 {
		t.Fatalf("entry = %+v", got[0])
	}

	// Filters: actor (sub or cached name, case-insensitive), action prefix, target substring.
	if got, _ = st.ListAudit(ctx, store.AuditQuery{Actor: "ala", Limit: 10}); len(got) != 2 {
		t.Fatalf("actor name filter = %d", len(got))
	}
	if got, _ = st.ListAudit(ctx, store.AuditQuery{Action: "team", Limit: 10}); len(got) != 2 {
		t.Fatalf("action prefix = %d", len(got))
	}
	if got, _ = st.ListAudit(ctx, store.AuditQuery{Action: "team.member", Limit: 10}); len(got) != 1 {
		t.Fatalf("action prefix deep = %d", len(got))
	}
	if got, _ = st.ListAudit(ctx, store.AuditQuery{Target: "u-9", Limit: 10}); len(got) != 1 {
		t.Fatalf("target filter = %d", len(got))
	}

	// Time range + cursor.
	now := time.Now()
	past := now.Add(-time.Hour)
	if got, _ = st.ListAudit(ctx, store.AuditQuery{From: &past, To: &now, Limit: 10}); len(got) != 3 {
		t.Fatalf("time range = %d", len(got))
	}
	future := now.Add(time.Hour)
	if got, _ = st.ListAudit(ctx, store.AuditQuery{From: &future, Limit: 10}); len(got) != 0 {
		t.Fatalf("future from = %d", len(got))
	}
	page1, _ := st.ListAudit(ctx, store.AuditQuery{Limit: 2})
	page2, _ := st.ListAudit(ctx, store.AuditQuery{Before: page1[1].ID, Limit: 2})
	if len(page1) != 2 || len(page2) != 1 || page2[0].Action != "team.create" {
		t.Fatalf("cursor: p1=%d p2=%+v", len(page1), page2)
	}
}
