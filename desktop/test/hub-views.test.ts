import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import { readFile } from "node:fs/promises";
import { registerHooks } from "node:module";
import { join } from "node:path";
import test from "node:test";
import { seeded } from "./seeded.js";
import type { BaseWindow } from "electron";
import { ActiveRouteController, HubViewManager, SessionHandlerOwners, setHubViewLive, type HubSessionHandlers } from "../src/hub-views.js";
import { applyKnownHubEntries } from "../src/hub-switch.js";
import { HubRouteController, HubRoutePreferences, buildSavedHubRoute, type CandidateInspector } from "../src/hub-route.js";
import { parseHubAddress } from "../src/urls.js";
import { MultiHubShellAggregator } from "../src/multi-hub.js";

test("only the Hub with live media opts out of background throttling until its last activity ends", () => {
  const shell = new MultiHubShellAggregator();
  shell.setHubLabel("a", "One");
  shell.setHubLabel("b", "Two");
  shell.setForeground("b");
  const page = () => {
    const changes: boolean[] = [];
    return {
      changes,
      isDestroyed: () => false,
      getBackgroundThrottling: () => changes.at(-1) ?? true,
      setBackgroundThrottling: (allow: boolean) => { changes.push(allow); },
    };
  };
  const a = page(), b = page();
  const call = { name: "Persona", muted: true };
  const recording = { name: "Meeting", paused: false };

  setHubViewLive(shell, "a", a, { call });
  setHubViewLive(shell, "b", b, { offers: { meeting: true } });
  assert.deepEqual(a.changes, [false]);
  assert.deepEqual(b.changes, []);

  setHubViewLive(shell, "a", a, { call, recording });
  setHubViewLive(shell, "a", a, { recording });
  assert.deepEqual(a.changes, [false]);
  setHubViewLive(shell, "b", b, { recording });
  setHubViewLive(shell, "a", a, undefined);
  assert.deepEqual(a.changes, [false, true]);
  assert.deepEqual(b.changes, [false]);

  setHubViewLive(shell, "b", { ...b, isDestroyed: () => true }, undefined);
  assert.equal(shell.hubBusy("b"), false);
  assert.deepEqual(b.changes, [false]);
});

function lease(key: string) {
  return { key, visible: false, disposed: false, live: false, sandboxVisible: false, alive: true,
    setForeground(active: boolean) { this.visible = active; this.sandboxVisible = active; },
    protected() { return this.live; },
    usable() { return this.alive; },
    dispose() { this.disposed = true; this.alive = false; },
  };
}
const add = async (manager: HubViewManager<ReturnType<typeof lease>>, key: string) => {
  const candidate = await manager.prepare(key, async () => lease(key));
  manager.commit(candidate.view);
  return candidate.view;
};

test("three retained Hub views, LRU uses foreground visits and never disposes the foreground", async () => {
  const manager = new HubViewManager<ReturnType<typeof lease>>();
  const a = await add(manager, "a"), b = await add(manager, "b"), c = await add(manager, "c");
  assert.equal(manager.views.length, 3);
  const cached = await manager.prepare("a", async () => { throw new Error("must not reload"); });
  assert.equal(cached.view, a);
  manager.commit(a);
  const d = await add(manager, "d");
  assert.equal(b.disposed, true);
  assert.equal(c.disposed, false);
  assert.equal(a.disposed, false);
  assert.equal(d.visible, true);
  assert.equal(manager.views.length, 3);
});

test("retainBackground inserts before the foreground without changing focus or evicting", async () => {
  const manager = new HubViewManager<ReturnType<typeof lease>>(3);
  const a = await add(manager, "a");
  const b = await add(manager, "b");
  const background = lease("c");
  assert.equal(manager.retainBackground(background), true);
  assert.equal(manager.active, b);
  assert.equal(background.visible, false);
  assert.deepEqual(manager.views.map((view) => view.key), ["a", "c", "b"]);
  const rejected = lease("d");
  assert.equal(manager.retainBackground(rejected), false);
  assert.equal(rejected.disposed, false);
  assert.deepEqual(manager.views.map((view) => view.key), ["a", "c", "b"]);
});

test("live background pages are protected; if no idle slot remains the candidate is refused", async () => {
  const manager = new HubViewManager<ReturnType<typeof lease>>();
  const a = await add(manager, "a"), b = await add(manager, "b");
  a.live = true;
  await add(manager, "c");
  await add(manager, "d");
  assert.equal(a.disposed, false);
  assert.equal(b.disposed, true);
  for (const view of manager.views) view.live = true;
  let created = false;
  await assert.rejects(manager.prepare("e", async () => { created = true; return lease("e"); }));
  assert.equal(created, false);
  assert.equal(manager.views.length, 3);
});

test("failed load and failed persistence leave the original page and sandbox untouched", async () => {
  const manager = new HubViewManager<ReturnType<typeof lease>>();
  const a = await add(manager, "a");
  await assert.rejects(manager.prepare("b", async () => { throw new Error("load failed"); }));
  assert.equal(manager.active, a);
  assert.equal(a.visible, true);
  assert.equal(a.sandboxVisible, true);
  const pending = await manager.prepare("b", async () => lease("b"));
  assert.equal(a.visible, true, "loading does not hide the foreground");
  manager.discard(pending);
  assert.equal(pending.view.disposed, true);
  assert.equal(manager.active, a);
  assert.equal(a.disposed, false);
});

test("background sandboxes hide and restore along with their retained Hub", async () => {
  const manager = new HubViewManager<ReturnType<typeof lease>>();
  const a = await add(manager, "a"), b = await add(manager, "b");
  assert.equal(a.sandboxVisible, false);
  assert.equal(b.sandboxVisible, true);
  manager.commit(a);
  assert.equal(a.sandboxVisible, true);
  assert.equal(b.sandboxVisible, false);
  manager.dispose();
  assert.equal(a.disposed && b.disposed, true);
  assert.equal(manager.views.length, 0);
});

test("committing a replacement view for an existing key disposes the replaced view", async () => {
  const manager = new HubViewManager<ReturnType<typeof lease>>();
  const first = await add(manager, "a");
  const replacement = lease("a");
  manager.commit(replacement);
  assert.equal(first.disposed, true);
  assert.equal(replacement.disposed, false);
  assert.equal(manager.active, replacement);
  assert.equal(manager.views.length, 1);
});

