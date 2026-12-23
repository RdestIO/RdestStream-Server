package api

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// CreateUpload mirrors store.CreateUpload: an existing row for the same
// (stream, client_id) is returned unchanged when complete or of the same size,
// an unfinished one of another size is replaced, and the longest idle
// unfinished rows (UpdatedAt, then id) are evicted down to maxUnfinished-1.
// A stream missing from streamByPath yields ErrStreamNotFound.
func (f *fakeStore) CreateUpload(_ context.Context, in store.NewUpload, maxUnfinished int) (store.Upload, bool, []store.UploadRef, error) {
	streamExists := false
	for _, st := range f.streamByPath {
		if st.ID == in.StreamID {
			streamExists = true
			break
		}
	}
	if !streamExists {
		return store.Upload{}, false, nil, store.ErrStreamNotFound
	}

	f.uploadsMu.Lock()
	defer f.uploadsMu.Unlock()
	if f.uploads == nil {
		f.uploads = map[string]*store.Upload{}
	}
	var evicted []store.UploadRef
	for id, u := range f.uploads {
		if u.StreamID != in.StreamID || u.ClientID != in.ClientID {
			continue
		}
		if u.Status == store.UploadStatusComplete || u.SizeBytes == in.SizeBytes {
			return *u, false, nil, nil
		}
		delete(f.uploads, id)
		evicted = append(evicted, store.UploadRef{ID: u.ID, StreamID: u.StreamID})
		break
	}

	var unfinished []*store.Upload
	for _, u := range f.uploads {
		if u.StreamID == in.StreamID && u.Status == store.UploadStatusUploading {
			unfinished = append(unfinished, u)
		}
	}
	sort.Slice(unfinished, func(i, j int) bool {
		if !unfinished[i].UpdatedAt.Equal(unfinished[j].UpdatedAt) {
			return unfinished[i].UpdatedAt.Before(unfinished[j].UpdatedAt)
		}
		return unfinished[i].ID < unfinished[j].ID
	})
	for len(unfinished) >= maxUnfinished && len(unfinished) > 0 {
		delete(f.uploads, unfinished[0].ID)
		evicted = append(evicted, store.UploadRef{ID: unfinished[0].ID, StreamID: unfinished[0].StreamID})
		unfinished = unfinished[1:]
	}

	f.uploadSeq++
	now := time.Now()
	u := &store.Upload{
		ID:         fmt.Sprintf("eeeeeeee-0000-0000-0000-%012d", f.uploadSeq),
		StreamID:   in.StreamID,
		DeviceName: in.DeviceName,
		ClientID:   in.ClientID,
		Filename:   in.Filename,
		SizeBytes:  in.SizeBytes,
		StartTS:    in.StartTS,
		DurationMs: in.DurationMs,
		Status:     store.UploadStatusUploading,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if in.DeviceID != "" {
		u.DeviceID = strPtr(in.DeviceID)
	}
	f.uploads[u.ID] = u
	return *u, true, evicted, nil
}

func (f *fakeStore) GetUpload(_ context.Context, streamID, id string) (store.Upload, bool, error) {
	if f.getUploadHook != nil {
		f.getUploadHook()
	}
	f.uploadsMu.Lock()
	defer f.uploadsMu.Unlock()
	u, ok := f.uploads[id]
	if !ok || u.StreamID != streamID {
		return store.Upload{}, false, nil
	}
	return *u, true, nil
}

// DeleteUpload fails on a cancelled context, like a pgx query, so tests see a
// cleanup issued on the context of a request whose client has gone.
func (f *fakeStore) DeleteUpload(ctx context.Context, streamID, id string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	f.uploadsMu.Lock()
	defer f.uploadsMu.Unlock()
	u, ok := f.uploads[id]
	if !ok || u.StreamID != streamID {
		return false, nil
	}
	delete(f.uploads, id)
	return true, nil
}

// SetUploadReceived mirrors store.SetUploadReceived (unfinished rows only). It
// fails on a cancelled context, like a pgx query, so tests see a write issued
// on the context of a request whose client has gone.
func (f *fakeStore) SetUploadReceived(ctx context.Context, id string, received int64) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	f.uploadsMu.Lock()
	defer f.uploadsMu.Unlock()
	u, ok := f.uploads[id]
	if !ok || u.Status != store.UploadStatusUploading {
		return false, nil
	}
	u.ReceivedBytes = received
	u.UpdatedAt = time.Now()
	return true, nil
}

