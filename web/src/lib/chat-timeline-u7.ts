// U7 chat timeline causal ordering and convergence (docs/review/ux-invariants.md, spec/fixtures/chat-timeline/README.md).
// Pure deterministic model shared by the live Assistant feed/transcript merge and the cross-client contract replay:
// effective causal sequence, unified nanosecond/millisecond time key with Unknown timestamps, unanchored/missing-anchor
// hold, anchor resolution, settled fallback, clear floor clipping (exclusive wire clear_floor_seq + 1 mapping),
// branch rewind keep/defer/retire with deferred promotion, scope/before-clear reconciliation, non-resurrection, the
// bounded anchor window, optimistic echo reconciliation and out-of-band surface separation.
import { timeNs } from "./times";

export const U7_NS_PER_MS = 1_000_000n;

export type U7TimeValue = number | bigint | string | null | undefined;
export type U7CausalValue = number | bigint | string | null | undefined;

export interface U7TimestampFields {
  at_ns?: U7TimeValue;
  at_ms?: U7TimeValue;
  /** RFC3339 wire timestamp used by the live Web records (`Item.ts`, `FeedItem.at`); absent on contract records. */
  at?: string | null;
}

export interface U7Item extends U7TimestampFields {
  id: string;
  role: "user" | "assistant";
  turn: number;
  causal_seq?: U7CausalValue;
  turn_id?: string | null;
}

export interface U7FeedCard extends U7TimestampFields {
  id: string;
  kind?: string;
  causal_seq?: U7CausalValue;
  causal_epoch?: U7CausalValue;
  turn_id?: string | null;
  after_item_id?: string | null;
}

export interface U7OptimisticBubble extends U7TimestampFields {
  id: string;
  echo_of: string;
  turn: number;
  causal_seq?: U7CausalValue;
}

export interface U7OutOfBand {
  surface: "dock" | "tray" | "decision" | "plan" | (string & {});
  id: string;
}

export const U7_OUT_OF_BAND_SURFACES: readonly U7OutOfBand["surface"][] = ["dock", "tray", "decision", "plan"];

export interface U7InitialState {
  transcript?: readonly U7Item[];
  feed?: readonly U7FeedCard[];
  held?: readonly string[];
  resolved?: readonly string[];
  settled?: readonly string[];
  clear_floor?: number;
  optimistic?: readonly U7OptimisticBubble[];
  out_of_band?: readonly U7OutOfBand[];
  before_clear?: boolean;
}

export const U7_DEFAULT_ANCHOR_WINDOW_LIMIT = 512;

/** Stored branch-rewind context. Feed `causal_seq` is an independent coordinate space from transcript `to_turn`. */
export interface U7RewindContext {
  toTurn: number;
  anchorCausalSeqs: Map<string, number>;
  /** Bounded anchor window in oldest-to-newest order (current live window first, then recent non-live history). */
  visibleItemIds: string[];
  removedItemIds: Set<string>;
  removedTurnIds: Set<string>;
  retiredCardIds: Set<string>;
  /** True when bounded retraction evidence overflowed; turn-only cards fail closed instead of keep. */
  removedItemIdsTruncated?: boolean;
  removedTurnIdsTruncated?: boolean;
  retiredCardIdsTruncated?: boolean;
  /** Turn identities (item ids and turn_id values) proven present in the authoritative loaded transcript. */
  survivingTurnIds?: Set<string>;
  visibleTranscriptMinSeq?: number;
  earlierHistoryPending: boolean;
  replacementCards: U7FeedCard[];
}

export type U7RewindVerdict = "keep" | "defer" | "retire";

export interface U7HubInfo {
  causal_fields: boolean;
  clock_skew?: "none" | "hub_behind_node" | "node_behind_hub" | (string & {});
}

export interface U7EventBase {
  checkpoint?: string;
}

export type U7Event =
  | (U7EventBase & { type: "hub_emits_feed"; card: U7FeedCard })
  | (U7EventBase & { type: "node_emits_user_item"; item: U7Item })
  | (U7EventBase & { type: "node_emits_assistant_item"; item: U7Item })
  | (U7EventBase & { type: "deliver_ws_feed"; id: string })
  | (U7EventBase & { type: "deliver_ws_item"; id: string })
  | (U7EventBase & { type: "disconnect" })
  | (U7EventBase & { type: "reconnect" })
  | (U7EventBase & { type: "catch_up_feed"; ids: readonly string[] })
  | (U7EventBase & { type: "catch_up_items"; ids: readonly string[] })
  | (U7EventBase & { type: "prepend_transcript_page"; items: readonly U7Item[]; earlier_history_pending?: boolean })
  | (U7EventBase & { type: "prepend_feed_page"; cards: readonly U7FeedCard[] })
  | (U7EventBase & { type: "deliver_optimistic_bubble"; bubble: U7OptimisticBubble })
  | (U7EventBase & { type: "user_send_accepted"; id: string })
  | (U7EventBase & { type: "echo_user_item"; item: U7Item })
  | (U7EventBase & { type: "resolve_anchor"; id: string })
  | (U7EventBase & { type: "settle_fallback"; id: string })
  | (U7EventBase & { type: "clear_floor"; seq: number })
  | (U7EventBase & {
    type: "branch_rewind";
    to_turn: number;
    replacement: { items: readonly U7Item[]; cards: readonly U7FeedCard[] };
    earlier_history_pending?: boolean;
  })
  | (U7EventBase & { type: "enter_before_clear" })
  | (U7EventBase & { type: "leave_before_clear"; earlier_history_pending?: boolean })
  | (U7EventBase & {
    type: "scope_switch";
    reason: "mount" | "remount" | "conversation_switch" | "leave_before_clear";
    items?: readonly U7Item[];
    before_clear?: boolean;
    earlier_history_pending?: boolean;
  })
  | (U7EventBase & {
    type: "trim_transcript_prefix";
    remove_ids: readonly string[];
    add_items?: readonly U7Item[];
    earlier_history_pending?: boolean;
  })
  | (U7EventBase & { type: "render_timeline" });

export interface U7State {
  hubCausal: boolean;
  connected: boolean;
  rewritten: boolean;
  clearFloor: number;
  hubLog: Map<string, U7FeedCard>;
  nodeLog: Map<string, U7Item>;
  inboxFeed: Set<string>;
  missedFeed: Set<string>;
  inboxItems: Set<string>;
  missedItems: Set<string>;
  received: Map<string, U7FeedCard>;
  transcript: Map<string, U7Item>;
  optimistic: Map<string, U7OptimisticBubble>;
  accepted: Set<string>;
  resolved: Set<string>;
  settled: Set<string>;
  outOfBand: U7OutOfBand[];
  beforeClear: boolean;
  anchorLimit: number;
  deferred: Map<string, U7FeedCard>;
  rewind?: U7RewindContext;
  defects: string[];
}

/** Positive safe integer from wire/model inputs; null for absent, zero, negative, non-integer or malformed values. */
export function u7PositiveInt(value: unknown): number | null {
  if (typeof value === "bigint") {
    return value > 0n && value <= BigInt(Number.MAX_SAFE_INTEGER) ? Number(value) : null;
  }
  if (typeof value === "number") {
    return Number.isSafeInteger(value) && value > 0 ? value : null;
  }
  if (typeof value === "string" && /^[0-9]+$/.test(value)) {
    const parsed = Number(value);
    return Number.isSafeInteger(parsed) && parsed > 0 ? parsed : null;
  }
  return null;
}

function positiveBigInt(value: U7TimeValue): bigint | null {
  if (typeof value === "bigint") return value > 0n ? value : null;
  if (typeof value === "number") {
    return Number.isFinite(value) && Number.isInteger(value) && value > 0 ? BigInt(value) : null;
  }
  if (typeof value === "string" && /^[0-9]+$/.test(value)) {
    try {
      const parsed = BigInt(value);
      return parsed > 0n ? parsed : null;
    } catch {
      return null;
    }
  }
  return null;
}

/**
 * One unified time key on the nanosecond scale. Valid positive `at_ns` wins, then `at_ms * 1_000_000` (including RFC3339
 * wire timestamps parsed at full nanosecond precision), otherwise Unknown (bucket 1, value 0) and never Epoch 0.
 */
