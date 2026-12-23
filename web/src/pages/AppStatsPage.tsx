import { useEffect, useState, type ReactNode } from 'react';
import { api } from '../api/client';
import type { AppStats, AppStatsDays } from '../api/types';
import AppHeader from '../components/AppHeader';
import {
  DailyChart,
  HBarList,
  ShareAreaChart,
  formatCount,
  formatStatsDay,
  type HBarItem,
  type ShareSeries,
} from '../components/UsageCharts';
import { formatDecimal, lookup, t } from '../i18n/strings';

const PERIODS: AppStatsDays[] = [7, 30, 90];

/** Versions with their own layer in "Versions over time"; the rest is "other". */
const SHARE_VERSIONS = 5;

/**
 * Admin: app usage history for the last 7, 30 or 90 days — installations,
 * stream sessions and APK downloads (GET /admin/app-stats). Loaded on entry,
 * on a period change and on a retry after a failed load, no polling.
 */
export default function AppStatsPage() {
  // Every load (entry, period change, retry) gets the next seq.
  const [request, setRequest] = useState<{ days: AppStatsDays; seq: number }>({
    days: 30,
    seq: 0,
  });
  // The last answer and the load it is for; stats null = request failed.
  const [result, setResult] = useState<{ seq: number; stats: AppStats | null } | null>(null);

  useEffect(() => {
    let cancelled = false;
    const { days, seq } = request;
    api.adminAppStats(days).then(
      (stats) => {
        if (!cancelled) setResult({ seq, stats });
      },
      () => {
        if (!cancelled) setResult({ seq, stats: null });
      },
    );
    return () => {
      cancelled = true;
    };
  }, [request]);

  const days = request.days;
  const current = result?.seq === request.seq;
  const stats = result?.stats ?? null;
  // While another period loads, the previous one stays dimmed.
  const stale = !current && stats !== null;

  return (
    <div className="page">
      <AppHeader active="appStats" />
      <main className="content">
        <div className="section-head app-stats-head">
          <h1>{t.appStats.title}</h1>
          <div className="period-picker">
            {PERIODS.map((d) => (
              <button
                key={d}
                className="btn small period-btn"
                aria-pressed={d === days}
                onClick={() => {
                  if (d !== days) setRequest((r) => ({ days: d, seq: r.seq + 1 }));
                }}
              >
                {t.appStats.period(d)}
              </button>
            ))}
          </div>
        </div>

        {current && stats === null && (
          <>
            <p className="error-text">{t.stats.loadError}</p>
            <button
              className="btn"
              onClick={() => setRequest((r) => ({ ...r, seq: r.seq + 1 }))}
            >
              {t.common.retry}
            </button>
          </>
        )}
        {!current && stats === null && <p className="muted">{t.common.loading}</p>}

        {stats && (
          <div className={`app-stats-body${stale ? ' stale' : ''}`} aria-busy={stale}>
            {isEmpty(stats) ? (
              <p className="muted">{t.appStats.empty}</p>
            ) : (
              <AppStatsBody stats={stats} />
            )}
          </div>
        )}
      </main>
    </div>
  );
}

function isEmpty(s: AppStats): boolean {
  return (
    s.totals.sessions === 0 && s.totals.active_installs === 0 && s.downloads.length === 0
  );
}

/**
 * Streamed hours for the "Hours" tile: one decimal below 10 h ("0.4"),
 * whole hours from there; "<0.1" for less with sessions in the period.
 */
function formatHours(seconds: number, sessions: number): string {
  const tenths = Math.round(seconds / 360);
  if (tenths >= 100) return formatCount(Math.round(seconds / 3600));
  if (tenths === 0) return sessions > 0 ? `<${formatDecimal(0.1, 1)}` : '0';
  return formatDecimal(tenths / 10, 1);
}

/** Median session length in minutes: "<1" below one minute. */
function formatMedianMinutes(seconds: number): string {
  return seconds < 60 ? '<1' : formatCount(Math.round(seconds / 60));
}

