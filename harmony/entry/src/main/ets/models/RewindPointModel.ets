import type { UIContext } from '@kit.ArkUI';
import { restoreAcknowledgedSessionDraft, sessionRevisionDraftStillCaptured } from '../core/ConversationRevisionLease';
import type { TranscriptItem } from '../core/Domain';
import {
  buildRewindPointMark,
  containingRewindTurn,
  listRewindTurns,
  rewindPointBlockStringKey,
  rewindTurnLine,
  rewindTurnOneLine,
} from '../core/RewindPoints';
import type {
  RewindAnyPointOptions,
  RewindPointChatSnapshot,
  RewindPointEligibility,
  RewindPointFailureKey,
  RewindPointPreview,
  RewindTurn,
  RewindTurnSource,
} from '../core/RewindPoints';
import { parseTimeMs } from '../core/TimeRule';
import { tr } from '../design/Strings';
import { Haptics } from '../platform/Haptics';
import { ClientModel } from './ClientModel';
import { SessionRevision } from './SessionRevision';
import { ResourceRow } from './Wire';

export interface RewindPointPageResult {
  readonly items: readonly TranscriptItem[];
  readonly hasMore: boolean;
  readonly history: string;
}

export interface RewindPointPreviewResult {
  readonly preview?: RewindPointPreview;
  readonly errorKey?: string;
  readonly failureKey?: RewindPointFailureKey | '';
}

export interface RewindPointDraftRestore {
  readonly inputCleared: boolean;
  readonly prompt: string;
  readonly capturedDraft: string;
  readonly capturedDraftRevision: string;
  readonly draftUnchanged: boolean;
  readonly canFillDraft: boolean;
}

export interface RewindPointExecuteResult {
  readonly done: boolean;
  readonly prompt?: string;
  readonly inputCleared?: boolean;
  readonly capturedDraft?: string;
  readonly capturedDraftRevision?: string;
  readonly draftUnchanged?: boolean;
  readonly canFillDraft?: boolean;
  readonly errorKey?: string;
  readonly failureKey?: RewindPointFailureKey | '';
}

export interface RewindPointHub {
  readonly chat: () => RewindPointChatSnapshot;
  readonly evaluate: (itemId: string, item?: TranscriptItem) => RewindPointEligibility;
  readonly canBranch?: (replyItemId: string) => boolean;
  readonly page: (beforeSeq: number | undefined) => Promise<RewindPointPageResult | undefined>;
  readonly pageError: () => string;
  readonly item: (itemId: string) => Promise<TranscriptItem | undefined>;
  readonly preview: (targetItemId: string) => Promise<RewindPointPreviewResult>;
  readonly rewind: (targetItemId: string, opts: RewindAnyPointOptions) => Promise<RewindPointExecuteResult>;
  readonly compose: (words: string, draft?: RewindPointDraftRestore) => void;
}

export interface RewindPointCut {
  readonly source: RewindTurnSource | undefined;
  readonly reply: boolean;
  readonly words: string;
  readonly atMs: number;
  readonly turn: RewindTurn | undefined;
}

export interface RewindPointRow {
  readonly id: string;
  readonly turn: RewindTurn;
  readonly point: RewindPointEligibility;
  readonly branch: string | undefined;
  readonly blockedKey: string;
}

export function parseItemTimestampMs(item: TranscriptItem): number {
  const raw = (item as Object as Record<string, Object>)['ts'];
  if (typeof raw === 'number' || typeof raw === 'string') {
    const ms = parseTimeMs(raw);
    return Number.isFinite(ms) ? ms : 0;
  }
  return 0;
}

interface IndexedTranscriptItem {
  readonly item: TranscriptItem;
  readonly order: number;
}

function readPromptDisplayWords(raw: string): string {
  return raw.trim();
}

function rewindPointTargetsMatch(requested: string, resolved: string, moved: boolean | undefined): boolean {
  if (moved === true || resolved === requested) return true;
  if (!requested.includes('#') || !resolved.includes('#')) return false;
  const requestedLine = rewindTurnLine(requested);
  return requestedLine.length > 0 && requestedLine === rewindTurnLine(resolved);
}

/**
 * Matches server `PlanRewindPoint` (`server/internal/transcript/rewind_point.go:340-360` &
 * `rewind_point_test.go:83`): cutting at an earlier assistant thinking-only line before the
 * requested assistant text line sets `mid_turn: true` without setting `moved: true`.
 */