export function u7TimeKey(entry: U7TimestampFields): { bucket: 0 | 1; valueNs: bigint } {
  const ns = positiveBigInt(entry.at_ns);
  if (ns !== null) return { bucket: 0, valueNs: ns };
  const ms = positiveBigInt(entry.at_ms);
  if (ms !== null) return { bucket: 0, valueNs: ms * U7_NS_PER_MS };
  if (typeof entry.at === "string" && entry.at) {
    const parsed = timeNs(entry.at);
    if (parsed !== null && parsed > 0n) return { bucket: 0, valueNs: parsed };
  }
  return { bucket: 1, valueNs: 0n };
}

/** Compare two timestamps on the U7 unified time key (earlier first; Unknown after known). */
export function u7CompareTime(a: U7TimestampFields & { id: string }, b: U7TimestampFields & { id: string }): number {
  const ta = u7TimeKey(a);
  const tb = u7TimeKey(b);
  if (ta.bucket !== tb.bucket) return ta.bucket - tb.bucket;
  if (ta.valueNs !== tb.valueNs) return ta.valueNs < tb.valueNs ? -1 : 1;
  return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
}

/** Positive integer causal_seq when present, otherwise the 1-based turn; the single effective causal sequence. */
export function u7EffectiveCausalSeq(entry: { causal_seq?: U7CausalValue; turn?: number | null }): number {
  const seq = u7PositiveInt(entry.causal_seq);
  if (seq !== null) return seq;
  return u7PositiveInt(entry.turn) ?? 0;
}

/** Effective causal sequence of an item or optimistic bubble (positive causal_seq, else turn). */
export function u7ItemCausalSeq(entry: { causal_seq?: U7CausalValue; turn?: number | null }): number {
  return u7EffectiveCausalSeq(entry);
}

/** Web transcript item effective causal sequence: positive causal_seq when present, else its 1-based transcript sequence. */
export function u7WebItemCausalSeq(entry: { causal_seq?: U7CausalValue; seq?: number | null }): number {
  return u7PositiveInt(entry.causal_seq) ?? u7PositiveInt(entry.seq) ?? 0;
}

/**
 * Anchor-inherited effective causal sequence for a card: the visible anchor item's effective causal sequence when its
 * `after_item_id` is visible, otherwise the card's own positive causal_seq, otherwise 0.
 */
export function u7AnchorCausalSeq(
  card: U7FeedCard,
  transcript: ReadonlyMap<string, U7Item> | readonly U7Item[],
): number {
  const anchorId = u7NonEmptyString(card.after_item_id);
  if (anchorId !== null) {
    const anchor = Array.isArray(transcript)
      ? (transcript as readonly U7Item[]).find((item) => item.id === anchorId)
      : (transcript as ReadonlyMap<string, U7Item>).get(anchorId);
    if (anchor !== undefined) return u7ItemCausalSeq(anchor);
  }
  return u7PositiveInt(card.causal_seq) ?? 0;
}

function u7NonEmptyString(value: unknown): string | null {
  return typeof value === "string" && value.length > 0 ? value : null;
}

/** Highest effective causal sequence among visible user items (>= clear floor), 0 when none. */
export function u7MaxVisibleUserCausalSeq(
  transcript: Iterable<U7Item>,
  clearFloor = 0,
): number {
  let max = 0;
  for (const item of transcript) {
    if (item.role !== "user") continue;
    const seq = u7ItemCausalSeq(item);
    if (seq >= clearFloor && seq > max) max = seq;
  }
  return max;
}

/** Effective causal sequence of a received card under the resolved/settled state (U7-PRECISION). */
export function u7CardCausalSeq(
  card: U7FeedCard,
  transcript: ReadonlyMap<string, U7Item> | readonly U7Item[],
  resolved: ReadonlySet<string>,
  settled: ReadonlySet<string>,
  clearFloor = 0,
): number {
  if (resolved.has(card.id)) return u7AnchorCausalSeq(card, transcript);
  if (settled.has(card.id)) {
    const visible = Array.isArray(transcript) ? (transcript as readonly U7Item[]) : [...(transcript as ReadonlyMap<string, U7Item>).values()];
    return u7MaxVisibleUserCausalSeq(visible, clearFloor);
  }
  return u7AnchorCausalSeq(card, transcript);
}

/** Whether a feed entry carries any optional causal anchor field (`docs/protocol/protocol.md` "Chat feed causal anchors"). */
export function u7HasCausalFields(entry: {
  turn_id?: string | null;
  after_item_id?: string | null;
  causal_seq?: U7CausalValue;
  causal_epoch?: U7CausalValue;
}): boolean {
  return u7NonEmptyString(entry.turn_id) !== null
    || u7NonEmptyString(entry.after_item_id) !== null
    || u7PositiveInt(entry.causal_seq) !== null
    || u7PositiveInt(entry.causal_epoch) !== null;
}

/**
 * Wire `clear_floor_seq` is an exclusive lower bound; the contract's inclusive minimum kept effective causal sequence
 * is `clear_floor_seq + 1` when a clear floor is active, and 0 when none is present.
 */
export function u7ClearFloorInclusive(clearFloorSeq: number | null | undefined): number {
  if (typeof clearFloorSeq !== "number" || !Number.isFinite(clearFloorSeq) || !Number.isInteger(clearFloorSeq) || clearFloorSeq < 0) {
    return 0;
  }
  return clearFloorSeq + 1;
}

function defect(state: U7State, message: string): void {
  state.defects.push(message);
}

function sortedKeys<K>(values: Iterable<K>): string[] {
  return [...values].map(String).sort();
}

function sameStringSet(a: readonly string[], b: readonly string[]): boolean {
  const left = [...a].sort();
  const right = [...b].sort();
  return left.length === right.length && left.every((value, index) => value === right[index]);
}

/** Create the deterministic U7 convergence state, seeding and checking the optional initial snapshot. */
export function createU7State(input: {
  hub: U7HubInfo;
  initial?: U7InitialState;
  where?: string;
  anchorWindowLimit?: number;
}): U7State {
  const initial = input.initial ?? {};
  const anchorLimit = typeof input.anchorWindowLimit === "number"
    && Number.isInteger(input.anchorWindowLimit)
    && input.anchorWindowLimit > 0
    ? input.anchorWindowLimit
    : U7_DEFAULT_ANCHOR_WINDOW_LIMIT;
  const state: U7State = {
    hubCausal: Boolean(input.hub.causal_fields),
    connected: true,
    rewritten: false,
    clearFloor: typeof initial.clear_floor === "number" && Number.isInteger(initial.clear_floor) && initial.clear_floor >= 0 ? initial.clear_floor : 0,
    hubLog: new Map(),
    nodeLog: new Map(),
    inboxFeed: new Set(),
    missedFeed: new Set(),
    inboxItems: new Set(),
    missedItems: new Set(),
    received: new Map(),
    transcript: new Map(),
    optimistic: new Map(),
    accepted: new Set(),
    resolved: new Set(),
    settled: new Set(),
    outOfBand: initial.out_of_band ? initial.out_of_band.map((entry) => ({ ...entry })) : [],
    beforeClear: Boolean(initial.before_clear),
    anchorLimit,
    deferred: new Map(),
    defects: [],
  };
  const where = input.where ?? "initial";
  for (const item of initial.transcript ?? []) {
    state.transcript.set(item.id, item);
    state.nodeLog.set(item.id, item);
  }
  for (const card of initial.feed ?? []) {
    state.received.set(card.id, card);
    state.hubLog.set(card.id, card);
  }
  for (const bubble of initial.optimistic ?? []) state.optimistic.set(bubble.id, bubble);
  for (const key of ["held", "resolved", "settled"] as const) {
    for (const cardId of initial[key] ?? []) {
      if (!state.received.has(cardId)) defect(state, `${where}: initial.${key}: ${cardId} is not in initial.feed`);
    }
  }
  for (const cardId of initial.resolved ?? []) state.resolved.add(cardId);
  for (const cardId of initial.settled ?? []) state.settled.add(cardId);
  if ([...state.resolved].some((id) => state.settled.has(id))) {
    defect(state, `${where}: initial: resolved and settled overlap`);
  }
  if (initial.held !== undefined) {
    const expectedHeld = heldU7Cards(state);
    if (!sameStringSet(initial.held, expectedHeld)) {
      defect(state, `${where}: initial.held ${JSON.stringify(sortedKeys(initial.held))} does not match received minus resolved/settled ${JSON.stringify(expectedHeld)}`);
    }
  }
  for (const item of state.transcript.values()) {
    if (u7ItemCausalSeq(item) < state.clearFloor) defect(state, `${where}: initial.transcript: ${item.id} is below clear floor ${state.clearFloor}`);
  }
  for (const bubble of state.optimistic.values()) {
    if (u7ItemCausalSeq(bubble) < state.clearFloor) defect(state, `${where}: initial.optimistic: ${bubble.id} is below clear floor ${state.clearFloor}`);
  }
  for (const card of state.received.values()) {
    if (u7CardCausalSeq(card, state.transcript, state.resolved, state.settled, state.clearFloor) < state.clearFloor) {
      defect(state, `${where}: initial.feed: ${card.id} is below clear floor ${state.clearFloor}`);
    }
  }
  return state;
}

