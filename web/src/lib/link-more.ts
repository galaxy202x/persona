import { conversationDeleted, conversationDeletionRevision } from "./conversation-deleted";
import { SESSIONS_LOOKUP_FEATURE } from "./runtime-list";
// The half of lib/links.ts that only a click, the reader panel and the message views run: following and prefetching a
// link, whether a picture is the hub's own (the tap-to-load gate), the context labels and the hand-off of picked text
// to the composer being written in. lib/links.ts keeps where a link opens and the hub's addresses, which the first
// screen reads; this loads with the views that use it.

import { t } from "../i18n";
import { BASE } from "./base";
import { APP_SCHEMES } from "./compatibility";
import { contextXML } from "./context-xml";
import { safeWebURL } from "./format";
import {
  composers, CTRL, currentHubAddresses, isApiPath, linkRoute, matchHubPage, openLink, opensInApp, parse, safeSystemHref,
  waiting, WHOLE, type ComposerHandle, type ContextRef,
} from "./links";
import { defaultManager, otherManager, sameManager } from "./manager-choice";
import type { PortLink } from "./port-links";
import { getState, rowHints, type State } from "./store";
import type { Session } from "./types";

/** Whether an image URL is this page's or an advertised hub's own (its attachments and extension images), so it loads
 *  inline. Relative and non-http(s) URLs are the hub's too; every other host stays behind the tap-to-load gate. */
export function isOwnImageURL(src: string): boolean {
  // Resolve protocol-relative URLs (//host/x) against the page origin: without a base they fail to parse and would be
  // mistaken for the hub's own, letting a third-party image load past the gate (#8162).
  const u = parse(src.trim(), typeof location !== "undefined" ? location.href : undefined);
  if (!u || (u.protocol !== "http:" && u.protocol !== "https:")) return true;
  return currentHubAddresses().some((a) => a.origin === u.origin);
}

/** Resolves an http(s) URL pointing at this hub (including hello.public_url and same-port loopback aliases) to its
 *  app-relative path, pathname, search and hash; null for external URLs or non-app paths. */
export function hubLinkTarget(url: string, base = BASE): { pathname: string; search: string; hash: string; path: string } | null {
  const safe = safeWebURL(url.trim());
  const su = safe ? parse(safe) : null;
  const hit = su ? matchHubPage(su, currentHubAddresses(base)) : null;
  return hit ? { pathname: hit.pathname, search: hit.search, hash: hit.hash, path: hit.path } : null;
}

