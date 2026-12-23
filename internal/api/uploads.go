package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/RdestIO/RdestStream-Server/internal/mp4probe"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// uploadLimits bounds recording uploads from the app (tests shrink them).
type uploadLimits struct {
	MaxFileBytes, ChunkMaxBytes, MinFreeBytes int64
	MaxUnfinished                             int           // unfinished uploads per stream
	Stall                                     time.Duration // a chunk without a byte for this long is aborted
}

func defaultUploadLimits() uploadLimits {
	return uploadLimits{
		MaxFileBytes:  2147483648,  // 2 GiB, inclusive
		ChunkMaxBytes: 8388608,     // 8 MiB
		MinFreeBytes:  21474836480, // 20 GiB free on UploadsDir
		MaxUnfinished: 3,
		Stall:         60 * time.Second,
	}
}

// uploadFreeBytes is the default server.uploadFree: bytes free for the server
// user on the filesystem holding dir, 0 when statfs fails.
func uploadFreeBytes(dir string) int64 {
	_, free := diskUsage(dir)
	return free
}

// uploadCreateBody is the response of POST /devices/me/uploads.
type uploadCreateBody struct {
	ID            string `json:"id"`
	Status        string `json:"status"`
	ReceivedBytes int64  `json:"received_bytes"`
	ChunkMaxBytes int64  `json:"chunk_max_bytes"`
}

// uploadStatusBody is the response of GET /devices/me/uploads/{id}.
type uploadStatusBody struct {
	ID            string `json:"id"`
	Status        string `json:"status"`
	ReceivedBytes int64  `json:"received_bytes"`
	SizeBytes     int64  `json:"size_bytes"`
}

// uploadChunkBody is the response of PUT /devices/me/uploads/{id}/chunk.
type uploadChunkBody struct {
	ReceivedBytes int64 `json:"received_bytes"`
}

// uploadCompleteBody is the response of POST /devices/me/uploads/{id}/complete.
type uploadCompleteBody struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// offsetMismatchBody is 409 offset_mismatch: the error body plus the byte
// count the device continues from.
type offsetMismatchBody struct {
	errorBody
	ReceivedBytes int64 `json:"received_bytes"`
}

func writeOffsetMismatch(w http.ResponseWriter, received int64) {
	writeJSON(w, http.StatusConflict, offsetMismatchBody{
		errorBody:     errorBody{Error: "offset_mismatch", Message: "continue from received_bytes"},
		ReceivedBytes: received,
	})
}

var sha256Re = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// uploadReceived is the received_bytes reported to the device: all of the
// file once the upload is complete.
func uploadReceived(u store.Upload) int64 {
	if u.Status == store.UploadStatusComplete {
		return u.SizeBytes
	}
	return u.ReceivedBytes
}

// uploadFileBase is <UploadsDir>/<stream id>/<upload id>.mp4. Both ids come
// from the database, never from the request.
func (s *server) uploadFileBase(streamID, id string) string {
	return filepath.Join(s.cfg.UploadsDir, streamID, id+".mp4")
}

// uploadPath is the file of an upload: .mp4 when complete, .mp4.part while
// receiving.
func (s *server) uploadPath(u store.Upload) string {
	p := s.uploadFileBase(u.StreamID, u.ID)
	if u.Status != store.UploadStatusComplete {
		p += ".part"
	}
	return p
}

// removeUploadFiles deletes both file variants of an upload. A missing file
// is fine; other errors are logged.
func (s *server) removeUploadFiles(ref store.UploadRef) {
	base := s.uploadFileBase(ref.StreamID, ref.ID)
	for _, p := range []string{base + ".part", base} {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.log.Warn("remove upload file", "path", p, "err", err)
		}
	}
}

// createUploadFile is the default server.uploadCreateFile: it creates the
// empty .part file of a new upload, and its stream directory when missing.
func createUploadFile(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	return f.Close()
}

// uploadDirUnwritable reports a file error that means the server cannot
// write to the uploads volume (permissions or a read-only filesystem).
func uploadDirUnwritable(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS)
}

