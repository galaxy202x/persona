import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import { readFile } from "node:fs/promises";
import { registerHooks } from "node:module";
import { join } from "node:path";
import test from "node:test";
import ts from "typescript";
import { runInNewContext } from "node:vm";
import type { BrowserWindow } from "electron";
import { appMenuTemplate } from "../src/app-menu.js";
import { parseConnectInput, parsePairCodeReply, parsePairingParams, usesViaPairing, validateCandidateURL } from "../src/connect-input.js";
import { classifyConnectError } from "../src/connect-errors.js";
import { EntryPreferences } from "../src/entry-preferences.js";
import { fileMenuTarget, localFile } from "../src/file-menu.js";
import { AdminWindow, isHubAdmin, keepNavigation, openNewWindowLink } from "../src/hub-links.js";
import {
  HubRoutePreferences,
  buildSavedHubRoute,
  isConnectivityFailureError,
  parseSavedHubRoute,
  pickRoute,
  raceCandidates,
  routeCandidates,
} from "../src/hub-route.js";
import { HubWindowLifecycle, installHubBadgeReset } from "../src/hub-window-lifecycle.js";
import {
  HTML_SANDBOX_FRAME_MARKER,
  HTML_SANDBOX_MAX_DIMENSION,
  HTML_SANDBOX_MAX_HTML_BYTES,
  HTML_SANDBOX_MAX_TEXT_LENGTH,
  HTML_SANDBOX_MAX_VIEWS,
  HTML_SANDBOX_MODE,
  HTML_SANDBOX_PARTITION,
  allowDetachedSandboxRequest,
  allowHubSessionRequest,
  encodeDetachedHtmlDataURL,
  isAllowedBridgeOpenURL,
  isAllowedInlineDataSubresource,
  isSandboxedFrame,
  parseOpenDetachedOptions,
  parseUpdateDetachedOptions,
  prepareDetachedHtmlDocument,
  shouldBlockFrameNavigation,
  unverifiedHtmlSandboxStatus,
  verifyHtmlSandboxPolicies,
} from "../src/html-sandbox-policy.js";
import type { FrameLike } from "../src/html-sandbox-policy.js";
import { DesktopIPCOwner } from "../src/ipc-owner.js";
import { islandState } from "../src/island-model.js";
import { liveMenu, parseLive } from "../src/live.js";
import { PageRoutes } from "../src/page-routes.js";
import { DesktopRinger, parseRing } from "../src/ring.js";
import { LIVE, NATIVE_ROLES, SHORTCUTS, TRAY, UPDATE, ZOOM, zoomRoles } from "../src/shell-actions.js";
import { SETUP_URL } from "../src/setup-page.js";
import { loadStrings, desktopLocale } from "../src/strings.js";
import { allowPinnedSessionRequest, isValidPin } from "../src/tls-pin.js";
import { openDesktop, trayTemplate } from "../src/tray-menu.js";
import { UpdateController, reduceUpdate, updateMenu } from "../src/update-state.js";
import { externalBrowserURL, hubRoute, inHub, parseDeepLink, parseHubAddress } from "../src/urls.js";
import { WindowZoom } from "../src/window-zoom.js";
import { restoreWindow } from "../src/window-state.js";

/**
 * Wave 1 B4 Part 1 (#40625): Desktop local verification aligned with docs/review/ux-invariants.md
 * (U1-U6, R4-R5) and desktop/REVIEW.md.
 *
 * Applicability boundaries (no overclaim):
 * - Desktop is the Electron shell around the hub-hosted Web renderer. Chat and object-level UI clauses are
 *   owned by the hosted Web UI (web/e2e/ui/ux-invariants-u1-u6.spec.ts): history scroll, streaming Markdown
 *   fixtures, optimistic-send reconciliation, archive Undo, card evaluation/fallback, supervision-marker
 *   folding, cross-locale Interrupted/Handled status and U6 placement/focus geometry.
 * - Apple owns its native approval cards, ChatStore reconciliation, StreamChunks/card evaluation and the
 *   Apple-specific repro pins (apple/PersonaTests/UXInvariantsTests.swift). The browser-extension clipper
 *   owns its own admission, draft-queue, context XML and annotation invariants
 *   (browser-extension/test/ux-invariants.test.mjs).
 * - This suite runs the real production modules under desktop/src. Modules that import Electron
 *   main-process APIs are loaded through the same minimal Electron platform seam used by the existing
 *   desktop tests; no logic under test is reimplemented or shadowed here.
 * - Desktop-owned clauses verified here: single-owner IPC / pairing / sandbox auth (U1/U2), notification,
 *   ring, admin-window and update/error truthfulness (U2/U3), recovery, route, deep-link and window-state
 *   reconciliation (U4), detached HTML sandbox and preload capability fallback (U5), menu/entry
 *   governance (U6), and deterministic shell work/size caps (R4/R5). Web CLS/INP measurements stay with
 *   the hosted Web UI and the changed_ratchets/ui_placement_ratchet CI gates; this shell suite verifies
 *   its own bounded projections and state with no wall-clock timing thresholds.
 */

const LOCALES = join(import.meta.dirname, "..", "..", "src", "locales");
const SRC = join(import.meta.dirname, "..", "..", "src");

// ---------------------------------------------------------------------------
// Minimal Electron platform seams for the IPC modules under test.
// ---------------------------------------------------------------------------

class FakeNotification extends EventEmitter {
  static isSupported(): boolean { return true; }
  shown = false;
  closed = false;
  constructor(readonly options: Record<string, unknown>) {
    super();
    ipcStubState().notifications.push(this);
  }
  show(): void {
    const state = ipcStubState();
    if (state.failNextShow) {
      state.failNextShow = false;
      throw new Error("notification unavailable");
    }
    this.shown = true;
  }
  close(): void {
    if (this.closed) return;
    this.closed = true;
    this.emit("close");
  }
}

interface FakeFrame {
  url: string;
  detached?: boolean;
  frameTreeNodeId?: number;
}

interface FakeWebContents extends EventEmitter {
  mainFrame: FakeFrame | null;
  destroyed: boolean;
  isDestroyed(): boolean;
  send(channel: string, payload: unknown): void;
}

interface FakeWindow extends EventEmitter {
  webContents: FakeWebContents & { mainFrame: FakeFrame | null };
  destroyed: boolean;
  isDestroyed(): boolean;
}

interface IpcEvent {
  sender: FakeWebContents;
  senderFrame: FakeFrame | null;
  returnValue?: unknown;
}

type IpcListener = (event: IpcEvent, ...args: unknown[]) => void;
type IpcHandler = (event: IpcEvent, ...args: unknown[]) => unknown;

interface IpcStubState {
  notifications: FakeNotification[];
  failNextShow: boolean;
  Notification: typeof FakeNotification;
  app: EventEmitter & {
    getAppPath(): string;
    getLoginItemSettings(): { openAtLogin: boolean; status: string };
    setLoginItemSettings(): void;
    setBadgeCount(count: number): boolean;
    dock: { setBadge(): void };
  };
  ipcMain: {
    listeners: Map<string, IpcListener[]>;
    handlers: Map<string, IpcHandler>;
    on(channel: string, fn: IpcListener): void;
    removeAllListeners(channel: string): void;
    removeListener(channel: string, fn: IpcListener): void;
    handle(channel: string, fn: IpcHandler): void;
    removeHandler(channel: string): void;
  };
}

const IPC_STUB_KEY = "__personaDesktopUxInvariantsIpcStub";
let ipcStubSeq = 0;

function ipcStubState(): IpcStubState {
  const state = (globalThis as Record<string, unknown>)[IPC_STUB_KEY] as IpcStubState | undefined;
  assert.ok(state, "IPC stub state must be installed for this test");
  return state;
}

function createFakeWindow(url: string): FakeWindow {
  const webContents = Object.assign(new EventEmitter(), {
    mainFrame: { url, detached: false } as FakeFrame | null,
    destroyed: false,
    isDestroyed() { return webContents.destroyed; },
    send() {},
  });
  const win = Object.assign(new EventEmitter(), {
    webContents,
    destroyed: false,
    isDestroyed() { return win.destroyed; },
  });
  return win;
}

async function loadDesktopIPC(t: test.TestContext) {
  const notifications: FakeNotification[] = [];
  const listeners = new Map<string, IpcListener[]>();
  const handlers = new Map<string, IpcHandler>();
  const app = Object.assign(new EventEmitter(), {
    getAppPath: () => "/fake/app",
    getLoginItemSettings: () => ({ openAtLogin: false, status: "not-registered" }),
    setLoginItemSettings: () => {},
    setBadgeCount: () => true,
    dock: { setBadge: () => {} },
  });
  const ipcMain: IpcStubState["ipcMain"] = {
    listeners,
    handlers,
    on(channel, fn) {
      const list = listeners.get(channel) ?? [];
      list.push(fn);
      listeners.set(channel, list);
    },
    removeAllListeners(channel) { listeners.delete(channel); },
    removeListener(channel, fn) { listeners.set(channel, (listeners.get(channel) ?? []).filter(listener => listener !== fn)); },
    handle(channel, fn) { handlers.set(channel, fn); },
    removeHandler(channel) { handlers.delete(channel); },
  };
  const state: IpcStubState = {
    notifications,
    failNextShow: false,
    Notification: FakeNotification,
    app,
    ipcMain,
  };
  (globalThis as Record<string, unknown>)[IPC_STUB_KEY] = state;

  const caseId = ++ipcStubSeq;
  const electronUrl = `virtual:electron-ux-invariants-ipc?case=${caseId}`;
  const hooks = registerHooks({
    resolve(specifier, context, nextResolve) {
      if (specifier === "electron") return { url: electronUrl, shortCircuit: true };
      return nextResolve(specifier, context);
    },
    load(url, context, nextLoad) {
      if (url === electronUrl) {
        return {
          format: "module",
          shortCircuit: true,
          source: `const s = globalThis[${JSON.stringify(IPC_STUB_KEY)}];
export const app = s.app;
export const ipcMain = s.ipcMain;
export const Notification = s.Notification;
export const nativeImage = { createFromDataURL: () => ({}) };`,
        };
      }
      return nextLoad(url, context);
    },
  });
  t.after(() => {
    hooks.deregister();
    delete (globalThis as Record<string, unknown>)[IPC_STUB_KEY];
  });
  const mod = await import(`../src/ipc.js?case=${caseId}`) as typeof import("../src/ipc.js");
  return { state, installDesktopIPC: mod.installDesktopIPC, DesktopNotifications: mod.DesktopNotifications };
}

function dispatchSync(state: IpcStubState, channel: string, event: IpcEvent, ...args: unknown[]): unknown {
  const list = state.ipcMain.listeners.get(channel) ?? [];
  assert.ok(list.length > 0, `expected listener on ${channel}`);
  for (const fn of list) fn(event, ...args);
  return event.returnValue;
}

async function dispatchInvoke(state: IpcStubState, channel: string, event: IpcEvent, ...args: unknown[]): Promise<unknown> {
  const handler = state.ipcMain.handlers.get(channel);
  assert.ok(handler, `expected handler on ${channel}`);
  return handler(event, ...args);
}

function eventFor(win: FakeWindow, senderFrame: FakeFrame | null = win.webContents.mainFrame): IpcEvent {
  return { sender: win.webContents, senderFrame };
}

function makeIPCDeps(
  hubUrl: string,
  notifications: import("../src/ipc.js").DesktopNotifications,
  log: { localSettings: number; routes: string[]; live: unknown[]; rings: unknown[]; styles: string[]; themes: string[]; islandStates: unknown[] },
) {
  const hub = parseHubAddress(hubUrl);
  return {
    hub: () => hub,
    notifications,
    presence: () => ({ active: true, notifies: true }),
    openLocalSettings: () => { log.localSettings += 1; },
    routes: new PageRoutes(route => { log.routes.push(route); }),
    island: {
      status: () => ({ supported: true, enabled: false }),
      set: async (enabled: boolean) => ({ supported: true, enabled }),
      state: (value: unknown) => { log.islandStates.push(value); },
    },
    windowChrome: () => ({ unifiedTitlebar: true, fullScreen: false, focused: true }),
    setSurfaceStyle: (style: string) => { log.styles.push(style); },
    setThemeSource: (theme: string) => { log.themes.push(theme); },
    live: { set: (value: unknown) => { log.live.push(value); }, clear: () => { log.live.push("cleared"); } },
    ring: {
      ring: (value: unknown) => { log.rings.push(value); },
      stop: (id: unknown) => { log.rings.push(`stop ${String(id)}`); },
      stopAll: () => { log.rings.push("stop all"); },
    },
  };
}