// CompleteUpload mirrors store.CompleteUpload (unfinished rows only) and fails
// on a cancelled context like SetUploadReceived.
func (f *fakeStore) CompleteUpload(ctx context.Context, id, sha256 string, durationMs int64) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if f.completeUploadHook != nil {
		if err := f.completeUploadHook(); err != nil {
			return false, err
		}
	}
	f.uploadsMu.Lock()
	defer f.uploadsMu.Unlock()
	u, ok := f.uploads[id]
	if !ok || u.Status != store.UploadStatusUploading {
		return false, nil
	}
	now := time.Now()
	u.Status = store.UploadStatusComplete
	u.SHA256 = &sha256
	u.DurationMs = durationMs
	u.CompletedAt = &now
	u.UpdatedAt = now
	return true, nil
}

// putUpload inserts or replaces a row (tests that need a row in a given state).
func (f *fakeStore) putUpload(u store.Upload) {
	f.uploadsMu.Lock()
	defer f.uploadsMu.Unlock()
	if f.uploads == nil {
		f.uploads = map[string]*store.Upload{}
	}
	f.uploads[u.ID] = &u
}

// upload returns a copy of the row with the given id.
func (f *fakeStore) upload(id string) (store.Upload, bool) {
	f.uploadsMu.Lock()
	defer f.uploadsMu.Unlock()
	u, ok := f.uploads[id]
	if !ok {
		return store.Upload{}, false
	}
	return *u, true
}

// updateUpload changes an existing row in place; false when there is none.
func (f *fakeStore) updateUpload(id string, change func(*store.Upload)) bool {
	f.uploadsMu.Lock()
	defer f.uploadsMu.Unlock()
	u, ok := f.uploads[id]
	if ok {
		change(u)
	}
	return ok
}

// uploadCount is the number of rows.
func (f *fakeStore) uploadCount() int {
	f.uploadsMu.Lock()
	defer f.uploadsMu.Unlock()
	return len(f.uploads)
}

// ListStreamUploads mirrors store.ListStreamUploads: complete rows of the
// stream, newest start first (then id).
func (f *fakeStore) ListStreamUploads(_ context.Context, streamID string) ([]store.Upload, error) {
	f.uploadsMu.Lock()
	defer f.uploadsMu.Unlock()
	var out []store.Upload
	for _, u := range f.uploads {
		if u.StreamID == streamID && u.Status == store.UploadStatusComplete {
			out = append(out, *u)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartTS.Equal(out[j].StartTS) {
			return out[i].StartTS.After(out[j].StartTS)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// SetUploadName mirrors store.SetUploadName: an empty name clears it, a row
// of another stream is not found.
func (f *fakeStore) SetUploadName(_ context.Context, streamID, id, name string) (bool, error) {
	f.uploadsMu.Lock()
	defer f.uploadsMu.Unlock()
	u, ok := f.uploads[id]
	if !ok || u.StreamID != streamID {
		return false, nil
	}
	if name == "" {
		u.Name = nil
	} else {
		u.Name = &name
	}
	return true, nil
}

// DeleteExpiredUploads mirrors store.DeleteExpiredUploads: complete rows
// completed before completedBefore and unfinished rows idle since before
// idleBefore are deleted and returned.
func (f *fakeStore) DeleteExpiredUploads(_ context.Context, completedBefore, idleBefore time.Time) ([]store.UploadRef, error) {
	f.uploadsMu.Lock()
	defer f.uploadsMu.Unlock()
	var out []store.UploadRef
	for id, u := range f.uploads {
		expired := (u.Status == store.UploadStatusComplete && u.CompletedAt != nil && u.CompletedAt.Before(completedBefore)) ||
			(u.Status == store.UploadStatusUploading && u.UpdatedAt.Before(idleBefore))
		if expired {
			out = append(out, store.UploadRef{ID: u.ID, StreamID: u.StreamID})
			delete(f.uploads, id)
		}
	}
	return out, nil
}

// ExistingUploadIDs mirrors store.ExistingUploadIDs: the subset of ids with a row.
func (f *fakeStore) ExistingUploadIDs(_ context.Context, ids []string) (map[string]bool, error) {
	f.uploadsMu.Lock()
	defer f.uploadsMu.Unlock()
	out := map[string]bool{}
	for _, id := range ids {
		if _, ok := f.uploads[id]; ok {
			out[id] = true
		}
	}
	return out, nil
}

// UploadsTotalBytes returns the scripted uploadsTotal.
func (f *fakeStore) UploadsTotalBytes(context.Context) (int64, error) {
	f.uploadsMu.Lock()
	defer f.uploadsMu.Unlock()
	return f.uploadsTotal, nil
}
