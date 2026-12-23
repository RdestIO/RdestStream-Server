import type {
  AdminStats,
  AdminStream,
  AdminUsersResponse,
  AppConfig,
  AppInfo,
  AppStats,
  AppStatsDays,
  AuditResponse,
  BatchAddResult,
  InviteRegisterRequest,
  InviteRegisterResponse,
  LeadTeamDetail,
  MeResponse,
  MemberRole,
  OrgInvite,
  PinResponse,
  PlaybackResponse,
  PublicInviteDetail,
  PublicRestreamPlayback,
  PublicRestreamStatus,
  PublicViewDetail,
  PublicViewLinkState,
  Recording,
  RestreamInfo,
  RestreamScope,
  SharedViewSummary,
  StreamBody,
  StreamKind,
  StreamStats,
  TeamDetail,
  TeamMember,
  TeamRef,
  TeamStreamBody,
  TeamSummary,
  UserSearchResult,
  UserState,
  ViewDetail,
  ViewSummary,
  ViewerStream,
} from './types';

export class ApiError extends Error {
  constructor(
    public readonly status: number,
    public readonly code: string,
    message: string,
  ) {
    super(message);
    this.name = 'ApiError';
  }
}

interface ApiHooks {
  getToken(): string | null;
  onUnauthorized(): void;
}

let hooks: ApiHooks = {
  getToken: () => null,
  onUnauthorized: () => {},
};

export function configureApi(h: ApiHooks): void {
  hooks = h;
}

async function parseError(resp: Response): Promise<ApiError> {
  let code = 'unknown_error';
  let message = `HTTP ${resp.status}`;
  try {
    const body = (await resp.json()) as { error?: string; message?: string };
    if (body.error) code = body.error;
    if (body.message) message = body.message;
  } catch {
    // non-JSON error body
  }
  return new ApiError(resp.status, code, message);
}

/** Every request is aborted after this long unless it opts out (noTimeout). */
const FETCH_TIMEOUT_MS = 15_000;

interface FetchOptions {
  /**
   * Skip FETCH_TIMEOUT_MS, for calls the server may legitimately run longer
   * than that (Zitadel round trips with their own, longer bounds).
   */
  noTimeout?: boolean;
}

/**
 * Adds the FETCH_TIMEOUT_MS abort signal to init, combined with a caller's
 * own signal when there is one. A timeout rejects fetch like a network
 * error. Browsers without AbortSignal.timeout get no timeout.
 */
function withTimeout(init: RequestInit, opts: FetchOptions = {}): RequestInit {
  if (opts.noTimeout || typeof AbortSignal.timeout !== 'function') return init;
  const timeout = AbortSignal.timeout(FETCH_TIMEOUT_MS);
  let signal: AbortSignal = timeout;
  if (init.signal) {
    signal =
      typeof AbortSignal.any === 'function'
        ? AbortSignal.any([init.signal, timeout])
        : init.signal;
  }
  return { ...init, signal };
}

async function apiFetch<T>(
  path: string,
  init: RequestInit = {},
  opts: FetchOptions = {},
): Promise<T> {
  const headers = new Headers(init.headers);
  const token = hooks.getToken();
  if (token) headers.set('Authorization', `Bearer ${token}`);
  const resp = await fetch(path, withTimeout({ ...init, headers }, opts));
  if (resp.status === 401) {
    hooks.onUnauthorized();
    throw await parseError(resp);
  }
  if (!resp.ok) throw await parseError(resp);
  if (resp.status === 204) return undefined as T;
  return (await resp.json()) as T;
}

/** Public endpoint (no auth): OIDC settings for the SPA. */
export async function fetchConfig(): Promise<AppConfig> {
  const resp = await fetch('/api/v1/config', withTimeout({}));
  if (!resp.ok) throw await parseError(resp);
  return (await resp.json()) as AppConfig;
}

/**
 * Identity check with an explicit token (used during login, before the
 * session is stored). Throws ApiError; status 401 means invalid token.
 */
export async function fetchMe(token: string): Promise<MeResponse> {
  const resp = await fetch(
    '/api/v1/me',
    withTimeout({ headers: { Authorization: `Bearer ${token}` } }),
  );
  if (!resp.ok) throw await parseError(resp);
  return (await resp.json()) as MeResponse;
}

const json = (body: unknown): RequestInit => ({
  headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify(body),
});