function freshLog() {
  return { localSettings: 0, routes: [] as string[], live: [] as unknown[], rings: [] as unknown[], styles: [] as string[], themes: [] as string[], islandStates: [] as unknown[] };
}

// ---------------------------------------------------------------------------
// U1: What you see is what you approve (single-owner, fail-closed desktop boundaries)
// ---------------------------------------------------------------------------

test("U1: desktop IPC ownership is single-owner and stale cleanup never reclaims replacement channels", () => {
  const owner = new DesktopIPCOwner();
  assert.equal(owner.active, false);
  const oldCleanup = owner.install();
  assert.equal(owner.active, true, "first owner is active after install");
  const newCleanup = owner.install();
  assert.equal(owner.active, true, "replacement owner takes over the process-wide channels");
  assert.equal(oldCleanup(), false, "stale cleanup cannot release the replacement's channels");
  assert.equal(oldCleanup(), false, "a settled cleanup never replays");
  assert.equal(owner.active, true, "replacement remains active after stale cleanup");
  assert.equal(newCleanup(), true, "current owner releases once");
  assert.equal(owner.active, false);
  assert.equal(newCleanup(), false, "cleanup is idempotent");
  const freshCleanup = owner.install();
  assert.equal(owner.active, true, "a later window can install again after the previous owner released");
  assert.equal(freshCleanup(), true);
});

test("U1: desktop IPC authorization fails closed on missing, detached, mismatched or off-hub senders and never mutates state", async (t) => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadDesktopIPC(t);
  const hubUrl = "https://hub.example/persona/";
  const win = createFakeWindow(hubUrl);
  const log = freshLog();
  const notifications = new DesktopNotifications(route => { log.routes.push(`notification-open:${route}`); });
  Object.assign(win.webContents, { ipc: state.ipcMain });
  const cleanup = installDesktopIPC(win as unknown as BrowserWindow, makeIPCDeps(hubUrl, notifications, log));
  t.after(cleanup);
  const frame = win.webContents.mainFrame!;

  // The authorized main frame on the configured hub path is the only accepted sender.
  assert.deepEqual(dispatchSync(state, "desktop:presence", eventFor(win)), { active: true, notifies: true });
  assert.deepEqual(dispatchSync(state, "desktop:window-chrome", eventFor(win)), { unifiedTitlebar: true, fullScreen: false, focused: true });
  assert.deepEqual(await dispatchInvoke(state, "desktop:island-get", eventFor(win)), { supported: true, enabled: false });

  // A live mutation from the authorized frame is applied once.
  dispatchSync(state, "desktop:live", eventFor(win), { offers: { call: false, meeting: false } });
  assert.equal(log.live.length, 1);
  const liveCallsAfterAuthorized = log.live.length;

  const otherSender = Object.assign(new EventEmitter(), { mainFrame: frame, destroyed: false, isDestroyed: () => false, send() {} });
  const mismatchedFrame: FakeFrame = { url: hubUrl };
  const hostileFrames: Array<{ readonly why: string; readonly event: IpcEvent; readonly sender?: FakeWebContents }> = [
    { why: "sender is not this window's webContents", event: { sender: otherSender, senderFrame: frame } },
    { why: "senderFrame is not the window's mainFrame", event: { sender: win.webContents, senderFrame: mismatchedFrame } },
    { why: "senderFrame is missing", event: { sender: win.webContents, senderFrame: null } },
    { why: "frame belongs to another origin", event: { sender: win.webContents, senderFrame: { url: "https://evil.example/persona/" } } },
    { why: "frame is on the same origin but outside the configured reverse-proxy prefix", event: { sender: win.webContents, senderFrame: { url: "https://hub.example/other" } } },
    { why: "frame URL carries credentials", event: { sender: win.webContents, senderFrame: { url: "https://user:pw@hub.example/persona/" } } },
  ];
  const assertRejected = async (event: IpcEvent, why: string): Promise<void> => {
    assert.deepEqual(dispatchSync(state, "desktop:presence", event), { active: false, notifies: false }, why);
    assert.deepEqual(dispatchSync(state, "desktop:window-chrome", event), { unifiedTitlebar: false, fullScreen: false, focused: false }, why);
    assert.equal(dispatchSync(state, "desktop:notify", event, { title: "Alert", body: "body", tag: "tag", route: "/persona/s/box/chat" }), false, why);
    assert.deepEqual(await dispatchInvoke(state, "desktop:island-get", event), { supported: false, enabled: false }, why);
    assert.deepEqual(await dispatchInvoke(state, "desktop:html-sandbox-open", event, {}), { ok: false, error: "sandbox_unverified" }, why);
    dispatchSync(state, "desktop:live", event, { offers: { call: true, meeting: true } });
    dispatchSync(state, "desktop:open-local-settings", event);
    dispatchSync(state, "desktop:theme-source", event, "dark");
    assert.equal(state.notifications.length, 0, why);
  };
  for (const { why, event } of hostileFrames) {
    await assertRejected(event, why);
  }

  // A detached main frame must be rejected by ipc.ts's detached check itself, not by the earlier identity
  // mismatch: mutate the window's own mainFrame object so senderFrame === sender.mainFrame still holds,
  // then restore it.
  assert.equal(win.webContents.mainFrame, frame, "the detached case keeps the window's own mainFrame");
  frame.detached = true;
  try {
    const detachedEvent = eventFor(win);
    assert.equal(detachedEvent.senderFrame, frame, "senderFrame stays the same mainFrame object");
    await assertRejected(detachedEvent, "frame is detached");
  } finally {
    frame.detached = false;
  }
  assert.equal(frame.detached, false, "the mainFrame is restored after the detached check");
  assert.equal(log.live.length, liveCallsAfterAuthorized, "unauthorized live updates never reach the shell");
  assert.equal(log.localSettings, 0, "unauthorized local-settings requests never open a window");
  assert.deepEqual(log.themes, [], "unauthorized theme changes are ignored");

  // A null main frame is the race case during frame destruction: every channel must still refuse safely.
  win.webContents.mainFrame = null;
  assert.deepEqual(dispatchSync(state, "desktop:presence", eventFor(win, null)), { active: false, notifies: false });
  assert.deepEqual(await dispatchInvoke(state, "desktop:island-get", eventFor(win, null)), { supported: false, enabled: false });
  assert.equal(dispatchSync(state, "desktop:notify", eventFor(win, null), { title: "A", body: "B", tag: "T", route: "/persona/x" }), false);
  assert.equal(log.routes.length, 0);

  // Unverified HTML sandbox status is reported fail-closed when no verified controller exists.
  win.webContents.mainFrame = frame;
  assert.deepEqual(dispatchSync(state, "desktop:html-sandbox-status", eventFor(win)), unverifiedHtmlSandboxStatus());
  assert.deepEqual(unverifiedHtmlSandboxStatus(), {
    mode: HTML_SANDBOX_MODE,
    verified: false,
    frameMarker: HTML_SANDBOX_FRAME_MARKER,
    partition: HTML_SANDBOX_PARTITION,
  });
});

test("U1: pinned sessions and pairing admission refuse invalid pins, credentials and non-loopback HTTP", () => {
  const fp = "A".repeat(43);
  const pin = { origin: "https://hub.example:18662", fp };
  assert.equal(isValidPin(fp), true);
  assert.equal(isValidPin("short"), false);
  assert.equal(allowPinnedSessionRequest("https://hub.example:18662/api/v1/health", pin), true);
  assert.equal(allowPinnedSessionRequest("wss://hub.example:18662/api/v1/ws", pin), true);
  assert.equal(allowPinnedSessionRequest("https://hub.example:9999/api/v1/health", pin), false, "the pin never extends to another port");
  assert.equal(allowPinnedSessionRequest("http://hub.example:18662/api", pin), false, "plaintext on the pinned host is refused");
  assert.equal(allowPinnedSessionRequest("ws://hub.example:18662/api", pin), false);
  assert.equal(allowPinnedSessionRequest("https://other.example/api", pin), true, "other hosts keep Chromium's own verification");
  assert.equal(allowPinnedSessionRequest("about:blank", pin), true, "non-network schemes do not reach the pinned host");
  assert.equal(allowPinnedSessionRequest("not a url", pin), false, "malformed URLs fail closed");
  assert.equal(allowPinnedSessionRequest("https://hub.example:18662/api", { origin: pin.origin, fp: "short" }), false, "an invalid stored pin refuses every request");

  const signedIn = parseConnectInput("https://hub.example/#token=secret");
  assert.equal(signedIn.kind, "hub");
  if (signedIn.kind === "hub") {
    assert.equal(signedIn.autoSignIn, true);
    assert.equal(signedIn.hub.url.href, "https://hub.example/");
    assert.equal(new URL(signedIn.initialURL).hash, "#token=secret");
  }
  assert.throws(() => parseConnectInput("https://user:pass@hub.example/"), /credentials/i);
  assert.throws(() => parseConnectInput("persona://pair?url=https%3A%2F%2Fhub.example"), /missing its token/i);
  assert.throws(() => parsePairCodeReply({ machine: "box", token: "secret", url: "https://hub.example" }), /Persona Link pairing code/i);
  assert.throws(() => parsePairCodeReply({ url: "https://hub.example", token: "" }), /missing its token/i);

  // A link pair is data only: it never signs in automatically and keeps the hub it suggests.
  const link = parseConnectInput("persona://link?url=https%3A%2F%2Fhub.example&hub=hub-1");
  assert.equal(link.kind, "link-pair");
  if (link.kind === "link-pair") {
    assert.equal(link.suggestedHub?.url.href, "https://hub.example/");
  }

  // Invalid pins are dropped rather than installed; credentials, queries and fragments never enter candidates.
  const pair = parsePairingParams(new URLSearchParams({
    url: "https://hub.example",
    token: "secret",
    fp: "not-a-pin",
    alt: "https://alt.example/?query=1",
    via: "http://127.0.0.1:9000",
  }));
  assert.ok(pair);
  assert.equal(pair.pin, undefined);
  assert.deepEqual(pair.alt, []);
  assert.deepEqual(pair.via, []);
  assert.equal(usesViaPairing({
    kind: "hub", hub: pair.hub, initialURL: pair.hub.url.href, autoSignIn: false, via: pair.via,
  }), false, "via routing requires at least one validated via address");
  assert.equal(validateCandidateURL("http://127.0.0.1:9000", { allowHTTP: false, allowLoopbackHTTP: true })?.url.href, "http://127.0.0.1:9000/");
  assert.equal(validateCandidateURL("http://127.0.0.1:9000", { allowHTTP: false }), undefined, "loopback HTTP needs explicit development opt-in");
  assert.equal(validateCandidateURL("http://hub.example", { allowHTTP: false, allowLoopbackHTTP: true }), undefined, "loopback opt-in never permits a remote host");
  assert.equal(validateCandidateURL("https://u:p@alt.example", { allowHTTP: true }), undefined);
  assert.equal(validateCandidateURL("https://alt.example/?x=1", { allowHTTP: true }), undefined);
  assert.equal(validateCandidateURL("https://alt.example/#frag", { allowHTTP: true }), undefined);
  const loopbackVia = parsePairingParams(new URLSearchParams({ url: "https://hub.example", hub: "hub-1", via: "http://127.0.0.1:9000" }), { allowLoopbackHTTP: true });
  assert.ok(loopbackVia);
  assert.equal(usesViaPairing({
    kind: "hub", hub: loopbackVia.hub, initialURL: loopbackVia.hub.url.href, autoSignIn: false, hubId: loopbackVia.hubId!, via: loopbackVia.via as [typeof loopbackVia.hub, ...typeof loopbackVia.hub[]],
  }), true);
});

