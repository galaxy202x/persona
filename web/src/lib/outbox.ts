import { conversationDeleted, conversationKeyDeleted, onConversationDeleted } from "./conversation-deleted";
// Messages other pages send for a conversation ("Ask Persona" from "Knowledge", "Hand to AI" from the inbox, a new Persona conversation):
// the page moves to the conversation at once and the message shows there as a sending bubble until the transcript has
// it, as the app's outbox does (AppModel.sendNow / askPersona). A failed one stays with the reason, "Retry" and "Delete",
// where it was sent (placeFailed). The conversation's own composer keeps its local sending bubbles (ChatView); one of
// those that fails comes here (keepFailed), so its words stay in the chat and not in the box, as in the apps (#1122).
import { t } from "../i18n";
import { toast } from "../ui/atoms";
import { ApiError, credentialOwner, errorText, getToken, isEdgeAuthError, isWriteBlockedByCompat, onCredentialChange, sessionPath } from "./api";
import { recoverUnsentDraft, splitQuotes } from "./drafts";
import { BASE } from "./base";
import { conversationKey, pickedLauncher, pickedModel } from "./assistant-chat";
import { showLauncherNote } from "./assistant-start";
import { removeStoredValue, storedCredentials, storedValue, storeValue } from "./compatibility";
import { credentialEpoch } from "./credential-epoch";
import { activityOf, sessionCan, uuid } from "./format";
import { canResumeOnSend, resumeMessageBody } from "./stopped-resume";
import { getState, setOutbox, subscribe } from "./store";
import { apiOp, isTransient, OP_OFFLINE_MS, OP_RETRY_MS } from "./ops";
import { echoed, isEcho, type Seen, type Sent } from "./echo";
import { parseUserText, type ChatLine, type UserMessage } from "./turns";
import { isMeaningfulTime, MEANINGFUL_SINCE_MS } from "./times";
import type { Item, Session, UndeliveredMessage } from "./types";
import { beginMessageSend, messageDelivered, messageDeliveredWhileWorking, settleMessageEcho } from "./message-send";
import { assertDelivered, isKept, showKept, type KeptReply } from "./undelivered";
import { clearPayloadImages, deletePayloadImages, flushPayloadImages, readPayloadImages, savePayloadImages } from "./payload-images";
import { registerSignInPreserver } from "./sign-in-preservation";
import { credentialChangeTracker } from "./credential-change";

export interface OutboxImage {
  mime: string;
  data: string;
  original_path?: string;
}

export interface OutboxEntry {
  /** The client_msg_id: a retry sends the same one, so the hub takes it once. */
  id: string;
  /** It went in another way (the prompt that started a conversation), not with `id`: only its words find it. */
  wordsOnly?: boolean;
  /** The main Inbox handoff's server-added context refers to this item. */
  inboxItemId?: string;
  text: string;
  images: OutboxImage[];
  at: number;
  /** Acceptance starts the transcript grace without changing the send time used to match an untagged copy. */
  acceptedAt?: number;
  /** sent: the hub has it (or it started the conversation); the bubble waits for the transcript. */
  state: "sending" | "sent" | "failed";
  error?: string;
  /** The code its failed send was refused with (dialog_open: a dialog had the terminal, #7343). Kept across a reload
   *  (keepOutgoing); cleared once it is sent, retried or settled by a Check. */
  code?: string;
  dialog?: string;
  dialogMachine?: string;
  dialogSession?: string;
  /** The computer's input box holds text (input_draft): what "Clear and send" clears, when it can. */
  clearable?: string;
  /** The hub keeps this id's definite answer, so an ordinary Retry is another operation. */
  newId?: boolean;
  /** Its send ended with delivered "unknown" (no answer in the hub's time, the link dropped while it went): Check reads
   *  the same operation and refreshes the transcript, never another message POST. A reliable copy shows it as sent. */
  inDoubt?: boolean;
  /** The latest automatic check could not establish delivery, or that the model read it. The manual Check can try the
   *  same read again. */
  checkFailed?: true;
  /** Automatic background receipt polling stopped for this uncertain send (server reported a terminal unknown/timeout
   *  or the local backoff/age cap elapsed). Manual Check/Resend and transcript echoes still work. */
  autoCheckStopped?: true;
  /** Consecutive inconclusive automatic receipt checks for exponential backoff and max-attempt stopping. */
  autoCheckCount?: number;
  /** Earliest timestamp (ms) when automatic receipt polling may check this entry again. */
  nextAutoCheckAt?: number;
  /** Degraded after an accepted send went past SENT_GRACE_MS without a transcript echo: stays visible with
   *  Check, Copy, and explicit Resend until the transcript echoes it, the user clears it, or FAILED_RETENTION_MS expires. */
  unconfirmedEcho?: true;
  /** The last answered or failed read of its receipt: when it began (this page's clock) and whether the hub answered. */
  asked?: { at: number; ok: boolean };
  /** The hub's receipt says the computer took it. It can still be lost in the runtime's queue, so the bubble stays, in
   *  its place among the messages, until the transcript has it or the hub says the model read it. */
  delivered?: true;
  /** The owner took it back or stopped it before the model read it, as the hub says. A read can still show later. */
  cancelled?: true;
  /** When the hub took it, by the hub's own clock (the receipt's created_at). */
  takenAt?: string;
  /** The session's updated_at when it went: the computer's clock, as the end of a turn is. The hub's takenAt is another
   *  clock, so a turn that ended before the message can look later; it cannot be later than this and the same turn. */
  rowAt?: string;
  /** The client_msg_ids of the messages near it that the hub took after it (outbox-receipts.ts). */
  before?: string[];
  /** The line of the chat that has its words, not tied to it by the hub, found before its send had an answer. While it is
   *  on its way the line stands in for its bubble; it says nothing of how the send ends (#41269). Given back once the
   *  hub says the message did not go in. This page's only, not kept. */
  inChat?: string;
  /** Still on its way, and the line it stood behind turned out another message's: it has its bubble again. */
  freed?: boolean;
  /** Why the computer sent the owner's message through a Claude session's message inbox (relay_reason): an uncertain
   *  one whose session runs an older Persona plugin says what fixes it. */
  relay?: string;
  /** Brought back after a reload: even an unconfirmed send can settle by the transcript's words. */
  restored?: boolean;
  /** Positive evidence that the hub or runtime accepted this send into the conversation queue (#44284). */
  queued?: true;
  /** Non-secret account, hub, machine, and conversation fingerprint scoping persisted `queued` evidence. */
  queuedScope?: string;
  /** Original image count persisted in localStorage so queue matching works before IndexedDB hydration finishes. */
  imageCount?: number;
  /** In-memory timestamp (ms) when this page restored a confirmed-queued entry, bounding unverified queue wait. */
  restoredAt?: number;
  /** A reload recovered the message's words, but its images only lived in the old page. */
  lostImages?: boolean;
  launcher?: string;
  model?: string;
  /** Links a replacement send after an in-place edit rewind to its historical branch group (#18238). */
  editGroupId?: string;
  /** Reuses original images from the edited item when replacing text in place (#18238). */
  reuseImagesFromItemId?: string;
  /** Phase-2 send after a committed rewind: Retry only retries POST /messages, never re-runs rewind (#18238). */
  afterRewind?: boolean;
}

/** How long a sent message waits for the transcript before its bubble goes (the transcript may word it differently). */
export const SENT_GRACE_MS = 60_000;

/** How long an abandoned failed message keeps its words, Retry and Delete locally before retention drops it. */
export const FAILED_RETENTION_MS = 7 * 24 * 60 * 60 * 1000;

export function outboxKey(mid: string, sid: string) {
  return conversationKey(mid, sid);
}

/** The bubble an entry shows as: contexts as quote cards, the images, like the transcript will. */
export function outboxMessage(e: OutboxEntry): UserMessage {
  return {
    id: `outbox:${e.id}`,
    ...parseUserText(e.text),
    images: e.images.map((image, i): Item => ({ id: `outbox:${e.id}#${i}`, seq: 0, role: "user", kind: "image", image })),
  };
}

type Described = Pick<OutboxEntry, "text" | "images" | "at"> & Partial<Pick<OutboxEntry, "id" | "wordsOnly">>;

export const outboxSent = (e: Described & Partial<OutboxEntry>): Sent => ({
  id: e.wordsOnly ? undefined : e.id, text: parseUserText(e.text).text, images: e.images, at: e.at, inDoubt: e.inDoubt,
  unaccepted: e.state === "failed" && !e.delivered,
  idOnly: Boolean(e.restored && !e.delivered && !e.wordsOnly && !e.inboxItemId && e.acceptedAt === undefined),
});

/** The transcript has this message: one of its latest user messages, or an item the hub tied to it, is its copy (lib/echo.ts). */
export function arrived(e: Described, users: Seen[]): boolean {
  return users.some((u) => isEcho(outboxSent(e), u));
}

/** Slash commands may never echo verbatim in the transcript and still fast-settle at SENT_GRACE_MS. Accept only a
 *  bare single-word command (`/compact`): a sentence that happens to begin with a slash is ordinary text and must
 *  stay recoverable. */
export function isFastSettleCommand(e: Pick<OutboxEntry, "text" | "images">): boolean {
  if (e.images.length > 0) return false;
  const parsed = parseUserText(e.text);
  return parsed.files.length === 0 && parsed.contexts.length === 0 && parsed.photos.length === 0
    && /^\/\w+$/.test(parsed.text.trim());
}

function isDeliveredWhileWorking(mid: string, sid: string, id: string, leftQueue = false): boolean {
  if (messageDeliveredWhileWorking(mid, sid, id)) return true;
  if (!leftQueue && !messageDelivered(mid, sid, id)) return false;
  const row = getState().sessions?.[mid]?.find((s) => s.session_id === sid);
  return Boolean(row && activityOf(row) === "working");
}

