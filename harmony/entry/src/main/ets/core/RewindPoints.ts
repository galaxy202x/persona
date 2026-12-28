// Pure cross-platform contract for rewinding a Persona conversation to any turn or reply
// (apple/Shared/RewindPoints.swift, apple/Persona/Views/Chat/Rewind.swift,
// spec/fixtures/rewind-edit/rewind_points.json, #41768).
// Zero ArkUI/kit imports so Node host tests can import this module directly.

import type { TranscriptItem } from './Domain';
import { evaluateRewindEligibility } from './RewindEdit.ts';
import type {
  RewindBlockReason,
  RewindEligibilityItem,
  RewindEligibilitySession,
  ViewerRole,
} from './RewindEdit.ts';
import { legacyContextTag } from './WireCompatibility.ts';

export type RewindPointBlockReason =
  | 'archived'
  | 'read_only'
  | 'guest'
  | 'unsupported'
  | 'not_yours'
  | 'retired_segment'
  | 'before_compact'
  | 'switching'
  | 'offline'
  | 'needs_you'
  | 'working'
  | 'queued';

export type RewindPointAlternative = 'branch';

export interface RewindPointEligibility {
  readonly canRewind: boolean;
  /** A turn is running: the rewind stops it first. */
  readonly needsStop: boolean;
  readonly blockReason: RewindPointBlockReason | null;
  /** What a row offers instead of a rewind that cannot be done. */
  readonly alternative: RewindPointAlternative | null;
  /** The message is the owner's text: its words go back into the composer. */
  readonly restoresText: boolean;
}

/** Response from `POST .../rewind` with `restore: "preview"`. It changes nothing. */
export interface RewindPointPreview {
  readonly targetItemId: string;
  readonly moved?: boolean;
  readonly midTurn?: boolean;
  readonly turns: number;
  readonly firstMessage?: boolean;
  readonly supervision?: number;
  readonly relayed?: number;
  readonly working?: boolean;
  readonly waiting?: number;
  readonly toldAgain?: boolean;
  readonly boundary?: string;
}

export type RewindPointFailureKey =
  | 'not_stopped'
  | 'changed'
  | 'before_compact'
  | 'retired_segment'
  | 'hub_outdated'
  | 'full_access'
  | 'timeout'
  | 'dialog_open'
  | 'input_draft'
  | 'unsupported'
  | 'nothing'
  | 'failed';

export interface RewindAnyPointOptions {
  readonly stop?: boolean;
  readonly expectedHistory?: string;
  readonly expectedBoundary?: string;
}

export interface RewindPointRequestBody {
  target_item_id: string;
  restore: 'preview' | 'conversation';
  reason?: 'rewind';
  stop?: boolean;
  expected_history?: string;
  expected_boundary?: string;
}

function refusedPoint(
  blockReason: RewindPointBlockReason,
  alternative: RewindPointAlternative | null = null,
): RewindPointEligibility {
  return {
    canRewind: false,
    needsStop: false,
    blockReason,
    alternative,
    restoresText: false,
  };
}

function toPointBlockReason(reason: RewindBlockReason | null): RewindPointBlockReason {
  switch (reason) {
    case 'archived':
    case 'read_only':
    case 'guest':
    case 'unsupported':
    case 'retired_segment':
    case 'before_compact':
    case 'switching':
    case 'offline':
    case 'needs_you':
    case 'working':
    case 'queued':
      return reason;
    case 'non_user_item':
      return 'not_yours';
    default:
      return 'unsupported';
  }
}

/**
 * Evaluates whether an item can be rewound to, matching `RewindPoint.evaluate` in
 * `apple/Shared/RewindPoints.swift` and `spec/fixtures/rewind-edit/rewind_points.json`.
 */
