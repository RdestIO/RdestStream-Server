package usage

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func validAppHeaders() http.Header {
	h := http.Header{}
	h.Set("X-Rdest-App-Version", "1.11.0")
	h.Set("X-Rdest-App-Version-Code", "41")
	h.Set("X-Rdest-Install-Id", "6F1C2E3A-5B1F-4C2E-9A77-0D3B2F6A9C10")
	h.Set("X-Rdest-Android-Sdk", "30")
	h.Set("X-Rdest-Android-Release", "11")
	h.Set("X-Rdest-Device-Model", "Cat S62 Pro")
	return h
}

var validAppInfo = AppInfo{
	InstallID:      "6f1c2e3a-5b1f-4c2e-9a77-0d3b2f6a9c10",
	AppVersion:     "1.11.0",
	AppVersionCode: 41,
	AndroidSDK:     30,
	AndroidRelease: "11",
	DeviceModel:    "Cat S62 Pro",
}

func TestParseAppInfoValid(t *testing.T) {
	if got := ParseAppInfo(validAppHeaders()); got != validAppInfo {
		t.Fatalf("ParseAppInfo(valid) = %+v, want %+v", got, validAppInfo)
	}
	if got := ParseAppInfo(http.Header{}); got != (AppInfo{}) {
		t.Fatalf("ParseAppInfo(empty) = %+v, want zero value", got)
	}
}