function degradeUnconfirmed(e: OutboxEntry, deliveredWorking = false): OutboxEntry {
  return {
    ...e,
    queued: undefined,
    queuedScope: undefined,
    restoredAt: undefined,
    state: "failed",
    inDoubt: true,
    checkFailed: deliveredWorking ? undefined : true,
    unconfirmedEcho: true,
    newId: false,
    error: e.lostImages ? t("lib-outbox.not_confirmed_images")
      : t(deliveredWorking ? "lib-outbox.delivered_waiting_echo" : "lib-outbox.delivery_unknown"),
  };
}

/** The hub or its receipt said it went in, or it went in another way: the transcript's words can settle it. Without
 *  that they only look like it: the outcome of its send is what its bubble shows. */
const wentIn = (e: OutboxEntry): boolean =>
  e.state === "sent" || Boolean(e.delivered || e.unconfirmedEcho || e.wordsOnly || e.inboxItemId) || e.acceptedAt !== undefined;

/** On its way, or just taken, and its words are in the chat: no bubble beside them. */
export const standsInChat = (e: OutboxEntry): boolean => e.inChat !== undefined && e.state !== "failed";
const stoodInChat = (e: OutboxEntry): boolean => standsInChat(e) || Boolean(e.freed && e.state === "sending");

/** What stays once the transcript moved: arrived ones go (one copy each); slash commands still fast-settle past
 *  SENT_GRACE_MS, whereas accepted user messages that have not echoed past SENT_GRACE_MS degrade in place to an
 *  unconfirmed bubble (Check / Copy / Resend / Delete) instead of vanishing, until the transcript echoes them, the
 *  user removes them, or FAILED_RETENTION_MS expires. A delivery receipt or a later message is no proof that the model
 *  read it, so neither lets it go.
 *  `users`: the latest user messages and the items the hub tied to a message (taggedSeen). `claimed`: the ones that
 *  already answered one, kept across calls. `others`: this page's sends kept elsewhere (the composer's). A definite new-id failure never settles by words alone: its Retry must
 *  stay until the bounded retention expires it. */
export function settle(
  list: OutboxEntry[],
  users: Seen[],
  now: number,
  claimed = new Set<string>(),
  isDeliveredWorking?: (e: OutboxEntry) => boolean,
  others: Sent[] = [],
): OutboxEntry[] {
  // The hub tied the line one stood behind to another message: it waits for its own again.
  const whose = new Map(users.flatMap((u) => u.id && u.client_msg_id ? [[u.id, u.client_msg_id]] : []));
  list = list.map((e) => e.inChat && !e.wordsOnly && (whose.get(e.inChat) ?? e.id) !== e.id ? { ...e, inChat: undefined, freed: true } : e);
  const mine = list.filter((e) => e.inChat === undefined && !e.cancelled && (e.state !== "failed" || (!e.newId && (e.restored || e.inDoubt) && wentIn(e))));
  const shown = new Map<OutboxEntry, Seen>();
  // the oldest first among all of this page's: a line that answers one of `others` is left for it
  echoed<{ e?: OutboxEntry; sent: Sent }>([...mine.map((e) => ({ e, sent: outboxSent(e) })), ...others.map((sent) => ({ sent }))], users, (s) => s.sent, new Set(claimed), ({ e }, user) => {
    if (!e) return;
    shown.set(e, user);
    if (user.id) claimed.add(user.id);
  });
  const tied = new Set(users.flatMap((u) => u.client_msg_id ?? []));
  return list.flatMap((e) => {
    if (!e.wordsOnly && tied.has(e.id)) return [];
    const line = shown.get(e);
    if ((line || e.inChat !== undefined) && wentIn(e) && !e.cancelled) return [];
    if (line && e.state === "sending") return [{ ...e, inChat: line.id ?? "" }];
    if (e.state === "failed") return now - e.at < FAILED_RETENTION_MS ? [e] : [];
    if (e.state === "sent" && now - (e.acceptedAt ?? e.at) >= SENT_GRACE_MS) {
      if (e.queued && now - e.at < FAILED_RETENTION_MS) return [e];
      if ((!e.lostImages && isFastSettleCommand(e)) || now - e.at >= FAILED_RETENTION_MS) return [];
      return [degradeUnconfirmed(e, Boolean(isDeliveredWorking?.(e)))];
    }
    return [e];
  });
}

// When this page wrote the messages it sent, by client_msg_id: a failed message goes before the first one written
// after it (placeFailed), by this clock rather than the computer's.
const written = new Map<string, number>();

/** A message this page sends now (ChatView's own, or an outbox entry): its time, for placeFailed. */
export function noteWritten(id: string, at: number) {
  if (written.size >= 500) written.delete(written.keys().next().value!);
  written.set(id, at);
}

/** Two minutes' slack for the computer's clock when comparing its times with this page's. */
export const CLOCK_SLACK_MS = 120_000;

/** The one-day future skew `isMeaningfulTime` allows for another computer's fast clock. */
const MEANINGFUL_FUTURE_SKEW_MS = 86_400_000;

/** When this tab sent a message, by its client_msg_id, still known after a reload (lib/own-sends.ts). */
type SentAt = (id: string) => number | undefined;

/** When a line was written: a message this tab sent is taken at its own send time (no clock slack), for both
 *  `placeFailed` and `placeUndelivered` (#43886). Otherwise `placeFailed` parses the server time with clock slack,
 *  while `meaningful` (`placeUndelivered`, #38509) uses only meaningful server timestamps (no sentinels). */
function lineAt(line: ChatLine, sentAt?: SentAt, meaningful?: boolean): number | undefined {
  if (line.kind === "supervision") return line.lines.map((l) => lineAt(l, sentAt, meaningful)).find((at) => at !== undefined);
  if (line.kind === "segment") {
    const id = line.seg.user?.client_msg_id;
    const mine = id ? written.get(id) ?? sentAt?.(id) : undefined;
    if (mine !== undefined) return mine;
  }
  const raw = line.kind === "background_fold" ? line.item.ts : line.kind === "segment" ? line.seg.user?.ts : undefined;
  const ts = meaningful ? (isMeaningfulTime(raw) ? Date.parse(raw) : NaN) : Date.parse(raw ?? "");
  return Number.isNaN(ts) ? undefined : ts - CLOCK_SLACK_MS;
}

/** Where failed messages go (#1122, ChatLines.placeFailed in the apps): one written before a message sent after it goes
 *  right before the first such message's exchange, so the chat reads in the order things were written. One with nothing
 *  after it, and every message still on its way, stay at the end (`rest`), in the order they were written. `before`: by
 *  the id of the line each goes before.
 *  `historyFrom`: when older history is still to load, the time of the oldest loaded item. Failed messages older than
 *  that window (with the same two minutes' clock slack) are omitted so they never jump ahead of the newest page; they
 *  return in place once the pages covering their time load (or `historyFrom` is undefined because no older history
 *  remains). Sends on their way are always placed.
 *  A message sent from this tab goes by its own time (`sentAt`), and one the hub took after the failed one (outbox-receipts.ts)
 *  comes after it, so two sent seconds apart keep their order after a reload. */
export function placeFailed(lines: ChatLine[], list: OutboxEntry[], historyFrom?: number, sentAt?: SentAt): { before: Map<string, OutboxEntry[]>; rest: OutboxEntry[] } {
  const cutoff = Number.isFinite(historyFrom) ? historyFrom! - CLOCK_SLACK_MS : undefined;
  const scoped = cutoff === undefined ? list : list.filter((e) => e.state !== "failed" || e.at >= cutoff);
  const ordered = [...scoped].sort((a, b) => a.at - b.at);
  const before = new Map<string, OutboxEntry[]>();
  if (!ordered.some((e) => e.state === "failed")) return { before, rest: ordered };
  const after = lines.flatMap((line) => {
    const at = lineAt(line, sentAt);
    return at === undefined ? [] : [{ id: line.id, at, client: line.kind === "segment" ? line.seg.user?.client_msg_id : undefined }];
  });
  const rest: OutboxEntry[] = [];
  for (const e of ordered) {
    const next = e.state === "failed" ? after.find((l) => l.at > e.at || (l.client !== undefined && e.before?.includes(l.client))) : undefined;
    if (next) before.set(next.id, [...(before.get(next.id) ?? []), e]);
    else rest.push(e);
  }
  return { before, rest };
}

export interface UndeliveredPlacement {
  before: Map<string, UndeliveredMessage[]>;
  rest: UndeliveredMessage[];
}

/**
 * Where `Session.undelivered` rows belong in the chat timeline (#38509 Web Phase 1, aligned with Android #40416).
 *
 * Only terminal failures (`state === "failed"`, including `reason === "receipt_expired"`) participate in timestamp
 * timeline placement. Active `state === "waiting"` entries always stay anchored in `rest` at the bottom.
 *
 * Each terminal failure with a parseable `at` timestamp is placed immediately before the first chronologically later
 * line (using the same two-minute `CLOCK_SLACK_MS` fallback as `placeFailed` and Android `placeUndelivered`). A line this
 * tab sent is anchored at its own send time via `sentAt` (or the `written` map), matching `placeFailed`, so a local echo
 * without a server timestamp or one sent just after the failure still follows it (#43886).
 * Terminal failures older than `historyFrom - CLOCK_SLACK_MS` while older history remains unloaded are omitted (same
 * window rule as `placeFailed`) and return in chronological position once older pages load. An invalid `historyFrom`
 * (a far-future sentinel or a clock more than a day ahead, per `isMeaningfulTime`) applies no cutoff, so real failures
 * stay visible. Terminal failures with no newer line or without a parseable timestamp stay safely in `rest`.
 */
