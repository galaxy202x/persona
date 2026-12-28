import { t } from "../i18n";
import { api, ApiError } from "./api";
import { BASE } from "./base";
import { availableConversation } from "./conversation-deleted";
import {
  canExactLookup,
  conversationMatchPath,
  conversationTargetPath,
  isConfirmedConversationMiss,
  isConversationHydrating,
  lookupScopeKey,
  recordConversationLookupMiss,
  resolveConversationMatch,
  type ConversationSchemeRef,
} from "./link-more";
import { openLink } from "./links";
import { defaultManager, MANAGER_HEADER, sameManager } from "./manager-choice";
import type { ListPage } from "./session-list";
import { getState, rememberSessionRow, subscribe, type State } from "./store";
import type { Session } from "./types";

const MAX_LOOKUP_MACHINES = 8;
const MAX_PREFETCH_INFLIGHT = 3;
const ERROR_COOLDOWN_MS = 5_000;
const MAX_ERROR_COOLDOWNS = 64;
const HYDRATE_WAIT_MS = 1_500;
const MAX_SCOPE_RETRIES = 2;
const ARCHIVES_FEATURE = "agent_session_archives";

export type ConversationLookupOutcome = "hit" | "miss" | "truncated" | "unsupported" | "error" | "stale" | "rescope";

const inFlightLookups = new Map<string, Promise<ConversationLookupOutcome>>();
const recentErrors = new Map<string, number>();
let prefetchInFlight = 0;

function lookupKey(ref: ConversationSchemeRef, manager: string | undefined, state: Pick<State, "rev" | "machines" | "assistant">): string {
  return `${lookupScopeKey(state)}\0${ref.mid ?? ""}\0${ref.sid}\0${manager ?? ""}`;
}

function recordRecentError(key: string) {
  recentErrors.delete(key);
  recentErrors.set(key, Date.now());
  if (recentErrors.size > MAX_ERROR_COOLDOWNS) {
    const oldest = recentErrors.keys().next().value;
    if (oldest !== undefined) recentErrors.delete(oldest);
  }
}

function inErrorCooldown(key: string): boolean {
  const at = recentErrors.get(key);
  if (at === undefined) return false;
  if (Date.now() - at > ERROR_COOLDOWN_MS) {
    recentErrors.delete(key);
    return false;
  }
  return true;
}

/** Test helper: clears in-flight lookup map and error cooldowns. */
export function resetConversationLookupRuntime() {
  inFlightLookups.clear();
  recentErrors.clear();
  prefetchInFlight = 0;
}

function isValidExactPage(page: ListPage<Session> | undefined): page is ListPage<Session> {
  return Boolean(
    page &&
      Array.isArray(page.sessions) &&
      Array.isArray(page.remove) &&
      page.remove.length === 0 &&
      page.has_more === false &&
      page.next_cursor === undefined &&
      typeof page.revision === "string" &&
      page.revision.length > 0 &&
      page.sessions.length <= 1 &&
      page.total === page.sessions.length,
  );
}

function isUnsupportedLookupError(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    ([405, 501].includes(error.status) || ["unsupported", "unsupported_feature", "not_supported"].includes(error.code ?? ""))
  );
}

function isNotVisibleError(error: unknown): boolean {
  return error instanceof ApiError && (error.status === 403 || error.status === 404);
}

function candidateMachines(
  ref: ConversationSchemeRef & { manager?: string },
  manager: string | undefined,
  state: Pick<State, "assistant" | "machines">,
): { machines: string[]; truncated: boolean; headerManager: string | undefined } {
  if (ref.mid) {
    const known = state.machines.find((m) => m.id === ref.mid);
    const headerManager = ref.manager ?? (known ? (sameManager(known.manager, defaultManager()) ? undefined : known.manager) : manager);
    return { machines: [ref.mid], truncated: false, headerManager };
  }
  const scope = ref.manager ?? manager ?? state.assistant?.manager;
  const headerManager = scope && !sameManager(scope, defaultManager()) ? scope : undefined;
  const seen = new Set<string>();
  const eligible: string[] = [];
  const push = (id: string | undefined) => {
    if (!id || seen.has(id)) return;
    seen.add(id);
    eligible.push(id);
  };
  if (state.assistant?.machine_id && sameManager(state.assistant.manager, scope)) {
    push(state.assistant.machine_id);
  }
  for (const m of state.machines) {
    if (m.online && sameManager(m.manager, scope)) push(m.id);
  }
  for (const m of state.machines) {
    if (sameManager(m.manager, scope)) push(m.id);
  }
  return {
    machines: eligible.slice(0, MAX_LOOKUP_MACHINES),
    truncated: eligible.length > MAX_LOOKUP_MACHINES,
    headerManager,
  };
}