/** Base URL of the restream endpoints for a stream. */
function restreamBase(scope: RestreamScope, streamId: string): string {
  const sid = encodeURIComponent(streamId);
  return scope === 'admin'
    ? `/api/v1/admin/streams/${sid}/restream`
    : `/api/v1/teams/${encodeURIComponent(scope.teamId)}/streams/${sid}/restream`;
}

export const api = {
  streams: () => apiFetch<{ streams: ViewerStream[] }>('/api/v1/streams'),

  playback: (id: string) =>
    apiFetch<PlaybackResponse>(
      `/api/v1/streams/${encodeURIComponent(id)}/playback`,
      { method: 'POST' },
    ),

  streamStats: (id: string) =>
    apiFetch<StreamStats>(`/api/v1/streams/${encodeURIComponent(id)}/stats`),

  /** Live stats for every visible stream in one call (for fast list polling). */
  streamsStats: () =>
    apiFetch<{ stats: Record<string, StreamStats> }>('/api/v1/streams/stats'),

  views: () =>
    apiFetch<{ views: ViewSummary[]; shared: SharedViewSummary[] }>(
      '/api/v1/views',
    ),

  createView: (name: string, streamIds: string[]) =>
    apiFetch<ViewSummary>('/api/v1/views', {
      method: 'POST',
      ...json({ name, stream_ids: streamIds }),
    }),

  viewDetail: (id: string) =>
    apiFetch<ViewDetail>(`/api/v1/views/${encodeURIComponent(id)}`),

  updateView: (id: string, changes: { name?: string; stream_ids?: string[] }) =>
    apiFetch<ViewSummary>(`/api/v1/views/${encodeURIComponent(id)}`, {
      method: 'PUT',
      ...json(changes),
    }),

  deleteView: (id: string) =>
    apiFetch<void>(`/api/v1/views/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),

  /** Owner only: current team-shares of a view. */
  viewShares: (id: string) =>
    apiFetch<{ teams: TeamRef[] }>(
      `/api/v1/views/${encodeURIComponent(id)}/shares`,
    ),

  /** Owner only: replaces the full share set (empty array unshares from everyone). */
  setViewShares: (id: string, teamIds: string[]) =>
    apiFetch<{ teams: TeamRef[] }>(
      `/api/v1/views/${encodeURIComponent(id)}/shares`,
      { method: 'PUT', ...json({ team_ids: teamIds }) },
    ),

  /** Owner only: current public-link state (published + slug/url, '' when not). */
  viewPublicState: (id: string) =>
    apiFetch<PublicViewLinkState>(`/api/v1/views/${encodeURIComponent(id)}/public`),

  /**
   * Owner + admin-or-team-lead: publish (or rotate) the view's public link.
   * Publishing again immediately invalidates the previous slug. Throws 400
   * invalid_password (<8 or >72 bytes), 403 not_publisher.
   */
  setViewPublic: (id: string, password: string) =>
    apiFetch<{ slug: string; url: string }>(
      `/api/v1/views/${encodeURIComponent(id)}/public`,
      { method: 'PUT', ...json({ password }) },
    ),

  /** Owner + admin-or-team-lead: unpublish (delete) the view's public link. */
  deleteViewPublic: (id: string) =>
    apiFetch<void>(`/api/v1/views/${encodeURIComponent(id)}/public`, {
      method: 'DELETE',
    }),

  adminStreams: () => apiFetch<{ streams: AdminStream[] }>('/api/v1/admin/streams'),

  appInfo: () => apiFetch<AppInfo>('/api/v1/app'),

  streamCredentials: (id: string) =>
    apiFetch<StreamBody>(
      `/api/v1/admin/streams/${encodeURIComponent(id)}/credentials`,
    ),

  createStream: (name: string, kind: 'device' | 'external') =>
    apiFetch<StreamBody>('/api/v1/admin/streams', {
      method: 'POST',
      ...json({ name, kind }),
    }),

  deleteStream: (id: string) =>
    apiFetch<void>(`/api/v1/admin/streams/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),

  setStreamTeam: (id: string, teamId: string | null) =>
    apiFetch<AdminStream>(`/api/v1/admin/streams/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      ...json({ team_id: teamId }),
    }),

  setStreamRecording: (id: string, enabled: boolean) =>
    apiFetch<AdminStream>(`/api/v1/admin/streams/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      ...json({ record_enabled: enabled }),
    }),

  setStreamComment: (id: string, comment: string) =>
    apiFetch<AdminStream>(`/api/v1/admin/streams/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      ...json({ comment }),
    }),

  recordings: (id: string) =>
    apiFetch<{ recordings: Recording[] }>(
      `/api/v1/streams/${encodeURIComponent(id)}/recordings`,
    ),

  /**
   * Admin: permanently deletes a recording (every file of every piece, and
   * its label). end is the recording's end as listed: the server answers 409
   * recording_changed when the recording no longer ends there.
   */
  deleteRecording: (id: string, start: string, end?: string) => {
    const q = new URLSearchParams({ start });
    if (end) q.set('end', end);
    return apiFetch<void>(
      `/api/v1/admin/streams/${encodeURIComponent(id)}/recordings?${q.toString()}`,
      { method: 'DELETE' },
    );
  },

  /** Admin: names a recording; an empty name clears the label. */
  setRecordingLabel: (id: string, start: string, name: string) =>
    apiFetch<void>(
      `/api/v1/admin/streams/${encodeURIComponent(id)}/recordings/label`,
      { method: 'PUT', ...json({ start, name }) },
    ),

  /** Admin: permanently deletes an app-uploaded recording. */
  deleteUpload: (id: string, uid: string) =>
    apiFetch<void>(
      `/api/v1/admin/streams/${encodeURIComponent(id)}/uploads/${encodeURIComponent(uid)}`,
      { method: 'DELETE' },
    ),

  /** Admin: names an app-uploaded recording; an empty name clears the label. */
  setUploadLabel: (id: string, uid: string, name: string) =>
    apiFetch<void>(
      `/api/v1/admin/streams/${encodeURIComponent(id)}/uploads/${encodeURIComponent(uid)}/label`,
      { method: 'PUT', ...json({ name }) },
    ),

  createPin: (id: string) =>
    apiFetch<PinResponse>(
      `/api/v1/admin/streams/${encodeURIComponent(id)}/pins`,
      { method: 'POST' },
    ),

  deleteDevice: (id: string) =>
    apiFetch<void>(`/api/v1/admin/devices/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),

  /**
   * Admin: remotely stop a running stream. The paired phone picks up the
   * command on its next poll (~10s) and ends its session gracefully. Throws
   * ApiError 409 (no_device) when the stream has no paired device.
   */
  stopStream: (id: string) =>
    apiFetch<void>(`/api/v1/admin/streams/${encodeURIComponent(id)}/stop`, {
      method: 'POST',
    }),

  adminStats: () => apiFetch<AdminStats>('/api/v1/admin/stats'),

  adminAppStats: (days: AppStatsDays) =>
    apiFetch<AppStats>(`/api/v1/admin/app-stats?days=${days}`),

  adminUsers: (params?: {
    q?: string;
    state?: UserState;
    noTeam?: boolean;
    limit?: number;
    offset?: number;
  }) => {
    const sp = new URLSearchParams();
    if (params?.q) sp.set('q', params.q);
    if (params?.state) sp.set('state', params.state);
    if (params?.noTeam) sp.set('no_team', 'true');
    if (params?.limit !== undefined) sp.set('limit', String(params.limit));
    if (params?.offset !== undefined) sp.set('offset', String(params.offset));
    const qs = sp.toString();
    return apiFetch<AdminUsersResponse>(`/api/v1/admin/users${qs ? `?${qs}` : ''}`);
  },

  /**
   * Admin: manual full directory sync. Throws 503 zitadel_pat_missing when
   * unconfigured. No client timeout: the server allows the sync 30 s.
   */
  syncUsers: () =>
    apiFetch<{ synced: number; marked_deleted: number; last_sync_at: string | null }>(
      '/api/v1/admin/users/sync',
      { method: 'POST' },
      { noTimeout: true },
    ),

  /**
   * Admin: creates a new Zitadel account (invite e-mail or a starter
   * password). Throws 400 invalid_email/invalid_mode/invalid_password/
   * password_policy, 409 email_taken, 503 zitadel_write_unavailable.
   * No client timeout: two sequential Zitadel writes (account, invite code)
   * of up to 10 s each.
   */
  createUser: (body: { email: string; display_name?: string; mode: 'invite' | 'password'; password?: string }) =>
    apiFetch<{ sub: string; email: string; display_name: string; invite_sent: boolean }>(
      '/api/v1/admin/users',
      { method: 'POST', ...json(body) },
      { noTimeout: true },
    ),

  deactivateUser: (sub: string) =>
    apiFetch<void>(`/api/v1/admin/users/${encodeURIComponent(sub)}/deactivate`, { method: 'POST' }),

  reactivateUser: (sub: string) =>
    apiFetch<void>(`/api/v1/admin/users/${encodeURIComponent(sub)}/reactivate`, { method: 'POST' }),
  unlockUser: (sub: string) =>
    apiFetch<void>(`/api/v1/admin/users/${encodeURIComponent(sub)}/unlock`, { method: 'POST' }),

  deleteUser: (sub: string) =>
    apiFetch<void>(`/api/v1/admin/users/${encodeURIComponent(sub)}`, { method: 'DELETE' }),

  /**
   * Admin: purges a deleted-user tombstone row from the local users cache
   * (not an account deletion — that already happened). Throws
   * 404 user_not_found, 409 not_deleted (target isn't a tombstone).
   */
  purgeUser: (sub: string) =>
    apiFetch<void>(`/api/v1/admin/users/${encodeURIComponent(sub)}/purge`, { method: 'POST' }),

  grantAdmin: (sub: string) =>
    apiFetch<void>(`/api/v1/admin/users/${encodeURIComponent(sub)}/admin`, { method: 'POST' }),

  /**
   * No client timeout: two sequential Zitadel calls (grant search, then
   * delete or update) of up to 10 s each.
   */
  revokeAdmin: (sub: string) =>
    apiFetch<void>(
      `/api/v1/admin/users/${encodeURIComponent(sub)}/admin`,
      { method: 'DELETE' },
      { noTimeout: true },
    ),

  teams: () => apiFetch<{ teams: TeamSummary[] }>('/api/v1/admin/teams'),

  createTeam: (name: string) =>
    apiFetch<{ id: string; name: string; created_at: string }>(
      '/api/v1/admin/teams',
      { method: 'POST', ...json({ name }) },
    ),

  teamDetail: (id: string) =>
    apiFetch<TeamDetail>(`/api/v1/admin/teams/${encodeURIComponent(id)}`),

  /** Admin: set the team display color ('#rrggbb'), or '' to clear it. */
  setTeamColor: (id: string, color: string) =>
    apiFetch<{ id: string; name: string; color: string; created_at: string }>(
      `/api/v1/admin/teams/${encodeURIComponent(id)}`,
      { method: 'PATCH', ...json({ color }) },
    ),

  deleteTeam: (id: string) =>
    apiFetch<void>(`/api/v1/admin/teams/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),

  /** Organization invites (admin): single-use 24 h links that register a new lead + team. */
  createInvite: (note: string) =>
    apiFetch<OrgInvite>('/api/v1/admin/invites', { method: 'POST', ...json({ note }) }),

  listInvites: () => apiFetch<{ invites: OrgInvite[] }>('/api/v1/admin/invites'),

  revokeInvite: (id: string) =>
    apiFetch<OrgInvite>(`/api/v1/admin/invites/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),

  addTeamMember: (teamId: string, userSub: string, opts?: { role?: MemberRole; force?: boolean }) =>
    apiFetch<void>(`/api/v1/admin/teams/${encodeURIComponent(teamId)}/members`, {
      method: 'PUT',
      ...json({ user_sub: userSub, role: opts?.role, force: opts?.force }),
    }),

  /** Admin: batch member add; per-item failures land in the result. */
  addTeamMembers: (teamId: string, subs: string[], force = false) =>
    apiFetch<BatchAddResult>(`/api/v1/admin/teams/${encodeURIComponent(teamId)}/members`, {
      method: 'PUT',
      ...json({ members: subs.map((s) => ({ user_sub: s })), force }),
    }),

  renameTeam: (id: string, name: string) =>
    apiFetch<{ id: string; name: string; color: string; created_at: string }>(
      `/api/v1/admin/teams/${encodeURIComponent(id)}`,
      { method: 'PATCH', ...json({ name }) },
    ),

  removeTeamMember: (teamId: string, userSub: string) =>
    apiFetch<void>(
      `/api/v1/admin/teams/${encodeURIComponent(teamId)}/members/${encodeURIComponent(userSub)}`,
      { method: 'DELETE' },
    ),

  /** Admin: change a member's role within a team. */
  setTeamMemberRole: (teamId: string, sub: string, role: MemberRole) =>
    apiFetch<TeamMember>(
      `/api/v1/admin/teams/${encodeURIComponent(teamId)}/members/${encodeURIComponent(sub)}`,
      { method: 'PATCH', ...json({ role }) },
    ),

  /** Team lead: own-team detail (no streams) — GET /api/v1/teams/{id}. */
  leadTeamDetail: (id: string) =>
    apiFetch<LeadTeamDetail>(`/api/v1/teams/${encodeURIComponent(id)}`),

  /** Team lead: add a member to a team they lead. */
  leadAddMember: (teamId: string, userSub: string) =>
    apiFetch<void>(`/api/v1/teams/${encodeURIComponent(teamId)}/members`, {
      method: 'PUT', ...json({ user_sub: userSub }),
    }),

  /** Team lead: remove a (non-lead) member from a team they lead. */
  leadRemoveMember: (teamId: string, sub: string) =>
    apiFetch<void>(`/api/v1/teams/${encodeURIComponent(teamId)}/members/${encodeURIComponent(sub)}`, {
      method: 'DELETE',
    }),

  /**
   * Team lead: invite a brand-new user by e-mail straight into a team they
   * lead (e-mail invite only — no mode/password, unlike admin's createUser).
   * Throws 400 invalid_email, 404 team_not_found, 403 not_team_lead,
   * 503 zitadel_write_unavailable, 409 email_taken. `member_added` is false
   * when the account was created but the membership write itself failed
   * (e.g. the team vanished concurrently) — the account exists either way.
   * No client timeout: same two Zitadel writes as createUser.
   */
  leadInviteUser: (teamId: string, body: { email: string; display_name?: string }) =>
    apiFetch<{
      sub: string;
      email: string;
      display_name: string;
      invite_sent: boolean;
      member_added: boolean;
    }>(
      `/api/v1/teams/${encodeURIComponent(teamId)}/invites`,
      { method: 'POST', ...json(body) },
      { noTimeout: true },
    ),

  /** Team lead: search the user directory for the add-member picker. */
  leadSearchUsers: (q: string) =>
    apiFetch<{ users: UserSearchResult[] }>(
      `/api/v1/users?q=${encodeURIComponent(q)}&limit=50`,
    ),

  /** Team lead: create a stream already assigned to a team they lead. */
  leadCreateStream: (teamId: string, name: string, kind: StreamKind) =>
    apiFetch<TeamStreamBody>(
      `/api/v1/teams/${encodeURIComponent(teamId)}/streams`,
      { method: 'POST', ...json({ name, kind }) },
    ),

  /** Team lead: full stream object incl. publish credentials, for a stream
   *  belonging to a team they lead. */
  leadStreamCredentials: (teamId: string, streamId: string) =>
    apiFetch<StreamBody>(
      `/api/v1/teams/${encodeURIComponent(teamId)}/streams/${encodeURIComponent(streamId)}/credentials`,
    ),

  /** Team lead: generate a one-time pairing PIN for a stream they lead. */
  leadCreatePin: (teamId: string, streamId: string) =>
    apiFetch<PinResponse>(
      `/api/v1/teams/${encodeURIComponent(teamId)}/streams/${encodeURIComponent(streamId)}/pins`,
      { method: 'POST' },
    ),

  /**
   * Team lead: remotely stop a running stream they lead (same semantics as
   * the admin endpoint). Throws ApiError 409 (no_device) when the stream has
   * no paired device.
   */
  leadStopStream: (teamId: string, streamId: string) =>
    apiFetch<void>(
      `/api/v1/teams/${encodeURIComponent(teamId)}/streams/${encodeURIComponent(streamId)}/stop`,
      { method: 'POST' },
    ),

  /** Team lead: toggle recording for a stream they lead. */
  leadSetStreamRecording: (teamId: string, streamId: string, enabled: boolean) =>
    apiFetch<TeamStreamBody>(
      `/api/v1/teams/${encodeURIComponent(teamId)}/streams/${encodeURIComponent(streamId)}`,
      { method: 'PATCH', ...json({ record_enabled: enabled }) },
    ),

  /** Team lead: delete a stream they lead (same semantics as the admin
   *  delete endpoint). Throws ApiError 404 (stream_not_found) for an
   *  unknown/cross-team stream, 403 (not_team_lead) if the caller doesn't
   *  lead the team. */
  leadDeleteStream: (teamId: string, streamId: string) =>
    apiFetch<void>(
      `/api/v1/teams/${encodeURIComponent(teamId)}/streams/${encodeURIComponent(streamId)}`,
      { method: 'DELETE' },
    ),

  /** Team lead: unpair the device of a stream they lead (204). Throws
   *  ApiError 404 device_not_found when no device is paired. */
  leadUnpairDevice: (teamId: string, streamId: string) =>
    apiFetch<void>(
      `/api/v1/teams/${encodeURIComponent(teamId)}/streams/${encodeURIComponent(streamId)}/device`,
      { method: 'DELETE' },
    ),

  /**
   * Restream (admin or team lead): restream state + read URLs.
   * Throws 403 not_team_lead / 404 stream_not_found like the other stream
   * endpoints of the same scope.
   */
  getRestream: (scope: RestreamScope, streamId: string) =>
    apiFetch<RestreamInfo>(restreamBase(scope, streamId)),

  /** Enables (fresh key) or disables (clears the key) restream. Idempotent. */
  setRestream: (scope: RestreamScope, streamId: string, enabled: boolean) =>
    apiFetch<RestreamInfo>(restreamBase(scope, streamId), {
      method: 'PUT',
      ...json({ enabled }),
    }),

  /** New key; old links stop working. Throws 409 restream_disabled. */
  rotateRestream: (scope: RestreamScope, streamId: string) =>
    apiFetch<RestreamInfo>(`${restreamBase(scope, streamId)}/rotate`, {
      method: 'POST',
    }),

  audit: (params?: {
    actor?: string;
    action?: string;
    target?: string;
    from?: string;
    to?: string;
    before?: number;
    limit?: number;
  }) => {
    const sp = new URLSearchParams();
    if (params?.actor) sp.set('actor', params.actor);
    if (params?.action) sp.set('action', params.action);
    if (params?.target) sp.set('target', params.target);
    if (params?.from) sp.set('from', params.from);
    if (params?.to) sp.set('to', params.to);
    if (params?.before !== undefined) sp.set('before', String(params.before));
    if (params?.limit !== undefined) sp.set('limit', String(params.limit));
    const qs = sp.toString();
    return apiFetch<AuditResponse>(`/api/v1/admin/audit${qs ? `?${qs}` : ''}`);
  },
};