// ---------------------------------------------------------------------------
// U2: Mutually exclusive cards/surfaces; settled actions never resurrect or replay
// ---------------------------------------------------------------------------

test("U2: notifications replace per tag, stay bounded, and never resurrect or accept off-hub routes", async (t) => {
  const { state, DesktopNotifications } = await loadDesktopIPC(t);
  const opened: string[] = [];
  const notifications = new DesktopNotifications(route => { opened.push(route); });
  const hub = parseHubAddress("https://hub.example/persona/");

  // Malformed and off-hub payloads fail closed before any notification is constructed.
  for (const bad of [
    null,
    "not an object",
    { title: "T", body: "B", tag: "t", route: "https://evil.example/persona/s/box/chat" },
    { title: "T", body: "B", tag: "t", route: "//evil.example/persona/s/box/chat" },
    { title: "T", body: "B", tag: "t", route: "javascript:alert(1)" },
    { title: "T", body: "B", tag: "t", route: "/other/s/box/chat" },
    { title: "   ", body: "B", tag: "t", route: "/persona/s/box/chat" },
    { title: "T", body: "B", tag: "", route: "/persona/s/box/chat" },
  ]) {
    assert.equal(notifications.show(bad, hub), false, JSON.stringify(bad));
    assert.equal(notifications.show(bad, undefined), false, JSON.stringify(bad));
  }
  assert.equal(state.notifications.length, 0);

  const first = notifications.show({
    title: `  ${"T".repeat(250)}  `,
    body: `  ${"B".repeat(600)}  `,
    tag: `  ${"g".repeat(400)}  `,
    route: "/persona/s/box/chat?view=chat",
    silent: true,
  }, hub);
  assert.equal(first, true);
  assert.equal(state.notifications.length, 1);
  const firstNote = state.notifications[0]!;
  assert.equal(firstNote.options.title, "T".repeat(200), "title copy is trimmed and capped");
  assert.equal(firstNote.options.body, "B".repeat(500), "body copy is trimmed and capped");
  assert.equal(firstNote.options.silent, true);
  assert.equal(firstNote.shown, true);
  assert.equal(firstNote.closed, false);
  firstNote.emit("click");
  assert.deepEqual(opened, ["/persona/s/box/chat?view=chat"]);

  // A settled notification under the same tag is replaced, never stacked or resurrected.
  const tag = "g".repeat(300);
  assert.equal(notifications.show({ title: "Second", body: "Body 2", tag, route: "/persona/s/box/other" }, hub), true);
  assert.equal(firstNote.closed, true, "the previous notification for the tag is closed before replacement");
  assert.equal(state.notifications.length, 2);
  const secondNote = state.notifications[1]!;
  assert.equal(secondNote.shown, true);
  assert.equal(secondNote.closed, false);
  secondNote.emit("click");
  assert.equal(opened.at(-1), "/persona/s/box/other");

  // An untrusted update for the existing tag is refused and leaves the settled notification intact.
  assert.equal(notifications.show({ title: "Evil", body: "x", tag, route: "https://evil.example/" }, hub), false);
  assert.equal(state.notifications.length, 2, "no notification is created for a refused route");
  assert.equal(secondNote.closed, false, "a refused update does not close the live notification");

  // A notification whose platform show() throws is closed and removed; the same tag can be shown again.
  state.failNextShow = true;
  assert.equal(notifications.show({ title: "Explodes", body: "b", tag, route: "/persona/s/box/chat" }, hub), false);
  const failedNote = state.notifications[2]!;
  assert.equal(failedNote.closed, true, "a failed show is cleaned up, not left in the map");
  assert.equal(notifications.show({ title: "Recovered", body: "b", tag, route: "/persona/s/box/chat" }, hub), true);
  const recovered = state.notifications[3]!;
  assert.equal(recovered.shown, true);
  assert.equal(recovered.closed, false);

  notifications.close(tag);
  assert.equal(recovered.closed, true);
  notifications.close(tag);
  notifications.closeAll();
  assert.ok(state.notifications.every(note => note.closed), "every notification is closed after teardown");
});

test("U2: one ring surface serves notification and island actions, settles once and ignores stale callbacks", () => {
  const log: string[] = [];
  let handlers: { action: (index: number) => void; click: () => void } | undefined;
  const ringer = new DesktopRinger({
    notify: (n, on) => {
      log.push(`notify ${n.title} | ${n.buttons.join("/")}`);
      handlers = on;
      return { close: () => void log.push("close") };
    },
    attention: () => { log.push("attention"); return () => void log.push("attention-off"); },
    showInactive: () => void log.push("show-inactive"),
    focus: () => void log.push("focus"),
    send: (id, action) => void log.push(`send ${id} ${action}`),
  }, rings => void log.push(`changed ${rings.map(r => r.id).join(",")}`));
  const ring = { id: "call_ring", title: "Urgent call", body: "Body", answer: "Answer", decline: "Decline" };
  assert.deepEqual(parseRing({ ...ring, answer: "" }), undefined, "a ring without both actions is refused");
  assert.deepEqual(parseRing({ ...ring, id: "../escape" }), undefined, "malformed ring ids fail closed");

  ringer.ring(ring);
  const firstHandlers = handlers!;
  assert.equal(ringer.size, 1);
  // The same call ringing again replaces its settled surface rather than stacking two.
  ringer.ring({ ...ring, body: "Updated" });
  assert.equal(ringer.size, 1);
  assert.equal(log.filter(line => line.startsWith("notify ")).length, 2);
  assert.equal(log.filter(line => line === "close").length, 1, "the previous ring notification is closed on replacement");
  const activeHandlers = handlers!;

  // A stale callback from the replaced surface cannot answer, focus or send.
  const beforeStale = log.length;
  firstHandlers.action(0);
  firstHandlers.click();
  assert.equal(log.length, beforeStale, "stale callbacks from a replaced ring are ignored");
  assert.equal(ringer.size, 1);

  // Duplicate notification + island actions settle the ring exactly once.
  const beforeActive = log.length;
  activeHandlers.action(1); // decline
  const afterDecline = log.length;
  activeHandlers.action(0);
  activeHandlers.click();
  ringer.act("call_ring", "answer");
  assert.equal(log.length, afterDecline, "a settled ring never replays another answer or decline");
  assert.equal(ringer.size, 0);
  assert.deepEqual(log.slice(beforeActive), ["close", "attention-off", "changed ", "send call_ring decline"]);
  assert.equal(log.includes("send call_ring answer"), false, "decline is final and is never upgraded to answer");
});

test("U2: one admin window serves every admin link and settled window closure never clears a replacement", async () => {
  const hub = parseHubAddress("https://hub.example/persona/");
  assert.equal(isHubAdmin(hub, "https://hub.example/persona/admin"), true);
  assert.equal(isHubAdmin(hub, "https://hub.example/persona/ADMIN/tokens"), true);
  assert.equal(isHubAdmin(hub, "https://hub.example/admintest"), false);
  assert.equal(isHubAdmin(hub, "https://evil.example/persona/admin"), false);
  assert.equal(isHubAdmin(hub, "not a url"), false);

  const targets: string[] = [];
  const admin = (url: string) => targets.push(`admin:${url}`);
  const browser = (url: string) => targets.push(`browser:${url}`);
  const here = (url: string) => targets.push(`here:${url}`);
  openNewWindowLink(hub, "https://hub.example/persona/s/box/chat", { admin, browser, here });
  openNewWindowLink(hub, "https://hub.example/persona/admin/tokens", { admin, browser, here });
  openNewWindowLink(hub, "https://hub.example/persona/admin", { browser, here });
  openNewWindowLink(hub, "https://other.example/docs", { admin, browser, here });
  openNewWindowLink(hub, "javascript:alert(1)", { admin, browser, here });
  openNewWindowLink(hub, "https://u:p@other.example/docs", { admin, browser, here });
  assert.deepEqual(targets, [
    "here:https://hub.example/persona/s/box/chat",
    "admin:https://hub.example/persona/admin/tokens",
    "here:https://hub.example/persona/admin",
    "browser:https://other.example/docs",
  ]);
  assert.equal(keepNavigation(hub, "https://hub.example/persona/s/box/chat", { browser }), true);
  assert.equal(keepNavigation(hub, "https://hub.example/persona/admin", { admin, browser }), false);
  assert.equal(keepNavigation(hub, "https://other.example/docs", { browser }), false);
  assert.equal(keepNavigation(hub, "javascript:alert(1)", { browser }), false);
  assert.deepEqual(targets.slice(4), [
    "admin:https://hub.example/persona/admin",
    "browser:https://other.example/docs",
  ]);

  class FakeAdminWindow extends EventEmitter {
    destroyed = false;
    visible = false;
    loads: string[] = [];
    shown = 0;
    focused = 0;
    url = "";
    constructor(private readonly failLoad: unknown = undefined) { super(); }
    isDestroyed(): boolean { return this.destroyed; }
    isVisible(): boolean { return this.visible; }
    show(): void { this.visible = true; this.shown += 1; }
    focus(): void { this.focused += 1; }
    destroy(): void { this.destroyed = true; this.emit("closed"); }
    loadURL(url: string): Promise<void> {
      this.loads.push(url);
      if (this.failLoad) return Promise.reject(this.failLoad);
      this.url = url;
      return Promise.resolve();
    }
    readonly webContents = { getURL: () => this.url };
  }

  let creates = 0;
  const adminWindows = new AdminWindow(() => { creates += 1; return new FakeAdminWindow(); });
  const first = adminWindows.open("https://hub.example/persona/admin");
  assert.equal(creates, 1);
  assert.equal(adminWindows.window, first);
  adminWindows.open("https://hub.example/persona/admin");
  assert.equal(creates, 1, "an already open admin window is reused");
  assert.equal(first.loads.length, 1, "the same URL does not reload an existing admin window");
  assert.equal(first.shown, 1);
  assert.equal(first.focused, 1);
  adminWindows.open("https://hub.example/persona/admin/tokens");
  assert.equal(creates, 1);
  assert.equal(first.shown, 2);
  assert.equal(first.focused, 2);
  assert.deepEqual(first.loads, ["https://hub.example/persona/admin", "https://hub.example/persona/admin/tokens"]);

  adminWindows.close();
  assert.equal(first.destroyed, true);
  assert.equal(adminWindows.window, undefined);
  const replacement = adminWindows.open("https://hub.example/persona/admin");
  assert.equal(creates, 2);
  first.emit("closed");
  assert.equal(adminWindows.window, replacement, "a stale closed event cannot clear the replacement admin window");

  // A hidden first load failure destroys the broken window; an aborted navigation is not a failure.
  let broken: FakeAdminWindow | undefined;
  const failing = new AdminWindow(() => {
    broken = new FakeAdminWindow(new Error("synthetic load failure"));
    return broken;
  });
  failing.open("https://hub.example/persona/admin");
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(broken?.destroyed, true, "a hidden failed admin window leaves nothing behind");
  assert.equal(failing.window, undefined);

  const abortedError = Object.assign(new Error("ERR_ABORTED"), { code: "ERR_ABORTED" });
  let aborted: FakeAdminWindow | undefined;
  const abortedWindow = new AdminWindow(() => {
    aborted = new FakeAdminWindow(abortedError);
    return aborted;
  });
  abortedWindow.open("https://hub.example/persona/admin");
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(aborted?.destroyed, false, "an aborted navigation does not destroy a valid admin window");
});

// ---------------------------------------------------------------------------
// U3: Owner-visible text, errors and update/supervision truthfulness
// ---------------------------------------------------------------------------