export function evaluateRewindPoint(
  viewerRole: ViewerRole,
  session: RewindEligibilitySession,
  item: RewindEligibilityItem,
  canFork: boolean = false,
): RewindPointEligibility {
  const caps = session.capabilities ?? null;
  const own = evaluateRewindEligibility(viewerRole, session, item);
  const mine = own.blockReason !== 'non_user_item';
  const branch: RewindPointAlternative | null = canFork ? 'branch' : null;
  if (caps === null || caps.rewindAnyPoint !== true) {
    if (own.canRewind) {
      return {
        canRewind: true,
        needsStop: false,
        blockReason: null,
        alternative: null,
        restoresText: !item.imageOnly,
      };
    }
    if (!mine) {
      return refusedPoint('not_yours');
    }
    const reason = toPointBlockReason(own.blockReason);
    return refusedPoint(reason, reason === 'before_compact' ? branch : null);
  }
  if (session.archived) return refusedPoint('archived');
  if (viewerRole !== 'full' || session.readOnly || caps.send === false) return refusedPoint('read_only');
  if (session.guest) return refusedPoint('guest');
  if (session.isSubagent || session.sessionId.includes('@') || caps.rewind !== true) {
    return refusedPoint('unsupported');
  }
  if (item.retiredSegment) return refusedPoint('retired_segment');
  if (item.beforeCompact) return refusedPoint('before_compact', branch);
  if (session.switching) return refusedPoint('switching');
  const running =
    session.state === 'working' ||
    session.state === 'needs_you' ||
    session.pendingInteractions > 0 ||
    session.starting;
  const words = item.text.trim().length > 0;
  return {
    canRewind: true,
    needsStop: running,
    blockReason: null,
    alternative: null,
    restoresText: mine && item.kind === 'text' && words,
  };
}

/**
 * Classifies an error from `POST .../rewind` (preview or any-point execute), matching
 * `Rewind.pointFailure` and `Rewind.failure` in `apple/Persona/Views/Chat/Rewind.swift`.
 */
export function classifyRewindPointFailure(
  status: number,
  code: string,
  fields?: Record<string, Object> | null,
): RewindPointFailureKey {
  if (code === 'rewind_busy') {
    const reason = fields && typeof fields['reason'] === 'string' ? (fields['reason'] as string) : '';
    return reason === 'not_stopped' ? 'not_stopped' : 'changed';
  }
  if (code === 'rewind_mismatch') return 'changed';
  if (code === 'rewind_before_compact' || code === 'before_compact') return 'before_compact';
  if (code === 'rewind_retired_segment' || code === 'retired_segment') return 'retired_segment';
  if (code === 'dialog_open') return 'dialog_open';
  if (code === 'input_draft') return 'input_draft';
  if (code === 'rewind_unsupported' || code === 'node_outdated') return 'unsupported';
  if (code === 'rewind_nothing') return 'nothing';
  if ((status === 404 || status === 405) && code !== 'gone') return 'hub_outdated';
  if (status === 403) return 'full_access';
  if (code.includes('timeout')) return 'timeout';
  return 'failed';
}

/** Maps a canonical rewind-point failure key to a localization string key. */
export function rewindPointFailureToStringKey(key: RewindPointFailureKey): string {
  switch (key) {
    case 'not_stopped': return 'rewind_point_not_stopped';
    case 'changed': return 'session_revision_mismatch';
    case 'before_compact': return 'session_revision_before_compact';
    case 'retired_segment': return 'session_revision_retired_segment';
    case 'hub_outdated': return 'session_revision_hub_outdated';
    case 'full_access': return 'session_revision_full_access';
    case 'timeout': return 'session_revision_timeout';
    case 'dialog_open': return 'session_revision_dialog_open';
    case 'input_draft': return 'session_revision_input_draft';
    case 'unsupported': return 'session_revision_unsupported';
    case 'nothing': return 'session_revision_nothing';
    default: return 'session_revision_failed';
  }
}

/**
 * Builds the `POST .../rewind` preview body. `restore: "preview"` is rejected by older
 * hubs so they never mistake a preview question for an actual rewind.
 */
export function buildRewindPreviewBody(targetItemId: string): RewindPointRequestBody {
  return {
    target_item_id: targetItemId,
    restore: 'preview',
  };
}

/** Builds the `POST .../rewind` execution body for rewinding to any point. */
export function buildRewindAnyPointBody(
  targetItemId: string,
  opts?: RewindAnyPointOptions,
): RewindPointRequestBody {
  const body: RewindPointRequestBody = {
    target_item_id: targetItemId,
    restore: 'conversation',
    reason: 'rewind',
  };
  if (opts?.stop === true) {
    body.stop = true;
  }
  if (opts?.expectedHistory && opts.expectedHistory.length > 0) {
    body.expected_history = opts.expectedHistory;
  }
  if (opts?.expectedBoundary && opts.expectedBoundary.length > 0) {
    body.expected_boundary = opts.expectedBoundary;
  }
  return body;
}

function readOptionalBool(obj: Record<string, Object>, key: string): boolean | undefined {
  const value = obj[key];
  return typeof value === 'boolean' ? value : undefined;
}

