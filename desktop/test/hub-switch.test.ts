import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { runInNewContext } from "node:vm";
import ts from "typescript";
import { HubSwitcher, extractHubsHandoff, parseHubSwitch, savedHubRoutes, type HubConnection } from "../src/hub-switch.js";
import { buildSavedHubRoute } from "../src/hub-route.js";
import { JSONStore } from "../src/store.js";
import { parseHubAddress } from "../src/urls.js";
import { loadStrings } from "../src/strings.js";

const first = parseHubAddress("https://first.example/persona/");
const second = parseHubAddress("https://second.example/");
const route = buildSavedHubRoute({ primary: first, alt: [parseHubAddress("https://alternate.example/")] })!;

function harness() {
  let current: HubConnection = { hub: first, route };
  let confirmed = true;
  let available = true;
  let failSave = false;
  let failResolve = false;
  let resolveTarget = second;
  const failures = new Set<string>();
  const events: string[] = [];
  const opens: Array<{ connection: HubConnection; initialURL: string | undefined }> = [];
  const saved: HubConnection[] = [];
  let routes = savedHubRoutes(undefined, route);
  let confirmCount = 0;
  const switcher = new HubSwitcher({
    current: () => current,
    available: () => available,
    confirm: () => { confirmCount++; return confirmed; },
    resolve: async target => {
      events.push("resolve");
      if (failResolve) throw new Error("probe failed");
      return { hub: target.url.href === second.url.href ? resolveTarget : target, route: routes[target.url.href] };
    },
    open: async (connection, initialURL) => {
      current = connection;
      events.push(connection.hub.url.href);
      opens.push({ connection, initialURL });
      if (failures.has(connection.hub.url.href)) throw new Error("load failed");
    },
    persist: async (connection, previous) => {
      events.push("persist");
      if (failSave) throw new Error("disk full");
      saved.push(connection);
      routes = savedHubRoutes(routes, previous.route);
      if (connection.route) routes[connection.route.primary] = connection.route;
    },
    recovery: async () => { events.push("recovery"); },
    active: active => { events.push(active ? "start" : "end"); },
    error: kind => kind,
    report: error => { events.push(`report:${error}`); },
  });
  return {
    switcher, events, opens, saved, failures,
    current: () => current, routes: () => routes, confirms: () => confirmCount,
    cancel: () => { confirmed = false; }, unavailable: () => { available = false; },
    failSave: () => { failSave = true; }, failResolve: () => { failResolve = true; },
    member: () => { resolveTarget = parseHubAddress("https://member.example/"); },
  };
}

test("switch targets reject unsafe schemes, credentials, whitespace and oversized input", () => {
  for (const raw of ["", "hub.example", "file:///tmp/page", "javascript:alert(1)", "data:text/html,test", "ftp://hub.example", "https://user:pass@hub.example/", "https://user@hub.example/", "https://hub.example/\n", `https://hub.example/#${"x".repeat(65_536)}`]) {
    assert.throws(() => parseHubSwitch(raw), raw.slice(0, 60));
  }
  assert.equal(parseHubSwitch("http://hub.example/persona").hub.url.href, "http://hub.example/persona/");
});

test("only an unambiguous nonempty JSON hubs list survives query and fragment sanitization", () => {
  const list = JSON.stringify([{ url: "https://first.example/persona", label: "First" }]);
  const raw = `https://second.example/path?token=private&other=value#token=private&hubs=${encodeURIComponent(list)}&other=discard`;
  const parsed = parseHubSwitch(raw);
  assert.equal(parsed.hub.url.href, "https://second.example/path/");
  const initial = new URL(parsed.initialURL!);
  assert.equal(initial.search, "");
  assert.deepEqual([...new URLSearchParams(initial.hash.slice(1))], [["hubs", list]]);
  assert.ok(!parsed.initialURL!.includes("token"));
  for (const hash of ["", "#token=private", "#hubs=", "#hubs=+", "#hubs=not-json", "#hubs=%7B%7D", "#hubs=[]&hubs=[]"]) {
    assert.equal(parseHubSwitch(`https://second.example/?secret=value${hash}`).initialURL, undefined);
  }
});

