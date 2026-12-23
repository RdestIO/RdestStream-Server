import { useCallback, useEffect, useRef, useState } from 'react';
import { api } from '../api/client';
import type { AuditEntry } from '../api/types';
import AppHeader from '../components/AppHeader';
import { t, formatLastSeen, lookup } from '../i18n/strings';

const PAGE_SIZE = 50;

function actionLabel(action: string): string {
  return lookup(t.audit.actions, action) ?? action;
}

function detailsText(d: Record<string, unknown>): string {
  const parts = Object.entries(d).map(([k, v]) => `${k}: ${String(v)}`);
  return parts.join(' · ');
}

export default function AuditPage() {
  const [entries, setEntries] = useState<AuditEntry[] | null>(null);
  const [nextBefore, setNextBefore] = useState<number | null>(null);
  const [loadError, setLoadError] = useState(false);
  const [busy, setBusy] = useState(false);
  const [actor, setActor] = useState('');
  const [action, setAction] = useState('');
  const [target, setTarget] = useState('');
  const [from, setFrom] = useState(''); // yyyy-mm-dd from <input type=date>
  const [to, setTo] = useState('');
  const debounceRef = useRef<number | undefined>(undefined);
  const genRef = useRef(0);

  const load = useCallback(
    async (append: boolean, before?: number) => {
      const gen = ++genRef.current;
      setBusy(true);
      try {
        const res = await api.audit({
          actor: actor || undefined,
          action: action || undefined,
          target: target || undefined,
          from: from ? new Date(from + 'T00:00:00').toISOString() : undefined,
          to: to ? new Date(to + 'T23:59:59.999').toISOString() : undefined,
          before,
          limit: PAGE_SIZE,
        });
        if (gen !== genRef.current) return;
        setEntries((prev) => (append && prev ? [...prev, ...res.entries] : res.entries));
        setNextBefore(res.next_before);
        setLoadError(false);
      } catch {
        if (gen !== genRef.current) return;
        setLoadError(true);
      } finally {
        if (gen === genRef.current) setBusy(false);
      }
    },
    [actor, action, target, from, to],
  );

  useEffect(() => {
    window.clearTimeout(debounceRef.current);
    debounceRef.current = window.setTimeout(() => void load(false), 300);
    return () => window.clearTimeout(debounceRef.current);
  }, [load]);

  return (
    <div className="page">
      <AppHeader active="audit" />
      <main className="content">
        <h1>{t.audit.title}</h1>
        {loadError && <p className="error-text">{t.audit.loadError}</p>}

        <div className="users-toolbar">
          <input placeholder={t.audit.actorPlaceholder} value={actor} onChange={(e) => setActor(e.target.value)} />
          <select value={action} onChange={(e) => setAction(e.target.value)}>
            <option value="">{t.audit.actionAll}</option>
            {Object.entries(t.audit.actionGroups).map(([prefix, label]) => (
              <option key={prefix} value={prefix}>
                {label}
              </option>
            ))}
          </select>
          <input placeholder={t.audit.targetPlaceholder} value={target} onChange={(e) => setTarget(e.target.value)} />
          <label className="audit-date">
            {t.audit.fromLabel}
            <input type="date" value={from} onChange={(e) => setFrom(e.target.value)} />
          </label>
          <label className="audit-date">
            {t.audit.toLabel}
            <input type="date" value={to} onChange={(e) => setTo(e.target.value)} />
          </label>
        </div>

        {entries === null && !loadError && <p className="muted">{t.common.loading}</p>}
        {entries !== null && entries.length === 0 && <p className="muted">{t.audit.empty}</p>}

        <ul className="list">
          {entries?.map((e) => (
            <li className="list-row audit-row" key={e.id}>
              <span className="muted small audit-when" title={e.at}>
                {formatLastSeen(e.at)}
              </span>
              <span className="audit-who" title={e.actor_sub}>
                {e.actor_name || e.actor_sub}
              </span>
              <span className="audit-what">{actionLabel(e.action)}</span>
              <span className="muted small audit-details">
                {e.target}
                {Object.keys(e.details).length > 0 ? ` — ${detailsText(e.details)}` : ''}
              </span>
            </li>
          ))}
        </ul>

        {nextBefore !== null && (
          <div className="users-pager">
            <button className="btn" onClick={() => void load(true, nextBefore)} disabled={busy}>
              {t.audit.loadMore}
            </button>
          </div>
        )}
      </main>
    </div>
  );
}
