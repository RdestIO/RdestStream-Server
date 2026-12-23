// Package config loads server configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	// Embedded zone database: STATS_TZ resolves without zoneinfo in the image.
	_ "time/tzdata"
)

// Config holds all runtime configuration for the server.
type Config struct {
	ListenAddr        string // LISTEN_ADDR, default ":8080"
	DBURL             string // DB_URL, required
	AdminToken        string // ADMIN_TOKEN, optional (empty = no static token)
	PublicRTSPHost    string // PUBLIC_RTSP_HOST, required
	PublicRTSPPort    string // PUBLIC_RTSP_PORT, plain RTSP port, default "8554"
	PublicRTSPTLSPort string // PUBLIC_RTSP_TLS_PORT, RTSPS port, default "8322"
	PublicRTSPTLS     bool   // PUBLIC_RTSP_TLS, also advertise an rtsps:// URL
	PublicRTMPPort    string // PUBLIC_RTMP_PORT, default "1935"
	PublicSRTPort     string // PUBLIC_SRT_PORT, default "8890"
	PublicRTMPEnabled bool   // PUBLIC_RTMP_ENABLED, instance serves RTMP: rtmp_url for publishing and restream reads, default false
	PublicSRTEnabled  bool   // PUBLIC_SRT_ENABLED, instance serves SRT: srt_url for publishing and restream reads, default false

	// Local development only: Load skips ValidateStrict, so placeholder and
	// short secrets are accepted.
	DevMode bool // DEV_MODE, default false

	// Outgoing e-mail is configured.
	// Zitadel sends mail: EMAIL_ENABLED true or false, or, when it is
	// empty, whether SMTP_HOST is set.
	EmailEnabled bool

	// Zitadel settings written by the bootstrap service. They fill the
	// ZITADEL_* values the environment leaves empty, unless ZITADEL_ISSUER
	// names another issuer than the file; a missing file is an error only
	// with BOOTSTRAP_REQUIRED=true and ZITADEL_ISSUER empty.
	BootstrapFile string // BOOTSTRAP_FILE, default "/bootstrap/rdeststream.json"

	// Stage 2: Zitadel + viewer playback.
	ZitadelIssuer      string // ZITADEL_ISSUER, optional (JWT auth disabled when empty)
	ZitadelClientID    string // ZITADEL_CLIENT_ID, optional
	ZitadelAppClientID string // ZITADEL_APP_CLIENT_ID, optional (Android app's Native client; empty = no in-app login)
	ZitadelProjectID   string // ZITADEL_PROJECT_ID, optional
	ZitadelPAT         string // ZITADEL_PAT, optional (service-user PAT; empty degrades /admin/users)
	PlaybackSecret     string // PLAYBACK_SECRET, required (HMAC key for playback tokens)
	MediaMTXAPIURL     string // MEDIAMTX_API_URL, default "http://mediamtx:9997"
	PublicWHEPBase     string // PUBLIC_WHEP_BASE, default "http://localhost:8889" (browser WHEP playback)
	WebRTCPublicBase   string // WEBRTC_PUBLIC_BASE, default PUBLIC_WHEP_BASE (device WHIP publish; shares MediaMTX :8889)

	// Stage 5: recordings.
	MediaMTXPlaybackURL string // MEDIAMTX_PLAYBACK_URL, default "http://mediamtx:9996" (internal playback server)

	// Thumbnails + stats: internal RTSP endpoint of MediaMTX, read by
	// ffmpeg/ffprobe with a playback token the server mints per run.
	MediaMTXRTSPURL string // MEDIAMTX_RTSP_URL, default "rtsp://mediamtx:8554"

	// Most thumbnail captures (ffmpeg) running at once across streams.
	ThumbnailMaxConcurrent int // THUMBNAIL_MAX_CONCURRENT, default 8, at least 1

	// Shared secret MediaMTX presents to the auth hook as HTTP Basic
	// "mediamtx:<secret>" (userinfo of authHTTPAddress). Empty = the hook
	// answers any client on the compose network.
	MediaMTXHookSecret string // MEDIAMTX_HOOK_SECRET, optional

	// MediaMTX's recordings directory, mounted read-only in compose. The
	// server reads it for file sizes and to assemble seekable MP4s for the
	// recordings media endpoint. A missing dir degrades sizes to null and
	// playback to the MediaMTX proxy (no seeking).
	RecordingsDir string // RECORDINGS_DIR, default "/recordings"

	// Largest gap between two recording pieces (publisher sessions) of one
	// stream that still makes them one recording; 0 = every piece alone.
	RecordingJoinMaxGap time.Duration // RECORDING_JOIN_MAX_GAP, default 10m

	// Which pieces may join one recording besides the gap: "same-codec" (the
	// same tracks and codecs; picture parameters may differ) or "identical"
	// (also byte-identical codec parameters).
	RecordingJoinParams string // RECORDING_JOIN_PARAMS, default "same-codec"

	// Writable directory for recordings uploaded by the Android app:
	// <UploadsDir>/<stream id>/<upload id>.mp4 (.mp4.part while receiving).
	// Empty (test configs only) leaves the device upload routes unregistered;
	// a missing dir makes uploads answer 507.
	UploadsDir string // UPLOADS_DIR, default "/uploads"

	// Anti-abuse: max requests per client IP per minute across the whole
	// surface (SPA + API). 0 disables the global limiter.
	RateLimitPerMin int // RATE_LIMIT_PER_MIN, default 1500 (per client IP; the panel polls stats/thumbnails per stream)

	// Team-lead self-service quotas; 0 = no limit. Admins are not limited.
	LeadMaxStreamsPerTeam          int // LEAD_MAX_STREAMS_PER_TEAM, default 50: streams a lead may create in a team (counting every stream of the team)
	LeadMaxRecordingStreamsPerTeam int // LEAD_MAX_RECORDING_STREAMS_PER_TEAM, default 50: recording streams of a team at which a lead may not switch on another
	LeadInvitesPerDay              int // LEAD_INVITES_PER_DAY, default 100: account invitations per lead in any 24 h, counted in memory

	// Below this much free space on the recordings volume the server switches
	// recording off for every path, until free space is back above 1.5 times
	// the floor; 0 = no floor.
	RecordingsMinFreeMB int // RECORDINGS_MIN_FREE_MB, default 1024

	// Days after which audit entries, ended stream sessions and daily app
	// statistics are deleted (daily); 0 = never.
	RetentionDays int // RETENTION_DAYS, default 0

	// Reverse proxies whose X-Forwarded-For names the client: IP addresses,
	// CIDR prefixes and host names, comma-separated (ParseTrustedProxies).
	TrustedProxies string // TRUSTED_PROXIES; unset = DefaultTrustedProxies, empty = none

	// Android APK download offered from the panel. Empty APKPath disables it.
	APKPath    string // APK_PATH, path to the APK served for download
	AppVersion string // APP_VERSION, version label shown next to the download
	// Release notes the installed app shows as "what changes if I update".
	// Empty means changelog.json beside APK_PATH, which is the directory an
	// operator uploads a release into; GET /api/v1/app/changelog 404s when the
	// file is not there.
	ChangelogPath string // CHANGELOG_PATH, path to changelog.json

	// App usage statistics count calendar days in this zone.
	StatsTZ       string         // STATS_TZ, default "UTC"
	StatsLocation *time.Location // loaded from StatsTZ by Load; nil (test configs only) turns usage statistics off
}