/**
 * Fetches a live-stream thumbnail (JPEG) as a Blob. The endpoint requires
 * the Authorization header, so the <img> element cannot load it directly —
 * callers turn the Blob into an object URL. 404 (thumbnail_unavailable)
 * means the stream is offline or the frame grab failed.
 */
export async function fetchThumbnail(id: string): Promise<Blob> {
  const headers = new Headers();
  const token = hooks.getToken();
  if (token) headers.set('Authorization', `Bearer ${token}`);
  const resp = await fetch(
    `/api/v1/streams/${encodeURIComponent(id)}/thumbnail`,
    withTimeout({ headers }),
  );
  if (resp.status === 401) {
    hooks.onUnauthorized();
    throw await parseError(resp);
  }
  if (!resp.ok) throw await parseError(resp);
  return resp.blob();
}

/**
 * Public view endpoints (anonymous visitors of a published /p/{slug} link):
 * no Zitadel identity, no Bearer token. Session state lives entirely in the
 * `pv_session_<slug>` HttpOnly cookie the browser attaches automatically on
 * same-origin requests — these call plain `fetch` instead of `apiFetch`,
 * which would otherwise attach an `Authorization` header from whatever admin
 * session happens to be logged into this browser/tab. A public visitor must
 * never send that, and an admin previewing their own public link must not
 * silently get owner-authenticated access through it either.
 */