/** Bounded, deduplicated exact lookup for an unmatched conversation:// link. Populates `rowHints` via
 *  `rememberSessionRow` on hit, or caches a bounded negative result on confirmed miss; fenced against account reset. */
export function lookupConversationScheme(
  ref: ConversationSchemeRef & { manager?: string },
  manager?: string,
  mode: "click" | "prefetch" = "click",
): Promise<ConversationLookupOutcome> {
  const state = getState();
  if (resolveConversationMatch(ref, manager, state).matched) return Promise.resolve("hit");
  if (!canExactLookup(ref, state)) return Promise.resolve("miss");
  if (isConfirmedConversationMiss(ref, manager, state)) return Promise.resolve("miss");
  const key = lookupKey(ref, manager, state);
  const existing = inFlightLookups.get(key);
  if (existing) return existing;
  if (mode === "prefetch" && (prefetchInFlight >= MAX_PREFETCH_INFLIGHT || inErrorCooldown(key))) {
    return Promise.resolve("error");
  }

  const { machines, truncated, headerManager } = candidateMachines(ref, manager, state);
  if (!machines.length) {
    recordConversationLookupMiss(ref, manager, state);
    return Promise.resolve("miss");
  }
  const startRev = state.rev;
  const startScope = lookupScopeKey(state);
  const candidates = ref.sid.startsWith("agy-") ? [ref.sid] : [ref.sid, `agy-${ref.sid}`];
  const includeArchived = state.features.includes(ARCHIVES_FEATURE);
  const headers = headerManager ? { [MANAGER_HEADER]: headerManager } : undefined;
  const countedPrefetch = mode === "prefetch";
  if (countedPrefetch) prefetchInFlight += 1;

  const run = (async (): Promise<ConversationLookupOutcome> => {
    let anyError = false;
    let unsupported = false;
    try {
      for (const sid of candidates) {
        const hits: Session[] = [];
        await Promise.all(
          machines.map(async (mid) => {
            const params = new URLSearchParams({
              summary: "1",
              limit: "1",
              machine_id: mid,
              session_id: sid,
              ...(includeArchived ? { include_archived: "1" } : {}),
            });
            try {
              const page = await api<ListPage<Session>>(`/sessions?${params}`, headers ? { headers } : undefined);
              if (!isValidExactPage(page)) {
                unsupported = true;
                return;
              }
              const found = page.sessions[0];
              if (found && found.machine_id === mid && found.session_id === sid && availableConversation(found)) {
                hits.push(found);
              }
            } catch (error) {
              if (isUnsupportedLookupError(error)) unsupported = true;
              else if (!isNotVisibleError(error)) anyError = true;
            }
          }),
        );
        if (getState().rev !== startRev) return "stale";
        if (hits.length) {
          for (const found of hits) rememberSessionRow(found);
          recentErrors.delete(key);
          if (resolveConversationMatch(ref, manager).matched) return "hit";
        }
        if (unsupported) return "unsupported";
        if (lookupScopeKey(getState()) !== startScope) return "rescope";
      }
      const latest = getState();
      if (latest.rev !== startRev) return "stale";
      if (lookupScopeKey(latest) !== startScope) return "rescope";
      if (anyError) {
        recordRecentError(key);
        return "error";
      }
      if (truncated) return "truncated";
      recordConversationLookupMiss(ref, manager, latest);
      return "miss";
    } finally {
      inFlightLookups.delete(key);
      if (countedPrefetch) prefetchInFlight = Math.max(0, prefetchInFlight - 1);
    }
  })();

  inFlightLookups.set(key, run);
  return run;
}

