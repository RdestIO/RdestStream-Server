// Translation runtime: the active language, its dictionary `t` and the
// formatting that follows the language. Copy lives in en.ts (the default,
// the fallback and the Messages shape) and pl.ts; numbers and dates in
// format.ts, re-exported here.

import { useSyncExternalStore } from 'react';
import { en, type Messages } from './en';
import { formatDate, formatDecimal, formatNumber, setFormatLocale } from './format';
import { pl } from './pl';

export type { Messages };
export { formatDate, formatDecimal, formatLocale, formatNumber, formatTime } from './format';

export type Language = 'en' | 'pl';

/** Supported languages in the switch's order; the first is the fallback. */
export const LANGUAGES: readonly Language[] = ['en', 'pl'];

const dictionaries: Record<Language, Messages> = { en, pl };

/** localStorage key of the user's choice. */
export const LANGUAGE_STORAGE_KEY = 'rdeststream.language';

function isLanguage(v: unknown): v is Language {
  return typeof v === 'string' && (LANGUAGES as readonly string[]).includes(v);
}

function primarySubtag(tag: string): string {
  return tag.toLowerCase().split('-')[0];
}

/**
 * The stored choice when it names a supported language, else the first of
 * the browser's preferred languages whose primary subtag is supported, else
 * the fallback (en).
 */
export function detectLanguage(stored: string | null, preferred: readonly string[]): Language {
  if (isLanguage(stored)) return stored;
  for (const tag of preferred) {
    const lang = primarySubtag(tag);
    if (isLanguage(lang)) return lang;
  }
  return LANGUAGES[0];
}

/**
 * Locale of dates and numbers: the first preferred browser language of the
 * UI language, so that en-GB keeps day-first dates and a 24-hour clock;
 * else the bare language (en formats as en-US).
 */
export function formatLocaleFor(lang: Language, preferred: readonly string[]): string {
  for (const tag of preferred) {
    if (primarySubtag(tag) !== lang) continue;
    try {
      return Intl.getCanonicalLocales(tag)[0];
    } catch {
      // malformed tag: try the next one
    }
  }
  return lang;
}

function browserLanguages(): readonly string[] {
  if (navigator.languages && navigator.languages.length > 0) return navigator.languages;
  return navigator.language ? [navigator.language] : [];
}

// Storage access throws in a frame whose third-party storage is blocked
// (the embed player on other websites).
function readStored(): string | null {
  try {
    return window.localStorage.getItem(LANGUAGE_STORAGE_KEY);
  } catch {
    return null;
  }
}

function writeStored(lang: Language): void {
  try {
    window.localStorage.setItem(LANGUAGE_STORAGE_KEY, lang);
  } catch {
    // the choice then lasts until the page is reloaded
  }
}

let current: Language = LANGUAGES[0];
const listeners = new Set<() => void>();

/**
 * The active dictionary. Importers see each reassignment (ES module live
 * binding): read it while rendering, never copy it into module scope.
 */
export let t: Messages = en;

function apply(lang: Language): void {
  current = lang;
  t = dictionaries[lang];
  setFormatLocale(formatLocaleFor(lang, browserLanguages()));
  document.documentElement.lang = lang;
  listeners.forEach((listener) => listener());
}

/** Applies the stored choice or the browser's preference; runs on import. */
export function initLanguage(): void {
  apply(detectLanguage(readStored(), browserLanguages()));
}

/** The user's choice: stored, then applied. */
export function setLanguage(lang: Language): void {
  writeStored(lang);
  apply(lang);
}

export function getLanguage(): Language {
  return current;
}

export function subscribeLanguage(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** The active language; the calling component re-renders on a change. */
export function useLanguage(): Language {
  return useSyncExternalStore(subscribeLanguage, getLanguage);
}

/** A language's name in that language. */
export function languageName(lang: Language): string {
  return dictionaries[lang].languageName;
}

/** The entry of a dictionary map for a key the server sent; undefined when unknown. */
export function lookup(map: object, key: string): string | undefined {
  return Object.prototype.hasOwnProperty.call(map, key)
    ? (map as Record<string, string>)[key]
    : undefined;
}

/** "hh:mm:ss" uptime label. */
export function formatUptime(totalSeconds: number): string {
  const s = Math.max(0, Math.floor(totalSeconds));
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  const sec = s % 60;
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${pad(h)}:${pad(m)}:${pad(sec)}`;
}

/** "850 kb/s" below 1 Mb/s, "2.5 Mb/s" ("2,5 Mb/s" in pl) above. */
export function formatBitrate(kbps: number): string {
  if (kbps < 1000) return `${formatNumber(Math.round(kbps))} kb/s`;
  return `${formatDecimal(kbps / 1000, 1)} Mb/s`;
}

/**
 * Human-readable file size: "142 MB", "1.5 GB" ("1,5 GB" in pl). The unit
 * and the decimal follow the rounded value: 1023.6 KB reads "1.0 MB" and
 * 9.96 KB "10 KB".
 */
export function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${formatNumber(bytes)} B`;
  const units = ['KB', 'MB', 'GB', 'TB'];
  let value = bytes / 1024;
  let unit = 0;
  while (Math.round(value) >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit += 1;
  }
  const text = value >= 9.95 ? formatNumber(Math.round(value)) : formatDecimal(value, 1);
  return `${text} ${units[unit]}`;
}

/** "Xh Ym", "Xm Ys" or "Xs" duration label for recordings. */
export function formatDuration(totalSeconds: number): string {
  const s = Math.max(0, Math.round(totalSeconds));
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  const sec = s % 60;
  if (h > 0) return `${h}h ${m}m`;
  if (m > 0) return `${m}m ${sec}s`;
  return `${sec}s`;
}

/** Relative "last seen": minutes and hours ago, the date after a day. */
export function formatLastSeen(iso: string | null): string {
  if (!iso) return t.lastSeen.never;
  const then = new Date(iso).getTime();
  if (Number.isNaN(then)) return iso;
  const minutes = Math.round((Date.now() - then) / 60_000);
  if (minutes < 1) return t.lastSeen.justNow;
  if (minutes < 60) return t.lastSeen.minutesAgo(minutes);
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return t.lastSeen.hoursAgo(hours);
  return formatDate(iso);
}

initLanguage();