async function publicFetch<T>(
  path: string,
  init: RequestInit = {},
  opts: FetchOptions = {},
): Promise<T> {
  const resp = await fetch(path, withTimeout(init, opts));
  if (!resp.ok) throw await parseError(resp);
  if (resp.status === 204) return undefined as T;
  return (await resp.json()) as T;
}

/**
 * The password check for a public view link. `204` sets the session cookie;
 * throws ApiError 401 invalid_password, 404 view_not_found, or 429
 * rate_limited (the response also carries a `Retry-After` header, in seconds
 * — not surfaced here, callers just show a generic "try later" message).
 */
export function publicViewSession(slug: string, password: string): Promise<void> {
  return publicFetch<void>(
    `/api/v1/public/views/${encodeURIComponent(slug)}/session`,
    { method: 'POST', ...json({ password }) },
  );
}

/**
 * The view's name and streams for an anonymous visitor with a valid session.
 * Throws ApiError 401 session_required (missing/expired/stale cookie) or 404
 * view_not_found (unknown, unpublished, or rotated-away slug).
 */
export function publicViewDetail(slug: string): Promise<PublicViewDetail> {
  return publicFetch<PublicViewDetail>(
    `/api/v1/public/views/${encodeURIComponent(slug)}`,
  );
}

/**
 * Short-lived WHEP playback credentials for one stream of a public view,
 * same response shape as the authenticated POST /streams/{id}/playback.
 * Throws ApiError 401 session_required, 404 stream_not_found (not part of
 * the view, or not accessible per the owner's team access).
 */