export function placeUndelivered(
  lines: readonly ChatLine[],
  list: readonly UndeliveredMessage[],
  historyFrom?: number,
  sentAt?: SentAt,
): UndeliveredPlacement {
  const before = new Map<string, UndeliveredMessage[]>();
  // Validate the numeric boundary with the same bounds as isMeaningfulTime: a far-future sentinel or a clock more than
  // a day ahead is unknown, so it applies no cutoff instead of dropping every real failure (#43886). The comparisons
  // also reject NaN and Infinity without an extra finite check.
  const cutoff =
    typeof historyFrom === "number" &&
    historyFrom >= MEANINGFUL_SINCE_MS &&
    historyFrom <= Date.now() + MEANINGFUL_FUTURE_SKEW_MS
      ? historyFrom - CLOCK_SLACK_MS
      : undefined;
  const rows = list.map((m) => ({ m, at: m.state === "failed" && isMeaningfulTime(m.at) ? Date.parse(m.at) : undefined, out: false }));
  const terminal = rows.filter((r): r is { m: UndeliveredMessage; at: number; out: boolean } => r.at !== undefined).sort((a, b) => a.at - b.at);
  if (terminal.length) {
    const after = lines.flatMap((l) => { const at = lineAt(l, sentAt, true); return at === undefined ? [] : [{ id: l.id, at }]; });
    for (const r of terminal) {
      if (cutoff !== undefined && r.at < cutoff) { r.out = true; continue; }
      const anchor = after.find((l) => l.at > r.at);
      if (anchor) { before.set(anchor.id, [...(before.get(anchor.id) ?? []), r.m]); r.out = true; }
    }
  }
  return { before, rest: rows.filter((r) => !r.out).map((r) => r.m) };
}

export type PlacedFailureItem =
  | { kind: "outbox"; at: number; entry: OutboxEntry }
  | { kind: "undelivered"; at: number; message: UndeliveredMessage };

/** Interleaves local failed outbox entries and server failed `Session.undelivered` entries sharing one anchor line
 *  in ascending timestamp order, with deterministic tie-breaking (outbox before undelivered, preserving input order). */
export function mergePlacedFailures(
  outboxEntries?: readonly OutboxEntry[],
  undeliveredEntries?: readonly UndeliveredMessage[],
): PlacedFailureItem[] {
  return [
    ...(outboxEntries ?? []).map((entry): PlacedFailureItem => ({ kind: "outbox", at: entry.at, entry })),
    ...(undeliveredEntries ?? []).map((message): PlacedFailureItem => ({ kind: "undelivered", at: isMeaningfulTime(message.at) ? Date.parse(message.at) : 0, message })),
  ].sort((a, b) => a.at - b.at);
}

/** While the transcript has not anchored its first page (in either chat mode, even when a live send hides the loading
 *  indicator), restored failed messages belong to history, not to what the page is showing: hold them until the window
 *  is anchored. Sends on their way and failures from this page stay, so sending and a fresh refusal still show at once. */
export function outboxWhileLoading(list: OutboxEntry[]): OutboxEntry[] {
  return list.filter((e) => e.state !== "failed" || !e.restored);
}

/** An uncertain send whose computer said where it is (a Claude session outside Persona's terminals, through its peer
 *  inbox): its own words, not only "not sure it arrived", so the owner knows what to do (approve it on the computer). */
const IN_DOUBT_REASONS: Record<string, string> = {
  peer_held: "lib-outbox.held_on_computer", // a bypass permissions session holds it for approval at the computer
  peer_unconfirmed: "lib-outbox.peer_unconfirmed", // handed over, not taken: held there, or dropped as a repeat
};

/** The code's own words for an uncertain send, when it has some. One the inbox read and the session did not take,
 *  relayed because the session runs a Persona plugin from before busy delivery (plugin_outdated), says that reopening
 *  the session on the computer fixes it (docs/integrations/claude-integration.md "Owner input through the Persona plugin"). */
export function inDoubtReason(code: unknown, relay?: unknown): string | undefined {
  if (code === "peer_unconfirmed" && relay === "plugin_outdated") return t("lib-outbox.peer_unconfirmed_old_plugin");
  const key = typeof code === "string" ? IN_DOUBT_REASONS[code] : undefined;
  return key ? t(key) : undefined;
}

function nonEmptyString(value: unknown): string | undefined {
  return typeof value === "string" && value.trim() ? value : undefined;
}

function dialogOpenText(dialog: unknown): string {
  const title = nonEmptyString(dialog);
  return title ? t("lib-outbox.dialog_open_named", { dialog: title }) : t("lib-outbox.dialog_open");
}

/** A message refused (409, nothing delivered) because its conversation is moving to another launcher right now (the
 *  manager's `reason: "switching"`, logical_calls.go logicalSwitchingRefusal): it stays a failed bubble with Retry, and
 *  says so, never a bare "busy". */
export const conversationSwitching = (e: unknown): boolean =>
  e instanceof ApiError && e.status === 409 && e.body.reason === "switching" && e.body.delivered === "none";

/** Only the message outbox interprets a lost 409 body: it could have said op_id_reused, not that the draft was refused. */
function unknownMessageDelivery(e: ApiError): boolean {
  return e.body.delivered === "unknown" || (e.status === 409 && e.bodyReadFailed);
}

/** Why it didn't go, in words. */
export function failureText(e: unknown): string {
  if (e instanceof ApiError && e.code === "input_draft") return t("lib-outbox.input_draft");
  if (e instanceof ApiError && e.code === "dialog_open") return dialogOpenText(e.body.dialog);
  if (e instanceof ApiError && unknownMessageDelivery(e)) return inDoubtReason(e.code, e.body.relay_reason) ?? t("lib-outbox.delivery_unknown");
  if (conversationSwitching(e)) return t("lib-outbox.conversation_switching");
  return errorText(e);
}

/** What a kept entry's bubble says, using the page's current language for a dialog or a known uncertain send. */
export function entryReason(e: Pick<OutboxEntry, "error" | "code" | "inDoubt" | "relay" | "dialog" | "lostImages">): string {
  if (e.code === "dialog_open" && !e.inDoubt) {
    const reason = dialogOpenText(e.dialog);
    return e.lostImages && e.error ? `${reason} (${e.error})` : reason;
  }
  return (e.inDoubt ? inDoubtReason(e.code, e.relay) : undefined) ?? e.error ?? "";
}

/** Held for approval on the computer (peer_held): not a failure, the owner's step there is what is left. */
export function heldOnComputer(e: Pick<OutboxEntry, "code" | "inDoubt">): boolean {
  return Boolean(e.inDoubt) && e.code === "peer_held";
}

// ── the store's side ────────────────────────────────────

export function list(key: string): OutboxEntry[] {
  return getState().outbox[key] ?? [];
}

/** Keep messages until their transcript copy arrives, they expire, or the user deletes them. */
export function write(key: string, next: OutboxEntry[]) {
  if (conversationKeyDeleted(key)) return;
  const before = list(key);
  setOutbox(key, next);
  for (const e of before) if (!next.some((x) => x.id === e.id)) forgetOutgoing(key, e.id);
  for (const e of next) {
    const previous = before.find((x) => x.id === e.id);
    if (previous?.inChat && e.inChat === undefined) claimedBy.get(key)?.delete(previous.inChat); // the line is another message's
    if (previous === e || (e.inChat !== undefined && e.state === "sending")) continue; // settled in another tab already, or kept since it was sent
    if (e.state === "sent" && previous) {
      acceptOutgoing(key, e.id, e.acceptedAt ?? e.at, e.queued !== previous.queued ? { queued: Boolean(e.queued) } : undefined);
    } else keepOutgoing(key, e);
  }
}

export function update(key: string, id: string, patch: Partial<OutboxEntry>) {
  write(key, list(key).map((e) => (e.id === id ? { ...e, ...patch } : e)));
}

const claimedBy = new Map<string, Set<string>>();
/** The transcript lines of one chat that already answered a message sent from this page, whichever place keeps it. */
export function claimedLines(mid: string, sid: string): Set<string> {
  const key = outboxKey(mid, sid);
  return claimedBy.get(key) ?? claimedBy.set(key, new Set()).get(key)!;
}

/** Messages of this page's that went in and have no entry any more: whoever kept the id of one is told so on a Retry. */
const wentInIds = new Set<string>();
export const outboxWentIn = (id: string): boolean => wentInIds.has(id);

/** The user messages of each chat as its last transcript update had them, while something here waits for one. */
export const lastUsers = new Map<string, Seen[]>();

/** A fresh page for the tests: which transcript lines answered a sent message is kept for as long as the page runs
 *  (one answers no later message with the same words), so cases with the same chat and line ids start without it. */
export function resetOutboxClaimsForTests() {
  claimedBy.clear();
  lastUsers.clear();
  wentInIds.clear();
}

/** Drops what the transcript now has and degrades un-echoed accepted sends past SENT_GRACE_MS into unconfirmed bubbles.
 *  `composer`: the sends the chat's composer keeps itself, which take the lines that are theirs. */
