import { useEffect, useRef, useState } from 'react';
import { api } from '../api/client';
import type { AdminStats } from '../api/types';
import AppHeader from '../components/AppHeader';
import { formatBytes, formatDecimal, formatNumber, t } from '../i18n/strings';

const POLL_MS = 3_000;

/**
 * Admin dashboard: recordings disk capacity, aggregate stream traffic and
 * host load/memory. IN/OUT bitrates are derived client-side from the deltas
 * between consecutive samples of MediaMTX's cumulative byte counters.
 */
export default function StatsPage() {
  const [stats, setStats] = useState<AdminStats | null>(null);
  const [error, setError] = useState(false);
  const [rates, setRates] = useState<{ inBps: number; outBps: number } | null>(
    null,
  );
  const prevRef = useRef<AdminStats | null>(null);

  useEffect(() => {
    let cancelled = false;
    const tick = async () => {
      if (document.visibilityState !== 'visible') return;
      try {
        const cur = await api.adminStats();
        if (cancelled) return;
        const prev = prevRef.current;
        if (prev) {
          const dt =
            (new Date(cur.sampled_at).getTime() -
              new Date(prev.sampled_at).getTime()) /
            1000;
          const dIn = cur.streams.bytes_in_total - prev.streams.bytes_in_total;
          const dOut =
            cur.streams.bytes_out_total - prev.streams.bytes_out_total;
          // A MediaMTX restart resets the counters; skip the negative sample.
          if (dt > 0 && dIn >= 0 && dOut >= 0) {
            setRates({ inBps: dIn / dt, outBps: dOut / dt });
          }
        }
        prevRef.current = cur;
        setStats(cur);
        setError(false);
      } catch {
        if (!cancelled) setError(true);
      }
    };
    void tick();
    const timer = window.setInterval(() => void tick(), POLL_MS);
    const onVisible = () => {
      if (document.visibilityState === 'visible') void tick();
    };
    document.addEventListener('visibilitychange', onVisible);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
      document.removeEventListener('visibilitychange', onVisible);
    };
  }, []);

  const disk = stats?.disk;
  const diskPct =
    disk && disk.total_bytes > 0
      ? Math.round((disk.used_bytes / disk.total_bytes) * 100)
      : null;
  const mem = stats?.system;
  const memUsed =
    mem && mem.mem_total_bytes > 0
      ? mem.mem_total_bytes - mem.mem_available_bytes
      : null;
  const memPct =
    mem && memUsed !== null && mem.mem_total_bytes > 0
      ? Math.round((memUsed / mem.mem_total_bytes) * 100)
      : null;

  return (
    <div className="page">
      <AppHeader active="stats" />
      <main className="content">
        {error && <p className="error-text">{t.stats.loadError}</p>}
        {stats === null && !error && <p className="muted">{t.common.loading}</p>}

        {stats && (
          <div className="cards stats-cards">
            <div className="card">
              <h2>{t.stats.diskTitle}</h2>
              {disk?.recording_paused && <p className="error-text">{t.stats.recordingPaused}</p>}
              {disk && disk.total_bytes > 0 ? (
                <>
                  <p className="stat-big">
                    {formatBytes(disk.free_bytes)}{' '}
                    <span className="muted small">{t.stats.diskFree}</span>
                  </p>
                  <div className="meter">
                    <div
                      className={`meter-fill${diskPct !== null && diskPct >= 85 ? ' warn' : ''}`}
                      style={{ width: `${diskPct ?? 0}%` }}
                    />
                  </div>
                  <p className="muted small">
                    {t.stats.diskDetail(
                      formatBytes(disk.used_bytes),
                      formatBytes(disk.total_bytes),
                      diskPct ?? 0,
                    )}
                  </p>
                  <p className="muted small">
                    {t.stats.recordingsSize}:{' '}
                    {formatBytes(disk.recordings_bytes)}
                  </p>
                  <p className="muted small">
                    {t.stats.uploadsSize}: {formatBytes(disk.uploads_bytes)}
                  </p>
                </>
              ) : (
                <p className="muted">{t.stats.diskUnavailable}</p>
              )}
            </div>

            <div className="card">
              <h2>{t.stats.trafficTitle}</h2>
              <p className="stat-big">
                ⬆ {rates ? formatRate(rates.outBps) : '—'}{' '}
                <span className="muted small">{t.stats.out}</span>
              </p>
              <p className="stat-big">
                ⬇ {rates ? formatRate(rates.inBps) : '—'}{' '}
                <span className="muted small">{t.stats.in}</span>
              </p>
              <p className="muted small">
                {t.stats.streamsDetail(
                  stats.streams.online,
                  stats.streams.paths,
                  stats.streams.viewers,
                )}
              </p>
              <p className="muted small">
                {t.stats.totals(
                  formatBytes(stats.streams.bytes_in_total),
                  formatBytes(stats.streams.bytes_out_total),
                )}
              </p>
            </div>

            <div className="card">
              <h2>{t.stats.systemTitle}</h2>
              <p className="stat-big">
                {formatDecimal(stats.system.load1, 2)}{' '}
                <span className="muted small">
                  {t.stats.load(stats.system.cpus)}
                </span>
              </p>
              <p className="muted small">
                {t.stats.load5and15(
                  formatDecimal(stats.system.load5, 2),
                  formatDecimal(stats.system.load15, 2),
                )}
              </p>
              {mem && mem.mem_total_bytes > 0 && memUsed !== null && (
                <>
                  <div className="meter">
                    <div
                      className={`meter-fill${memPct !== null && memPct >= 90 ? ' warn' : ''}`}
                      style={{ width: `${memPct ?? 0}%` }}
                    />
                  </div>
                  <p className="muted small">
                    {t.stats.memDetail(
                      formatBytes(memUsed),
                      formatBytes(mem.mem_total_bytes),
                      memPct ?? 0,
                    )}
                  </p>
                </>
              )}
              {stats.system.uptime_seconds > 0 && (
                <p className="muted small">
                  {t.stats.uptime(formatUptimeLong(stats.system.uptime_seconds))}
                </p>
              )}
            </div>
          </div>
        )}
      </main>
    </div>
  );
}

/** "12.3 Mb/s" ("12,3 Mb/s" in pl) from bytes per second. */
function formatRate(bytesPerSec: number): string {
  const bits = bytesPerSec * 8;
  if (bits >= 1_000_000) {
    return `${formatDecimal(bits / 1_000_000, 1)} Mb/s`;
  }
  if (bits >= 1_000) return `${formatNumber(Math.round(bits / 1_000))} kb/s`;
  return `${formatNumber(Math.round(bits))} b/s`;
}

/** Host uptime in days, hours and minutes, worded by the dictionary. */
function formatUptimeLong(seconds: number): string {
  const d = Math.floor(seconds / 86_400);
  const h = Math.floor((seconds % 86_400) / 3_600);
  const m = Math.floor((seconds % 3_600) / 60);
  return t.stats.uptimeLong(d, h, m);
}
