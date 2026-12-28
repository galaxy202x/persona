import assert from "node:assert/strict";
import { EventEmitter, once } from "node:events";
import { registerHooks } from "node:module";
import test from "node:test";
import type { BrowserWindowConstructorOptions } from "electron";
import { hubPartition } from "../src/sessions.js";
import { parseHubAddress } from "../src/urls.js";
import { seeded } from "./seeded.js";

interface RequestDetails { method: string; url: string }
interface ResponseDetails {
  webContentsId: number;
  frame: object;
  initiatorOrigin: string;
  resourceType: string;
  url: string;
  statusCode: number;
}
type WebRequestHandler<Details> = (details: Details, callback: (response: { cancel?: boolean }) => void) => void;

let fixtureNumber = 0;

async function routeSessionFixture(t: test.TestContext) {
  const events = new EventEmitter();
  const windows: MockWindow[] = [];
  let request: WebRequestHandler<RequestDetails> | null = null;
  let response: WebRequestHandler<ResponseDetails> | null = null;
  let requestPermission: ((_contents: unknown, permission: string, callback: (granted: boolean) => void) => void) | null = null;
  let checkPermission: (() => boolean) | null = null;
  const session = {
    get cookies(): never { return assert.fail("confirmation must not read session credentials"); },
    webRequest: {
      onBeforeSendHeaders(handler: typeof request) { request = handler; },
      onHeadersReceived(handler: typeof response) { response = handler; },
    },
    setPermissionRequestHandler(handler: typeof requestPermission) { requestPermission = handler; },
    setPermissionCheckHandler(handler: typeof checkPermission) { checkPermission = handler; },
  };
  class MockWindow {
    readonly webContents = Object.assign(new EventEmitter(), {
      id: 41,
      mainFrame: {},
      session,
      openWindow: undefined as (() => { action: string }) | undefined,
      setWindowOpenHandler(handler: () => { action: string }) { this.openWindow = handler; },
    });
    destroyed = false;
    loadedURL: string | undefined;
    constructor(readonly options: BrowserWindowConstructorOptions) { windows.push(this); }
    async loadURL(url: string) {
      this.loadedURL = url;
      events.emit("load", url);
    }
    isDestroyed() { return this.destroyed; }
    destroy() { this.destroyed = true; }
  }
  const id = ++fixtureNumber;
  const stubKey = `__personaRouteSession${id}`;
  const electronUrl = `virtual:electron-route-session?case=${id}`;
  Reflect.set(globalThis, stubKey, MockWindow);
  const hooks = registerHooks({
    resolve(specifier, context, nextResolve) {
      return specifier === "electron" ? { url: electronUrl, shortCircuit: true } : nextResolve(specifier, context);
    },
    load(url, context, nextLoad) {
      if (url !== electronUrl) return nextLoad(url, context);
      return { format: "module", shortCircuit: true, source: `export const BrowserWindow = globalThis[${JSON.stringify(stubKey)}];` };
    },
  });
  t.after(() => {
    hooks.deregister();
    Reflect.deleteProperty(globalThis, stubKey);
  });
  const { confirmRouteSession } = await import(`../src/route-session.js?case=${id}`) as typeof import("../src/route-session.js");
  return {
    confirmRouteSession,
    windows,
    loaded: () => once(events, "load"),
    blocksRequest(details: RequestDetails) {
      assert.ok(request);
      let cancel: boolean | undefined;
      request(details, result => { cancel = result.cancel; });
      return cancel;
    },
    blocksResponse(details: ResponseDetails) {
      assert.ok(response);
      let cancel: boolean | undefined;
      response(details, result => { cancel = result.cancel; });
      return cancel;
    },
    assertNoPermissions() {
      assert.equal(checkPermission?.(), false);
      assert.ok(requestPermission);
      requestPermission(null, "notifications", granted => assert.equal(granted, false));
    },
    assertCleaned() {
      assert.ok(windows.every(window => window.destroyed));
      assert.equal(request, null);
      assert.equal(response, null);
    },
  };
}

const target = parseHubAddress("https://candidate.example/persona/");
const websocketURL = "wss://candidate.example/persona/api/v1/ws?client=desktop";