export function settleOutbox(mid: string, sid: string, users: Seen[], composer: Sent[] = []) {
  const key = outboxKey(mid, sid);
  const before = list(key);
  if (!before.length) return void lastUsers.delete(key);
  if (users.length) lastUsers.set(key, users);
  const after = settle(before, users, Date.now(), claimedLines(mid, sid), (e) => isDeliveredWhileWorking(mid, sid, e.id), composer);
  const changed = after.length !== before.length || after.some((e, i) => e !== before[i]);
  if (changed) {
    for (const e of after) if (e.inChat !== undefined && !before.includes(e)) settleMessageEcho(mid, sid, e.id, false, false);
    for (const e of before) if (!after.some((x) => x.id === e.id) && (e.inChat !== undefined || arrived(e, users))) {
      wentInIds.add(e.id);
      settleMessageEcho(mid, sid, e.id);
    }
    write(key, after);
    // A line that turned out another message's stays taken, also for a view of the chat that has not heard whose it is.
    for (const e of before) if (e.inChat && after.some((x) => x.id === e.id && x.inChat !== e.inChat)) claimedLines(mid, sid).add(e.inChat);
  }
  for (const e of after) if (e.delivered && e.takenAt) {
    void import("./outbox-receipts").then(({ takenAfter }) => takenAfter(mid, sid, e, users)).then((before) => {
      const now = list(key).find((x) => x.id === e.id);
      if (now?.delivered && before && (now.before ?? []).join() !== before.join()) update(key, e.id, { before });
    }, () => {}); // without it the clocks' slack places the bubble, and the next change asks again
  }
}

/** The chat has the words of a message this page's composer is still sending, in `line`: its bubble goes, and the send's
 *  answer decides whether it comes back. */
export function keepInChat(mid: string, sid: string, sent: Omit<OutboxEntry, "state">, line = "") {
  const key = outboxKey(mid, sid);
  write(key, [...list(key).filter((e) => e.id !== sent.id), { ...sent, state: "sending", inChat: line }]);
  settleMessageEcho(mid, sid, sent.id, false, false);
}

/** A composer's message kept here while it was on its way (keepInChat) goes back to the composer, which draws it again. */
export function takeFromChat(mid: string, sid: string, id: string) {
  const key = outboxKey(mid, sid);
  if (list(key).some((e) => e.id === id && stoodInChat(e))) setOutbox(key, list(key).filter((e) => e.id !== id));
}

/** Nobody here hears how a message on its way ended (another assistant was chosen meanwhile): its bubble says that it is
 *  unsure, and its receipt is asked. */
export function doubtInChat(mid: string, sid: string, id: string) {
  const e = outboxEntry(mid, sid, id);
  if (e && stoodInChat(e)) keepFailed(mid, sid, e, new ApiError(502, "", { delivered: "unknown" }));
}

/** Promotes an accepted ChatView pending bubble that went past SENT_GRACE_MS without a transcript echo into an
 *  unconfirmed outbox entry (Check / Copy / Resend / Delete) instead of hard-deleting it. `verdict`: what its receipt
 *  already said (use-cancelled-sends.ts). `leftQueue`: the Agent's queue had it, so the hub has it, also when this page
 *  no longer hears its answer. */
export function degradePendingToUnconfirmed(
  mid: string,
  sid: string,
  sent: Pick<OutboxEntry, "id" | "text" | "images" | "at" | "acceptedAt" | "launcher" | "model" | "editGroupId" | "reuseImagesFromItemId" | "afterRewind">,
  verdict?: Partial<OutboxEntry>,
  leftQueue?: boolean,
) {
  const key = outboxKey(mid, sid);
  const existing = list(key);
  const stored = existing.find((e) => e.id === sent.id);
  if (stored?.state === "failed" || wentInIds.has(sent.id)) return;
  // A restored record or another tab may already carry images, a dialog target, retry metadata or send-time model
  // choice. Degrade a merge rather than replacing that richer record with the pending bubble's smaller shape.
  const merged: OutboxEntry = {
    ...stored,
    ...sent,
    acceptedAt: sent.acceptedAt ?? stored?.acceptedAt,
    images: sent.images.length ? sent.images : stored?.images ?? [],
    launcher: sent.launcher ?? stored?.launcher,
    model: sent.model ?? stored?.model,
    editGroupId: sent.editGroupId ?? stored?.editGroupId,
    reuseImagesFromItemId: sent.reuseImagesFromItemId ?? stored?.reuseImagesFromItemId,
    afterRewind: sent.afterRewind ?? stored?.afterRewind,
    lostImages: sent.images.length ? undefined : stored?.lostImages,
    state: "sent",
  };
  const degraded = { ...degradeUnconfirmed(merged, isDeliveredWhileWorking(mid, sid, sent.id, leftQueue)), ...verdict, queued: undefined, queuedScope: undefined, restoredAt: undefined };
  write(key, [...existing.filter((e) => e.id !== sent.id), degraded]);
}

export const clearFailure = { error: undefined, code: undefined, dialog: undefined, dialogMachine: undefined, dialogSession: undefined };
export const clearAutoCheck = { autoCheckStopped: undefined, autoCheckCount: undefined, nextAutoCheckAt: undefined };
type FailureDetails = Pick<OutboxEntry, keyof typeof clearFailure>;

export function failureDetails(err: unknown): FailureDetails {
  const apiError = err instanceof ApiError ? err : undefined;
  const body = apiError?.code === "dialog_open" ? apiError.body : undefined;
  return {
    error: failureText(err),
    code: apiError?.code,
    dialog: nonEmptyString(body?.dialog),
    dialogMachine: nonEmptyString(body?.machine_id),
    dialogSession: nonEmptyString(body?.session_id),
  };
}

/** A failed entry's fields for the error its send ended with. */
function failedWith(err: unknown): FailureDetails & Pick<OutboxEntry, "state" | "clearable" | "newId" | "inDoubt" | "relay" | "inChat"> {
  // A retry whose ID is already reserved must check that operation before another send can use a fresh ID.
  const inDoubt = err instanceof ApiError && (unknownMessageDelivery(err) || err.code === "op_id_reused");
  const newId = !inDoubt && !isTransient(err);
  const relay = err instanceof ApiError && typeof err.body.relay_reason === "string" ? err.body.relay_reason : undefined;
  return {
    ...failureDetails(err),
    relay,
    // the hub stopped waiting (delivered "unknown"): it may have gone in, and its copy in the transcript settles it (settle)
    inDoubt,
    state: "failed",
    clearable: err instanceof ApiError && err.code === "input_draft" && typeof err.body.clearable === "string" ? err.body.clearable : undefined,
    // A definite answer stays on this id, so its ordinary Retry is another operation. An uncertain send has no Retry:
    // Check queries the original operation instead (a network gap with no answer still retries with the same id).
    newId,
    ...(newId ? { inChat: undefined } : {}), // it did not go in: the line that stood in for it is another message's
  };
}

type EdgeAuthPayload = Pick<OutboxEntry, "text" | "images" | "editGroupId" | "reuseImagesFromItemId" | "afterRewind"> & {
  /** The composer also held a quote/comment bar, including comment images already included in `images`. */
  quote?: boolean;
};

/** Whether a message blocked by edge sign-in expiry can be safely recovered as a plain-text draft without losing
 *  structured or memory-only payload (images, context refs, uploaded files, photos, quotes, inline reference
 *  trailers, side markers, or edit/image-reuse metadata). */
export function canRecoverEdgeAuthToDraft(entry: EdgeAuthPayload): boolean {
  if (entry.images.length > 0 || entry.reuseImagesFromItemId || entry.editGroupId || entry.afterRewind || entry.quote) return false;
  if (splitQuotes(entry.text)) return false;
  const parsed = parseUserText(entry.text);
  if (parsed.contexts.length > 0 || parsed.files.length > 0 || parsed.photos.length > 0 || parsed.side || parsed.inlineTrailer) return false;
  return Boolean(parsed.text.trim());
}

/** Recover a plain-text message back into the conversation's draft before dropping an outbox entry on edge auth expiry.
 *  Returns false when the message carries structured payload that a plain draft would lose. */
function recoverEdgeAuthToDraft(key: string, entry: EdgeAuthPayload): boolean {
  if (!canRecoverEdgeAuthToDraft(entry)) return false;
  return recoverUnsentDraft(key, parseUserText(entry.text).text);
}

/** A message this conversation's own composer sent that did not go (ChatView): from now on a failed bubble here, with
 *  why, "Retry" and "Delete", where it was sent; the box stays empty (#1122). */
export function keepFailed(mid: string, sid: string, sent: Pick<OutboxEntry, "id" | "text" | "images" | "at" | "launcher" | "model" | "editGroupId" | "reuseImagesFromItemId" | "afterRewind">, err: unknown) {
  const key = outboxKey(mid, sid);
  if (isEdgeAuthError(err) && recoverEdgeAuthToDraft(key, sent)) {
    write(key, list(key).filter((e) => e.id !== sent.id));
    forgetOutgoing(key, sent.id);
    return;
  }
  const inChat = list(key).find((e) => e.id === sent.id)?.inChat;
  write(key, [...list(key).filter((e) => e.id !== sent.id), { ...sent, inChat, ...failedWith(err), ...(isEdgeAuthError(err) ? { newId: false } : {}) }]);
}

// ── one conversation's sends, in order ──────────────────

const sendTurns = new Map<string, Promise<void>>();
/** As long as a send can honestly take (a gap waited out, a session resuming): a POST still open after this hung (a send
 *  has no fetch timeout), and the later ones stop waiting for it. */
const SEND_TURN_MAX_MS = OP_OFFLINE_MS + OP_RETRY_MS;

/** Runs `post` once the conversation's earlier sends have settled, however they ended: two POSTs in flight can reach the
 *  hub in either order. With none before it, it starts at once. */
export function inSendOrder<T>(key: string, post: () => Promise<T>): Promise<T> {
  const before = sendTurns.get(key);
  const turn = before ? Promise.race([before, new Promise<void>((done) => setTimeout(done, SEND_TURN_MAX_MS))]).then(post) : post();
  const settled = turn.then(() => {}, () => {});
  sendTurns.set(key, settled);
  void settled.then(() => {
    if (sendTurns.get(key) === settled) sendTurns.delete(key);
  });
  return turn;
}