// Load reads configuration from the environment and validates required values.
func Load() (*Config, error) {
	c := &Config{
		ListenAddr:        getenv("LISTEN_ADDR", ":8080"),
		DBURL:             os.Getenv("DB_URL"),
		AdminToken:        os.Getenv("ADMIN_TOKEN"),
		PublicRTSPHost:    os.Getenv("PUBLIC_RTSP_HOST"),
		PublicRTSPPort:    getenv("PUBLIC_RTSP_PORT", "8554"),
		PublicRTSPTLSPort: getenv("PUBLIC_RTSP_TLS_PORT", "8322"),
		PublicRTSPTLS:     boolEnv("PUBLIC_RTSP_TLS", false),
		PublicRTMPPort:    getenv("PUBLIC_RTMP_PORT", "1935"),
		PublicSRTPort:     getenv("PUBLIC_SRT_PORT", "8890"),
		PublicRTMPEnabled: boolEnv("PUBLIC_RTMP_ENABLED", false),
		PublicSRTEnabled:  boolEnv("PUBLIC_SRT_ENABLED", false),

		DevMode:       boolEnv("DEV_MODE", false),
		BootstrapFile: getenv("BOOTSTRAP_FILE", "/bootstrap/rdeststream.json"),

		ZitadelIssuer:      os.Getenv("ZITADEL_ISSUER"),
		ZitadelClientID:    os.Getenv("ZITADEL_CLIENT_ID"),
		ZitadelAppClientID: os.Getenv("ZITADEL_APP_CLIENT_ID"),
		ZitadelProjectID:   os.Getenv("ZITADEL_PROJECT_ID"),
		ZitadelPAT:         os.Getenv("ZITADEL_PAT"),
		PlaybackSecret:     os.Getenv("PLAYBACK_SECRET"),
		MediaMTXAPIURL:     getenv("MEDIAMTX_API_URL", "http://mediamtx:9997"),
		PublicWHEPBase:     getenv("PUBLIC_WHEP_BASE", "http://localhost:8889"),

		MediaMTXPlaybackURL: getenv("MEDIAMTX_PLAYBACK_URL", "http://mediamtx:9996"),

		MediaMTXRTSPURL:    getenv("MEDIAMTX_RTSP_URL", "rtsp://mediamtx:8554"),
		MediaMTXHookSecret: os.Getenv("MEDIAMTX_HOOK_SECRET"),
		RecordingsDir:      getenv("RECORDINGS_DIR", "/recordings"),
		UploadsDir:         getenv("UPLOADS_DIR", "/uploads"),
		RateLimitPerMin:    intEnv("RATE_LIMIT_PER_MIN", 1500),
		APKPath:            os.Getenv("APK_PATH"),
		AppVersion:         os.Getenv("APP_VERSION"),
		ChangelogPath:      os.Getenv("CHANGELOG_PATH"),

		StatsTZ: getenv("STATS_TZ", "UTC"),
	}

	// An external Zitadel sends mail with SMTP settings the server cannot
	// see; EMAIL_ENABLED says whether it does. Empty: SMTP_HOST decides,
	// which configures the bundled Zitadel's provider.
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv("EMAIL_ENABLED"))); v {
	case "":
		c.EmailEnabled = os.Getenv("SMTP_HOST") != ""
	case "true", "false":
		c.EmailEnabled = v == "true"
	default:
		return nil, fmt.Errorf("invalid EMAIL_ENABLED %q (true, false, or empty to follow SMTP_HOST)", v)
	}

	c.TrustedProxies = DefaultTrustedProxies
	if v, ok := os.LookupEnv("TRUSTED_PROXIES"); ok {
		c.TrustedProxies = v
	}

	// WHIP publish and WHEP playback share the same MediaMTX :8889 endpoint, so
	// WEBRTC_PUBLIC_BASE falls back to PUBLIC_WHEP_BASE when unset.
	c.WebRTCPublicBase = getenv("WEBRTC_PUBLIC_BASE", c.PublicWHEPBase)

	// BOOTSTRAP_REQUIRED (compose.yaml, with AUTH_DOMAIN): the issuer comes
	// from the bootstrap file unless the environment names one, so a missing
	// file is a failed bootstrap, whatever ADMIN_TOKEN holds.
	required := boolEnv("BOOTSTRAP_REQUIRED", false) && c.ZitadelIssuer == ""
	b, ok, err := ReadBootstrapFile(c.BootstrapFile)
	if err != nil {
		if required {
			return nil, fmt.Errorf("%w; see \"docker compose logs bootstrap\"", err)
		}
		return nil, err
	}
	if required && !ok {
		return nil, fmt.Errorf("bootstrap result %s missing; see \"docker compose logs bootstrap\"", c.BootstrapFile)
	}
	if ok {
		c.mergeBootstrap(b)
	}

	var missing []string
	for name, val := range map[string]string{
		"DB_URL":           c.DBURL,
		"PUBLIC_RTSP_HOST": c.PublicRTSPHost,
		"PLAYBACK_SECRET":  c.PlaybackSecret,
	} {
		if val == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing required environment variables: %s", strings.Join(missing, ", "))
	}

	// The static ADMIN_TOKEN is an all-powerful non-rotatable bearer, so it is
	// optional: prod should rely on Zitadel OIDC and leave it empty. At least
	// one authentication source must exist, though, or the API is unprotected.
	if c.AdminToken == "" && c.ZitadelIssuer == "" {
		return nil, fmt.Errorf("no authentication configured: set ZITADEL_ISSUER (recommended) and/or ADMIN_TOKEN")
	}

	if !c.DevMode {
		if err := c.ValidateStrict(); err != nil {
			return nil, err
		}
	}
	// In every mode: a proxy list that cannot be read would silently
	// change how clients are keyed (rate limits, logs).
	if _, _, err := ParseTrustedProxies(c.TrustedProxies); err != nil {
		return nil, fmt.Errorf("invalid TRUSTED_PROXIES: %w", err)
	}

	loc, err := time.LoadLocation(c.StatsTZ)
	if err != nil {
		return nil, fmt.Errorf("invalid STATS_TZ %q: %w", c.StatsTZ, err)
	}
	c.StatsLocation = loc

	for _, q := range []struct {
		key string
		def int
		dst *int
	}{
		{"LEAD_MAX_STREAMS_PER_TEAM", 50, &c.LeadMaxStreamsPerTeam},
		{"LEAD_MAX_RECORDING_STREAMS_PER_TEAM", 50, &c.LeadMaxRecordingStreamsPerTeam},
		{"LEAD_INVITES_PER_DAY", 100, &c.LeadInvitesPerDay},
		{"RECORDINGS_MIN_FREE_MB", 1024, &c.RecordingsMinFreeMB},
		{"RETENTION_DAYS", 0, &c.RetentionDays},
	} {
		if *q.dst, err = nonNegIntEnv(q.key, q.def); err != nil {
			return nil, err
		}
	}

	if c.ThumbnailMaxConcurrent, err = nonNegIntEnv("THUMBNAIL_MAX_CONCURRENT", 8); err != nil || c.ThumbnailMaxConcurrent < 1 {
		return nil, errors.New("invalid THUMBNAIL_MAX_CONCURRENT: a whole number of 1 or more is required")
	}

	gap := getenv("RECORDING_JOIN_MAX_GAP", "10m")
	if c.RecordingJoinMaxGap, err = time.ParseDuration(gap); err != nil || c.RecordingJoinMaxGap < 0 {
		return nil, fmt.Errorf("invalid RECORDING_JOIN_MAX_GAP %q", gap)
	}
	switch c.RecordingJoinParams = getenv("RECORDING_JOIN_PARAMS", "same-codec"); c.RecordingJoinParams {
	case "same-codec", "identical":
	default:
		return nil, fmt.Errorf("invalid RECORDING_JOIN_PARAMS %q (same-codec or identical)", c.RecordingJoinParams)
	}
	return c, nil
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// intEnv parses an integer env var; def when unset or unparseable.
func intEnv(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return def
}

// nonNegIntEnv parses a whole number of 0 or more; def when unset or empty.
func nonNegIntEnv(key string, def int) (int, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid %s: a whole number of 0 or more is required", key)
	}
	return n, nil
}

// boolEnv parses a boolean env var (true/1/yes, case-insensitive); def when unset.
func boolEnv(key string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "":
		return def
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
