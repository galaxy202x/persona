// Pure helpers for Agent session snooze state, preset deadlines, and wake-time formatting (#44352).
import type { Session } from "./types";
import { timeMs } from "./times";

/** Reports whether session s has an active future snooze deadline at nowMs. */
export function isSessionSnoozed(s: Pick<Session, "snoozed_until"> | undefined, nowMs = Date.now()): boolean {
  if (!s?.snoozed_until) return false;
  const until = timeMs(s.snoozed_until);
  return Number.isFinite(until) && until > nowMs;
}

/** Formats a snooze wake time compactly for sidebar row hints (HH:MM today, or Mon/Date HH:MM on another day). */
export function formatSnoozeWakeTime(iso: string | undefined, now = new Date(), locale?: string): string {
  if (!iso) return "";
  const ms = timeMs(iso);
  if (!Number.isFinite(ms)) return "";
  const d = new Date(ms);
  const sameDay = d.getFullYear() === now.getFullYear()
    && d.getMonth() === now.getMonth()
    && d.getDate() === now.getDate();
  try {
    if (sameDay) {
      return new Intl.DateTimeFormat(locale, { hour: "2-digit", minute: "2-digit" }).format(d);
    }
    return new Intl.DateTimeFormat(locale, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" }).format(d);
  } catch {
    return new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit" }).format(d);
  }
}

/** Partition visible/offline Agent sessions into active rows and sorted snoozed rows (#44352). */
export function collectSnoozedSessions(
  shown: readonly Session[],
  offline: readonly Session[],
  filter: string,
  keyOf: (s: Session) => string,
  nowMs = Date.now(),
): { snoozed: Session[]; snoozedKeys: Set<string> } {
  if (filter !== "all") return { snoozed: [], snoozedKeys: new Set() };
  const snoozed: Session[] = [];
  const snoozedKeys = new Set<string>();
  for (const s of shown) {
    if (!isSessionSnoozed(s, nowMs)) continue;
    const k = keyOf(s);
    if (snoozedKeys.has(k)) continue;
    snoozedKeys.add(k);
    snoozed.push(s);
  }
  for (const s of offline) {
    if (!isSessionSnoozed(s, nowMs)) continue;
    const k = keyOf(s);
    if (snoozedKeys.has(k)) continue;
    snoozedKeys.add(k);
    snoozed.push(s);
  }
  snoozed.sort((a, b) => (a.snoozed_until ?? "").localeCompare(b.snoozed_until ?? ""));
  return { snoozed, snoozedKeys };
}
