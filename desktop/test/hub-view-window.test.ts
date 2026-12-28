import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import { registerHooks } from "node:module";
import test from "node:test";
import type { BaseWindow, WebContentsView } from "electron";
import { seeded } from "./seeded.js";

class MockWebContents extends EventEmitter {
  destroyed = false;
  closeCalls = 0;
  readonly emitDestroyedOnClose: boolean;

  constructor(emitDestroyedOnClose = false) {
    super();
    this.emitDestroyedOnClose = emitDestroyedOnClose;
  }

  isDestroyed(): boolean {
    return this.destroyed;
  }

  close(_opts?: { waitForBeforeUnload?: boolean }): void {
    if (this.destroyed) throw new Error("Object has been destroyed");
    this.closeCalls++;
    this.destroyed = true;
    if (this.emitDestroyedOnClose) this.emit("destroyed");
  }

  loadURL(_url: string): Promise<void> {
    if (this.destroyed) throw new Error("Object has been destroyed");
    return Promise.resolve();
  }

  destroyExternally(): void {
    if (this.destroyed) return;
    this.destroyed = true;
    this.emit("destroyed");
  }
}

class MockHost extends EventEmitter {
  destroyed = false;
  vibrancyCalls: unknown[] = [];
  backgroundCalls: string[] = [];
  removedViews: unknown[] = [];

  readonly contentView = {
    removeChildView: (view: unknown) => {
      if (this.destroyed) throw new Error("Object has been destroyed");
      this.removedViews.push(view);
    },
  };

  isDestroyed(): boolean {
    return this.destroyed;
  }

  setVibrancy(type: unknown): void {
    if (this.destroyed) throw new Error("Object has been destroyed");
    this.vibrancyCalls.push(type);
  }

  setBackgroundColor(color: string): void {
    if (this.destroyed) throw new Error("Object has been destroyed");
    this.backgroundCalls.push(color);
  }

  closeExternally(): void {
    if (this.destroyed) return;
    this.destroyed = true;
    this.emit("closed");
  }
}

class MockView {
  visible = true;
  backgroundCalls: string[] = [];

  constructor(readonly webContents: MockWebContents) {}

  getVisible(): boolean {
    if (this.webContents.destroyed) throw new Error("Object has been destroyed");
    return this.visible;
  }

  setBackgroundColor(color: string): void {
    if (this.webContents.destroyed) throw new Error("Object has been destroyed");
    this.backgroundCalls.push(color);
  }
}

let fixtureId = 0;
async function loadHubViewWindow(t: test.TestContext) {
  const id = ++fixtureId;
  const electronUrl = `virtual:electron-hub-view-window?case=${id}`;
  const hooks = registerHooks({
    resolve(specifier, context, nextResolve) {
      return specifier === "electron" ? { url: electronUrl, shortCircuit: true } : nextResolve(specifier, context);
    },
    load(url, context, nextLoad) {
      if (url !== electronUrl) return nextLoad(url, context);
      return { format: "module", shortCircuit: true, source: "export class BaseWindow {} export class WebContentsView {}" };
    },
  });
  t.after(() => hooks.deregister());
  const mod = await import(`../src/hub-view-window.js?case=${id}`) as typeof import("../src/hub-view-window.js");
  return mod.hubViewWindow;
}

test("external webContents destruction emits closed once, detaches view and host listener", async t => {
  const hubViewWindow = await loadHubViewWindow(t);
  const host = new MockHost();
  const webContents = new MockWebContents();
  const view = new MockView(webContents);
  const win = hubViewWindow(host as unknown as BaseWindow, view as unknown as WebContentsView);

  let closedCount = 0;
  let destroyedDuringClosed = false;
  win.once("closed", () => {
    closedCount++;
    destroyedDuringClosed = win.isDestroyed();
  });

  webContents.destroyExternally();
  assert.equal(closedCount, 1);
  assert.equal(destroyedDuringClosed, true);
  assert.equal(win.isDestroyed(), true);
  assert.deepEqual(host.removedViews, [view]);
  assert.equal(host.listenerCount("closed"), 0);

  // Subsequent explicit destroy and host close are no-ops.
  win.destroy();
  host.closeExternally();
  assert.equal(closedCount, 1);
});