// uploadSpaceOK answers 507 insufficient_storage and returns false when the
// uploads volume has less than MinFreeBytes free, which includes a missing
// volume (statfs fails, 0 free).
func (s *server) uploadSpaceOK(w http.ResponseWriter) bool {
	if s.uploadFree(s.cfg.UploadsDir) < s.uploadLimits.MinFreeBytes {
		writeError(w, http.StatusInsufficientStorage, "insufficient_storage", "not enough free space on the server")
		return false
	}
	return true
}

// uploadIDParam returns the {id} URL parameter, lowercased so that it keys the
// upload lock like the stored id. A non-UUID id gets the same 404 as an
// unknown upload (the store casts ids to uuid).
func uploadIDParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "upload_not_found", "upload not found")
		return "", false
	}
	return strings.ToLower(id), true
}

// decodeUploadText decodes a JSON string field kept raw, because decoding into
// a string replaces invalid UTF-8 with U+FFFD. A missing or null field is "".
// ok is false for invalid UTF-8 or a NUL, which Postgres text cannot store;
// err is set when the field is not a string.
func decodeUploadText(raw json.RawMessage) (s string, ok bool, err error) {
	if len(raw) == 0 {
		return "", true, nil
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false, err
	}
	return s, utf8.Valid(raw) && !strings.ContainsRune(s, 0), nil
}

