import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

function event() {
  return { addListener(listener) { this.fire = listener; } };
}

async function worker(t, data = {}) {
  const menus = new Map();
  const sent = [];
  const chrome = {
    storage: {
      local: {
        async get() { return data; },
        async set(patch) { Object.assign(data, patch); },
      },
      onChanged: event(),
    },
    runtime: { onInstalled: event(), onStartup: event(), onMessage: event() },
    contextMenus: {
      removeAll(callback) { menus.clear(); callback?.(); },
      create(menu) { menus.set(menu.id, menu.contexts); },
      onClicked: event(),
    },
    commands: { onCommand: event() },
    tabs: {
      async query() { return [{ id: 1 }]; },
      sendMessage(id, message) { sent.push(message); },
    },
  };
  globalThis.chrome = chrome;
  t.after(() => { delete globalThis.chrome; });
  await import(`../background.js?${t.name}`);
  const message = (type) => new Promise(resolve => chrome.runtime.onMessage.fire({ type }, {}, resolve));
  return { ...chrome, menus, sent, message };
}

test("install and upgrade clear legacy menus, only local opt-in installs both entries", async (t) => {
  const data = {};
  const w = await worker(t, data);
  w.menus.set("persona-comment-selection", ["selection"]);
  await w.runtime.onInstalled.fire();
  assert.equal(w.menus.size, 0);
  data["persona.contextMenusEnabled"] = true;
  const changes = { "persona.contextMenusEnabled": { newValue: true } };
  await w.storage.onChanged.fire(changes, "sync");
  assert.equal(w.menus.size, 0);
  await w.storage.onChanged.fire(changes, "local");
  assert.deepEqual(w.menus.get("persona-comment-selection"), ["selection"]);
  assert.ok(w.menus.get("persona-disable-site").includes("page"));
  w.menus.clear();
  await w.runtime.onStartup.fire();
  assert.equal(w.menus.size, 2);
  const click = { menuItemId: "persona-comment-selection", selectionText: "quote" };
  await w.contextMenus.onClicked.fire(click, { id: 1 });
  assert.equal(w.sent[0].type, "persona.openPopover");

  delete data["persona.contextMenusEnabled"];
  await w.storage.onChanged.fire({ "persona.contextMenusEnabled": { oldValue: true } }, "local");
  assert.equal(w.menus.size, 0);
  await w.contextMenus.onClicked.fire(click, { id: 1 });
  await w.contextMenus.onClicked.fire({ menuItemId: "persona-disable-site", pageUrl: "https://example.com" });
  assert.equal(w.sent.length, 1);
  assert.deepEqual(data, {});
});

test("commands reserve no chords and ignore stale bindings until explicitly enabled", async (t) => {
  const manifest = JSON.parse(readFileSync(new URL("../manifest.json", import.meta.url)));
  for (const name of ["toggle-persona", "annotate-page"]) {
    assert.equal(manifest.commands[name].suggested_key, undefined);
  }
  const data = { "persona.annotateEnabled": true };
  const w = await worker(t, data);
  await w.commands.onCommand.fire("toggle-persona");
  await w.commands.onCommand.fire("annotate-page");
  await w.message("persona.toggleEnabled");
  assert.equal(data["persona.showSelectionButton"], undefined);
  assert.deepEqual(w.sent, []);

  data["persona.inPageHotkeys"] = true;
  data["persona.annotateEnabled"] = false;
  await w.commands.onCommand.fire("annotate-page");
  assert.deepEqual(w.sent, []);
  data["persona.annotateEnabled"] = true;
  await w.commands.onCommand.fire("annotate-page");
  assert.equal(w.sent[0].type, "persona.startAnnotation");
  await w.commands.onCommand.fire("toggle-persona");
  assert.equal(data["persona.showSelectionButton"], true);
});

test("a failed settings read cannot turn on page tools", async (t) => {
  const w = await worker(t);
  w.storage.local.get = async () => { throw new Error("unavailable"); };
  w.menus.set("persona-comment-selection", ["selection"]);
  await w.runtime.onInstalled.fire();
  assert.equal(w.menus.size, 0);
  const settings = await w.message("persona.getSettings");
  for (const key of ["showSelectionButton", "annotateEnabled", "inPageHotkeys", "contextMenusEnabled"]) {
    assert.ok(!settings?.[key]);
  }
});