test("U3: connect errors and update notices stay truthful and never leak URLs, tokens or shared secrets", async () => {
  const secret = "https://hub.example/persona/?token=super-secret-token";
  assert.deepEqual(classifyConnectError(new Error(`ERR_CERT_AUTHORITY_INVALID (-202) loading '${secret}'`), false), {
    code: "cert_untrusted",
    technical: "ERR_CERT_AUTHORITY_INVALID",
  });
  assert.deepEqual(classifyConnectError(new Error(`ERR_CERT_AUTHORITY_INVALID (-202) ${secret}`), true), {
    code: "cert_pin_mismatch",
    technical: "ERR_CERT_AUTHORITY_INVALID",
  });
  assert.equal(classifyConnectError({ code: "ERR_CERT_DATE_INVALID", message: secret }).code, "cert_expired");
  assert.equal(classifyConnectError(new Error(secret)).code, "unknown", "an unrecognized failure is never reported as success");
  for (const [message, code, technical] of [
    ["ERR_SSL_PROTOCOL_ERROR", "tls_protocol", "ERR_SSL_PROTOCOL_ERROR"],
    ["ERR_CONNECTION_REFUSED", "connection_refused", "ERR_CONNECTION_REFUSED"],
    ["ERR_NAME_NOT_RESOLVED", "dns_failed", "ERR_NAME_NOT_RESOLVED"],
    ["ERR_CONNECTION_TIMED_OUT", "timeout", "ERR_CONNECTION_TIMED_OUT"],
    ["ERR_INTERNET_DISCONNECTED", "offline", "ERR_INTERNET_DISCONNECTED"],
  ] as const) {
    const result = classifyConnectError(new Error(message), false);
    assert.equal(result.code, code);
    assert.equal(result.technical, technical);
    assert.doesNotMatch(JSON.stringify(result), /token|secret|hub\.example/i);
  }
  const unknown = classifyConnectError(new Error(secret));
  assert.equal(unknown.technical, undefined, "plain messages with URLs or tokens are not copied into the technical field");
  assert.doesNotMatch(JSON.stringify(unknown), /super-secret|hub\.example/i);

  // Update state distinguishes a failed/current manual check and never withdraws a downloaded update.
  const failed = reduceUpdate({ phase: "idle", manual: false }, { type: "check", manual: true });
  assert.deepEqual(failed, { phase: "checking", manual: true });
  assert.deepEqual(reduceUpdate(failed, { type: "failed" }), { phase: "idle", manual: false, notice: "failed" });
  assert.deepEqual(reduceUpdate(failed, { type: "current" }), { phase: "idle", manual: false, notice: "current" });
  const ready = reduceUpdate({ phase: "downloading", version: "2.0.0", manual: false }, { type: "downloaded", version: "2.0.0" });
  assert.equal(ready.phase, "ready");
  assert.equal(reduceUpdate(ready, { type: "failed" }), ready, "a downloaded update is never withdrawn by a later failure");
  assert.equal(reduceUpdate(ready, { type: "current" }), ready);
  const scheduledFailure = reduceUpdate(reduceUpdate({ phase: "idle", manual: false }, { type: "check", manual: false }), { type: "failed" });
  assert.deepEqual(scheduledFailure, { phase: "idle", manual: false }, "a scheduled failure does not claim a manual outcome");

  const strings: Record<string, string> = {
    update_check: "Check for Updates",
    update_checking: "Checking...",
    update_downloading: "Downloading {version}",
    update_restart: "Restart to Update",
    update_current: "Up to date",
    update_failed: "Update failed",
  };
  const failedMenu = updateMenu({ phase: "idle", manual: false, notice: "failed" }, strings);
  assert.deepEqual(failedMenu, [
    { label: "Update failed" },
    { label: "Check for Updates", action: "check" },
  ], "a failed manual check is shown as failed, never as up to date; status lines carry no action");
  assert.deepEqual(updateMenu({ phase: "idle", manual: false, notice: "current" }, strings)[0], { label: "Up to date" });
  assert.deepEqual(updateMenu({ phase: "checking", manual: true }, strings), [{ label: "Checking..." }]);
  assert.deepEqual(updateMenu({ phase: "downloading", version: "2.0.0", manual: false }, strings), [{ label: "Downloading 2.0.0" }]);
  assert.deepEqual(updateMenu(ready, strings), [{ label: "Restart to Update", action: "restart" }]);

  let installs = 0;
  let checks = 0;
  const controller = new UpdateController({
    check: async () => { checks += 1; },
    install: () => { installs += 1; },
    setTimer: () => 0,
    clearTimer: () => {},
    changed: () => {},
  });
  controller.restart();
  assert.equal(installs, 0, "restart is a no-op before an update is ready");
  controller.start();
  controller.dispatch({ type: "failed" });
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(controller.state.notice, undefined, "a scheduled failure never leaves a success notice");
  assert.equal(checks, 1);
  controller.dispatch({ type: "check", manual: true });
  controller.dispatch({ type: "downloaded", version: "2.0.0" });
  assert.equal(controller.state.phase, "ready");
  controller.restart();
  assert.equal(installs, 1, "restart installs once the downloaded update is ready");
  controller.stop();

  // Desktop-owned owner-visible copy is complete and non-empty in every shipped locale.
  assert.equal(desktopLocale("zh-CN"), "zh-Hans");
  assert.equal(desktopLocale("ja-JP"), "ja");
  assert.equal(desktopLocale("fr-FR"), "en");
  const raw = async (locale: string): Promise<Record<string, unknown>> =>
    JSON.parse(await readFile(join(LOCALES, `${locale}.json`), "utf8")) as Record<string, unknown>;
  const english = await raw("en");
  assert.ok(Object.keys(english).length > 0);
  for (const locale of ["zh-Hans", "ja"] as const) {
    const words = await raw(locale);
    assert.deepEqual(Object.keys(words).sort(), Object.keys(english).sort(), `${locale} file has the same keys as en`);
    for (const key of Object.keys(english)) {
      assert.equal(typeof words[key], "string", `${locale}.${key} is a string`);
      assert.ok((words[key] as string).trim().length > 0, `${locale}.${key} is not empty`);
    }
  }
  const englishWords = await loadStrings(LOCALES, "en");
  for (const key of ["err_cert_untrusted_title", "err_cert_pin_mismatch_title", "err_connection_refused_title", "update_failed", "hub_connection_failed"] as const) {
    assert.ok(englishWords[key]?.trim(), `English owner-visible copy exists for ${key}`);
    assert.notEqual(englishWords[key], key, `English copy never falls back to the raw key ${key}`);
  }
});

// ---------------------------------------------------------------------------
// U4: Navigation, recovery and state reconciliation
// ---------------------------------------------------------------------------

test("U4: saved-hub recovery shares one pending window, clears failures and fences stale generations", async () => {
  const lifecycle = new HubWindowLifecycle<string>();
  let created = 0;
  let release: (() => void) | undefined;
  const reading = new Promise<void>(done => { release = done; });
  const first = lifecycle.show(async () => {
    created += 1;
    await reading;
    return "https://hub.example/persona/";
  });
  const second = lifecycle.show(async () => {
    created += 1;
    return "duplicate";
  });
  assert.equal(created, 1, "concurrent recovery attempts share one hub-window creation");
  assert.equal(first, second);
  release!();
  assert.equal(await first, "https://hub.example/persona/");
  assert.equal(created, 1);

  // A failure clears the pending attempt so Retry can create the same saved hub again.
  let attempts = 0;
  const saved = "https://hub.example/persona/";
  await assert.rejects(lifecycle.show(async () => { attempts += 1; throw new Error("offline"); }), /offline/);
  const retried = await lifecycle.show(async () => { attempts += 1; return saved; });
  assert.equal(retried, saved);
  assert.equal(attempts, 2);

  // Replacement retires the pending generation; an old rejection can neither replace nor clear the new owner.
  let rejectOld: ((error: Error) => void) | undefined;
  const old = lifecycle.show(() => new Promise<string>((_, reject) => { rejectOld = reject; }));
  const oldGeneration = lifecycle.generation;
  const newGeneration = lifecycle.replace();
  assert.ok(newGeneration > oldGeneration);
  const replacement = lifecycle.show(async () => "https://new.example/persona/");
  rejectOld!(new Error("old hub offline"));
  await assert.rejects(old, /old hub offline/);
  assert.equal(await replacement, "https://new.example/persona/");
  assert.equal(lifecycle.generation, newGeneration);

  // Badge reset clears the retired page's badge without touching the live page on in-page navigation.
  class BadgeWindow extends EventEmitter {
    readonly webContents = new EventEmitter();
    readonly window = this as unknown as BrowserWindow;
  }
  const hub = new BadgeWindow();
  let active: BrowserWindow | undefined = hub.window;
  const badges: number[] = [];
  installHubBadgeReset(hub.window, () => active, (owner, count) => {
    assert.equal(owner, hub.window);
    badges.push(count);
  });
  hub.emit("close");
  hub.webContents.emit("did-navigate-in-page");
  assert.deepEqual(badges, [], "closing to tray and in-page navigation leave the badge alone");
  hub.webContents.emit("did-navigate");
  assert.deepEqual(badges, [0], "a full navigation clears the retired page's badge");
  active = new BadgeWindow().window;
  hub.webContents.emit("render-process-gone");
  hub.webContents.emit("destroyed");
  hub.emit("closed");
  assert.deepEqual(badges, [0], "a retired window never clears a replacement's badge");
});

test("U4: page routes deliver the latest waiting route once and follow document/listener lifecycles", () => {
  const sent: string[] = [];
  const routes = new PageRoutes(route => sent.push(route));
  routes.open("/persona/c-1");
  routes.open("/s/mac-1/s-1");
  assert.deepEqual(sent, [], "routes wait while the page's app is not listening");
  routes.listen();
  assert.deepEqual(sent, ["/s/mac-1/s-1"], "only the latest waiting route is delivered");
  routes.listen();
  assert.deepEqual(sent, ["/s/mac-1/s-1"], "a second listen never replays a settled route");
  routes.open("/inbox/i-1");
  routes.open("/todos/t-1");
  assert.deepEqual(sent, ["/s/mac-1/s-1", "/inbox/i-1", "/todos/t-1"], "a listening page receives each route in order");
  routes.started();
  routes.open("/machines/m-1");
  routes.started();
  assert.deepEqual(sent, ["/s/mac-1/s-1", "/inbox/i-1", "/todos/t-1"], "new documents wait even across repeated started signals");
  routes.listen();
  assert.deepEqual(sent, ["/s/mac-1/s-1", "/inbox/i-1", "/todos/t-1", "/machines/m-1"]);
  routes.started();
  routes.listen();
  assert.equal(sent.length, 4, "a delivered waiting route is not replayed by a later document");

  // A route that waited before a reload stays for the next document's listener, not the old one.
  routes.started();
  routes.open("/settings");
  routes.listen();
  routes.started();
  routes.open("/settings/advanced");
  routes.listen();
  assert.deepEqual(sent.slice(4), ["/settings", "/settings/advanced"]);
});