// ── kept across reloads ─────────────────────────────────

const KEPT_PREFIX = "outbox-msg:";
const keptKey = (key: string, id: string) => `${KEPT_PREFIX}${key}/${id}`;
type Outgoing = Pick<OutboxEntry, "id" | "text" | "images" | "at"> & Partial<OutboxEntry>;

const scopeEncoder = new TextEncoder();
function scopeFingerprint(value: string): string {
  let hash = 0xcbf29ce484222325n;
  for (const byte of scopeEncoder.encode(value)) hash = BigInt.asUintN(64, (hash ^ BigInt(byte)) * 0x100000001b3n);
  return hash.toString(16).padStart(16, "0");
}

/** Non-secret scope digest binding persisted positive queue evidence to the active hub, account, machine and chat. */
export function queueEvidenceScope(key: string): string {
  const hub = `${typeof location !== "undefined" ? location.origin : ""}${BASE}`;
  const { token, tokenId } = storedCredentials();
  const effectiveToken = getToken() || token;
  const epoch = credentialEpoch();
  return scopeFingerprint(JSON.stringify([hub, effectiveToken, tokenId, epoch, key]));
}

/** Releases a restored confirmed-queued entry back to normal outbox handoff or degraded manual recovery. */
export function releaseQueuedOutbox(mid: string, sid: string, id: string, opts?: { acceptedAt?: number; degrade?: boolean }) {
  const key = outboxKey(mid, sid);
  const current = list(key);
  const entry = current.find((e) => e.id === id);
  if (!entry?.queued) return;
  if (opts?.degrade) {
    write(key, current.map((e) => (e.id === id ? degradeUnconfirmed(e, false) : e)));
    return;
  }
  const next: OutboxEntry = {
    ...entry,
    queued: undefined,
    queuedScope: undefined,
    restoredAt: undefined,
    ...(opts?.acceptedAt !== undefined ? { acceptedAt: opts.acceptedAt } : {}),
  };
  write(key, current.map((e) => (e.id === id ? next : e)));
}

// In-memory image payloads (and image-only sends that have no text to persist) kept across client-side
// conversation switches in the same tab, keyed by keptKey(key, id). Never written to localStorage.
const keptImages = new Map<string, OutboxImage[]>();
const keptImageOnly = new Map<string, Outgoing>();
const cloneImages = (images: OutboxImage[]): OutboxImage[] => images.map((i) => ({ ...i }));
// Moves on every change to the kept copies: this page's own, and another tab's (a storage event). restoreOutbox
// reads every key in localStorage, and a transcript update calls it again: with these copies, the store's list and the
// sends in flight all as they were last time, it would bring nothing back, so it does not read them again.
let keptRevision = 0;
if (typeof window !== "undefined") {
  window.addEventListener("storage", (e) => {
    if (e.key === null || e.key.startsWith(KEPT_PREFIX)) keptRevision++;
  });
}
const lastRestore = new Map<string, { revision: number; entries: OutboxEntry[] | undefined; inFlight: string }>();

/** Keeps one message's words and image count in localStorage until its transcript copy arrives. Picture data stays in
 *  memory for same-tab navigation and is also written to IndexedDB, so an in-flight image survives a full reload when
 *  storage is available; it never fills the localStorage quota. */
export function keepOutgoing(key: string, e: Outgoing) {
  if (conversationKeyDeleted(key)) return;
  keptRevision++;
  const hasText = Boolean(e.text.trim());
  const hasImages = e.images.length > 0;
  if (!hasText && !hasImages) return;
  if (!e.state || e.state === "sending") noteRow(key, e.id);
  const storageKey = keptKey(key, e.id);
  if (hasImages) {
    keptImages.set(storageKey, cloneImages(e.images));
    // localStorage carries only the count; IndexedDB keeps the actual pictures across a real reload. The write is
    // queued and the sign-in reload barrier waits for it before allowing the document to unload.
    void savePayloadImages("outbox", storageKey, e.images);
  }
  if (!hasText) keptImageOnly.set(storageKey, { ...e, images: cloneImages(e.images) });
  else keptImageOnly.delete(storageKey);
  let imageCount = e.images.length;
  if (e.lostImages && imageCount === 0) {
    // A restored record can be flushed before IndexedDB hydration (or after a failed read). Keep the original count:
    // writing zero would make the next reload believe there were never pictures and enable text-only resend.
    try {
      const previous = JSON.parse(storedValue(storageKey) ?? "null") as { images?: unknown } | null;
      if (typeof previous?.images === "number" && Number.isFinite(previous.images)) imageCount = previous.images;
    } catch {
      // If the previous metadata is unreadable there is no count to preserve.
    }
  }
  const queuedFields = e.queued ? { queued: true as const, queuedScope: e.queuedScope ?? queueEvidenceScope(key) } : {};
  try {
    storeValue(storageKey, JSON.stringify({
      id: e.id, text: e.text, at: e.at, launcher: e.launcher, model: e.model, newId: e.newId, inDoubt: e.inDoubt,
      checkFailed: e.checkFailed, autoCheckStopped: e.autoCheckStopped, autoCheckCount: e.autoCheckCount, nextAutoCheckAt: e.nextAutoCheckAt,
      unconfirmedEcho: e.unconfirmedEcho, lostImages: e.lostImages,
      error: e.error, code: e.code, dialog: e.dialog, dialogMachine: e.dialogMachine, dialogSession: e.dialogSession,
      relay: e.relay, state: e.state, acceptedAt: e.acceptedAt, rowAt: rowAt(e), wordsOnly: e.wordsOnly, clearable: e.clearable, images: imageCount,
      editGroupId: e.editGroupId, reuseImagesFromItemId: e.reuseImagesFromItemId, afterRewind: e.afterRewind, inboxItemId: e.inboxItemId,
      ...queuedFields,
    }));
    if (!hasImages && !e.lostImages) keptImages.delete(storageKey);
  } catch {
    // Storage can be full or refused; the current page's copy and its in-memory pictures stay usable.
  }
}

const rowTimes = new Map<string, string>();
function noteRow(key: string, id: string) {
  const { sessions, assistant } = getState(), split = key.indexOf("/"), mid = key.slice(0, split), sid = key.slice(split + 1);
  const at = (sessions?.[mid]?.find((s) => s.session_id === sid) ?? assistant?.conversations.find((s) => s.machine_id === mid && s.session_id === sid))?.updated_at;
  if (!at) return;
  if (rowTimes.size >= 500) rowTimes.delete(rowTimes.keys().next().value!);
  rowTimes.set(id, at);
}
const rowAt = (e: Pick<OutboxEntry, "id" | "rowAt">) => rowTimes.get(e.id) ?? e.rowAt;
/** The last exchange the session's row named when the message went (ms), 0 when not known. */
export const rowTimeAtSend = (e: OutboxEntry): number => Date.parse(rowAt(e) ?? "") || 0;

/** HTTP acceptance keeps the bubble pending across reloads, but never revives a copy already settled by an echo
 *  (possibly in another tab) before the HTTP response arrived. */
export function acceptOutgoing(key: string, id: string, acceptedAt = Date.now(), opts?: { queued?: boolean }) {
  if (conversationKeyDeleted(key)) return;
  keptRevision++;
  // Navigation can restore the message while its original page's POST is still open. Update that existing bubble
  // too; the original component's setPending no longer reaches it. An already settled entry stays absent.
  const entries = list(key);
  if (entries.some((e) => e.id === id && e.inChat !== undefined)) {
    wentInIds.add(id);
    return forgetOutgoing(key, id); // its words are in the chat already
  }
  const scope = opts?.queued === true ? queueEvidenceScope(key) : undefined;
  const queuedPatch = opts?.queued === true
    ? { queued: true as const, queuedScope: scope }
    : opts?.queued === false
      ? { queued: undefined, queuedScope: undefined, restoredAt: undefined }
      : {};
  if (entries.some((e) => e.id === id && (e.state !== "sent" || (opts?.queued !== undefined && (Boolean(e.queued) !== opts.queued || (opts.queued && e.queuedScope !== scope)))))) {
    setOutbox(key, entries.map((e) => {
      if (e.id !== id) return e;
      const nextAcceptedAt = e.state === "sent" && opts?.queued === true ? (e.acceptedAt ?? acceptedAt) : acceptedAt;
      return { ...e, ...clearFailure, ...clearAutoCheck, ...queuedPatch, state: "sent", acceptedAt: nextAcceptedAt, clearable: undefined, newId: undefined, inDoubt: undefined };
    }));
  }
  const storageKey = keptKey(key, id);
  const mem = keptImageOnly.get(storageKey);
  if (mem) {
    if (mem.state !== "sent") noteRow(key, id);
    const nextAcceptedAt = mem.state === "sent" && opts?.queued === true ? (mem.acceptedAt ?? acceptedAt) : acceptedAt;
    keptImageOnly.set(storageKey, { ...mem, ...clearFailure, ...clearAutoCheck, ...queuedPatch, state: "sent", acceptedAt: nextAcceptedAt, clearable: undefined, newId: undefined, inDoubt: undefined });
  }
  try {
    const saved = storedValue(storageKey);
    if (saved === null) return;
    const kept = JSON.parse(saved) as OutboxEntry;
    if (kept.state !== "sent") noteRow(key, id); // the answer is in: the row may have moved while it was on its way
    const nextAcceptedAt = kept.state === "sent" && opts?.queued === true ? (kept.acceptedAt ?? acceptedAt) : acceptedAt;
    storeValue(storageKey, JSON.stringify({ ...kept, ...clearFailure, ...clearAutoCheck, ...queuedPatch, state: "sent", acceptedAt: nextAcceptedAt, rowAt: rowAt(kept), newId: undefined, inDoubt: undefined }));
  } catch {
    // storage unavailable: keep only the current page's bubble
  }
}