test("turning menus off while removal is pending supersedes the earlier opt-in", async (t) => {
  const data = { "persona.contextMenusEnabled": true };
  const w = await worker(t, data);
  const callbacks = [];
  w.contextMenus.removeAll = callback => { w.menus.clear(); callbacks.push(callback); };
  await w.runtime.onStartup.fire();
  data["persona.contextMenusEnabled"] = false;
  await w.storage.onChanged.fire({ "persona.contextMenusEnabled": { newValue: false } }, "local");
  for (const callback of callbacks) callback();
  assert.equal(w.menus.size, 0);
});

test("only catalog menus and commands dispatch, even when every tool is enabled", async t => {
  const data = { "persona.inPageHotkeys": true, "persona.contextMenusEnabled": true, "persona.annotateEnabled": true };
  const w = await worker(t, data);
  const { contextMenu, shortcuts } = globalThis.PersonaActions;
  await w.runtime.onInstalled.fire();
  const expected = Object.values(contextMenu).map(({ id, contexts }) => [id, contexts]);
  const check = menus => assert.deepEqual([...menus], expected, "registered menus");
  check(w.menus);
  assert.throws(() => check([...w.menus, ["extra", ["page"]]]), /registered menus/);
  await w.contextMenus.onClicked.fire({ menuItemId: "extra", selectionText: "quote" }, { id: 1 });
  await w.commands.onCommand.fire("extra");
  assert.deepEqual(w.sent, []);
  assert.equal(data["persona.showSelectionButton"], undefined);

  await w.contextMenus.onClicked.fire({ menuItemId: contextMenu.disableSite.id, pageUrl: "https://article.example.com/" });
  assert.equal(data["persona.urlRulesList"], "article.example.com");
  await w.contextMenus.onClicked.fire({ menuItemId: contextMenu.comment.id, selectionText: "quote" }, { id: 2 });
  await w.commands.onCommand.fire(shortcuts.annotate.command);
  assert.deepEqual(w.sent.map(m => m.type), [contextMenu.comment.message, shortcuts.annotate.message]);
  await w.commands.onCommand.fire(shortcuts.toggle.command);
  await w.message(shortcuts.toggle.message);
  assert.equal(data["persona.showSelectionButton"], true, "one gesture toggles only once");
});

test("concurrent disableOnSite calls serialize read-modify-write and preserve all rules", async (t) => {
  const data = { "persona.contextMenusEnabled": true };
  const w = await worker(t, data);
  const pendingGets = [];
  w.storage.local.get = () => new Promise((resolve) => {
    const snapshot = { ...data };
    pendingGets.push(() => resolve(snapshot));
  });

  const first = new Promise((resolve) =>
    w.runtime.onMessage.fire({ type: "persona.disableOnSite", url: "https://alpha.example/page" }, {}, resolve));
  const second = new Promise((resolve) =>
    w.runtime.onMessage.fire({ type: "persona.disableOnSite", url: "https://beta.example/page" }, {}, resolve));

  // Let microtasks run; when serialized, only the first get() is in flight before first set() finishes.
  await new Promise((r) => setImmediate(r));
  assert.equal(pendingGets.length, 1, "second disableOnSite must wait for first read-modify-write to finish");
  while (pendingGets.length) {
    pendingGets.shift()();
    await new Promise((r) => setImmediate(r));
  }

  const [r1, r2] = await Promise.all([first, second]);
  assert.equal(r1.ok, true);
  assert.equal(r2.ok, true);
  const rules = data["persona.urlRulesList"].split("\n").filter(Boolean);
  assert.deepEqual(rules, ["alpha.example", "beta.example"]);
});

