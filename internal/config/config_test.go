package config

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// setRequiredEnv sets the required variables with short values, which only
// DEV_MODE accepts.
func setRequiredEnv(t *testing.T) {
	t.Helper()
	for k, v := range map[string]string{
		"DEV_MODE":           "true",
		"BOOTSTRAP_FILE":     filepath.Join(t.TempDir(), "absent.json"),
		"BOOTSTRAP_REQUIRED": "",
		"DB_URL":             "postgres://test",
		"PUBLIC_RTSP_HOST":   "rtsp.example.test",
		"PLAYBACK_SECRET":    "playback",
		"ADMIN_TOKEN":        "admin",
	} {
		t.Setenv(k, v)
	}
}

func TestLoadSelfHostingSettings(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		setStrictEnv(t)
		for _, k := range []string{"BOOTSTRAP_FILE", "SMTP_HOST", "PUBLIC_RTMP_ENABLED", "PUBLIC_SRT_ENABLED"} {
			t.Setenv(k, "")
		}
		c, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if c.DevMode || c.EmailEnabled || c.PublicRTMPEnabled || c.PublicSRTEnabled {
			t.Errorf("DevMode, EmailEnabled, PublicRTMPEnabled, PublicSRTEnabled = %v, %v, %v, %v; want all false",
				c.DevMode, c.EmailEnabled, c.PublicRTMPEnabled, c.PublicSRTEnabled)
		}
		if c.BootstrapFile != "/bootstrap/rdeststream.json" {
			t.Errorf("BootstrapFile = %q, want /bootstrap/rdeststream.json", c.BootstrapFile)
		}
	})
	t.Run("set", func(t *testing.T) {
		setStrictEnv(t)
		path := filepath.Join(t.TempDir(), "rdeststream.json")
		setEnv(t, map[string]string{
			"BOOTSTRAP_FILE":      path,
			"SMTP_HOST":           "smtp.example.test",
			"PUBLIC_RTMP_ENABLED": "true",
			"PUBLIC_SRT_ENABLED":  "true",
		})
		c, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if !c.EmailEnabled || !c.PublicRTMPEnabled || !c.PublicSRTEnabled {
			t.Errorf("EmailEnabled, PublicRTMPEnabled, PublicSRTEnabled = %v, %v, %v; want all true",
				c.EmailEnabled, c.PublicRTMPEnabled, c.PublicSRTEnabled)
		}
		if c.BootstrapFile != path {
			t.Errorf("BootstrapFile = %q, want %q", c.BootstrapFile, path)
		}
	})
}

// EMAIL_ENABLED declares whether Zitadel sends mail: empty leaves it to
// SMTP_HOST, true and false decide; any other value stops the start.
func TestLoadEmailEnabled(t *testing.T) {
	for _, tc := range []struct {
		email, smtp string
		want        bool
		wantErr     bool
	}{
		{"", "", false, false},
		{"", "smtp.example.test", true, false},
		{"true", "", true, false},
		{"TRUE", "", true, false},
		{"false", "smtp.example.test", false, false},
		{" false ", "", false, false},
		{"yes", "", false, true},
		{"0", "smtp.example.test", false, true},
	} {
		setStrictEnv(t)
		setEnv(t, map[string]string{"EMAIL_ENABLED": tc.email, "SMTP_HOST": tc.smtp})
		c, err := Load()
		switch {
		case tc.wantErr:
			if err == nil || !strings.Contains(err.Error(), "EMAIL_ENABLED") {
				t.Errorf("EMAIL_ENABLED=%q SMTP_HOST=%q: err %v, want one naming EMAIL_ENABLED", tc.email, tc.smtp, err)
			}
		case err != nil:
			t.Errorf("EMAIL_ENABLED=%q SMTP_HOST=%q: %v", tc.email, tc.smtp, err)
		case c.EmailEnabled != tc.want:
			t.Errorf("EMAIL_ENABLED=%q SMTP_HOST=%q: EmailEnabled %v, want %v", tc.email, tc.smtp, c.EmailEnabled, tc.want)
		}
	}
}

