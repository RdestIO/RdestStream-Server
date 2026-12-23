// API response shapes, mirroring docs/api.md.

export interface AppConfig {
  issuer: string;
  client_id: string;
  /** false: Zitadel sends no mail; e-mail invitations are unavailable.
   *  Absent counts as enabled. */
  email_enabled?: boolean;
  /** true: ADMIN_TOKEN is set, the login page offers its token form. */
  admin_token_enabled?: boolean;
}

export interface TeamRef {
  id: string;
  name: string;
  /** '#rrggbb' or '' (no color). */
  color: string;
}

export type UserState = 'active' | 'inactive' | 'deleted';
export type MemberRole = 'member' | 'lead';

/** Team membership of the logged-in user (GET /me). */
export interface MyTeam extends TeamRef {
  role: MemberRole;
}

export interface MeResponse {
  sub: string;
  is_admin: boolean;
  /** What the caller's public view links go by (the users cache). */
  public_link_admin: boolean;
  teams: MyTeam[];
}

export interface ViewerDevice {
  name: string;
  last_seen_at: string | null;
}

export type StreamKind = 'device' | 'external';

/** GET /api/v1/app. Every field but `available` is absent when no APK is
 *  configured or readable. */
export interface AppInfo {
  available: boolean;
  version?: string;
  /** APK versionCode; 0 when the manifest could not be read. */
  version_code?: number;
  size_bytes?: number;
  /** Lowercase hex sha256 of the served APK; '' when it could not be read. */
  sha256?: string;
}

export interface ViewerStream {
  id: string;
  name: string;
  path: string;
  kind: StreamKind;
  comment: string;
  online: boolean;
  stop_reason: string | null;
  stop_reason_at: string | null;
  device: ViewerDevice | null;
  team: TeamRef | null;
}

export interface AdminDevice {
  id: string;
  name: string;
  last_seen_at: string | null;
}

/** Full stream object incl. publish credentials — returned only by stream
 *  creation and GET /admin/streams/{id}/credentials, never by the list.
 *  `rtsps_url`, `rtmp_url` and `srt_url` are '' when the instance does not
 *  offer that protocol. */
export interface StreamBody {
  id: string;
  name: string;
  path: string;
  kind: StreamKind;
  comment: string;
  rtsp_url: string;
  rtsps_url: string;
  whip_url: string;
  rtmp_url: string;
  srt_url: string;
  publish_username: string;
  publish_password: string;
  record_enabled: boolean;
}

/** Admin list entry — no publish credentials (the list is polled). */
export interface AdminStream {
  id: string;
  name: string;
  path: string;
  kind: StreamKind;
  comment: string;
  record_enabled: boolean;
  device: AdminDevice | null;
  team: TeamRef | null;
}

/** One team chip on a user row (GET /admin/users). */
export interface UserTeamRef extends TeamRef {
  role: MemberRole;
}

/** Users-cache row (GET /admin/users). */
export interface AdminUser {
  sub: string;
  email: string;
  display_name: string;
  username: string;
  state: UserState;
  /** Zitadel locked sign-in after too many wrong passwords or codes; state stays 'active'. */
  locked: boolean;
  is_admin: boolean;
  blocked: boolean;
  teams: UserTeamRef[];
  synced_at: string | null;
}

export interface DirectoryStatus {
  configured: boolean;
  degraded: boolean;
  last_sync_at: string | null;
}

export interface AdminUsersResponse {
  users: AdminUser[];
  total: number;
  directory: DirectoryStatus;
}

export interface TeamSummary {
  id: string;
  name: string;
  /** '#rrggbb' or '' (no color). */
  color: string;
  created_at: string;
  member_count: number;
  stream_count: number;
}

export interface TeamMember {
  user_sub: string;
  display_name?: string;
  email?: string;
  role: MemberRole;
  added_at: string;
  added_by?: string;
  /** '' / absent = unknown (sub never seen in the directory cache). */
  state?: UserState;
}

export interface BatchAddResult {
  added: string[];
  failed: { user_sub: string; error: string }[];
}

export interface TeamStreamRef {
  id: string;
  name: string;
  path: string;
}

export interface TeamDetail {
  team: { id: string; name: string; color: string; created_at: string };
  members: TeamMember[];
  streams: TeamStreamRef[];
}