function readOptionalCount(obj: Record<string, Object>, key: string): number | undefined {
  const value = obj[key];
  if (typeof value !== 'number' || !Number.isFinite(value) || value < 0) return undefined;
  return Math.floor(value);
}

/** Decodes the Hub response for `POST .../rewind` with `restore: "preview"`. */
export function decodeRewindPreview(raw: Record<string, Object> | Object | null | undefined): RewindPointPreview | undefined {
  if (raw === null || raw === undefined || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  const obj = raw as Record<string, Object>;
  const targetRaw = obj['target_item_id'];
  if (typeof targetRaw !== 'string' || targetRaw.length === 0) return undefined;
  const turns = readOptionalCount(obj, 'turns');
  if (turns === undefined) return undefined;
  const moved = readOptionalBool(obj, 'moved');
  const midTurn = readOptionalBool(obj, 'mid_turn');
  const firstMessage = readOptionalBool(obj, 'first_message');
  const supervision = readOptionalCount(obj, 'supervision');
  const relayed = readOptionalCount(obj, 'relayed');
  const working = readOptionalBool(obj, 'working');
  const waiting = readOptionalCount(obj, 'waiting');
  const toldAgain = readOptionalBool(obj, 'told_again');
  const boundaryRaw = obj['boundary'];
  const boundary = typeof boundaryRaw === 'string' && boundaryRaw.length > 0 ? boundaryRaw : undefined;
  return {
    targetItemId: targetRaw,
    moved,
    midTurn,
    turns,
    firstMessage,
    supervision,
    relayed,
    working,
    waiting,
    toldAgain,
    boundary,
  };
}

export type RewindTurnSource =
  | 'you'
  | 'supervision'
  | 'conversation'
  | 'scheduled'
  | 'background'
  | 'other';

export interface RewindTurn {
  readonly id: string;
  readonly item: TranscriptItem;
  readonly source: RewindTurnSource;
  readonly preview: string;
  readonly entry: readonly TranscriptItem[];
  readonly replyBefore: string | undefined;
}

export interface RewindPointChatSnapshot {
  readonly history: string;
  readonly running: boolean;
  readonly queuedCount: number;
  readonly items: readonly TranscriptItem[];
  readonly listSignature?: string;
}

export interface RewindPointFactSpec {
  readonly key: string;
  readonly count?: number;
  readonly name?: string;
  readonly appendKey?: string;
  readonly parts?: readonly RewindPointFactPart[];
}

export interface RewindPointFactPart {
  readonly key: string;
  readonly count?: number;
}

const REWIND_CONTEXT_BLOCK = new RegExp(
  '^\\s*<(persona-context|' + legacyContextTag + ')\\b([^>]*)>([\\s\\S]*?)<\\/\\1>\\s*',
);

function itemRecord(item: TranscriptItem): Record<string, Object> {
  return item as Object as Record<string, Object>;
}

function itemToolUseId(item: TranscriptItem): string {
  const snake = item.tool_use_id;
  if (typeof snake === 'string' && snake.length > 0) return snake;
  const camel = item.toolUseId;
  if (typeof camel === 'string' && camel.length > 0) return camel;
  return '';
}

/** Strips leading `<persona-context>` / legacy context envelopes to expose human message words. */
export function stripRewindContextTags(raw: string): string {
  let body = raw;
  for (let count = 0; count < 32; count++) {
    const match = REWIND_CONTEXT_BLOCK.exec(body);
    if (!match) break;
    body = body.slice(match[0].length);
  }
  return body.replace(/<\/?persona-untrusted-inbox-event\s*>/gi, '').trim();
}

function readMessageSourceKind(item: TranscriptItem): string {
  const rec = itemRecord(item);
  const flat = rec['source_kind'];
  if (typeof flat === 'string' && flat.length > 0) return flat;
  const explicit = rec['source'];
  if (explicit && typeof explicit === 'object' && !Array.isArray(explicit)) {
    const kind = (explicit as Record<string, Object>)['kind'];
    if (typeof kind === 'string' && kind.length > 0) return kind;
  }
  if (typeof item.text === 'string' && item.text.length > 0) {
    let rest = item.text;
    for (let count = 0; count < 32; count++) {
      const match = REWIND_CONTEXT_BLOCK.exec(rest);
      if (!match) break;
      if (/\bkind="message-source"/.test(match[2])) {
        try {
          const parsed = JSON.parse(match[3]) as Object;
          if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
            const pRec = parsed as Record<string, Object>;
            if (pRec['author'] === 'user') return '';
            const kind = pRec['kind'];
            if (typeof kind === 'string' && kind.trim().length > 0) return kind.trim();
          }
        } catch (_) {
          return '';
        }
        break;
      }
      rest = rest.slice(match[0].length);
    }
  }
  return '';
}