test("U4: deep links, hub routes, route selection and window geometry reconcile deterministically on the hub", async () => {
  const hub = parseHubAddress("https://hub.example/persona");
  assert.equal(hubRoute(hub, "/s/box/chat?view=chat"), "https://hub.example/persona/s/box/chat?view=chat");
  assert.throws(() => hubRoute(hub, "//evil.example/x"), /Unsafe hub route/);
  assert.throws(() => hubRoute(hub, "/\\evil.example/x"), /Unsafe hub route/);
  assert.throws(() => hubRoute(hub, "/s/box/chat\nnext"), /Unsafe hub route/);
  assert.equal(inHub(hub, "https://hub.example/persona"), true, "the slashless prefix root is still the hub");

  const direct = parseDeepLink("persona://open?route=%2Fs%2Fbox%2Fchat%3Ftoken%3Dsecret%26view%3Dchat");
  assert.deepEqual(direct?.route, "/s/box/chat?view=chat", "unknown query keys such as tokens are stripped from routed links");
  const pathForm = parseDeepLink("persona://open/s/box/chat?at=msg-1&token=secret&add=1");
  assert.equal(pathForm?.route, "/s/box/chat?at=msg-1");
  const prefill = parseDeepLink("persona://open/persona?text=hello&token=secret");
  assert.equal(prefill?.route, "/persona?text=hello");
  const tooLongPrefill = parseDeepLink(`persona://open/persona?text=${"x".repeat(9000)}`);
  assert.equal(tooLongPrefill?.route, "/persona", "overlong prefill text is dropped rather than forwarded");
  assert.equal(parseDeepLink("persona://open?route=//evil.example"), undefined);
  assert.equal(parseDeepLink("persona://open?machine=..&session=abc"), undefined);
  assert.equal(parseDeepLink("https://hub.example/persona"), undefined, "plain web URLs are not deep links");
  assert.equal(parseDeepLink("persona://link?url=https%3A%2F%2Fhub.example")?.kind, "pair-link");
  assert.equal(parseDeepLink("persona://pair?token=abc")?.kind, "pair-app");

  // Window restore keeps saved geometry only when it intersects an attached display and stays in bounds.
  const display = { x: 0, y: 0, width: 1920, height: 1080 };
  assert.deepEqual(restoreWindow({ x: 100, y: 100, width: 1200.4, height: 800.6, maximized: true }, [display]), {
    x: 100, y: 100, width: 1200, height: 801, maximized: true,
  });
  assert.deepEqual(restoreWindow({ x: 5000, y: 100, width: 1200, height: 800 }, [display]), { width: 1200, height: 800, maximized: false });
  assert.deepEqual(restoreWindow({ x: 100, y: -900, width: 1200, height: 800 }, [display]), { width: 1200, height: 800, maximized: false });
  assert.deepEqual(restoreWindow({ x: 100, y: 100, width: 10, height: 100_000 }, [display]), { x: 100, y: 100, width: 1280, height: 840, maximized: false });
  assert.deepEqual(restoreWindow(null, [display]), { width: 1280, height: 840, maximized: false });
  assert.deepEqual(restoreWindow({ width: NaN, height: Infinity, maximized: "yes" }, []), { width: 1280, height: 840, maximized: false });

  // Saved route plans preserve the primary and drop duplicates/invalid entries without losing valid ones.
  const primary = parseHubAddress("https://primary.example/");
  const savedRoute = buildSavedHubRoute({
    primary,
    hubId: " hub-1 ",
    alt: [parseHubAddress("https://alt.example/"), primary, parseHubAddress("https://alt.example/")],
    via: [parseHubAddress("https://via.example/"), parseHubAddress("https://alt.example/")],
  });
  assert.deepEqual(savedRoute, {
    primary: "https://primary.example/",
    hubId: "hub-1",
    alt: ["https://alt.example/"],
    via: ["https://via.example/"],
  });
  assert.equal(parseSavedHubRoute(savedRoute, { expectedPrimary: parseHubAddress("https://other.example/") }), undefined,
    "a saved route for another primary is not applied to the configured hub");
  const restored = parseSavedHubRoute(savedRoute, { expectedPrimary: primary });
  assert.deepEqual(restored, savedRoute);
  const candidates = routeCandidates(restored!);
  assert.equal(candidates[0]?.hub.url.href, "https://primary.example/");
  assert.equal(candidates[0]?.center, true);
  assert.equal(candidates.some(c => c.hub.url.href === "https://via.example/" && c.allowCenter), true);

  // Deterministic route race: only an answering candidate wins, and a primary remains the single-candidate path.
  const route = { primary: "https://primary.example/", hubId: "hub-1", alt: ["https://secondary.example/"] };
  const [primaryCandidate, secondaryCandidate] = routeCandidates(route) as readonly [ReturnType<typeof routeCandidates>[number], ReturnType<typeof routeCandidates>[number]];
  const clock = {
    now: () => 0,
    setTimer: () => 0 as unknown as ReturnType<typeof setTimeout>,
    clearTimer: () => {},
  };
  const raced = await raceCandidates([primaryCandidate, secondaryCandidate], {
    ...clock,
    inspect: async candidate => candidate === secondaryCandidate
      ? { outcome: "answers", identity: { hubId: "hub-1" } }
      : { outcome: "not_your_hub", identity: { hubId: "evil" } },
  });
  assert.equal(raced.winner, secondaryCandidate, "a candidate that answers with another hub identity is never chosen");
  assert.equal(raced.identity?.hubId, "hub-1");
  assert.equal(raced.tried.length, 2);

  const aborted = new AbortController();
  aborted.abort();
  const cancelled = await raceCandidates([primaryCandidate, secondaryCandidate], {
    ...clock,
    signal: aborted.signal,
    inspect: async () => ({ outcome: "answers" }),
  });
  assert.equal(cancelled.winner, undefined, "an aborted race never picks a winner");
  assert.equal(cancelled.tried.every(tried => tried.outcome === "unreachable"), true);

  assert.equal(await pickRoute([primaryCandidate], { signal: aborted.signal }), undefined);
  assert.equal(await pickRoute([primaryCandidate]), primaryCandidate, "a single configured hub dials directly");
  const neitherAnswers = await pickRoute([primaryCandidate, secondaryCandidate], {
    ...clock,
    inspect: async () => ({ outcome: "unreachable" }),
  });
  assert.equal(neitherAnswers, primaryCandidate, "with no answer the primary stays the retry path");
  assert.equal(isConnectivityFailureError("ERR_CONNECTION_REFUSED (-102)"), true);
  assert.equal(isConnectivityFailureError("ERR_CERT_AUTHORITY_INVALID"), false, "TLS failures are not treated as connectivity loss");
  assert.equal(isConnectivityFailureError("not an error code"), false);
});

// ---------------------------------------------------------------------------
// U5: Sandboxed HTML and safe degradation / capability fallback
// ---------------------------------------------------------------------------

test("U5: detached HTML sandbox rejects malformed/oversized options and untrusted content stays contained", () => {
  const maxBounds = { x: -HTML_SANDBOX_MAX_DIMENSION, y: HTML_SANDBOX_MAX_DIMENSION, width: HTML_SANDBOX_MAX_DIMENSION, height: HTML_SANDBOX_MAX_DIMENSION };
  const valid = { id: "card-1", displayMode: "side_panel", html: "<p>Hello</p>", nonce: "nonce-1", bounds: maxBounds, dark: true };
  assert.deepEqual(parseOpenDetachedOptions(valid), valid);
  assert.deepEqual(parseUpdateDetachedOptions({ id: "card-1", html: "<p>Updated</p>", bounds: { x: 1.4, y: 2.6, width: 0, height: 10 }, visible: false, dark: false }), {
    id: "card-1", html: "<p>Updated</p>", bounds: { x: 1, y: 3, width: 0, height: 10 }, visible: false, dark: false,
  });

  for (const [why, raw] of [
    ["missing object", null],
    ["non-object", "card"],
    ["invalid id", { ...valid, id: "bad id/../" }],
    ["empty id", { ...valid, id: "" }],
    ["unknown display mode", { ...valid, displayMode: "window" }],
    ["missing html", { ...valid, html: undefined }],
    ["oversized html", { ...valid, html: "a".repeat(HTML_SANDBOX_MAX_HTML_BYTES + 1) }],
    ["multibyte oversized html", { ...valid, html: "\u00e9".repeat(HTML_SANDBOX_MAX_HTML_BYTES / 2 + 1) }],
    ["empty nonce", { ...valid, nonce: "" }],
    ["oversized nonce", { ...valid, nonce: "n".repeat(129) }],
    ["missing bounds", { ...valid, bounds: undefined }],
    ["non-finite bounds", { ...valid, bounds: { x: Infinity, y: 0, width: 10, height: 10 } }],
    ["negative width", { ...valid, bounds: { x: 0, y: 0, width: -1, height: 10 } }],
    ["out-of-range coordinate", { ...valid, bounds: { x: HTML_SANDBOX_MAX_DIMENSION + 1, y: 0, width: 10, height: 10 } }],
  ] as const) {
    assert.equal(parseOpenDetachedOptions(raw), undefined, why);
  }
  for (const [why, raw] of [
    ["missing id", { html: "<p>x</p>" }],
    ["invalid id", { id: "bad id", html: "<p>x</p>" }],
    ["oversized html", { id: "card-1", html: "a".repeat(HTML_SANDBOX_MAX_HTML_BYTES + 1) }],
    ["invalid bounds", { id: "card-1", bounds: { x: 0, y: 0, width: NaN, height: 10 } }],
    ["unknown display mode", { id: "card-1", displayMode: "popup" }],
    ["non-boolean dark", { id: "card-1", dark: "yes" }],
    ["non-boolean visible", { id: "card-1", visible: 1 }],
  ] as const) {
    assert.equal(parseUpdateDetachedOptions(raw), undefined, why);
  }

  // Detached session authorization is one-shot per exact data: URL; everything else fails closed.
  const token = encodeDetachedHtmlDataURL("<p>trusted host card</p>");
  let tokens = 1;
  const consume = (url: string) => {
    if (url !== token || tokens <= 0) return false;
    tokens -= 1;
    return true;
  };
  assert.equal(allowDetachedSandboxRequest({ url: "about:blank", resourceType: "mainFrame" }, consume), true);
  assert.equal(tokens, 1, "about:blank setup does not consume the document authorization");
  assert.equal(allowDetachedSandboxRequest({ url: "data:image/png;base64,AAAA", resourceType: "image" }, consume), true);
  assert.equal(tokens, 1, "inline image subresources do not consume the document authorization");
  assert.equal(allowDetachedSandboxRequest({ url: token, resourceType: "mainFrame" }, consume), true);
  assert.equal(allowDetachedSandboxRequest({ url: token, resourceType: "mainFrame" }, consume), false, "a reused document authorization is refused");
  assert.equal(allowDetachedSandboxRequest({ url: `${token}x`, resourceType: "mainFrame" }, consume), false, "the authorized document must match exactly");
  assert.equal(allowDetachedSandboxRequest({ url: "https://attacker.invalid/", resourceType: "mainFrame" }, consume), false);
  assert.equal(allowDetachedSandboxRequest({ url: "file:///etc/hosts", resourceType: "xhr" }, consume), false);
  assert.equal(allowDetachedSandboxRequest({ url: "data:text/html,<script>1</script>", resourceType: "script" }, consume), false);
  assert.equal(allowDetachedSandboxRequest({ url: "blob:null/00000000-0000-4000-8000-000000000000", resourceType: "script" }, consume), false);

  // Inline data subresources allow only raster images and fonts; SVG, scripts and remote fetches are refused.
  assert.equal(isAllowedInlineDataSubresource("data:image/png;base64,AAAA", "image"), true);
  assert.equal(isAllowedInlineDataSubresource("data:image/webp;base64,AAAA", "image"), true);
  assert.equal(isAllowedInlineDataSubresource("data:image/svg+xml;base64,AAAA", "image"), false);
  assert.equal(isAllowedInlineDataSubresource("data:font/woff2;base64,AAAA", "font"), true);
  assert.equal(isAllowedInlineDataSubresource("data:image/png;base64,AAAA", "script"), false);
  assert.equal(isAllowedInlineDataSubresource("https://evil.example/i.png", "image"), false);
  assert.equal(isAllowedInlineDataSubresource("data:image/png;base64,<script>", "image"), false);

  // Pinned hub session requests preserve the SPKI restriction for non-sandboxed hub traffic and block sandboxed egress.
  const pin = { origin: "https://hub.example:18662", fp: "A".repeat(43) };
  const sandboxedFrame: FrameLike = {
    parent: { parent: null, url: "https://hub.example:18662/", origin: "https://hub.example:18662" },
    url: "about:srcdoc",
    name: `${HTML_SANDBOX_FRAME_MARKER}card`,
    origin: "null",
    frameTreeNodeId: 7,
  };
  assert.equal(isSandboxedFrame(sandboxedFrame, new Set([7])), true);
  assert.equal(isSandboxedFrame({ parent: null, url: "https://hub.example:18662/" }), false, "the hub main frame is never sandboxed");
  assert.equal(allowHubSessionRequest({ url: "https://hub.example:18662/api/v1/health", resourceType: "xhr" }, pin), true);
  assert.equal(allowHubSessionRequest({ url: "https://hub.example:9999/api/v1/health", resourceType: "xhr" }, pin), false);
  assert.equal(allowHubSessionRequest({ url: "https://attacker.invalid/fetch", resourceType: "xhr", frame: sandboxedFrame, initiatorOrigin: "null" }, pin, new Set([7])), false);
  assert.equal(allowHubSessionRequest({ url: "about:srcdoc", resourceType: "subFrame", frame: sandboxedFrame, initiatorOrigin: "null" }, pin, new Set([7])), true);
  assert.equal(allowHubSessionRequest({ url: "data:image/png;base64,AAAA", resourceType: "image", frame: sandboxedFrame, initiatorOrigin: "null" }, pin, new Set([7])), true);
  assert.equal(shouldBlockFrameNavigation({ url: "https://attacker.invalid/leak", isMainFrame: false, frame: sandboxedFrame, initiator: sandboxedFrame }, new Set([7])), true);
  assert.equal(shouldBlockFrameNavigation({ url: "about:srcdoc", isMainFrame: false, frame: sandboxedFrame, initiator: sandboxedFrame.parent }, new Set([7])), false, "the hub parent may commit a sandboxed srcdoc child");
  assert.equal(shouldBlockFrameNavigation({ url: "https://hub.example:18662/next", isMainFrame: true, frame: null, initiator: null }, new Set([7])), false);

  // A deep malicious frame chain is bounded and classified fail-closed without recursion.
  let deep: FrameLike = { parent: null, url: "https://attacker.invalid/", origin: "https://attacker.invalid" };
  for (let i = 0; i < 200; i++) deep = { parent: deep, url: "https://attacker.invalid/", origin: "https://attacker.invalid" };
  assert.equal(isSandboxedFrame(deep), true, "chains beyond the depth bound fail closed");

  // Detached document preparation always injects the strict offline CSP in the real head, even against hostile markup.
  const preparedPlain = prepareDetachedHtmlDocument("<p>body</p>");
  assert.match(preparedPlain, /<meta http-equiv="Content-Security-Policy" content="[^"]*default-src 'none'/);
  assert.match(preparedPlain, /connect-src 'none'/);
  assert.ok(preparedPlain.includes("<p>body</p>"));
  assert.ok(preparedPlain.endsWith("</body></html>"));
  const hostile = "\ufeff<!-- prologue --><!doctype html><html><head data-x=\">\" ><meta http-equiv=\"Content-Security-Policy\" content=\"default-src *\"><title>x</title></head><body><script>fetch('https://evil.invalid')</script></body></html>";
  const preparedHostile = prepareDetachedHtmlDocument(hostile);
  const headTagEnd = preparedHostile.indexOf('<head data-x=">" >') + '<head data-x=">" >'.length;
  const injectedMetaEnd = preparedHostile.indexOf(">", headTagEnd) + 1;
  const injectedMeta = preparedHostile.slice(headTagEnd, injectedMetaEnd);
  assert.match(injectedMeta, /^<meta http-equiv="Content-Security-Policy" content="/, "our CSP is inserted directly in the real head, not inside an attribute or prologue");
  assert.match(injectedMeta, /default-src 'none'/);
  assert.match(injectedMeta, /connect-src 'none'/);
  assert.ok(preparedHostile.indexOf('content="default-src *"') > injectedMetaEnd, "the host CSP comes before the untrusted document CSP and cannot widen it");
  const decoded = Buffer.from(encodeDetachedHtmlDataURL("<p>hello</p>").split(",", 2)[1]!, "base64").toString("utf8");
  assert.equal(decoded, prepareDetachedHtmlDocument("<p>hello</p>"));

  // Detached HTML card bridge open targets are restricted to https and safe persona://open routes.
  assert.equal(isAllowedBridgeOpenURL("https://hub.example/persona/s/box/chat"), true);
  assert.equal(isAllowedBridgeOpenURL("persona://open/s/box/chat?at=1"), true);
  assert.equal(isAllowedBridgeOpenURL("http://insecure.example/"), false);
  assert.equal(isAllowedBridgeOpenURL("javascript:alert(1)"), false);
  assert.equal(isAllowedBridgeOpenURL("file:///etc/hosts"), false);
  assert.equal(isAllowedBridgeOpenURL("data:text/html,<script>"), false);
  assert.equal(isAllowedBridgeOpenURL("https://u:p@hub.example/"), false);
  assert.equal(isAllowedBridgeOpenURL("persona://link?url=https%3A%2F%2Fhub.example"), false);
  assert.equal(isAllowedBridgeOpenURL("persona://pair?token=secret"), false);
  assert.equal(isAllowedBridgeOpenURL("https://hub.example/\nnext"), false);
  assert.equal(isAllowedBridgeOpenURL(`https://hub.example/${"a".repeat(2030)}`), false);

  // The sandbox self-probe passes and the status defaults to unverified when guards are absent.
  assert.equal(verifyHtmlSandboxPolicies(), true);
  assert.equal(unverifiedHtmlSandboxStatus().verified, false);
  assert.equal(HTML_SANDBOX_MAX_VIEWS, 4);
  assert.equal(HTML_SANDBOX_MAX_TEXT_LENGTH, 8_000);
});