// A link relative to the page it is on, as a Markdown file links its own sections and the files beside it: a
// fragment (#heading) or a path from the page's folder (./other.md). No backslash, control character or `..` segment,
// so it names no other site or scheme and no page above that folder. A bare relative path (api/v1/…) stays refused.
function isRelativeLink(raw: string): boolean {
  if (!/^(?:#|\.\/)/.test(raw) || CTRL.test(raw) || raw.includes("\\")) return false;
  const p = raw.split(/[?#]/, 1)[0];
  return !/%(?:25)*5c/i.test(p) && !/(?:^|\/|%2f)(?:\.|%(?:25)*2e){2}(?:$|\/|%2f)/i.test(p);
}

/** Whether a port link of an agent's computer is one of this hub's own pages (the hub runs on that computer and the
 *  answer links its /s/…, /todos or /persona/… page; iOS isHubPage, #2696): it is no dev server, so it gets no chip. */
export function isHubPortLink(l: PortLink, hostnames: readonly string[]): boolean {
  const scheme = l.secure ? "https" : "http";
  const addrs = currentHubAddresses(BASE);
  return ["127.0.0.1", "localhost", ...hostnames].some((host) => {
    const u = parse(`${scheme}://${host}:${l.port}${l.path}`);
    return !!u && !!matchHubPage(u, addrs);
  });
}

export type ConversationSchemeRef = { sid: string; mid?: string };

export type ConversationTarget =
  | { kind: "conversation"; sid: string; mid?: string; manager?: string }
  | { kind: "agent"; mid: string; sid: string };

const CONVERSATION_HOST_RE = /^[^/?#@:]+$/;

function safeSegment(segment: string): boolean {
  return Boolean(segment) && segment !== "." && segment !== ".." && !segment.includes("/") && !segment.includes("\\") && !CTRL.test(segment);
}

/** Parses model-authored conversation links (`conversation://<id>`, `conversation://<machine>/<id>`, or
 *  `persona://conversation/<id>`) that Antigravity and other runtimes emit in Markdown replies. */
export function parseConversationScheme(url: string): ConversationSchemeRef | null {
  const raw = url.trim();
  if (!raw || CTRL.test(raw) || raw.includes("\\") || raw.includes("?") || raw.includes("#")) return null;
  const schemeSep = raw.indexOf("://");
  if (schemeSep <= 0) return null;
  const scheme = raw.slice(0, schemeSep).toLowerCase();
  if (scheme !== "conversation" && !APP_SCHEMES.has(scheme)) return null;
  const afterScheme = raw.slice(schemeSep + 3);
  if (!afterScheme || afterScheme.startsWith("/") || afterScheme.includes("//")) return null;
  if (/%(?:25)*5c/i.test(afterScheme) || /(?:^|\/|%2f)(?:\.|%(?:25)*2e){1,2}(?:$|\/|%2f)/i.test(afterScheme)) return null;
  const u = parse(raw);
  if (!u || u.username || u.password || u.port || u.search || u.hash || !u.host) return null;
  const trimmed = afterScheme.endsWith("/") ? afterScheme.slice(0, -1) : afterScheme;
  const rawParts = trimmed.split("/");
  if (!CONVERSATION_HOST_RE.test(rawParts[0] ?? "")) return null;
  let parts: string[];
  try {
    parts = rawParts.map(decodeURIComponent);
  } catch {
    return null;
  }
  if (!parts.every(safeSegment)) return null;
  if (scheme === "conversation") {
    if (parts.length !== 1 && parts.length !== 2) return null;
    const sid = parts.length === 1 ? parts[0]! : parts[1]!;
    if (sid === "new") return null;
    return parts.length === 1 ? { sid } : { mid: parts[0]!, sid };
  }
  if (parts[0]!.toLowerCase() !== "conversation" || (parts.length !== 2 && parts.length !== 3)) return null;
  const sid = parts.length === 2 ? parts[1]! : parts[2]!;
  if (sid === "new") return null;
  return parts.length === 2 ? { sid } : { mid: parts[1]!, sid };
}

export type ConversationResolution = {
  target: ConversationTarget;
  matched: boolean;
  row?: Session;
};

type ConversationIndexState = Pick<State, "sessions" | "assistant" | "sessionSummaries"> & Partial<
  Pick<State, "agentSummaries" | "taskRows" | "cardRowVersion" | "rev">
>;

type ConversationLookupState = ConversationIndexState & Pick<State, "conn" | "features" | "machines"> & Partial<Pick<State, "loaded">>;

type IndexedEntry = { row: Session; assistant: boolean; owner?: string };

type CachedConversationIndex = {
  assistant: State["assistant"];
  sessions: State["sessions"];
  sessionSummaries: State["sessionSummaries"];
  agentSummaries: State["agentSummaries"] | undefined;
  taskRows: State["taskRows"] | undefined;
  cardRowVersion: number | undefined;
  rev: number | undefined;
  deletionRev: number;
  withRowHints: boolean;
  bySid: Map<string, IndexedEntry[]>;
};

let cachedIndex: CachedConversationIndex | null = null;

function buildConversationIndex(state: ConversationIndexState, withRowHints: boolean): Map<string, IndexedEntry[]> {
  const { sessions, assistant, sessionSummaries, agentSummaries, taskRows } = state;
  const profile = assistant?.conversations;
  const latest = new Map<string, IndexedEntry>();

  const ingest = (rows: Iterable<Session> | undefined, fromProfile: boolean) => {
    if (!rows) return;
    for (const row of rows) {
      if (!row || !row.session_id) continue;
      const key = `${row.machine_id ?? ""}\0${row.session_id}`;
      const isAsst = fromProfile || Boolean(row.assistant);
      const owner = row.manager ?? (fromProfile ? assistant?.manager : undefined);
      const prev = latest.get(key);
      if (!prev || (row.rev ?? 0) > (prev.row.rev ?? 0)) {
        latest.set(key, { row, assistant: isAsst || Boolean(prev?.assistant), owner: owner ?? prev?.owner });
      } else if ((row.rev ?? 0) === (prev.row.rev ?? 0)) {
        latest.set(key, {
          row: prev.row.deleted ? prev.row : row.deleted ? row : prev.row,
          assistant: prev.assistant || isAsst,
          owner: prev.owner ?? owner,
        });
      }
    }
  };

  ingest(profile, true);
  for (const list of Object.values(sessions)) ingest(list, false);
  ingest(sessionSummaries, false);
  ingest(agentSummaries, false);
  if (taskRows) ingest(Object.values(taskRows), false);
  if (withRowHints) ingest(rowHints.values(), false);

  const bySid = new Map<string, IndexedEntry[]>();
  for (const entry of latest.values()) {
    if (entry.row.deleted || conversationDeleted(entry.row.machine_id, entry.row.session_id)) continue;
    const sid = entry.row.session_id;
    let bucket = bySid.get(sid);
    if (!bucket) {
      bucket = [];
      bySid.set(sid, bucket);
    }
    bucket.push(entry);
  }
  return bySid;
}

function getConversationIndex(state: ConversationIndexState): Map<string, IndexedEntry[]> {
  const withRowHints = state === getState();
  const deletionRev = conversationDeletionRevision();
  if (
    cachedIndex &&
    cachedIndex.assistant === state.assistant &&
    cachedIndex.sessions === state.sessions &&
    cachedIndex.sessionSummaries === state.sessionSummaries &&
    cachedIndex.agentSummaries === state.agentSummaries &&
    cachedIndex.taskRows === state.taskRows &&
    cachedIndex.cardRowVersion === state.cardRowVersion &&
    cachedIndex.rev === state.rev &&
    cachedIndex.deletionRev === deletionRev &&
    cachedIndex.withRowHints === withRowHints
  ) {
    return cachedIndex.bySid;
  }
  const bySid = buildConversationIndex(state, withRowHints);
  cachedIndex = {
    assistant: state.assistant,
    sessions: state.sessions,
    sessionSummaries: state.sessionSummaries,
    agentSummaries: state.agentSummaries,
    taskRows: state.taskRows,
    cardRowVersion: state.cardRowVersion,
    rev: state.rev,
    deletionRev,
    withRowHints,
    bySid,
  };
  return bySid;
}

/** Resolves a conversation scheme link against a state-keyed O(1) index of all cached session sources
 *  (`assistant.conversations`, `sessions`, `sessionSummaries`, `agentSummaries`, `taskRows`, and `rowHints`).
 *  Exact `session_id` wins over `agy-<id>`; non-assistant Agent sessions open as Agents. */
export function resolveConversationMatch(
  ref: ConversationSchemeRef & { manager?: string },
  manager?: string,
  state: ConversationIndexState = getState(),
): ConversationResolution {
  const { assistant } = state;
  const wantManager = ref.manager ?? manager;
  const bySid = getConversationIndex(state);
  const agy = ref.sid.startsWith("agy-") ? "" : `agy-${ref.sid}`;

  let best: (IndexedEntry & { exact: boolean; sameMgr: boolean }) | undefined;
  const inspect = (bucket: IndexedEntry[] | undefined, exact: boolean) => {
    if (!bucket) return;
    for (const entry of bucket) {
      if (ref.mid && entry.row.machine_id !== ref.mid) continue;
      const sameMgr = !wantManager || sameManager(entry.owner, wantManager);
      if (
        !best ||
        (exact && !best.exact) ||
        (exact === best.exact && sameMgr && !best.sameMgr) ||
        (exact === best.exact && sameMgr === best.sameMgr && entry.assistant && !best.assistant)
      ) {
        best = { ...entry, exact, sameMgr };
      }
    }
  };
  inspect(bySid.get(ref.sid), true);
  if (agy) inspect(bySid.get(agy), false);

  if (!best) {
    const fallbackOwner = ref.manager ?? (wantManager && (!sameManager(wantManager, assistant?.manager) || otherManager(wantManager)) ? wantManager : undefined);
    return {
      matched: false,
      target: { kind: "conversation", sid: ref.sid, ...(ref.mid ? { mid: ref.mid } : {}), ...(fallbackOwner ? { manager: fallbackOwner } : {}) },
    };
  }
  if (!best.assistant && best.row.machine_id) {
    return { matched: true, row: best.row, target: { kind: "agent", mid: best.row.machine_id, sid: best.row.session_id } };
  }
  const mid = ref.mid ?? (best.row.machine_id && best.row.machine_id !== assistant?.machine_id ? best.row.machine_id : undefined);
  const owner = ref.manager ?? (!sameManager(best.owner, assistant?.manager) ? (best.owner || defaultManager()) : otherManager(best.owner));
  return {
    matched: true,
    row: best.row,
    target: { kind: "conversation", sid: best.row.session_id, ...(mid ? { mid } : {}), ...(owner ? { manager: owner } : {}) },
  };
}

/** Resolves a conversation scheme link against cached sessions: exact session_id wins, then `agy-<id>` for bare
 *  Antigravity conversation UUIDs; non-assistant Agent sessions open as Agents. */
export function resolveConversationTarget(
  ref: ConversationSchemeRef & { manager?: string },
  manager?: string,
  state: ConversationIndexState = getState(),
): ConversationTarget {
  return resolveConversationMatch(ref, manager, state).target;
}

/** Hub-relative app path for a resolved conversation target. */
export function conversationTargetPath(target: ConversationTarget): string {
  if (target.kind === "agent") return `/s/${encodeURIComponent(target.mid)}/${encodeURIComponent(target.sid)}`;
  const q = new URLSearchParams();
  if (target.mid) q.set("machine", target.mid);
  if (target.manager) q.set("manager", target.manager);
  const qs = q.toString();
  return `/persona/${encodeURIComponent(target.sid)}${qs ? `?${qs}` : ""}`;
}

const MAX_MISSED_LOOKUPS = 64;

const missedLookups = new Set<string>();
let lookupEpoch = 0;
let clickSequence = 0;
const lookupListeners = new Set<() => void>();

let cachedScopeMachines: State["machines"] | undefined;
let cachedScopeAssistantMid: string | undefined;
let cachedScopeAssistantMgr: string | undefined;
let cachedScopeRev: number | undefined;
let cachedScopeValue = "";

/** Pure, O(1)-cached lookup scope tied to account `rev`, assistant identity, and known machines so negative lookup
 *  entries invalidate automatically when switching accounts/hubs/managers or when a new machine connects. */
export function lookupScopeKey(state: Pick<State, "machines" | "assistant"> & Partial<Pick<State, "rev">>): string {
  const assistantMid = state.assistant?.machine_id;
  const assistantMgr = state.assistant?.manager;
  if (
    cachedScopeMachines === state.machines &&
    cachedScopeAssistantMid === assistantMid &&
    cachedScopeAssistantMgr === assistantMgr &&
    cachedScopeRev === state.rev
  ) {
    return cachedScopeValue;
  }
  const ids = state.machines.map((m) => `${m.id}:${m.manager ?? ""}`).sort().join(",");
  cachedScopeMachines = state.machines;
  cachedScopeAssistantMid = assistantMid;
  cachedScopeAssistantMgr = assistantMgr;
  cachedScopeRev = state.rev;
  cachedScopeValue = `${state.rev ?? 0}|${assistantMid ?? ""}|${assistantMgr ?? ""}|${ids}`;
  return cachedScopeValue;
}

function notifyLookupListeners() {
  lookupEpoch += 1;
  for (const fn of lookupListeners) fn();
}

/** Subscribes to confirmed conversation-scheme lookup misses so unresolved links can release pending state. */
export function subscribeConversationLookup(listener: () => void): () => void {
  lookupListeners.add(listener);
  return () => { lookupListeners.delete(listener); };
}

/** Snapshot revision of confirmed conversation-scheme lookup misses (for `useSyncExternalStore`). */
export function conversationLookupEpoch(): number {
  return lookupEpoch;
}

/** Test helper: clears bounded exact-lookup negative cache and index cache. */
export function resetConversationLookupCache() {
  missedLookups.clear();
  cachedIndex = null;
  cachedScopeMachines = undefined;
  clickSequence += 1;
  notifyLookupListeners();
}

function lookupCacheKey(
  ref: ConversationSchemeRef,
  manager: string | undefined,
  state: Pick<State, "machines" | "assistant"> & Partial<Pick<State, "rev">>,
): string {
  return `${lookupScopeKey(state)}\0${ref.mid ?? ""}\0${ref.sid}\0${manager ?? ""}`;
}

/** Pure snapshot check: whether an exact lookup already proved this target absent in the current hub/machine scope. */
export function isConfirmedConversationMiss(
  ref: ConversationSchemeRef,
  manager: string | undefined,
  state: Pick<State, "machines" | "assistant"> & Partial<Pick<State, "rev">> = getState(),
): boolean {
  return missedLookups.has(lookupCacheKey(ref, manager, state));
}

export function recordConversationLookupMiss(
  ref: ConversationSchemeRef,
  manager: string | undefined,
  state: Pick<State, "machines" | "assistant"> & Partial<Pick<State, "rev">> = getState(),
) {
  const key = lookupCacheKey(ref, manager, state);
  missedLookups.delete(key);
  missedLookups.add(key);
  if (missedLookups.size > MAX_MISSED_LOOKUPS) {
    const oldest = missedLookups.values().next().value;
    if (oldest !== undefined) missedLookups.delete(oldest);
  }
  notifyLookupListeners();
}

/** True during initial startup hydration before the hub's first refresh (including `/machines`) settles. */
export function isConversationHydrating(state: ConversationLookupState): boolean {
  return state.conn !== "offline" && !state.loaded;
}

/** Exact `/sessions?machine_id=...&session_id=...` lookup is gated strictly on `SESSIONS_LOOKUP_FEATURE`
 *  and waits until initial startup refresh (`state.loaded`) settles the machine roster. */
export function canExactLookup(ref: ConversationSchemeRef, state: ConversationLookupState): boolean {
  if (state.conn === "offline" || !state.loaded) return false;
  if (!state.features.includes(SESSIONS_LOOKUP_FEATURE)) return false;
  return Boolean(ref.mid || state.assistant?.machine_id || state.machines.length);
}

function isConversationPending(ref: ConversationSchemeRef, match: ConversationResolution, manager: string | undefined, state: ConversationLookupState): boolean {
  if (match.matched || isConfirmedConversationMiss(ref, manager, state)) return false;
  if (canExactLookup(ref, state)) return true;
  return isConversationHydrating(state);
}

/** Hub-relative app path for a resolved conversation match, or null while an unmatched target still awaits
 *  startup hydration or exact lookup so an off-page Agent is never committed to `/persona/<sid>`. */
export function conversationMatchPath(
  ref: ConversationSchemeRef,
  match: ConversationResolution,
  manager?: string,
  state: ConversationLookupState = getState(),
): string | null {
  if (isConversationPending(ref, match, manager, state)) return null;
  return conversationTargetPath(match.target);
}

/** Hub-relative app path for a conversation:// or persona://conversation/ link, or null for any other URL or while
 *  an unmatched target is still pending exact resolution. */
export function conversationSchemePath(url: string, manager?: string, state: ConversationLookupState = getState()): string | null {
  const ref = parseConversationScheme(url);
  if (!ref) return null;
  const match = resolveConversationMatch(ref, manager, state);
  return conversationMatchPath(ref, match, manager, state);
}

/** The href to put on an <a>: persona://session, conversation://, persona://conversation/, and links to this hub's
 *  own pages become in-app relative paths under BASE, so ⌘-click and long-press "Open in New Tab" stay on the current
 *  browser origin (never a loopback public_url when browsing remotely). Direct non-reactive callers always receive an
 *  operable fallback href for valid conversation:// URLs so links stay rendered and clickable (clickLink still runs
 *  hydration/exact lookup before navigating), while reactive callers use `useResolvedLink` / `conversationMatchPath`. */
export function linkHref(url: string, manager?: string): string | undefined {
  const raw = url.trim();
  const convRef = parseConversationScheme(raw);
  if (convRef) {
    const match = resolveConversationMatch(convRef, manager);
    return `${BASE}${conversationTargetPath(match.target)}`;
  }
  const r = linkRoute(raw);
  if (r.kind === "session") return `${BASE}/s/${encodeURIComponent(r.mid)}/${encodeURIComponent(r.sid)}`;
  if (r.kind === "app") return r.url;
  if (r.kind === "system") return safeSystemHref(raw);
  if (r.kind === "none") return isApiPath(raw) || isRelativeLink(raw) ? raw : undefined;
  if (r.kind === "page" && raw.startsWith("/")) return `${BASE}${r.path}`;
  if (r.kind === "agent" || r.kind === "task" || r.kind === "conversation" || r.kind === "page") {
    if (raw.startsWith("/")) {
      if (r.kind === "agent") return `${BASE}/s/${encodeURIComponent(r.mid)}/${encodeURIComponent(r.sid)}`;
      if (r.kind === "task") return `${BASE}/todos?id=${encodeURIComponent(r.id)}`;
      if (r.kind === "conversation") {
        const u = parse(raw, "https://hub.invalid");
        return `${BASE}/persona/${encodeURIComponent(r.sid)}${u?.search ?? ""}`;
      }
    }
    const safe = safeWebURL(raw);
    const su = safe ? parse(safe) : null;
    const hit = su ? matchHubPage(su, currentHubAddresses(BASE)) : null;
    if (su && hit) {
      const sameOrigin = typeof location !== "undefined" && Boolean(location.origin) && location.origin !== "null"
        && su.origin === location.origin && (!BASE || su.pathname === BASE || su.pathname.startsWith(BASE + "/"));
      return sameOrigin ? safe! : `${BASE}${hit.path}`;
    }
  }
  return safeWebURL(raw);
}

/** True when `url` is a valid conversation:// or persona://conversation/ link whose destination is still pending
 *  startup hydration or exact lookup (so callers keep rendering an operable link instead of hiding it). */
export function isPendingConversationLink(
  url: string | undefined,
  manager?: string,
  state: ConversationLookupState = getState(),
): boolean {
  if (!url) return false;
  const ref = parseConversationScheme(url);
  if (!ref) return false;
  const match = resolveConversationMatch(ref, manager, state);
  return conversationMatchPath(ref, match, manager, state) === null;
}

function needsManualTabOpen(e: React.SyntheticEvent, readyPath: string): boolean {
  if (typeof HTMLAnchorElement === "undefined" || !(e.currentTarget instanceof HTMLAnchorElement)) return false;
  return e.currentTarget.getAttribute("href") !== `${BASE}${readyPath}`;
}

function openReadyConversationInTab(readyPath: string, title: string | undefined, manager: string | undefined) {
  const targetUrl = `${BASE}${readyPath}`;
  if (typeof window !== "undefined" && typeof window.open === "function") {
    const opened = window.open(targetUrl, "_blank", "noopener,noreferrer");
    if (opened) return;
  }
  openLink(targetUrl, title, manager);
}

/** Starts fenced async resolution + navigation (or new-tab open) for a pending conversation:// link. */
export function startPendingConversationActivation(
  convRef: ConversationSchemeRef,
  title: string | undefined,
  manager: string | undefined,
  openInTab: boolean,
) {
  const startRev = getState().rev;
  let tab: Window | null = null;
  if (openInTab && typeof window !== "undefined" && typeof window.open === "function") {
    tab = window.open("", "_blank");
    if (tab) tab.opener = null;
  }
  const stillCurrent =
    openInTab && tab
      ? () => getState().rev === startRev && !tab.closed
      : (() => {
          const seq = ++clickSequence;
          const startHref = typeof location !== "undefined" ? location.href : "";
          return () => seq === clickSequence && getState().rev === startRev && (typeof location === "undefined" || location.href === startHref);
        })();
  void import("./conversation-lookup")
    .then((m) => m.resolveAndOpenConversationLink(convRef, title, manager, stillCurrent, openInTab, tab))
    .catch(() => {
      if (tab && !tab.closed) tab.close();
    });
}

/**
 * Click handler for an <a> that stays in the app when opensInApp(url) is true, without hijacking ⌘-click, middle-click
 * or shift-click on resolved links (which still open in a new tab using the href above). Unmatched conversation://
 * links wait for startup hydration and/or exact lookup before falling back to Persona so paged-out Agents open on
 * `/s/<machine>/<session>` for both plain and modifier clicks.
 */
export function clickLink(e: React.MouseEvent, url: string | undefined, title?: string, manager?: string) {
  if (!url || e.defaultPrevented || e.button !== 0 || e.altKey) return;
  const openInTab = e.metaKey || e.ctrlKey || e.shiftKey;
  const convRef = parseConversationScheme(url);
  if (convRef) {
    const state = getState();
    const match = resolveConversationMatch(convRef, manager, state);
    const readyPath = conversationMatchPath(convRef, match, manager, state);
    if (readyPath) {
      if (openInTab) {
        if (needsManualTabOpen(e, readyPath)) {
          e.preventDefault();
          openReadyConversationInTab(readyPath, title, manager);
        }
        return;
      }
      e.preventDefault();
      clickSequence += 1;
      openLink(`${BASE}${readyPath}`, title, manager);
      return;
    }
    e.preventDefault();
    startPendingConversationActivation(convRef, title, manager, openInTab);
    return;
  }
  if (openInTab || !opensInApp(url)) return;
  // Cancel any earlier pending conversation:// click even when this link opens in the side panel without changing location.href.
  clickSequence += 1;
  e.preventDefault();
  openLink(url, title, manager);
}

/** Middle-click handler for a pending conversation:// link that has no href yet. */
export function auxClickLink(e: React.MouseEvent, url: string | undefined, title?: string, manager?: string) {
  if (!url || e.defaultPrevented || e.button !== 1) return;
  const convRef = parseConversationScheme(url);
  if (!convRef) return;
  const state = getState();
  const match = resolveConversationMatch(convRef, manager, state);
  const readyPath = conversationMatchPath(convRef, match, manager, state);
  if (readyPath) {
    if (needsManualTabOpen(e, readyPath)) {
      e.preventDefault();
      openReadyConversationInTab(readyPath, title, manager);
    }
    return;
  }
  e.preventDefault();
  startPendingConversationActivation(convRef, title, manager, true);
}

/** Keyboard Enter activation for a pending conversation:// link (rendered with role="link" tabIndex={0} while href is pending). */
export function activatePendingLink(e: React.KeyboardEvent, url: string | undefined, title?: string, manager?: string) {
  if (!url || e.defaultPrevented || e.key !== "Enter" || e.repeat || e.altKey) return;
  const convRef = parseConversationScheme(url);
  if (!convRef) return;
  const state = getState();
  const match = resolveConversationMatch(convRef, manager, state);
  const readyPath = conversationMatchPath(convRef, match, manager, state);
  const openInTab = e.metaKey || e.ctrlKey || e.shiftKey;
  if (readyPath) {
    if (openInTab) {
      if (needsManualTabOpen(e, readyPath)) {
        e.preventDefault();
        openReadyConversationInTab(readyPath, title, manager);
      }
      return;
    }
    e.preventDefault();
    clickSequence += 1;
    openLink(`${BASE}${readyPath}`, title, manager);
    return;
  }
  e.preventDefault();
  startPendingConversationActivation(convRef, title, manager, openInTab);
}

// Registered by views/link/feishu-doc.ts once it loads, so prefetching a Feishu link does not pull that module onto
// the first screen.
let prefetcher: ((url: string, manager?: string) => void) | undefined;

export function setLinkPrefetcher(fn: (url: string, manager?: string) => void) {
  prefetcher = fn;
}

/** A link the pointer rests on: start reading it (as manager, as openLink would) so the panel opens on a finished page,
 *  or run a bounded exact lookup for an unmatched conversation:// link so paged-out Agents resolve before click. */
export function prefetchLink(url: string | undefined, manager?: string) {
  if (!url) return;
  const convRef = parseConversationScheme(url);
  if (convRef) {
    const state = getState();
    if (!resolveConversationMatch(convRef, manager, state).matched && canExactLookup(convRef, state)) {
      void import("./conversation-lookup").then((m) => m.lookupConversationScheme(convRef, manager, "prefetch"));
    }
    return;
  }
  if (opensInApp(url) && linkRoute(url).kind === "doc") prefetcher?.(url, manager);
}

/** Localized display label for a context reference's text, translating the cross-client WHOLE wire marker. */
export function contextTextLabel(text: string): string {
  return text === WHOLE ? t("lib-links.whole_document") : text;
}

/** "AI edit": the picked text and what to do with it, sent at once (LinkSheet.swift sendEdit). */
export function editMessage(r: Pick<ContextRef, "title" | "url" | "text" | "attrs">, ask: string): string {
  const a = ask.trim();
  return `${contextXML({ ...r, kind: "edit" })}\n\n${a ? t("lib-links.edit_with_ask", { ask: a }) : t("lib-links.edit_plain")}`;
}

export function activeComposer(): ComposerHandle | undefined {
  return composers[composers.length - 1];
}

/** The active composer if it can send now. */
export function usableComposer(): ComposerHandle | undefined {
  const c = activeComposer();
  return c && (c.ready?.() ?? true) ? c : undefined;
}

/** Runs `run` with the composer for `key` once it mounts (now, if it is mounted); after `ms` gives up (`expired`). */
export function whenComposer(key: string | undefined, run: (c: ComposerHandle) => void, expired?: () => void, ms = 8000) {
  const now = key === undefined ? activeComposer() : composers.find((c) => c.key === key);
  if (now) {
    run(now);
    return;
  }
  const w = { key, run };
  waiting.push(w);
  setTimeout(() => {
    const i = waiting.indexOf(w);
    if (i < 0) return;
    waiting.splice(i, 1);
    expired?.();
  }, ms);
}
