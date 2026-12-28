import { messageCustody } from './TransportPolicy.ts';
import type { MessageReceiptTarget } from './TransportPolicy.ts';
import { utf8Bytes } from './TranscriptCache.ts';

export interface XiaoYiTranscriptEntry {
  seq: number;
  kind: string;
  role: string;
  text: string;
  id?: string;
  clientMsgId?: string;
  withdrawn?: boolean;
  truncated?: boolean;
}

/** Transport success can also acknowledge custody. Only the manager owns retries. */
export type XiaoYiDelivery = 'submitted' | 'waiting' | 'failed' | 'pending' | 'unknown';

export function xiaoYiDelivery(reply: Record<string, Object>, operation: string,
  target: MessageReceiptTarget = 'agent'): XiaoYiDelivery {
  const state = reply['state'], delivered = reply['delivered'];
  if (state === 'unknown' || delivered === 'unknown' || reply['error'] !== undefined) return 'unknown';
  if (state === 'pending' || delivered === 'pending') return 'pending';
  if (delivered === 'later') {
    if (messageCustody(reply, operation, target) !== 'held') return 'unknown';
    const held = reply['undelivered'] as Record<string, Object>;
    return held['state'] === 'waiting' ? 'waiting' : 'failed';
  }
  if (reply['ok'] === false || state === 'failed' || delivered === 'none') return 'failed';
  // Older 200 responses have no delivery field. A new, unrecognized outcome is never success.
  if (delivered !== undefined && delivered !== 'yes') return 'unknown';
  if (state !== undefined && state !== 'done' && state !== 'delivered') return 'unknown';
  return 'submitted';
}

export function xiaoYiIntentStatus(delivery: XiaoYiDelivery): string {
  if (delivery === 'waiting') return 'queued';
  if (delivery === 'failed') return 'needs_screen';
  return delivery === 'submitted' ? 'ok' : delivery;
}

const MAX_ANSWER_BYTES: number = 128 * 1024;
const MAX_ANSWER_SEGMENTS: number = 512;

interface StoredReplyBlock {
  id: string;
  text: string;
}

interface SeqGroupSummary {
  seq: number;
  group: XiaoYiTranscriptEntry[];
  hasUser: boolean;
  hasOwnUser: boolean;
  hasOwnWithdrawn: boolean;
  hasAnyWithdrawnUser: boolean;
  hasNonWithdrawnUser: boolean;
  hasNonWithdrawnNonOwnUser: boolean;
  hasLegacyPromptMatch: boolean;
}

interface ReconcileStage {
  cursor: number;
  history: string;
  legacy: boolean;
  hasSpanCoverage: boolean;
  echoSeq: number;
  matchedLegacy: boolean;
  sawEcho: boolean;
  maxSeq: number;
  closed: boolean;
  closeSeq: number;
  otherUserSeqs: Set<number>;
  replyBySeq: Map<number, StoredReplyBlock[]>;
}

/**
 * One submitted question owns the interval from its exact echo to the next owner input.
 * The cursor covers lines, including lines with no visible item. Same-sequence updates
 * inside the owned interval reconcile in place: in-span updates replace the full sequence
 * line while out-of-span ID-addressed renewals preserve unchanged sibling blocks. Multi-page
 * reconciliations stage separately and commit atomically only once complete coverage of
 * [echoSeq, cursor] is verified. Never combine history generations, skip a missing page,
 * regress the high-water cursor, or emit an earlier answer while waiting for the echo.
 */
export class XiaoYiReplyWindow {
  cursor: number;
  closed: boolean = false;
  private readonly operation: string;
  private readonly prompt: string;
  private readonly baseline: number;
  private history: string;
  private matched: boolean = false;
  private matchedLegacy: boolean = false;
  private echoSeq: number = -1;
  private closeSeq: number = -1;
  private legacy: boolean;
  private hasSpanCoverage: boolean;
  private otherUserSeqs: Set<number> = new Set<number>();
  private replyBySeq: Map<number, StoredReplyBlock[]> = new Map<number, StoredReplyBlock[]>();
  private cachedAnswer: string = '';
  private reconcileStage: ReconcileStage | null = null;