test("U5: preload exposes the HTML sandbox capability only for a fully verified status and falls back safely", async () => {
  const source = await readFile(join(SRC, "preload.cts"), "utf8");
  const { outputText } = ts.transpileModule(source, {
    fileName: "preload.cts",
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2023 },
  });
  type Bridge = Record<string, unknown> & {
    htmlSandbox?: {
      readonly mode: string;
      readonly verified: boolean;
      readonly frameMarker: string;
      readonly partition: string;
      openDetached(options: unknown): Promise<unknown>;
      updateDetached(options: unknown): Promise<unknown>;
      closeDetached(id?: string): Promise<void>;
      onEvent(callback: (event: Record<string, unknown>) => void): () => void;
    };
  };
  function expose(status: unknown | (() => never)): { bridge: Bridge; channels: Array<[string, unknown[]]>; ipc: EventEmitter } {
    const channels: Array<[string, unknown[]]> = [];
    const ipc = Object.assign(new EventEmitter(), {
      send(channel: string, ...args: unknown[]) { channels.push([channel, args]); },
      sendSync(channel: string) {
        if (channel === "desktop:html-sandbox-status") {
          if (typeof status === "function") return (status as () => never)();
          return status;
        }
        return undefined;
      },
      invoke(channel: string, ...args: unknown[]) {
        channels.push([channel, args]);
        return Promise.resolve({ ok: true, channel });
      },
    });
    let bridge: Bridge | undefined;
    runInNewContext(outputText, {
      exports: {},
      process: { platform: "darwin", isMainFrame: true },
      require(name: string) {
        assert.equal(name, "electron");
        return {
          contextBridge: {
            exposeInMainWorld(key: string, value: Bridge) {
              assert.equal(key, "personaDesktop");
              bridge = value;
            },
          },
          ipcRenderer: ipc,
        };
      },
    });
    assert.ok(bridge);
    return { bridge, channels, ipc };
  }

  const validStatus = {
    mode: HTML_SANDBOX_MODE,
    verified: true,
    frameMarker: HTML_SANDBOX_FRAME_MARKER,
    partition: HTML_SANDBOX_PARTITION,
  };
  for (const [why, bad] of [
    ["sendSync throws", () => { throw new Error("ipc unavailable"); }],
    ["null status", null],
    ["not verified", { ...validStatus, verified: false }],
    ["missing verified", { ...validStatus, verified: undefined }],
    ["wrong mode", { ...validStatus, mode: "iframes" }],
    ["empty marker", { ...validStatus, frameMarker: "" }],
    ["persistent partition", { ...validStatus, partition: "persist:hub" }],
  ] as const) {
    const { bridge } = expose(bad);
    assert.equal("htmlSandbox" in bridge, false, `${why} must omit the capability so Web falls back safely`);
  }

  const good = expose(validStatus);
  const sandbox = good.bridge.htmlSandbox;
  assert.ok(sandbox);
  assert.equal(sandbox.verified, true);
  assert.equal(sandbox.mode, validStatus.mode);
  assert.equal(sandbox.partition, validStatus.partition);
  assert.deepEqual(await sandbox.openDetached({ id: "c1" }), { ok: true, channel: "desktop:html-sandbox-open" });
  assert.deepEqual(await sandbox.updateDetached({ id: "c1" }), { ok: true, channel: "desktop:html-sandbox-update" });
  await sandbox.closeDetached("c1");
  const events: Record<string, unknown>[] = [];
  const unsubscribe = sandbox.onEvent(event => events.push(event));
  good.ipc.emit("desktop:html-sandbox-event", {}, { id: "c1", nonce: "n", kind: "resize", height: 120 });
  assert.deepEqual(events, [{ id: "c1", nonce: "n", kind: "resize", height: 120 }]);
  unsubscribe();
  assert.equal(good.ipc.listenerCount("desktop:html-sandbox-event"), 0, "unsubscribe removes the preload listener");
  assert.ok(good.channels.some(([channel, args]) => channel === "desktop:html-sandbox-open" && args.length === 1));
  assert.ok(good.channels.some(([channel, args]) => channel === "desktop:html-sandbox-close" && args[0] === "c1"));
});

// ---------------------------------------------------------------------------
// U6: Core UI governance for desktop entries/menus
// ---------------------------------------------------------------------------