export function forgetOutgoing(key: string, id: string) {
  keptRevision++;
  if (list(key).some((e) => e.id === id && (e.inChat !== undefined || stoodInChat(e)))) setOutbox(key, list(key).filter((e) => e.id !== id));
  const storageKey = keptKey(key, id);
  keptImages.delete(storageKey);
  keptImageOnly.delete(storageKey);
  void deletePayloadImages("outbox", storageKey);
  try {
    removeStoredValue(storageKey);
  } catch {
    // nothing to clear
  }
}

function keptEntries(key: string): (Outgoing & { lostImages: boolean })[] {
  const out: (Outgoing & { lostImages: boolean })[] = [];
  const seen = new Set<string>();
  const prefix = keptKey(key, "");
  try {
    for (let i = 0; i < localStorage.length; i++) {
      const name = localStorage.key(i);
      if (!name?.startsWith(prefix)) continue;
      let parsed: unknown;
      try {
        parsed = JSON.parse(storedValue(name) ?? "null");
      } catch {
        continue;
      }
      if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) continue;
      const { images, ...k } = parsed as Omit<Outgoing, "images"> & { images?: number };
      if (typeof k.id === "string" && k.id && typeof k.text === "string") {
        const kept = keptImages.get(name);
        const imageCount = typeof images === "number" && Number.isFinite(images) && images > 0 ? images : undefined;
        out.push({ ...k, images: kept ? cloneImages(kept) : [], imageCount: kept?.length ? undefined : imageCount, lostImages: Boolean(images) && !kept?.length });
        seen.add(k.id);
      }
    }
  } catch {
    // storage unavailable: nothing to bring back from localStorage
  }
  for (const [name, k] of keptImageOnly) {
    if (!name.startsWith(prefix) || seen.has(k.id)) continue;
    out.push({ ...k, images: cloneImages(k.images), lostImages: false });
  }
  return out;
}

/** Failed or pre-clear accepted entries written before a clear floor timestamp (type predicate helper). */
const failedBefore = (e: { state?: OutboxEntry["state"]; at: number }, floor: number): boolean =>
  (e.state === "failed" || e.state === "sent") && typeof e.at === "number" && Number.isFinite(e.at) && e.at < floor;

/** Drops abandoned failed messages before a conversation clear floor (`clear_floor_at`, milliseconds or ISO): they
 *  belong to the history the clear removed. Sends on their way and failures at or after the boundary stay. Prunes
 *  both the store and stored copies not restored yet; returns how many entries were pruned. */
export function pruneOutboxBefore(mid: string, sid: string, clearFloorAt: number | string): number {
  const floor = typeof clearFloorAt === "string" ? Date.parse(clearFloorAt) : clearFloorAt;
  if (!Number.isFinite(floor)) return 0;
  const key = outboxKey(mid, sid);
  const before = list(key);
  const after = before.filter((e) => !failedBefore(e, floor));
  let pruned = before.length - after.length;
  if (pruned) write(key, after);
  for (const entry of keptEntries(key)) {
    if (!failedBefore(entry, floor)) continue;
    forgetOutgoing(key, entry.id);
    pruned++;
  }
  return pruned;
}

const restored = new Set<string>();

/** After a reload: accepted messages return as sent, without resending; unconfirmed ones as failed with Retry (or Check
 *  when their outcome was uncertain) and Delete, once the transcript is in, so a message that did reach the hub is
 *  settled (settle) before it shows. Abandoned failed and unsent entries past FAILED_RETENTION_MS are forgotten.
 *  `inFlight`: ids this page is sending right now, which already have their bubble. */
export function restoreOutbox(mid: string, sid: string, inFlight: string[] = []) {
  if (conversationDeleted(mid, sid)) return;
  const key = outboxKey(mid, sid);
  const first = !restored.has(key);
  const flying = inFlight.join("\n");
  const last = lastRestore.get(key);
  if (!first && last?.revision === keptRevision && last.entries === getState().outbox[key] && last.inFlight === flying) return;
  restored.add(key);
  const now = Date.now();
  const scope = queueEvidenceScope(key);
  const back = keptEntries(key).filter((k) => {
    // Positive queue evidence is scoped to hub, account, machine and conversation: never leak across account switches.
    if (k.queuedScope && k.queuedScope !== scope) return false;
    // Only the first visit recovers unconfirmed/failed sends. A later transcript update must not turn another tab's
    // live POST into a failed bubble with Retry. Accepted messages can return whenever this conversation is revisited.
    if (k.state !== "sent" && !first) return false;
    if (inFlight.includes(k.id) || list(key).some((e) => e.id === k.id)) return false;
    const confirmedQueued = Boolean(k.queued && k.queuedScope === scope);
    // Slash commands fast-settle past SENT_GRACE_MS because the transcript may never echo them verbatim.
    // Ordinary accepted user messages past SENT_GRACE_MS degrade to unconfirmed bubbles until echoed or FAILED_RETENTION_MS.
    if (k.state === "sent" && now - (k.acceptedAt ?? k.at) >= SENT_GRACE_MS) {
      // A lost-image marker means the asynchronous picture read has not settled. Never fast-delete it before that
      // read can prove whether this was an image-bearing command.
      if ((!k.lostImages && !confirmedQueued && isFastSettleCommand({ text: k.text, images: k.images })) || now - k.at >= FAILED_RETENTION_MS) {
        forgetOutgoing(key, k.id);
        return false;
      }
    }
    // Abandoned failures and unsent messages have a bounded local life; fresh refusals keep Retry and Delete.
    if (k.state !== "sent" && now - k.at >= FAILED_RETENTION_MS) {
      forgetOutgoing(key, k.id);
      return false;
    }
    return true;
  }).sort((a, b) => a.at - b.at);
  if (back.length) {
    setOutbox(key, [...list(key), ...restoredEntries(back, now, scope)]);
    void hydrateRestoredImages(key, back);
  }
  lastRestore.set(key, { revision: keptRevision, entries: getState().outbox[key], inFlight: flying });
}

const hydratingImages = new Set<string>();

/** Picture payloads arrive from IndexedDB just after the synchronous text/metadata restore. Merge them into the
 *  existing bubble; never replace a newer in-memory entry or another tab's state. */
async function hydrateRestoredImages(key: string, back: (Outgoing & { lostImages: boolean })[]) {
  for (const k of back) {
    if (!k.lostImages) continue;
    const storageKey = keptKey(key, k.id);
    if (hydratingImages.has(storageKey)) continue;
    hydratingImages.add(storageKey);
    try {
      const images = await readPayloadImages("outbox", storageKey);
      if (!images?.length) continue;
      const current = list(key).find((e) => e.id === k.id);
      if (!current || current.images.length || conversationKeyDeleted(key)) continue;
      const missingReason = current.error === t("lib-outbox.not_confirmed_images");
      update(key, k.id, {
        images,
        imageCount: undefined,
        lostImages: undefined,
        ...(missingReason ? { error: current.unconfirmedEcho ? t("lib-outbox.delivery_unknown") : t("lib-outbox.not_confirmed") } : {}),
      });
    } finally {
      hydratingImages.delete(storageKey);
    }
  }
}

function restoredEntries(back: (Outgoing & { lostImages: boolean })[], now: number, scope: string): OutboxEntry[] {
  return back.map(({ lostImages, images, ...k }): OutboxEntry => {
    const confirmedQueued = Boolean(k.queued && k.queuedScope === scope);
    const expiredSent = k.state === "sent" && !confirmedQueued && now - (k.acceptedAt ?? k.at) >= SENT_GRACE_MS;
    if (k.state === "sent" && !expiredSent) {
      return {
        ...k,
        images,
        lostImages,
        restored: true,
        ...clearFailure,
        state: "sent",
        ...(confirmedQueued ? { queued: true as const, queuedScope: scope, restoredAt: now } : { queued: undefined, queuedScope: undefined, restoredAt: undefined }),
      };
    }
    if (expiredSent) {
      return {
        ...k, images, restored: true, queued: undefined, queuedScope: undefined, restoredAt: undefined, state: "failed", inDoubt: true, checkFailed: k.wordsOnly ? true : undefined, unconfirmedEcho: true, newId: false, lostImages,
        error: lostImages ? t("lib-outbox.not_confirmed_images") : t("lib-outbox.delivery_unknown"),
      };
    }
    // The page went away before any answer: whether it went is for the hub's receipt to say, not a failure yet. The same
    // for one an earlier page was still asking about.
    const cutOff = k.unconfirmedEcho || (!k.error && !k.code && !k.newId && !k.inDoubt && !k.inboxItemId && !k.wordsOnly);
    return {
      ...k, images, restored: true, queued: undefined, queuedScope: undefined, restoredAt: undefined, state: "failed", lostImages,
      ...(cutOff ? { inDoubt: true, checkFailed: k.autoCheckStopped ? true : undefined, unconfirmedEcho: true, newId: false } : {}),
      error: lostImages ? t("lib-outbox.not_confirmed_images")
        : k.error ?? t(k.inDoubt || cutOff ? "lib-outbox.delivery_unknown" : "lib-outbox.not_confirmed"),
    };
  });
}

/** A fresh page for the tests: every conversation can restore its unconfirmed messages once again. */
export function resetRestoredForTests() {
  restored.clear();
  resetOutboxClaimsForTests();
  asked.clear();
  lastRestore.clear();
  keptImages.clear();
  keptImageOnly.clear();
  hydratingImages.clear();
  rowTimes.clear();
}

