/**
 * Pure TypeScript Push Intercepts (/push/grading) & Owner Approval Settings helpers aligned with
 * `apple/Shared/PushIntercepts.swift`,
 * `apple/Persona/Views/Assistant/Tasks/PushInterceptsView.swift`,
 * `apple/Persona/Views/Assistant/OwnerApprovalSettings.swift`,
 * `server/internal/assistant/profile.go`, and `server/internal/assistant/owner_action_settings_test.go`.
 * Zero ArkUI dependencies so host `node --test` suites can import directly.
 */

export interface PushInterceptRecord {
  readonly at: string;
  readonly level: string;
  readonly reason: string;
  readonly summary: string;
  readonly title: string;
  readonly body: string;
  readonly related_key: string;
  readonly manager: string;
  readonly also: string[];
  readonly todo_id: string;
  readonly machine_id: string;
  readonly session_id: string;
  readonly group: string;
  readonly url: string;
}

export interface PushInterceptItem {
  readonly id: string;
  readonly timestampMs: number;
  readonly record: PushInterceptRecord;
  readonly summaries: string[];
}

export interface PushInterceptGroups {
  readonly p1: PushInterceptItem[];
  readonly p2: PushInterceptItem[];
  readonly total: number;
}

export interface PushInterceptDestination {
  readonly kind: 'todo' | 'session' | 'url';
  readonly todoId?: string;
  readonly group?: string;
  readonly machineId?: string;
  readonly sessionId?: string;
  readonly url?: string;
}

export interface OwnerApprovalConfig {
  readonly supported: boolean;
  readonly manager: string;
  readonly owner_reply_approval: boolean;
  readonly persistent_owner_action_cards: boolean;
  readonly owner_reply_approval_phrases: string[];
}

export interface ApprovalPhrasesValidation {
  readonly valid: boolean;
  readonly phrases: string[];
  readonly errorKey: '' | 'owner_approval_error_too_many' | 'owner_approval_error_length' | 'owner_approval_error_duplicate';
}

export const OWNER_APPROVAL_MAX_PHRASES = 8;
export const OWNER_APPROVAL_MAX_PHRASE_RUNES = 32;

function asRecord(value: Object | undefined | null): Record<string, Object> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return {};
  return value as Record<string, Object>;
}

function str(rec: Record<string, Object>, key: string, fallback: string = ''): string {
  const v = rec[key];
  return typeof v === 'string' ? v : fallback;
}

function strArray(rec: Record<string, Object>, key: string): string[] {
  const v = rec[key];
  if (!Array.isArray(v)) return [];
  const out: string[] = [];
  for (const item of v as Object[]) {
    if (typeof item === 'string') out.push(item);
  }
  return out;
}

export function pushLnModePath(): string {
  return '/api/v1/push/grading';
}

export function pushInterceptsPath(): string {
  return '/api/v1/push/intercepts';
}

export function assistantSettingsPath(): string {
  return '/api/v1/assistant';
}

export function parseLnModeResponse(raw: Record<string, Object>): boolean {
  return raw['enabled'] === true;
}

export function buildLnModePayload(enabled: boolean): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['enabled'] = enabled;
  return payload;
}

function oneLine(value: string): string {
  return (value || '').trim().split(/\s+/).filter((part: string) => !!part).join(' ');
}

export function pushInterceptSummaries(record: PushInterceptRecord): string[] {
  const candidates = [oneLine(record.summary), oneLine(record.title), oneLine(record.body)];
  const primary = candidates.find((item: string) => item.length > 0) || '';
  const merged = record.also.map((item: string) => oneLine(item)).filter((item: string) => item.length > 0);
  const all = primary ? [primary].concat(merged) : merged;
  return all.length > 0 ? all : [''];
}

export function parsePushInterceptsResponse(raw: Record<string, Object>): PushInterceptRecord[] {
  const rows = Array.isArray(raw['intercepts']) ? (raw['intercepts'] as Object[]) : [];
  const out: PushInterceptRecord[] = [];
  for (const item of rows) {
    if (!item || typeof item !== 'object' || Array.isArray(item)) continue;
    const rec = item as Record<string, Object>;
    const at = str(rec, 'at');
    const level = str(rec, 'level');
    const reason = str(rec, 'reason');
    if (!at || !level || !reason) continue;
    out.push({
      at,
      level,
      reason,
      summary: str(rec, 'summary'),
      title: str(rec, 'title'),
      body: str(rec, 'body'),
      related_key: str(rec, 'related_key'),
      manager: str(rec, 'manager'),
      also: strArray(rec, 'also'),
      todo_id: str(rec, 'todo_id'),
      machine_id: str(rec, 'machine_id'),
      session_id: str(rec, 'session_id'),
      group: str(rec, 'group'),
      url: str(rec, 'url')
    });
  }
  return out;
}