function AppStatsBody({ stats }: { stats: AppStats }) {
  const { totals } = stats;
  const median =
    totals.median_session_seconds === null
      ? null
      : formatMedianMinutes(totals.median_session_seconds);

  const versions = mergeVersions(stats.versions);
  const versionsTotal = versions.reduce((s, v) => s + v.installs, 0);
  const unknownVersions = versions.find((v) => v.version === null)?.installs ?? 0;
  const versionItems: HBarItem[] = versions.flatMap((v) =>
    v.version === null ? [] : [{ label: v.version, value: v.installs }],
  );
  const shareSeries = versionShareSeries(stats);
  const downloads = mergeDownloads(stats.downloads);

  const lr = stats.local_recording;
  const localRecording: HBarItem[] = [
    { label: t.appStats.yes, value: lr.yes },
    { label: t.appStats.no, value: lr.no },
  ];
  if (lr.unknown > 0) {
    localRecording.push({ label: t.appStats.unknown, value: lr.unknown, dim: true });
  }

  return (
    <>
      {stats.collecting_since !== null && stats.collecting_since > stats.since && (
        <p className="muted small">
          {t.appStats.collectingSince(formatStatsDay(stats.collecting_since))}
        </p>
      )}

      <dl className="app-stats-tiles">
        <Tile label={t.appStats.activeInstalls} value={formatCount(totals.active_installs)} />
        <Tile label={t.appStats.pairedInstalls} value={formatCount(totals.paired_installs)} />
        <Tile label={t.appStats.streamingInstalls} value={formatCount(totals.streaming_installs)} />
        <Tile label={t.appStats.teams} value={formatCount(totals.active_teams)} />
        <Tile label={t.appStats.sessions} value={formatCount(totals.sessions)} />
        <Tile
          label={t.appStats.hours}
          value={formatHours(totals.stream_seconds, totals.sessions)}
        />
      </dl>
      <p className="app-stats-median">{t.appStats.median(median)}</p>

      <Section title={t.appStats.dailyTitle}>
        <DailyChart days={stats.per_day} />
      </Section>

      <div className="app-stats-grid">
        <Section title={t.appStats.versionsTitle}>
          {versionsTotal === 0 ? (
            <NoData />
          ) : (
            <HBarList
              items={versionItems}
              separate={
                unknownVersions > 0
                  ? { label: t.appStats.unknownVersion, value: unknownVersions, dim: true }
                  : undefined
              }
            />
          )}
        </Section>

        <Section title={t.appStats.versionsOverTimeTitle}>
          {shareSeries.length === 0 ? (
            <NoData />
          ) : (
            <ShareAreaChart days={stats.per_day.map((d) => d.day)} series={shareSeries} />
          )}
        </Section>

        <Section title={t.appStats.downloadsTitle}>
          {downloads.length === 0 ? (
            <NoData />
          ) : (
            <table className="app-stats-table">
              <thead>
                <tr>
                  <th scope="col">{t.appStats.downloadsVersion}</th>
                  <th scope="col" className="num">
                    {t.appStats.downloadsApp}
                  </th>
                  <th scope="col" className="num">
                    {t.appStats.downloadsOther}
                  </th>
                </tr>
              </thead>
              <tbody>
                {downloads.map((r) => (
                  <tr key={r.version ?? ''} className={r.version === null ? 'dim' : undefined}>
                    <th scope="row">{r.version ?? t.appStats.unknownVersion}</th>
                    <td className="num">{formatCount(r.app)}</td>
                    <td className="num">{formatCount(r.other)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </Section>

        <Breakdown
          title={t.appStats.frequencyTitle}
          items={stats.frequency.map((f) => ({
            label: lookup(t.appStats.frequency, f.bucket) ?? f.bucket,
            value: f.installs,
          }))}
        />
        <Breakdown
          title={t.appStats.androidTitle}
          items={barItems(stats.android, androidLabel, (a) => a.installs)}
        />
        <Breakdown
          title={t.appStats.modelsTitle}
          items={barItems(
            stats.models,
            (m) => (isOtherModels(stats.models, m) ? t.appStats.otherModels : m.model),
            (m) => m.installs,
            (m) => isOtherModels(stats.models, m),
          )}
        />
        <Breakdown
          title={t.appStats.protocolsTitle}
          items={barItems(
            stats.protocols,
            (p) => (p.protocol === '' ? null : (lookup(t.appStats.protocols, p.protocol) ?? p.protocol)),
            (p) => p.sessions,
          )}
        />
        <Breakdown
          title={t.appStats.streamKindsTitle}
          items={barItems(
            stats.stream_kinds,
            (k) => (k.kind === '' ? null : (lookup(t.appStats.streamKinds, k.kind) ?? k.kind)),
            (k) => k.sessions,
          )}
        />
        <Breakdown
          title={t.appStats.sourcesTitle}
          items={barItems(
            stats.sources,
            (s) => (s.source === null ? null : (lookup(t.appStats.sources, s.source) ?? s.source)),
            (s) => s.sessions,
          )}
        />
        <Breakdown title={t.appStats.localRecordingTitle} items={localRecording} />
        <Breakdown
          title={t.appStats.endReasonsTitle}
          items={barItems(stats.end_reasons, (r) => reasonLabel(r.reason), (r) => r.sessions)}
        />
      </div>
    </>
  );
}

function Tile({ label, value }: { label: string; value: string }) {
  return (
    <div className="card app-stats-tile">
      <dt className="muted small">{label}</dt>
      <dd className="stat-big">{value}</dd>
    </div>
  );
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="card app-stats-card">
      <h2>{title}</h2>
      {children}
    </section>
  );
}

function NoData() {
  return <p className="muted">—</p>;
}

function Breakdown({ title, items }: { title: string; items: HBarItem[] }) {
  return (
    <Section title={title}>
      {items.every((it) => it.value === 0) ? <NoData /> : <HBarList items={items} />}
    </Section>
  );
}

/**
 * Bar items in the server's order (count descending), then the aggregate
 * rows (`isOther`), then the unknown ones (label null) summed as "unknown".
 */
function barItems<T>(
  rows: T[],
  label: (row: T) => string | null,
  value: (row: T) => number,
  isOther?: (row: T, index: number) => boolean,
): HBarItem[] {
  const known: HBarItem[] = [];
  const tail: HBarItem[] = [];
  let unknown = 0;
  rows.forEach((row, i) => {
    const l = label(row);
    if (l === null) unknown += value(row);
    else if (isOther?.(row, i)) tail.push({ label: l, value: value(row), dim: true });
    else known.push({ label: l, value: value(row) });
  });
  if (unknown > 0) tail.push({ label: t.appStats.unknown, value: unknown, dim: true });
  return [...known, ...tail];
}

/**
 * The model name of the server's last row with the models past the 15th
 * (internal/usage/aggregate.go). A wire value, shown as
 * t.appStats.otherModels.
 */
const OTHER_MODELS = 'other';

function isOtherModels(models: AppStats['models'], m: AppStats['models'][number]): boolean {
  return m === models[models.length - 1] && m.model === OTHER_MODELS;
}

/** "Android 14 (SDK 34)"; one part when the other is unknown; null when both are. */
function androidLabel(a: AppStats['android'][number]): string | null {
  if (a.release !== null && a.sdk !== null) return t.appStats.android(a.release, a.sdk);
  if (a.release !== null) return t.appStats.androidRelease(a.release);
  if (a.sdk !== null) return t.appStats.androidSdk(a.sdk);
  return null;
}

function reasonLabel(reason: string): string | null {
  switch (reason) {
    case 'device_stop':
    case 'panel_stop':
    case 'system_stop':
    case 'usb_grabber_lost':
    case 'device_error':
    case 'unpaired':
      return t.stopReason[reason];
    case 'no_signal':
      // Sessions of other apps end this way too.
      return t.stopReason.no_signal_external;
    case 'stream_deleted':
      return t.appStats.streamDeleted;
    case 'open':
      return t.appStats.open;
    case '':
      return null;
    default:
      return reason;
  }
}

/** Sorted by count descending (ties keep the server's order), unknown (null) last. */
function byCountUnknownLast<T extends { version: string | null }>(
  rows: T[],
  count: (row: T) => number,
): T[] {
  return rows.sort(
    (a, b) =>
      Number(a.version === null) - Number(b.version === null) || count(b) - count(a),
  );
}

/** Installations by version name; rows differing only in the code are summed. */
function mergeVersions(rows: AppStats['versions']): { version: string | null; installs: number }[] {
  const byName = new Map<string | null, number>();
  for (const r of rows) byName.set(r.app_version, (byName.get(r.app_version) ?? 0) + r.installs);
  return byCountUnknownLast(
    [...byName].map(([version, installs]) => ({ version, installs })),
    (v) => v.installs,
  );
}

/** Started downloads by version name; rows differing only in the code are summed. */
function mergeDownloads(
  rows: AppStats['downloads'],
): { version: string | null; app: number; other: number }[] {
  const byName = new Map<string | null, { app: number; other: number }>();
  for (const r of rows) {
    const c = byName.get(r.app_version) ?? { app: 0, other: 0 };
    byName.set(r.app_version, { app: c.app + r.app, other: c.other + r.other });
  }
  return byCountUnknownLast(
    [...byName].map(([version, c]) => ({ version, ...c })),
    (d) => d.app + d.other,
  );
}

/**
 * Daily installations of the SHARE_VERSIONS versions with the most
 * installation-days in the period (ties by name), then "other" (every other
 * version) and "unknown".
 */
function versionShareSeries(stats: AppStats): ShareSeries[] {
  const dayIndex = new Map(stats.per_day.map((d, i) => [d.day, i]));
  const zeros = () => stats.per_day.map(() => 0);
  const installDays = new Map<string, number>();
  for (const r of stats.versions_per_day) {
    if (r.app_version === null || !dayIndex.has(r.day)) continue;
    installDays.set(r.app_version, (installDays.get(r.app_version) ?? 0) + r.installs);
  }
  const named = new Map<string, number[]>(
    [...installDays]
      .sort(([a, na], [b, nb]) => nb - na || a.localeCompare(b))
      .slice(0, SHARE_VERSIONS)
      .map(([version]): [string, number[]] => [version, zeros()]),
  );
  const other = zeros();
  const unknown = zeros();
  for (const r of stats.versions_per_day) {
    const i = dayIndex.get(r.day);
    if (i === undefined) continue;
    const values = r.app_version === null ? unknown : (named.get(r.app_version) ?? other);
    values[i] += r.installs;
  }
  const series: ShareSeries[] = [...named].map(([label, values]) => ({ label, values }));
  series.push({ label: t.appStats.otherVersions, values: other, dim: 'other' });
  series.push({ label: t.appStats.unknownVersion, values: unknown, dim: 'unknown' });
  return series.filter((s) => s.values.some((v) => v > 0));
}