function readMessageSourceTitle(item: TranscriptItem): string {
  const rec = itemRecord(item);
  const explicit = rec['source'];
  if (explicit && typeof explicit === 'object' && !Array.isArray(explicit)) {
    const title = (explicit as Record<string, Object>)['title'];
    if (typeof title === 'string' && title.trim().length > 0) return title.trim();
  }
  return '';
}

function readInjectedField(item: TranscriptItem, field: 'title' | 'line'): string {
  const injected = itemRecord(item)['injected'];
  if (injected && typeof injected === 'object' && !Array.isArray(injected)) {
    const value = (injected as Record<string, Object>)[field];
    if (typeof value === 'string' && value.trim().length > 0) return value.trim();
  }
  return '';
}

function hasInjected(item: TranscriptItem): boolean {
  const injected = itemRecord(item)['injected'];
  return injected === true || (injected !== undefined && injected !== null && typeof injected === 'object');
}

/** Returns the transcript entry line prefix before `#`. */
export function rewindTurnLine(id: string): string {
  const hash = id.indexOf('#');
  return hash >= 0 ? id.slice(0, hash) : id;
}

/**
 * Returns the canonical item ID for a multi-part turn entry, matching server
 * `primaryPromptItemID`: prefers the first user text item with visible non-context
 * words, falling back to the first item in the entry.
 */
export function primaryRewindTurnItemId(entry: readonly TranscriptItem[]): string {
  for (let i = 0; i < entry.length; i++) {
    const item = entry[i];
    if (
      item.role === 'user' &&
      item.kind === 'text' &&
      typeof item.text === 'string' &&
      stripRewindContextTags(item.text).trim().length > 0
    ) {
      return item.id;
    }
  }
  return entry.length > 0 ? entry[0].id : '';
}

/**
 * Normalizes a multi-part user item ID (e.g. image-first `m#0` + text `m#1`) to the
 * canonical visible user text item ID on the same transcript line.
 */
export function canonicalRewindPointTarget(itemId: string, items: readonly TranscriptItem[]): string {
  if (!itemId.includes('#')) return itemId;
  const line = rewindTurnLine(itemId);
  const sameLine: TranscriptItem[] = [];
  for (let i = 0; i < items.length; i++) {
    if (rewindTurnLine(items[i].id) === line) sameLine.push(items[i]);
  }
  if (sameLine.length <= 1) return itemId;
  const hasUser = sameLine.some((item: TranscriptItem): boolean => item.role === 'user');
  if (!hasUser) return itemId;
  return primaryRewindTurnItemId(sameLine) || itemId;
}

/** Collapses whitespace into a single preview line capped at 200 characters. */
export function rewindTurnOneLine(text: string): string {
  return text.split(/\s+/).filter((part: string): boolean => part.length > 0).join(' ').slice(0, 200);
}

/** Whether an item begins a user/automatic turn eligible as a list entry in the rewind picker. */
export function rewindTurnStarts(item: TranscriptItem): boolean {
  const rec = itemRecord(item);
  const input =
    item.role === 'user' &&
    (item.kind === 'text' || (item.kind === 'image' && itemToolUseId(item).length === 0));
  return (input || item.wake === true) && rec['queued'] !== true && rec['withdrawn'] !== true;
}

/** Classifies who initiated a turn item, matching `RewindTurn.source(of:)` in Apple. */
export function rewindTurnSource(item: TranscriptItem): RewindTurnSource {
  if (item.wake === true) return 'background';
  const from = itemRecord(item)['from'];
  if (typeof from === 'string' && from.length > 0) return 'conversation';
  const kind = readMessageSourceKind(item);
  if (kind === 'supervision') return 'supervision';
  if (kind === 'conversation' || kind === 'side_conversation') return 'conversation';
  if (kind === 'patrol' || kind === 'followup' || kind === 'scheduled_task') return 'scheduled';
  if (kind.length > 0) return 'other';
  return hasInjected(item) ? 'other' : 'you';
}

