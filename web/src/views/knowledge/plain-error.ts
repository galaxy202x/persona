// Mirror of settings-v2/plain-error-text.ts for the Knowledge lazy route: keeping it local avoids adding a new
// shared chunk dependency to the route map (FIRST_SCREEN_BUDGET zero inflation). Keep both copies in sync.
import { ApiError, errorText } from "../../lib/api";

/** The Hub's own structured error sentence: only a JSON answer, not hidden as an internal error, and not already
 *  the localized `user_message`. Plain-text/HTML gateway bodies and HTTP status fallbacks are diagnostics. */
function hubErrorReason(e: ApiError): string {
  if (!e.isJson || e.code === "internal") return "";
  const um = typeof e.body.user_message === "string" ? e.body.user_message.trim() : "";
  if (um) return "";
  const status = `HTTP ${e.status}`;
  const reason = e.message.trim();
  return reason && reason !== status ? reason : "";
}

interface StatusTail {
  base: string;
  reason: string;
  fullWidth: boolean;
}

/** Splits a trailing diagnostic status tail such as `(HTTP 500, req-1)` or `(HTTP 503: reason)` from the sentence
 *  before it. The outer parenthesis is matched at the very end, so a Hub reason that itself contains parentheses is
 *  still read whole. */
function splitStatusTail(text: string): StatusTail | null {
  const trimmed = text.trim();
  const lastAscii = trimmed.lastIndexOf("(HTTP ");
  // i18n-ignore: full-width paren matched against the hub's own zh-Hans/ja error output.
  const lastFull = trimmed.lastIndexOf("（HTTP ");
  const idx = Math.max(lastAscii, lastFull);
  if (idx < 0) return null;
  const opener = trimmed[idx];
  const closes = trimmed.endsWith("）") || trimmed.endsWith(")"); // i18n-ignore: hub output bracket forms
  if (!closes) return null;
  const inner = trimmed.slice(idx + 1, -1);
  const match = /^HTTP\s*\d{3}(?:\s*[,，][^:：]*)?(?:\s*[:：]\s*([\s\S]*))?$/i.exec(inner); // i18n-ignore: hub status-tail punctuation
  if (!match) return null;
  const base = trimmed.slice(0, idx).trim();
  if (!base) return null;
  return { base, reason: (match[1] ?? "").trim(), fullWidth: opener === "（" }; // i18n-ignore: bracket detection from hub text
}

/** Keep the hub's own sentence for the reader, but drop a trailing diagnostic status tail such as
 *  `(HTTP 500, req-1)` in ASCII or full-width parentheses. A real Hub refusal reason after the status
 *  (`(HTTP 503: reason)`) is kept, without the HTTP code; a plain-text/HTML gateway body or an internal error is only
 *  a diagnostic tail and is dropped whole. zh-Hans and ja templates wrap the detail in full-width parens, so both
 *  bracket forms are accepted. When the whole message is only the status tail, fall back to the original text so the
 *  reader never sees an empty error. */
export function plainErrorText(e: unknown): string {
  const text = errorText(e).trim();
  const tail = splitStatusTail(text);
  if (!tail) return text;
  const reason = e instanceof ApiError ? hubErrorReason(e) : tail.reason;
  if (!reason) return tail.base;
  return tail.fullWidth ? `${tail.base}（${reason}）` : `${tail.base} (${reason})`; // i18n-ignore: mirror hub full-width wrapping
}