test("only the authenticated upgrade from the candidate's top frame confirms its session", async t => {
  const fixture = await routeSessionFixture(t);
  const signal = new AbortController().signal;
  const loaded = fixture.loaded();
  const result = fixture.confirmRouteSession(target, signal, async (window, address) => {
    assert.equal(window, fixture.windows[0]);
    assert.equal(address, target);
  });
  assert.deepEqual(await loaded, [target.url.href]);
  const window = fixture.windows[0]!;
  assert.equal(window.options.show, false);
  assert.deepEqual(window.options.webPreferences, {
    partition: hubPartition(target), sandbox: true, contextIsolation: true, nodeIntegration: false,
  });
  fixture.assertNoPermissions();
  assert.deepEqual(window.webContents.openWindow?.(), { action: "deny" });
  for (const event of ["will-navigate", "will-redirect"]) {
    let prevented = false;
    window.webContents.emit(event, { preventDefault: () => { prevented = true; } });
    assert.equal(prevented, true);
  }

  const upgrade = {
    webContentsId: window.webContents.id,
    frame: window.webContents.mainFrame,
    initiatorOrigin: target.url.origin,
    resourceType: "webSocket",
    url: websocketURL,
    statusCode: 101,
  };
  for (const invalid of [
    { webContentsId: 42 }, { frame: {} }, { initiatorOrigin: "https://other.example" },
    { resourceType: "xhr" }, { url: "wss://other.example/persona/api/v1/ws" },
    { url: "wss://candidate.example/api/v1/ws" }, { statusCode: 401 }, { statusCode: 200 },
  ]) {
    assert.equal(fixture.blocksResponse({ ...upgrade, ...invalid }), false);
    assert.equal(window.destroyed, false);
  }
  assert.equal(fixture.blocksResponse(upgrade), true);
  assert.equal(await result, true);
  fixture.assertCleaned();
});

test("session confirmation blocks writes and unrelated requests and tears down on abort", async t => {
  const fixture = await routeSessionFixture(t);
  const abort = new AbortController();
  const loaded = fixture.loaded();
  const result = fixture.confirmRouteSession(target, abort.signal, async () => {});
  await loaded;
  assert.equal(fixture.blocksRequest({ method: "GET", url: websocketURL }), false);
  assert.equal(fixture.blocksRequest({ method: "GET", url: target.url.href }), false);
  assert.equal(fixture.blocksRequest({ method: "HEAD", url: target.url.href }), false);
  assert.equal(fixture.blocksRequest({ method: "POST", url: target.url.href }), true);
  assert.equal(fixture.blocksRequest({ method: "GET", url: "https://other.example/persona/" }), true);
  assert.equal(fixture.blocksRequest({ method: "GET", url: "https://candidate.example/outside/" }), true);
  abort.abort();
  assert.equal(await result, false);
  fixture.assertCleaned();
});

test("abort before session confirmation or during pin setup prevents a page load", async t => {
  const fixture = await routeSessionFixture(t);
  assert.equal(await fixture.confirmRouteSession(target, AbortSignal.abort(), async () => {
    assert.fail("an aborted confirmation must not begin pin setup");
  }), false);
  assert.equal(fixture.windows.length, 0);
  const abort = new AbortController();
  let finishPinSetup!: () => void;
  const pinSetup = new Promise<void>(resolve => { finishPinSetup = resolve; });
  const result = fixture.confirmRouteSession(target, abort.signal, () => pinSetup);
  assert.equal(fixture.windows.length, 1);
  abort.abort();
  assert.equal(await result, false);
  fixture.assertCleaned();
  finishPinSetup();
  await pinSetup;
  assert.equal(fixture.windows[0]?.loadedURL, undefined);
  fixture.assertCleaned();
});

test("onHeadersReceived still invokes callback and fails closed when mainFrame throws after destruction", async t => {
  const fixture = await routeSessionFixture(t);
  const abort = new AbortController();
  const loaded = fixture.loaded();
  const result = fixture.confirmRouteSession(target, abort.signal, async () => {});
  await loaded;
  const window = fixture.windows[0]!;
  Object.defineProperty(window.webContents, "mainFrame", {
    configurable: true,
    get() { throw new Error("Object has been destroyed"); },
  });
  const cancel = fixture.blocksResponse({
    webContentsId: window.webContents.id,
    frame: {},
    initiatorOrigin: target.url.origin,
    resourceType: "webSocket",
    url: websocketURL,
    statusCode: 101,
  });
  assert.equal(cancel, false);
  abort.abort();
  assert.equal(await result, false);
  fixture.assertCleaned();
});