function rewindTurnPreviewText(
  item: TranscriptItem,
  source: RewindTurnSource,
  words: (text: string) => string,
): string {
  const raw = typeof item.text === 'string' ? item.text : '';
  const cleaned = item.kind === 'text' ? words(raw) : '';
  if (source === 'you') return rewindTurnOneLine(cleaned);
  const body = item.role === 'user' && item.kind === 'text' ? words(stripRewindContextTags(raw)) : '';
  const candidates: string[] = source === 'conversation'
    ? [body, cleaned, raw]
    : [readInjectedField(item, 'title'), readInjectedField(item, 'line'), readMessageSourceTitle(item), body, cleaned, raw];
  for (let i = 0; i < candidates.length; i++) {
    if (candidates[i].trim().length > 0) return rewindTurnOneLine(candidates[i]);
  }
  return '';
}

/**
 * Lists turns from transcript items oldest-first, merging multi-part items on the same line
 * and recording the last assistant reply before each turn for branch fallbacks.
 */
export function listRewindTurns(
  items: readonly TranscriptItem[],
  words: (text: string) => string = stripRewindContextTags,
): RewindTurn[] {
  const out: {
    id: string;
    item: TranscriptItem;
    source: RewindTurnSource;
    preview: string;
    entry: TranscriptItem[];
    replyBefore: string | undefined;
  }[] = [];
  const byLine = new Map<string, number>();
  let reply: string | undefined = undefined;
  for (let i = 0; i < items.length; i++) {
    const item = items[i];
    if (item.role === 'assistant' && item.kind === 'text' && item.id.includes('#') && !item.id.startsWith('line')) {
      reply = item.id;
    }
    if (!rewindTurnStarts(item)) continue;
    const source = rewindTurnSource(item);
    const preview = rewindTurnPreviewText(item, source, words);
    const line = rewindTurnLine(item.id);
    const seen = byLine.get(line);
    if (seen !== undefined) {
      out[seen].entry.push(item);
      if (!out[seen].preview && preview) out[seen].preview = preview;
      if (out[seen].source === 'you' && source !== 'you') out[seen].source = source;
      continue;
    }
    byLine.set(line, out.length);
    out.push({
      id: item.id,
      item,
      source,
      preview,
      entry: [item],
      replyBefore: reply,
    });
  }
  return out;
}

/** Finds the turn that an item belongs to (same line id, else last turn at or before `seq`). */
export function containingRewindTurn(
  id: string,
  seq: number | undefined,
  turns: readonly RewindTurn[],
): RewindTurn | undefined {
  const targetLine = rewindTurnLine(id);
  for (let i = 0; i < turns.length; i++) {
    if (rewindTurnLine(turns[i].id) === targetLine) return turns[i];
  }
  if (seq === undefined || !Number.isFinite(seq)) return undefined;
  let match: RewindTurn | undefined = undefined;
  for (let i = 0; i < turns.length; i++) {
    if (turns[i].item.seq <= seq) match = turns[i];
  }
  return match;
}

function isRewindTurnInterrupt(item: TranscriptItem): boolean {
  const rec = itemRecord(item);
  if (item.kind !== 'notice' || rec['task']) return false;
  const text = typeof item.text === 'string' ? item.text : '';
  return /\binterrupted\b|中断/i.test(text);
}

/** Detects whether an error string looks like a Hub/provider API error text. */
export function isRewindApiErrorText(text: string): boolean {
  return /^API Error:\s*(?:Request rejected\s*\(\d{3}\)|[45]\d\d\b)/i.test(text.trim());
}

/**
 * Returns the first item of the last turn when that turn was refused, failed, or interrupted,
 * powering "Rewind to before this turn" under stuck turns.
 */
export function stuckRewindTurn(
  items: readonly TranscriptItem[],
  failed: boolean,
  isError: (text: string) => boolean = isRewindApiErrorText,
): TranscriptItem | undefined {
  let stuck = failed;
  let decided = failed;
  for (let i = items.length - 1; i >= 0; i--) {
    const item = items[i];
    if (rewindTurnStarts(item)) {
      if (!stuck) return undefined;
      const line = rewindTurnLine(item.id);
      let firstStart = item;
      for (let j = i - 1; j >= 0; j--) {
        if (rewindTurnLine(items[j].id) !== line) break;
        if (rewindTurnStarts(items[j])) firstStart = items[j];
      }
      return firstStart;
    }
    if (decided) continue;
    const rec = itemRecord(item);
    const refusal = rec['model_refusal'];
    if (refusal && typeof refusal === 'object' && !Array.isArray(refusal)) {
      const fallback = (refusal as Record<string, Object>)['fallback_model'];
      stuck = !(typeof fallback === 'string' && fallback.length > 0);
      decided = true;
    } else if (item.kind === 'provider_error') {
      stuck = true;
      decided = true;
    } else if (isRewindTurnInterrupt(item)) {
      stuck = true;
      decided = true;
    } else if (item.role === 'assistant' && item.kind === 'text') {
      stuck = isError(typeof item.text === 'string' ? item.text : '');
      decided = true;
    }
  }
  return undefined;
}