// handleUploadCreate registers a recording upload for the device's stream, or
// returns the stream's existing upload with the same client_id (resume).
func (s *server) handleUploadCreate(w http.ResponseWriter, r *http.Request) {
	dev, ok := s.deviceFromToken(w, r)
	if !ok {
		return
	}
	var req struct {
		ClientID   json.RawMessage `json:"client_id"`
		Filename   json.RawMessage `json:"filename"`
		SizeBytes  int64           `json:"size_bytes"`
		Start      string          `json:"start"`
		DurationMs int64           `json:"duration_ms"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	clientID, clientIDOK, err := decodeUploadText(req.ClientID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	filename, filenameOK, err := decodeUploadText(req.Filename)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	if n := utf8.RuneCountInString(clientID); !clientIDOK || n < 1 || n > 128 {
		writeError(w, http.StatusBadRequest, "invalid_client_id", "client_id must be 1 to 128 characters of valid UTF-8 without NUL")
		return
	}
	if n := utf8.RuneCountInString(filename); !filenameOK || n < 1 || n > 255 {
		writeError(w, http.StatusBadRequest, "invalid_filename", "filename must be 1 to 255 characters of valid UTF-8 without NUL")
		return
	}
	if req.SizeBytes <= 0 {
		writeError(w, http.StatusBadRequest, "invalid_size", "size_bytes must be positive")
		return
	}
	if req.SizeBytes > s.uploadLimits.MaxFileBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "file_too_large",
			fmt.Sprintf("size_bytes must not exceed %d", s.uploadLimits.MaxFileBytes))
		return
	}
	start, err := time.Parse(time.RFC3339Nano, req.Start)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_start", "start must be an RFC 3339 time with a zone offset")
		return
	}
	if req.DurationMs < 0 {
		writeError(w, http.StatusBadRequest, "invalid_duration", "duration_ms must not be negative")
		return
	}
	if !s.uploadSpaceOK(w) {
		return
	}

	u, created, evicted, err := s.st.CreateUpload(r.Context(), store.NewUpload{
		StreamID:   dev.Stream.ID,
		DeviceID:   dev.DeviceID,
		DeviceName: dev.DeviceName,
		ClientID:   clientID,
		Filename:   filename,
		SizeBytes:  req.SizeBytes,
		StartTS:    start,
		DurationMs: req.DurationMs,
	}, s.uploadLimits.MaxUnfinished)
	if errors.Is(err, store.ErrStreamNotFound) {
		// The token's stream was deleted after the token lookup.
		writeError(w, http.StatusUnauthorized, "invalid_token", "missing or invalid device token")
		return
	}
	if err != nil {
		s.internalError(w, "create upload", err)
		return
	}
	for _, ref := range evicted {
		s.removeUploadFiles(ref)
	}
	status := http.StatusOK
	if created {
		if err := s.uploadCreateFile(s.uploadPath(u)); err != nil {
			// The client may be gone by now; the row must not outlive the file.
			dctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
			if _, derr := s.st.DeleteUpload(dctx, u.StreamID, u.ID); derr != nil {
				s.log.Error("delete upload without a file", "upload", u.ID, "err", derr)
			}
			cancel()
			s.removeUploadFiles(store.UploadRef{ID: u.ID, StreamID: u.StreamID}) // e.g. created, then Close failed
			// A volume the server cannot write or that is full is a storage
			// problem for the device, not a transient error to retry.
			s.uploadStorageError(w, "create upload file", err)
			return
		}
		status = http.StatusCreated
	}
	writeJSON(w, status, uploadCreateBody{
		ID:            u.ID,
		Status:        u.Status,
		ReceivedBytes: uploadReceived(u),
		ChunkMaxBytes: s.uploadLimits.ChunkMaxBytes,
	})
}

// handleUploadGet reports the progress of an upload of the device's stream.
func (s *server) handleUploadGet(w http.ResponseWriter, r *http.Request) {
	dev, ok := s.deviceFromToken(w, r)
	if !ok {
		return
	}
	id, ok := uploadIDParam(w, r)
	if !ok {
		return
	}
	u, found, err := s.st.GetUpload(r.Context(), dev.Stream.ID, id)
	if err != nil {
		s.internalError(w, "get upload", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "upload_not_found", "upload not found")
		return
	}
	writeJSON(w, http.StatusOK, uploadStatusBody{
		ID:            u.ID,
		Status:        u.Status,
		ReceivedBytes: uploadReceived(u),
		SizeBytes:     u.SizeBytes,
	})
}

// handleUploadDelete cancels an unfinished upload of the device's stream: the
// row first, then its file. A complete upload is left to the panel.
func (s *server) handleUploadDelete(w http.ResponseWriter, r *http.Request) {
	dev, ok := s.deviceFromToken(w, r)
	if !ok {
		return
	}
	id, ok := uploadIDParam(w, r)
	if !ok {
		return
	}
	unlock, err := s.uploadLocks.lock(r.Context(), id)
	if err != nil {
		return // client went away; nothing to write
	}
	defer unlock()

	u, found, err := s.st.GetUpload(r.Context(), dev.Stream.ID, id)
	if err != nil {
		s.internalError(w, "get upload", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "upload_not_found", "upload not found")
		return
	}
	if u.Status == store.UploadStatusComplete {
		writeError(w, http.StatusConflict, "upload_complete", "a complete upload cannot be cancelled")
		return
	}
	deleted, err := s.st.DeleteUpload(r.Context(), u.StreamID, u.ID)
	if err != nil {
		s.internalError(w, "delete upload", err)
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, "upload_not_found", "upload not found")
		return
	}
	s.removeUploadFiles(store.UploadRef{ID: u.ID, StreamID: u.StreamID})
	w.WriteHeader(http.StatusNoContent)
}

// uploadWriteCtx is the context of a store write that must land even when the
// client has gone: net/http cancels r.Context() when reading the body fails
// (also after a stall) or the client disconnects.
func uploadWriteCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
}

// uploadStorageError answers a failed file operation on the uploads volume:
// 507 when the server cannot write there (permissions, read-only, full),
// otherwise 500.
func (s *server) uploadStorageError(w http.ResponseWriter, what string, err error) {
	if uploadDirUnwritable(err) || errors.Is(err, syscall.ENOSPC) {
		s.log.Error(what, "dir", s.cfg.UploadsDir, "err", err)
		writeError(w, http.StatusInsufficientStorage, "insufficient_storage", "the server cannot store uploads")
		return
	}
	s.internalError(w, what, err)
}

// openUploadPart opens the .part file of an unfinished upload and makes it
// agree with the database, which holds the confirmed byte count: bytes past
// received_bytes (written, never confirmed) are cut off, and a shorter file
// lowers received_bytes (u is updated). The file is never created: POST
// evicts rows and unlinks their files without the upload lock, so an upload
// whose file is gone is deleted and answered 404. On false the response has
// been written.
func (s *server) openUploadPart(w http.ResponseWriter, r *http.Request, u *store.Upload) (*os.File, bool) {
	f, err := os.OpenFile(s.uploadPath(*u), os.O_RDWR, 0)
	if errors.Is(err, fs.ErrNotExist) {
		ctx, cancel := uploadWriteCtx(r)
		defer cancel()
		if _, err := s.st.DeleteUpload(ctx, u.StreamID, u.ID); err != nil {
			s.log.Error("delete upload without a file", "upload", u.ID, "err", err)
		}
		writeError(w, http.StatusNotFound, "upload_not_found", "upload not found")
		return nil, false
	}
	if err != nil {
		s.uploadStorageError(w, "open upload file", err)
		return nil, false
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		s.internalError(w, "stat upload file", err)
		return nil, false
	}
	switch size := fi.Size(); {
	case size > u.ReceivedBytes:
		if err := f.Truncate(u.ReceivedBytes); err != nil {
			f.Close()
			s.internalError(w, "truncate upload file", err)
			return nil, false
		}
	case size < u.ReceivedBytes:
		s.log.Warn("upload file shorter than received_bytes", "upload", u.ID, "file_bytes", size, "received_bytes", u.ReceivedBytes)
		ctx, cancel := uploadWriteCtx(r)
		ok, err := s.st.SetUploadReceived(ctx, u.ID, size)
		cancel()
		if err != nil || !ok {
			f.Close()
			if err != nil {
				s.internalError(w, "set upload received", err)
			} else {
				writeError(w, http.StatusNotFound, "upload_not_found", "upload not found")
			}
			return nil, false
		}
		u.ReceivedBytes = size
	}
	return f, true
}

// stallReader reads r and fails a Read that receives nothing for stall: the
// connection's read deadline is moved before every Read, so a client that
// stops sending without closing the connection (dead TCP behind the proxy)
// releases the upload lock. Without deadline support (httptest) there is no
// limit.
func stallReader(w http.ResponseWriter, r io.Reader, stall time.Duration) io.Reader {
	return &stallingReader{rc: http.NewResponseController(w), r: r, stall: stall}
}

type stallingReader struct {
	rc    *http.ResponseController
	r     io.Reader
	stall time.Duration
}

func (s *stallingReader) Read(p []byte) (int, error) {
	_ = s.rc.SetReadDeadline(time.Now().Add(s.stall)) // http.ErrNotSupported: no deadline
	return s.r.Read(p)
}

// fileWriter keeps the error of a failed write, so that a disk failure is
// told apart from a broken request body in io.Copy's single error.
type fileWriter struct {
	f   *os.File
	err error
}

func (fw *fileWriter) Write(p []byte) (int, error) {
	n, err := fw.f.Write(p)
	if err != nil {
		fw.err = err
	}
	return n, err
}

// handleUploadChunk appends the body to an unfinished upload of the device's
// stream at ?offset=, which must equal received_bytes. Bytes received before
// the client breaks off or stalls are kept and confirmed.
func (s *server) handleUploadChunk(w http.ResponseWriter, r *http.Request) {
	dev, ok := s.deviceFromToken(w, r)
	if !ok {
		return
	}
	id, ok := uploadIDParam(w, r)
	if !ok {
		return
	}
	offset, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil || offset < 0 {
		writeError(w, http.StatusBadRequest, "invalid_offset", "offset must be an integer >= 0")
		return
	}
	unlock, err := s.uploadLocks.lock(r.Context(), id)
	if err != nil {
		return // client went away; nothing to write
	}
	defer unlock()

	u, found, err := s.st.GetUpload(r.Context(), dev.Stream.ID, id)
	if err != nil {
		s.internalError(w, "get upload", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "upload_not_found", "upload not found")
		return
	}
	if u.Status == store.UploadStatusComplete {
		writeOffsetMismatch(w, u.SizeBytes)
		return
	}
	f, ok := s.openUploadPart(w, r, &u)
	if !ok {
		return
	}
	defer f.Close()
	if offset != u.ReceivedBytes {
		writeOffsetMismatch(w, u.ReceivedBytes)
		return
	}
	limit := min(s.uploadLimits.ChunkMaxBytes, u.SizeBytes-u.ReceivedBytes)
	if r.ContentLength > limit {
		writeError(w, http.StatusRequestEntityTooLarge, "chunk_too_large", fmt.Sprintf("chunk must not exceed %d bytes", limit))
		return
	}
	if !s.uploadSpaceOK(w) {
		return
	}

	if _, err := f.Seek(u.ReceivedBytes, io.SeekStart); err != nil {
		s.internalError(w, "seek upload file", err)
		return
	}
	dst := &fileWriter{f: f}
	n, copyErr := io.Copy(dst, io.LimitReader(stallReader(w, r.Body, s.uploadLimits.Stall), limit+1))
	if n > limit {
		if err := f.Truncate(u.ReceivedBytes); err != nil {
			s.log.Warn("truncate upload file", "upload", id, "err", err)
		}
		writeError(w, http.StatusRequestEntityTooLarge, "chunk_too_large", fmt.Sprintf("chunk must not exceed %d bytes", limit))
		return
	}
	werr := dst.err
	if werr == nil && n > 0 {
		werr = f.Sync()
	}
	if werr != nil {
		// The disk failed, not the client: nothing of this chunk is confirmed.
		if err := f.Truncate(u.ReceivedBytes); err != nil {
			s.log.Warn("truncate upload file", "upload", id, "err", err)
		}
		s.uploadStorageError(w, "write upload file", werr)
		return
	}
	if n > 0 {
		ctx, cancel := uploadWriteCtx(r)
		ok, err := s.st.SetUploadReceived(ctx, id, u.ReceivedBytes+n)
		cancel()
		if err != nil {
			s.internalError(w, "set upload received", err)
			return
		}
		if !ok {
			// Deleted meanwhile (eviction by POST, cleanup).
			writeError(w, http.StatusNotFound, "upload_not_found", "upload not found")
			return
		}
	}
	if copyErr != nil {
		s.log.Info("upload chunk interrupted", "upload", id, "kept_bytes", n, "err", copyErr)
	}
	writeJSON(w, http.StatusOK, uploadChunkBody{ReceivedBytes: u.ReceivedBytes + n})
}

// handleUploadComplete verifies an upload whose bytes have all arrived (SHA-256
// of the whole file, then a playable MP4 with a video track) and publishes it.
// A failed check deletes the upload; repeating complete for a complete upload
// answers the same as the first time.
func (s *server) handleUploadComplete(w http.ResponseWriter, r *http.Request) {
	dev, ok := s.deviceFromToken(w, r)
	if !ok {
		return
	}
	id, ok := uploadIDParam(w, r)
	if !ok {
		return
	}
	var req struct {
		SHA256 string `json:"sha256"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	if !sha256Re.MatchString(req.SHA256) {
		writeError(w, http.StatusBadRequest, "invalid_sha256", "sha256 must be 64 hex characters")
		return
	}
	sum := strings.ToLower(req.SHA256)

	unlock, err := s.uploadLocks.lock(r.Context(), id)
	if err != nil {
		return // client went away; nothing to write
	}
	defer unlock()

	u, found, err := s.st.GetUpload(r.Context(), dev.Stream.ID, id)
	if err != nil {
		s.internalError(w, "get upload", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "upload_not_found", "upload not found")
		return
	}
	if u.Status == store.UploadStatusComplete {
		s.healCompleteUploadFile(u)
		if u.SHA256 != nil && *u.SHA256 == sum {
			writeJSON(w, http.StatusOK, uploadCompleteBody{ID: u.ID, Status: u.Status})
			return
		}
		writeError(w, http.StatusUnprocessableEntity, "checksum_mismatch", "sha256 does not match the uploaded file")
		return
	}
	f, ok := s.openUploadPart(w, r, &u)
	if !ok {
		return
	}
	defer f.Close()
	if u.ReceivedBytes < u.SizeBytes {
		writeOffsetMismatch(w, u.ReceivedBytes)
		return
	}

	// From here on the outcome is stored even if the client leaves (hashing
	// 2 GiB takes about a minute), so a retried complete gets the same answer.
	h := sha256.New()
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		s.internalError(w, "seek upload file", err)
		return
	}
	if _, err := io.Copy(h, f); err != nil {
		s.internalError(w, "hash upload file", err)
		return
	}
	if hex.EncodeToString(h.Sum(nil)) != sum {
		s.rejectUpload(r, u, "checksum mismatch")
		writeError(w, http.StatusUnprocessableEntity, "checksum_mismatch", "sha256 does not match the uploaded file")
		return
	}
	d, err := mp4probe.Duration(f)
	if err != nil {
		s.rejectUpload(r, u, err.Error())
		writeError(w, http.StatusUnprocessableEntity, "invalid_media", "the file is not a playable MP4 with a video track")
		return
	}

	part, final := s.uploadPath(u), s.uploadFileBase(u.StreamID, u.ID)
	if err := s.uploadPublishFile(part, final); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// Evicted while the file was checked: POST unlinks the .part
			// without the upload lock.
			writeError(w, http.StatusNotFound, "upload_not_found", "upload not found")
			return
		}
		s.internalError(w, "publish upload file", err)
		return
	}
	ctx, cancel := uploadWriteCtx(r)
	done, err := s.st.CompleteUpload(ctx, u.ID, sum, d.Milliseconds())
	cancel()
	if err != nil {
		// The row may be complete anyway (committed, then the error); the
		// next complete heals the file then.
		if rerr := os.Rename(final, part); rerr != nil {
			s.log.Error("unpublish upload file", "upload", u.ID, "err", rerr)
		}
		s.internalError(w, "complete upload", err)
		return
	}
	if !done {
		// Deleted while the file was checked (eviction by POST, cleanup).
		s.removeUploadFiles(store.UploadRef{ID: u.ID, StreamID: u.StreamID})
		writeError(w, http.StatusNotFound, "upload_not_found", "upload not found")
		return
	}
	s.log.Info("upload complete", "stream", u.StreamID, "upload", u.ID, "size", u.SizeBytes,
		"client_duration_ms", u.DurationMs, "moov_duration_ms", d.Milliseconds())
	writeJSON(w, http.StatusOK, uploadCompleteBody{ID: u.ID, Status: store.UploadStatusComplete})
}

// healCompleteUploadFile moves the file of a complete upload from .part to
// .mp4 when a complete whose store write failed after committing left it at
// .part.
func (s *server) healCompleteUploadFile(u store.Upload) {
	final := s.uploadPath(u)
	if _, err := os.Stat(final); !errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err := os.Rename(final+".part", final); err != nil {
		s.log.Error("complete upload without its file", "upload", u.ID, "err", err)
		return
	}
	s.log.Warn("complete upload file restored from .part", "upload", u.ID)
}

// rejectUpload deletes an upload that failed verification, the row first and
// then its files; the device starts over with POST.
func (s *server) rejectUpload(r *http.Request, u store.Upload, reason string) {
	ctx, cancel := uploadWriteCtx(r)
	defer cancel()
	if _, err := s.st.DeleteUpload(ctx, u.StreamID, u.ID); err != nil {
		s.log.Error("delete rejected upload", "upload", u.ID, "err", err)
	}
	s.removeUploadFiles(store.UploadRef{ID: u.ID, StreamID: u.StreamID})
	s.log.Info("upload rejected", "stream", u.StreamID, "upload", u.ID, "reason", reason)
}
