package usage

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// DownloadRow is an app_downloads_daily row.
type DownloadRow struct {
	Day            time.Time
	AppVersion     string
	AppVersionCode int
	Client         string // "app" | "other"
	Count          int64
}

// CountsAsDownload reports whether a GET /app/download response starts a
// download: status 200 or 206, and either no Range header or a bytes range
// whose first range (before any ',') starts at byte 0. Later ranges of the
// same download do not count.
func CountsAsDownload(rangeHeader string, status int) bool {
	if status != http.StatusOK && status != http.StatusPartialContent {
		return false
	}
	if rangeHeader == "" {
		return true
	}
	spec, ok := strings.CutPrefix(rangeHeader, "bytes=")
	if !ok {
		return false
	}
	first, _, _ := strings.Cut(spec, ",")
	start, _, ok := strings.Cut(first, "-")
	if !ok {
		return false
	}
	start = strings.TrimSpace(start)
	if start == "" {
		return false
	}
	n, err := strconv.ParseInt(start, 10, 64)
	return err == nil && n == 0
}

// DownloadClient is "app" for a request with a valid X-Rdest-Install-Id
// (app 1.11.0 and later), "other" otherwise.
func DownloadClient(info AppInfo) string {
	if info.InstallID != "" {
		return "app"
	}
	return "other"
}