export function publicViewPlayback(
  slug: string,
  streamId: string,
): Promise<PlaybackResponse> {
  return publicFetch<PlaybackResponse>(
    `/api/v1/public/views/${encodeURIComponent(slug)}/streams/${encodeURIComponent(streamId)}/playback`,
    { method: 'POST' },
  );
}

/**
 * Organization invite endpoints for the anonymous /invite/{token} page — plain
 * `fetch`, no Bearer token (same reasoning as the public view helpers above).
 * Throws ApiError: 404 invite_not_found, 410 invite_expired|invite_used|
 * invite_revoked, and for register also 400 invalid_* / password_policy,
 * 409 team_name_taken|email_taken, 429 rate_limited, 502/503.
 */
export function publicInviteDetail(token: string): Promise<PublicInviteDetail> {
  return publicFetch<PublicInviteDetail>(
    `/api/v1/public/invites/${encodeURIComponent(token)}`,
  );
}

/**
 * No client timeout: the server gives the redeem (Zitadel account + team) a
 * detached 15 s, so aborting earlier would report a failure for a
 * registration that still completes.
 */
export function publicInviteRegister(
  token: string,
  body: InviteRegisterRequest,
): Promise<InviteRegisterResponse> {
  return publicFetch<InviteRegisterResponse>(
    `/api/v1/public/invites/${encodeURIComponent(token)}/register`,
    { method: 'POST', ...json(body) },
    { noTimeout: true },
  );
}