function waitForHydration(ref: ConversationSchemeRef, manager: string | undefined, startRev: number): Promise<void> {
  const state = getState();
  if (state.rev !== startRev || !isConversationHydrating(state) || resolveConversationMatch(ref, manager, state).matched) {
    return Promise.resolve();
  }
  return new Promise((resolve) => {
    let done = false;
    const finish = () => {
      if (done) return;
      done = true;
      clearTimeout(timer);
      off();
      resolve();
    };
    const off = subscribe(() => {
      const next = getState();
      if (next.rev !== startRev || !isConversationHydrating(next) || resolveConversationMatch(ref, manager, next).matched) {
        finish();
      }
    });
    const timer = setTimeout(finish, HYDRATE_WAIT_MS);
  });
}

function closeBlankTab(tab: Window | null | undefined) {
  if (tab && !tab.closed) tab.close();
}

function openResolvedTarget(
  targetUrl: string,
  title: string | undefined,
  manager: string | undefined,
  openInTab: boolean,
  tab: Window | null | undefined,
) {
  if (openInTab) {
    if (tab != null) {
      if (!tab.closed) tab.location.href = targetUrl;
      return;
    }
    if (typeof window !== "undefined" && typeof window.open === "function") {
      const opened = window.open(targetUrl, "_blank", "noopener,noreferrer");
      if (opened) return;
    }
  }
  openLink(targetUrl, title, manager);
}

async function notifyResolutionFailed(startRev: number, stillCurrent: () => boolean) {
  try {
    const { toast } = await import("../ui/atoms");
    if (getState().rev !== startRev || !stillCurrent()) return;
    toast(t("spaces.load_failed"), "error");
  } catch {
    // Non-DOM test environments without toast UI.
  }
}

/** Resolves a pending conversation:// click after startup hydration and/or exact lookup, only navigating while
 *  `stillCurrent()` holds, and surfacing an error toast instead of silently swallowing failed activations. */
export async function resolveAndOpenConversationLink(
  ref: ConversationSchemeRef,
  title: string | undefined,
  manager: string | undefined,
  stillCurrent: () => boolean,
  openInTab = false,
  tab?: Window | null,
): Promise<void> {
  const startRev = getState().rev;
  if (!stillCurrent()) {
    closeBlankTab(tab);
    return;
  }
  await waitForHydration(ref, manager, startRev);
  if (!stillCurrent()) {
    closeBlankTab(tab);
    return;
  }
  let next = resolveConversationMatch(ref, manager);
  if (next.matched) {
    openResolvedTarget(`${BASE}${conversationTargetPath(next.target)}`, title, manager, openInTab, tab);
    return;
  }
  const afterState = getState();
  if (canExactLookup(ref, afterState)) {
    for (let attempt = 0; attempt <= MAX_SCOPE_RETRIES; attempt += 1) {
      const outcome = await lookupConversationScheme(ref, manager, "click");
      if (!stillCurrent() || outcome === "stale") {
        closeBlankTab(tab);
        return;
      }
      next = resolveConversationMatch(ref, manager);
      if (next.matched || outcome === "miss" || outcome === "unsupported") {
        openResolvedTarget(`${BASE}${conversationTargetPath(next.target)}`, title, manager, openInTab, tab);
        return;
      }
      if (outcome !== "rescope" || !canExactLookup(ref, getState())) break;
    }
    await notifyResolutionFailed(startRev, stillCurrent);
    closeBlankTab(tab);
    return;
  }
  const ready = conversationMatchPath(ref, next, manager, afterState);
  if (ready) {
    openResolvedTarget(`${BASE}${ready}`, title, manager, openInTab, tab);
    return;
  }
  await notifyResolutionFailed(startRev, stillCurrent);
  closeBlankTab(tab);
}