/** Team detail as seen by its lead — GET /api/v1/teams/{id} (no streams). */
export interface LeadTeamDetail {
  team: { id: string; name: string; color: string; created_at: string };
  members: TeamMember[];
}

/** One directory entry from GET /api/v1/users (lead member-picker search). */
export interface UserSearchResult {
  sub: string;
  display_name: string;
  email: string;
}

/** StreamBody + team ref — the team-lead create and record-toggle response
 *  shape (the stream is always assigned when a lead can act on it). */
export interface TeamStreamBody extends StreamBody {
  team: TeamRef;
}

export interface PinResponse {
  pin: string;
  expires_at: string;
}

export interface ViewSummary {
  id: string;
  name: string;
  stream_count: number;
  created_at: string;
}

/** A view owned by someone else, shared to at least one of the caller's
 *  teams (GET /views "shared"). `teams` lists only the sharing teams the
 *  caller belongs to, not every team the view is shared with. */
export interface SharedViewSummary {
  id: string;
  name: string;
  stream_count: number;
  created_at: string;
  owner_name: string;
  teams: TeamRef[];
}

export interface ViewStreamInfo {
  id: string;
  /** '' when not accessible. */
  name: string;
  /** Present only when accessible. */
  kind?: StreamKind;
  /** Present only when accessible. */
  comment?: string;
  /** Present only when accessible. */
  path?: string;
  online: boolean;
  stop_reason: string | null;
  stop_reason_at: string | null;
  accessible: boolean;
}

export interface ViewDetail {
  id: string;
  name: string;
  /** True only for the owner; a shared recipient always gets false
   *  (read-only — rename/edit-streams/delete stay owner-only). */
  editable: boolean;
  /** The owner's display name from the users cache; '' if unknown/unset. */
  owner_name: string;
  streams: ViewStreamInfo[];
}

/** GET /views/{id}/public — owner-only. `slug`/`url` are '' when unpublished. */
export interface PublicViewLinkState {
  published: boolean;
  slug: string;
  url: string;
}

/** GET /public/views/{slug} (anonymous, session-gated) — same per-stream
 *  shape as the authenticated view detail, but `accessible` is computed
 *  against the view OWNER's team access, not the (anonymous) visitor's. */
export interface PublicViewDetail {
  name: string;
  streams: ViewStreamInfo[];
}

export interface StreamStats {
  online: boolean;
  /** Seconds since the publisher connected; null when offline/unknown. */
  uptime_seconds: number | null;
  /** Ingest rate; null on the first sample after (re)connect or offline. */
  bitrate_kbps: number | null;
  /** e.g. "1280x720"; null when ffprobe could not determine it. */
  resolution: string | null;
  viewers: number | null;
  /** Track codecs from MediaMTX, e.g. ["H264"]; null when offline. */
  tracks: string[] | null;
}

export interface PlaybackResponse {
  whep_url: string;
  username: string;
  password: string;
  expires_at: string;
}

export type RecordingSource = 'server' | 'app';

export interface Recording {
  source: RecordingSource;
  /** Upload id; only for source "app". */
  id?: string;
  /** Name of the uploading device (may be empty); only for source "app". */
  device_name?: string;
  /** RFC 3339 start timestamp (also the media lookup key). */
  start: string;
  duration_seconds: number;
  /** Admin-set label of the recording; null = default display. */
  name: string | null;
  /** On-disk size of the recording's files; null when they are not visible. */
  size_bytes: number | null;
  /** Number of publisher sessions joined into the recording; only for source "server". */
  piece_count?: number;
  /** RFC 3339 wall-clock end of the last piece; only for source "server". */
  end?: string;
  /** The last piece is still being written; only for source "server". */
  in_progress?: boolean;
}

export interface AdminStats {
  sampled_at: string;
  disk: {
    total_bytes: number;
    free_bytes: number;
    used_bytes: number;
    recordings_bytes: number;
    uploads_bytes: number;
    /** Recording is off for every stream: free space below RECORDINGS_MIN_FREE_MB. */
    recording_paused?: boolean;
  };
  streams: {
    paths: number;
    online: number;
    viewers: number;
    bytes_in_total: number;
    bytes_out_total: number;
  };
  system: {
    load1: number;
    load5: number;
    load15: number;
    cpus: number;
    mem_total_bytes: number;
    mem_available_bytes: number;
    uptime_seconds: number;
  };
}