/** Held card ids: active received cards and the deferred buffer, minus resolved/settled; none on a legacy hub. */
export function heldU7Cards(state: U7State): string[] {
  if (!state.hubCausal) return [];
  const held = new Set<string>([...state.received.keys(), ...state.deferred.keys()]);
  for (const id of state.resolved) held.delete(id);
  for (const id of state.settled) held.delete(id);
  return [...held].sort();
}

function u7SameStringSet(a: Iterable<string>, b: Iterable<string>): boolean {
  const left = new Set(a);
  const right = new Set(b);
  if (left.size !== right.size) return false;
  for (const value of left) if (!right.has(value)) return false;
  return true;
}

function u7CompareTranscriptItems(a: U7Item, b: U7Item): number {
  const seqA = u7ItemCausalSeq(a);
  const seqB = u7ItemCausalSeq(b);
  if (seqA !== seqB) return seqA - seqB;
  const rankA = a.role === "user" ? 0 : 1;
  const rankB = b.role === "user" ? 0 : 1;
  if (rankA !== rankB) return rankA - rankB;
  const timeA = u7TimeKey(a);
  const timeB = u7TimeKey(b);
  if (timeA.bucket !== timeB.bucket) return timeA.bucket - timeB.bucket;
  if (timeA.valueNs !== timeB.valueNs) return timeA.valueNs < timeB.valueNs ? -1 : 1;
  return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
}

/** The currently loaded transcript window in U7 order (oldest first), matching the reference contract model. */
export function u7TranscriptSnapshot(state: U7State): U7Item[] {
  return [...state.transcript.values()].sort(u7CompareTranscriptItems);
}

function u7LimitStringSet(values: ReadonlySet<string>, limit: number): Set<string> {
  if (values.size <= limit) return new Set(values);
  const list = [...values].sort();
  return new Set(list.slice(list.length - limit));
}

/** Enforce the explicit constant bound on every rewind anchor/retraction collection, recording overflow. */
export function u7BoundRewind(
  context: U7RewindContext,
  limit: number,
  priorityTurnIds?: ReadonlySet<string>,
): U7RewindContext {
  const visible = context.visibleItemIds.length > limit
    ? context.visibleItemIds.slice(context.visibleItemIds.length - limit)
    : [...context.visibleItemIds];
  let anchorCausalSeqs = new Map(context.anchorCausalSeqs);
  if (anchorCausalSeqs.size > limit) {
    const bounded = new Map<string, number>();
    for (const id of visible) {
      if (bounded.size >= limit) break;
      const seq = anchorCausalSeqs.get(id);
      if (seq !== undefined) bounded.set(id, seq);
    }
    if (bounded.size < limit) {
      const remaining = [...anchorCausalSeqs.entries()].filter(([id]) => !bounded.has(id));
      const room = limit - bounded.size;
      for (const [id, seq] of remaining.slice(Math.max(0, remaining.length - room))) bounded.set(id, seq);
    }
    anchorCausalSeqs = bounded;
  }
  const limitFlagged = (
    values: ReadonlySet<string>,
    already: boolean | undefined,
  ): { ids: Set<string>; truncated: boolean } => {
    if (values.size <= limit) return { ids: new Set(values), truncated: Boolean(already) };
    return { ids: u7LimitStringSet(values, limit), truncated: true };
  };
  const removedItems = limitFlagged(context.removedItemIds, context.removedItemIdsTruncated);
  const removedTurns = limitFlagged(context.removedTurnIds, context.removedTurnIdsTruncated);
  const retiredCards = limitFlagged(context.retiredCardIds, context.retiredCardIdsTruncated);
  let survivingTurnIds = new Set<string>();
  for (const turnId of context.survivingTurnIds ?? []) {
    if (!context.removedItemIds.has(turnId) && !context.removedTurnIds.has(turnId)) survivingTurnIds.add(turnId);
  }
  if (survivingTurnIds.size > limit) {
    const priority = priorityTurnIds ?? new Set<string>();
    const bounded = new Set<string>();
    for (const turnId of [...priority].sort()) {
      if (bounded.size >= limit) break;
      if (survivingTurnIds.has(turnId)) bounded.add(turnId);
    }
    const remaining = [...survivingTurnIds].filter((turnId) => !bounded.has(turnId)).sort();
    const room = limit - bounded.size;
    for (const turnId of remaining.slice(Math.max(0, remaining.length - room))) bounded.add(turnId);
    survivingTurnIds = bounded;
  }
  const next: U7RewindContext = {
    toTurn: context.toTurn,
    anchorCausalSeqs,
    visibleItemIds: visible,
    removedItemIds: removedItems.ids,
    removedTurnIds: removedTurns.ids,
    retiredCardIds: retiredCards.ids,
    removedItemIdsTruncated: removedItems.truncated,
    removedTurnIdsTruncated: removedTurns.truncated,
    retiredCardIdsTruncated: retiredCards.truncated,
    survivingTurnIds,
    earlierHistoryPending: context.earlierHistoryPending,
    replacementCards: context.replacementCards,
  };
  if (context.visibleTranscriptMinSeq !== undefined) next.visibleTranscriptMinSeq = context.visibleTranscriptMinSeq;
  return next;
}

function u7RetractionEvidenceIncomplete(rewind: U7RewindContext, limit: number): boolean {
  return Boolean(
    rewind.removedItemIdsTruncated
    || rewind.removedTurnIdsTruncated
    || rewind.retiredCardIdsTruncated
    || rewind.removedItemIds.size > limit
    || rewind.removedTurnIds.size > limit
    || rewind.retiredCardIds.size > limit
  );
}

/** Three-state branch-rewind verdict. Never compares a card's independent feed causal_seq with transcript to_turn. */
export function u7RewindVerdict(
  card: U7FeedCard,
  rewind: U7RewindContext,
  limit: number = U7_DEFAULT_ANCHOR_WINDOW_LIMIT,
): U7RewindVerdict {
  if (rewind.replacementCards.some((entry) => entry.id === card.id)) return "keep";
  const anchor = u7NonEmptyString(card.after_item_id);
  const turnId = u7NonEmptyString(card.turn_id);
  if (anchor !== null && rewind.removedItemIds.has(anchor)) return "retire";
  if (turnId !== null && (rewind.removedTurnIds.has(turnId) || rewind.removedItemIds.has(turnId))) return "retire";
  if (rewind.retiredCardIds.has(card.id)) return "retire";
  if (anchor === null) {
    if (turnId !== null && (rewind.visibleItemIds.includes(turnId) || rewind.survivingTurnIds?.has(turnId))) {
      return "keep";
    }
    if (turnId !== null && u7RetractionEvidenceIncomplete(rewind, limit)) {
      return rewind.earlierHistoryPending ? "defer" : "retire";
    }
    return "keep";
  }
  const anchorSeq = rewind.anchorCausalSeqs.get(anchor);
  if (anchorSeq !== undefined) return anchorSeq > rewind.toTurn ? "retire" : "keep";
  if (rewind.visibleItemIds.includes(anchor)) return "keep";
  return "defer";
}

function u7CardTurnProofPriority(state: U7State): Set<string> {
  const priority = new Set<string>();
  for (const card of [...state.deferred.values(), ...state.received.values()]) {
    const turnId = u7NonEmptyString(card.turn_id);
    if (turnId !== null) priority.add(turnId);
  }
  return priority;
}

/** Reconcile the deferred buffer against the rewind context, promoting/resolving eligible cards. */
export function u7ReconcileDeferred(state: U7State): void {
  if (!state.deferred.size || state.rewind === undefined) return;
  const promoted: U7FeedCard[] = [];
  const retired: string[] = [];
  const remaining = new Map<string, U7FeedCard>();
  for (const card of state.deferred.values()) {
    const verdict = u7RewindVerdict(card, state.rewind, state.anchorLimit);
    if (verdict === "keep") promoted.push(card);
    else if (verdict === "retire") retired.push(card.id);
    else remaining.set(card.id, card);
  }
  if (!promoted.length && !retired.length) return;
  state.deferred = remaining;
  if (retired.length) {
    state.rewind = u7BoundRewind({
      ...state.rewind,
      retiredCardIds: new Set([...state.rewind.retiredCardIds, ...retired]),
    }, state.anchorLimit, u7CardTurnProofPriority(state));
  }
  for (const card of promoted) {
    if (!state.received.has(card.id)) state.received.set(card.id, card);
    const anchor = u7NonEmptyString(card.after_item_id);
    if (state.hubCausal && anchor !== null && state.transcript.has(anchor)) {
      state.resolved.add(card.id);
      state.settled.delete(card.id);
    }
  }
}

