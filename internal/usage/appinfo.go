// Package usage holds the database-free logic of app usage statistics.
package usage

import (
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// AppInfo is what the Android app reports about itself in X-Rdest-* request
// headers. A zero field means the header was missing or failed its rule.
type AppInfo struct {
	InstallID, AppVersion       string
	AppVersionCode, AndroidSDK  int
	AndroidRelease, DeviceModel string
}

const (
	headerAppVersion     = "X-Rdest-App-Version"
	headerAppVersionCode = "X-Rdest-App-Version-Code"
	headerInstallID      = "X-Rdest-Install-Id"
	headerAndroidSDK     = "X-Rdest-Android-Sdk"
	headerAndroidRelease = "X-Rdest-Android-Release"
	headerDeviceModel    = "X-Rdest-Device-Model"
)

var (
	appVersionRe = regexp.MustCompile(`^[0-9A-Za-z.+-]{1,32}$`)
	decimalRe    = regexp.MustCompile(`^[0-9]{1,10}$`)
)

// ParseAppInfo validates each X-Rdest-* header on its own. An invalid or
// missing header leaves its field empty and never fails the request; no value
// is shortened to fit.
func ParseAppInfo(h http.Header) AppInfo {
	var info AppInfo
	if v := h.Get(headerAppVersion); appVersionRe.MatchString(v) {
		info.AppVersion = v
	}
	info.AppVersionCode = parseDecimal(h.Get(headerAppVersionCode), 2147483647)
	info.InstallID = parseUUID(h.Get(headerInstallID))
	info.AndroidSDK = parseDecimal(h.Get(headerAndroidSDK), 999)
	info.AndroidRelease = parseEncodedText(h.Get(headerAndroidRelease), 192, 16)
	info.DeviceModel = parseEncodedText(h.Get(headerDeviceModel), 768, 64)
	return info
}

// parseDecimal accepts digits only (no sign, no spaces) in 1..limit; 0 otherwise.
func parseDecimal(v string, limit int64) int {
	if !decimalRe.MatchString(v) {
		return 0
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 1 || n > limit {
		return 0
	}
	return int(n)
}

// parseUUID accepts the hyphenated 8-4-4-4-12 hex form in any letter case
// and returns it in lower case; "" otherwise.
func parseUUID(v string) string {
	if len(v) != 36 {
		return ""
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return ""
			}
		default:
			if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
				return ""
			}
		}
	}
	return strings.ToLower(v)
}

// parseEncodedText decodes a percent-encoded UTF-8 header value (the app
// encodes every byte outside 0x20-0x7E and '%' itself). The raw value is
// limited to maxRaw bytes; the decoded value must be valid UTF-8 without
// control characters (anywhere, also at either end) and, with surrounding
// whitespace trimmed, of 1..maxRunes runes. "" otherwise.
func parseEncodedText(raw string, maxRaw, maxRunes int) string {
	if len(raw) > maxRaw {
		return ""
	}
	v, err := url.PathUnescape(raw)
	if err != nil || !utf8.ValidString(v) {
		return ""
	}
	if strings.IndexFunc(v, unicode.IsControl) >= 0 {
		return ""
	}
	v = strings.TrimSpace(v)
	if v == "" || utf8.RuneCountInString(v) > maxRunes {
		return ""
	}
	return v
}

// ParseSourceReport reads the source and local_recording parameters the app
// appends to its state polls while publishing. Each is independent: an
// absent or unknown source gives "", an absent or invalid local_recording
// gives nil.
func ParseSourceReport(q url.Values) (source string, localRecording *bool) {
	switch s := q.Get("source"); s {
	case "screen", "usb_grabber":
		source = s
	}
	switch q.Get("local_recording") {
	case "1":
		v := true
		localRecording = &v
	case "0":
		v := false
		localRecording = &v
	}
	return source, localRecording
}