// Before an edge-auth reload, make every live outbox entry's metadata durable and wait for its picture writes. Any
// entry at all counts as unsent work: even a failed bubble with retry text must not be rushed into a document reload.
function hasKeptOutgoingWork(): boolean {
  if (keptImages.size > 0 || keptImageOnly.size > 0) return true;
  if (typeof localStorage === "undefined") return false;
  try {
    for (let i = 0; i < localStorage.length; i++) {
      if (localStorage.key(i)?.startsWith(KEPT_PREFIX)) return true;
    }
  } catch {
    return true; // unreadable durable state: do not risk a reload
  }
  return false;
}

registerSignInPreserver({
  flush() {
    for (const [key, entries] of Object.entries(getState().outbox)) {
      for (const entry of entries) keepOutgoing(key, entry);
    }
  },
  hasWork() {
    return Object.values(getState().outbox).some((entries) => entries.length > 0) || hasKeptOutgoingWork();
  },
  pending: flushPayloadImages,
});

/** How the node says your own message went into a Claude outside Persona's terminals (session.send's answer). */
export type DeliveryReply = { delivered_as?: string; relay_reason?: string };

/**
 * What to tell you when your own message to a Claude with Persona's plugin went through its message inbox instead of
 * as your input (docs/integrations/claude-integration.md "Owner input through the Persona plugin"): the Agent may not
 * take it as your approval. Nothing when it went in as your input, or when the session has no plugin (it always used
 * the inbox there, and its row says so).
 */
export function relayNotice(reply?: DeliveryReply): string | undefined {
  if (reply?.delivered_as !== "relayed") return undefined;
  switch (reply.relay_reason) {
    case "busy":
      return t("lib-outbox.relayed_busy");
    case "plugin_outdated":
      return t("lib-outbox.relayed_old_plugin");
    case "plugin_unavailable":
    case "plugin_refused":
    case "plugin_unconfirmed":
      return t("lib-outbox.relayed_plugin");
  }
  return undefined;
}

export async function deliver(mid: string, sid: string, e: OutboxEntry, clearDraft?: string, flight = beginMessageSend(mid, sid, e.id, e.text, { hasImages: e.images.length > 0 }), previous?: OutboxEntry): Promise<boolean> {
  const key = outboxKey(mid, sid);
  try {
    // stays sending through a gap (a hub restart); the client_msg_id is the op id
    const r = await inSendOrder(key, () => {
      const st = getState();
      const row = st.sessions?.[mid]?.find((s) => s.session_id === sid);
      const machine = st.machines?.find((m) => m.id === mid);
      if (row && !sessionCan(row, "send") && canResumeOnSend(row, { assistant: Boolean(row.assistant), machine })) {
        return apiOp<({ session?: Session; launcher_note?: string; waits_on_computer?: boolean } & DeliveryReply & KeptReply) | undefined>("/sessions", {
          ...flight.request,
          method: "POST",
          opId: e.id,
          json: resumeMessageBody(mid, sid, row, { text: e.text, images: e.images, id: e.id, model: e.model }),
        });
      }
      return apiOp<({ session?: Session; queued?: boolean; launcher_note?: string; waits_on_computer?: boolean } & DeliveryReply & KeptReply) | undefined>(`${sessionPath(mid, sid)}/messages`, {
        ...flight.request,
        method: "POST",
        opId: e.id,
        json: {
          text: e.text,
          images: e.images.length ? e.images : undefined,
          client_msg_id: e.id,
          launcher: e.launcher || undefined,
          model: e.model || undefined,
          clear_draft: clearDraft,
          edit_group_id: e.editGroupId || undefined,
          reuse_images_from_item_id: e.reuseImagesFromItemId || undefined,
        },
      });
    });
    assertDelivered(r); // a bare operation receipt is no delivery (#10194)
    if (!flight.current()) {
      if (list(key).includes(e)) keepFailed(mid, sid, e, new ApiError(502, "", { delivered: "unknown" }));
      else doubtInChat(mid, sid, e.id);
      return true;
    }
    if (isKept(r)) {
      // the assistant keeps it and sends it by itself: the row's bubble shows it on every device from now on
      flight.finish("failed");
      write(key, list(key).filter((x) => x.id !== e.id));
      showKept(mid, sid, r?.undelivered);
      return true;
    }
    const queued = r?.queued === true;
    flight.finish(queued ? "queued" : "delivered");
    update(key, e.id, {
      ...clearFailure,
      state: "sent",
      acceptedAt: Date.now(),
      clearable: undefined,
      ...(queued ? { queued: true as const, queuedScope: queueEvidenceScope(key) } : {}),
    });
    showLauncherNote(`${mid}/${sid}`, r?.launcher_note);
    // An outside-terminal Claude took it behind a question only the computer can answer (#5890).
    if (r?.waits_on_computer) toast(t("lib-outbox.waits_on_computer"), "info");
    const relayed = relayNotice(r);
    if (relayed) toast(relayed, "info");
    return true;
  } catch (err) {
    if (flight.current() && flight.settled()) return true;
    if (isEdgeAuthError(err)) {
      if (flight.current()) flight.finish("failed");
      if (previous) {
        // Retrying an existing failed bubble must never delete its text or retry state on edge sign-in expiry.
        const restored: OutboxEntry = { ...previous, id: e.id, newId: e.id === previous.id ? previous.newId : false };
        write(key, list(key).map((x) => (x.id === e.id ? restored : x)));
      } else if (recoverEdgeAuthToDraft(key, e)) {
        write(key, list(key).filter((x) => x.id !== e.id));
        forgetOutgoing(key, e.id);
      } else {
        // Structured handoff or attachment payload that a plain text draft would lose: keep it retryable across sign-in.
        update(key, e.id, { ...failedWith(err), newId: false });
      }
      toast(failureText(err), "error");
      return false;
    }
    if (!flight.current()) {
      if (list(key).includes(e)) keepFailed(mid, sid, e, err);
      else doubtInChat(mid, sid, e.id);
      return false;
    }
    flight.finish("failed");
    update(key, e.id, failedWith(err));
    // The chat has its words: whoever sent it hears that it failed, and may send it again, only when the hub says so.
    if (!flight.echoed() || outboxEntry(mid, sid, e.id)?.newId) return false;
    return await readDelivery(mid, sid, e.id, false) !== "not_applied";
  } finally {
    flight.finish();
  }
}

/** One entry of a conversation's outbox, as it stands. */
export function outboxEntry(mid: string, sid: string, id: string): OutboxEntry | undefined {
  return list(outboxKey(mid, sid)).find((e) => e.id === id);
}

export interface ClientOperation {
  id?: string;
  kind?: string;
  target?: { path?: string };
  state?: string;
  terminal?: boolean;
  result?: { status?: number; body?: string };
  created_at?: string;
  model_input?: string;
}

/** "unread": delivered, and nothing says the model read it. */
export type OutboxCheck = "applied" | "unread" | "not_applied" | "unknown" | "unavailable" | "stale";
const checks = new WeakMap<OutboxEntry, { at: number; run: Promise<OutboxCheck> }>();
const rechecks = new Map<string, Set<() => void>>();

/** Every mounted view of a conversation receives late Check refreshes, including for a Check started before a leave
 *  and return. Each cleanup removes only its own registration, leaving other mounted views registered. */
export function registerOutboxRecheck(mid: string, sid: string, recheck: () => void): () => void {
  const key = outboxKey(mid, sid);
  const mounted = rechecks.get(key) ?? new Set<() => void>();
  mounted.add(recheck);
  rechecks.set(key, mounted);
  return () => {
    mounted.delete(recheck);
    if (!mounted.size && rechecks.get(key) === mounted) rechecks.delete(key);
  };
}

function refreshOutboxTranscript(key: string) {
  // Snapshot the registrations: a reload can mount or unmount a view.
  for (const recheck of [...(rechecks.get(key) ?? [])]) {
    try { recheck(); } catch {
      // A view that closed cannot refresh; the other views still can.
    }
  }
}

/** Read-only reconciliation of an uncertain send. A saved success or a reliable echo settles it.
 *  A definite failure or a missing recent operation brings Retry back. `since`: only a read that began then or later will
 *  do; one already made is not repeated. */
export function checkOutbox(mid: string, sid: string, id: string, since?: number): Promise<OutboxCheck> {
  return readDelivery(mid, sid, id, true, since);
}

/** The hub never answered its send (the connection dropped, a 5xx), so it may have gone in all the same. Its receipt is
 *  read until the hub answers once; meanwhile it stays a failure with its reason and Retry. */
export const neverAnswered = (e: OutboxEntry): boolean => !e.inDoubt && !e.newId && !e.wordsOnly && !e.inboxItemId && !e.asked?.ok;
/** A send whose delivery only the hub's receipt can settle: one in doubt, one never answered, and one a reload brought
 *  back as sent. */
const awaitsReceipt = (e: OutboxEntry): boolean =>
  e.state === "failed" ? Boolean(e.inDoubt) || neverAnswered(e) : e.state === "sent" && Boolean(e.restored) && !e.wordsOnly && (!e.delivered || !e.queued);
/** The messages a reload brought back whose receipt this page asked for by itself. */
const asked = new Set<string>();