func TestParseAppInfoRules(t *testing.T) {
	const (
		version = "X-Rdest-App-Version"
		code    = "X-Rdest-App-Version-Code"
		install = "X-Rdest-Install-Id"
		sdk     = "X-Rdest-Android-Sdk"
		release = "X-Rdest-Android-Release"
		model   = "X-Rdest-Device-Model"
	)
	rep := strings.Repeat
	cases := []struct {
		name   string
		header string
		value  string
		want   func(*AppInfo)
	}{
		{"version with space", version, "1.11.0 beta", func(a *AppInfo) { a.AppVersion = "" }},
		{"version with slash", version, "1.11.0/x", func(a *AppInfo) { a.AppVersion = "" }},
		{"version 33 chars", version, rep("1", 33), func(a *AppInfo) { a.AppVersion = "" }},
		{"version 32 chars", version, rep("1", 32), func(a *AppInfo) { a.AppVersion = rep("1", 32) }},
		{"version plus and hyphen", version, "1.11.0+build-7", func(a *AppInfo) { a.AppVersion = "1.11.0+build-7" }},

		{"code zero", code, "0", func(a *AppInfo) { a.AppVersionCode = 0 }},
		{"code negative", code, "-1", func(a *AppInfo) { a.AppVersionCode = 0 }},
		{"code with plus sign", code, "+41", func(a *AppInfo) { a.AppVersionCode = 0 }},
		{"code with letter", code, "41a", func(a *AppInfo) { a.AppVersionCode = 0 }},
		{"code 2^31", code, "2147483648", func(a *AppInfo) { a.AppVersionCode = 0 }},
		{"code 11 digits", code, "99999999999", func(a *AppInfo) { a.AppVersionCode = 0 }},
		{"code 2^31-1", code, "2147483647", func(a *AppInfo) { a.AppVersionCode = 2147483647 }},

		{"install not a uuid", install, "not-a-uuid", func(a *AppInfo) { a.InstallID = "" }},
		{"install without hyphens", install, "6f1c2e3a5b1f4c2e9a770d3b2f6a9c10", func(a *AppInfo) { a.InstallID = "" }},
		{"install with g", install, "6f1c2e3a-5b1f-4c2e-9a77-0d3b2f6a9c1g", func(a *AppInfo) { a.InstallID = "" }},

		{"sdk zero", sdk, "0", func(a *AppInfo) { a.AndroidSDK = 0 }},
		{"sdk 1000", sdk, "1000", func(a *AppInfo) { a.AndroidSDK = 0 }},
		{"sdk decimal", sdk, "30.0", func(a *AppInfo) { a.AndroidSDK = 0 }},
		{"sdk 999", sdk, "999", func(a *AppInfo) { a.AndroidSDK = 999 }},

		{"release 17 chars", release, rep("1", 17), func(a *AppInfo) { a.AndroidRelease = "" }},
		{"release raw control", release, "1\x01", func(a *AppInfo) { a.AndroidRelease = "" }},
		{"release encoded control", release, "1%01", func(a *AppInfo) { a.AndroidRelease = "" }},
		{"release trailing carriage return", release, "14%0D", func(a *AppInfo) { a.AndroidRelease = "" }},
		{"release 193 raw chars", release, rep(" ", 191) + "14", func(a *AppInfo) { a.AndroidRelease = "" }},
		{"release 192 raw chars", release, rep(" ", 190) + "14", func(a *AppInfo) { a.AndroidRelease = "14" }},
		{"release dotted", release, "8.1.0", func(a *AppInfo) { a.AndroidRelease = "8.1.0" }},
		{"release encoded digits", release, "%31%34", func(a *AppInfo) { a.AndroidRelease = "14" }},
		{"release padded", release, " 14 ", func(a *AppInfo) { a.AndroidRelease = "14" }},
		{"release 16 emoji", release, rep("%F0%9F%98%80", 16), func(a *AppInfo) { a.AndroidRelease = rep("\U0001F600", 16) }},

		{"model padded", model, "  Cat S62 Pro  ", func(a *AppInfo) { a.DeviceModel = "Cat S62 Pro" }},
		{"model encoded spaces", model, "Cat%20S62%20Pro", func(a *AppInfo) { a.DeviceModel = "Cat S62 Pro" }},
		{"model plus kept", model, "Xiaomi Redmi%20Note+12", func(a *AppInfo) { a.DeviceModel = "Xiaomi Redmi Note+12" }},
		{"model encoded percent", model, "100%25", func(a *AppInfo) { a.DeviceModel = "100%" }},
		{"model 64 two-byte runes", model, rep("%C5%BC", 64), func(a *AppInfo) { a.DeviceModel = rep("ż", 64) }},
		{"model 64 emoji", model, rep("%F0%9F%98%80", 64), func(a *AppInfo) { a.DeviceModel = rep("\U0001F600", 64) }},
		{"model 768 raw chars", model, rep(" ", 761) + "Pixel 8", func(a *AppInfo) { a.DeviceModel = "Pixel 8" }},
		{"model 65 two-byte runes", model, rep("%C5%BC", 65), func(a *AppInfo) { a.DeviceModel = "" }},
		{"model 65 chars", model, rep("a", 65), func(a *AppInfo) { a.DeviceModel = "" }},
		{"model 769 raw chars", model, rep(" ", 762) + "Pixel 8", func(a *AppInfo) { a.DeviceModel = "" }},
		{"model blank", model, "   ", func(a *AppInfo) { a.DeviceModel = "" }},
		{"model bad escape", model, "%zz", func(a *AppInfo) { a.DeviceModel = "" }},
		{"model encoded invalid utf-8", model, "%FF", func(a *AppInfo) { a.DeviceModel = "" }},
		{"model encoded nul", model, "Pixel%00", func(a *AppInfo) { a.DeviceModel = "" }},
		{"model trailing line feed", model, "Pixel%0A", func(a *AppInfo) { a.DeviceModel = "" }},
		{"model leading tab", model, "%09Pixel", func(a *AppInfo) { a.DeviceModel = "" }},
		{"model trailing next line", model, "Pixel%C2%85", func(a *AppInfo) { a.DeviceModel = "" }},
		{"model no-break space trimmed", model, "%C2%A0Pixel", func(a *AppInfo) { a.DeviceModel = "Pixel" }},
		{"model raw nul", model, "Pixel\x00", func(a *AppInfo) { a.DeviceModel = "" }},
		{"model raw del", model, "Pixel\x7f", func(a *AppInfo) { a.DeviceModel = "" }},
		{"model raw invalid utf-8", model, "\xff\xfe", func(a *AppInfo) { a.DeviceModel = "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := validAppHeaders()
			h.Set(tc.header, tc.value)
			want := validAppInfo
			tc.want(&want)
			if got := ParseAppInfo(h); got != want {
				t.Fatalf("%s=%q: got %+v, want %+v", tc.header, tc.value, got, want)
			}
		})
	}
}

func TestParseSourceReport(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		query     string
		source    string
		recording *bool
	}{
		{"source=screen&local_recording=1", "screen", &yes},
		{"source=usb_grabber&local_recording=0", "usb_grabber", &no},
		{"local_recording=1", "", &yes},
		{"source=screen", "screen", nil},
		{"source=hdmi&local_recording=yes", "", nil},
		{"local_recording=true", "", nil},
		{"", "", nil},
	}
	for _, tc := range cases {
		q, err := url.ParseQuery(tc.query)
		if err != nil {
			t.Fatalf("ParseQuery(%q): %v", tc.query, err)
		}
		source, recording := ParseSourceReport(q)
		if source != tc.source {
			t.Errorf("%q: source = %q, want %q", tc.query, source, tc.source)
		}
		switch {
		case tc.recording == nil && recording != nil:
			t.Errorf("%q: local_recording = %v, want nil", tc.query, *recording)
		case tc.recording != nil && recording == nil:
			t.Errorf("%q: local_recording = nil, want %v", tc.query, *tc.recording)
		case tc.recording != nil && *recording != *tc.recording:
			t.Errorf("%q: local_recording = %v, want %v", tc.query, *recording, *tc.recording)
		}
	}
}