test("U6: optional entries are default-off, platform-scoped and only declared menu/tray/live controls render", async () => {
  const updates: Array<Record<string, unknown>> = [];
  const store = { update: async (patch: Record<string, unknown>) => { updates.push(patch); } };
  const saved = { trayCall: 1, trayMeeting: "true", locateInSidebar: [], fileMenu: {}, island: "on", unknown: true };
  const defaults = new EntryPreferences("darwin", store, saved as Record<string, unknown>);
  assert.deepEqual(defaults.settings().map(item => [item.key, item.surface, item.enabled]), [
    ["trayCall", "tray", false],
    ["trayMeeting", "tray", false],
    ["locateInSidebar", "view", false],
    ["fileMenu", "file", false],
  ], "only explicit booleans enable optional entries");
  assert.equal(defaults.enabled("island"), false);
  assert.equal(updates.length, 0, "reading preferences never writes defaults");

  const enabled = new EntryPreferences("darwin", store);
  await enabled.setShortcut("locateInSidebar", true);
  await enabled.setShortcut("fileMenu", true);
  assert.deepEqual(updates, [{ locateInSidebar: true }, { fileMenu: true }]);
  for (const invalid of ["hub", "unknown", "island", "__proto__", "constructor"]) {
    await assert.rejects(enabled.setShortcut(invalid, true), TypeError, invalid);
  }
  await assert.rejects(enabled.setShortcut("trayCall", "true"), TypeError);
  assert.equal(enabled.enabled("trayCall"), false);
  assert.equal(updates.length, 2, "invalid entries never write state");

  // Platform-scoped entries: Windows/Linux expose only tray shortcuts and cannot enable file/view/island entries.
  const windows = new EntryPreferences("win32", store, { fileMenu: true, locateInSidebar: true, island: true, trayMeeting: true } as Record<string, unknown>);
  assert.deepEqual(windows.settings().map(item => [item.key, item.surface, item.enabled]), [
    ["trayCall", "tray", false],
    ["trayMeeting", "tray", true],
  ]);
  for (const key of ["fileMenu", "locateInSidebar", "island"] as const) {
    assert.equal(windows.enabled(key), false, key);
  }
  await assert.rejects(windows.setShortcut("fileMenu", true), TypeError);
  await assert.rejects(windows.setShortcut("locateInSidebar", true), TypeError);
  await windows.setIsland(true);
  assert.equal(windows.enabled("island"), false, "non-macOS island cannot be enabled");
  assert.deepEqual(updates.at(-1), { island: false });

  // A failed save leaves the previous choice and menu state unchanged.
  const failing = new EntryPreferences("darwin", { update: async () => { throw new Error("disk full"); } }, { trayCall: true });
  assert.equal(failing.enabled("trayCall"), true);
  await assert.rejects(failing.setShortcut("trayCall", false), /disk full/);
  assert.equal(failing.enabled("trayCall"), true);

  // Every optional shortcut is declared with exactly one owner surface and localized title/hint in all locales.
  const en = await loadStrings(LOCALES, "en");
  for (const [key, entry] of Object.entries(SHORTCUTS)) {
    assert.ok(["tray", "view", "file"].includes(entry.surface), `${key} has a declared surface`);
    assert.ok(en[entry.title]?.trim(), `${key} title is localized`);
    assert.ok(en[entry.hint]?.trim(), `${key} hint is localized`);
    for (const locale of ["zh-Hans", "ja"] as const) {
      const words = await loadStrings(LOCALES, locale);
      assert.ok(words[entry.title]?.trim(), `${locale} ${key} title`);
      assert.ok(words[entry.hint]?.trim(), `${locale} ${key} hint`);
    }
  }
  assert.equal(SHORTCUTS.locateInSidebar.surface, "view");
  assert.equal(SHORTCUTS.fileMenu.surface, "file");

  // Menu templates respect declared surface boundaries: no non-macOS application menu, locate item hidden until opted in.
  assert.equal(appMenuTemplate("win32", "Persona", en, defaults, { locateInSidebar: () => {} }), null);
  assert.equal(appMenuTemplate("linux", "Persona", en, defaults, { locateInSidebar: () => {} }), null);
  let located = 0;
  const template = appMenuTemplate("darwin", "Persona", en, defaults, { locateInSidebar: () => { located += 1; } });
  assert.ok(template);
  type MenuLike = { role?: string; label?: string; visible?: boolean; click?: unknown; submenu?: MenuLike[]; accelerator?: string };
  const flatten = (items: readonly MenuLike[]): MenuLike[] => items.flatMap(item => [item, ...flatten(item.submenu ?? [])]);
  const defaultItems = flatten(template as unknown as MenuLike[]);
  const locateLabel = en[SHORTCUTS.locateInSidebar.title]!;
  const defaultLocate = defaultItems.find(item => item.label === locateLabel);
  assert.ok(defaultLocate);
  assert.equal(defaultLocate.visible, false, "the optional locate entry is default-hidden");
  assert.equal(defaultItems.some(item => item.accelerator !== undefined), false, "desktop menus rely on native role accelerators");
  for (const item of defaultItems) {
    if (item.role !== undefined) assert.ok((NATIVE_ROLES as readonly string[]).includes(item.role), `role ${item.role} is a declared native role`);
  }
  await enabled.setShortcut("locateInSidebar", true);
  const enabledTemplate = appMenuTemplate("darwin", "Persona", en, enabled, { locateInSidebar: () => { located += 1; } });
  assert.ok(enabledTemplate);
  const enabledLocate = flatten(enabledTemplate as unknown as MenuLike[]).find(item => item.label === locateLabel);
  assert.ok(enabledLocate);
  assert.equal(enabledLocate.visible, true, "enabling the preference makes the locate entry visible");
  Reflect.apply(enabledLocate.click as (...args: unknown[]) => void, undefined, []);
  assert.equal(located, 1, "the locate menu item runs the single View action");

  // Live actions and required tray controls stay declared and cannot be reclassified as optional shortcuts.
  const allLiveActions = ["answer", "call", "decline", "hang-up", "mute", "open", "pause-recording", "resume-recording", "start-meeting", "stop-recording", "unmute"];
  assert.deepEqual(Object.keys(LIVE).sort(), allLiveActions, "every declared live/ring action is placed exactly once in the registry");
  for (const required of ["mute", "unmute", "hang-up", "stop-recording"]) {
    assert.equal((LIVE as Record<string, { tray?: string }>)[required]?.tray, "required", `${required} is a required tray control`);
  }
  assert.equal("tray" in LIVE["pause-recording"], false, "island-only actions never appear in the tray");
  assert.equal("tray" in LIVE["resume-recording"], false);
  assert.equal("tray" in LIVE.answer, false);
  assert.equal("tray" in LIVE.decline, false);
  assert.deepEqual(Object.keys(ZOOM).sort(), zoomRoles.slice().sort());
  for (const role of zoomRoles) assert.ok((NATIVE_ROLES as readonly string[]).includes(role), `${role} is a declared native menu role`);
  assert.equal(new Set(NATIVE_ROLES).size, NATIVE_ROLES.length, "no native role is registered twice");
  assert.deepEqual(Object.keys(TRAY).sort(), ["open", "quit"]);
  assert.deepEqual(Object.keys(UPDATE).sort(), ["check", "restart"]);

  const trayLog: string[] = [];
  const liveLabels = {
    call: "Call", startMeeting: "Start meeting", onCall: "On {name}", mute: "Mute", unmute: "Unmute",
    hangUp: "Hang up", recording: "Recording {name}", stopRecording: "Stop recording",
  };
  const liveItems = (live: ReturnType<typeof parseLive>, prefs: EntryPreferences) => liveMenu(live, liveLabels, prefs);
  const allOff = new EntryPreferences("darwin", store);
  assert.deepEqual(liveItems(parseLive({ offers: { call: true, meeting: true } }), allOff), [], "optional live starts stay hidden until opted in");
  await allOff.setShortcut("trayCall", true);
  await allOff.setShortcut("trayMeeting", true);
  assert.deepEqual(liveItems(parseLive({ offers: { call: true, meeting: true } }), allOff).map(item => item.action), ["call", "start-meeting"]);
  assert.deepEqual(liveItems(parseLive({ offers: { call: false, meeting: false } }), allOff), [], "an enabled preference never starts unavailable work");
  const busyLive = parseLive({ offers: { call: true, meeting: true }, call: { name: "Avery", muted: false }, recording: { name: "Standup", paused: true } });
  assert.deepEqual(liveItems(busyLive, allOff).map(item => item.action), [undefined, "mute", "hang-up", undefined, "stop-recording"], "required live controls appear even with every optional shortcut off");

  const menu = trayTemplate({ open: "Open", quit: "Quit" }, updateMenu({ phase: "idle", manual: false, notice: "failed" }, { update_check: "Check", update_failed: "Failed" }), {
    open: () => trayLog.push("open"),
    quit: () => trayLog.push("quit"),
    update: action => trayLog.push(action),
    live: action => trayLog.push(action),
  }, liveItems(busyLive, allOff));
  for (const item of menu) {
    if (item.click) Reflect.apply(item.click as (...args: unknown[]) => void, undefined, []);
  }
  assert.ok(trayLog.includes("open") && trayLog.includes("quit") && trayLog.includes("mute") && trayLog.includes("hang-up") && trayLog.includes("stop-recording"));
  assert.ok(menu.some(item => item.label === "Failed" && (item as { action?: unknown }).action === undefined && (item as { click?: unknown }).click === undefined), "an update status line has no action");

  let opened = 0;
  let recovered = 0;
  const existingWindow = { isDestroyed: () => false, show: () => { opened += 1; }, focus: () => { opened += 1; } };
  openDesktop(existingWindow, async () => {}, async () => { recovered += 1; });
  assert.equal(opened, 2);
  assert.equal(recovered, 0, "opening an existing window never reconnects or reopens recovery");
  openDesktop(undefined, async () => { throw new Error("offline"); }, async () => { recovered += 1; });
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(recovered, 1, "a failed reconnect falls back to local recovery");

  // File-menu context targets accept only the two declared hub routes and refuse path/machine injection.
  const fileHub = parseHubAddress("https://hub.example/persona/");
  assert.deepEqual(fileMenuTarget(fileHub, { mediaType: "none", linkURL: "https://hub.example/persona/file?machine=box&path=%2Fwork%2Fnotes.txt", srcURL: "" }), {
    machine: "box", path: "/work/notes.txt", video: false,
  });
  const video = fileMenuTarget(fileHub, { mediaType: "video", linkURL: "", srcURL: "https://hub.example/persona/api/v1/machines/box/file/download?path=%2Fwork%2Fclip.mp4&sig=1" });
  assert.deepEqual(video, {
    machine: "box", path: "/work/clip.mp4", video: true, browser: "https://hub.example/persona/file?machine=box&path=%2Fwork%2Fclip.mp4&inline=1",
  });
  for (const [why, source] of [
    ["off-hub link", { mediaType: "none", linkURL: "https://evil.example/persona/file?machine=box&path=/a", srcURL: "" }],
    ["wrong route", { mediaType: "none", linkURL: "https://hub.example/persona/other?machine=box&path=/a", srcURL: "" }],
    ["duplicate machine", { mediaType: "none", linkURL: "https://hub.example/persona/file?machine=box&machine=other&path=/a", srcURL: "" }],
    ["target parameter", { mediaType: "none", linkURL: "https://hub.example/persona/file?machine=box&path=/a&target=x", srcURL: "" }],
    ["machine path separator", { mediaType: "none", linkURL: "https://hub.example/persona/file?machine=box%2F1&path=/a", srcURL: "" }],
    ["machine whitespace", { mediaType: "none", linkURL: "https://hub.example/persona/file?machine=bo%20x&path=/a", srcURL: "" }],
    ["control character in path", { mediaType: "none", linkURL: "https://hub.example/persona/file?machine=box&path=/a%00b", srcURL: "" }],
    ["oversized path", { mediaType: "none", linkURL: `https://hub.example/persona/file?machine=box&path=/${"a".repeat(5000)}`, srcURL: "" }],
    ["video route with non-video path", { mediaType: "video", linkURL: "", srcURL: "https://hub.example/persona/api/v1/machines/box/file/download?path=%2Fwork%2Fnotes.txt" }],
    ["video route carrying machine param", { mediaType: "video", linkURL: "", srcURL: "https://hub.example/persona/api/v1/machines/box/file/download?machine=box&path=%2Fwork%2Fclip.mp4" }],
    ["malformed media src", { mediaType: "video", linkURL: "", srcURL: "not a url" }],
  ] as const) {
    assert.equal(fileMenuTarget(fileHub, source as never), undefined, why);
  }
  assert.equal(await localFile({ machine: "box", path: "relative/path", video: false }, async () => "box"), false);
  assert.equal(await localFile({ machine: "box", path: "/tmp/../etc/passwd", video: false }, async () => "box"), false);
  assert.equal(await localFile({ machine: "box", path: "/tmp\\evil", video: false }, async () => "box"), false);
  assert.equal(await localFile({ machine: "box", path: "/tmp/ok.txt", video: false }, async () => "other"), false, "another machine's file is never opened locally");
});

// ---------------------------------------------------------------------------
// R4/R5: Bounded shell work and deterministic size/state limits
// ---------------------------------------------------------------------------