function isSameLocalDay(aMs: number, bMs: number): boolean {
  const da = new Date(aMs);
  const db = new Date(bMs);
  return da.getFullYear() === db.getFullYear() &&
    da.getMonth() === db.getMonth() &&
    da.getDate() === db.getDate();
}

export function groupPushIntercepts(
  records: readonly PushInterceptRecord[],
  nowMs: number = Date.now()
): PushInterceptGroups {
  const occurrences = new Map<string, number>();
  const p1: PushInterceptItem[] = [];
  const p2: PushInterceptItem[] = [];
  for (const record of records) {
    if ((record.level !== 'P1' && record.level !== 'P2') || !record.reason) continue;
    const ms = Date.parse(record.at);
    if (!Number.isFinite(ms) || !isSameLocalDay(ms, nowMs)) continue;
    const base = [record.at, record.level, record.reason, record.related_key, record.manager].join('\u001e');
    const count = occurrences.get(base) ?? 0;
    occurrences.set(base, count + 1);
    const id = count === 0 ? base : base + '#' + String(count);
    const item: PushInterceptItem = {
      id,
      timestampMs: ms,
      record,
      summaries: pushInterceptSummaries(record)
    };
    if (record.level === 'P1') p1.push(item);
    else p2.push(item);
  }
  return { p1, p2, total: p1.length + p2.length };
}

export function pushInterceptReasonKey(reason: string): string {
  if (reason === 'ln_dedup_12h') return 'push_intercept_reason_dedup';
  if (reason === 'ln_p2_silent') return 'push_intercept_reason_silent';
  return 'push_intercept_reason_briefing';
}