test("carried hub lists keep names and removal markers but strip nested tokens and unknown fields", () => {
  const list = [
    { url: "https://first.example/persona/?token=private#token=private", name: "First", label: "Home", added: 10, token: "private" },
    { removed: "https://removed.example/?token=private", at: 20, other: "discard" },
    { url: "https://user:pass@bad.example/" }, { url: "file:///tmp/page" }, null,
  ];
  const result = parseHubSwitch(`${second.url.href}#${new URLSearchParams({ hubs: JSON.stringify(list) })}`);
  const carried = new URLSearchParams(new URL(result.initialURL!).hash.slice(1)).get("hubs")!;
  assert.deepEqual(JSON.parse(carried), [
    { url: "https://first.example/persona", name: "First", label: "Home", added: 10 },
    { removed: "https://removed.example", at: 20 },
  ]);
  assert.ok(!carried.includes("private"));
});

test("no-op equality includes the complete canonical base path and bypasses confirmation", async () => {
  const h = harness();
  h.cancel();
  assert.deepEqual(await h.switcher.switchHub(`${first.url.href}?token=discard#hubs=[]`), { ok: true });
  assert.equal(h.confirms(), 0);
  assert.deepEqual(h.events, []);
  assert.equal(parseHubSwitch("https://first.example/", first).same, false);
  assert.equal(parseHubSwitch("https://first.example/persona", first).same, true);
});

test("cancellation, invalid input and unavailable connections never replace or save a window", async () => {
  const h = harness();
  h.cancel();
  assert.deepEqual(await h.switcher.switchHub(second.url.href), { ok: false, cancelled: true });
  assert.deepEqual(await h.switcher.switchHub("file:///page"), { ok: false, error: "invalid" });
  h.unavailable();
  assert.deepEqual(await h.switcher.switchHub(second.url.href), { ok: false, error: "unavailable" });
  assert.deepEqual(h.events, []);
  assert.equal(h.current().hub, first);
});

test("success commits after loading and rebases only the list onto a saved member route", async () => {
  const h = harness();
  h.member();
  assert.deepEqual(await h.switcher.switchHub(`${second.url.href}?token=discard#hubs=[]&token=discard`), { ok: true });
  assert.equal(h.opens[0]!.initialURL, "https://member.example/#hubs=%5B%5D");
  assert.deepEqual(h.events, ["start", "resolve", "https://member.example/", "persist", "end"]);
  assert.equal(h.saved.length, 1);
});

test("load and save failures restore the prior hub and route without persisting the failed target", async () => {
  for (const failure of ["load", "save"]) {
    const h = harness();
    if (failure === "load") h.failures.add(second.url.href);
    else h.failSave();
    assert.deepEqual(await h.switcher.switchHub(second.url.href), { ok: false, error: "restored" });
    assert.equal(h.current().hub, first);
    assert.equal(h.current().route, route);
    assert.equal(h.opens[1]!.initialURL, undefined);
    assert.equal(h.saved.length, 0);
    assert.deepEqual(h.routes(), { [route.primary]: route });
    assert.ok(!h.events.includes("recovery"));
  }
});

test("failure of both hubs opens recovery with the previous owner and never overwrites saved routes", async () => {
  const h = harness();
  h.failures.add(second.url.href);
  h.failures.add(first.url.href);
  assert.deepEqual(await h.switcher.switchHub(second.url.href), { ok: false, error: "recovery" });
  assert.equal(h.current().hub, first);
  assert.equal(h.current().route, route);
  assert.deepEqual(h.events.slice(-3), ["recovery", "report:recovery", "end"]);
  assert.equal(h.saved.length, 0);
});

