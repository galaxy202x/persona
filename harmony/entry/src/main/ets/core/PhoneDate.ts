import {
  formatWhen,
  isMeaningfulTime,
  MEANINGFUL_SINCE_MS
} from './TimeRule.ts';

function local24HourTime(date: Date): string {
  return String(date.getHours()).padStart(2, '0') + ':' + String(date.getMinutes()).padStart(2, '0');
}

function formatDateWithLocale(date: Date, locale: string, options: Intl.DateTimeFormatOptions): string {
  const tag = locale.trim().replace(/_/g, '-');
  if (tag) {
    try {
      return new Intl.DateTimeFormat(tag, options).format(date);
    } catch {
      // Fall back to the runtime default locale when a malformed tag is supplied.
    }
  }
  return new Intl.DateTimeFormat(undefined, options).format(date);
}

/** Fmt.relative on iPhone compares local calendar days after the minute range. */
export function relativeActivityDate(at: number, now: number, locale: string, justNow: string, minutesAgo: string, yesterday: string, clockStyle: string = ''): string {
  if (!Number.isFinite(at) || !Number.isFinite(now)) return '';
  const date = new Date(at);
  const nowDate = new Date(now);
  if (!Number.isFinite(date.getTime()) || !Number.isFinite(nowDate.getTime())) return '';
  if (!isMeaningfulTime(at, now)) return '';
  const seconds = (now - at) / 1000;
  if (seconds < 45) return justNow;
  if (seconds < 3600) return minutesAgo.replace('{n}', String(Math.max(1, Math.floor(seconds / 60))));
  const localDay = (value: Date): number => Date.UTC(value.getFullYear(), value.getMonth(), value.getDate()) / 86400000;
  const days = localDay(nowDate) - localDay(date);
  if (!days) {
    // When no clock is selected, the iPhone's Simplified Chinese short time is 09:57. Native Intl defaults differ.
    if (clockStyle === '24' || (clockStyle === 'locale' && /^zh(?:[-_](?:CN|SG|Hans)(?:[-_]|$)|$)/i.test(locale.trim()))) return local24HourTime(date);
    if (clockStyle === '12') return formatDateWithLocale(date, locale, {hour: 'numeric', minute: '2-digit', hour12: true});
    return formatDateWithLocale(date, locale, {hour: 'numeric', minute: '2-digit'});
  }
  if (days === 1) return yesterday;
  if (seconds < 6 * 86400) return formatDateWithLocale(date, locale, {weekday: 'long'});
  return formatDateWithLocale(date, locale, {month: 'short', day: 'numeric'});
}

/** A due date always names its weekday. Whole-day deadlines keep their local calendar date. */
export function phoneDueDate(at: number, now: number, locale: string, timed: boolean): string {
  if (!Number.isFinite(at) || at < MEANINGFUL_SINCE_MS) return '';
  const date = new Date(at);
  if (!Number.isFinite(date.getTime())) return '';
  const options: Intl.DateTimeFormatOptions = {weekday: 'short', month: 'short', day: 'numeric'};
  const nowDate = new Date(now);
  if (!Number.isFinite(nowDate.getTime()) || date.getFullYear() !== nowDate.getFullYear()) options.year = 'numeric';
  if (timed) { options.hour = 'numeric'; options.minute = '2-digit'; }
  return formatDateWithLocale(date, locale, options);
}

/** Match the compact plan line's calendar day, abbreviated weekday and the user's local time. */
export function phoneTodoPlanDate(at: number, now: number, locale: string, timed: boolean): string {
  if (!Number.isFinite(at) || at < MEANINGFUL_SINCE_MS) return '';
  const date = new Date(at);
  if (!Number.isFinite(date.getTime())) return '';
  if (!/^zh(?:-|_|$)/i.test(locale.trim())) return phoneDueDate(at, now, locale, timed);
  const nowDate = new Date(now);
  const showsYear = !Number.isFinite(nowDate.getTime()) || date.getFullYear() !== nowDate.getFullYear();
  const day = formatDateWithLocale(date, locale, {month: 'short', day: 'numeric',
    year: showsYear ? 'numeric' : undefined});
  const weekday = formatDateWithLocale(date, locale, {weekday: 'short'});
  return day + ' ' + weekday + (timed ? ' ' + local24HourTime(date) : '');
}

/** Canonical Design System 5.8 list timestamp helper ("Just now", minutes/hours today, calendar date before today). */
export function phoneWhenText(
  atIsoOrMs: string | number,
  nowIsoOrMs: string | number = Date.now(),
  locale: string = 'en',
  timeZone?: string
): string {
  return formatWhen(atIsoOrMs, nowIsoOrMs, locale, timeZone);
}

/** Elapsed time for a live exchange, starting at its transcript input or wake. */
export function workingTurnLabel(start: number, now: number, translate: (key: string) => string): string {
  if (!Number.isFinite(start) || start <= 0 || !Number.isFinite(now) || now < start) return translate('working');
  const seconds = Math.floor((now - start) / 1000);
  const minutes = Math.floor(seconds / 60);
  if (minutes === 0) return translate('phone_working_seconds').replace('{s}', String(seconds));
  if (minutes >= 60) return translate('phone_working_hours_minutes')
    .replace('{h}', String(Math.floor(minutes / 60))).replace('{m}', String(minutes % 60));
  const pattern = seconds % 60 ? 'phone_working_minutes_seconds' : 'phone_working_minutes';
  return translate(pattern).replace('{m}', String(minutes)).replace('{s}', String(seconds % 60));
}
