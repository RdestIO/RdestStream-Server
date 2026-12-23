import type { AppStats } from '../api/types';
import { formatDate, formatNumber, t } from '../i18n/strings';

// Hand-drawn charts for the app usage page. The SVGs hold marks only and
// stretch to their box (preserveAspectRatio="none", non-scaling strokes), so
// every text (scale maxima, dates, legend) is HTML and stays readable at
// phone width. Each time chart carries a visually hidden table with its
// values for screen readers.

/** "12,345" ("12 345" in pl). */
export function formatCount(n: number): string {
  return formatNumber(n);
}

/** A "YYYY-MM-DD" statistics day as that calendar day at local midnight. */
function statsDay(day: string): Date {
  const [y, m, d] = day.split('-').map(Number);
  return new Date(y, m - 1, d);
}

/** "12/21/2026" ("21.12.2026" in pl) from a "YYYY-MM-DD" statistics day. */
export function formatStatsDay(day: string): string {
  return formatDate(statsDay(day), { day: '2-digit', month: '2-digit', year: 'numeric' });
}

/** "12/21" ("21.12" in pl) axis label from a "YYYY-MM-DD" statistics day. */
function axisDay(day: string): string {
  return formatDate(statsDay(day), { day: '2-digit', month: '2-digit' });
}

/**
 * Whole percents of total for values, each rounded on its own: equal values
 * get equal percents, and the sum may miss 100 by rounding.
 */
export function sharePercents(values: number[], total: number): number[] {
  if (total <= 0) return values.map(() => 0);
  return values.map((v) => Math.round((v / total) * 100));
}

/**
 * A share from sharePercents: a non-zero value rounded to 0 shows "<1%", a
 * value short of total rounded to 100 shows ">99%".
 */
export function formatShare(value: number, pct: number, total: number): string {
  if (total <= 0 || value <= 0) return '0%';
  if (pct < 1) return '<1%';
  if (pct > 99 && value < total) return '>99%';
  return `${pct}%`;
}

/** Smallest round integer >= n for a scale maximum; 1 for n <= 1. */
function scaleMax(n: number): number {
  if (n <= 1) return 1;
  const magnitude = 10 ** Math.floor(Math.log10(n));
  for (const step of [1, 1.2, 1.5, 2, 2.5, 3, 4, 5, 6, 8]) {
    const v = Math.round(step * magnitude);
    if (v >= n) return v;
  }
  return 10 * magnitude;
}

// --- HBarList -----------------------------------------------------------

export interface HBarItem {
  label: string;
  value: number;
  /** Aggregate or unknown entry ("other", "unknown"): drawn muted. */
  dim?: boolean;
}

/**
 * One row per item: label, count and share of the breakdown, with a bar as
 * long as the share; then `separate`, if given, below a rule and without a
 * bar. The breakdown is the items and `separate`.
 */
export function HBarList({ items, separate }: { items: HBarItem[]; separate?: HBarItem }) {
  const all = separate ? [...items, separate] : items;
  const sum = all.reduce((s, it) => s + it.value, 0);
  const pcts = sharePercents(all.map((it) => it.value), sum);
  const shares = all.map((it, i) => formatShare(it.value, pcts[i], sum));
  return (
    <>
      <ul className="hbar-list">
        {items.map((it, i) => (
          <li key={`${i}:${it.label}`} className={`hbar-row${it.dim ? ' dim' : ''}`}>
            <HBarHead item={it} share={shares[i]} />
            <div className="meter" aria-hidden="true">
              <div
                className="meter-fill"
                style={{ width: `${sum > 0 ? (it.value / sum) * 100 : 0}%` }}
              />
            </div>
          </li>
        ))}
      </ul>
      {separate && (
        <div className={`hbar-row hbar-separate${separate.dim ? ' dim' : ''}`}>
          <HBarHead item={separate} share={shares[items.length]} />
        </div>
      )}
    </>
  );
}

/** Label, count and share of one bar row. */
function HBarHead({ item, share }: { item: HBarItem; share: string }) {
  return (
    <div className="hbar-head">
      <span className="hbar-label">{item.label}</span>
      <span className="hbar-value">
        {formatCount(item.value)}{' '}
        <span className="muted">· {share}</span>
      </span>
    </div>
  );
}