/** Extend the stored branch-rewind anchor window with the loaded transcript snapshot and reconcile deferred cards. */
export function u7ExtendRewindWindow(state: U7State, earlierHistoryPending?: boolean): U7RewindContext | undefined {
  const context = state.rewind;
  if (context === undefined) return undefined;
  const limit = state.anchorLimit;
  const snapshot = u7TranscriptSnapshot(state);
  const liveIds: string[] = [];
  const liveSet = new Set<string>();
  const liveSeqById = new Map<string, number>();
  for (const item of snapshot) {
    if (!liveSet.has(item.id)) {
      liveSet.add(item.id);
      liveIds.push(item.id);
    }
    const seq = u7ItemCausalSeq(item);
    if (seq > 0 && (liveSeqById.get(item.id) === undefined || seq < liveSeqById.get(item.id)!)) {
      liveSeqById.set(item.id, seq);
    }
  }
  let minSeq = context.visibleTranscriptMinSeq;
  for (const seq of liveSeqById.values()) {
    if (minSeq === undefined || seq < minSeq) minSeq = seq;
  }
  const seqs = new Map(context.anchorCausalSeqs);
  for (const [itemId, seq] of liveSeqById) {
    if (seqs.has(itemId) && seqs.get(itemId) !== seq) seqs.set(itemId, seq);
  }
  const protectedLive: string[] = [];
  const protectedSeen = new Set<string>();
  for (const card of state.deferred.values()) {
    const anchor = u7NonEmptyString(card.after_item_id);
    if (anchor !== null && liveSet.has(anchor) && !protectedSeen.has(anchor)) {
      protectedSeen.add(anchor);
      protectedLive.push(anchor);
    }
  }
  let selectedLive: string[];
  if (liveIds.length <= limit) {
    selectedLive = liveIds;
  } else {
    const chosen = new Set<string>();
    for (const id of protectedLive) {
      if (chosen.size >= limit) break;
      chosen.add(id);
    }
    for (let index = liveIds.length - 1; index >= 0 && chosen.size < limit; index--) {
      chosen.add(liveIds[index]!);
    }
    selectedLive = liveIds.filter((id) => chosen.has(id));
  }
  const historical = context.visibleItemIds.filter((id) => !liveSet.has(id));
  const room = Math.max(0, limit - selectedLive.length);
  const keptHistorical = room > 0 ? historical.slice(Math.max(0, historical.length - room)) : [];
  const nextOrder = [...keptHistorical, ...selectedLive];
  const oldOrder = [...context.visibleItemIds];
  const ordered = u7SameStringSet(oldOrder, nextOrder)
    ? (oldOrder.length ? oldOrder : nextOrder)
    : nextOrder;
  const pending = earlierHistoryPending === undefined ? context.earlierHistoryPending : Boolean(earlierHistoryPending);
  const survivingTurnIds = new Set<string>();
  for (const turnId of context.survivingTurnIds ?? []) {
    if (!context.removedItemIds.has(turnId) && !context.removedTurnIds.has(turnId)) survivingTurnIds.add(turnId);
  }
  for (const item of snapshot) {
    if (!context.removedItemIds.has(item.id) && !context.removedTurnIds.has(item.id)) survivingTurnIds.add(item.id);
    const turnId = u7NonEmptyString(item.turn_id);
    if (turnId !== null && !context.removedItemIds.has(turnId) && !context.removedTurnIds.has(turnId)) {
      survivingTurnIds.add(turnId);
    }
  }
  const nextRaw: U7RewindContext = {
    toTurn: context.toTurn,
    anchorCausalSeqs: seqs,
    visibleItemIds: ordered,
    removedItemIds: new Set(context.removedItemIds),
    removedTurnIds: new Set(context.removedTurnIds),
    retiredCardIds: new Set(context.retiredCardIds),
    removedItemIdsTruncated: context.removedItemIdsTruncated,
    removedTurnIdsTruncated: context.removedTurnIdsTruncated,
    retiredCardIdsTruncated: context.retiredCardIdsTruncated,
    survivingTurnIds,
    earlierHistoryPending: pending,
    replacementCards: context.replacementCards,
  };
  if (minSeq !== undefined) nextRaw.visibleTranscriptMinSeq = minSeq;
  const next = u7BoundRewind(nextRaw, limit, u7CardTurnProofPriority(state));
  state.rewind = next;
  u7ReconcileDeferred(state);
  return next;
}

function u7ReconcileTranscriptChange(state: U7State, earlierHistoryPending?: boolean): void {
  if (state.rewind !== undefined && !state.beforeClear) {
    u7ExtendRewindWindow(state, earlierHistoryPending);
  }
}

/** Classify one received or paged feed card against the active branch-rewind context. */
export function u7DeliverFeedCard(state: U7State, card: U7FeedCard): void {
  if (u7CardCausalSeq(card, state.transcript, state.resolved, state.settled, state.clearFloor) < state.clearFloor) return;
  if (state.rewind !== undefined) {
    const verdict = u7RewindVerdict(card, state.rewind, state.anchorLimit);
    if (verdict === "retire") {
      state.deferred.delete(card.id);
      return;
    }
    if (verdict === "defer") {
      if (!state.received.has(card.id) && !state.deferred.has(card.id)) state.deferred.set(card.id, card);
      return;
    }
    state.deferred.delete(card.id);
  } else {
    state.deferred.delete(card.id);
  }
  if (!state.received.has(card.id)) state.received.set(card.id, card);
}

function pruneAcceptedEchoes(state: U7State): void {
  const active = new Set([...state.optimistic.values()].map((bubble) => bubble.echo_of));
  for (const id of [...state.accepted]) if (!active.has(id)) state.accepted.delete(id);
}