function isThinkingOnlyCanonicalization(
  requested: string,
  resolved: string,
  preview: RewindPointPreview,
  items: readonly TranscriptItem[],
  resolvedItem?: TranscriptItem,
): boolean {
  if (preview.midTurn !== true) return false;
  if (!requested.includes('#') || !resolved.includes('#')) return false;
  const reqLine = rewindTurnLine(requested);
  const resLine = rewindTurnLine(resolved);
  if (reqLine.length === 0 || resLine.length === 0) return false;
  let reqItem: TranscriptItem | undefined = undefined;
  let resItem: TranscriptItem | undefined = resolvedItem;
  for (let i = 0; i < items.length; i++) {
    const it = items[i];
    if (!reqItem && it.id === requested) reqItem = it;
    if (!resItem && it.id === resolved) resItem = it;
  }
  if (!resItem || resItem.kind !== 'thinking') return false;
  if (reqItem && resItem.seq >= reqItem.seq) return false;
  for (let i = 0; i < items.length; i++) {
    const it = items[i];
    if (it.seq < resItem.seq) continue;
    if (reqItem && it.seq >= reqItem.seq) continue;
    if (rewindTurnLine(it.id) === reqLine) continue;
    if (it.kind !== 'thinking' && it.kind !== 'fold') return false;
  }
  return true;
}

@ObservedV2
export class RewindPointModel {
  @Trace point: string | null = null;
  @Trace preview: RewindPointPreview | undefined = undefined;
  @Trace cut: RewindPointCut | undefined = undefined;
  @Trace checkError: string = '';
  @Trace failure: string = '';
  @Trace failureKey: RewindPointFailureKey | '' = '';
  @Trace running: boolean = false;
  @Trace done: boolean = false;
  @Trace attempt: number = 0;
  @Trace rows: RewindPointRow[] = [];
  @Trace more: boolean = true;
  @Trace loading: boolean = true;
  @Trace pages: number = 0;
  @Trace listError: string = '';
  @Trace markVersion: number = 0;

  private readonly hub: RewindPointHub;
  @Trace private chosenMark: string = '';
  @Trace private checkedKey: string = '';
  @Trace private checkedPoint: string | null = null;
  @Trace private checkedAttempt: number = -1;
  @Trace private checkedResolvedTarget: string = '';
  @Trace private retryStopKey: string = '';
  private checkingKey: string = '';
  private failedOlder: boolean = false;
  private readInFlight: boolean = false;
  private readHistoryAtStart: string = '';
  private pendingRefresh: boolean = false;
  private history: string = '';
  private heldMark: string = '';
  private items: TranscriptItem[] = [];
  private beforeSeq: number | undefined = undefined;
  private listHistory: string = '';
  private reads: number = 0;
  private checkSeq: number = 0;

  constructor(start: string, hub: RewindPointHub) {
    this.hub = hub;
    this.point = start;
    this.chosenMark = this.currentMark();
  }

  private clearCheckedPreview(): void {
    this.preview = undefined;
    this.cut = undefined;
    this.checkedKey = '';
    this.checkedPoint = null;
    this.checkedAttempt = -1;
    this.checkedResolvedTarget = '';
    this.retryStopKey = '';
    this.checkingKey = '';
    this.history = '';
  }

  private resetPagination(): void {
    this.reads += 1;
    this.items = [];
    this.rows = [];
    this.beforeSeq = undefined;
    this.listHistory = '';
    this.more = true;
    this.loading = false;
    this.listError = '';
    this.failedOlder = false;
    this.readInFlight = false;
    this.readHistoryAtStart = '';
    this.pendingRefresh = false;
  }

  private listHistoryMatches(chatHistory: string): boolean {
    if (this.items.length === 0) return false;
    if (chatHistory.length === 0) return true;
    return this.listHistory.length > 0 && this.listHistory === chatHistory;
  }

  private checkedMatchesCurrent(key: string): boolean {
    return (
      this.preview !== undefined &&
      this.point !== null &&
      this.checkedPoint === this.point &&
      this.checkedAttempt === this.attempt &&
      this.checkedResolvedTarget.length > 0 &&
      this.preview.targetItemId === this.checkedResolvedTarget &&
      key.length > 0 &&
      this.checkedKey === key
    );
  }

  currentMark(): string {
    const version: number = this.markVersion;
    if (this.running || this.done) return this.heldMark;
    const chat = this.hub.chat();
    return version >= 0 ? buildRewindPointMark(chat.history, chat.running, chat.queuedCount, chat.items) : '';
  }