test("captureDocument invalidates screenshot if tab is detached or replaced mid-capture", async (t) => {
  const makeBus = () => {
    const list = new Set();
    return {
      addListener(fn) { list.add(fn); },
      removeListener(fn) { list.delete(fn); },
      fire(...args) { for (const fn of [...list]) fn(...args); },
      size() { return list.size; },
    };
  };
  for (const eventName of ["onDetached", "onReplaced"]) {
    await t.test(eventName, async (st) => {
      const data = {};
      const w = await worker(st, data);
      const buses = {
        onActivated: makeBus(),
        onUpdated: makeBus(),
        onRemoved: makeBus(),
        onDetached: makeBus(),
        onReplaced: makeBus(),
      };
      let captureResolve;
      Object.assign(w.tabs, buses, {
        async query() { return [{ id: 7, url: "https://doc.example/a" }]; },
        async sendMessage() { return { ok: true }; },
        captureVisibleTab() {
          return new Promise((resolve) => { captureResolve = resolve; });
        },
      });
      const sender = { tab: { id: 7, windowId: 2 }, frameId: 0, documentId: "doc-1", url: "https://doc.example/a" };
      const resultPromise = new Promise((resolve) =>
        w.runtime.onMessage.fire({ type: "persona.captureScreenshot" }, sender, resolve));

      // Wait until captureVisibleTab is in flight.
      for (let i = 0; i < 10 && !captureResolve; i++) await new Promise((r) => setImmediate(r));
      assert.ok(captureResolve, "captureVisibleTab should be active");
      if (eventName === "onDetached") buses.onDetached.fire(7, { oldWindowId: 2 });
      else buses.onReplaced.fire(99, 7);
      captureResolve("data:image/png;base64,AAA");
      const res = await resultPromise;
      assert.equal(res.ok, false, `${eventName} during captureVisibleTab must invalidate screenshot`);
      assert.equal(buses.onDetached.size(), 0, "onDetached listener must be removed");
      assert.equal(buses.onReplaced.size(), 0, "onReplaced listener must be removed");
    });
  }
});

test("seeded concurrent disableOnSite interleavings preserve every succeeded rule and recover from write errors", async (t) => {
  function nextRand(state) {
    state.v ^= state.v << 13;
    state.v ^= state.v >>> 17;
    state.v ^= state.v << 5;
    return (state.v >>> 0);
  }
  const data = {};
  const w = await worker(t, data);

  for (let seed = 1; seed <= 60; seed++) {
    const rng = { v: seed };
    delete data["persona.urlRulesList"];
    delete data["persona.urlRulesMode"];
    let failOnSet = nextRand(rng) % 4 === 0 ? (nextRand(rng) % 4) + 1 : -1;
    let setCalls = 0;

    w.storage.local.get = async () => {
      const snap = { ...data };
      const ticks = nextRand(rng) % 3;
      for (let i = 0; i < ticks; i++) await Promise.resolve();
      return snap;
    };
    w.storage.local.set = async (patch) => {
      setCalls++;
      const ticks = nextRand(rng) % 3;
      for (let i = 0; i < ticks; i++) await Promise.resolve();
      if (setCalls === failOnSet) throw new Error("transient storage failure");
      Object.assign(data, patch);
    };

    const hosts = Array.from({ length: 4 }, (_, i) => `site-${seed}-${i}.example`);
    const results = await Promise.all(hosts.map((host) => new Promise((resolve) =>
      w.runtime.onMessage.fire({ type: "persona.disableOnSite", url: `https://${host}/path` }, {}, resolve))));

    const expected = hosts.filter((_, i) => results[i].ok);
    const actual = (data["persona.urlRulesList"] || "").split("\n").filter(Boolean);
    assert.deepEqual(actual, expected, `seed ${seed}: every succeeded disableOnSite rule must persist`);
  }
});

