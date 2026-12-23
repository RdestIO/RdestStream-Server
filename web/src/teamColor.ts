import type { CSSProperties } from 'react';

/**
 * Preset palette for team colors (admin picks one in the team menu).
 * Chosen to stay distinguishable on the dark theme.
 */
export const TEAM_COLOR_PALETTE = [
  '#ef4444', // red
  '#f97316', // orange
  '#f59e0b', // amber
  '#84cc16', // lime
  '#22c55e', // green
  '#14b8a6', // teal
  '#06b6d4', // cyan
  '#3b82f6', // blue
  '#6366f1', // indigo
  '#a855f7', // purple
  '#ec4899', // pink
  '#78716c', // stone
] as const;

/** Readable text color (near-black/near-white) for a '#rrggbb' background. */
export function contrastText(hex: string): string {
  const r = parseInt(hex.slice(1, 3), 16);
  const g = parseInt(hex.slice(3, 5), 16);
  const b = parseInt(hex.slice(5, 7), 16);
  // Perceived luminance (sRGB weights); threshold tuned for the palette above.
  const lum = 0.2126 * r + 0.7152 * g + 0.0722 * b;
  return lum > 140 ? '#04070d' : '#f5f7fa';
}

/**
 * Inline style for a team chip/badge. Empty or missing color returns
 * undefined so the default (muted outline) look applies.
 */
export function teamChipStyle(color?: string | null): CSSProperties | undefined {
  if (!color) return undefined;
  return { background: color, borderColor: color, color: contrastText(color) };
}