function fakeSession(): HubSessionHandlers & { cleared: string[] } {
  const cleared: string[] = [];
  return {
    cleared,
    webRequest: { onErrorOccurred(listener) { if (listener === null) cleared.push("onErrorOccurred"); } },
    setPermissionRequestHandler(handler) { if (handler === null) cleared.push("permissionRequest"); },
    setPermissionCheckHandler(handler) { if (handler === null) cleared.push("permissionCheck"); },
    setDisplayMediaRequestHandler(handler) { if (handler === null) cleared.push("displayMedia"); },
  };
}

test("same-partition replacement does not clear session security handlers owned by the surviving view", () => {
  const owners = new SessionHandlerOwners();
  const session = fakeSession();
  const first = owners.claim(session);
  const replacement = owners.claim(session);

  // Old view closes after replacement installed handlers on the shared partition.
  assert.equal(owners.release(session, first), false);
  assert.deepEqual(session.cleared, [], "retiring an old view must not null the replacement's session handlers");

  // Releasing a failed replacement while a surviving view still holds a lease must not clear handlers either.
  const failed = owners.claim(session);
  assert.equal(owners.release(session, failed), false);
  assert.deepEqual(session.cleared, []);

  // Only once the final view on the session closes are the four handlers cleared.
  assert.equal(owners.release(session, replacement), true);
  assert.deepEqual(session.cleared, ["onErrorOccurred", "permissionRequest", "permissionCheck", "displayMedia"]);
  // Repeated release is a no-op.
  assert.equal(owners.release(session, replacement), false);
  assert.equal(session.cleared.length, 4);
});

test("closeToTray registers once on the host and suppresses macOS activate when no foreground Hub view is active", async t => {
  const stubKey = "__personaCloseToTrayStub";
  const fakeApp = new EventEmitter();
  (globalThis as Record<string, unknown>)[stubKey] = { app: fakeApp };
  const electronUrl = "virtual:electron-close-to-tray";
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
          source: `const s = globalThis[${JSON.stringify(stubKey)}];
export const app = s.app;
export const Menu = {};
export const Tray = class {};
export const nativeImage = { createFromPath: () => ({}) };`,
        };
      }
      return nextLoad(url, context);
    },
  });
  const originalPlatform = Object.getOwnPropertyDescriptor(process, "platform")!;
  Object.defineProperty(process, "platform", { value: "darwin", configurable: true });
  t.after(() => {
    Object.defineProperty(process, "platform", originalPlatform);
    hooks.deregister();
    delete (globalThis as Record<string, unknown>)[stubKey];
  });

  const trayUrl = `../src/tray.js?case=${"close-to-tray"}`;
  const { closeToTray } = await import(trayUrl) as typeof import("../src/tray.js");
  let visible = false;
  let minimized = false;
  let destroyed = false;
  let shownCount = 0;
  let hiddenCount = 0;
  const host = Object.assign(new EventEmitter(), {
    isDestroyed: () => destroyed,
    isVisible: () => visible,
    isMinimized: () => minimized,
    show: () => { visible = true; minimized = false; shownCount++; },
    hide: () => { visible = false; hiddenCount++; },
  });

  let quitting = false;
  let hasActiveView = false;
  closeToTray(host as unknown as BaseWindow, () => quitting, () => hasActiveView);
  assert.equal(fakeApp.listenerCount("activate"), 1);

  // With no active foreground view (e.g., hidden host during recovery), Dock activate must not show a blank window.
  fakeApp.emit("activate");
  assert.equal(shownCount, 0);
  assert.equal(visible, false);

  // Once a foreground Hub view is active, Dock activate restores the hidden host window.
  hasActiveView = true;
  fakeApp.emit("activate");
  assert.equal(shownCount, 1);
  assert.equal(visible, true);

  // Closing while not quitting hides to tray instead of destroying.
  let prevented = false;
  host.emit("close", { preventDefault: () => { prevented = true; } });
  assert.equal(prevented, true);
  assert.equal(hiddenCount, 1);
  assert.equal(visible, false);

  // Closing while quitting lets the host close and detaches the activate listener.
  quitting = true;
  prevented = false;
  host.emit("close", { preventDefault: () => { prevented = true; } });
  assert.equal(prevented, false);
  destroyed = true;
  host.emit("closed");
  assert.equal(fakeApp.listenerCount("activate"), 0);
});