/** Apply one contract event to the state, mirroring the shared cross-client U7 reference model. */
export function applyU7Event(state: U7State, event: U7Event, where: string = event.type): U7State {
  switch (event.type) {
    case "hub_emits_feed": {
      const card = event.card;
      if (state.hubLog.has(card.id) || state.received.has(card.id) || state.inboxFeed.has(card.id)) {
        defect(state, `${where}: duplicate hub feed emission ${card.id}`);
        return state;
      }
      if (state.missedFeed.has(card.id)) {
        defect(state, `${where}: duplicate hub feed emission ${card.id}`);
        return state;
      }
      state.hubLog.set(card.id, card);
      (state.connected ? state.inboxFeed : state.missedFeed).add(card.id);
      return state;
    }
    case "node_emits_user_item":
    case "node_emits_assistant_item": {
      const item = event.item;
      const expectedRole = event.type === "node_emits_user_item" ? "user" : "assistant";
      if (item.role !== expectedRole) {
        defect(state, `${where}: ${event.type} item ${item.id} has role ${item.role}`);
        return state;
      }
      if (state.nodeLog.has(item.id) || state.transcript.has(item.id) || state.inboxItems.has(item.id)) {
        defect(state, `${where}: duplicate node item emission ${item.id}`);
        return state;
      }
      if (state.missedItems.has(item.id)) {
        defect(state, `${where}: duplicate node item emission ${item.id}`);
        return state;
      }
      state.nodeLog.set(item.id, item);
      (state.connected ? state.inboxItems : state.missedItems).add(item.id);
      return state;
    }
    case "deliver_ws_feed": {
      const cardId = event.id;
      if (state.inboxFeed.has(cardId)) {
        state.inboxFeed.delete(cardId);
      } else if (state.received.has(cardId)) {
        return state;
      } else {
        defect(state, `${where}: deliver_ws_feed ${cardId} is not in flight or received`);
        return state;
      }
      const card = state.hubLog.get(cardId) ?? state.received.get(cardId);
      if (card === undefined) {
        defect(state, `${where}: deliver_ws_feed ${cardId} has no card record`);
        return state;
      }
      u7DeliverFeedCard(state, card);
      return state;
    }
    case "deliver_ws_item": {
      const itemId = event.id;
      if (state.inboxItems.has(itemId)) {
        state.inboxItems.delete(itemId);
      } else if (state.transcript.has(itemId)) {
        return state;
      } else {
        defect(state, `${where}: deliver_ws_item ${itemId} is not in flight or visible`);
        return state;
      }
      const item = state.nodeLog.get(itemId) ?? state.transcript.get(itemId);
      if (item === undefined) {
        defect(state, `${where}: deliver_ws_item ${itemId} has no item record`);
        return state;
      }
      if (u7ItemCausalSeq(item) >= state.clearFloor && !state.transcript.has(itemId)) state.transcript.set(itemId, item);
      u7ReconcileTranscriptChange(state);
      return state;
    }
    case "disconnect": {
      if (!state.connected) defect(state, `${where}: disconnect while already disconnected`);
      state.connected = false;
      return state;
    }
    case "reconnect": {
      if (state.connected) defect(state, `${where}: reconnect while already connected`);
      state.connected = true;
      return state;
    }
    case "catch_up_feed": {
      if (!state.connected) {
        defect(state, `${where}: catch_up_feed while disconnected`);
        return state;
      }
      const ids = [...event.ids];
      if (!sameStringSet(ids, sortedKeys(state.hubLog.keys()))) {
        defect(state, `${where}: non-resume catch_up_feed ids ${JSON.stringify([...ids].sort())} != hub log ${JSON.stringify(sortedKeys(state.hubLog.keys()))}`);
      }
      for (const cardId of ids) {
        const card = state.hubLog.get(cardId);
        if (card === undefined) {
          defect(state, `${where}: catch_up_feed unknown card ${cardId}`);
          continue;
        }
        state.missedFeed.delete(cardId);
        u7DeliverFeedCard(state, card);
      }
      return state;
    }
    case "catch_up_items": {
      if (!state.connected) {
        defect(state, `${where}: catch_up_items while disconnected`);
        return state;
      }
      const ids = [...event.ids];
      if (!sameStringSet(ids, sortedKeys(state.nodeLog.keys()))) {
        defect(state, `${where}: non-resume catch_up_items ids ${JSON.stringify([...ids].sort())} != node log ${JSON.stringify(sortedKeys(state.nodeLog.keys()))}`);
      }
      for (const itemId of ids) {
        const item = state.nodeLog.get(itemId);
        if (item === undefined) {
          defect(state, `${where}: catch_up_items unknown item ${itemId}`);
          continue;
        }
        state.missedItems.delete(itemId);
        if (u7ItemCausalSeq(item) < state.clearFloor) continue;
        if (!state.transcript.has(itemId)) state.transcript.set(itemId, item);
        u7ReconcileTranscriptChange(state);
      }
      return state;
    }
    case "prepend_transcript_page": {
      for (const item of event.items) {
        if (u7ItemCausalSeq(item) < state.clearFloor) continue;
        if (!state.transcript.has(item.id)) state.transcript.set(item.id, item);
      }
      u7ReconcileTranscriptChange(state, event.earlier_history_pending);
      return state;
    }
    case "prepend_feed_page": {
      for (const card of event.cards) {
        u7DeliverFeedCard(state, card);
      }
      return state;
    }
    case "deliver_optimistic_bubble": {
      const bubble = event.bubble;
      if (state.optimistic.has(bubble.id) || state.transcript.has(bubble.echo_of)) {
        defect(state, `${where}: duplicate or already-echoed optimistic bubble ${bubble.id}`);
        return state;
      }
      if (u7ItemCausalSeq(bubble) < state.clearFloor) return state;
      state.optimistic.set(bubble.id, bubble);
      return state;
    }
    case "user_send_accepted": {
      const matches = [...state.optimistic.values()].filter((bubble) => bubble.echo_of === event.id);
      if (matches.length === 0) {
        defect(state, `${where}: user_send_accepted ${event.id} has no optimistic bubble`);
        return state;
      }
      state.accepted.add(event.id);
      return state;
    }
    case "echo_user_item": {
      const item = event.item;
      if (item.role !== "user") {
        defect(state, `${where}: echo_user_item ${item.id} is not a user item`);
        return state;
      }
      if (!state.accepted.has(item.id)) defect(state, `${where}: echo_user_item ${item.id} arrived before user_send_accepted`);
      for (const bubbleId of [...state.optimistic.keys()]) {
        if (state.optimistic.get(bubbleId)?.echo_of === item.id) state.optimistic.delete(bubbleId);
      }
      state.accepted.delete(item.id);
      if (u7ItemCausalSeq(item) >= state.clearFloor && !state.transcript.has(item.id)) state.transcript.set(item.id, item);
      u7ReconcileTranscriptChange(state);
      return state;
    }
    case "resolve_anchor": {
      const cardId = event.id;
      const card = state.received.get(cardId);
      if (card === undefined) {
        defect(state, `${where}: resolve_anchor ${cardId} is not received`);
        return state;
      }
      if (!state.hubCausal) {
        defect(state, `${where}: resolve_anchor ${cardId} on a legacy hub without causal fields`);
        return state;
      }
      const anchorId = u7NonEmptyString(card.after_item_id);
      if (anchorId === null || !state.transcript.has(anchorId)) {
        defect(state, `${where}: resolve_anchor ${cardId} anchor ${anchorId === null ? "null" : `'${anchorId}'`} is not visible`);
        return state;
      }
      if (state.settled.has(cardId)) {
        defect(state, `${where}: resolve_anchor ${cardId} already settled`);
        return state;
      }
      state.resolved.add(cardId);
      return state;
    }
    case "settle_fallback": {
      const cardId = event.id;
      const card = state.received.get(cardId);
      if (card === undefined) {
        defect(state, `${where}: settle_fallback ${cardId} is not received`);
        return state;
      }
      if (state.resolved.has(cardId)) {
        defect(state, `${where}: settle_fallback ${cardId} already resolved`);
        return state;
      }
      state.settled.add(cardId);
      return state;
    }
    case "clear_floor": {
      const seq = event.seq;
      if (seq <= state.clearFloor) defect(state, `${where}: clear_floor seq ${seq} does not advance ${state.clearFloor}`);
      state.clearFloor = Math.max(state.clearFloor, seq);
      const floor = state.clearFloor;
      const dropCards = [...state.received.keys()].filter((cardId) => {
        const card = state.received.get(cardId)!;
        return u7CardCausalSeq(card, state.transcript, state.resolved, state.settled, floor) < floor;
      });
      // Evaluate every effective causal sequence before mutating transcript/optimistic so anchored cards inherit
      // their visible anchor's effective causal sequence and settled fallback uses the pre-clip user set.
      const keepInboxFeed = new Set([...state.inboxFeed].filter((cardId) => {
        const card = state.hubLog.get(cardId);
        return card !== undefined && u7CardCausalSeq(card, state.transcript, state.resolved, state.settled, floor) >= floor;
      }));
      const keepMissedFeed = new Set([...state.missedFeed].filter((cardId) => {
        const card = state.hubLog.get(cardId);
        return card !== undefined && u7CardCausalSeq(card, state.transcript, state.resolved, state.settled, floor) >= floor;
      }));
      const keepInboxItems = new Set([...state.inboxItems].filter((itemId) => {
        const item = state.nodeLog.get(itemId);
        return item !== undefined && u7ItemCausalSeq(item) >= floor;
      }));
      const keepMissedItems = new Set([...state.missedItems].filter((itemId) => {
        const item = state.nodeLog.get(itemId);
        return item !== undefined && u7ItemCausalSeq(item) >= floor;
      }));
      for (const cardId of dropCards) {
        state.received.delete(cardId);
        state.resolved.delete(cardId);
        state.settled.delete(cardId);
      }
      for (const [itemId, item] of [...state.transcript]) {
        if (u7ItemCausalSeq(item) < floor) state.transcript.delete(itemId);
      }
      for (const [bubbleId, bubble] of [...state.optimistic]) {
        if (u7ItemCausalSeq(bubble) < floor) state.optimistic.delete(bubbleId);
      }
      pruneAcceptedEchoes(state);
      state.inboxFeed = keepInboxFeed;
      state.missedFeed = keepMissedFeed;
      state.inboxItems = keepInboxItems;
      state.missedItems = keepMissedItems;
      state.rewind = undefined;
      state.deferred.clear();
      return state;
    }
    case "branch_rewind": {
      const toTurn = event.to_turn;
      state.rewritten = true;
      const previous = state.rewind;
      const removedItems = new Set([...state.transcript.values()].filter((item) => u7ItemCausalSeq(item) > toTurn).map((item) => item.id));
      const removedLogItems = new Set([...state.nodeLog.values()].filter((item) => u7ItemCausalSeq(item) > toTurn).map((item) => item.id));
      const retractedItems = new Set([...removedItems, ...removedLogItems]);
      const anchorCausalSeqs = new Map<string, number>();
      for (const item of state.transcript.values()) anchorCausalSeqs.set(item.id, u7ItemCausalSeq(item));
      const removedTurnIds = new Set<string>(retractedItems);
      for (const itemId of retractedItems) {
        const item = state.transcript.get(itemId) ?? state.nodeLog.get(itemId);
        const turnId = item ? u7NonEmptyString(item.turn_id) : null;
        if (turnId !== null) removedTurnIds.add(turnId);
      }
      const replacementItems = event.replacement.items;
      const replacementCards = [...event.replacement.cards];
      const replacementIds = new Set(replacementCards.map((card) => card.id));
      const removedItemIds = new Set(previous ? previous.removedItemIds : []);
      for (const id of retractedItems) removedItemIds.add(id);
      const allRemovedTurnIds = new Set(previous ? previous.removedTurnIds : []);
      for (const id of removedTurnIds) allRemovedTurnIds.add(id);
      const retiredCardIds = new Set(previous ? previous.retiredCardIds : []);
      for (const id of replacementIds) retiredCardIds.delete(id);
      for (const [itemId, item] of [...state.transcript]) {
        if (retractedItems.has(itemId) || u7ItemCausalSeq(item) > toTurn) state.transcript.delete(itemId);
      }
      for (const [itemId, item] of [...state.nodeLog]) {
        if (retractedItems.has(itemId) || u7ItemCausalSeq(item) > toTurn) state.nodeLog.delete(itemId);
      }
      for (const [bubbleId, bubble] of [...state.optimistic]) {
        if (u7ItemCausalSeq(bubble) > toTurn) state.optimistic.delete(bubbleId);
      }
      pruneAcceptedEchoes(state);
      for (const item of replacementItems) {
        state.nodeLog.set(item.id, item);
        if (u7ItemCausalSeq(item) >= state.clearFloor) state.transcript.set(item.id, item);
        else state.transcript.delete(item.id);
      }
      const postSnapshot = u7TranscriptSnapshot(state);
      let visibleIds = postSnapshot.map((item) => item.id);
      if (visibleIds.length > state.anchorLimit) visibleIds = visibleIds.slice(visibleIds.length - state.anchorLimit);
      const minSeqs = postSnapshot.map((item) => u7ItemCausalSeq(item)).filter((seq) => seq > 0);
      const visibleMin = minSeqs.length ? Math.min(...minSeqs) : previous?.visibleTranscriptMinSeq;
      const survivingTurnIds = new Set<string>();
      for (const item of postSnapshot) {
        if (!allRemovedTurnIds.has(item.id) && !removedItemIds.has(item.id)) survivingTurnIds.add(item.id);
        const turnId = u7NonEmptyString(item.turn_id);
        if (turnId !== null && !allRemovedTurnIds.has(turnId) && !removedItemIds.has(turnId)) {
          survivingTurnIds.add(turnId);
        }
      }
      const rawContext: U7RewindContext = {
        toTurn,
        anchorCausalSeqs,
        visibleItemIds: visibleIds,
        removedItemIds,
        removedTurnIds: allRemovedTurnIds,
        retiredCardIds,
        removedItemIdsTruncated: Boolean(previous?.removedItemIdsTruncated),
        removedTurnIdsTruncated: Boolean(previous?.removedTurnIdsTruncated),
        retiredCardIdsTruncated: Boolean(previous?.retiredCardIdsTruncated),
        survivingTurnIds,
        earlierHistoryPending: Boolean(event.earlier_history_pending),
        replacementCards,
      };
      if (visibleMin !== undefined) rawContext.visibleTranscriptMinSeq = visibleMin;
      const context = rawContext;
      const newlyRetired = new Set<string>();
      const newReceived = new Map<string, U7FeedCard>();
      const newDeferred = new Map(state.deferred);
      for (const [cardId, card] of state.received) {
        if (replacementIds.has(cardId)) continue;
        const verdict = u7RewindVerdict(card, context, state.anchorLimit);
        if (verdict === "retire") {
          newlyRetired.add(cardId);
          state.resolved.delete(cardId);
          state.settled.delete(cardId);
        } else if (verdict === "defer") {
          newDeferred.set(cardId, card);
          state.resolved.delete(cardId);
          state.settled.delete(cardId);
        } else {
          newReceived.set(cardId, card);
        }
      }
      for (const [cardId, card] of state.deferred) {
        const verdict = u7RewindVerdict(card, context, state.anchorLimit);
        if (verdict === "retire") {
          newlyRetired.add(cardId);
        } else if (verdict === "keep") {
          newReceived.set(cardId, card);
          const anchorId = u7NonEmptyString(card.after_item_id);
          if (state.hubCausal && anchorId !== null && state.transcript.has(anchorId)) {
            state.resolved.add(cardId);
            state.settled.delete(cardId);
          }
        } else if (!newReceived.has(cardId)) {
          newDeferred.set(cardId, card);
        }
      }
      const newHubLog = new Map<string, U7FeedCard>();
      for (const [cardId, card] of state.hubLog) {
        if (replacementIds.has(cardId)) continue;
        const verdict = u7RewindVerdict(card, context, state.anchorLimit);
        if (verdict === "retire") {
          newlyRetired.add(cardId);
          continue;
        }
        newHubLog.set(cardId, card);
      }
      const fullContext: U7RewindContext = {
        ...context,
        retiredCardIds: new Set([...context.retiredCardIds, ...newlyRetired]),
      };
      if (u7RetractionEvidenceIncomplete(fullContext, state.anchorLimit)) {
        const proof = new Set(fullContext.survivingTurnIds ?? []);
        for (const id of fullContext.visibleItemIds) {
          if (!fullContext.removedItemIds.has(id) && !fullContext.removedTurnIds.has(id)) proof.add(id);
        }
        fullContext.survivingTurnIds = proof;
      }
      const priority = new Set<string>();
      for (const card of [...newReceived.values(), ...newDeferred.values(), ...replacementCards]) {
        const turnId = u7NonEmptyString(card.turn_id);
        if (turnId !== null) priority.add(turnId);
      }
      const boundedContext = u7BoundRewind(fullContext, state.anchorLimit, priority);
      state.rewind = boundedContext;
      state.hubLog = newHubLog;
      state.received = newReceived;
      state.deferred = new Map([...newDeferred].filter(([cardId]) => !boundedContext.retiredCardIds.has(cardId)));
      for (const card of replacementCards) {
        state.resolved.delete(card.id);
        state.settled.delete(card.id);
        state.hubLog.set(card.id, card);
        if (u7CardCausalSeq(card, state.transcript, state.resolved, state.settled, state.clearFloor) < state.clearFloor) {
          state.received.delete(card.id);
          state.deferred.delete(card.id);
          continue;
        }
        state.received.set(card.id, card);
        const anchorId = u7NonEmptyString(card.after_item_id);
        if (state.hubCausal && anchorId !== null && state.transcript.has(anchorId)) state.resolved.add(card.id);
      }
      for (const cardId of [...state.resolved]) if (!state.received.has(cardId)) state.resolved.delete(cardId);
      for (const cardId of [...state.settled]) if (!state.received.has(cardId)) state.settled.delete(cardId);
      for (const cardId of [...state.inboxFeed]) {
        const card = state.hubLog.get(cardId);
        if (card === undefined || u7RewindVerdict(card, fullContext, state.anchorLimit) === "retire") state.inboxFeed.delete(cardId);
      }
      for (const cardId of [...state.missedFeed]) {
        const card = state.hubLog.get(cardId);
        if (card === undefined || u7RewindVerdict(card, fullContext, state.anchorLimit) === "retire") state.missedFeed.delete(cardId);
      }
      for (const itemId of [...state.inboxItems]) {
        const item = state.nodeLog.get(itemId);
        if (item === undefined || u7ItemCausalSeq(item) > toTurn) state.inboxItems.delete(itemId);
      }
      for (const itemId of [...state.missedItems]) {
        const item = state.nodeLog.get(itemId);
        if (item === undefined || u7ItemCausalSeq(item) > toTurn) state.missedItems.delete(itemId);
      }
      return state;
    }
    case "enter_before_clear": {
      if (state.beforeClear) defect(state, `${where}: enter_before_clear while already in the before-clear view`);
      state.beforeClear = true;
      return state;
    }
    case "leave_before_clear": {
      if (!state.beforeClear) defect(state, `${where}: leave_before_clear while not in the before-clear view`);
      state.beforeClear = false;
      u7ReconcileTranscriptChange(state, event.earlier_history_pending);
      return state;
    }
    case "scope_switch": {
      if (!["mount", "remount", "conversation_switch", "leave_before_clear"].includes(event.reason)) {
        defect(state, `${where}: unknown scope_switch reason ${String(event.reason)}`);
        return state;
      }
      if (event.items !== undefined) {
        state.transcript = new Map();
        for (const item of event.items) {
          if (u7ItemCausalSeq(item) < state.clearFloor) continue;
          state.transcript.set(item.id, item);
        }
      }
      if (event.reason === "leave_before_clear") state.beforeClear = false;
      else if (event.before_clear !== undefined) state.beforeClear = Boolean(event.before_clear);
      u7ReconcileTranscriptChange(state, event.earlier_history_pending);
      return state;
    }
    case "trim_transcript_prefix": {
      for (const itemId of event.remove_ids) state.transcript.delete(itemId);
      for (const item of event.add_items ?? []) {
        if (u7ItemCausalSeq(item) < state.clearFloor) continue;
        state.transcript.set(item.id, item);
      }
      u7ReconcileTranscriptChange(state, event.earlier_history_pending);
      return state;
    }
    case "render_timeline":
      return state;
    default:
      defect(state, `${where}: unknown event type`);
      return state;
  }
}