  constructor(operation: string, prompt: string, baseline: number, history: string, legacy: boolean,
    hasSpanCoverage: boolean = !legacy) {
    this.operation = operation;
    this.prompt = prompt.trim();
    this.baseline = baseline;
    this.cursor = baseline;
    this.history = history;
    this.legacy = legacy;
    this.hasSpanCoverage = hasSpanCoverage;
  }

  /** Start a staged authoritative tail re-read from immediately before our matched owner echo. */
  beginReconcile(): boolean {
    if (!this.matched || this.echoSeq <= 0) return false;
    // Provisional legacy matches re-read from baseline so any earlier authoritative exact-opId
    // echo in (baseline, echoSeq) is discovered during settlement reconciliation.
    const startCursor = this.matchedLegacy ? this.baseline : Math.max(this.baseline, this.echoSeq - 1);
    this.reconcileStage = {
      cursor: startCursor,
      history: this.history,
      legacy: this.legacy,
      hasSpanCoverage: this.hasSpanCoverage,
      echoSeq: this.echoSeq,
      matchedLegacy: this.matchedLegacy,
      sawEcho: false,
      maxSeq: 0,
      closed: this.closed,
      closeSeq: this.closeSeq,
      otherUserSeqs: new Set<number>(this.otherUserSeqs),
      replyBySeq: new Map<number, StoredReplyBlock[]>()
    };
    return true;
  }

  /** Abort an unfinished reconciliation pass, discarding staged state without mutating committed state. */
  cancelReconcile(): void {
    this.reconcileStage = null;
  }

  isReconciling(): boolean {
    return this.reconcileStage !== null;
  }

  /** Sequence cursor to request as `after_seq` on the next poll or reconciliation page. */
  pollCursor(): number {
    return this.reconcileStage !== null ? this.reconcileStage.cursor : this.cursor;
  }

  /** Sequence number of the matched owner echo, or -1 before matching. */
  matchedSeq(): number {
    return this.echoSeq;
  }

  /** True when at least one sequence line has been covered after the matched owner echo. */
  hasTailAfterEcho(): boolean {
    return this.matched && this.echoSeq > 0 && this.cursor > this.echoSeq;
  }

  private findCloseSeq(otherUserSeqs: Set<number>, echoSeq: number): number {
    if (echoSeq <= 0) return -1;
    let closeSeq = -1;
    otherUserSeqs.forEach((seq: number): void => {
      if (seq > echoSeq && (closeSeq < 0 || seq < closeSeq)) {
        closeSeq = seq;
      }
    });
    return closeSeq;
  }

  private pruneRepliesOutsideTurn(replyMap: Map<number, StoredReplyBlock[]>, echoSeq: number, closeSeq: number): void {
    for (const existingSeq of Array.from(replyMap.keys())) {
      if (existingSeq <= echoSeq || (closeSeq > 0 && existingSeq >= closeSeq)) {
        replyMap.delete(existingSeq);
      }
    }
  }

  private cloneReplyMap(source: Map<number, StoredReplyBlock[]>): Map<number, StoredReplyBlock[]> {
    const cloned = new Map<number, StoredReplyBlock[]>();
    source.forEach((blocks: StoredReplyBlock[], key: number): void => {
      const copy: StoredReplyBlock[] = [];
      for (let idx = 0; idx < blocks.length; idx++) {
        copy.push({ id: blocks[idx].id, text: blocks[idx].text });
      }
      cloned.set(key, copy);
    });
    return cloned;
  }

  private resolveSeqGroup(items: readonly XiaoYiTranscriptEntry[], start: number, end: number): XiaoYiTranscriptEntry[] {
    const resolved: XiaoYiTranscriptEntry[] = [];
    const byId = new Map<string, number>();
    for (let k = start; k < end; k++) {
      const entry = items[k];
      const id = entry.id ? entry.id : '';
      if (id) {
        const existingIndex = byId.get(id);
        if (existingIndex !== undefined) {
          resolved[existingIndex] = entry;
        } else {
          byId.set(id, resolved.length);
          resolved.push(entry);
        }
      } else {
        resolved.push(entry);
      }
    }
    return resolved;
  }