test("main.ts guards shared session teardown, route controller swaps, live switch continuity, and host-scoped closeToTray", async () => {
  const main = await readFile(join(import.meta.dirname, "..", "..", "src", "main.ts"), "utf8");
  assert.doesNotMatch(main, /backgroundThrottling:\s*false/, "idle Hub views must start with Chromium throttling enabled");
  assert.ok(main.includes("const sessionOwner = sessionOwners.claim(hubSession);"));
  assert.ok(main.includes("sessionOwners.release(hubSession, sessionOwner);"));
  assert.ok(!main.includes("session.setPermissionRequestHandler(null)"), "must never clear shared session handlers unconditionally");

  const sync = main.slice(main.indexOf("function syncRouteController"), main.indexOf("function attachFailoverWatch"));
  assert.ok(!main.includes("controller?: HubRouteController"), "KeptHub must never cache a stopped HubRouteController");
  assert.ok(!sync.includes("kept?.controller"), "syncRouteController must never restart a stopped controller from KeptHub");
  assert.ok(sync.includes("activeRouteController.sync("), "syncRouteController must coordinate via ActiveRouteController");

  const reroute = main.slice(main.indexOf("async function rerouteTo"), main.indexOf("function syncRouteController"));
  assert.ok(reroute.includes("activeRouteController.withReroute("), "rerouteTo must guard its window swap with withReroute");
  assert.ok(main.includes("activeRouteController.windowClosed(current)"), "closed handler must notify ActiveRouteController");
  assert.ok(main.includes("isHostDestroyed: () => host.isDestroyed()"), "HtmlSandboxController must check host destruction independently of view destruction");
  assert.ok(main.includes("dispose: () => { htmlSandbox.dispose(); current.destroy(); }"), "kept.dispose must dispose htmlSandbox before destroying view");
  assert.ok(main.includes("usable: () => !kept.crashed && !current.isDestroyed()"), "KeptHub must report unusable after renderer crash");

  const commit = main.slice(main.indexOf("  commit: () =>"), main.indexOf("  rollback: () =>"));
  assert.match(commit, /if \(!pending\.view\.usable\(\)\) throw new Error\("Hub view crashed before commit"\);/);
  assert.ok(commit.indexOf("pending.view.usable()") < commit.indexOf("hubViews.commit(pending.view)"));
  assert.ok(!commit.includes("desktop:live-action"), "switching must leave live sessions running");

  assert.equal(main.match(/closeToTray\(/g)?.length, 1, "closeToTray must be registered once on the host window");
  assert.ok(main.includes("closeToTray(host, () => quitting, () => Boolean(hubViews.active));"));
});

test("ActiveRouteController creates a fresh HubRouteController after hub switch while preserving preferences", async () => {
  const primary = parseHubAddress("https://primary.example/");
  const alt = parseHubAddress("https://alt.example/");
  const route = buildSavedHubRoute({ primary, alt: [alt] })!;
  const preferences = new HubRoutePreferences();
  const coordinator = new ActiveRouteController<typeof route, { id: string }, HubRouteController>();
  const winA = { id: "win-a" };
  let activeHub = primary;
  let now = 0;
  let reroutes = 0;
  const timers = new Map<number, () => void>();
  let nextTimer = 1;
  const setTimer = ((fn: () => void) => {
    const id = nextTimer++;
    timers.set(id, fn);
    return id as unknown as ReturnType<typeof setTimeout>;
  }) as typeof setTimeout;
  const clearTimer = ((id: ReturnType<typeof setTimeout>) => {
    timers.delete(id as unknown as number);
  }) as typeof clearTimeout;

  const inspect: CandidateInspector = async candidate => {
    if (candidate.hub.url.href === alt.url.href) {
      await Promise.resolve();
      now += 10;
      return { outcome: "answers" };
    }
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();
    now += 300;
    return { outcome: "answers" };
  };
  const create = () => new HubRouteController({
    route,
    active: activeHub,
    preferences,
    inspect,
    now: () => now,
    setTimer,
    clearTimer,
    recheckMs: 1000,
    onReroute: async target => {
      reroutes++;
      activeHub = target.hub;
      return true;
    },
  });

  const first = coordinator.sync({ enabled: true, route, window: winA, activeHref: activeHub.url.href, create });
  assert.ok(first);
  assert.equal(timers.size, 1);

  // Switch away stops the first controller permanently.
  coordinator.stop();
  assert.equal(coordinator.current, undefined);
  assert.equal(timers.size, 0);
  // Calling recheck on the stopped instance must be a no-op.
  assert.equal(await first.recheckPreferred(), undefined);

  // Switch back to the cached window must instantiate a fresh active controller, never reusing the stopped one.
  const second = coordinator.sync({ enabled: true, route, window: winA, activeHref: activeHub.url.href, create });
  assert.ok(second);
  assert.notEqual(second, first);
  assert.equal(timers.size, 1);
  // Two consecutive materially faster probes trigger reroute on the fresh controller.
  assert.equal(await second.recheckPreferred(), undefined);
  const switched = await second.recheckPreferred();
  assert.equal(switched?.hub.url.href, alt.url.href);
  assert.equal(reroutes, 1);
  coordinator.stop();
});

test("ActiveRouteController preserves reroute AbortSignal across foreground window swap and isolates background closes", async () => {
  const primary = parseHubAddress("https://primary.example/");
  const alt = parseHubAddress("https://alt.example/");
  const route = buildSavedHubRoute({ primary, alt: [alt] })!;
  const coordinator = new ActiveRouteController<typeof route, { id: string }, HubRouteController>();
  let mainWin = { id: "win-1", destroyed: false };
  const bgWin = { id: "win-bg", destroyed: false };
  let currentHub = primary;
  let rerouteAbortedDuringSwap: boolean | undefined;

  const inspect: CandidateInspector = async candidate => (
    candidate.hub.url.href === primary.url.href
      ? { outcome: "unreachable" }
      : { outcome: "answers" }
  );

  const create = () => new HubRouteController({
    route,
    active: currentHub,
    inspect,
    recheckMs: 60_000,
    onReroute: async (target, signal) => coordinator.withReroute(async () => {
      const oldWin = mainWin;
      currentHub = target.hub;
      oldWin.destroyed = true;
      // Destroying the old foreground window during reroute must NOT stop the controller or abort signal.
      coordinator.windowClosed(oldWin);
      rerouteAbortedDuringSwap = signal.aborted;
      assert.equal(signal.aborted, false, "closing old foreground during reroute must not abort AbortSignal");
      mainWin = { id: "win-2", destroyed: false };
      const synced = coordinator.sync({
        enabled: true,
        route,
        window: mainWin,
        activeHref: currentHub.url.href,
        create: () => { throw new Error("must reuse active controller during reroute"); },
      });
      assert.equal(synced, controller);
      assert.equal(coordinator.currentWindow, mainWin);
      return !signal.aborted;
    }, () => !mainWin.destroyed && coordinator.currentRoute === route && coordinator.currentWindow === mainWin),
  });

  const controller = coordinator.sync({ enabled: true, route, window: mainWin, activeHref: currentHub.url.href, create });
  assert.ok(controller);

  // Closing an unrelated background view must not disturb the foreground controller.
  coordinator.windowClosed(bgWin);
  assert.equal(coordinator.current, controller);
  assert.equal(coordinator.currentWindow, mainWin);

  // Trigger a real failover reroute.
  const winner = await controller.handleActiveFailure();
  assert.equal(winner?.hub.url.href, alt.url.href);
  assert.equal(rerouteAbortedDuringSwap, false);
  assert.equal(coordinator.current, controller);
  assert.equal(coordinator.currentWindow, mainWin);
  assert.equal(controller.active.url.href, alt.url.href);

  // Unexpected foreground close outside reroute stops and clears the controller, and a new window rebuilds it.
  mainWin.destroyed = true;
  coordinator.windowClosed(mainWin);
  assert.equal(coordinator.current, undefined);
  assert.equal(coordinator.currentRoute, undefined);
  assert.equal(coordinator.currentWindow, undefined);

  mainWin = { id: "win-3", destroyed: false };
  const rebuilt = coordinator.sync({ enabled: true, route, window: mainWin, activeHref: currentHub.url.href, create });
  assert.ok(rebuilt);
  assert.notEqual(rebuilt, controller);
  coordinator.stop();
});

test("ActiveRouteController stops the controller if reroute ends without a live foreground window", async () => {
  const primary = parseHubAddress("https://primary.example/");
  const alt = parseHubAddress("https://alt.example/");
  const route = buildSavedHubRoute({ primary, alt: [alt] })!;
  const coordinator = new ActiveRouteController<typeof route, { id: string }, { active: typeof primary; started: number; stopped: number; start(): void; stop(): void }>();
  const win = { id: "win-1" };
  let stopped = 0;
  const ctrl = { active: primary, started: 0, stopped: 0, start() { this.started++; }, stop() { this.stopped++; stopped++; } };
  coordinator.sync({ enabled: true, route, window: win, activeHref: primary.url.href, create: () => ctrl });

  await coordinator.withReroute(async () => {
    coordinator.windowClosed(win);
    assert.equal(stopped, 0, "must not stop mid-reroute");
  }, () => false);

  assert.equal(stopped, 1, "must stop in finally when foreground did not survive");
  assert.equal(coordinator.current, undefined);
});

test("HubViewManager evicts crashed background and foreground views and recreates cleanly without blocking capacity", async () => {
  const manager = new HubViewManager<ReturnType<typeof lease>>(3);
  const a = await add(manager, "a");
  const b = await add(manager, "b");
  const c = await add(manager, "c");
  assert.equal(manager.views.length, 3);

  // Case 1: Cached view becomes unusable -> prepare discards it and loads fresh instead of reusing it.
  a.alive = false;
  const recreatedA = await manager.prepare("a", async () => lease("a"));
  assert.equal(recreatedA.fresh, true);
  assert.notEqual(recreatedA.view, a);
  assert.equal(a.disposed, true);
  manager.commit(recreatedA.view);
  assert.equal(manager.active, recreatedA.view);

  // Case 2: Unusable background view does NOT block the 3-slot capacity check even when all other views are protected.
  recreatedA.view.live = true;
  b.live = true;
  c.live = true;
  b.alive = false;
  const d = await manager.prepare("d", async () => lease("d"));
  assert.equal(d.fresh, true);
  assert.equal(b.disposed, true, "unusable background view must be evicted before capacity refusal");
  manager.commit(d.view);
  assert.equal(manager.views.length, 3);
  assert.equal(manager.get("b"), undefined);

  // Case 3: Crashed foreground view is immediately evicted on switch-away and does not block capacity.
  d.view.live = false;
  d.view.alive = false;
  // Remaining background views (recreatedA and c) are both protected, yet switching away from crashed foreground d succeeds!
  const e = await manager.prepare("e", async () => lease("e"));
  assert.equal(e.fresh, true);
  manager.commit(e.view);
  assert.equal(d.view.disposed, true, "crashed foreground view must be disposed on switch-away");
  assert.equal(manager.get("d"), undefined, "crashed foreground view must not occupy a cached slot");
  assert.equal(manager.views.length, 3);

  // Switching back to "d" later must load a brand-new view.
  c.live = false;
  const d2 = await manager.prepare("d", async () => lease("d"));
  assert.equal(d2.fresh, true);
  assert.notEqual(d2.view, d.view);
});

test("HubViewManager.commit keeps active set while synchronously disposing crashed or replaced views and prepare preserves crashed foreground on failure", async () => {
  const observedActiveDuringDispose: Array<string | undefined> = [];
  const manager = new HubViewManager<ReturnType<typeof lease>>(3);

  function trackedLease(key: string) {
    const view = lease(key);
    const origDispose = view.dispose.bind(view);
    view.dispose = () => {
      observedActiveDuringDispose.push(manager.active?.key);
      // Mirrors main.ts closed listener calling hubViews.forget(kept) synchronously during destroy().
      manager.forget(view);
      origDispose();
    };
    return view;
  }

  // Case 1: Switching away from a crashed foreground must keep manager.active === next during synchronous dispose().
  const crashedFg = trackedLease("a");
  manager.commit(crashedFg);
  crashedFg.alive = false;

  // If prepare() on the crashed foreground key itself fails, crashedFg must remain in pool until commit().
  await assert.rejects(manager.prepare("a", async () => { throw new Error("recreate failed"); }));
  assert.equal(manager.get("a"), crashedFg, "failed prepare must not detach foreground from pool");
  assert.equal(manager.active, crashedFg);

  const nextB = trackedLease("b");
  manager.commit(nextB);
  assert.equal(crashedFg.disposed, true);
  assert.equal(manager.active, nextB);
  assert.deepEqual(observedActiveDuringDispose, ["b"], "active must already point to next view before old crashed foreground disposes");

  // Case 2: Same-key replacement must also keep manager.active === replacement during synchronous dispose().
  const replacementB = trackedLease("b");
  manager.commit(replacementB);
  assert.equal(nextB.disposed, true);
  assert.equal(manager.active, replacementB);
  assert.deepEqual(observedActiveDuringDispose, ["b", "b"], "active must point to replacement during synchronous same-key dispose");
});

test("ActiveRouteController.withReroute binds rerouting state to its owning controller so a stale reroute cannot disrupt a newer Hub's controller", async () => {
  const hubA = parseHubAddress("https://hub-a.example/");
  const hubB = parseHubAddress("https://hub-b.example/");
  const routeA = buildSavedHubRoute({ primary: hubA, alt: [parseHubAddress("https://hub-a-alt.example/")] })!;
  const routeB = buildSavedHubRoute({ primary: hubB, alt: [parseHubAddress("https://hub-b-alt.example/")] })!;

  type FakeCtrl = { active: typeof hubA; started: number; stopped: number; start(): void; stop(): void };
  const makeCtrl = (active: typeof hubA): FakeCtrl => ({
    active,
    started: 0,
    stopped: 0,
    start() { this.started++; },
    stop() { this.stopped++; },
  });

  const coordinator = new ActiveRouteController<typeof routeA, { id: string }, FakeCtrl>();
  const winA = { id: "win-a" };
  const winB = { id: "win-b" };
  const ctrlA = makeCtrl(hubA);
  const ctrlB = makeCtrl(hubB);

  coordinator.sync({ enabled: true, route: routeA, window: winA, activeHref: hubA.url.href, create: () => ctrlA });
  assert.equal(coordinator.current, ctrlA);

  let releaseStaleA!: () => void;
  const staleAGate = new Promise<void>(resolve => { releaseStaleA = resolve; });
  const staleRerouteA = coordinator.withReroute(async () => {
    await staleAGate;
    return false;
  }, () => false);
  assert.equal(coordinator.isRerouting, true);

  // User switches to Hub B while Hub A's reroute is awaiting confirmRouteSession.
  coordinator.stop();
  assert.equal(ctrlA.stopped, 1);
  assert.equal(coordinator.isRerouting, false);
  coordinator.sync({ enabled: true, route: routeB, window: winB, activeHref: hubB.url.href, create: () => ctrlB });
  assert.equal(coordinator.current, ctrlB);

  // Hub B starts its own reroute while Hub A's stale withReroute unwinds.
  let releaseRerouteB!: () => void;
  const rerouteBGate = new Promise<void>(resolve => { releaseRerouteB = resolve; });
  const rerouteB = coordinator.withReroute(async () => {
    await rerouteBGate;
    return true;
  }, () => true);
  assert.equal(coordinator.isRerouting, true);

  // Hub A's stale withReroute finishes with keepAlive() === false: must NOT clear Hub B's rerouting state or stop ctrlB.
  releaseStaleA();
  await staleRerouteA;
  assert.equal(coordinator.current, ctrlB, "stale Hub A finally must not stop Hub B's controller");
  assert.equal(ctrlB.stopped, 0);
  assert.equal(coordinator.isRerouting, true, "stale Hub A finally must not clear Hub B's rerouting flag");

  releaseRerouteB();
  await rerouteB;
  assert.equal(coordinator.isRerouting, false);
  assert.equal(coordinator.current, ctrlB);
  assert.equal(ctrlB.stopped, 0);
  coordinator.stop();
});

test("seeded retained-view operations preserve LRU, protection, and one foreground lease", async () => {
  for (let seed = 1; seed <= 200; seed++) {
    const next = seeded(seed);
    const manager = new HubViewManager<ReturnType<typeof lease>>();
    const model = new Map<string, ReturnType<typeof lease>>();
    let active: ReturnType<typeof lease> | undefined;
    for (let step = 0; step < 40; step++) {
      const key = String(next(5));
      const existing = model.get(key);
      const msg = `seed ${seed}, step ${step}`;
      switch (next(8)) {
        case 0:
        case 1:
        case 2: {
          const blocked = !existing && model.size === 3 && [...model.values()].every(v => v.live);
          if (blocked) {
            await assert.rejects(manager.prepare(key, async () => assert.fail(msg)), /busy/);
            break;
          }
          const candidate = await manager.prepare(key, async () => lease(key));
          assert.equal(candidate.fresh, !existing, msg);
          if (existing) assert.equal(candidate.view, existing, msg);
          assert.equal(manager.active, active, msg);
          if (next(4) === 0) {
            manager.discard(candidate);
            assert.equal(candidate.view.disposed, candidate.fresh, msg);
            break;
          }
          if (!existing && next(5) === 0) {
            candidate.view.alive = false;
            assert.throws(() => manager.commit(candidate.view), /crashed/, msg);
            manager.discard(candidate);
            assert.equal(candidate.view.disposed, true, msg);
            break;
          }
          const victim = !existing && model.size === 3 ? [...model.values()].find(v => !v.live) : undefined;
          manager.commit(candidate.view);
          if (victim) {
            model.delete(victim.key);
            assert.equal(victim.disposed, true, msg);
          }
          model.delete(key);
          model.set(key, candidate.view);
          active = candidate.view;
          break;
        }
        case 3: if (existing) existing.live = !existing.live; break;
        case 4:
          if (existing) {
            manager.forget(existing);
            existing.dispose();
            model.delete(key);
            if (active === existing) active = undefined;
          }
          break;
        case 5:
          if (!existing) manager.forget(lease(key));
          break;
        case 6:
          if (next(4) === 0) {
            manager.dispose();
            assert.ok([...model.values()].every(v => v.disposed), msg);
            model.clear();
            active = undefined;
          }
          break;
        case 7: {
          const background = lease(key);
          background.alive = next(4) !== 0;
          const accepted = !existing && model.size < manager.limit && background.alive;
          assert.equal(manager.retainBackground(background), accepted, msg);
          assert.equal(background.disposed, false, msg);
          if (accepted) {
            if (active) model.delete(active.key);
            model.set(key, background);
            if (active) model.set(active.key, active);
          }
          break;
        }
      }
      assert.equal(manager.active, active, msg);
      assert.deepEqual(manager.views, [...model.values()], msg);
      for (const view of manager.views) {
        assert.equal(view.visible, view === active, msg);
        assert.equal(view.sandboxVisible, view === active, msg);
        assert.equal(view.disposed, false, msg);
      }
    }
  }
});

test("commit refuses a candidate when all slots become protected during persistence", async () => {
  const manager = new HubViewManager<ReturnType<typeof lease>>();
  const a = await add(manager, "a"), b = await add(manager, "b"), c = await add(manager, "c");
  const candidate = await manager.prepare("d", async () => lease("d"));
  for (const view of [a, b, c]) view.live = true;
  assert.throws(() => manager.commit(candidate.view), /No idle Hub view/);
  assert.equal(manager.active, c);
  assert.deepEqual(manager.views, [a, b, c]);
  manager.discard(candidate);
  assert.equal(candidate.view.disposed, true);
});

test("seeded route controller interleavings preserve owner, window and stop-once invariants", async () => {
  function controller(href: string) {
    return { active: { url: { href } }, starts: 0, stops: 0,
      start() { this.starts++; }, stop() { this.stops++; } };
  }
  for (let seed = 1; seed <= 200; seed++) {
    const next = seeded(seed);
    const routes = [{}, {}], windows = [{}, {}, {}];
    const coordinator = new ActiveRouteController<object, object, ReturnType<typeof controller>>();
    const created: ReturnType<typeof controller>[] = [];
    const pending: Array<{ owner: ReturnType<typeof controller>; keep: boolean; finish: () => void; done: Promise<void> }> = [];
    let current: ReturnType<typeof controller> | undefined;
    let currentRoute: object | undefined, currentWindow: object | undefined;
    const clear = () => { current = currentRoute = currentWindow = undefined; };
    for (let step = 0; step < 40; step++) {
      const route = routes[next(routes.length)]!, window = windows[next(windows.length)]!;
      const href = String(next(2));
      const rerouting = Boolean(current && pending.some(p => p.owner === current));
      const msg = `seed ${seed}, step ${step}`;
      switch (next(6)) {
        case 0:
        case 1: {
          const reuse = current && currentRoute === route && (rerouting || (currentWindow === window && current.active.url.href === href));
          const result = coordinator.sync({ enabled: true, route, window, activeHref: href, create: () => {
            assert.ok(!reuse, msg);
            const fresh = controller(href);
            created.push(fresh);
            return fresh;
          } });
          assert.equal(result, reuse ? current : created.at(-1), msg);
          current = result;
          currentRoute = route;
          currentWindow = window;
          break;
        }
        case 2:
          coordinator.windowClosed(window);
          if (currentWindow === window) {
            if (rerouting) currentWindow = undefined;
            else clear();
          }
          break;
        case 3:
          coordinator.stop();
          clear();
          break;
        case 4:
          if (current && !rerouting) {
            const keep = next(2) === 0;
            let finish!: () => void;
            const gate = new Promise<void>(resolve => { finish = resolve; });
            pending.push({ owner: current, keep, finish, done: coordinator.withReroute(() => gate, () => keep) });
          }
          break;
        case 5: {
          const [p] = pending.splice(next(Math.max(1, pending.length)), 1);
          if (p) {
            p.finish();
            await p.done;
            if (p.owner === current && !p.keep) clear();
          }
          break;
        }
      }
      assert.equal(coordinator.current, current, msg);
      assert.equal(coordinator.currentRoute, currentRoute, msg);
      assert.equal(coordinator.currentWindow, currentWindow, msg);
      assert.equal(coordinator.isRerouting, Boolean(current && pending.some(p => p.owner === current)), msg);
      for (const c of created) {
        assert.equal(c.starts, 1, msg);
        assert.equal(c.stops, c === current ? 0 : 1, msg);
      }
    }
    coordinator.stop();
    for (const p of pending) { p.finish(); await p.done; }
  }
});

test("HubViewManager allows switching from an idle foreground Hub when background slots are protected and keeps commit atomic on overflow", async () => {
  // Case 1: Two protected background Hubs + one idle foreground Hub (limit=3) -> switching to a 4th Hub evicts the old foreground.
  const manager = new HubViewManager<ReturnType<typeof lease>>(3);
  const a = await add(manager, "a");
  const b = await add(manager, "b");
  const c = await add(manager, "c");
  a.live = true;
  b.live = true;
  c.live = false;

  const candidateD = await manager.prepare("d", async () => lease("d"));
  assert.equal(candidateD.fresh, true);
  manager.commit(candidateD.view);
  assert.equal(a.disposed, false);
  assert.equal(b.disposed, false);
  assert.equal(c.disposed, true, "idle previous foreground must be evicted when background slots are protected");
  assert.equal(manager.active, candidateD.view);
  assert.equal(manager.views.length, 3);

  // Case 2: limit=1 allows switching away from an idle foreground Hub, and rejects when the foreground is protected.
  const single = new HubViewManager<ReturnType<typeof lease>>(1);
  const onlyA = await add(single, "a");
  const onlyB = await single.prepare("b", async () => lease("b"));
  single.commit(onlyB.view);
  assert.equal(onlyA.disposed, true);
  assert.equal(single.active, onlyB.view);
  assert.equal(single.views.length, 1);

  onlyB.view.live = true;
  await assert.rejects(single.prepare("c", async () => lease("c")));
  assert.equal(single.active, onlyB.view);

  // Case 3: If the last idle view becomes protected between prepare() and commit(), commit() fails atomically without mutating state.
  const pendingE = await manager.prepare("e", async () => lease("e"));
  candidateD.view.live = true;
  assert.throws(() => manager.commit(pendingE.view), /No idle Hub view to suspend/);
  assert.equal(manager.active, candidateD.view, "failed commit must keep previous foreground active");
  assert.equal(candidateD.view.visible, true, "failed commit must keep previous foreground visible");
  assert.equal(pendingE.view.visible, false, "failed commit must not activate rejected candidate");
  assert.equal(manager.get("e"), undefined, "failed commit must not insert rejected candidate into pool");
  assert.equal(manager.views.length, 3);
  manager.discard(pendingE);
  assert.equal(pendingE.view.disposed, true);

  // Switching foreground to an already-pooled protected view still succeeds when all slots are protected.
  manager.commit(a);
  assert.equal(manager.active, a);
  assert.equal(a.visible, true);
  assert.equal(candidateD.view.visible, false);
  assert.equal(manager.views.length, 3);
});

test("latency recheck guards use the active Hub even while a retained Hub has a call", async () => {
  const views = new HubViewManager<ReturnType<typeof lease>>(3);
  const shell = new MultiHubShellAggregator();
  const background = await add(views, "background");
  const foreground = await add(views, "foreground");
  for (const view of [background, foreground]) shell.setHubLabel(view.key, view.key);
  shell.setLive(background.key, { call: { name: "Call" }, offers: {} });
  const foregroundBusy = () => Boolean(views.active && shell.hubBusy(views.active.key));
  assert.ok(shell.liveSnapshot().call);
  assert.equal(foregroundBusy(), false);
  views.commit(background);
  assert.equal(foregroundBusy(), true);

  const main = await readFile(new URL("../../src/main.ts", import.meta.url), "utf8");
  assert.match(main, /canRecheck: [^\n]*multiHub\.hubBusy\(hubViews\.active\.key\)/);
  assert.match(main, /reason === "latency"[\s\S]*?hubViews\.active\?\.window !== owner[\s\S]*?multiHub\.hubBusy\(hubViews\.active\.key\)/);
});

test("a throwing dispose in commit(), prepare(), or dispose() never leaks sibling retiring views or aborts commit", async () => {
  const manager = new HubViewManager<ReturnType<typeof lease>>(2);
  const a = await add(manager, "a");
  const b = await add(manager, "b");
  const c = lease("c");

  // Mark foreground `b` unusable and let its dispose throw while `a` is also retiring as same-key/victim.
  const bReplacement = lease("b");
  a.alive = false; // unusable background -> obsolete
  b.alive = false; // crashed foreground -> obsolete
  a.dispose = () => {
    a.disposed = true;
    throw new Error("a already destroyed");
  };
  b.dispose = () => {
    b.disposed = true;
    throw new Error("b already destroyed");
  };

  assert.doesNotThrow(() => manager.commit(bReplacement));
  assert.equal(manager.active, bReplacement);
  assert.equal(bReplacement.visible, true);
  assert.equal(a.disposed, true, "first obsolete view must be attempted");
  assert.equal(b.disposed, true, "second obsolete view must still be disposed after first throws");
  assert.deepEqual(manager.views, [bReplacement]);

  // prepare() must evict all unusable background views even if the first throws during dispose().
  const bg1 = await add(manager, "bg1");
  const bg2 = await add(manager, "bg2");
  // Move bReplacement back to foreground? limit=2 so bg1 and bg2 are in pool (bg2 foreground, bg1 background).
  bg1.alive = false;
  bg1.dispose = () => {
    bg1.disposed = true;
    throw new Error("bg1 dispose boom");
  };
  const preparedC = await manager.prepare("c", async () => c);
  assert.equal(bg1.disposed, true);
  assert.equal(preparedC.fresh, true);
  manager.commit(preparedC.view);

  // manager.dispose() must dispose all remaining views even when the first throws.
  bg2.dispose = () => {
    bg2.disposed = true;
    throw new Error("bg2 dispose boom");
  };
  assert.doesNotThrow(() => manager.dispose());
  assert.equal(bg2.disposed, true);
  assert.equal(c.disposed, true, "remaining view must still be disposed after earlier view throws");
  assert.equal(manager.views.length, 0);
  assert.equal(manager.active, undefined);
});

test("applyKnownHubEntries seeds recentHubs on upgrade, respects removals and replacedInSetup, and ipc.ts keeps listeners out of handlers", async () => {
  const labels = new Map<string, string>();
  const disposed: string[] = [];
  const seededRecent = applyKnownHubEntries({
    entries: [
      { url: "https://hub-a.example", label: "Hub A" },
      { url: "https://hub-b.example", label: "Hub B" },
      { url: "https://hub-c.example", name: "Hub C" },
      { url: "https://hub-d.example", label: "Hub D" },
      { removed: "https://hub-c.example", at: 100 },
    ],
    recentHubs: [],
    hubLabels: labels,
    limit: 3,
    replacedInSetup: false,
    activeKey: "https://hub-a.example/",
    resolvePrimary: () => undefined,
    isRetained: address => address === "https://hub-a.example/",
    onRemoved: address => disposed.push(address),
  });
  assert.deepEqual(seededRecent, ["https://hub-a.example", "https://hub-b.example", "https://hub-d.example"]);
  assert.equal(labels.get("https://hub-b.example"), "Hub B");
  assert.equal(labels.has("https://hub-c.example"), false);
  assert.deepEqual(disposed, ["https://hub-c.example/"]);

  // After replacing the Hub in Local Settings, syncKnownHubs must not re-seed old hubs into recentHubs.
  const afterSetupReplace = applyKnownHubEntries({
    entries: [
      { url: "https://hub-new.example", label: "New Hub" },
      { url: "https://hub-old.example", label: "Old Hub" },
    ],
    recentHubs: ["https://hub-new.example"],
    hubLabels: new Map(),
    limit: 3,
    replacedInSetup: true,
    activeKey: "https://hub-new.example/",
    resolvePrimary: () => undefined,
    isRetained: address => address === "https://hub-new.example/",
    onRemoved: () => {},
  });
  assert.deepEqual(afterSetupReplace, ["https://hub-new.example"]);

  const main = await readFile(join(import.meta.dirname, "..", "..", "src", "main.ts"), "utf8");
  const syncFn = main.slice(main.indexOf("function syncKnownHubs"), main.indexOf("function deliverManagerSelection"));
  assert.match(syncFn, /applyKnownHubEntries\(/);
  assert.match(syncFn, /if \(!replacedInSetup && !process\.env\.PERSONA_HUB_URL && hubViews\.active && hubViews\.views\.length < hubViews\.limit && recentHubs\.some/);
  assert.match(syncFn, /void prewarmRecentHubs\(\);/);
  assert.match(main, /if \(replacing\) replacedInSetup = true;/);
  assert.match(main, /replacedInSetup = false;\s+rememberHub\(pending\.view\.key\);/);

  const ipc = await readFile(join(import.meta.dirname, "..", "..", "src", "ipc.ts"), "utf8");
  const handlersLine = ipc.match(/const handlers = \[[^\]]+\];/)?.[0] ?? "";
  for (const listenerChannel of ["desktop:hub-roster", "desktop:select-manager-ready", "desktop:known-hubs"]) {
    assert.ok(!handlersLine.includes(listenerChannel), `${listenerChannel} is registered with listen() and must not be in handlers`);
  }
});

test("HubViewManager.commit tolerates throwing setForeground(false) on a retiring foreground view and SessionHandlerOwners.release isolates handler errors", async () => {
  const manager = new HubViewManager<ReturnType<typeof lease>>(2);
  const brokenFg = await add(manager, "a");
  const replacement = lease("b");
  brokenFg.alive = false;
  brokenFg.setForeground = () => { throw new TypeError("Object has been destroyed"); };

  assert.doesNotThrow(() => manager.commit(replacement));
  assert.equal(manager.active, replacement);
  assert.equal(replacement.visible, true);
  assert.equal(brokenFg.disposed, true, "broken foreground view must still be disposed");
  assert.deepEqual(manager.views, [replacement]);

  const cleared: string[] = [];
  const fakeSession = {
    webRequest: {
      onErrorOccurred: () => {
        cleared.push("error");
        throw new Error("session tearing down");
      },
    },
    setPermissionRequestHandler: () => { cleared.push("perm-req"); },
    setPermissionCheckHandler: () => {
      cleared.push("perm-check");
      throw new Error("session tearing down");
    },
    setDisplayMediaRequestHandler: () => { cleared.push("display-media"); },
  };
  const owners = new SessionHandlerOwners();
  const token = owners.claim(fakeSession);
  assert.equal(owners.release(fakeSession, token), true);
  assert.deepEqual(cleared, ["error", "perm-req", "perm-check", "display-media"]);
});

test("overlapping ActiveRouteController.withReroute calls on the same owner stay fenced until all finish (unit + 200-seed interleaving)", async () => {
  const primary = parseHubAddress("https://primary.example/");
  const alt = parseHubAddress("https://alt.example/");
  const route = buildSavedHubRoute({ primary, alt: [alt] })!;
  const makeCtrl = (href: string) => ({
    active: { url: { href } },
    starts: 0,
    stops: 0,
    start() { this.starts++; },
    stop() { this.stops++; },
  });

  // 1. Deterministic overlapping reroutes on the same controller.
  const coordinator = new ActiveRouteController<typeof route, { id: string }, ReturnType<typeof makeCtrl>>();
  const win1 = { id: "win-1" };
  const ctrl = makeCtrl(primary.url.href);
  coordinator.sync({ enabled: true, route, window: win1, activeHref: primary.url.href, create: () => ctrl });

  let finishFirst!: () => void;
  let finishSecond!: () => void;
  const gate1 = new Promise<void>(resolve => { finishFirst = resolve; });
  const gate2 = new Promise<void>(resolve => { finishSecond = resolve; });

  const first = coordinator.withReroute(() => gate1, () => false);
  const second = coordinator.withReroute(() => gate2, () => true);
  assert.equal(coordinator.isRerouting, true);

  // First reroute settles with keepAlive() === false while second is still active.
  finishFirst();
  await first;
  assert.equal(coordinator.isRerouting, true, "second overlapping reroute must keep isRerouting true");
  assert.equal(coordinator.current, ctrl, "first reroute must not stop controller while second reroute is active");
  assert.equal(ctrl.stops, 0);

  // Closing the old window while the second reroute is still running must not stop the controller.
  coordinator.windowClosed(win1);
  assert.equal(coordinator.current, ctrl);
  assert.equal(ctrl.stops, 0);

  finishSecond();
  await second;
  assert.equal(coordinator.isRerouting, false);
  assert.equal(coordinator.current, ctrl);
  assert.equal(ctrl.stops, 0);
  coordinator.stop();

  // 2. Bounded 200-seed state-machine interleaving permitting overlapping withReroute on the same owner.
  for (let seed = 1; seed <= 200; seed++) {
    const next = seeded(seed + 10_000);
    const routes = [{}, {}], windows = [{}, {}, {}];
    const seededCoord = new ActiveRouteController<object, object, ReturnType<typeof makeCtrl>>();
    const created: ReturnType<typeof makeCtrl>[] = [];
    const pending: Array<{ owner: ReturnType<typeof makeCtrl>; keep: boolean; finish: () => void; done: Promise<void> }> = [];
    let current: ReturnType<typeof makeCtrl> | undefined;
    let currentRoute: object | undefined, currentWindow: object | undefined;
    const clear = () => { current = currentRoute = currentWindow = undefined; };
    for (let step = 0; step < 40; step++) {
      const r = routes[next(routes.length)]!, w = windows[next(windows.length)]!;
      const href = String(next(2));
      const rerouting = Boolean(current && pending.some(p => p.owner === current));
      const msg = `overlap seed ${seed}, step ${step}`;
      switch (next(6)) {
        case 0:
        case 1: {
          const reuse = current && currentRoute === r && (rerouting || (currentWindow === w && current.active.url.href === href));
          const result = seededCoord.sync({
            enabled: true,
            route: r,
            window: w,
            activeHref: href,
            create: () => {
              assert.ok(!reuse, msg);
              const fresh = makeCtrl(href);
              created.push(fresh);
              return fresh;
            },
          });
          assert.equal(result, reuse ? current : created.at(-1), msg);
          current = result;
          currentRoute = r;
          currentWindow = w;
          break;
        }
        case 2:
          seededCoord.windowClosed(w);
          if (currentWindow === w) {
            if (rerouting) currentWindow = undefined;
            else clear();
          }
          break;
        case 3:
          seededCoord.stop();
          clear();
          break;
        case 4:
          if (current) {
            const keep = next(2) === 0;
            let finish!: () => void;
            const gate = new Promise<void>(resolve => { finish = resolve; });
            pending.push({ owner: current, keep, finish, done: seededCoord.withReroute(() => gate, () => keep) });
          }
          break;
        case 5: {
          const [p] = pending.splice(next(Math.max(1, pending.length)), 1);
          if (p) {
            p.finish();
            await p.done;
            const stillRerouting = Boolean(current && pending.some(item => item.owner === current));
            if (p.owner === current && !stillRerouting && !p.keep) clear();
          }
          break;
        }
      }
      assert.equal(seededCoord.current, current, msg);
      assert.equal(seededCoord.currentRoute, currentRoute, msg);
      assert.equal(seededCoord.currentWindow, currentWindow, msg);
      assert.equal(seededCoord.isRerouting, Boolean(current && pending.some(p => p.owner === current)), msg);
      for (const c of created) {
        assert.equal(c.starts, 1, msg);
        assert.equal(c.stops, c === current ? 0 : 1, msg);
      }
    }
    seededCoord.stop();
    for (const p of pending) { p.finish(); await p.done; }
  }
});