export interface U7ProjectedEntry extends U7TimestampFields {
  id: string;
  role: "user" | "assistant" | "optimistic";
  turn?: number | null;
  causal_seq?: U7CausalValue;
  /** Other transcript item ids covered by this entry (for example a Web exchange segment), mapped to their effective causal sequence. */
  anchors?: Readonly<Record<string, number>>;
}

export interface U7ProjectedCard extends U7FeedCard {
  id: string;
}

export interface U7ProjectInput {
  hubCausal: boolean;
  transcript: readonly U7ProjectedEntry[];
  cards: readonly U7ProjectedCard[];
  optimistic?: readonly U7OptimisticBubble[];
  clearFloor?: number;
  resolved?: ReadonlySet<string>;
  settled?: ReadonlySet<string>;
}

export interface U7ProjectResult {
  order: string[];
  held: string[];
  clipped: string[];
  effectiveCausalSeq: Map<string, number>;
}

interface U7OrderCandidate extends U7TimestampFields {
  id: string;
  roleRank: 0 | 1 | 2;
  causalSeq: number;
}

/** Build the item-id to transcript-entry anchor index with each anchor item's effective causal sequence. */
export function u7BuildAnchorIndex(entries: readonly U7ProjectedEntry[]): Map<string, { entryId: string; causalSeq: number }> {
  const index = new Map<string, { entryId: string; causalSeq: number }>();
  for (const entry of entries) {
    const entrySeq = u7EffectiveCausalSeq(entry);
    if (!index.has(entry.id)) index.set(entry.id, { entryId: entry.id, causalSeq: entrySeq });
    if (entry.anchors) {
      for (const [itemId, causalSeq] of Object.entries(entry.anchors)) {
        if (!index.has(itemId)) index.set(itemId, { entryId: entry.id, causalSeq });
      }
    }
  }
  return index;
}