  get listMark(): string {
    const mark = this.currentMark();
    const signature = this.hub.chat().listSignature ?? '';
    return signature.length > 0 ? mark + '|' + signature : mark;
  }

  /** Called when the host chat snapshot changes so stale previews automatically re-check. */
  noteChatChanged(): void {
    this.markVersion++;
    const liveHistory = this.hub.chat().history;
    if (this.listHistory.length > 0 && liveHistory.length > 0 && liveHistory !== this.listHistory) {
      this.resetPagination();
    }
  }

  get checkKey(): string {
    if (this.point === null) return '';
    return this.point + '|' + this.currentMark() + '|' + String(this.attempt);
  }

  get ready(): boolean {
    const key = this.checkKey;
    return (
      this.checkedMatchesCurrent(key) &&
      this.failure.length === 0 &&
      this.checkError.length === 0 &&
      !this.running &&
      !this.done
    );
  }

  get changed(): boolean {
    return this.currentMark() !== this.chosenMark;
  }

  get stops(): boolean {
    return this.preview?.working === true;
  }

  get error(): string {
    const checkErr = this.checkError;
    if (this.failure.length > 0) return this.failure;
    const key = this.checkKey;
    return key.length > 0 && this.checkedKey === key ? checkErr : '';
  }

  get canRetryStop(): boolean {
    const key = this.checkKey;
    return (
      this.failureKey === 'not_stopped' &&
      this.checkedMatchesCurrent(key) &&
      this.retryStopKey === key &&
      !this.changed &&
      !this.running &&
      !this.done
    );
  }

  get isMismatchError(): boolean {
    return this.failureKey === 'changed' && this.error.length > 0;
  }

  choose(id: string | null): void {
    if (this.running || this.done) return;
    this.failure = '';
    this.failureKey = '';
    this.checkError = '';
    this.clearCheckedPreview();
    this.attempt++;
    this.point = id;
    this.chosenMark = this.currentMark();
  }

  checkAgain(): void {
    if (this.running || this.done) return;
    this.failure = '';
    this.failureKey = '';
    this.checkError = '';
    this.clearCheckedPreview();
    this.attempt++;
  }

  async runCheck(): Promise<void> {
    const target = this.point;
    const attempt = this.attempt;
    const key = this.checkKey;
    if (target === null || key.length === 0 || this.running || this.done || this.checkedKey === key || this.checkingKey === key) return;
    const seq = ++this.checkSeq;
    this.checkingKey = key;
    const chat = this.hub.chat();
    try {
      const res = await this.hub.preview(target);
      if (seq !== this.checkSeq || this.running || this.done || this.point !== target || this.attempt !== attempt || key !== this.checkKey) return;
      if (!res.preview) {
        this.clearCheckedPreview();
        this.failureKey = res.failureKey ?? 'failed';
        this.checkError = res.errorKey ?? 'session_revision_failed';
        this.checkedKey = key;
        return;
      }
      let prefetchedResolved: TranscriptItem | undefined = undefined;
      if (!rewindPointTargetsMatch(target, res.preview.targetItemId, res.preview.moved)) {
        const knownItems = this.listHistoryMatches(chat.history) ? chat.items.concat(this.items) : chat.items;
        let thinkingValid = isThinkingOnlyCanonicalization(target, res.preview.targetItemId, res.preview, knownItems);
        if (!thinkingValid && res.preview.midTurn === true) {
          prefetchedResolved = await this.hub.item(res.preview.targetItemId);
          if (seq !== this.checkSeq || this.running || this.done || this.point !== target || this.attempt !== attempt || key !== this.checkKey) return;
          thinkingValid = isThinkingOnlyCanonicalization(target, res.preview.targetItemId, res.preview, knownItems, prefetchedResolved);
        }
        if (!thinkingValid) {
          this.clearCheckedPreview();
          this.failureKey = res.failureKey ?? 'failed';
          this.checkError = res.errorKey ?? 'session_revision_failed';
          this.checkedKey = key;
          return;
        }
      }
      const nextCut = await this.resolveCut(res.preview, chat, prefetchedResolved);
      if (seq !== this.checkSeq || this.running || this.done || this.point !== target || this.attempt !== attempt || key !== this.checkKey) return;
      this.preview = res.preview;
      this.cut = nextCut;
      this.checkError = '';
      this.failure = '';
      this.failureKey = '';
      this.retryStopKey = '';
      this.history = chat.history;
      this.checkedPoint = target;
      this.checkedAttempt = attempt;
      this.checkedResolvedTarget = res.preview.targetItemId;
      this.checkedKey = key;
    } finally {
      if (seq === this.checkSeq && this.checkingKey === key) {
        this.checkingKey = '';
      }
    }
  }

