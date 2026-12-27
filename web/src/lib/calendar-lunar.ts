// The Chinese calendar's day beside a day of the to-dos' calendar, in Simplified Chinese only (#18857, as iOS's
// CalendarLunar; docs/assistant/todos.md "Calendar"): 初二 … 三十, and on the first of a lunar month that month's name
// (正月, 冬月, 腊月, 闰六月). The conversion is the browser's own Chinese calendar (Intl, `zh-CN-u-ca-chinese`); a
// browser without it shows none. The names are the calendar's own, Chinese in every interface language.

/** What reads a day in the Chinese calendar: Intl.DateTimeFormat's formatToParts, or a stand-in in tests. */
export type LunarFormatter = Pick<Intl.DateTimeFormat, "formatToParts">;

const DIGITS = ["", "一", "二", "三", "四", "五", "六", "七", "八", "九"]; // i18n-ignore: the Chinese calendar's numerals

/** A lunar month's day 1 … 30 as the calendar names it: 初一 … 初十, 十一 … 十九, 二十, 廿一 … 廿九, 三十. */
export function lunarDayName(day: number): string | undefined {
  if (!Number.isInteger(day) || day < 1 || day > 30) return undefined;
  if (day === 10) return "初十"; // i18n-ignore: the Chinese calendar's day
  if (day === 20) return "二十"; // i18n-ignore: the Chinese calendar's day
  if (day === 30) return "三十"; // i18n-ignore: the Chinese calendar's day
  const tens = ["初", "十", "廿"][Math.floor(day / 10)]; // i18n-ignore: the Chinese calendar's tens
  return tens + DIGITS[day % 10];
}

/** The browser's Chinese calendar, or null when it has none (it would fall back to the Gregorian one, or throw). */
export function chineseCalendar(
  make: () => Intl.DateTimeFormat = () => new Intl.DateTimeFormat("zh-CN-u-ca-chinese", { month: "long", day: "numeric" }),
): LunarFormatter | null {
  try {
    const f = make();
    return f.resolvedOptions().calendar === "chinese" ? f : null;
  } catch {
    return null;
  }
}

let shared: LunarFormatter | null | undefined;

/** The label beside the day `ms` falls on (its local date): the lunar day, or the lunar month's name on its first day;
 * undefined without a Chinese calendar. */
export function lunarDay(ms: number, f: LunarFormatter | null = shared === undefined ? (shared = chineseCalendar()) : shared): string | undefined {
  if (!f || !Number.isFinite(ms)) return undefined;
  const d = new Date(ms);
  if (!Number.isFinite(d.getTime())) return undefined;
  // noon: the Chinese calendar's day is the local date's, whatever the clock at midnight does
  const noon = new Date(0);
  noon.setFullYear(d.getFullYear(), d.getMonth(), d.getDate());
  noon.setHours(12, 0, 0, 0);
  if (!Number.isFinite(noon.getTime())) return undefined;
  const parts = f.formatToParts(noon);
  const day = Number(parts.find((p) => p.type === "day")?.value);
  if (day === 1) return parts.find((p) => p.type === "month")?.value || undefined;
  return lunarDayName(day);
}
