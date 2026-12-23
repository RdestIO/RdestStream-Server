package store_test

import (
	"context"
	"testing"
)

func TestViewPublicLinkCRUD(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	s1 := mustCreateStream(t, st, "Desk 1", "s-aaa111")
	v, err := st.CreateView(ctx, "owner-1", "Wall", []string{s1.ID})
	if err != nil {
		t.Fatalf("CreateView: %v", err)
	}

	// No link yet.
	if _, found, err := st.GetViewPublicLink(ctx, v.ID); err != nil || found {
		t.Fatalf("GetViewPublicLink before publish: found=%v err=%v", found, err)
	}

	// Owner mismatch: SetViewPublicLink reports found=false and creates nothing.
	if found, err := st.SetViewPublicLink(ctx, v.ID, "not-the-owner", "slug-1", "hash-1", "not-the-owner"); err != nil || found {
		t.Fatalf("SetViewPublicLink owner mismatch: found=%v err=%v", found, err)
	}
	if _, found, err := st.GetViewPublicLink(ctx, v.ID); err != nil || found {
		t.Fatalf("owner mismatch must not have published: found=%v err=%v", found, err)
	}

	// Publish.
	found, err := st.SetViewPublicLink(ctx, v.ID, "owner-1", "slug-1", "hash-1", "owner-1")
	if err != nil || !found {
		t.Fatalf("SetViewPublicLink publish: found=%v err=%v", found, err)
	}
	link, found, err := st.GetViewPublicLink(ctx, v.ID)
	if err != nil || !found {
		t.Fatalf("GetViewPublicLink after publish: found=%v err=%v", found, err)
	}
	if link.ViewID != v.ID || link.Slug != "slug-1" || link.PasswordHash != "hash-1" || link.CreatedBy != "owner-1" || link.CreatedAt.IsZero() {
		t.Fatalf("link = %+v", link)
	}

	// Lookup by slug joins the view.
	gotView, gotLink, found, err := st.GetViewByPublicSlug(ctx, "slug-1")
	if err != nil || !found {
		t.Fatalf("GetViewByPublicSlug: found=%v err=%v", found, err)
	}
	if gotView.ID != v.ID || gotView.Name != "Wall" || gotView.OwnerSub != "owner-1" {
		t.Fatalf("GetViewByPublicSlug view = %+v", gotView)
	}
	if gotLink.Slug != "slug-1" || gotLink.PasswordHash != "hash-1" {
		t.Fatalf("GetViewByPublicSlug link = %+v", gotLink)
	}
	if _, _, found, err := st.GetViewByPublicSlug(ctx, "no-such-slug"); err != nil || found {
		t.Fatalf("GetViewByPublicSlug unknown slug: found=%v err=%v", found, err)
	}

	// Rotate: publishing again replaces the slug/hash; the old slug stops
	// resolving.
	found, err = st.SetViewPublicLink(ctx, v.ID, "owner-1", "slug-2", "hash-2", "owner-1")
	if err != nil || !found {
		t.Fatalf("SetViewPublicLink rotate: found=%v err=%v", found, err)
	}
	link, _, _ = st.GetViewPublicLink(ctx, v.ID)
	if link.Slug != "slug-2" || link.PasswordHash != "hash-2" {
		t.Fatalf("link after rotate = %+v", link)
	}
	if _, _, found, err := st.GetViewByPublicSlug(ctx, "slug-1"); err != nil || found {
		t.Fatalf("old slug must stop resolving after rotate: found=%v err=%v", found, err)
	}

	// Delete: owner mismatch first.
	if found, err := st.DeleteViewPublicLink(ctx, v.ID, "not-the-owner"); err != nil || found {
		t.Fatalf("DeleteViewPublicLink owner mismatch: found=%v err=%v", found, err)
	}
	if _, found, _ := st.GetViewPublicLink(ctx, v.ID); !found {
		t.Fatal("owner mismatch delete must not have removed the link")
	}
	if found, err := st.DeleteViewPublicLink(ctx, v.ID, "owner-1"); err != nil || !found {
		t.Fatalf("DeleteViewPublicLink: found=%v err=%v", found, err)
	}
	if _, found, _ := st.GetViewPublicLink(ctx, v.ID); found {
		t.Fatal("link must be gone after delete")
	}
	// Deleting again (no link) reports not found.
	if found, err := st.DeleteViewPublicLink(ctx, v.ID, "owner-1"); err != nil || found {
		t.Fatalf("DeleteViewPublicLink again: found=%v err=%v", found, err)
	}
}

func TestViewPublicLinkCascadesOnViewDelete(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	s1 := mustCreateStream(t, st, "Desk 1", "s-aaa111")
	v, err := st.CreateView(ctx, "owner-1", "Wall", []string{s1.ID})
	if err != nil {
		t.Fatalf("CreateView: %v", err)
	}
	if _, err := st.SetViewPublicLink(ctx, v.ID, "owner-1", "slug-1", "hash-1", "owner-1"); err != nil {
		t.Fatalf("SetViewPublicLink: %v", err)
	}
	if ok, err := st.DeleteView(ctx, v.ID, "owner-1"); err != nil || !ok {
		t.Fatalf("DeleteView: %v err=%v", ok, err)
	}
	if _, _, found, err := st.GetViewByPublicSlug(ctx, "slug-1"); err != nil || found {
		t.Fatalf("public link must cascade-delete with the view: found=%v err=%v", found, err)
	}
}