export type AppStatsDays = 7 | 30 | 90;

/**
 * GET /api/v1/admin/app-stats. Days are "YYYY-MM-DD" calendar days in the
 * server's STATS_TZ; lists come sorted by count descending, null = unknown.
 */
export interface AppStats {
  days: AppStatsDays;
  since: string;
  /** First day of any statistics row; null while nothing was recorded. */
  collecting_since: string | null;
  totals: {
    active_installs: number;
    paired_installs: number;
    streaming_installs: number;
    active_teams: number;
    active_streams: number;
    sessions: number;
    stream_seconds: number;
    /** null when the period has no closed session. */
    median_session_seconds: number | null;
  };
  /** One row per day of the period, oldest first. */
  per_day: {
    day: string;
    active_installs: number;
    sessions: number;
    stream_seconds: number;
  }[];
  versions: {
    app_version: string | null;
    app_version_code: number | null;
    installs: number;
  }[];
  /** Days without activity have no rows. */
  versions_per_day: {
    day: string;
    app_version: string | null;
    installs: number;
  }[];
  android: { sdk: number | null; release: string | null; installs: number }[];
  /** At most 15 models, then "other" with the rest. */
  models: { model: string | null; installs: number }[];
  downloads: {
    app_version: string | null;
    app_version_code: number | null;
    app: number;
    other: number;
  }[];
  protocols: { protocol: string; sessions: number }[];
  stream_kinds: { kind: string; sessions: number }[];
  sources: { source: string | null; sessions: number }[];
  local_recording: { yes: number; no: number; unknown: number };
  /** "open" counts the sessions still running. */
  end_reasons: { reason: string; sessions: number }[];
  /** Buckets "1", "2-5", "6-20", "21+", always in that order. */
  frequency: { bucket: string; installs: number }[];
}

export interface AuditEntry {
  id: number;
  at: string;
  actor_sub: string;
  actor_name?: string;
  action: string;
  target: string;
  details: Record<string, unknown>;
}

export interface AuditResponse {
  entries: AuditEntry[];
  next_before: number | null;
}

/** Organization invite (admin list). `token` is present only while pending. */
export type OrgInviteStatus = 'pending' | 'used' | 'expired' | 'revoked';

export interface OrgInvite {
  id: string;
  note: string;
  status: OrgInviteStatus;
  token?: string;
  created_by: string;
  created_by_name: string;
  created_at: string;
  expires_at: string;
  used_at: string | null;
  used_by_sub: string;
  /** null until redeemed, and again once that team was deleted. */
  team: { id: string; name: string } | null;
}

/** GET /api/v1/public/invites/{token} — only while pending. */
export interface PublicInviteDetail {
  expires_at: string;
}

export interface InviteRegisterRequest {
  email: string;
  display_name: string;
  password: string;
  team_name: string;
  /** '#rrggbb' from TEAM_COLOR_PALETTE. */
  team_color: string;
}

export interface InviteRegisterResponse {
  email: string;
  display_name: string;
  team_id: string;
  team_name: string;
}

/** Restream state of one stream (admin and team-lead endpoints).
 *  While disabled every field except `enabled` and `path` is ''; `rtsps_url`
 *  is also '' when the instance offers no RTSPS, and `srt_url` / `rtmp_url`
 *  when it does not serve SRT / RTMP. The embed link and iframe
 *  code are built by the panel from window.location.origin. */
export interface RestreamInfo {
  enabled: boolean;
  path: string;
  username: string;
  key: string;
  rtsp_url: string;
  rtsps_url: string;
  whep_url: string;
  srt_url: string;
  rtmp_url: string;
}

/** POST /api/v1/public/restream/{path}/playback (no auth). */
export interface PublicRestreamPlayback {
  name: string;
  kind: StreamKind;
  online: boolean;
  whep_url: string;
  username: string;
  password: string;
  expires_at: string;
  stop_reason: string | null;
  stop_reason_at: string | null;
}

/** POST /api/v1/public/restream/{path}/status (no auth). */
export interface PublicRestreamStatus {
  kind: StreamKind;
  online: boolean;
  stop_reason: string | null;
  stop_reason_at: string | null;
}

/** Which endpoint family a restream call uses: admin, or a team lead's team. */
export type RestreamScope = 'admin' | { teamId: string };