  private async resolveCut(
    answer: RewindPointPreview,
    chat: RewindPointChatSnapshot,
    prefetched?: TranscriptItem,
  ): Promise<RewindPointCut | undefined> {
    const id = answer.targetItemId;
    const cacheUsable = this.listHistoryMatches(chat.history);
    let found: TranscriptItem | undefined = prefetched;
    // Always prefer live transcript items over cached turn-picker pages.
    if (!found) {
      for (let i = 0; i < chat.items.length; i++) {
        if (chat.items[i].id === id) {
          found = chat.items[i];
          break;
        }
      }
    }
    if (!found && cacheUsable) {
      for (let i = 0; i < this.items.length; i++) {
        if (this.items[i].id === id) {
          found = this.items[i];
          break;
        }
      }
    }
    if (!found) {
      found = await this.hub.item(id);
    }
    if (!found) return undefined;
    let turnSource: readonly TranscriptItem[] = chat.items;
    if (cacheUsable) {
      const merged: IndexedTranscriptItem[] = [];
      const seen = new Set<string>();
      for (let i = 0; i < chat.items.length; i++) {
        merged.push({ item: chat.items[i], order: i });
        seen.add(chat.items[i].id);
      }
      for (let i = 0; i < this.items.length; i++) {
        const entry = this.items[i];
        if (seen.has(entry.id)) continue;
        merged.push({ item: entry, order: chat.items.length + i });
        seen.add(entry.id);
      }
      merged.sort((a: IndexedTranscriptItem, b: IndexedTranscriptItem): number =>
        a.item.seq !== b.item.seq ? a.item.seq - b.item.seq : a.order - b.order
      );
      turnSource = merged.map((entry: IndexedTranscriptItem): TranscriptItem => entry.item);
    }
    const turn =
      containingRewindTurn(id, found.seq, listRewindTurns(turnSource)) ??
      containingRewindTurn(id, undefined, listRewindTurns([found]));
    if (found.role !== 'user' && found.wake !== true) {
      const toolName = typeof found.tool_name === 'string' ? found.tool_name : '';
      const raw = typeof found.text === 'string' && found.text.length > 0 ? found.text : toolName;
      return {
        source: undefined,
        reply: true,
        words: rewindTurnOneLine(raw),
        atMs: parseItemTimestampMs(found),
        turn,
      };
    }
    return {
      source: turn ? turn.source : 'other',
      reply: false,
      words: turn ? turn.preview : '',
      atMs: parseItemTimestampMs(found),
      turn: undefined,
    };
  }

  async confirm(): Promise<boolean> {
    const key = this.checkKey;
    if ((!this.ready && !this.canRetryStop) || !this.checkedMatchesCurrent(key) || this.running || this.done) return false;
    const preview = this.preview;
    const requestedPoint = this.point;
    if (!preview || requestedPoint === null) return false;

    const chat = this.hub.chat();
    const requestedLine = rewindTurnLine(requestedPoint);
    const liveIds = new Set<string>(chat.items.map((entry: TranscriptItem): string => entry.id));
    const combined: TranscriptItem[] = chat.items.slice();
    if (this.listHistoryMatches(chat.history)) {
      for (let i = 0; i < this.items.length; i++) {
        if (!liveIds.has(this.items[i].id)) combined.push(this.items[i]);
      }
    }
    let restores = false;
    if (preview.moved !== true) {
      for (let i = 0; i < combined.length; i++) {
        const candidate = combined[i];
        if (rewindTurnLine(candidate.id) !== requestedLine) continue;
        if (this.hub.evaluate(candidate.id, candidate).restoresText) {
          restores = true;
          break;
        }
      }
    }

    const shouldStop = this.stops || this.canRetryStop;
    const expectedHistory = this.history.length > 0 ? this.history : undefined;
    const expectedBoundary = preview.boundary;
    this.heldMark = this.currentMark();
    this.running = true;
    this.failure = '';
    this.failureKey = '';
    this.retryStopKey = '';
    try {
      const opts: RewindAnyPointOptions = {
        stop: shouldStop ? true : undefined,
        expectedHistory,
        expectedBoundary,
      };
      const result = await this.hub.rewind(preview.targetItemId, opts);
      if (!result.done) {
        const fk: RewindPointFailureKey = result.failureKey || 'failed';
        if (fk === 'not_stopped') {
          this.retryStopKey = key;
        } else {
          // Non-retryable execution failures (including rewind_mismatch) invalidate the checked preview.
          this.clearCheckedPreview();
        }
        this.failureKey = fk;
        this.failure = result.errorKey ?? 'session_revision_failed';
        Haptics.error();
        return false;
      }
      const words = readPromptDisplayWords(result.prompt ?? '');
      const inputCleared = result.inputCleared !== false;
      const draftUnchanged = result.draftUnchanged !== false;
      if (restores && words.length > 0 && inputCleared && draftUnchanged) {
        const draftRestore: RewindPointDraftRestore | undefined =
          result.capturedDraft !== undefined && result.capturedDraftRevision !== undefined
            ? {
                inputCleared,
                prompt: words,
                capturedDraft: result.capturedDraft,
                capturedDraftRevision: result.capturedDraftRevision,
                draftUnchanged,
                canFillDraft: result.canFillDraft === true,
              }
            : undefined;
        this.hub.compose(words, draftRestore);
      }
      this.done = true;
      return true;
    } finally {
      this.running = false;
    }
  }