/**
 * Restream embed player: trades the restream key (in the POST body,
 * never the URL) for 5-minute live-only WHEP credentials. Plain `fetch`, no
 * Bearer token (same reasoning as the public view helpers). Throws ApiError
 * 404 stream_not_found (bad/unknown path, disabled, wrong key — one answer
 * for all), 400 invalid_json, 429 rate_limited.
 */
export function publicRestreamPlayback(
  path: string,
  key: string,
): Promise<PublicRestreamPlayback> {
  return publicFetch<PublicRestreamPlayback>(
    `/api/v1/public/restream/${encodeURIComponent(path)}/playback`,
    { method: 'POST', ...json({ key }) },
  );
}

/**
 * Embed status poll: same auth/error contract as publicRestreamPlayback
 * (404 stream_not_found, 429 rate_limited).
 */
export function publicRestreamStatus(
  path: string,
  key: string,
): Promise<PublicRestreamStatus> {
  return publicFetch<PublicRestreamStatus>(
    `/api/v1/public/restream/${encodeURIComponent(path)}/status`,
    { method: 'POST', ...json({ key }) },
  );
}

/**
 * URL of the recording-media proxy (same origin). The token is a playback
 * token from POST /streams/{id}/playback (its 5-minute TTL only gates the
 * start of playback; refresh it and rebuild the URL on a 401 media error).
 */
export function recordingMediaUrl(
  streamId: string,
  recording: Recording,
  token: string,
): string {
  if (recording.source === 'app' && recording.id) {
    const q = new URLSearchParams({ token });
    return `/api/v1/streams/${encodeURIComponent(streamId)}/uploads/${encodeURIComponent(recording.id)}/media?${q.toString()}`;
  }
  const params = new URLSearchParams({
    start: recording.start,
    duration: String(recording.duration_seconds),
    whole: '1',
    token,
  });
  return `/api/v1/streams/${encodeURIComponent(streamId)}/recordings/media?${params.toString()}`;
}
