import { fireEvent, render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import LanguageSwitch from '../components/LanguageSwitch';
import { en } from './en';
import { pl } from './pl';
import {
  LANGUAGE_STORAGE_KEY,
  detectLanguage,
  formatBytes,
  formatDate,
  formatDecimal,
  formatLastSeen,
  formatLocale,
  formatLocaleFor,
  formatNumber,
  formatTime,
  getLanguage,
  initLanguage,
  setLanguage,
  t,
} from './strings';

/** What the browser reports as its preferred languages from now on. */
function preferLanguages(...tags: string[]) {
  Object.defineProperty(window.navigator, 'languages', {
    configurable: true,
    get: () => tags,
  });
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe('detectLanguage', () => {
  it.each([
    [null, ['pl-PL', 'en'], 'pl'],
    [null, ['de-DE', 'pl', 'en'], 'pl'],
    [null, ['en-US', 'pl'], 'en'],
    [null, ['PL'], 'pl'],
    [null, ['de-DE', 'fr'], 'en'],
    [null, [], 'en'],
    ['pl', ['en-US'], 'pl'],
    ['en', ['pl-PL'], 'en'],
    ['de', ['pl-PL'], 'pl'],
    ['', ['de'], 'en'],
  ] as const)('stored %j, browser %j → %s', (stored, preferred, want) => {
    expect(detectLanguage(stored, preferred)).toBe(want);
  });
});

describe('initLanguage', () => {
  it('follows a browser that puts Polish first among the supported languages', () => {
    preferLanguages('de-DE', 'pl-PL', 'en-US');
    initLanguage();
    expect(getLanguage()).toBe('pl');
    expect(t.common.cancel).toBe(pl.common.cancel);
    expect(document.documentElement.lang).toBe('pl');
    expect(formatLocale()).toBe('pl-PL');
  });

  it('falls back to English for a browser without a supported language', () => {
    preferLanguages('de-DE', 'fr-FR');
    initLanguage();
    expect(getLanguage()).toBe('en');
    expect(t.common.cancel).toBe(en.common.cancel);
    expect(document.documentElement.lang).toBe('en');
    expect(formatLocale()).toBe('en');
  });

  it('ignores a stored value that names no supported language', () => {
    preferLanguages('pl-PL');
    window.localStorage.setItem(LANGUAGE_STORAGE_KEY, 'de');
    initLanguage();
    expect(getLanguage()).toBe('pl');
  });

  it('uses the browser languages when storage throws', () => {
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new DOMException('blocked', 'SecurityError');
    });
    preferLanguages('pl-PL');
    initLanguage();
    expect(getLanguage()).toBe('pl');
  });
});

describe('setLanguage', () => {
  it('stores the choice, which wins over the browser on the next load', () => {
    preferLanguages('pl-PL');
    initLanguage();
    setLanguage('en');
    expect(window.localStorage.getItem(LANGUAGE_STORAGE_KEY)).toBe('en');
    expect(document.documentElement.lang).toBe('en');
    initLanguage();
    expect(getLanguage()).toBe('en');
  });

  it('applies the choice when storage throws', () => {
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new DOMException('blocked', 'SecurityError');
    });
    setLanguage('pl');
    expect(getLanguage()).toBe('pl');
    expect(t.common.cancel).toBe(pl.common.cancel);
  });
});

describe('LanguageSwitch', () => {
  it('switches the copy to the selected language and stores the choice', () => {
    render(<LanguageSwitch />);
    const select = screen.getByRole('combobox', { name: en.common.language });
    expect(screen.getByRole('option', { name: en.languageName })).toBeTruthy();
    expect(screen.getByRole('option', { name: pl.languageName })).toBeTruthy();
    fireEvent.change(select, { target: { value: 'pl' } });
    expect(screen.getByRole('combobox', { name: pl.common.language })).toBe(select);
    expect(window.localStorage.getItem(LANGUAGE_STORAGE_KEY)).toBe('pl');
    expect(document.documentElement.lang).toBe('pl');
  });
});

describe('dictionaries', () => {
  /** Every leaf of a dictionary: its key path and value. */
  function leaves(o: object, path: string[] = []): [string, unknown][] {
    return Object.entries(o).flatMap(([k, v]): [string, unknown][] =>
      v !== null && typeof v === 'object'
        ? leaves(v, [...path, k])
        : [[JSON.stringify([...path, k]), v]],
    );
  }

  const shape = (o: object) => leaves(o).map(([p, v]) => `${p} ${typeof v}`).sort();

  it('pl has exactly the keys of en, with the same kinds of values', () => {
    expect(shape(pl)).toEqual(shape(en));
  });

  it('has no empty strings', () => {
    for (const dict of [en, pl]) {
      expect(leaves(dict).filter(([, v]) => v === '')).toEqual([]);
    }
  });

  // The app's labels in RdestStream-Android res/values/strings.xml and
  // res/values-pl/strings.xml: app_tab_stream, app_pairing_scan_qr and
  // app_pairing_server_url (the pairing card of the Stream tab).
  it('names the app’s tab, button and field in the PIN dialog', () => {
    expect(en.pin.hint).toContain('“Scan QR code” on the Stream tab');
    expect(en.pin.serverLabel).toBe('Server address');
    expect(pl.pin.hint).toContain('na karcie Transmisja dotknij „Zeskanuj kod QR”');
    expect(pl.pin.serverLabel).toBe('Adres serwera');
  });
});

