// Locale-aware numbers, dates and times. strings.ts sets the locale with the
// language and re-exports these; the dictionaries import them from here
// (strings.ts imports the dictionaries).

let locale = 'en';

/** Set by strings.ts on every language change. */
export function setFormatLocale(tag: string): void {
  locale = tag;
}

/** BCP 47 locale of the active language's dates and numbers. */
export function formatLocale(): string {
  return locale;
}

export function formatNumber(n: number, options?: Intl.NumberFormatOptions): string {
  return new Intl.NumberFormat(locale, options).format(n);
}

/** Exactly `digits` decimals: "12,345.7" ("12 345,7" in pl). */
export function formatDecimal(n: number, digits: number): string {
  return formatNumber(n, { minimumFractionDigits: digits, maximumFractionDigits: digits });
}

/**
 * Date.toLocaleString in the active locale: date and time without options,
 * only the requested fields with them.
 */
export function formatDate(
  value: Date | string | number,
  options?: Intl.DateTimeFormatOptions,
): string {
  return new Date(value).toLocaleString(locale, options);
}

/**
 * Time of day: "2:05 PM" on a 12-hour clock, "14:05" and "09:05" on a
 * 24-hour one; seconds on request.
 */
export function formatTime(value: Date | string | number, seconds = false): string {
  const cycle = new Intl.DateTimeFormat(locale, { hour: 'numeric' }).resolvedOptions().hourCycle;
  return formatDate(value, {
    hour: cycle === 'h11' || cycle === 'h12' ? 'numeric' : '2-digit',
    minute: '2-digit',
    ...(seconds ? { second: '2-digit' } : {}),
  });
}