function compareCausal(a: U7OrderCandidate, b: U7OrderCandidate): number {
  if (a.causalSeq !== b.causalSeq) return a.causalSeq - b.causalSeq;
  if (a.roleRank !== b.roleRank) return a.roleRank - b.roleRank;
  return u7CompareTime(a, b);
}

function compareWallClock(a: U7OrderCandidate, b: U7OrderCandidate): number {
  return u7CompareTime(a, b);
}

/** Single U7 ordering key comparator: causal tuple in a causal hub, unified time key for legacy hubs. */
export function u7CompareEntries(
  a: U7OrderCandidate,
  b: U7OrderCandidate,
  hubCausal: boolean,
): number {
  return hubCausal ? compareCausal(a, b) : compareWallClock(a, b);
}

/** Project the visible inline timeline ids for the given transcript, feed cards and optimistic bubbles. */
export function u7ProjectEntries(input: U7ProjectInput): U7ProjectResult {
  const clearFloor = input.clearFloor ?? 0;
  const visibleTranscript = input.transcript.filter((entry) => u7EffectiveCausalSeq(entry) >= clearFloor);
  const anchors = u7BuildAnchorIndex(visibleTranscript);
  const maxUserSeq = (): number => {
    let max = 0;
    for (const entry of input.transcript) {
      if (entry.role !== "user") continue;
      const seq = u7EffectiveCausalSeq(entry);
      if (seq >= clearFloor && seq > max) max = seq;
    }
    return max;
  };
  const resolved = new Set(input.resolved ?? []);
  const settled = new Set(input.settled ?? []);
  const candidates: U7OrderCandidate[] = [];
  const effectiveCausalSeq = new Map<string, number>();
  const clipped: string[] = [];

  for (const entry of input.transcript) {
    const causal = u7EffectiveCausalSeq(entry);
    if (causal < clearFloor) {
      clipped.push(entry.id);
      continue;
    }
    effectiveCausalSeq.set(entry.id, causal);
    candidates.push({
      id: entry.id,
      roleRank: entry.role === "user" ? 0 : 1,
      causalSeq: causal,
      at_ns: entry.at_ns,
      at_ms: entry.at_ms,
      at: entry.at,
    });
  }
  for (const bubble of input.optimistic ?? []) {
    const causal = u7EffectiveCausalSeq(bubble);
    if (causal < clearFloor) {
      clipped.push(bubble.id);
      continue;
    }
    effectiveCausalSeq.set(bubble.id, causal);
    candidates.push({
      id: bubble.id,
      roleRank: 0,
      causalSeq: causal,
      at_ns: bubble.at_ns,
      at_ms: bubble.at_ms,
      at: bubble.at,
    });
  }

  const cardById = new Map(input.cards.map((card) => [card.id, card]));
  const anchorSeqFor = (card: U7FeedCard): number => {
    const anchorId = u7NonEmptyString(card.after_item_id);
    if (anchorId !== null) {
      const target = anchors.get(anchorId);
      if (target !== undefined) return target.causalSeq;
    }
    return u7PositiveInt(card.causal_seq) ?? 0;
  };
  if (input.hubCausal) {
    for (const cardId of [...resolved].sort()) {
      const card = cardById.get(cardId);
      if (card === undefined) continue;
      const causal = anchorSeqFor(card);
      effectiveCausalSeq.set(cardId, causal);
      if (causal < clearFloor) {
        clipped.push(cardId);
        continue;
      }
      candidates.push({ id: cardId, roleRank: 2, causalSeq: causal, at_ns: card.at_ns, at_ms: card.at_ms, at: card.at });
    }
    const maxUser = maxUserSeq();
    for (const cardId of [...settled].sort()) {
      const card = cardById.get(cardId);
      if (card === undefined) continue;
      const causal = resolved.has(cardId) ? anchorSeqFor(card) : maxUser;
      effectiveCausalSeq.set(cardId, causal);
      if (causal < clearFloor) {
        clipped.push(cardId);
        continue;
      }
      candidates.push({ id: cardId, roleRank: 2, causalSeq: causal, at_ns: card.at_ns, at_ms: card.at_ms, at: card.at });
    }
  } else {
    for (const cardId of [...cardById.keys()].sort()) {
      const card = cardById.get(cardId)!;
      const causal = anchorSeqFor(card);
      effectiveCausalSeq.set(cardId, causal);
      if (causal < clearFloor) {
        clipped.push(cardId);
        continue;
      }
      candidates.push({ id: cardId, roleRank: 0, causalSeq: causal, at_ns: card.at_ns, at_ms: card.at_ms, at: card.at });
    }
  }

  candidates.sort((a, b) => u7CompareEntries(a, b, input.hubCausal));
  const order = candidates.map((entry) => entry.id);
  const held = input.hubCausal
    ? [...cardById.keys()].filter((id) => !resolved.has(id) && !settled.has(id)).sort()
    : [];
  return { order, held, clipped, effectiveCausalSeq };
}