function isHttpUrl(value: string): string {
  const clean = (value || '').trim();
  if (!clean) return '';
  if (/^https?:\/\/[^\s/$.?#].[^\s]*$/i.test(clean)) return clean;
  return '';
}

export function resolvePushInterceptDestination(
  record: PushInterceptRecord,
  knownTodoIds: readonly string[] = []
): PushInterceptDestination | null {
  const todoId = record.todo_id.trim();
  if (todoId && knownTodoIds.includes(todoId)) {
    return { kind: 'todo', todoId };
  }
  const machineId = record.machine_id.trim();
  const sessionId = record.session_id.trim();
  if (machineId && sessionId) {
    return { kind: 'session', group: record.group, machineId, sessionId };
  }
  const directUrl = isHttpUrl(record.url);
  if (directUrl) {
    return { kind: 'url', url: directUrl };
  }
  const related = record.related_key.trim();
  if (related.startsWith('todo:')) {
    const body = related.slice('todo:'.length);
    const at = body.indexOf('@');
    const extracted = (at >= 0 ? body.slice(0, at) : body).trim();
    if (extracted && knownTodoIds.includes(extracted)) {
      return { kind: 'todo', todoId: extracted };
    }
  }
  const relatedUrl = isHttpUrl(related);
  if (relatedUrl) {
    return { kind: 'url', url: relatedUrl };
  }
  return null;
}

export function formatInterceptTime(timestampMs: number): string {
  if (!Number.isFinite(timestampMs)) return '';
  const d = new Date(timestampMs);
  return String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0');
}

// --- Owner Approval Settings ---

export function parseOwnerApprovalConfig(raw: Record<string, Object>): OwnerApprovalConfig {
  const hasApproval = typeof raw['owner_reply_approval'] === 'boolean';
  const hasPersistent = typeof raw['persistent_owner_action_cards'] === 'boolean';
  const hasPhrases = Array.isArray(raw['owner_reply_approval_phrases']);
  if (!hasApproval || !hasPersistent || !hasPhrases) {
    return {
      supported: false,
      manager: str(raw, 'manager'),
      owner_reply_approval: false,
      persistent_owner_action_cards: false,
      owner_reply_approval_phrases: []
    };
  }
  const phrases: string[] = [];
  for (const item of raw['owner_reply_approval_phrases'] as Object[]) {
    if (typeof item === 'string') phrases.push(item);
  }
  return {
    supported: true,
    manager: str(raw, 'manager'),
    owner_reply_approval: raw['owner_reply_approval'] === true,
    persistent_owner_action_cards: raw['persistent_owner_action_cards'] === true,
    owner_reply_approval_phrases: phrases
  };
}

export function parseApprovalPhrasesText(text: string): string[] {
  const lines = (text || '').split(/\r?\n/);
  const out: string[] = [];
  for (const line of lines) {
    const trimmed = line.trim();
    if (trimmed) out.push(trimmed);
  }
  return out;
}

function runeCount(text: string): number {
  let count = 0;
  for (let i = 0; i < text.length; i++) {
    const c = text.charCodeAt(i);
    if (c >= 0xd800 && c <= 0xdbff && i + 1 < text.length) {
      const next = text.charCodeAt(i + 1);
      if (next >= 0xdc00 && next <= 0xdfff) i++;
    }
    count++;
  }
  return count;
}

/**
 * Validates exact approval phrases matching Go Hub (`server/internal/assistant/profile.go`):
 * - Empty array [] is valid (explicitly disables reply approval).
 * - At most 8 phrases.
 * - Each phrase must be trimmed, non-empty, 1..32 Unicode code points, and unique.
 */
export function validateApprovalPhrases(phrases: readonly string[]): ApprovalPhrasesValidation {
  if (phrases.length > OWNER_APPROVAL_MAX_PHRASES) {
    return { valid: false, phrases: phrases.slice(), errorKey: 'owner_approval_error_too_many' };
  }
  const seen = new Set<string>();
  const out: string[] = [];
  for (const phrase of phrases) {
    const trimmed = phrase.trim();
    if (!phrase || trimmed !== phrase) {
      return { valid: false, phrases: phrases.slice(), errorKey: 'owner_approval_error_length' };
    }
    const runes = runeCount(phrase);
    if (runes < 1 || runes > OWNER_APPROVAL_MAX_PHRASE_RUNES) {
      return { valid: false, phrases: phrases.slice(), errorKey: 'owner_approval_error_length' };
    }
    if (seen.has(phrase)) {
      return { valid: false, phrases: phrases.slice(), errorKey: 'owner_approval_error_duplicate' };
    }
    seen.add(phrase);
    out.push(phrase);
  }
  return { valid: true, phrases: out, errorKey: '' };
}

export function phrasesEqual(a: readonly string[], b: readonly string[]): boolean {
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    if (a[i] !== b[i]) return false;
  }
  return true;
}

export function buildOwnerApprovalSwitchPayload(field: 'reply' | 'persistent', on: boolean): Record<string, Object> {
  const payload: Record<string, Object> = {};
  if (field === 'reply') payload['owner_reply_approval'] = on;
  else payload['persistent_owner_action_cards'] = on;
  return payload;
}

export function buildOwnerApprovalPhrasesPayload(phrases: readonly string[]): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['owner_reply_approval_phrases'] = phrases.slice();
  return payload;
}

export function verifyOwnerApprovalSwitchResponse(
  response: OwnerApprovalConfig,
  expectedManager: string,
  field: 'reply' | 'persistent',
  expectedOn: boolean
): boolean {
  if (!response.supported || response.manager !== expectedManager) return false;
  return field === 'reply'
    ? response.owner_reply_approval === expectedOn
    : response.persistent_owner_action_cards === expectedOn;
}

export function verifyOwnerApprovalPhrasesResponse(
  response: OwnerApprovalConfig,
  expectedManager: string,
  expectedPhrases: readonly string[]
): boolean {
  if (!response.supported || response.manager !== expectedManager) return false;
  return phrasesEqual(response.owner_reply_approval_phrases, expectedPhrases);
}

export function isApprovalPhrasesDirty(
  draftText: string,
  savedPhrases: readonly string[]
): boolean {
  return !phrasesEqual(parseApprovalPhrasesText(draftText), savedPhrases);
}

export function reconcileApprovalPhraseDraft(
  currentDraftText: string,
  dirty: boolean,
  serverPhrases: readonly string[]
): string {
  return dirty ? currentDraftText : serverPhrases.join('\n');
}
