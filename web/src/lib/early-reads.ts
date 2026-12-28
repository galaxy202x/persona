import { currentLanguage, preferredLanguage, t } from "../i18n";
import { api, ApiError, credentialOwner, getToken, sessionPath } from "./api";
import { BASE } from "./base";
import { compatibleEnvelope } from "./compatibility";
import { clientInstance } from "./device-id";
import { DEV_MODE_KEY } from "./early-contract";
import type { EarlyWire, PersonaEarlyReads } from "./early-reads-global";
import { intercepted } from "./edge-auth";
import { feedCacheScope, mainConversationMachine, readFeedCache, readMemoryPage } from "./feed-cache";
import { isMainConversationAddress } from "./first-screen-gate";
import { chosenManager, defaultKnown, defaultManager, MANAGER_HEADER, managerHeaderFor } from "./manager-choice";
import type { AssistantInfo, ItemsPage } from "./types";

export const PAGE = "turns=2&fold_work=1&lazy_images=1";

export interface ItemsTimelineQuery {
  meta?: boolean;
  /** undefined/null: no effective policy, so the legacy fold_background path remains in use. "" means a policy with
   *  every class outside; a nonempty value selects exactly those classes and never adds fold_background. */
  foldClasses?: string | null;
}

export function itemsPageQuery(foldBackground = false, timeline?: ItemsTimelineQuery): string {
  let query = PAGE;
  if (timeline?.meta) query += "&timeline_meta=1";
  const classes = timeline?.foldClasses;
  if (classes) query += `&fold_classes=${classes}`;
  else if (classes == null && foldBackground) query += "&fold_background=1";
  return query;
}

const MAX_AGE_MS = 15_000;
type AssistantContext = { owner: string; token: string; page: string; route: string };
type MainRoute = Pick<AssistantInfo, "manager" | "main" | "main_machine_id" | "main_background_folded" | "main_background_to_notifications"> & { startup_route: true };
type EarlyProfile = MainRoute | (AssistantInfo & { startup_route?: false });
type AssistantAnswer = { body: EarlyProfile; etag: string | null | undefined };
type EarlyContext = AssistantContext & {
  lang: ReturnType<typeof preferredLanguage>;
  at: number;
};
let assistant: (EarlyContext & { answer: Promise<AssistantAnswer> }) | undefined;
let items: (EarlyContext & { path: string; itemRoute: string; query: string; answer: Promise<ItemsPage> }) | undefined;
let pendingItemReads: Set<string> | undefined;

function readEarly<T>(path: string, { owner, token, lang }: EarlyContext, route: string, onOK?: (headers: Headers) => void): Promise<T> {
  return api<T>(path, {
    cache: "no-store",
    token,
    tokenOwner: owner,
    skipManagerSelection: true,
    headers: { "Accept-Language": lang, ...(route && { [MANAGER_HEADER]: route }) },
    // Leave sign-in handling and GET deduplication to the ordinary read.
    isAuthContextCurrent: () => false,
    onResponse: (headers, code) => {
      if (code !== 200) throw new ApiError(code, `HTTP ${code}`, {}, false);
      onOK?.(headers);
    },
  });
}

function currentContext(owner: string, token = getToken()): AssistantContext {
  return { owner, token, page: chosenManager() ?? "", route: managerHeaderFor("/assistant") ?? "" };
}

function matches(early: EarlyContext, { owner, token, page, route }: AssistantContext, lang = currentLanguage()): boolean {
  return early.owner === owner && early.token === token && early.page === page && early.route === route
    && early.lang === lang && Date.now() - early.at <= MAX_AGE_MS;
}

function startItems(context: EarlyContext, mid: string, sid: string, readPaths?: ReadonlySet<string>, foldBackground = false): void {
  const path = sessionPath(mid, sid);
  if (readPaths?.has(path)) return;
  const itemRoute = managerHeaderFor(path) ?? "";
  const at = Date.now();
  const query = itemsPageQuery(foldBackground);
  const answer = readEarly<ItemsPage>(`${path}/items?${query}`, context, itemRoute);
  void answer.catch(() => {});
  items = { ...context, at, path, itemRoute, query, answer };
}

function startupContext(): EarlyContext | undefined {
  if (!isMainConversationAddress()) return;
  const token = getToken();
  const { search, hash } = window.location;
  if (!token || new URLSearchParams(search).has("token") || new URLSearchParams(hash.slice(1)).has("token")) return;
  try {
    if (localStorage.getItem(DEV_MODE_KEY) !== null) return;
  } catch {
    // Storage may be blocked.
  }
  return { ...currentContext(credentialOwner(), token), lang: preferredLanguage(), at: Date.now() };
}