test("a probe failure leaves the existing window alone", async () => {
  const h = harness();
  h.failResolve();
  assert.deepEqual(await h.switcher.switchHub(second.url.href), { ok: false, error: "restored" });
  assert.equal(h.opens.length, 0);
  assert.equal(h.current().hub, first);
});

test("queued switches wait for rollback and preserve route candidates on the round trip", async () => {
  const h = harness();
  h.failures.add(second.url.href);
  const failed = h.switcher.switchHub(second.url.href);
  const same = h.switcher.switchHub(first.url.href);
  assert.deepEqual(await failed, { ok: false, error: "restored" });
  assert.deepEqual(await same, { ok: true });
  assert.equal(h.opens.length, 2);
  h.failures.clear();
  const away = h.switcher.switchHub(second.url.href);
  const back = h.switcher.switchHub(first.url.href);
  assert.deepEqual(await away, { ok: true });
  assert.deepEqual(await back, { ok: true });
  assert.equal(h.current().route, route);
  assert.equal(h.routes()[first.url.href], route);
  assert.deepEqual(h.events.slice(-10), ["start", "resolve", second.url.href, "persist", "end", "start", "resolve", first.url.href, "persist", "end"]);
});

test("per-hub routes round-trip through JSONStore with the legacy active route and reject mismatched entries", async t => {
  const dir = await mkdtemp(join(tmpdir(), "persona-hub-switch-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const store = new JSONStore(join(dir, "desktop-state.json"));
  const otherRoute = buildSavedHubRoute({ primary: second, alt: [parseHubAddress("https://other-alternate.example/")] })!;
  await store.update({ hub: first.url.href, hubRoute: route });
  const legacy = await store.read<{ hubRoute: typeof route }>();
  let routes = savedHubRoutes({ broken: {}, [second.url.href]: route }, legacy!.hubRoute);
  assert.deepEqual(routes, { [first.url.href]: route });
  routes = savedHubRoutes(routes, otherRoute);
  await store.update({ hub: second.url.href, hubRoute: otherRoute, hubRoutes: routes });
  await store.update({ hub: first.url.href, hubRoute: route, hubRoutes: routes });
  const restored = await store.read<{ hub: string; hubRoute: typeof route; hubRoutes: typeof routes }>();
  assert.equal(restored!.hub, first.url.href);
  assert.deepEqual(restored!.hubRoute, route);
  assert.deepEqual(savedHubRoutes(restored!.hubRoutes), { [first.url.href]: route, [second.url.href]: otherRoute });
});

test("switch confirmation and recovery strings ship in all three desktop locales", async () => {
  const locales = join(import.meta.dirname, "..", "..", "src", "locales");
  for (const locale of ["en", "zh-Hans", "ja"] as const) {
    const raw = JSON.parse(await readFile(join(locales, `${locale}.json`), "utf8"));
    const strings = await loadStrings(locales, locale);
    for (const suffix of ["live_call", "live_recording", "live_detail", "live_switch", "invalid", "unavailable", "restored", "recovery", "failed"]) {
      assert.ok(raw[`switch_hub_${suffix}`]?.trim(), `${locale}: ${suffix}`);
      assert.equal(strings[`switch_hub_${suffix}`], raw[`switch_hub_${suffix}`]);
    }
  }
});

test("extractHubsHandoff parses only validated non-empty #hubs= payloads", () => {
  const list = [
    { url: "https://first.example/persona/?token=secret", name: "First", label: "Home", added: 100, token: "drop" },
    { removed: "https://gone.example/", at: 200, extra: "drop" },
    { url: "https://user:pass@evil.example/" },
    { removed: "https://bad-time.example/", at: -1 },
  ];
  const parsed = parseHubSwitch(`${second.url.href}#${new URLSearchParams({ hubs: JSON.stringify(list) })}`);
  assert.deepEqual(extractHubsHandoff(parsed.initialURL), [
    { url: "https://first.example/persona", name: "First", label: "Home", added: 100 },
    { removed: "https://gone.example", at: 200 },
  ]);

  for (const emptyOrInvalid of [
    undefined,
    "",
    "https://second.example/",
    "https://second.example/#hubs=%5B%5D",
    "https://second.example/#hubs=not-json",
    "https://second.example/#hubs=%5B%7B%22url%22%3A%22file%3A%2F%2F%2Fetc%2Fpasswd%22%7D%5D",
    "https://second.example/#hubs=%5B%5D&hubs=%5B%5D",
  ]) {
    assert.equal(extractHubsHandoff(emptyOrInvalid), undefined, String(emptyOrInvalid));
  }
});

test("preload.cts applies desktop:hubs-handoff in mainFrame without reload, respecting merge/removal semantics and ignoring subframes", async () => {
  const source = await readFile(new URL("../../src/preload.cts", import.meta.url), "utf8");
  const { outputText } = ts.transpileModule(source, {
    fileName: "preload.cts",
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2023 },
  });

  function runPreload(isMainFrame: boolean, initialStorage: Record<string, string> = {}) {
    const storage = new Map<string, string>(Object.entries(initialStorage));
    const events: Array<{ type: string; key: string | null }> = [];
    const ipc = Object.assign(new EventEmitter(), {
      send() {},
      sendSync: () => undefined,
      invoke: async () => undefined,
    });
    let bridge: Record<string, unknown> | undefined;
    class FakeStorageEvent {
      readonly key: string | null;
      constructor(readonly type: string, init?: { key?: string | null }) {
        this.key = init?.key ?? null;
      }
    }
    runInNewContext(outputText, {
      exports: {},
      URL,
      process: { platform: "darwin", isMainFrame },
      localStorage: {
        getItem: (k: string) => storage.get(k) ?? null,
        setItem: (k: string, v: string) => { storage.set(k, v); },
        removeItem: (k: string) => { storage.delete(k); },
      },
      StorageEvent: FakeStorageEvent,
      window: {
        dispatchEvent(ev: FakeStorageEvent) {
          events.push({ type: ev.type, key: ev.key });
          return true;
        },
      },
      require(name: string) {
        assert.equal(name, "electron");
        return {
          contextBridge: {
            exposeInMainWorld(key: string, value: Record<string, unknown>) {
              assert.equal(key, "personaDesktop");
              bridge = value;
            },
          },
          ipcRenderer: ipc,
        };
      },
    });
    assert.ok(bridge);
    return { bridge, ipc, storage, events };
  }

  // Main frame merges new hubs, preserves local order/label, applies newer removal markers, and drops overtaken markers.
  const main = runPreload(true, {
    "persona.hubs": JSON.stringify([
      { url: "https://a.example", name: "Hub A", label: "My Local A", added: 100 },
      { url: "https://remove-me.example", name: "Old", added: 150 },
      { url: "https://keep-me.example", name: "Keep", added: 500 },
    ]),
    "persona.hubs.removed": JSON.stringify([
      { url: "https://readded.example", at: 200 },
    ]),
  });

  // Never exposes any extra public property on window.personaDesktop.
  assert.equal("onHubsHandoff" in main.bridge, false);
  assert.equal("hubsHandoff" in main.bridge, false);

  main.ipc.emit("desktop:hubs-handoff", {}, [
    { url: "https://a.example", name: "Other A", label: "Other Label", added: 300 },
    { url: "https://new.example", name: "New Hub", added: 400 },
    { url: "https://readded.example", name: "Re-added Hub", added: 350 },
    { removed: "https://remove-me.example", at: 200 },
    { removed: "https://keep-me.example", at: 400 },
  ]);

  assert.deepEqual(JSON.parse(main.storage.get("persona.hubs") ?? "[]"), [
    { url: "https://a.example", name: "Hub A", label: "My Local A", added: 300 },
    { url: "https://keep-me.example", name: "Keep", added: 500 },
    { url: "https://new.example", name: "New Hub", added: 400 },
    { url: "https://readded.example", name: "Re-added Hub", added: 350 },
  ]);
  // Overtaken removal markers (readded.example at 200 < added 350; keep-me.example at 400 < added 500) are dropped.
  assert.deepEqual(JSON.parse(main.storage.get("persona.hubs.removed") ?? "[]"), [
    { url: "https://remove-me.example", at: 200 },
  ]);
  assert.deepEqual(main.events, [{ type: "storage", key: "persona.hubs" }]);

  // Empty or invalid-only payload (including percent-escaped hosts, non-plain paths, and PAGE_SEGMENTS) is a no-op.
  const beforeHubs = main.storage.get("persona.hubs");
  main.ipc.emit("desktop:hubs-handoff", {}, []);
  main.ipc.emit("desktop:hubs-handoff", {}, [
    { url: "javascript:alert(1)" },
    { url: "https://bad%20host.example" },
    { url: "https://hub.example/foo%20bar" },
    { url: "https://hub.example/foo//bar" },
    { url: "https://hub.example/settings" },
    { url: "https://hub.example/s/mac/sess-1" },
    { url: "https://hub.example/persona/api" },
    { url: "https://hub.example/assets" },
    { removed: "https://hub.example/admin", at: 999 },
  ]);
  assert.equal(main.storage.get("persona.hubs"), beforeHubs);
  assert.equal(main.events.length, 1);

  // Valid subpath and bracketed IPv6 hub addresses are still accepted and normalized.
  main.ipc.emit("desktop:hubs-handoff", {}, [
    { url: "https://sub.example/persona/", name: "Subpath Hub", added: 600 },
    { url: "http://[::1]:8080/hub/", name: "IPv6 Hub", added: 700 },
  ]);
  const updatedHubs = JSON.parse(main.storage.get("persona.hubs") ?? "[]") as Array<{ url: string; name?: string }>;
  assert.ok(updatedHubs.some(h => h.url === "https://sub.example/persona" && h.name === "Subpath Hub"));
  assert.ok(updatedHubs.some(h => h.url === "http://[::1]:8080/hub" && h.name === "IPv6 Hub"));
  assert.equal(main.events.length, 2);

  // Subframe must NOT listen to desktop:hubs-handoff or mutate localStorage.
  const sub = runPreload(false, {
    "persona.hubs": JSON.stringify([{ url: "https://a.example", name: "Hub A", added: 100 }]),
  });
  assert.equal(sub.ipc.listenerCount("desktop:hubs-handoff"), 0);
  sub.ipc.emit("desktop:hubs-handoff", {}, [{ url: "https://sub.example", name: "Sub", added: 200 }]);
  assert.deepEqual(JSON.parse(sub.storage.get("persona.hubs") ?? "[]"), [
    { url: "https://a.example", name: "Hub A", added: 100 },
  ]);
  assert.equal(sub.events.length, 0);
});

test("a candidate crash during persistence restores the previous saved Hub before discarding the candidate", async () => {
  const previous = { hub: first, route };
  const candidate = { hub: second, route: undefined };
  let saved: HubConnection = previous;
  let usable = true;
  let committed = false;
  let rolledBack = false;
  const switcher = new HubSwitcher({
    current: () => previous,
    available: () => true,
    confirm: () => true,
    active: () => {},
    resolve: async () => candidate,
    open: async () => {},
    persist: async target => {
      saved = target;
      await Promise.resolve();
      if (target === candidate) usable = false;
    },
    commit: () => {
      if (!usable) throw new Error("Hub view crashed before commit");
      committed = true;
    },
    rollback: () => {
      assert.equal(saved, previous);
      rolledBack = true;
    },
    recovery: async () => { assert.fail("the foreground remains usable"); },
    error: kind => kind,
    report: () => {},
  });
  assert.deepEqual(await switcher.switchHub(second.url.href), { ok: false, error: "restored" });
  assert.equal(committed, false);
  assert.equal(rolledBack, true);
  assert.equal(saved, previous);
});