/** Computes the conversation freshness mark checked before confirming a rewind. */
export function buildRewindPointMark(
  history: string,
  running: boolean,
  queuedCount: number,
  items: readonly TranscriptItem[],
): string {
  let endId = '';
  if (running) {
    for (let i = items.length - 1; i >= 0; i--) {
      if (rewindTurnStarts(items[i])) {
        endId = items[i].id;
        break;
      }
    }
  } else if (items.length > 0) {
    endId = items[items.length - 1].id;
  }
  return [history, running ? 'running' : '', String(Math.max(0, Math.floor(queuedCount))), endId].join('|');
}

/** Maps a turn source to its localization key. */
export function rewindTurnSourceStringKey(source: RewindTurnSource): string {
  switch (source) {
    case 'you': return 'rewind_point_source_you';
    case 'supervision': return 'rewind_point_source_supervision';
    case 'conversation': return 'rewind_point_source_conversation';
    case 'scheduled': return 'rewind_point_source_scheduled';
    case 'background': return 'rewind_point_source_background';
    default: return 'rewind_point_source_other';
  }
}

/** Maps a block reason for a rewind-picker row to its localization key. */
export function rewindPointBlockStringKey(reason: RewindPointBlockReason, hasBranch: boolean): string {
  switch (reason) {
    case 'before_compact':
      return hasBranch ? 'rewind_point_blocked_before_compact' : 'rewind_point_blocked_before_compact_no_branch';
    case 'retired_segment': return 'rewind_point_blocked_retired_segment';
    case 'not_yours': return 'rewind_point_blocked_not_yours';
    case 'switching': return 'rewind_point_blocked_switching';
    case 'offline': return 'rewind_point_blocked_offline';
    case 'needs_you': return 'rewind_point_blocked_needs_you';
    case 'working': return 'rewind_point_blocked_working';
    case 'queued': return 'rewind_point_blocked_queued';
    default: return 'rewind_point_blocked_unsupported';
  }
}

/** Builds structured fact descriptors for the rewind confirmation summary. */
export function buildRewindPointFactSpecs(preview: RewindPointPreview, name: string): RewindPointFactSpec[] {
  const out: RewindPointFactSpec[] = [];
  let removeKey: string;
  if (preview.midTurn === true) {
    removeKey = preview.turns === 0
      ? 'rewind_point_removes_mid_0'
      : preview.turns === 1
        ? 'rewind_point_removes_mid_1'
        : 'rewind_point_removes_mid_many';
  } else {
    removeKey = preview.turns === 1 ? 'rewind_point_removes_1' : 'rewind_point_removes_many';
  }
  out.push({
    key: removeKey,
    count: preview.turns,
    appendKey: preview.firstMessage === true ? 'rewind_point_first_message' : undefined,
  });

  const delivered: RewindPointFactPart[] = [];
  if (preview.supervision !== undefined && preview.supervision > 0) {
    delivered.push({
      key: preview.supervision === 1 ? 'rewind_point_includes_supervision_1' : 'rewind_point_includes_supervision_many',
      count: preview.supervision,
    });
  }
  if (preview.relayed !== undefined && preview.relayed > 0) {
    delivered.push({
      key: preview.relayed === 1 ? 'rewind_point_includes_relayed_1' : 'rewind_point_includes_relayed_many',
      count: preview.relayed,
    });
  }
  if (delivered.length > 0) {
    delivered.push({
      key: preview.toldAgain === true ? 'rewind_point_told_again' : 'rewind_point_not_sent_again',
    });
    out.push({ key: '', parts: delivered });
  }

  out.push({ key: 'rewind_point_not_undone' });

  if (preview.working === true) {
    out.push({ key: 'rewind_point_working_stops', name });
  }

  if (preview.waiting !== undefined && preview.waiting > 0) {
    out.push({
      key: preview.waiting === 1 ? 'rewind_point_waiting_1' : 'rewind_point_waiting_many',
      count: preview.waiting,
    });
  }

  return out;
}
