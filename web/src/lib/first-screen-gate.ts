import type { Route } from "./router";
import { stripBase } from "./base";

// Give the newest page time after fetch takes it, even if the browser queues it for a connection.
const ITEMS_WAIT_MS = 4_000;
// Bound sidebar starvation even if assistant startup never gets as far as requesting items.
const MAX_WAIT_MS = 10_000;
let release: (() => void) | undefined;
const firstMessages = new Promise<void>((resolve) => { release = resolve; });
let itemsTimer: ReturnType<typeof setTimeout> | undefined;
let absoluteTimer: ReturnType<typeof setTimeout> | undefined;
let mainScreen = false;

// A throttled transcript can outlast the sidebar's four seconds. Give it up to ten seconds after startup
// strings arrive, while bounding the wait for background lazy code if the hub never answers.
const REST_CATALOG_MAX_WAIT_MS = 10_000;
let releaseRest: (() => void) | undefined;
let askedByInput = false;

export function isMainConversationAddress(): boolean {
  const { pathname, hash } = window.location;
  const path = stripBase(pathname);
  return /^\/(?:persona\/?)?$/.test(path) && !/^#\/?authorize-browser(?:\?|$)/.test(hash);
}

export function deferMainRestCatalog(): Promise<void> | undefined {
  if (!isMainConversationAddress()) return undefined;
  return new Promise<void>((resolve) => {
    const events = new AbortController();
    const options = { capture: true, signal: events.signal };
    const deadline = setTimeout(openRestCatalogGate, REST_CATALOG_MAX_WAIT_MS);
    releaseRest = () => {
      clearTimeout(deadline);
      events.abort();
      releaseRest = undefined;
      resolve();
    };
    // Capture intent even if an overlay stops the event from bubbling.
    const byInput = () => {
      askedByInput = true;
      openRestCatalogGate();
    };
    window.addEventListener("pointerdown", byInput, options);
    window.addEventListener("keydown", byInput, options);
  });
}

/** Whether a press or a key opened the gate, so somebody may be waiting for what comes through it. */
export function restCatalogAskedByInput(): boolean {
  return askedByInput;
}

export function openRestCatalogGate(): void {
  releaseRest?.();
}

export function isFirstScreenGateOpen(): boolean {
  return release === undefined;
}

/** The app has mounted its main conversation and its first items are still due. */
export function isMainFirstScreenPending(): boolean {
  return mainScreen && !isFirstScreenGateOpen();
}

export function afterFirstMessages(): Promise<void> {
  if (release) absoluteTimer ??= setTimeout(releaseSidebar, MAX_WAIT_MS);
  return firstMessages;
}

/** Run now unless the main conversation's first messages are pending. */
export function whenFirstMessages(run: () => void): () => void {
  return schedule(run, isMainFirstScreenPending() ? afterFirstMessages() : undefined);
}

function schedule(run: () => void, ready?: Promise<void>): () => void {
  if (!ready) {
    run();
    return () => {};
  }
  let cancelled = false;
  void ready.then(() => {
    if (!cancelled) run();
  });
  return () => { cancelled = true; };
}

export function startFirstScreenItemsCap(): void {
  if (release) itemsTimer ??= setTimeout(releaseSidebar, ITEMS_WAIT_MS);
}

export function openFirstScreenGate(): void {
  openRestCatalogGate();
  releaseSidebar();
}

function releaseSidebar(): void {
  if (!release) return;
  clearTimeout(itemsTimer);
  clearTimeout(absoluteTimer);
  release();
  release = undefined;
}

export function openFirstScreenGateForRoute(route: Route): void {
  if (route.name !== "persona" || route.sid) openFirstScreenGate();
  else mainScreen = true;
}

// Automatic reads and the device timezone write can each build an expensive
// profile or inbox. Give the first sidebar request up to a second alone.
// Direct navigation and explicit usage reads do not depend on this promise.
let sidebar: Promise<void> | undefined;
export function afterStartupSidebar(): Promise<void> {
  return afterFirstMessages().then(() => sidebar);
}

export function whenStartupSidebar(run: () => void): () => void {
  return schedule(run, isMainFirstScreenPending() ? afterStartupSidebar() : sidebar);
}

/** On the main screen, let the socket advertise the task contract before
 * choosing a transport. A late hello must still reconcile a speculative read. */
export function startupSidebarRead(current: () => boolean, read: () => Promise<void>) {
  let greeted = false;
  let started: Promise<void> | undefined;
  const ready = afterFirstMessages();
  let releaseSidebarWork!: () => void;
  const waiting = new Promise<void>(resolve => { releaseSidebarWork = resolve; });
  sidebar = waiting;
  let cap: ReturnType<typeof setTimeout>;
  const finish = () => {
    clearTimeout(cap);
    if (sidebar === waiting) sidebar = undefined;
    releaseSidebarWork();
  };
  void ready.then(() => {
    if (!current()) return finish();
    cap = setTimeout(finish, 1000);
    if (!greeted) started = read().catch(() => {}).finally(finish);
  });
  return async () => {
    greeted = true;
    await ready;
    if (started) await started;
    try {
      if (current()) await read();
    } finally {
      finish();
    }
  };
}