func TestLoadStatsTZ(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("STATS_TZ", "")
		c, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if c.StatsTZ != "UTC" {
			t.Errorf("StatsTZ = %q, want UTC", c.StatsTZ)
		}
		if c.StatsLocation != time.UTC {
			t.Errorf("StatsLocation = %v, want time.UTC", c.StatsLocation)
		}
	})
	t.Run("Europe/Warsaw", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("STATS_TZ", "Europe/Warsaw")
		c, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if c.StatsLocation == nil || c.StatsLocation.String() != "Europe/Warsaw" {
			t.Errorf("StatsLocation = %v, want Europe/Warsaw", c.StatsLocation)
		}
	})
	t.Run("unknown zone", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("STATS_TZ", "Mars/Olympus")
		c, err := Load()
		if err == nil {
			t.Fatalf("Load = %+v, want an error", c)
		}
		if !strings.Contains(err.Error(), "STATS_TZ") {
			t.Errorf("error %q does not name STATS_TZ", err)
		}
	})
}

func TestLoadZitadelAppClientID(t *testing.T) {
	t.Run("set", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("ZITADEL_APP_CLIENT_ID", "app-1")
		c, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if c.ZitadelAppClientID != "app-1" {
			t.Errorf("ZitadelAppClientID = %q, want app-1", c.ZitadelAppClientID)
		}
	})
	t.Run("empty", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("ZITADEL_APP_CLIENT_ID", "")
		c, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if c.ZitadelAppClientID != "" {
			t.Errorf("ZitadelAppClientID = %q, want empty", c.ZitadelAppClientID)
		}
	})
}

func TestLoadRecordingJoinMaxGap(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{"", 10 * time.Minute},
		{"90s", 90 * time.Second},
		{"0", 0},
	} {
		t.Run("value "+tc.value, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("RECORDING_JOIN_MAX_GAP", tc.value)
			c, err := Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if c.RecordingJoinMaxGap != tc.want {
				t.Errorf("RecordingJoinMaxGap = %v, want %v", c.RecordingJoinMaxGap, tc.want)
			}
		})
	}
	for _, value := range []string{"abc", "-1m"} {
		t.Run("invalid "+value, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("RECORDING_JOIN_MAX_GAP", value)
			c, err := Load()
			if err == nil {
				t.Fatalf("Load = %+v, want an error", c)
			}
			if !strings.Contains(err.Error(), "RECORDING_JOIN_MAX_GAP") {
				t.Errorf("error %q does not name RECORDING_JOIN_MAX_GAP", err)
			}
		})
	}
}

func TestLoadRecordingJoinParams(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{"", "same-codec"},
		{"same-codec", "same-codec"},
		{"identical", "identical"},
	} {
		t.Run("value "+tc.value, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("RECORDING_JOIN_PARAMS", tc.value)
			c, err := Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if c.RecordingJoinParams != tc.want {
				t.Errorf("RecordingJoinParams = %q, want %q", c.RecordingJoinParams, tc.want)
			}
		})
	}
	for _, value := range []string{"strict", "Identical", "same_codec"} {
		t.Run("invalid "+value, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("RECORDING_JOIN_PARAMS", value)
			c, err := Load()
			if err == nil {
				t.Fatalf("Load = %+v, want an error", c)
			}
			if !strings.Contains(err.Error(), "RECORDING_JOIN_PARAMS") {
				t.Errorf("error %q does not name RECORDING_JOIN_PARAMS", err)
			}
		})
	}
}

func TestLoadThumbnailMaxConcurrent(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  int
	}{{"", 8}, {"1", 1}, {"20", 20}} {
		t.Run("value "+tc.value, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("THUMBNAIL_MAX_CONCURRENT", tc.value)
			c, err := Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if c.ThumbnailMaxConcurrent != tc.want {
				t.Errorf("ThumbnailMaxConcurrent = %d, want %d", c.ThumbnailMaxConcurrent, tc.want)
			}
		})
	}
	for _, value := range []string{"0", "-1", "abc"} {
		t.Run("invalid "+value, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("THUMBNAIL_MAX_CONCURRENT", value)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), "THUMBNAIL_MAX_CONCURRENT") {
				t.Fatalf("Load error = %v, want one naming THUMBNAIL_MAX_CONCURRENT", err)
			}
		})
	}
}

// READ_USER and READ_PASS are no longer read: an upgraded .env that still
// sets them loads, and one without them too.
func TestLoadIgnoresFormerReadCredentials(t *testing.T) {
	setStrictEnv(t)
	t.Setenv("READ_USER", "")
	t.Setenv("READ_PASS", "")
	if _, err := Load(); err != nil {
		t.Fatalf("Load without READ_USER/READ_PASS: %v", err)
	}
	t.Setenv("READ_USER", "viewer")
	t.Setenv("READ_PASS", "short")
	if _, err := Load(); err != nil {
		t.Fatalf("Load with a short READ_PASS: %v", err)
	}
}