  async refresh(): Promise<void> {
    const liveHistory = this.hub.chat().history;
    if (this.readInFlight) {
      if (liveHistory.length === 0 || this.readHistoryAtStart.length === 0 || liveHistory === this.readHistoryAtStart) {
        this.pendingRefresh = true;
        return;
      }
    }
    this.pendingRefresh = false;
    await this.read(false);
  }

  async loadOlder(): Promise<void> {
    if (!this.more || this.loading) return;
    await this.read(this.beforeSeq !== undefined);
  }

  async retryList(): Promise<void> {
    if (this.loading) return;
    if (this.failedOlder && this.beforeSeq !== undefined) {
      await this.read(true);
    } else {
      await this.read(false);
    }
  }

  private async read(older: boolean): Promise<void> {
    const expectedHistory = this.listHistory;
    const liveBefore = this.hub.chat().history;
    this.reads++;
    const mine = this.reads;
    this.loading = true;
    this.listError = '';
    this.failedOlder = false;
    this.readInFlight = true;
    this.readHistoryAtStart = liveBefore;
    let triggerPendingRefresh = false;
    try {
      const page = await this.hub.page(older ? this.beforeSeq : undefined);
      if (mine !== this.reads) return;
      const liveNow = this.hub.chat().history;
      if (!page) {
        this.loading = false;
        this.failedOlder = older;
        this.listError = this.hub.pageError() || 'session_revision_failed';
        triggerPendingRefresh = this.pendingRefresh;
        return;
      }
      // Discard any page whose transcript history disagrees with the live conversation.
      if (liveNow.length > 0 && page.history.length > 0 && page.history !== liveNow) {
        if (this.listHistory.length > 0 && this.listHistory !== liveNow) {
          this.resetPagination();
        } else {
          this.loading = false;
          triggerPendingRefresh = this.pendingRefresh;
        }
        return;
      }
      const firstSeq = page.items.length > 0 ? page.items[0].seq : undefined;
      if (older) {
        const historyChanged =
          (expectedHistory.length > 0 && page.history !== expectedHistory) ||
          (this.listHistory.length > 0 && page.history !== this.listHistory) ||
          (liveBefore.length > 0 && liveNow.length > 0 && liveBefore !== liveNow);
        if (historyChanged) {
          this.resetPagination();
          return;
        }
        const known = new Set<string>(this.items.map((entry: TranscriptItem): string => entry.id));
        const limit = this.beforeSeq !== undefined ? this.beforeSeq : Number.MAX_SAFE_INTEGER;
        const moved = firstSeq !== undefined && firstSeq < limit;
        const fresh: TranscriptItem[] = [];
        for (let i = 0; i < page.items.length; i++) {
          if (!known.has(page.items[i].id)) fresh.push(page.items[i]);
        }
        this.items = fresh.concat(this.items);
        if (moved) this.beforeSeq = firstSeq;
        this.more = page.hasMore && moved;
      } else {
        const lastSeq = this.items.length > 0 ? this.items[this.items.length - 1].seq : -1;
        const meets =
          firstSeq !== undefined &&
          this.listHistory.length > 0 &&
          page.history === this.listHistory &&
          lastSeq >= firstSeq;
        if (meets && firstSeq !== undefined) {
          const prefix = this.items.filter((entry: TranscriptItem): boolean => entry.seq < firstSeq);
          this.items = prefix.concat(page.items.slice());
        } else {
          this.items = page.items.slice();
          this.beforeSeq = firstSeq;
          this.more = page.hasMore && firstSeq !== undefined;
        }
        this.listHistory = page.history;
      }
      this.loading = false;
      this.pages++;
      const turns = listRewindTurns(this.items).reverse();
      this.rows = turns.map((turn: RewindTurn): RewindPointRow => {
        const point = this.hub.evaluate(turn.item.id, turn.item);
        const candidateBranch = point.alternative === 'branch' ? turn.replyBefore : undefined;
        const branch = candidateBranch !== undefined && (!this.hub.canBranch || this.hub.canBranch(candidateBranch))
          ? candidateBranch
          : undefined;
        const blockedKey = point.blockReason !== null
          ? rewindPointBlockStringKey(point.blockReason, branch !== undefined)
          : '';
        return { id: turn.id, turn, point, branch, blockedKey };
      });
      triggerPendingRefresh = this.pendingRefresh;
    } finally {
      if (mine === this.reads) {
        this.readInFlight = false;
        this.readHistoryAtStart = '';
        if (triggerPendingRefresh) {
          this.pendingRefresh = false;
          void this.refresh();
        }
      }
    }
  }
}

