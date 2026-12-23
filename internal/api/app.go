package api

import (
	"context"
	"fmt"
	"net/http"
	"os"

	"github.com/go-chi/chi/v5/middleware"

	"github.com/RdestIO/RdestStream-Server/internal/usage"
)

// appVersionInfo returns the version label and the APK's versionCode from the
// manifest (cached, fi is the APK's stat). APP_VERSION still overrides the
// label; the code always comes from the APK (0 when it cannot be read, and
// the client then falls back to comparing the label).
func (s *server) appVersionInfo(fi os.FileInfo) (string, int) {
	name, code := s.apkVersion.info(s.cfg.APKPath, fi)
	if s.cfg.AppVersion != "" {
		name = s.cfg.AppVersion
	}
	return name, code
}

// handleAppInfo reports whether an Android APK is available for download and,
// if so, its version label, versionCode, size and sha256. Public (the SPA
// shows the button on the main page before any per-stream action, and the
// installed app polls this to offer an in-app update).
func (s *server) handleAppInfo(w http.ResponseWriter, _ *http.Request) {
	body := map[string]any{"available": false}
	if s.cfg.APKPath != "" {
		if fi, err := os.Stat(s.cfg.APKPath); err == nil && !fi.IsDir() {
			version, code := s.appVersionInfo(fi)
			body = map[string]any{
				"available":    true,
				"version":      version,
				"version_code": code,
				"size_bytes":   fi.Size(),
				"sha256":       s.apkHash.sum(s.cfg.APKPath, fi),
			}
		}
	}
	writeJSON(w, http.StatusOK, body)
}

// handleAppDownload serves the configured APK as an attachment. Public: the
// client app is meant to be distributed, and a plain <a download> link cannot
// send an Authorization header. A response that starts a download
// (usage.CountsAsDownload) is counted for the served version once it is sent,
// on the day the request reached the handler.
func (s *server) handleAppDownload(w http.ResponseWriter, r *http.Request) {
	if s.cfg.APKPath == "" {
		writeError(w, http.StatusNotFound, "apk_unavailable", "no app build is configured")
		return
	}
	fi, err := os.Stat(s.cfg.APKPath)
	if err != nil || fi.IsDir() {
		writeError(w, http.StatusNotFound, "apk_unavailable", "no app build is available")
		return
	}
	name, code := s.appVersionInfo(fi)
	filename := "rdeststream.apk"
	if name != "" {
		filename = fmt.Sprintf("rdeststream-%s.apk", name)
	}
	w.Header().Set("Content-Type", "application/vnd.android.package-archive")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	started := s.usageNow()
	ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
	http.ServeFile(ww, r, s.cfg.APKPath)

	if s.usageWriter == nil || !usage.CountsAsDownload(r.Header.Get("Range"), ww.Status()) {
		return
	}
	day := usage.DayOf(started, s.usageLoc)
	client := usage.DownloadClient(requestAppInfo(r))
	s.usageWriter.submit("app download", func(ctx context.Context) error {
		return s.st.AddAppDownload(ctx, day, name, code, client)
	})
}