// --- DailyChart ---------------------------------------------------------

/** Share of a day's band taken by its bar, so few days do not draw slabs. */
function barWidth(days: number): number {
  if (days <= 7) return 0.3;
  if (days <= 31) return 0.6;
  return 0.75;
}

/**
 * Sessions per day as bars and active installations per day as a line, each
 * on its own scale; the maxima stand above the plot on the side of their
 * series.
 */
export function DailyChart({ days }: { days: AppStats['per_day'] }) {
  const n = days.length;
  if (n === 0) return null;
  const maxSessions = scaleMax(Math.max(...days.map((d) => d.sessions)));
  const maxInstalls = scaleMax(Math.max(...days.map((d) => d.active_installs)));
  const bw = barWidth(n);
  const line = days
    .map((d, i) => `${i + 0.5},${100 - (d.active_installs / maxInstalls) * 100}`)
    .join(' ');

  return (
    <div className="usage-chart">
      <div className="usage-chart-scale" aria-hidden="true">
        <span>
          <span className="legend-key bar" style={{ background: 'var(--chart-1)' }} />
          {formatCount(maxSessions)}
        </span>
        <span>
          {formatCount(maxInstalls)}
          <span className="legend-key line" style={{ background: 'var(--chart-6)' }} />
        </span>
      </div>
      <svg
        className="usage-chart-plot"
        viewBox={`0 0 ${n} 100`}
        preserveAspectRatio="none"
        aria-hidden="true"
        focusable="false"
      >
        <line
          className="usage-chart-grid"
          x1={0}
          y1={0}
          x2={n}
          y2={0}
          vectorEffect="non-scaling-stroke"
        />
        {days.map((d, i) => {
          if (d.sessions <= 0) return null;
          const h = (d.sessions / maxSessions) * 100;
          return (
            <rect
              key={d.day}
              x={i + (1 - bw) / 2}
              y={100 - h}
              width={bw}
              height={h}
              fill="var(--chart-1)"
            />
          );
        })}
        <line
          className="usage-chart-baseline"
          x1={0}
          y1={100}
          x2={n}
          y2={100}
          vectorEffect="non-scaling-stroke"
        />
        <polyline
          points={line}
          fill="none"
          stroke="var(--chart-6)"
          strokeWidth={2}
          strokeLinejoin="round"
          strokeLinecap="round"
          vectorEffect="non-scaling-stroke"
        />
      </svg>
      <div className="usage-chart-axis" aria-hidden="true">
        <span>{axisDay(days[0].day)}</span>
        <span>{axisDay(days[n - 1].day)}</span>
      </div>
      <ul className="usage-legend">
        <li>
          <span className="legend-key bar" style={{ background: 'var(--chart-1)' }} />
          {t.appStats.sessions}
        </li>
        <li>
          <span className="legend-key line" style={{ background: 'var(--chart-6)' }} />
          {t.appStats.activeInstalls}
        </li>
      </ul>
      <div className="visually-hidden">
        <table>
          <thead>
            <tr>
              <th scope="col">{t.appStats.day}</th>
              <th scope="col">{t.appStats.sessions}</th>
              <th scope="col">{t.appStats.activeInstalls}</th>
            </tr>
          </thead>
          <tbody>
            {days.map((d) => (
              <tr key={d.day}>
                <th scope="row">{formatStatsDay(d.day)}</th>
                <td>{formatCount(d.sessions)}</td>
                <td>{formatCount(d.active_installs)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  );
}

// --- ShareAreaChart -----------------------------------------------------

export interface ShareSeries {
  label: string;
  /** Count per day, aligned with the chart's `days`. */
  values: number[];
  /** "other" / "unknown": muted layers instead of a chart color. */
  dim?: 'other' | 'unknown';
}

function seriesFill(s: ShareSeries, colorIndex: number): {
  fill: string;
  fillOpacity?: number;
} {
  // On --panel: "other" 3.3:1, "unknown" 7:1, and 2.1:1 between the two.
  if (s.dim === 'other') return { fill: 'var(--muted)', fillOpacity: 0.6 };
  if (s.dim === 'unknown') return { fill: 'var(--muted)' };
  return { fill: `var(--chart-${colorIndex + 1})` };
}

/**
 * Daily share of each series, stacked bottom-up in series order, one step per
 * day. A day without any count stays empty. At most five series without
 * `dim` (colors --chart-1 … --chart-5).
 */
export function ShareAreaChart({ days, series }: { days: string[]; series: ShareSeries[] }) {
  const n = days.length;
  if (n === 0) return null;
  const totals = days.map((_, i) => series.reduce((s, se) => s + (se.values[i] ?? 0), 0));
  // Per day, each series' whole percent of the day.
  const pcts = days.map((_, i) => sharePercents(series.map((s) => s.values[i] ?? 0), totals[i]));
  // Per series and day: lower and upper edge as a y coordinate (100 = 0 %).
  const lower: number[][] = series.map(() => []);
  const upper: number[][] = series.map(() => []);
  for (let i = 0; i < n; i++) {
    let cum = 0;
    series.forEach((s, k) => {
      const total = totals[i];
      lower[k][i] = total > 0 ? 100 - (cum / total) * 100 : 100;
      cum += s.values[i] ?? 0;
      upper[k][i] = total > 0 ? 100 - (cum / total) * 100 : 100;
    });
  }
  // Runs of consecutive days with data; each run is one stepped polygon per series.
  const runs: [number, number][] = [];
  for (let i = 0; i < n; i++) {
    if (totals[i] <= 0) continue;
    const last = runs[runs.length - 1];
    if (last && last[1] === i - 1) last[1] = i;
    else runs.push([i, i]);
  }
  const path = (k: number) =>
    runs
      .map(([a, b]) => {
        let d = `M${a} ${upper[k][a]}`;
        for (let i = a; i <= b; i++) {
          d += `H${i + 1}`;
          if (i < b) d += `V${upper[k][i + 1]}`;
        }
        d += `V${lower[k][b]}`;
        for (let i = b; i >= a; i--) {
          d += `H${i}`;
          if (i > a) d += `V${lower[k][i - 1]}`;
        }
        return `${d}Z`;
      })
      .join('');

  let colorIndex = 0;
  const fills = series.map((s) => seriesFill(s, s.dim ? -1 : colorIndex++));

  return (
    <div className="usage-chart">
      <div className="usage-chart-scale" aria-hidden="true">
        <span>100%</span>
      </div>
      <svg
        className="usage-chart-plot share"
        viewBox={`0 0 ${n} 100`}
        preserveAspectRatio="none"
        aria-hidden="true"
        focusable="false"
      >
        {series.map((s, k) => (
          <path key={`${k}:${s.label}`} d={path(k)} {...fills[k]} />
        ))}
        <line
          className="usage-chart-baseline"
          x1={0}
          y1={100}
          x2={n}
          y2={100}
          vectorEffect="non-scaling-stroke"
        />
      </svg>
      <div className="usage-chart-axis" aria-hidden="true">
        <span>{axisDay(days[0])}</span>
        <span>{axisDay(days[n - 1])}</span>
      </div>
      <ul className="usage-legend">
        {series.map((s, k) => (
          <li key={`${k}:${s.label}`}>
            <span
              className="legend-key bar"
              style={{ background: fills[k].fill, opacity: fills[k].fillOpacity }}
            />
            {s.label}
          </li>
        ))}
      </ul>
      <div className="visually-hidden">
        <table>
          <thead>
            <tr>
              <th scope="col">{t.appStats.day}</th>
              {series.map((s, k) => (
                <th scope="col" key={`${k}:${s.label}`}>
                  {s.label}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {days.map((day, i) => (
              <tr key={day}>
                <th scope="row">{formatStatsDay(day)}</th>
                {series.map((s, k) => (
                  <td key={`${k}:${s.label}`}>
                    {formatCount(s.values[i] ?? 0)} ({formatShare(s.values[i] ?? 0, pcts[i][k], totals[i])})
                  </td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  );
}