@ObservedV2
export class RewindPointSheetHost {
  @Trace open: boolean = false;
  @Trace model: RewindPointModel | undefined = undefined;
  private ownerKey: string = '';
  private presented: RewindPointModel | undefined = undefined;
  private retiringCount: number = 0;
  private pendingOwnerKey: string = '';
  private pendingModel: RewindPointModel | undefined = undefined;

  isShowing(ownerKey: string, itemId: string): boolean {
    const active = this.model;
    if (this.open && active && this.ownerKey === ownerKey && active.point !== null) {
      if (rewindPointTargetsMatch(active.point, itemId, false)) return true;
    }
    const queued = this.pendingModel;
    if (queued && this.pendingOwnerKey === ownerKey && queued.point !== null) {
      return rewindPointTargetsMatch(queued.point, itemId, false);
    }
    return false;
  }

  present(ownerKey: string, startItemId: string, hub: RewindPointHub): void {
    const next = new RewindPointModel(startItemId, hub);
    if (this.open) {
      this.ownerKey = ownerKey;
      this.model = next;
      this.pendingOwnerKey = '';
      this.pendingModel = undefined;
      if (this.presented !== undefined) this.presented = next;
      return;
    }
    if (this.retiringCount > 0) {
      // ArkUI bindSheet requires the retiring sheet's exit animation (onDisappear) to finish
      // before toggling open=true again; promote pendingModel inside endPresentation().
      this.pendingOwnerKey = ownerKey;
      this.pendingModel = next;
      this.model = undefined;
      this.ownerKey = '';
      return;
    }
    this.ownerKey = ownerKey;
    this.model = next;
    this.pendingOwnerKey = '';
    this.pendingModel = undefined;
    this.open = true;
  }

  beginPresentation(): RewindPointModel | undefined {
    this.presented = this.model;
    return this.presented;
  }

  canDismiss(captured?: RewindPointModel): boolean {
    const target = captured ?? this.model;
    if (!target || this.model !== target) return true;
    if (target.running) return false;
    // Interactive dismissal (onWillDismiss -> action.dismiss()) starts ArkUI's async exit
    // animation without calling close(); mark the sheet retiring now so any replacement
    // present() before onDisappear queues pendingModel instead of racing the exit animation.
    if (this.presented !== undefined && this.open) {
      this.presented = undefined;
      this.retiringCount++;
    }
    this.open = false;
    this.model = undefined;
    this.ownerKey = '';
    return true;
  }

  endPresentation(captured?: RewindPointModel): void {
    if (this.retiringCount > 0 && (captured === undefined || captured !== this.presented)) {
      this.retiringCount--;
      if (this.retiringCount === 0 && !this.open && this.pendingModel !== undefined) {
        this.ownerKey = this.pendingOwnerKey;
        this.model = this.pendingModel;
        this.pendingOwnerKey = '';
        this.pendingModel = undefined;
        this.open = true;
      }
      return;
    }
    const target = captured ?? this.presented ?? (!this.open ? this.model : undefined);
    if (!target) return;
    if (this.model === target) {
      if (target.running) return;
      this.presented = undefined;
      this.open = false;
      this.model = undefined;
      this.ownerKey = '';
    } else if (this.presented === target) {
      this.presented = undefined;
    }
  }