test("synchronous applyPin throw settles false, cleans up abort listener and clears probe", async t => {
  const fixture = await routeSessionFixture(t);
  const abort = new AbortController();
  let removed = 0;
  const origRemove = abort.signal.removeEventListener.bind(abort.signal);
  abort.signal.removeEventListener = ((...args: Parameters<typeof abort.signal.removeEventListener>) => {
    if (args[0] === "abort") removed++;
    return origRemove(...args);
  }) as typeof abort.signal.removeEventListener;

  const ok = await fixture.confirmRouteSession(target, abort.signal, () => {
    throw new Error("pin setup sync boom");
  });
  assert.equal(ok, false);
  assert.equal(removed, 1, "abort listener must be removed when applyPin throws synchronously");
  fixture.assertCleaned();
});

test("render-process-gone, webContents destroyed, and main-frame did-fail-load abort early while subframe failures do not", async t => {
  for (const trigger of ["render-process-gone", "destroyed", "did-fail-load"] as const) {
    const fixture = await routeSessionFixture(t);
    const abort = new AbortController();
    const loaded = fixture.loaded();
    const result = fixture.confirmRouteSession(target, abort.signal, async () => {});
    await loaded;
    const window = fixture.windows[0]!;

    // Subframe load failure (e.g. blocked third-party iframe) must not abort confirmation.
    window.webContents.emit("did-fail-load", {}, -20, "ERR_BLOCKED_BY_CLIENT", "https://other.example/", false);
    assert.equal(window.destroyed, false);

    if (trigger === "did-fail-load") {
      window.webContents.emit("did-fail-load", {}, -105, "ERR_NAME_NOT_RESOLVED", target.url.href, true);
    } else {
      window.webContents.emit(trigger);
    }
    assert.equal(await result, false, `${trigger} must settle confirmation immediately`);
    fixture.assertCleaned();
  }
});

test("webRequest handlers are still cleared even if probe.destroy throws", async t => {
  const fixture = await routeSessionFixture(t);
  const abort = new AbortController();
  const loaded = fixture.loaded();
  const result = fixture.confirmRouteSession(target, abort.signal, async () => {});
  await loaded;
  const window = fixture.windows[0]!;
  window.destroy = () => {
    window.destroyed = true;
    throw new Error("destroy boom");
  };
  abort.abort();
  await assert.rejects(result, /destroy boom/);
  fixture.assertCleaned();
});

test("seeded lifecycle interleavings settle cleanly without stalling webRequest callbacks or leaking handlers", async t => {
  const fixture = await routeSessionFixture(t);
  for (let seed = 1; seed <= 80; seed++) {
    const next = seeded(seed);
    const abort = new AbortController();
    let resolvePin!: () => void;
    let rejectPin!: (error: Error) => void;
    const pinMode = next(3);
    const pinPromise = new Promise<void>((res, rej) => { resolvePin = res; rejectPin = rej; });
    const result = fixture.confirmRouteSession(target, abort.signal, () => {
      if (pinMode === 0) throw new Error("sync pin error");
      return pinPromise;
    });
    const window = fixture.windows.at(-1)!;
    const mainFrame = window.webContents.mainFrame;
    const upgrade = {
      webContentsId: window.webContents.id,
      frame: mainFrame,
      initiatorOrigin: target.url.origin,
      resourceType: "webSocket",
      url: websocketURL,
      statusCode: 101,
    };

    const actions = [
      () => { if (pinMode === 1) resolvePin(); else if (pinMode === 2) rejectPin(new Error("async pin error")); },
      () => abort.abort(),
      () => window.webContents.emit("render-process-gone"),
      () => {
        Object.defineProperty(window.webContents, "mainFrame", {
          configurable: true,
          get() { throw new Error("Object has been destroyed"); },
        });
        window.webContents.emit("destroyed");
      },
      () => window.webContents.emit("did-fail-load", {}, -20, "blocked", "https://other.example/", false),
      () => window.webContents.emit("did-fail-load", {}, -105, "failed", target.url.href, true),
      () => {
        try { fixture.blocksResponse(upgrade); } catch (err) {
          if (!(err instanceof assert.AssertionError)) throw err;
        }
      },
    ];
    for (let step = 0; step < 5; step++) {
      actions[next(actions.length)]!();
      await Promise.resolve();
    }
    if (pinMode === 1) resolvePin();
    else if (pinMode === 2) rejectPin(new Error("async pin error"));
    abort.abort();

    const verified = await result;
    assert.equal(typeof verified, "boolean", `seed ${seed}`);
    fixture.assertCleaned();
    assert.equal(window.webContents.listenerCount("render-process-gone"), 0, `seed ${seed}`);
    assert.equal(window.webContents.listenerCount("destroyed"), 0, `seed ${seed}`);
    assert.equal(window.webContents.listenerCount("did-fail-load"), 0, `seed ${seed}`);
  }
});