test("popup preference write RPCs reject non-popup senders and invalid payloads fail-closed", async (t) => {
  const data = {};
  const w = await worker(t, data);
  w.runtime.id = "ext-persona-test";
  w.runtime.getURL = (path) => `chrome-extension://ext-persona-test/${path}`;
  const sendAs = (message, sender) => new Promise((resolve) =>
    w.runtime.onMessage.fire(message, sender, resolve));

  const badSenders = [
    {},
    { id: "ext-persona-test", tab: { id: 1 }, url: "https://example.com/page" },
    { id: "ext-persona-test", tab: { id: 1 }, url: "chrome-extension://ext-persona-test/popup.html" },
    { id: "other-ext", url: "chrome-extension://ext-persona-test/popup.html" },
    { id: "ext-persona-test", url: "chrome-extension://ext-persona-test/options.html" },
    { id: "ext-persona-test", frameId: 2, url: "chrome-extension://ext-persona-test/popup.html" },
  ];
  for (const sender of badSenders) {
    const r1 = await sendAs({ type: "persona.saveUrlRules", patch: { mode: "whitelist", rulesText: "evil.example" } }, sender);
    assert.equal(r1.ok, false, "non-popup sender must not write URL rules");
    const r2 = await sendAs({ type: "persona.saveTogglePreference", key: "selection", enabled: true }, sender);
    assert.equal(r2.ok, false, "non-popup sender must not write toggle preferences");
    const r3 = await sendAs({ type: "persona.flushPreferenceWrites" }, sender);
    assert.equal(r3.ok, false, "non-popup sender must not flush preference writes");
  }
  assert.deepEqual(data, {}, "rejected senders must never mutate storage");

  const popupSender = { id: "ext-persona-test", frameId: 0, url: "chrome-extension://ext-persona-test/popup.html" };
  assert.equal((await sendAs({ type: "persona.saveUrlRules", patch: {} }, popupSender)).ok, false);
  assert.equal((await sendAs({ type: "persona.saveUrlRules", patch: { mode: "invalid" } }, popupSender)).ok, false);
  assert.equal((await sendAs({ type: "persona.saveUrlRules", patch: { rulesText: 42 } }, popupSender)).ok, false);
  assert.equal((await sendAs({ type: "persona.saveTogglePreference", key: "unknown", enabled: true }, popupSender)).ok, false);
  assert.equal((await sendAs({ type: "persona.saveTogglePreference", key: "selection", enabled: "yes" }, popupSender)).ok, false);
  assert.deepEqual(data, {}, "malformed payloads must never mutate storage");
});

test("background serializes popup URL-rule writes with disableOnSite and toggle writes with runTogglePersona even if popup port closes", async (t) => {
  const data = { "persona.inPageHotkeys": true };
  const w = await worker(t, data);
  w.runtime.id = "ext-persona-test";
  w.runtime.getURL = (path) => `chrome-extension://ext-persona-test/${path}`;
  const popupSender = { id: "ext-persona-test", frameId: 0, url: "chrome-extension://ext-persona-test/popup.html" };

  let urlInFlight = 0;
  let maxUrlConcurrent = 0;
  let toggleInFlight = 0;
  let maxToggleConcurrent = 0;
  const pendingSets = [];
  w.storage.local.set = async (patch) => {
    const isUrl = Object.hasOwn(patch, "persona.urlRulesMode") || Object.hasOwn(patch, "persona.urlRulesList");
    const isSel = Object.hasOwn(patch, "persona.showSelectionButton");
    if (isUrl) {
      urlInFlight++;
      maxUrlConcurrent = Math.max(maxUrlConcurrent, urlInFlight);
    }
    if (isSel) {
      toggleInFlight++;
      maxToggleConcurrent = Math.max(maxToggleConcurrent, toggleInFlight);
    }
    try {
      await new Promise((resolve) => pendingSets.push({ patch, resolve }));
      Object.assign(data, patch);
    } finally {
      if (isUrl) urlInFlight--;
      if (isSel) toggleInFlight--;
    }
  };

  // Popup sends whitelist then disable-current-site; simulate disconnected popup callback throwing on reply.
  const closedReply = () => { throw new Error("port closed"); };
  w.runtime.onMessage.fire({ type: "persona.saveUrlRules", patch: { mode: "whitelist" } }, popupSender, closedReply);
  w.runtime.onMessage.fire(
    { type: "persona.saveUrlRules", patch: { mode: "blacklist", rulesText: "blocked.example" } },
    popupSender,
    closedReply,
  );
  const disableDone = new Promise((resolve) =>
    w.runtime.onMessage.fire({ type: "persona.disableOnSite", url: "https://second.example/path" }, {}, resolve));

  // Popup toggles selection ON then OFF while port closes immediately.
  w.runtime.onMessage.fire({ type: "persona.saveTogglePreference", key: "selection", enabled: true }, popupSender, closedReply);
  w.runtime.onMessage.fire({ type: "persona.saveTogglePreference", key: "selection", enabled: false }, popupSender, closedReply);

  for (let tick = 0; tick < 20; tick++) {
    await new Promise((r) => setImmediate(r));
    while (pendingSets.length > 0) {
      pendingSets.shift().resolve();
      await new Promise((r) => setImmediate(r));
    }
  }
  const disableRes = await disableDone;
  assert.equal(disableRes.ok, true);
  assert.equal(maxUrlConcurrent, 1, "popup URL-rule writes and disableOnSite must share one serial queue");
  assert.equal(maxToggleConcurrent, 1, "popup toggle writes must serialize per preference key");
  assert.equal(data["persona.urlRulesMode"], "blacklist");
  assert.deepEqual(data["persona.urlRulesList"].split("\n").filter(Boolean), ["blocked.example", "second.example"]);
  assert.equal(data["persona.showSelectionButton"], false, "later OFF toggle must persist after popup port closes");
});