  sync(currentOwnerKey: string, eligible: boolean): void {
    const queued = this.pendingModel;
    if (queued) {
      if (!eligible || currentOwnerKey !== this.pendingOwnerKey) {
        this.pendingModel = undefined;
        this.pendingOwnerKey = '';
      } else {
        queued.noteChatChanged();
      }
    }
    const active = this.model;
    if (!active) return;
    if (!eligible || currentOwnerKey !== this.ownerKey) {
      this.close(true);
      return;
    }
    active.noteChatChanged();
  }

  closeIfSame(openedModel: RewindPointModel | undefined): void {
    if (!openedModel || openedModel.running) return;
    if (this.model === openedModel) {
      this.close(true);
    } else if (this.pendingModel === openedModel) {
      this.pendingModel = undefined;
      this.pendingOwnerKey = '';
    }
  }

  close(force: boolean = false): void {
    if (!force && this.model?.running) return;
    if (this.presented !== undefined && this.open) {
      this.retiringCount++;
      this.presented = undefined;
    }
    this.open = false;
    this.model = undefined;
    this.ownerKey = '';
    this.pendingOwnerKey = '';
    this.pendingModel = undefined;
  }
}

export interface ConversationRewindPointHost {
  readonly uiContext: UIContext;
  readonly model: ClientModel;
  readonly revisions: SessionRevision;
  readonly snapshot: () => RewindPointChatSnapshot;
  readonly visibilityRevision?: () => number;
  readonly onCacheError: () => void;
  readonly onReloadOriginal: (isOriginalOwner: () => boolean) => void;
}