  private mergeAssistantGroup(
    targetMap: Map<number, StoredReplyBlock[]>,
    seq: number,
    group: readonly XiaoYiTranscriptEntry[],
    inSpan: boolean,
    enforceBlockCap: boolean
  ): boolean {
    let allHaveIds = group.length > 0;
    for (let k = 0; k < group.length; k++) {
      if (!group[k].id) {
        allHaveIds = false;
        break;
      }
    }
    const existing = targetMap.get(seq);

    if (!inSpan && allHaveIds) {
      // Out-of-span ID-addressed renewal (docs/protocol/protocol.md, sessioncache.mergeItems):
      // update or withdraw only the named block IDs while preserving all unchanged siblings
      // (including any ID-less siblings) and their canonical slot order.
      const merged: StoredReplyBlock[] = [];
      if (existing !== undefined) {
        for (let k = 0; k < existing.length; k++) {
          merged.push({ id: existing[k].id, text: existing[k].text });
        }
      }
      for (let k = 0; k < group.length; k++) {
        const item = group[k];
        const blockId = item.id ? item.id : '';
        let slot = -1;
        for (let m = 0; m < merged.length; m++) {
          if (merged[m].id === blockId) {
            slot = m;
            break;
          }
        }
        let nextText = '';
        if (item.role === 'assistant' && item.kind === 'text' && !item.withdrawn) {
          if (item.truncated) return false;
          const clean = (item.text || '').trim();
          if (enforceBlockCap && clean.length > MAX_ANSWER_BYTES) return false;
          nextText = clean;
        }
        if (slot >= 0) {
          merged[slot] = { id: blockId, text: nextText };
        } else {
          merged.push({ id: blockId, text: nextText });
        }
      }
      if (merged.length > 0) {
        targetMap.set(seq, merged);
      } else {
        targetMap.delete(seq);
      }
      return true;
    }

    // In-span authoritative sequence line (or ID-less entries): replace the full sequence group,
    // retaining empty slot placeholders for ID-bearing non-text/withdrawn blocks so later
    // out-of-span renewals of those IDs keep their canonical block order.
    const nextBlocks: StoredReplyBlock[] = [];
    for (let k = 0; k < group.length; k++) {
      const item = group[k];
      const blockId = item.id ? item.id : '';
      if (item.role !== 'assistant' || item.kind !== 'text' || item.withdrawn) {
        if (blockId) nextBlocks.push({ id: blockId, text: '' });
        continue;
      }
      if (item.truncated) return false;
      const clean = (item.text || '').trim();
      if (enforceBlockCap && clean.length > MAX_ANSWER_BYTES) return false;
      if (clean || blockId) {
        nextBlocks.push({ id: blockId, text: clean });
      }
    }
    if (nextBlocks.length > 0) {
      targetMap.set(seq, nextBlocks);
    } else {
      targetMap.delete(seq);
    }
    return true;
  }

  private buildBoundedAnswer(replyMap: Map<number, StoredReplyBlock[]>): string | null {
    const orderedSeqs = Array.from(replyMap.keys()).sort((a: number, b: number): number => a - b);
    const flatSegments: string[] = [];
    let totalBytes = 0;
    for (let s = 0; s < orderedSeqs.length; s++) {
      const blocks = replyMap.get(orderedSeqs[s]);
      if (!blocks) continue;
      for (let p = 0; p < blocks.length; p++) {
        const part = blocks[p].text;
        if (!part) continue;
        if (flatSegments.length >= MAX_ANSWER_SEGMENTS || part.length > MAX_ANSWER_BYTES) return null;
        totalBytes += utf8Bytes(part) + (flatSegments.length > 0 ? 2 : 0);
        if (totalBytes > MAX_ANSWER_BYTES) return null;
        flatSegments.push(part);
      }
    }
    return flatSegments.join('\n\n');
  }