function canTakePreload(preload: PersonaEarlyReads, context: EarlyContext): boolean {
  return preload.v === 1 && preload.token === context.token && preload.lang === context.lang
    && preload.manager === context.route && preload.base === BASE && preload.instance === clientInstance
    && preload.assistant.url === `${BASE}/api/v1/assistant?startup=1&view=main-route` && context.at - preload.assistant.at <= MAX_AGE_MS;
}

function decodeAssistant(wire: EarlyWire | null): AssistantAnswer {
  if (!wire) throw new Error("Startup assistant request failed");
  if (intercepted({ ...wire, headers: new Headers({ "Content-Type": wire.contentType }) })) {
    throw new ApiError(wire.status || 401, t("lib-api.hub_no_response"), {}, false);
  }
  if (wire.status !== 200) throw new ApiError(wire.status, `HTTP ${wire.status}`, {}, false);
  return { body: compatibleEnvelope(JSON.parse(wire.text) as EarlyProfile), etag: wire.etag };
}

function readAssistantEarly(context: EarlyContext): Promise<AssistantAnswer> {
  let etag: string | null | undefined;
  return readEarly<EarlyProfile>("/assistant?startup=1&view=main-route", context, context.route, (headers) => {
    etag = headers.get("ETag");
  }).then((body) => ({ body, etag }));
}

export function startEarlyReads(): void {
  const preload = window.__personaEarlyReads;
  delete window.__personaEarlyReads;
  const context = startupContext();
  if (!context) {
    preload?.assistant.abort();
    return;
  }
  let at = context.at;
  let answer: Promise<AssistantAnswer>;
  if (preload && canTakePreload(preload, context)) {
    at = preload.assistant.at;
    answer = preload.assistant.answer.then(decodeAssistant);
  } else {
    preload?.assistant.abort();
    answer = readAssistantEarly(context);
  }
  void answer.catch(() => {});
  assistant = { ...context, at, answer };

  const cached = readFeedCache(feedCacheScope());
  if (cached && (cached.manager ?? "") === context.page) {
    startItems(context, cached.machineID, cached.sessionID);
  } else {
    const readPaths = pendingItemReads = new Set<string>();
    void answer.then(({ body }) => {
      if (!body.main || !isMainConversationAddress() || !matches(context, currentContext(credentialOwner()), preferredLanguage())) return;
      const manager = context.route || (defaultKnown() ? defaultManager() : "");
      if (manager && body.manager && body.manager !== manager) return;
      const mid = body.startup_route ? body.main_machine_id : mainConversationMachine(body);
      // Match ChatView's main-page query when the profile supplies the fold preference.
      if (mid) startItems(context, mid, body.main, readPaths,
        body.main_background_folded === true && !body.main_background_to_notifications);
    }).catch(() => {}).finally(() => {
      if (pendingItemReads === readPaths) pendingItemReads = undefined;
    });
  }
}

export function takeEarlyAssistant(context: AssistantContext): Promise<AssistantAnswer> | undefined {
  const early = assistant;
  assistant = undefined;
  if (!early || !matches(early, context)) return undefined;
  return early.answer;
}

/** The roster can open the chat and send its first items read while the assistant request is pending. */
export function noteItemsRead(path: string): void {
  pendingItemReads?.add(path);
}

/** Warms the first page of a session's transcript on pointer-down so useTranscript's takeEarlyItems reuses it on click. */
export function prefetchSessionItems(mid: string, sid: string): void {
  if (!mid || !sid) return;
  if ((globalThis as { navigator?: { connection?: { saveData?: boolean } } }).navigator?.connection?.saveData) return;
  const token = getToken();
  if (!token) return;
  if (readMemoryPage(feedCacheScope(), mid, sid)) return;
  const path = sessionPath(mid, sid);
  const context: EarlyContext = { ...currentContext(credentialOwner(), token), lang: currentLanguage(), at: Date.now() };
  if (items && items.path === path && matches(items, context, context.lang)) return;
  startItems(context, mid, sid);
}

export function takeEarlyItems(
  path: string, owner: string,
  { replacing = false, foldBackground = false, query, peek }: { replacing?: boolean; foldBackground?: boolean; query?: string; peek?: boolean } = {},
): Promise<ItemsPage> | undefined {
  const early = items;
  if (!early) return undefined;
  if (Date.now() - early.at > MAX_AGE_MS) {
    items = undefined;
    return undefined;
  }
  // Startup and hover reads never request display metadata, so `timeline_meta=1` is the only safe difference: it
  // does not change the returned items or folds. fold_classes/fold_background differences never match.
  const expectedQuery = (query ?? itemsPageQuery(foldBackground)).replace("&timeline_meta=1", "");
  if (early.path !== path || replacing || early.query !== expectedQuery) return undefined;
  if (!peek) items = undefined;
  if (!matches(early, currentContext(owner)) || early.itemRoute !== (managerHeaderFor(path) ?? "")) return undefined;
  return early.answer;
}