/** Builds a RewindPointHub pinned to the conversation active when the sheet opened. */
export function createConversationRewindPointHub(host: ConversationRewindPointHost): RewindPointHub {
  const owner = host.model;
  const row = owner.selected;
  const rowKey = row.key();
  const machine = row.machine;
  const session = row.session || row.id;
  const generation = owner.connectionGeneration();
  const scope = owner.scope();
  const target = owner.target();
  const revisionsEpoch = host.revisions.currentEpoch();
  const initialVisibility = host.visibilityRevision ? host.visibilityRevision() : -1;
  let ownerLost = false;
  const stillOriginal = (): boolean => {
    if (ownerLost) return false;
    const ok =
      owner.owns(generation, scope) &&
      owner.connectionGeneration() === generation &&
      owner.target() === target &&
      owner.selected.key() === rowKey &&
      owner.connected &&
      host.revisions.isCurrent() &&
      host.revisions.currentEpoch() === revisionsEpoch &&
      (host.visibilityRevision === undefined || host.visibilityRevision() === initialVisibility);
    if (!ok) ownerLost = true;
    return ok;
  };
  const emptyChat = (): RewindPointChatSnapshot => ({ history: '', running: false, queuedCount: 0, items: [] });

  return {
    chat: (): RewindPointChatSnapshot => (stillOriginal() ? host.snapshot() : emptyChat()),
    evaluate: (itemId: string, item?: TranscriptItem): RewindPointEligibility =>
      stillOriginal()
        ? host.revisions.rewindPointEligibility(itemId, item)
        : { canRewind: false, needsStop: false, blockReason: 'unsupported', alternative: null, restoresText: false },
    canBranch: (replyItemId: string): boolean =>
      stillOriginal() &&
      replyItemId.length > 0 &&
      host.revisions.canFork(replyItemId) &&
      host.revisions.fingerprint(replyItemId).length > 0,
    page: async (beforeSeq: number | undefined): Promise<RewindPointPageResult | undefined> => {
      if (!stillOriginal()) return undefined;
      const result = await host.revisions.loadTurnPickerPage(beforeSeq);
      return stillOriginal() ? result : undefined;
    },
    pageError: (): string => (stillOriginal() ? host.revisions.rewindPointError || 'session_revision_failed' : 'request_updated'),
    item: async (itemId: string): Promise<TranscriptItem | undefined> => {
      if (!stillOriginal() || !machine || !session || !itemId) return undefined;
      try {
        const path = '/api/v1/sessions/' + encodeURIComponent(machine) + '/' + encodeURIComponent(session) +
          '/items/' + encodeURIComponent(itemId) + '/full';
        const raw = await owner.repo().requestDirect(path, 'GET', {}, 15000);
        if (!stillOriginal()) return undefined;
        return typeof raw['id'] === 'string' && typeof raw['kind'] === 'string' ? (raw as Object as TranscriptItem) : undefined;
      } catch (_) {
        return undefined;
      }
    },
    preview: async (targetItemId: string): Promise<RewindPointPreviewResult> => {
      if (!stillOriginal()) return { errorKey: 'request_updated', failureKey: 'failed' };
      const preview = await host.revisions.previewRewindPoint(targetItemId);
      if (!stillOriginal()) return { errorKey: 'request_updated', failureKey: 'failed' };
      if (!preview) {
        return {
          errorKey: host.revisions.rewindPointError || 'session_revision_failed',
          failureKey: host.revisions.rewindPointFailureKey || 'failed',
        };
      }
      return { preview };
    },
    rewind: async (targetItemId: string, opts: RewindAnyPointOptions): Promise<RewindPointExecuteResult> => {
      if (!stillOriginal()) return { done: false, errorKey: 'request_updated', failureKey: 'failed' };
      const outcome = await host.revisions.rewindToPoint(targetItemId, opts);
      if (!stillOriginal()) return { done: false, errorKey: 'request_updated', failureKey: 'failed' };
      if (outcome.state !== 'done') {
        return {
          done: false,
          errorKey: outcome.error || 'session_revision_failed',
          failureKey: outcome.failureKey || 'failed',
        };
      }
      host.onReloadOriginal(stillOriginal);
      return {
        done: true,
        prompt: outcome.prompt,
        inputCleared: outcome.inputCleared,
        capturedDraft: outcome.capturedDraft,
        capturedDraftRevision: outcome.capturedDraftRevision,
        draftUnchanged: outcome.draftUnchanged,
        canFillDraft: outcome.canFillDraft,
      };
    },
    compose: (words: string, draft?: RewindPointDraftRestore): void => {
      if (!stillOriginal() || !words.trim()) return;
      if (draft) {
        if (!draft.inputCleared || !draft.draftUnchanged || !sessionRevisionDraftStillCaptured(draft, owner)) return;
        if (draft.canFillDraft) {
          void restoreAcknowledgedSessionDraft(owner, draft, stillOriginal, host.onCacheError);
          return;
        }
        host.uiContext.showAlertDialog({
          title: tr('restore_draft'),
          message: tr('replace_draft'),
          primaryButton: { value: tr('cancel'), action: (): void => {} },
          secondaryButton: {
            value: tr('confirm'),
            action: (): void => {
              void restoreAcknowledgedSessionDraft(owner, draft, stillOriginal, host.onCacheError);
            }
          }
        });
        return;
      }
      if (owner.draft.trim().length === 0 || owner.draft === words) {
        owner.updateDraft(words);
        owner.persistDraft().catch((): void => {
          if (stillOriginal()) host.onCacheError();
        });
        return;
      }
      host.uiContext.showAlertDialog({
        title: tr('restore_draft'),
        message: tr('replace_draft'),
        primaryButton: { value: tr('cancel'), action: (): void => {} },
        secondaryButton: {
          value: tr('confirm'),
          action: (): void => {
            if (!stillOriginal()) return;
            owner.updateDraft(words);
            owner.persistDraft().catch((): void => {
              if (stillOriginal()) host.onCacheError();
            });
          }
        }
      });
    },
  };
}

/** Branches from a reply before a blocked turn after giving the sheet time to dismiss. */
export function runConversationRewindPointBranch(
  owner: ClientModel,
  revisions: SessionRevision,
  replyItemId: string,
  stillCurrent: () => boolean,
  onOpenResource: (row: ResourceRow) => void,
): void {
  const generation = owner.connectionGeneration();
  const scope = owner.scope();
  const target = owner.target();
  const fingerprint = revisions.fingerprint(replyItemId);
  if (!fingerprint || !revisions.canFork(replyItemId)) return;
  setTimeout((): void => {
    if (!stillCurrent() || !owner.owns(generation, scope) || owner.target() !== target || !revisions.canFork(replyItemId)) {
      return;
    }
    revisions.fork(replyItemId, fingerprint).then((row: ResourceRow | undefined): void => {
      if (row && stillCurrent() && owner.owns(generation, scope) && owner.target() === target) {
        onOpenResource(row);
      }
    });
  }, 400);
}