test("R4/R5: route history, candidate plans, zoom steps and shell projections stay within fixed bounds", async () => {
  const candidates = routeCandidates({ primary: "https://a.example/", alt: ["https://b.example/"] });
  const [a, b] = candidates as readonly [typeof candidates[number], typeof candidates[number]];
  const preferences = new HubRoutePreferences();
  // 40 networks is far past the 8-history bound; only the newest 8 may survive.
  for (let i = 0; i < 40; i++) {
    preferences.record(`net-${i}`, [{ candidate: a, outcome: "answers", rttMs: 10 + i }]);
  }
  assert.equal(preferences.smoothedRtt("net-0", a), Infinity, "old network histories are evicted");
  assert.equal(preferences.smoothedRtt("net-31", a), Infinity);
  assert.equal(preferences.smoothedRtt("net-32", a), 42, "the newest eight network histories remain");
  assert.equal(preferences.smoothedRtt("net-39", a), 49);
  preferences.record("net-39", [{ candidate: a, outcome: "answers", rttMs: 59 }]);
  assert.equal(preferences.smoothedRtt("net-39", a), 54, "RTT sampling remains a bounded two-sample moving average");
  assert.equal(preferences.smoothedRtt("net-32", a), 42, "recording one network keeps other retained histories");
  preferences.record("net-39", [{ candidate: b, outcome: "answers", rttMs: 5 }]);
  preferences.prefer("net-39", b);
  assert.deepEqual(preferences.order("net-39", candidates).map(c => c.hub.url.href), ["https://b.example/", "https://a.example/"]);
  assert.deepEqual(preferences.order("unknown-net", candidates).map(c => c.hub.url.href), ["https://a.example/", "https://b.example/"]);

  // Route plans cap alt/via entries and deduplicate, regardless of how many input entries are supplied.
  const noisyRoute = {
    primary: "https://primary.example/",
    alt: Array.from({ length: 30 }, (_, i) => `https://alt-${i}.example/`),
    via: Array.from({ length: 30 }, (_, i) => `https://via-${i}.example/`),
  };
  const built = buildSavedHubRoute({
    primary: parseHubAddress("https://primary.example/"),
    alt: noisyRoute.alt.map(value => parseHubAddress(value)),
    via: noisyRoute.via.map(value => parseHubAddress(value)),
  });
  assert.ok(built);
  assert.equal(built.alt?.length, 8, "alt candidates are capped at 8");
  assert.equal(built.via?.length, 8, "via candidates are capped at 8");
  assert.equal(new Set(built.alt).size, built.alt?.length, "alt candidates are deduplicated");
  const parsed = parseSavedHubRoute(built, { expectedPrimary: parseHubAddress("https://primary.example/") });
  assert.ok(parsed);
  assert.equal(parsed.alt?.length, 8);
  assert.equal(parsed.via?.length, 8);
  const routed = routeCandidates(parsed);
  assert.ok(routed.length <= 17, "route candidates remain primary + 8 alt + 8 via");
  assert.equal(new Set(routed.map(c => c.hub.url.href)).size, routed.length, "route candidates never duplicate an address");
  const dumped = routeCandidates({
    primary: "https://primary.example/",
    alt: [...built.alt!, "not a url", "https://user:pw@alt.example/", ...built.alt!],
    via: [...built.via!, "http://remote.example/", ...built.via!],
  });
  assert.ok(dumped.length <= 17);
  assert.equal(dumped.some(c => c.hub.url.href.includes("user:pw") || c.hub.url.href.includes("remote.example")), false);

  // Zoom uses a fixed Chromium factor ladder: pressing a key many times is bounded and stops saving at the limits.
  class ZoomContents extends EventEmitter {
    factor = 1;
    mode = "default";
    getZoomFactor(): number { return this.factor; }
    setZoomFactor(factor: number): void { this.factor = factor; }
    setZoomMode(mode: string): void { this.mode = mode; }
    press(key: string): void {
      let prevented = false;
      this.emit("before-input-event", { preventDefault: () => { prevented = true; } }, {
        type: "keyDown", key, control: true, shift: key === "+",
      });
      assert.equal(prevented, true, `${key} is consumed by the zoom handler`);
    }
  }
  const saved: number[] = [];
  const zoom = new WindowZoom("win32", async factor => { saved.push(factor); });
  const contents = new ZoomContents();
  zoom.attach(contents);
  for (let i = 0; i < 200; i++) contents.press("=");
  assert.equal(contents.factor, 5, "zoom stops at the declared maximum");
  const savesAtMaximum = saved.length;
  for (let i = 0; i < 200; i++) contents.press("=");
  assert.equal(saved.length, savesAtMaximum, "repeated keys at the maximum perform no unbounded writes");
  assert.ok(savesAtMaximum <= 17, `at most the 17 fixed zoom steps can be saved (got ${savesAtMaximum})`);
  for (let i = 0; i < 200; i++) contents.press("-");
  assert.equal(contents.factor, 0.25, "zoom stops at the declared minimum");
  assert.ok(saved.length <= 34, "each direction walks at most the fixed factor ladder once");
  assert.ok(saved.every(factor => factor >= 0.25 && factor <= 5));
  for (let i = 0; i < 5; i++) contents.press("0");
  assert.equal(saved.at(-1), 1, "reset returns to the default zoom once");
  assert.equal(saved.length <= 35, true, "repeated resets stay within the fixed factor ladder");

  // Bounded text/state caps for shell projections: notifications, island rows, live names and ring copy.
  const island = islandState({
    needsYou: -5,
    working: 9_999_999,
    unread: 3,
    summary: "S".repeat(300),
    rows: [
      // Invalid rows and off-hub routes come before the valid rows so island-model.ts evaluates and drops
      // them before the ISLAND_ROWS cap can short-circuit the scan.
      { title: "evil", state: "bogus", route: "/s/x/y" },
      { title: "no-route", state: "working", route: "https://evil.example/x" },
      ...Array.from({ length: 20 }, (_, i) => ({ title: `Row ${i}`, state: "working", label: "L", line: "x".repeat(300), route: `/s/m${i}/s${i}` })),
    ],
  });
  assert.ok(island);
  assert.equal(island.rows.length, 5, "the island keeps at most ISLAND_ROWS rows");
  assert.deepEqual(island.rows.map(row => row.title), ["Row 0", "Row 1", "Row 2", "Row 3", "Row 4"],
    "invalid rows and off-hub routes are dropped without consuming the row cap");
  assert.equal(island.working, 1_000_000, "counts are clamped");
  assert.equal(island.needsYou, 0, "negative counts fail to zero");
  assert.ok(island.summary.length <= 200);
  assert.ok(island.rows.every(row => row.line.length <= 200 && row.title.length <= 200));
  assert.equal(island.rows.some(row => row.title === "evil" || row.title === "no-route"), false, "invalid rows and off-hub routes are dropped");
  const live = parseLive({ offers: { call: true, meeting: false }, call: { name: "N".repeat(300), muted: false } });
  assert.equal(live.call?.name.length, 80, "live call names are capped");
  assert.deepEqual(parseRing({ id: "r1", title: "T".repeat(300), body: "B".repeat(700), answer: "A".repeat(100), decline: "D".repeat(100) }), {
    id: "r1", title: "T".repeat(200), body: "B".repeat(500), answer: "A".repeat(40), decline: "D".repeat(40),
  });
  assert.equal(externalBrowserURL("https://example.com/"), "https://example.com/");
  assert.equal(externalBrowserURL("file:///etc/hosts"), undefined);
  assert.equal(externalBrowserURL("https://user:pw@example.com/"), undefined);
});

// ---------------------------------------------------------------------------
// Hardened U1 regression coverage (formerly repro pins; flipped with the production fixes)
// ---------------------------------------------------------------------------

test("U1: setup IPC rejects missing or detached main frames on privileged actions and accepts a live main frame", async (t) => {
  // Desktop setup IPC guard (desktop/src/setup-ipc.ts): fromSetup requires a live main frame matching the
  // sender's mainFrame and rejects null/undefined and detached frames, aligned with desktop/src/ipc.ts and
  // desktop/src/island.ts. During frame destruction/navigation races setup handlers must fail closed
  // instead of accepting privileged mutations (shortcut set, login item, hub connect).
  const handlers = new Map<string, (event: unknown, ...args: unknown[]) => Promise<unknown>>();
  const ipcMain = {
    handle(channel: string, fn: (event: unknown, ...args: unknown[]) => Promise<unknown>) { handlers.set(channel, fn); },
    removeHandler(channel: string) { handlers.delete(channel); },
  };
  const key = "__personaDesktopUxInvariantsSetupStub";
  let loginWrites = 0;
  const state = {
    ipcMain,
    app: {
      isPackaged: true,
      getLocale: () => "en-US",
      getLoginItemSettings: () => ({ openAtLogin: true, status: "enabled" }),
      setLoginItemSettings: () => { loginWrites += 1; },
    },
  };
  (globalThis as Record<string, unknown>)[key] = state;
  const caseId = ++ipcStubSeq;
  const electronUrl = `virtual:electron-ux-invariants-setup?case=${caseId}`;
  const hooks = registerHooks({
    resolve(specifier, context, nextResolve) {
      if (specifier === "electron") return { url: electronUrl, shortCircuit: true };
      return nextResolve(specifier, context);
    },
    load(url, context, nextLoad) {
      if (url === electronUrl) {
        return {
          format: "module",
          shortCircuit: true,
          source: `const s = globalThis[${JSON.stringify(key)}];
export const ipcMain = s.ipcMain;
export const app = s.app;
export const net = { fetch: async () => new Response("") };
export const protocol = { handle: () => {} };
export const shell = { openExternal: async () => {} };`,
        };
      }
      return nextLoad(url, context);
    },
  });
  t.after(() => {
    hooks.deregister();
    delete (globalThis as Record<string, unknown>)[key];
  });
  const mod = await import(`../src/setup-ipc.js?case=${caseId}`) as typeof import("../src/setup-ipc.js");
  const entries = new EntryPreferences("darwin", { update: async () => {} });
  const changed: string[] = [];
  const hub = parseHubAddress("https://hub.example/");
  const cleanup = mod.installSetupIPC({
    isDestroyed: () => false,
    get webContents() { return webContents; },
  } as unknown as BrowserWindow, {
    entries,
    shortcutChanged: surface => { changed.push(surface); },
    hub: () => hub,
    hasMainWindow: () => false,
    connectionFailed: () => false,
    connect: async () => ({ ok: true }),
  });
  t.after(cleanup);

  const webContents = {
    destroyed: false,
    isDestroyed: () => false,
    mainFrame: null as { detached?: boolean; id: number } | null,
    getURL: () => SETUP_URL,
  };
  const setShortcut = handlers.get("desktop:setup-shortcut-set")!;
  const loginGet = handlers.get("desktop:setup-login-get")!;
  const loginSet = handlers.get("desktop:setup-login-set")!;

  // Null or undefined main frame while the frame is being destroyed: every privileged setup channel fails closed.
  for (const missingFrame of [null, undefined] as const) {
    await assert.rejects(setShortcut({ sender: webContents, senderFrame: missingFrame }, "trayCall", true), /Invalid setup window/);
    assert.deepEqual(await loginGet({ sender: webContents, senderFrame: missingFrame }), { enabled: false });
    assert.deepEqual(await loginSet({ sender: webContents, senderFrame: missingFrame }, true), { enabled: false });
  }
  assert.equal(entries.enabled("trayCall"), false, "a missing setup main frame cannot change shortcuts");
  assert.deepEqual(changed, [], "the shortcut change callback never fires for a missing main frame");
  assert.equal(loginWrites, 0, "a missing setup main frame cannot write the login item");

  // Detached main frame whose last URL is still the setup page: also rejected without mutating state.
  const detachedFrame = { id: 7, detached: true };
  webContents.mainFrame = detachedFrame;
  await assert.rejects(setShortcut({ sender: webContents, senderFrame: detachedFrame }, "fileMenu", true), /Invalid setup window/);
  assert.deepEqual(await loginGet({ sender: webContents, senderFrame: detachedFrame }), { enabled: false });
  assert.deepEqual(await loginSet({ sender: webContents, senderFrame: detachedFrame }, true), { enabled: false });
  assert.equal(entries.enabled("fileMenu"), false, "a detached setup main frame cannot change shortcuts");
  assert.deepEqual(changed, [], "the shortcut change callback never fires for a detached main frame");
  assert.equal(loginWrites, 0, "a detached setup main frame cannot write the login item");

  // A genuine live main frame continues to pass privileged reads and writes.
  const liveFrame = { id: 8, detached: false };
  webContents.mainFrame = liveFrame;
  await setShortcut({ sender: webContents, senderFrame: liveFrame }, "trayCall", true);
  assert.equal(entries.enabled("trayCall"), true, "a live setup main frame can change shortcuts");
  assert.deepEqual(changed, ["tray"]);
  assert.deepEqual(await loginGet({ sender: webContents, senderFrame: liveFrame }), { enabled: true, requiresApproval: false });
  assert.deepEqual(await loginSet({ sender: webContents, senderFrame: liveFrame }, true), { enabled: true, requiresApproval: false });
  assert.equal(loginWrites, 1, "a live setup main frame can write the login item");
});
