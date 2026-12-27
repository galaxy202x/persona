// Lengths of time in words, and Chinese or Japanese text set tight: only what loads after the first screen writes them.
import { t } from "../i18n";

export function duration(ms: number): string {
  const s = Math.max(0, Math.round(ms / 1000));
  if (s < 60) return t("lib-format.seconds", { s });
  const m = Math.floor(s / 60);
  if (m < 60) return s % 60 ? t("lib-format.minutes_seconds", { m, s: s % 60 }) : t("lib-format.minutes", { m });
  const h = Math.floor(m / 60);
  return m % 60 ? t("lib-format.hours_minutes", { h, m: m % 60 }) : t("lib-format.hours", { h });
}

// For a running timer in a list: minutes are enough once past one.
export function shortDuration(ms: number): string {
  const s = Math.max(0, Math.round(ms / 1000));
  if (s < 60) return t("lib-format.seconds", { s });
  const m = Math.floor(s / 60);
  if (m < 60) return t("lib-format.minutes", { m });
  return m % 60 ? t("lib-format.hours_minutes", { h: Math.floor(m / 60), m: m % 60 }) : t("lib-format.hours", { h: m / 60 });
}

/**
 * Drops template spaces between adjacent Chinese characters. Spaces around Latin product names remain;
 * other scripts are left alone.
 */
export function tightCJK(text: string): string {
  return text.replace(/(?<=\p{Script=Han}) (?=\p{Script=Han})/gu, "");
}