test("runTogglePersona deduplicates by arrival time across slow writes and queued popup writes", async (t) => {
  const data = { "persona.inPageHotkeys": true, "persona.showSelectionButton": false };
  const w = await worker(t, data);
  w.runtime.id = "ext-persona-timing";
  w.runtime.getURL = (path) => `chrome-extension://ext-persona-timing/${path}`;
  const popupSender = { id: "ext-persona-timing", frameId: 0, url: "chrome-extension://ext-persona-timing/popup.html" };

  let now = 10_000;
  t.mock.method(Date, "now", () => now);
  const pendingSets = [];
  w.storage.local.set = async (patch) => {
    await new Promise((resolve) => pendingSets.push({ patch, resolve }));
    Object.assign(data, patch);
  };

  // Case 1: Same chord arrives 20 ms apart; even if first write takes 800 ms, duplicate must collapse.
  const cmd1 = w.commands.onCommand.fire("toggle-persona");
  now += 20;
  const fallback1 = w.message("persona.toggleEnabled");
  await new Promise((r) => setImmediate(r));
  assert.equal(pendingSets.length, 1);
  now += 800; // Execution time is > 600ms later, but arrival delta was only 20ms.
  pendingSets.shift().resolve();
  await cmd1;
  const fallbackRes = await fallback1;
  assert.equal(fallbackRes.enabled, null, "same-chord fallback arriving 20ms later must collapse even after slow write");
  assert.equal(data["persona.showSelectionButton"], true);

  // Case 2: Two distinct presses 700ms apart queued behind a slow popup write must NOT collapse.
  now = 20_000;
  const popupWrite = new Promise((resolve) =>
    w.runtime.onMessage.fire({ type: "persona.saveTogglePreference", key: "selection", enabled: false }, popupSender, resolve));
  await new Promise((r) => setImmediate(r));
  assert.equal(pendingSets.length, 1);
  now = 20_100;
  const pressA = w.message("persona.toggleEnabled");
  now = 20_800; // 700ms after pressA — distinct user press!
  const pressB = w.message("persona.toggleEnabled");
  // Resolve the slow popup write at t = 21_500; both presses execute back-to-back in queue.
  now = 21_500;
  for (let tick = 0; tick < 10; tick++) {
    while (pendingSets.length > 0) {
      pendingSets.shift().resolve();
      await new Promise((r) => setImmediate(r));
    }
    await new Promise((r) => setImmediate(r));
  }
  await popupWrite;
  const [resA, resB] = await Promise.all([pressA, pressB]);
  assert.equal(resA.enabled, true, "first distinct press should toggle false -> true");
  assert.equal(resB.enabled, false, "second distinct press 700ms later must not collapse behind slow popup write");
  assert.equal(data["persona.showSelectionButton"], false);
});