/** Render the inline timeline ids in single causal (or legacy wall-clock) order. */
export function renderU7Timeline(state: U7State): string[] {
  const transcript: U7ProjectedEntry[] = [...state.transcript.values()].map((item) => ({
    id: item.id,
    role: item.role,
    turn: item.turn,
    causal_seq: item.causal_seq,
    at_ns: item.at_ns,
    at_ms: item.at_ms,
    at: item.at,
    anchors: { [item.id]: u7ItemCausalSeq(item) },
  }));
  const cards: U7ProjectedCard[] = [...state.received.values()];
  return u7ProjectEntries({
    hubCausal: state.hubCausal,
    transcript,
    cards,
    optimistic: [...state.optimistic.values()],
    clearFloor: state.clearFloor,
    resolved: state.resolved,
    settled: state.settled,
  }).order;
}

/**
 * State invariants from the shared U7 contract, used by property runs and diagnostics. `placedAfter` tracks resolved
 * card/anchor placements that may not regress before an authoritative rewrite.
 */
export function u7CheckInvariants(
  state: U7State,
  renderedIds: readonly string[],
  placedAfter: Set<[string, string]> = new Set(),
): string[] {
  const errors: string[] = [];
  for (const cardId of state.resolved) {
    if (state.settled.has(cardId)) errors.push(`resolved and settled overlap: ${cardId}`);
  }
  if (new Set(renderedIds).size !== renderedIds.length) errors.push(`duplicate inline ids in ${JSON.stringify(renderedIds)}`);
  const index = new Map(renderedIds.map((id, position) => [id, position]));
  for (const bubble of state.optimistic.values()) {
    if (index.has(bubble.id) && index.has(bubble.echo_of)) errors.push(`optimistic bubble ${bubble.id} rendered with echo ${bubble.echo_of}`);
  }
  const activeEchoes = new Set([...state.optimistic.values()].map((bubble) => bubble.echo_of));
  for (const echo of state.accepted) {
    if (!activeEchoes.has(echo)) errors.push(`accepted optimistic sends without an active bubble: ${echo}`);
  }
  for (const cardId of state.resolved) {
    const card = state.received.get(cardId);
    if (card === undefined) {
      errors.push(`resolved card ${cardId} is not received`);
      continue;
    }
    const anchorId = u7NonEmptyString(card.after_item_id);
    if (anchorId === null || !state.transcript.has(anchorId)) {
      errors.push(`resolved card ${cardId} has no visible anchor ${anchorId === null ? "null" : anchorId}`);
      continue;
    }
    const cardPos = index.get(cardId);
    const anchorPos = index.get(anchorId);
    if (cardPos === undefined || anchorPos === undefined) {
      errors.push(`resolved card ${cardId} or anchor ${anchorId} is not rendered`);
      continue;
    }
    if (anchorPos > cardPos) errors.push(`resolved card ${cardId} sorts before its anchor ${anchorId}`);
    const anchorSeq = u7ItemCausalSeq(state.transcript.get(anchorId)!);
    const nextUsers = [...state.transcript.values()]
      .filter((item) => item.role === "user" && u7ItemCausalSeq(item) > anchorSeq && index.has(item.id))
      .sort((a, b) => u7ItemCausalSeq(a) - u7ItemCausalSeq(b) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
    const next = nextUsers[0];
    if (next && cardPos > index.get(next.id)!) errors.push(`resolved card ${cardId} sorts after next user ${next.id}`);
  }
  for (const cardId of state.settled) {
    if (!state.received.has(cardId)) {
      errors.push(`settled card ${cardId} is not received`);
      continue;
    }
    const cardPos = index.get(cardId);
    if (cardPos === undefined) {
      errors.push(`settled card ${cardId} is not rendered`);
      continue;
    }
    for (const item of state.transcript.values()) {
      if (item.role === "user" && u7ItemCausalSeq(item) >= state.clearFloor && index.has(item.id) && index.get(item.id)! > cardPos) {
        errors.push(`settled fallback ${cardId} sorts before known user ${item.id}`);
      }
    }
  }
  if (!state.rewritten) {
    for (const [cardId, anchorId] of placedAfter) {
      if (index.has(cardId) && index.has(anchorId) && index.get(anchorId)! > index.get(cardId)!) {
        errors.push(`card ${cardId} jumped before ${anchorId} without a rewrite`);
      }
    }
  }
  for (const entryId of renderedIds) {
    const item = state.transcript.get(entryId);
    const bubble = state.optimistic.get(entryId);
    const card = state.received.get(entryId);
    const record = item ?? bubble ?? card;
    if (record === undefined) {
      errors.push(`rendered entry ${entryId} has no source record`);
      continue;
    }
    const seq = item !== undefined || bubble !== undefined
      ? u7ItemCausalSeq(record)
      : u7CardCausalSeq(card!, state.transcript, state.resolved, state.settled, state.clearFloor);
    if (seq < state.clearFloor) errors.push(`rendered entry ${entryId} is below clear floor ${state.clearFloor}`);
  }
  for (const card of state.received.values()) {
    if (u7CardCausalSeq(card, state.transcript, state.resolved, state.settled, state.clearFloor) < state.clearFloor) {
      errors.push(`received card ${card.id} is below clear floor ${state.clearFloor}`);
    }
  }
  for (const item of state.transcript.values()) {
    if (u7ItemCausalSeq(item) < state.clearFloor) errors.push(`visible item ${item.id} is below clear floor ${state.clearFloor}`);
  }
  for (const bubble of state.optimistic.values()) {
    if (u7ItemCausalSeq(bubble) < state.clearFloor) errors.push(`optimistic bubble ${bubble.id} is below clear floor ${state.clearFloor}`);
  }
  for (const cardId of state.deferred.keys()) {
    if (state.received.has(cardId)) errors.push(`card both active and deferred: ${cardId}`);
    if (state.resolved.has(cardId) || state.settled.has(cardId)) errors.push(`deferred card resolved/settled: ${cardId}`);
    if (index.has(cardId)) errors.push(`deferred card ${cardId} is rendered inline`);
  }
  if (state.rewind !== undefined) {
    const rewind = state.rewind;
    const limit = state.anchorLimit;
    if (rewind.visibleItemIds.length > limit) {
      errors.push(`rewind anchor window ${rewind.visibleItemIds.length} exceeds bound ${limit}`);
    }
    if (rewind.anchorCausalSeqs.size > limit) {
      errors.push(`rewind anchor causal seqs ${rewind.anchorCausalSeqs.size} exceeds bound ${limit}`);
    }
    for (const [label, values] of [
      ["removed_item_ids", rewind.removedItemIds],
      ["removed_turn_ids", rewind.removedTurnIds],
      ["retired_card_ids", rewind.retiredCardIds],
      ["surviving_turn_ids", rewind.survivingTurnIds ?? new Set<string>()],
    ] as const) {
      if (values.size > limit) errors.push(`rewind ${label} ${values.size} exceeds bound ${limit}`);
    }
    for (const id of rewind.survivingTurnIds ?? []) {
      if (rewind.removedItemIds.has(id) || rewind.removedTurnIds.has(id)) {
        errors.push(`rewind surviving_turn_ids contains removed id ${id}`);
      }
    }
    for (const cardId of rewind.retiredCardIds) {
      if (state.received.has(cardId) || state.deferred.has(cardId)) {
        errors.push(`retracted card resurrected: ${cardId}`);
      }
      if (index.has(cardId)) errors.push(`retracted card ${cardId} rendered inline`);
    }
    if (!state.beforeClear) {
      for (const [cardId, card] of state.deferred) {
        const anchorId = u7NonEmptyString(card.after_item_id);
        if (anchorId !== null && state.transcript.has(anchorId)
            && u7RewindVerdict(card, rewind, state.anchorLimit) === "keep") {
          errors.push(`deferred card ${cardId} not promoted despite visible anchor ${anchorId}`);
        }
        const turnId = u7NonEmptyString(card.turn_id);
        if (anchorId === null && turnId !== null
            && (rewind.survivingTurnIds?.has(turnId) || rewind.visibleItemIds.includes(turnId))
            && u7RewindVerdict(card, rewind, state.anchorLimit) === "keep") {
          errors.push(`deferred turn-only card ${cardId} not promoted despite surviving turn ${turnId}`);
        }
      }
    }
  }
  for (const cardId of state.resolved) {
    const card = state.received.get(cardId);
    const anchorId = card ? u7NonEmptyString(card.after_item_id) : null;
    if (anchorId !== null && index.has(anchorId) && index.has(cardId) && index.get(anchorId)! < index.get(cardId)!) {
      placedAfter.add([cardId, anchorId]);
    }
  }
  return errors;
}
