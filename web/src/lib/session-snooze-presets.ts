// The snooze menu's preset deadlines and the custom time field's value (#44352). Only the snooze menus use these;
// lib/session-snooze.ts keeps what the sidebar reads on the first screen.

/** Computes quick snooze preset deadlines in local time, returned as ISO-8601 UTC strings. */
export function snoozePresetUntil(preset: "2h" | "tonight" | "tomorrow_morning", now = new Date()): string {
  const base = new Date(now.getTime());
  if (preset === "2h") {
    return new Date(base.getTime() + 2 * 60 * 60 * 1000).toISOString();
  }
  if (preset === "tonight") {
    const target = new Date(base.getFullYear(), base.getMonth(), base.getDate(), 20, 0, 0, 0);
    // If it is already past 19:00 local time, fall forward by 2 hours so "Tonight" is always meaningfully in the future.
    if (target.getTime() <= base.getTime() + 60 * 60 * 1000) {
      return new Date(base.getTime() + 2 * 60 * 60 * 1000).toISOString();
    }
    return target.toISOString();
  }
  // Tomorrow at 09:00 local time.
  const target = new Date(base.getFullYear(), base.getMonth(), base.getDate() + 1, 9, 0, 0, 0);
  return target.toISOString();
}

/** Formats a Date as a local datetime-local input default value (YYYY-MM-DDTHH:MM). */
export function toDateTimeLocalValue(date: Date): string {
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}