function readDelivery(mid: string, sid: string, id: string, refreshTranscript: boolean, since = 0, auto = false): Promise<OutboxCheck> {
  const key = outboxKey(mid, sid);
  const entry = list(key).find((x) => x.id === id);
  if (!entry || !awaitsReceipt(entry)) return Promise.resolve("stale");
  if (since && entry.asked && entry.asked.at >= since) return Promise.resolve("stale");
  const existing = checks.get(entry);
  // a read that began earlier can answer with what was true then: ask again after it
  if (existing) return existing.at >= since ? existing.run : existing.run.then(() => readDelivery(mid, sid, id, refreshTranscript, since, auto));
  const at = Date.now();
  const token = getToken(), tokenOwner = credentialOwner();
  const current = () => credentialOwner() === tokenOwner && getToken() === token && list(key).find((x) => x.id === id) === entry;
  const run = (async (): Promise<OutboxCheck> => {
    const receipts = await import("./outbox-receipts").catch(() => undefined);
    const verdict = current() && await receipts?.readReceipt(mid, sid, entry, { token, tokenOwner, isAuthContextCurrent: current }, auto || since > 0);
    if (!current()) return "stale";
    if (refreshTranscript) refreshOutboxTranscript(key);
    if (!current()) return "stale";
    // it went in, and either the model read it or its words are in the chat already
    if (verdict && (verdict.gone || (entry.inChat !== undefined && verdict.patch?.delivered && !verdict.patch.cancelled))) {
      wentInIds.add(id);
      settleMessageEcho(mid, sid, id);
      write(key, list(key).filter((e) => e.id !== id));
      return "applied";
    }
    const asked = { at, ok: Boolean(verdict) && verdict !== false && verdict?.result !== "unavailable" && !verdict?.open };
    if (verdict && verdict.patch) {
      update(key, id, { ...verdict.patch, asked });
      return verdict.result;
    }
    if (entry.state === "sent") return "unknown"; // accepted when it was sent: it keeps its minute, then asks to be checked
    // Pending and unknown keep the original id and the read-only fallback. This hint belongs to this page.
    const result = verdict ? verdict.result : "unavailable";
    setOutbox(key, list(key).map((e) => e === entry ? { ...e, asked, checkFailed: result === "unread" ? e.checkFailed : true } : e));
    return result;
  })();
  checks.set(entry, { at, run });
  const forget = () => checks.delete(entry);
  void run.then(forget, forget);
  return run;
}

/** Start watching when there is a receipt to reconcile. The watcher also checks entries that arrived during its load. */
export function startOutboxRechecks(): () => void {
  let active = true;
  let loading = false;
  let stopWatching: (() => void) | undefined;
  const start = () => {
    if (loading || !Object.values(getState().outbox).some((entries) => entries.some(awaitsReceipt))) return;
    loading = true;
    void import("./outbox-receipts").then(({ watchReceipts }) => {
      if (!active) return;
      unsubscribe();
      stopWatching = watchReceipts((mid, sid, id, refresh) => readDelivery(mid, sid, id, refresh, 0, true), refreshOutboxTranscript, awaitsReceipt, (entry) => checks.has(entry), asked);
    }, () => { loading = false; });
  };
  const unsubscribe = subscribe(start);
  start();
  return () => {
    active = false;
    unsubscribe();
    stopWatching?.();
  };
}

/** A send the conversation refused only because it was compacting its context (code compacting, nothing typed): it
 *  waits in the bubble as queued and goes again by itself once compaction ends (#25317), never as a failed send. */
export function waitsForCompaction(e: Pick<OutboxEntry, "state" | "code" | "inDoubt">): boolean {
  return e.state === "failed" && !e.inDoubt && e.code === "compacting";
}

/** Sends again every message of this conversation that waits for its compaction (waitsForCompaction). */
export function retryCompactionWaiters(mid: string, sid: string): void {
  if (isWriteBlockedByCompat()) return;
  for (const e of list(outboxKey(mid, sid))) if (waitsForCompaction(e)) void retryOutbox(mid, sid, e.id);
}

export function retryOutbox(mid: string, sid: string, id: string, clearDraft?: string): Promise<boolean> {
  return retryOutboxEntry(mid, sid, id, clearDraft).sent;
}

/** Resolves the launcher/model a retried outbox entry should send: on a hub that keeps conversation picks
 *  (`assistant_model_pick`), assistant chats let the hub's current `model_pick` / defaults apply instead of replaying
 *  a stale launcher frozen when the send failed; on older hubs, a current page-local pick overrides the failed one,
 *  and a launcher-missing refusal drops the stale launcher when the page returned to defaults. */
function retrySelection(mid: string, sid: string, e: Pick<OutboxEntry, "launcher" | "model" | "code">): { launcher?: string; model?: string } {
  const st = getState();
  const key = outboxKey(mid, sid);
  const row = st.sessions?.[mid]?.find((s) => s.session_id === sid)
    ?? st.assistant?.conversations?.find((s) => s.machine_id === mid && s.session_id === sid);
  const isAssistant = Boolean(row?.assistant || (st.assistant?.main && st.assistant.main === sid && st.assistant.machine_id === mid));
  if (st.features?.includes("assistant_model_pick") && isAssistant) {
    return { launcher: undefined, model: undefined };
  }
  const currentLauncher = pickedLauncher(key);
  const currentModel = pickedModel(key);
  if (currentLauncher || currentModel) {
    return { launcher: currentLauncher, model: currentModel };
  }
  if (e.code === "launcher_missing" || e.code === "launcher_out_of_scope" || e.code === "launcher_own_service") {
    return { launcher: undefined, model: undefined };
  }
  return { launcher: e.launcher, model: e.model };
}

/** retryOutbox, also naming the entry the retry is (a new id only after a definite answer). */
export function retryOutboxEntry(mid: string, sid: string, id: string, clearDraft?: string, resendDelivered = false): { id: string; sent: Promise<boolean> } {
  const key = outboxKey(mid, sid);
  const e = list(key).find((x) => x.id === id);
  if (!e || e.state !== "failed" || e.lostImages) return { id, sent: Promise.resolve(!e && outboxWentIn(id)) };
  // Every entry point is held to the same rule: an uncertain send is checked, never posted again under a new id.
  const resend = resendDelivered && Boolean(e.delivered || e.autoCheckStopped);
  if (e.inDoubt && !resend) return { id, sent: checkOutbox(mid, sid, id).then((result) => result === "applied" || result === "unread") };
  // A gap the hub never answered is retried with the same id (the hub does it at most once). A definite answer stays
  // on the old receipt, so this ordinary Retry is a new operation.
  const retryId = resend || e.newId ? uuid() : e.id;
  const selection = retryId !== e.id ? retrySelection(mid, sid, e) : { launcher: e.launcher, model: e.model };
  const next: OutboxEntry = { ...e, ...clearFailure, ...clearAutoCheck, ...selection, id: retryId, newId: false, inDoubt: undefined, delivered: undefined, freed: undefined, cancelled: undefined, takenAt: undefined, rowAt: undefined, before: undefined, unconfirmedEcho: undefined, queued: undefined, queuedScope: undefined, restoredAt: undefined, imageCount: undefined, inChat: retryId === e.id ? e.inChat : undefined, asked: undefined, checkFailed: undefined, state: "sending", acceptedAt: undefined, at: Date.now() };
  const flight = beginMessageSend(mid, sid, next.id, next.text, { hasImages: next.images.length > 0 });
  noteWritten(next.id, next.at);
  write(key, list(key).map((x) => (x.id === id ? next : x)));
  return { id: next.id, sent: deliver(mid, sid, next, clearDraft, flight, e) };
}

/** Drops one message from the conversation's outbox, and its copy kept for reloads; nothing is sent. A failed one is
 *  only on this device, so this is its Delete (#4626). Returns what puts it back where it was (Undo), nothing when it
 *  was not there. */
export function discardOutbox(mid: string, sid: string, id: string): (() => void) | undefined {
  const key = outboxKey(mid, sid);
  const before = list(key);
  const at = before.findIndex((e) => e.id === id);
  if (at < 0) return undefined;
  const gone = before[at];
  write(key, before.filter((e) => e.id !== id));
  return () => {
    const now = list(key);
    if (now.some((e) => e.id === gone.id)) return;
    write(key, [...now.slice(0, at), gone, ...now.slice(at)]);
  };
}

// The conversations a page opened for an item's own assistant (a hand-off, an inbox item's Ask Persona, an inbox
// chat's summary): the computer each runs on and whose it is. The page that shows one (PersonaAssistant) finds it there when it
// is another assistant's than the current one, which stays current (docs/assistant/managers.md "Clients": an item's
// things open as themselves and never change the pick).
export const homes = new Map<string, { machine: string; manager?: string }>();

/** Where a conversation adopted here runs and whose it is (undefined: none adopted). */
export function adoptedConversation(sid: string): { machine: string; manager?: string } | undefined {
  return homes.get(sid);
}

onConversationDeleted((mid, sid) => {
  const key = outboxKey(mid, sid);
  for (const entry of keptEntries(key)) forgetOutgoing(key, entry.id);
  const prefix = keptKey(key, "");
  for (const name of [...keptImages.keys()]) if (name.startsWith(prefix)) keptImages.delete(name);
  for (const name of [...keptImageOnly.keys()]) if (name.startsWith(prefix)) keptImageOnly.delete(name);
  restored.delete(key);
  lastUsers.delete(key);
});

const credentialChanged = credentialChangeTracker();
onCredentialChange(() => {
  // Keep durable words/op ids for recovery, but no private memory or in-page restore marks cross a credential boundary.
  const clearImages = credentialChanged();
  // One that stood behind a line of the chat is not brought back as unsent: the line can be its own.
  for (const [key, entries] of Object.entries(getState().outbox)) {
    for (const e of entries) if (standsInChat(e)) forgetOutgoing(key, e.id);
    setOutbox(key, []);
  }
  for (const memory of [restored, claimedBy, lastUsers, wentInIds, written, sendTurns, keptImages, keptImageOnly, rechecks, homes, hydratingImages]) memory.clear();
  if (clearImages) void clearPayloadImages();
});