  advance(items: readonly XiaoYiTranscriptEntry[], from: number, to: number, history: string, more: boolean): boolean {
    if (!Number.isSafeInteger(from) || !Number.isSafeInteger(to) || from < -1 || to < -1) return false;
    if (from >= 0 && to >= 0 && to < from) return false;

    const stage = this.reconcileStage;
    const isReconcile = stage !== null;
    const baseHistory = stage !== null ? stage.history : this.history;
    if (history && baseHistory && history !== baseHistory) return false;

    const expectedCursor = stage !== null ? stage.cursor : this.cursor;
    if (from > expectedCursor) return false;

    const nextHistory = history ? history : baseHistory;
    const baseLegacy = stage !== null ? stage.legacy : this.legacy;
    // Older hubs can paginate with `more_after: true` while omitting `history`, `from_seq`, and `to_seq`
    // (spec/fixtures/continuity/README.md). Keep prompt-matching legacy and span-coverage support
    // separate so `more_after` alone never drops legacy interoperability or fabricates `to_seq` support.
    const nextLegacy = (to >= 0 || from >= 0 || history !== '') ? false : baseLegacy;
    const baseSpanCoverage = stage !== null ? stage.hasSpanCoverage : this.hasSpanCoverage;
    const nextSpanCoverage = baseSpanCoverage || to >= 0;

    const reconcileHighWater = stage !== null ? Math.max(this.cursor, stage.cursor) : this.cursor;
    if (!isReconcile) {
      if (to >= 0 && to < this.cursor) return false;
    } else {
      // Span-capable hubs must carry explicit to_seq coverage and reach at least both the
      // previously committed cursor and the staged high-water cursor on completion.
      if (nextSpanCoverage && to < 0) return false;
      if (!more && nextSpanCoverage && to < reconcileHighWater) return false;
    }

    let prevSeq = 0;
    let pageMaxSeq = 0;
    for (let i = 0; i < items.length; i++) {
      const seq = items[i].seq;
      if (!Number.isSafeInteger(seq) || seq <= 0 || (to >= 0 && seq > to)) return false;
      if (seq < prevSeq) return false;
      prevSeq = seq;
      if (seq > pageMaxSeq) pageMaxSeq = seq;
    }

    const nextCursorTarget = to < 0 ? Math.max(expectedCursor, pageMaxSeq) : to;
    if (more && nextCursorTarget <= expectedCursor) return false;

    let nextMatched = this.matched;
    let nextMatchedLegacy = stage !== null ? stage.matchedLegacy : this.matchedLegacy;
    let nextEchoSeq = stage !== null ? stage.echoSeq : this.echoSeq;
    let nextClosed = stage !== null ? stage.closed : this.closed;
    let nextCloseSeq = stage !== null ? stage.closeSeq : this.closeSeq;
    let nextSawEcho = stage !== null ? stage.sawEcho : false;
    const nextOtherUserSeqs = new Set<number>(stage !== null ? stage.otherUserSeqs : this.otherUserSeqs);
    const nextReplyBySeq = this.cloneReplyMap(stage !== null ? stage.replyBySeq : this.replyBySeq);
    const seenSeqs = new Set<number>();

    const summaries: SeqGroupSummary[] = [];
    let firstPageOwnSeq = -1;
    let i = 0;
    while (i < items.length) {
      const seq = items[i].seq;
      let j = i + 1;
      while (j < items.length && items[j].seq === seq) j++;
      seenSeqs.add(seq);

      if (seq > this.baseline) {
        const group = this.resolveSeqGroup(items, i, j);

        let hasUser = false;
        let hasOwnUser = false;
        let hasOwnWithdrawn = false;
        let hasAnyWithdrawnUser = false;
        let hasNonWithdrawnUser = false;
        let hasNonWithdrawnNonOwnUser = false;
        let hasLegacyPromptMatch = false;

        for (let k = 0; k < group.length; k++) {
          const item = group[k];
          if (item.role !== 'user') continue;
          hasUser = true;
          const own = this.operation !== '' && item.clientMsgId === this.operation;
          if (own) hasOwnUser = true;
          if (item.withdrawn) {
            hasAnyWithdrawnUser = true;
            if (own) hasOwnWithdrawn = true;
            continue;
          }
          hasNonWithdrawnUser = true;
          if (!own) hasNonWithdrawnNonOwnUser = true;
          if (!item.clientMsgId && (item.text || '').trim() === this.prompt) {
            hasLegacyPromptMatch = true;
          }
        }

        if (hasOwnWithdrawn) return false;
        if (hasOwnUser && hasNonWithdrawnUser && firstPageOwnSeq < 0) {
          firstPageOwnSeq = seq;
        }
        summaries.push({
          seq: seq,
          group: group,
          hasUser: hasUser,
          hasOwnUser: hasOwnUser,
          hasOwnWithdrawn: hasOwnWithdrawn,
          hasAnyWithdrawnUser: hasAnyWithdrawnUser,
          hasNonWithdrawnUser: hasNonWithdrawnUser,
          hasNonWithdrawnNonOwnUser: hasNonWithdrawnNonOwnUser,
          hasLegacyPromptMatch: hasLegacyPromptMatch
        });
      }

      i = j;
    }

    // Track observed non-withdrawn non-own user boundaries across pages so moving echoSeq
    // upward or downward always recomputes closeSeq accurately without losing later boundaries.
    // Never delete a previously observed closing user boundary merely because a reconcile span
    // silently omits it; only clear it on own-echo promotion or explicit withdrawn: true.
    for (let s = 0; s < summaries.length; s++) {
      const summary = summaries[s];
      if (summary.hasNonWithdrawnNonOwnUser) {
        nextOtherUserSeqs.add(summary.seq);
      } else if (summary.hasOwnUser || (isReconcile && summary.hasUser && summary.hasAnyWithdrawnUser)) {
        nextOtherUserSeqs.delete(summary.seq);
      }
    }

    // If an authoritative exact clientMsgId echo appears anywhere on this page while unmatched
    // or provisionally matched by legacy prompt text, switch ownership before checking any
    // provisional lines so a corrected foreign ID or truncated provisional reply cannot abort
    // the page and downward seq < echoSeq corrections supersede cleanly.
    if (firstPageOwnSeq > 0 && (!nextMatched || nextMatchedLegacy)) {
      nextMatched = true;
      nextMatchedLegacy = false;
      nextEchoSeq = firstPageOwnSeq;
      nextSawEcho = true;
      nextCloseSeq = this.findCloseSeq(nextOtherUserSeqs, nextEchoSeq);
      nextClosed = nextCloseSeq > 0;
      this.pruneRepliesOutsideTurn(nextReplyBySeq, nextEchoSeq, nextCloseSeq);
    } else if (nextMatched) {
      nextCloseSeq = this.findCloseSeq(nextOtherUserSeqs, nextEchoSeq);
      nextClosed = nextCloseSeq > 0;
      this.pruneRepliesOutsideTurn(nextReplyBySeq, nextEchoSeq, nextCloseSeq);
    }

    for (let s = 0; s < summaries.length; s++) {
      const summary = summaries[s];
      const seq = summary.seq;
      const inSpan = from >= 0 ? (seq > from && (to < 0 || seq <= to)) : (seq > expectedCursor);

      if (!nextMatched) {
        if (summary.hasUser && summary.hasNonWithdrawnUser && nextLegacy && summary.hasLegacyPromptMatch) {
          nextMatched = true;
          nextMatchedLegacy = true;
          nextEchoSeq = seq;
          nextReplyBySeq.clear();
          nextCloseSeq = this.findCloseSeq(nextOtherUserSeqs, nextEchoSeq);
          nextClosed = nextCloseSeq > 0;
        }
      } else if (seq < nextEchoSeq) {
        // Pre-echo lines belong to an earlier turn and must never leak into this reply.
      } else if (seq === nextEchoSeq) {
        if (!summary.hasUser || summary.hasAnyWithdrawnUser || !summary.hasNonWithdrawnUser) return false;
        const stillOwn = summary.hasOwnUser || (nextMatchedLegacy && summary.hasLegacyPromptMatch);
        if (!stillOwn) return false;
        if (summary.hasOwnUser) nextMatchedLegacy = false;
        nextSawEcho = true;
      } else if (summary.hasUser) {
        nextReplyBySeq.delete(seq);
      } else if (!nextClosed || seq < nextCloseSeq) {
        if (!this.mergeAssistantGroup(nextReplyBySeq, seq, summary.group, inSpan, !isReconcile || !more)) return false;
      }
    }

    // When the server attests an authoritative (from, to] span, prune superseded seqs that
    // disappeared inside it (e.g. folded or retracted lines) and fail closed if our echo vanished.
    if (from >= 0 && to >= 0) {
      if (nextMatched && nextEchoSeq > from && nextEchoSeq <= to && !seenSeqs.has(nextEchoSeq)) {
        return false;
      }
      for (const existingSeq of Array.from(nextReplyBySeq.keys())) {
        if (existingSeq > from && existingSeq <= to && !seenSeqs.has(existingSeq)) {
          nextReplyBySeq.delete(existingSeq);
        }
      }
    }

    if (isReconcile) {
      const nextMaxSeq = Math.max(stage !== null ? stage.maxSeq : 0, pageMaxSeq);
      if (more) {
        // Keep intermediate multi-page reconcile state isolated from committed state until completion.
        this.reconcileStage = {
          cursor: nextCursorTarget,
          history: nextHistory,
          legacy: nextLegacy,
          hasSpanCoverage: nextSpanCoverage,
          echoSeq: nextEchoSeq,
          matchedLegacy: nextMatchedLegacy,
          sawEcho: nextSawEcho,
          maxSeq: nextMaxSeq,
          closed: nextClosed,
          closeSeq: nextCloseSeq,
          otherUserSeqs: nextOtherUserSeqs,
          replyBySeq: nextReplyBySeq
        };
        return true;
      }
      // Final reconciliation completeness check: every hub must positively attest our echo, and
      // to-less hubs without span coverage must cover at least up to the committed and staged high-water mark.
      if (!nextSawEcho) return false;
      const toLessHighWater = Math.max(reconcileHighWater, stage !== null ? stage.maxSeq : 0);
      if (!nextSpanCoverage && nextMaxSeq < toLessHighWater) return false;
      const finalAnswer = this.buildBoundedAnswer(nextReplyBySeq);
      if (finalAnswer === null) return false;

      this.history = nextHistory;
      this.legacy = nextLegacy;
      this.hasSpanCoverage = nextSpanCoverage;
      this.matchedLegacy = nextMatchedLegacy;
      this.echoSeq = nextEchoSeq;
      this.closed = nextClosed;
      this.closeSeq = nextCloseSeq;
      this.otherUserSeqs = nextOtherUserSeqs;
      this.replyBySeq = nextReplyBySeq;
      this.cachedAnswer = finalAnswer;
      this.cursor = Math.max(reconcileHighWater, nextCursorTarget);
      this.reconcileStage = null;
      return true;
    }

    const nextAnswer = this.buildBoundedAnswer(nextReplyBySeq);
    if (nextAnswer === null) return false;

    this.history = nextHistory;
    this.legacy = nextLegacy;
    this.hasSpanCoverage = nextSpanCoverage;
    this.matched = nextMatched;
    this.matchedLegacy = nextMatchedLegacy;
    this.echoSeq = nextEchoSeq;
    this.closed = nextClosed;
    this.closeSeq = nextCloseSeq;
    this.otherUserSeqs = nextOtherUserSeqs;
    this.replyBySeq = nextReplyBySeq;
    this.cachedAnswer = nextMatched ? nextAnswer : '';
    this.cursor = Math.max(this.cursor, nextCursorTarget);
    return true;
  }

  acceptsQuestion(): boolean { return !this.closed && this.matched; }
  answer(): string { return this.matched ? this.cachedAnswer : ''; }
}
