package usage

import "testing"

func TestCountsAsDownload(t *testing.T) {
	cases := []struct {
		rangeHeader string
		status      int
		want        bool
	}{
		{"", 200, true},
		{"", 304, false},
		{"", 404, false},
		{"bytes=0-", 206, true},
		{"bytes=0-99", 206, true},
		{"bytes=0-0", 206, true},
		{"bytes=0-10, 20-30", 206, true},
		{"bytes=100-", 206, false},
		{"bytes=100-199", 206, false},
		{"bytes=-500", 206, false},
		{"bytes=0-", 416, false},
		{"bytes=100-", 200, false},
		{"items=0-", 200, false},
	}
	for _, tc := range cases {
		if got := CountsAsDownload(tc.rangeHeader, tc.status); got != tc.want {
			t.Errorf("CountsAsDownload(%q, %d) = %v, want %v", tc.rangeHeader, tc.status, got, tc.want)
		}
	}
}

func TestDownloadClient(t *testing.T) {
	if got := DownloadClient(AppInfo{InstallID: testInstall}); got != "app" {
		t.Errorf("with install id: %q, want app", got)
	}
	if got := DownloadClient(AppInfo{AppVersion: "1.11.0"}); got != "other" {
		t.Errorf("without install id: %q, want other", got)
	}
}