describe('plural forms', () => {
  it('English: one, other', () => {
    expect(en.views.summary(1)).toBe('1 stream');
    expect(en.views.summary(0)).toBe('0 streams');
    expect(en.views.summary(2)).toBe('2 streams');
    expect(en.teams.summary(1, 5)).toBe('1 member · 5 streams');
  });

  it('Polish: one, few (2–4 except 12–14), many', () => {
    expect(pl.recordings.pieces(1)).toBe('1 fragment');
    expect(pl.recordings.pieces(2)).toBe('2 fragmenty');
    expect(pl.recordings.pieces(4)).toBe('4 fragmenty');
    expect(pl.recordings.pieces(5)).toBe('5 fragmentów');
    expect(pl.recordings.pieces(12)).toBe('12 fragmentów');
    expect(pl.recordings.pieces(22)).toBe('22 fragmenty');
    expect(pl.recordings.pieces(112)).toBe('112 fragmentów');
    expect(pl.teams.summary(1, 5)).toBe('1 członek · 5 streamów');
  });
});

describe('formatting follows the language', () => {
  // 21 Dec 2026, 14:05:09 and 09:05 local time.
  const when = new Date(2026, 11, 21, 14, 5, 9);
  const morning = new Date(2026, 11, 21, 9, 5, 0);

  it('formats en-US numbers, sizes and dates in English', () => {
    expect(formatNumber(12345.5)).toBe('12,345.5');
    expect(formatDecimal(12345.678, 1)).toBe('12,345.7');
    expect(formatDecimal(0.5, 2)).toBe('0.50');
    expect(formatBytes(1536)).toBe('1.5 KB');
    expect(formatBytes(1023)).toBe('1,023 B');
    expect(formatBytes(1023 * 1024)).toBe('1,023 KB');
    // The unit follows the rounded value: never "1,024 KB" or "10.0 KB".
    expect(formatBytes(1023.6 * 1024)).toBe('1.0 MB');
    expect(formatBytes(1023.6 * 1024 ** 3)).toBe('1.0 TB');
    expect(formatBytes(9.96 * 1024)).toBe('10 KB');
    expect(formatBytes(9.94 * 1024)).toBe('9.9 KB');
    expect(formatDate(when, { day: '2-digit', month: '2-digit', year: 'numeric' })).toBe('12/21/2026');
  });

  it('formats Polish numbers, sizes and dates in Polish', () => {
    setLanguage('pl');
    expect(formatNumber(12345.5)).toBe('12\u00a0345,5');
    expect(formatDecimal(12345.678, 1)).toBe('12\u00a0345,7');
    expect(formatDecimal(0.5, 2)).toBe('0,50');
    expect(formatBytes(1536)).toBe('1,5 KB');
    expect(formatDate(when, { day: '2-digit', month: '2-digit', year: 'numeric' })).toBe('21.12.2026');
  });

  it('formats the numbers inside dictionary functions', () => {
    expect(t.users.pageInfo(1, 50, 12345)).toBe('1–50 of 12,345');
    expect(t.recordings.pieces(12345)).toBe('12,345 parts');
    expect(t.stats.uptimeLong(5, 3, 12)).toBe('5 d 3 h 12 min');
    expect(t.stats.uptimeLong(0, 0, 7)).toBe('7 min');
    expect(t.stats.uptimeLong(1234, 0, 1)).toBe('1,234 d 1 min');
    setLanguage('pl');
    expect(t.users.pageInfo(1, 50, 12345)).toBe('1–50 z 12\u00a0345');
    expect(t.teams.summary(1, 12345)).toBe('1 członek · 12\u00a0345 streamów');
  });

  it('writes a 12-hour clock without a leading zero and a 24-hour one with it', () => {
    expect(formatTime(when)).toBe('2:05 PM');
    expect(formatTime(morning)).toBe('9:05 AM');
    expect(formatTime(when, true)).toBe('2:05:09 PM');
    setLanguage('pl');
    expect(formatTime(when)).toBe('14:05');
    expect(formatTime(morning)).toBe('09:05');
    expect(formatTime(when, true)).toBe('14:05:09');
  });

  it('keeps the regional format of a preferred browser language of the UI language', () => {
    expect(formatLocaleFor('en', ['pl-PL', 'en-GB'])).toBe('en-GB');
    expect(formatLocaleFor('pl', ['en-GB'])).toBe('pl');
    preferLanguages('en-GB');
    initLanguage();
    expect(formatTime(when)).toBe('14:05');
    expect(formatTime(morning)).toBe('09:05');
  });

  it('words "last seen" in the active language', () => {
    vi.spyOn(Date, 'now').mockReturnValue(new Date('2026-12-21T12:00:00Z').getTime());
    expect(formatLastSeen(null)).toBe('never');
    expect(formatLastSeen('2026-12-21T11:55:00Z')).toBe('5 min ago');
    setLanguage('pl');
    expect(formatLastSeen('2026-12-21T09:00:00Z')).toBe('3 godz. temu');
  });
});