test("host window close closes provisional webContents and emits closed once", async t => {
  const hubViewWindow = await loadHubViewWindow(t);
  const host = new MockHost();
  const webContents = new MockWebContents(true);
  const view = new MockView(webContents);
  const win = hubViewWindow(host as unknown as BaseWindow, view as unknown as WebContentsView);

  let closedCount = 0;
  let destroyedDuringClosed = false;
  win.once("closed", () => {
    closedCount++;
    destroyedDuringClosed = win.isDestroyed();
  });

  host.closeExternally();
  assert.equal(webContents.closeCalls, 1);
  assert.equal(webContents.isDestroyed(), true);
  assert.equal(closedCount, 1);
  assert.equal(destroyedDuringClosed, true);
  assert.equal(host.removedViews.length, 0);
  assert.equal(webContents.listenerCount("destroyed"), 0);
});

test("setVibrancy and setBackgroundColor are safe no-ops after teardown", async t => {
  const hubViewWindow = await loadHubViewWindow(t);
  const host = new MockHost();
  const webContents = new MockWebContents();
  const view = new MockView(webContents);
  const win = hubViewWindow(host as unknown as BaseWindow, view as unknown as WebContentsView);

  win.setVibrancy("popover");
  win.setBackgroundColor("#112233");
  assert.deepEqual(host.vibrancyCalls, ["popover"]);
  assert.deepEqual(view.backgroundCalls, ["#112233"]);
  assert.deepEqual(host.backgroundCalls, ["#112233"]);

  win.destroy();
  assert.equal(host.listenerCount("closed"), 0);
  assert.doesNotThrow(() => win.setVibrancy("popover"));
  assert.doesNotThrow(() => win.setBackgroundColor("#445566"));
  assert.deepEqual(host.vibrancyCalls, ["popover"]);
  assert.deepEqual(view.backgroundCalls, ["#112233"]);
  assert.deepEqual(host.backgroundCalls, ["#112233"]);
});

test("seeded teardown interleavings always emit closed once and leave zero leaked listeners", async t => {
  const hubViewWindow = await loadHubViewWindow(t);
  for (let seed = 1; seed <= 120; seed++) {
    const next = seeded(seed);
    const host = new MockHost();
    const webContents = new MockWebContents(next(2) === 1);
    const view = new MockView(webContents);
    view.visible = next(2) === 1;
    const win = hubViewWindow(host as unknown as BaseWindow, view as unknown as WebContentsView);

    let closedCount = 0;
    let sawDestroyed = false;
    win.on("closed", () => {
      closedCount++;
      sawDestroyed = win.isDestroyed();
    });

    const ops = [
      () => win.destroy(),
      () => host.closeExternally(),
      () => webContents.destroyExternally(),
      () => win.setVibrancy(null),
      () => win.setBackgroundColor("#000000"),
    ];
    for (let step = 0; step < 6; step++) {
      ops[next(ops.length)]!();
    }
    win.destroy();
    host.closeExternally();
    webContents.destroyExternally();

    assert.equal(closedCount, 1, `seed ${seed}: closed must fire exactly once`);
    assert.equal(sawDestroyed, true, `seed ${seed}: isDestroyed must be true during closed`);
    assert.equal(win.isDestroyed(), true, `seed ${seed}: adapter must be destroyed`);
    assert.equal(webContents.isDestroyed(), true, `seed ${seed}: webContents must be closed`);
    assert.equal(host.listenerCount("closed"), 0, `seed ${seed}: host listener must not leak`);
    assert.equal(webContents.listenerCount("destroyed"), 0, `seed ${seed}: webContents listener must not leak`);
  }
});
