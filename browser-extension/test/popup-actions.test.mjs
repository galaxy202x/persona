import assert from "node:assert/strict";
import { setImmediate } from "node:timers/promises";
import test from "node:test";
import "../lib/actions.js";
import "../lib/destination-picker.js";

const { popup, shortcuts } = globalThis.PersonaActions;

// Exercise the real module's DOM bindings, storage writes and tab dispatch.
test("connected popup retains navigation and explicit comments with every optional entry off", async t => {
  const elements = new Map(), bindings = [], opened = [], sent = [];
  const data = { "persona.hubUrl": "https://hub.example.com", "persona.deviceToken": "fixture" };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      classList: { toggle() {} },
      dataset: {},
      closest: () => element(id + "-line"),
      replaceChildren() {},
      addEventListener(event, handler) {
        bindings.push([id, event]);
        this[event] = handler;
      },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} }, createElement: () => ({}),
  };
  globalThis.window = { addEventListener() {}, close() {} };
  globalThis.chrome = {
    storage: { local: { get: async () => data, set: async patch => Object.assign(data, patch) } },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: { getAll: cb => cb([{ name: shortcuts.toggle.command, shortcut: "Ctrl+Alt+K" }]) },
    tabs: {
      create: ({ url }) => opened.push(url),
      query: (_, callback) => {
        const tabs = [{ id: 1, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: (_, message) => { sent.push(message.type); return { ok: true }; },
    },
  };
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {} }));
  t.after(() => { delete globalThis.chrome; delete globalThis.document; delete globalThis.window; });
  await import("../popup.js");
  await setImmediate();
  const expected = Object.values(popup).filter(control => control.event).map(({ elementId, event }) => [elementId, event]);
  expected.push(["confirm-number", "input"], ["url-rules-list", "input"], ["url-rules-mode", "change"]);
  assert.deepEqual(bindings.sort(), expected.sort());

  const set = async (id, checked) => {
    element(id).checked = checked;
    await element(id).change();
  };
  for (const [id, key] of [
    [popup.toggleSelectionBtn.elementId, "persona.showSelectionButton"], [popup.toggleContextMenus.elementId, "persona.contextMenusEnabled"],
    [popup.toggleAnnotateBtn.elementId, "persona.annotateEnabled"], [popup.toggleInPageHotkeys.elementId, "persona.inPageHotkeys"],
  ]) {
    assert.equal(element(id).checked, false);
    await set(id, true);
    assert.equal(data[key], true);
    if (id === popup.toggleInPageHotkeys.elementId) {
      assert.equal(element(shortcuts.toggle.label).textContent, "Ctrl+Alt+K");
      assert.equal(element(shortcuts.toggle.label).closest().hidden, false);
      assert.equal(element(shortcuts.annotate.label).closest().hidden, true);
    }
    await set(id, false);
    assert.equal(data[key], false);
  }
  assert.equal(element("view-connected").hidden, false);
  assert.equal(element(popup.pickElementBtn.elementId).hidden, true);
  assert.equal(element(shortcuts.toggle.label).closest().hidden, true);
  assert.equal(element(".shortcuts-hint").hidden, true);
  element(popup.pickElementBtn.elementId).click();
  element(popup.openPersonaBtn.elementId).click();
  element(popup.shortcutsSettingsBtn.elementId).click();
  assert.deepEqual(opened, [data["persona.hubUrl"], "chrome://extensions/shortcuts"]);
  await element(popup.commentForm.elementId).submit({ preventDefault() {} });
  assert.deepEqual(sent, ["persona.getDestination", popup.commentForm.message]);
});

test("changing URL rules mode within the input debounce window does not cancel saving edited rules", async t => {
  const elements = new Map();
  const data = { "persona.hubUrl": "https://hub.example.com", "persona.deviceToken": "fixture" };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      classList: { toggle() {} },
      dataset: {},
      closest: () => element(id + "-line"),
      replaceChildren() {},
      appendChild() {},
      addEventListener(event, handler) { this[event] = handler; },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} },
    createElement: () => ({
      className: "", textContent: "",
      setAttribute() {}, addEventListener() {}, append() {},
    }),
  };
  globalThis.window = { addEventListener() {}, close() {} };
  globalThis.chrome = {
    storage: { local: { get: async () => data, set: async patch => Object.assign(data, patch) } },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: { getAll: cb => cb([]) },
    tabs: {
      create() {},
      query: (_, callback) => {
        const tabs = [{ id: 1, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: () => ({ ok: true }),
    },
  };
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => { delete globalThis.chrome; delete globalThis.document; delete globalThis.window; });
  await import("../popup.js?url-rules-timer");
  await setImmediate();

  // Type a new URL rule, then switch mode before the 350ms debounce fires.
  element("url-rules-list").value = "docs.example.com";
  element("url-rules-list").input();
  element("url-rules-mode").value = "whitelist";
  await element("url-rules-mode").change();
  assert.equal(data["persona.urlRulesMode"], "whitelist");
  assert.equal(element("url-rules-saved").hidden, false);

  t.mock.timers.tick(350);
  await setImmediate();
  assert.equal(data["persona.urlRulesList"], "docs.example.com", "mode change flash must not cancel pending debounced rulesText save");
  assert.equal(element("url-rules-saved").hidden, false);

  t.mock.timers.tick(1400);
  assert.equal(element("url-rules-saved").hidden, true);
});

test("confirm-state polling focuses confirm-number only when entering confirm view", async t => {
  const elements = new Map();
  let focusCalls = 0;
  let pollCalls = 0;
  const data = {
    "persona.hubUrl": "https://hub.example.com",
    "persona.pendingPairing": {
      hubUrl: "https://hub.example.com",
      hubName: "Example Hub",
      id: "req-1",
      secret: "sec-1",
      qr: null,
      expiresAt: "2099-01-01T00:00:00Z",
    },
  };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      hidden: false,
      value: "",
      textContent: "",
      classList: { toggle() {} },
      dataset: {},
      closest: () => element(id + "-line"),
      replaceChildren() {},
      appendChild() {},
      focus() { if (id === "confirm-number") focusCalls++; },
      addEventListener(event, handler) { this[event] = handler; },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} },
    createElement: () => ({
      className: "", textContent: "",
      setAttribute() {}, addEventListener() {}, append() {},
    }),
  };
  globalThis.window = {
    addEventListener(event, handler) { this[event] = handler; },
    close() {},
  };
  globalThis.chrome = {
    storage: {
      local: {
        get: async () => data,
        set: async patch => Object.assign(data, patch),
        remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
      },
    },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: { getAll: cb => cb([]) },
    tabs: {
      create() {},
      query: (_, callback) => {
        const tabs = [{ id: 1, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: () => ({ ok: true }),
    },
  };
  const origFetch = globalThis.fetch;
  globalThis.fetch = async () => {
    pollCalls++;
    return { ok: true, status: 200, text: async () => JSON.stringify({ state: "confirm" }) };
  };
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => {
    globalThis.window?.unload?.();
    globalThis.fetch = origFetch;
    delete globalThis.chrome;
    delete globalThis.document;
    delete globalThis.window;
  });

  await import("../popup.js?confirm-focus");
  await setImmediate();
  await setImmediate();
  assert.equal(pollCalls, 1);
  assert.equal(element("confirm-form").hidden, false);
  assert.equal(focusCalls, 1, "entering confirm state must focus confirm-number once");

  t.mock.timers.tick(1500);
  await setImmediate();
  await setImmediate();
  assert.equal(pollCalls, 2);
  assert.equal(focusCalls, 1, "subsequent confirm polls must not steal focus back to confirm-number");

  t.mock.timers.tick(1500);
  await setImmediate();
  await setImmediate();
  assert.equal(pollCalls, 3);
  assert.equal(focusCalls, 1);
});

test("immediate URL-rule actions and sign-out cancel pending debounced rulesText saves", async t => {
  const elements = new Map();
  const createdButtons = [];
  let rulesListWrites = 0;
  const data = {
    "persona.hubUrl": "https://hub.example.com",
    "persona.deviceToken": "tok-1",
    "persona.deviceId": "dev-1",
    "persona.urlRulesList": "alpha.example\nbeta.example",
  };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      hidden: false,
      value: "",
      textContent: "",
      classList: { toggle() {} },
      dataset: {},
      closest: () => element(id + "-line"),
      replaceChildren() {},
      appendChild() {},
      addEventListener(event, handler) { this[event] = handler; },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} },
    createElement: tag => {
      const node = {
        tagName: tag.toUpperCase(),
        className: "",
        textContent: "",
        setAttribute() {},
        append() {},
        addEventListener(event, handler) { this[event] = handler; },
      };
      if (tag === "button") createdButtons.push(node);
      return node;
    },
  };
  globalThis.window = {
    addEventListener(event, handler) { this[event] = handler; },
    close() {},
  };
  globalThis.chrome = {
    storage: {
      local: {
        get: async () => data,
        set: async patch => {
          if (Object.hasOwn(patch, "persona.urlRulesList")) rulesListWrites++;
          Object.assign(data, patch);
        },
        remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
      },
    },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: { getAll: cb => cb([]) },
    tabs: {
      create() {},
      query: (_, callback) => {
        const tabs = [{ id: 1, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: () => ({ ok: true }),
    },
  };
  const origFetch = globalThis.fetch;
  globalThis.fetch = async () => ({ ok: true, status: 200, text: async () => JSON.stringify({ ok: true }) });
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => {
    globalThis.window?.unload?.();
    globalThis.fetch = origFetch;
    delete globalThis.chrome;
    delete globalThis.document;
    delete globalThis.window;
  });

  await import("../popup.js?url-rules-cancel");
  await setImmediate();

  // Case 1: Typing then clicking a chip remove button must cancel the pending debounced write.
  element("url-rules-list").value = "alpha.example\nbeta.example\ngamma.example";
  element("url-rules-list").input();
  const removeAlpha = createdButtons.at(-3);
  assert.ok(removeAlpha?.click, "expected chip remove button for alpha.example");
  await removeAlpha.click();
  assert.equal(rulesListWrites, 1);
  assert.equal(data["persona.urlRulesList"], "beta.example\ngamma.example");
  t.mock.timers.tick(350);
  await setImmediate();
  assert.equal(rulesListWrites, 1, "chip removal must cancel pending debounced rulesText save");

  // Case 2: Typing then clicking 'Disable on current site' must cancel the pending debounced write.
  element("url-rules-list").value = "beta.example\ngamma.example\ndelta.example";
  element("url-rules-list").input();
  await element(popup.urlRuleCurrentSiteBtn.elementId).click();
  assert.equal(rulesListWrites, 2);
  t.mock.timers.tick(350);
  await setImmediate();
  assert.equal(rulesListWrites, 2, "disable-current-site must cancel pending debounced rulesText save");

  // Case 3: Typing then signing out must cancel the pending debounced save and not overwrite storage after sign-out.
  const beforeSignOut = data["persona.urlRulesList"];
  element("url-rules-list").value = "stale-after-signout.example";
  element("url-rules-list").input();
  element(popup.signOutBtn.elementId).click();
  await element(popup.signOutYesBtn.elementId).click();
  t.mock.timers.tick(350);
  await setImmediate();
  assert.equal(rulesListWrites, 2, "leaving connected view on sign-out must cancel pending debounced rulesText save");
  assert.equal(data["persona.urlRulesList"], beforeSignOut);
});

test("completeSignIn advances flowSeq synchronously so a concurrent 410 poll cannot clobber sign-in", async t => {
  const elements = new Map();
  let pollCalls = 0;
  let resolveSlowPoll;
  let resolveSavePairing;
  let saveCalls = 0;
  const data = {
    "persona.hubUrl": "https://hub.example.com",
    "persona.pendingPairing": {
      hubUrl: "https://hub.example.com",
      hubName: "Example Hub",
      id: "req-1",
      secret: "sec-1",
      qr: null,
      expiresAt: "2099-01-01T00:00:00Z",
    },
  };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      hidden: false,
      disabled: false,
      value: "",
      textContent: "",
      classList: { toggle() {} },
      dataset: {},
      closest: () => element(id + "-line"),
      replaceChildren() {},
      appendChild() {},
      focus() {},
      addEventListener(event, handler) { this[event] = handler; },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} },
    createElement: () => ({
      className: "", textContent: "",
      setAttribute() {}, addEventListener() {}, append() {},
    }),
  };
  globalThis.window = {
    addEventListener(event, handler) { this[event] = handler; },
    close() {},
  };
  globalThis.chrome = {
    storage: {
      local: {
        get: async () => data,
        set: async patch => {
          Object.assign(data, patch);
          if (Object.hasOwn(patch, "persona.deviceToken")) {
            saveCalls++;
            await new Promise(resolve => { resolveSavePairing = resolve; });
          }
        },
        remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
      },
    },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: { getAll: cb => cb([]) },
    tabs: {
      create() {},
      query: (_, callback) => {
        const tabs = [{ id: 1, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: () => ({ ok: true }),
    },
  };
  const origFetch = globalThis.fetch;
  globalThis.fetch = async url => {
    const u = String(url);
    if (u.endsWith("/poll")) {
      pollCalls++;
      if (pollCalls === 1) {
        return { ok: true, status: 200, text: async () => JSON.stringify({ state: "confirm" }) };
      }
      return await new Promise(resolve => { resolveSlowPoll = resolve; });
    }
    if (u.endsWith("/confirm")) {
      return {
        ok: true,
        status: 200,
        text: async () => JSON.stringify({ state: "approved", token: "tok-ok", id: "dev-ok" }),
      };
    }
    return { ok: true, status: 200, text: async () => JSON.stringify({ ok: true }) };
  };
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => {
    globalThis.window?.unload?.();
    globalThis.fetch = origFetch;
    delete globalThis.chrome;
    delete globalThis.document;
    delete globalThis.window;
  });

  await import("../popup.js?complete-signin-fence");
  await setImmediate();
  await setImmediate();
  assert.equal(pollCalls, 1);

  // Trigger the second poll and leave it in flight while confirmForm succeeds.
  t.mock.timers.tick(1500);
  await setImmediate();
  assert.equal(pollCalls, 2);
  assert.ok(resolveSlowPoll, "expected second poll to be in flight");

  element("confirm-number").value = "42";
  const confirmPromise = element(popup.confirmForm.elementId).submit({ preventDefault() {} });
  await setImmediate();
  await setImmediate();
  assert.equal(saveCalls, 1, "confirm approval should enter completeSignIn");
  assert.ok(resolveSavePairing, "expected savePairing to be awaiting");

  // While completeSignIn awaits savePairing, the concurrent poll gets 410 Gone.
  resolveSlowPoll({ ok: false, status: 410, text: async () => JSON.stringify({ error: "expired" }) });
  await setImmediate();
  await setImmediate();
  assert.equal(element("qr-error").hidden, true, "stale 410 poll must not show QR error during completeSignIn");
  assert.equal(element("qr-error").textContent, "");

  resolveSavePairing();
  await confirmPromise;
  await setImmediate();
  assert.equal(element("view-connected").hidden, false);
  assert.equal(element("view-qr").hidden, true);
  t.mock.timers.tick(1500);
  await setImmediate();
  assert.equal(pollCalls, 2, "no polling may resume after sign-in completes");
});

test("qrBackBtn does not clobber a newer auth flow started while clearPendingPairing is in flight", async t => {
  const elements = new Map();
  let resolveRemove;
  const data = {
    "persona.hubUrl": "https://hub.example.com",
    "persona.pendingPairing": {
      hubUrl: "https://hub.example.com",
      hubName: "Example Hub",
      id: "req-old",
      secret: "sec-old",
      qr: null,
      expiresAt: "2099-01-01T00:00:00Z",
    },
  };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      hidden: false,
      disabled: false,
      value: "",
      textContent: "",
      classList: { toggle() {} },
      dataset: {},
      closest: () => element(id + "-line"),
      replaceChildren() {},
      appendChild() {},
      focus() {},
      addEventListener(event, handler) { this[event] = handler; },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} },
    createElement: () => ({
      className: "", textContent: "",
      setAttribute() {}, addEventListener() {}, append() {},
    }),
  };
  globalThis.window = {
    addEventListener(event, handler) { this[event] = handler; },
    close() {},
  };
  globalThis.chrome = {
    storage: {
      local: {
        get: async () => data,
        set: async patch => Object.assign(data, patch),
        remove: async keys => {
          await new Promise(resolve => { resolveRemove = resolve; });
          for (const k of [].concat(keys)) delete data[k];
        },
      },
    },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: { getAll: cb => cb([]) },
    tabs: {
      create() {},
      query: (_, callback) => {
        const tabs = [{ id: 1, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: () => ({ ok: true }),
    },
  };
  const origFetch = globalThis.fetch;
  globalThis.fetch = async url => {
    const u = String(url);
    if (u.endsWith("/health")) {
      return { ok: true, status: 200, text: async () => JSON.stringify({ ok: true, hub_name: "Example Hub", features: ["browser_qr_login"] }) };
    }
    if (u.endsWith("/start")) {
      return { ok: true, status: 200, text: async () => JSON.stringify({ id: "req-new", secret: "sec-new", expires_at: "2099-01-01T00:00:00Z" }) };
    }
    return { ok: true, status: 200, text: async () => JSON.stringify({ state: "pending" }) };
  };
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => {
    globalThis.window?.unload?.();
    globalThis.fetch = origFetch;
    delete globalThis.chrome;
    delete globalThis.document;
    delete globalThis.window;
  });

  await import("../popup.js?qr-back-fence");
  await setImmediate();
  await setImmediate();

  const backPromise = element(popup.qrBackBtn.elementId).click();
  await setImmediate();
  assert.ok(resolveRemove, "expected clearPendingPairing to be awaiting");

  // Start a new auth flow before qrBackBtn's clearPendingPairing resolves.
  element(popup.qrRefreshBtn.elementId).click();
  await setImmediate();
  await setImmediate();
  await setImmediate();
  assert.equal(element("view-qr").hidden, false, "new auth flow should show QR view");

  resolveRemove();
  await backPromise;
  await setImmediate();
  assert.equal(element("view-qr").hidden, false, "stale qrBackBtn continuation must not overwrite newer auth flow with setup view");
  assert.equal(element("view-setup").hidden, true);
});

test("picker retry timers are deduplicated on re-click and cancelled on toggle-off, sign-out, and unload", async t => {
  const elements = new Map();
  let pickerSendCount = 0;
  let closeCalls = 0;
  const data = {
    "persona.hubUrl": "https://hub.example.com",
    "persona.deviceToken": "tok-1",
    "persona.deviceId": "dev-1",
    "persona.annotateEnabled": true,
  };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      hidden: false,
      disabled: false,
      checked: false,
      value: "",
      textContent: "",
      classList: { toggle() {} },
      dataset: {},
      closest: () => element(id + "-line"),
      replaceChildren() {},
      appendChild() {},
      addEventListener(event, handler) { this[event] = handler; },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} },
    createElement: () => ({
      className: "", textContent: "",
      setAttribute() {}, addEventListener() {}, append() {},
    }),
  };
  globalThis.window = {
    addEventListener(event, handler) { this[event] = handler; },
    close() { closeCalls++; },
  };
  globalThis.chrome = {
    storage: {
      local: {
        get: async () => data,
        set: async patch => Object.assign(data, patch),
        remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
      },
    },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: { getAll: cb => cb([]) },
    tabs: {
      create() {},
      query: (_, callback) => {
        const tabs = [{ id: 7, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: (_tabId, message, callback) => {
        if (message.type === popup.pickElementBtn.message) {
          pickerSendCount++;
          callback?.(undefined);
          return;
        }
        return { ok: true };
      },
    },
  };
  const origFetch = globalThis.fetch;
  globalThis.fetch = async () => ({ ok: true, status: 200, text: async () => JSON.stringify({ ok: true }) });
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => {
    globalThis.window?.unload?.();
    globalThis.fetch = origFetch;
    delete globalThis.chrome;
    delete globalThis.document;
    delete globalThis.window;
  });

  await import("../popup.js?picker-retry-cancel");
  await setImmediate();

  // Case 1: Re-clicking pickElementBtn cancels the previous retry timer instead of stacking loops.
  element(popup.pickElementBtn.elementId).click();
  element(popup.pickElementBtn.elementId).click();
  assert.equal(pickerSendCount, 2);
  t.mock.timers.tick(250);
  assert.equal(pickerSendCount, 3, "re-clicking picker CTA must keep only one retry timer active");

  // Case 2: Toggling annotate off then back on must not let the old retry timer resume firing.
  element(popup.toggleAnnotateBtn.elementId).checked = false;
  await element(popup.toggleAnnotateBtn.elementId).change();
  element(popup.toggleAnnotateBtn.elementId).checked = true;
  await element(popup.toggleAnnotateBtn.elementId).change();
  t.mock.timers.tick(250);
  assert.equal(pickerSendCount, 3, "toggling annotate off must cancel pending picker retry timer");

  // Case 3: Leaving connected view via sign-out cancels any pending picker retry timer.
  element(popup.pickElementBtn.elementId).click();
  assert.equal(pickerSendCount, 4);
  element(popup.signOutBtn.elementId).click();
  await element(popup.signOutYesBtn.elementId).click();
  t.mock.timers.tick(250);
  assert.equal(pickerSendCount, 4, "signing out must cancel pending picker retry timer");
  assert.equal(closeCalls, 0);
});

test("completeSignIn surfaces savePairing and readState failures while its sequence is current", async t => {
  const runCase = async (suffix, { failSet, failSecondGet }) => {
    const elements = new Map();
    let getCalls = 0;
    const data = {
      "persona.hubUrl": "https://hub.example.com",
      "persona.pendingPairing": {
        hubUrl: "https://hub.example.com",
        hubName: "Example Hub",
        id: `req-${suffix}`,
        secret: `sec-${suffix}`,
        qr: null,
        expiresAt: "2099-01-01T00:00:00Z",
      },
    };
    const element = id => {
      if (!elements.has(id)) elements.set(id, {
        hidden: false,
        disabled: false,
        value: "",
        textContent: "",
        classList: { toggle() {} },
        dataset: {},
        closest: () => element(id + "-line"),
        replaceChildren() {},
        appendChild() {},
        focus() {},
        addEventListener(event, handler) { this[event] = handler; },
      });
      return elements.get(id);
    };
    globalThis.document = {
      getElementById: element, querySelector: element, querySelectorAll: () => [],
      head: { append() {} },
      createElement: () => ({
        className: "", textContent: "",
        setAttribute() {}, addEventListener() {}, append() {},
      }),
    };
    globalThis.window = {
      addEventListener(event, handler) { this[event] = handler; },
      close() {},
    };
    globalThis.chrome = {
      storage: {
        local: {
          get: async () => {
            getCalls++;
            if (failSecondGet && getCalls >= 3) throw new Error("storage read failed");
            return data;
          },
          set: async patch => {
            if (failSet && Object.hasOwn(patch, "persona.deviceToken")) {
              throw new Error("storage quota exceeded");
            }
            Object.assign(data, patch);
          },
          remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
        },
      },
      i18n: { getUILanguage: () => "en", getMessage: key => key },
      runtime: {},
      commands: { getAll: cb => cb([]) },
      tabs: {
        create() {},
        query: (_, callback) => {
          const tabs = [{ id: 1, url: "https://article.example.com/" }];
          return callback ? callback(tabs) : Promise.resolve(tabs);
        },
        sendMessage: () => ({ ok: true }),
      },
    };
    const origFetch = globalThis.fetch;
    globalThis.fetch = async url => {
      const u = String(url);
      if (u.endsWith("/poll")) {
        return { ok: true, status: 200, text: async () => JSON.stringify({ state: "confirm" }) };
      }
      if (u.endsWith("/confirm")) {
        return {
          ok: true,
          status: 200,
          text: async () => JSON.stringify({ state: "approved", token: "tok-ok", id: "dev-ok" }),
        };
      }
      return { ok: true, status: 200, text: async () => JSON.stringify({ ok: true }) };
    };
    t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
    try {
      await import(`../popup.js?save-error-${suffix}`);
      await setImmediate();
      await setImmediate();
      element("confirm-number").value = "42";
      await element(popup.confirmForm.elementId).submit({ preventDefault() {} });
      await setImmediate();
      return { elements };
    } finally {
      globalThis.window?.unload?.();
      globalThis.fetch = origFetch;
      delete globalThis.chrome;
      delete globalThis.document;
      delete globalThis.window;
    }
  };

  t.mock.timers.enable({ apis: ["setTimeout"] });

  const setFail = await runCase("set-fail", { failSet: true, failSecondGet: false });
  assert.equal(setFail.elements.get("qr-error").hidden, false, "savePairing failure must surface qr-error");
  assert.equal(setFail.elements.get("qr-error").textContent, "storage quota exceeded");
  assert.equal(setFail.elements.get("confirm-form").hidden, true);
  assert.equal(setFail.elements.get("confirm-btn").disabled, false);

  const readFail = await runCase("read-fail", { failSet: false, failSecondGet: true });
  assert.equal(readFail.elements.get("qr-error").hidden, false, "readState failure after savePairing must surface qr-error");
  assert.equal(readFail.elements.get("qr-error").textContent, "storage read failed");
  assert.equal(readFail.elements.get("confirm-form").hidden, true);
  assert.equal(readFail.elements.get("confirm-btn").disabled, false);

  // If the user leaves the QR flow while savePairing is pending, a late rejection must stay silent.
  let rejectSave;
  const elements = new Map();
  const data = {
    "persona.hubUrl": "https://hub.example.com",
    "persona.pendingPairing": {
      hubUrl: "https://hub.example.com",
      hubName: "Example Hub",
      id: "req-superseded",
      secret: "sec-superseded",
      qr: null,
      expiresAt: "2099-01-01T00:00:00Z",
    },
  };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      hidden: false, disabled: false, value: "", textContent: "",
      classList: { toggle() {} }, dataset: {}, closest: () => element(id + "-line"),
      replaceChildren() {}, appendChild() {}, focus() {},
      addEventListener(event, handler) { this[event] = handler; },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} },
    createElement: () => ({ className: "", textContent: "", setAttribute() {}, addEventListener() {}, append() {} }),
  };
  globalThis.window = { addEventListener(event, handler) { this[event] = handler; }, close() {} };
  globalThis.chrome = {
    storage: {
      local: {
        get: async () => data,
        set: async patch => {
          if (Object.hasOwn(patch, "persona.deviceToken")) {
            await new Promise((_resolve, reject) => { rejectSave = reject; });
          }
          Object.assign(data, patch);
        },
        remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
      },
    },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: { getAll: cb => cb([]) },
    tabs: {
      create() {},
      query: (_, callback) => {
        const tabs = [{ id: 1, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: () => ({ ok: true }),
    },
  };
  const origFetch = globalThis.fetch;
  globalThis.fetch = async url => {
    const u = String(url);
    if (u.endsWith("/poll")) return { ok: true, status: 200, text: async () => JSON.stringify({ state: "confirm" }) };
    if (u.endsWith("/confirm")) {
      return { ok: true, status: 200, text: async () => JSON.stringify({ state: "approved", token: "tok-ok", id: "dev-ok" }) };
    }
    return { ok: true, status: 200, text: async () => JSON.stringify({ ok: true }) };
  };
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
  try {
    await import("../popup.js?save-error-superseded");
    await setImmediate();
    await setImmediate();
    element("confirm-number").value = "42";
    const submitPromise = element(popup.confirmForm.elementId).submit({ preventDefault() {} });
    await setImmediate();
    await setImmediate();
    assert.ok(rejectSave, "expected savePairing to be awaiting");
    await element(popup.qrBackBtn.elementId).click();
    assert.equal(element("view-setup").hidden, false);
    rejectSave(new Error("late storage failure"));
    await submitPromise;
    await setImmediate();
    assert.equal(element("view-setup").hidden, false, "late savePairing rejection after back navigation must not disturb setup view");
    assert.equal(element("qr-error").textContent, "");
  } finally {
    globalThis.window?.unload?.();
    globalThis.fetch = origFetch;
    delete globalThis.chrome;
    delete globalThis.document;
    delete globalThis.window;
  }
});

test("signOutYesBtn fences duplicate clicks, disables cancel while in flight, and restores buttons on storage failure", async t => {
  const elements = new Map();
  let revokeCalls = 0;
  let clearCalls = 0;
  let resolveReadState;
  let resolveRevoke;
  let resolveClear;
  let failNextGet = false;
  const data = {
    "persona.hubUrl": "https://hub.example.com",
    "persona.deviceToken": "tok-1",
    "persona.deviceId": "dev-1",
  };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      hidden: false, disabled: false, checked: false, value: "", textContent: "",
      classList: { toggle() {} }, dataset: {}, closest: () => element(id + "-line"),
      replaceChildren() {}, appendChild() {}, focus() {},
      addEventListener(event, handler) { this[event] = handler; },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} },
    createElement: () => ({ className: "", textContent: "", setAttribute() {}, addEventListener() {}, append() {} }),
  };
  globalThis.window = { addEventListener(event, handler) { this[event] = handler; }, close() {} };
  let bootDone = false;
  globalThis.chrome = {
    storage: {
      local: {
        get: async () => {
          if (failNextGet) {
            failNextGet = false;
            throw new Error("storage read failed");
          }
          if (bootDone && resolveReadState === "defer") {
            await new Promise(resolve => { resolveReadState = resolve; });
          }
          return data;
        },
        set: async patch => Object.assign(data, patch),
        remove: async keys => {
          clearCalls++;
          if (resolveClear === "defer") {
            await new Promise(resolve => { resolveClear = resolve; });
          }
          for (const k of [].concat(keys)) delete data[k];
        },
      },
    },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: { getAll: cb => cb([]) },
    tabs: {
      create() {},
      query: (_, callback) => {
        const tabs = [{ id: 1, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: () => ({ ok: true }),
    },
  };
  const origFetch = globalThis.fetch;
  globalThis.fetch = async () => {
    revokeCalls++;
    return await new Promise(resolve => { resolveRevoke = resolve; });
  };
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => {
    globalThis.window?.unload?.();
    globalThis.fetch = origFetch;
    delete globalThis.chrome;
    delete globalThis.document;
    delete globalThis.window;
  });

  await import("../popup.js?signout-fence");
  await setImmediate();
  bootDone = true;

  element(popup.signOutBtn.elementId).click();
  assert.equal(element("signout-confirm").hidden, false);

  // Double-click while readState is pending must disable both buttons synchronously and send only one revoke.
  resolveReadState = "defer";
  const firstClick = element(popup.signOutYesBtn.elementId).click();
  assert.equal(element(popup.signOutYesBtn.elementId).disabled, true, "signOutYesBtn must disable synchronously before await");
  assert.equal(element(popup.signOutCancelBtn.elementId).disabled, true, "signOutCancelBtn must disable while sign-out is in flight");
  const duplicateClick = element(popup.signOutYesBtn.elementId).click();
  await duplicateClick;

  // Clicking cancel while in flight must be ignored.
  element(popup.signOutCancelBtn.elementId).click();
  assert.equal(element("signout-confirm").hidden, false, "cancel must not dismiss confirmation while sign-out is in flight");

  resolveReadState();
  await setImmediate();
  await setImmediate();
  assert.equal(revokeCalls, 1, "rapid double-click must trigger only one revokeDeviceCredential");

  // Resolve revoke as failed so popup enters forceLocalSignOut mode.
  resolveRevoke({ ok: false, status: 500, text: async () => JSON.stringify({ error: "hub down" }) });
  await firstClick;
  assert.equal(element(popup.signOutYesBtn.elementId).disabled, false);
  assert.equal(element(popup.signOutCancelBtn.elementId).disabled, false);

  // A storage failure during forceLocalSignOut must still restore buttons via finally.
  failNextGet = true;
  await assert.rejects(() => element(popup.signOutYesBtn.elementId).click(), /storage read failed/);
  assert.equal(element(popup.signOutYesBtn.elementId).disabled, false, "buttons must be re-enabled after rejection");
  assert.equal(element(popup.signOutCancelBtn.elementId).disabled, false);

  // Retry forceLocalSignOut: duplicate click while clearPairing is in flight must clear only once.
  resolveClear = "defer";
  const forceClick1 = element(popup.signOutYesBtn.elementId).click();
  assert.equal(element(popup.signOutYesBtn.elementId).disabled, true);
  await element(popup.signOutYesBtn.elementId).click();
  await setImmediate();
  await setImmediate();
  assert.equal(clearCalls, 1, "forceLocalSignOut double-click must call clearPairing once");
  resolveClear();
  await forceClick1;
  assert.equal(element("view-setup").hidden, false);
  assert.equal(element(popup.signOutYesBtn.elementId).disabled, false);
  assert.equal(element(popup.signOutCancelBtn.elementId).disabled, false);
});

test("late URL-rule save completions do not re-show saved badge after sign-out/unload or clobber newer chips", async t => {
  const elements = new Map();
  let renderedChips = [];
  const pendingSaves = [];
  const data = {
    "persona.hubUrl": "https://hub.example.com",
    "persona.deviceToken": "tok-1",
    "persona.deviceId": "dev-1",
    "persona.urlRulesList": "alpha.example\nbeta.example",
  };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      hidden: false, disabled: false, checked: false, value: "", textContent: "",
      classList: { toggle() {} }, dataset: {}, closest: () => element(id + "-line"),
      replaceChildren() {},
      appendChild(child) {
        if (id === "url-rules-chips") renderedChips.push(child);
      },
      addEventListener(event, handler) { this[event] = handler; },
    });
    return elements.get(id);
  };
  Object.defineProperty(element("url-rules-chips"), "textContent", {
    get() { return ""; },
    set(v) { if (v === "") renderedChips = []; },
  });
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} },
    createElement: tag => {
      const node = {
        tagName: tag.toUpperCase(), className: "", textContent: "", children: [],
        setAttribute() {},
        append(...items) { this.children.push(...items); },
        addEventListener(event, handler) { this[event] = handler; },
      };
      return node;
    },
  };
  globalThis.window = { addEventListener(event, handler) { this[event] = handler; }, close() {} };
  globalThis.chrome = {
    storage: {
      local: {
        get: async () => data,
        set: async patch => {
          Object.assign(data, patch);
          if (Object.hasOwn(patch, "persona.urlRulesList") || Object.hasOwn(patch, "persona.urlRulesMode")) {
            await new Promise(resolve => { pendingSaves.push(resolve); });
          }
        },
        remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
      },
    },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: { getAll: cb => cb([]) },
    tabs: {
      create() {},
      query: (_, callback) => {
        const tabs = [{ id: 1, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: () => ({ ok: true }),
    },
  };
  const origFetch = globalThis.fetch;
  globalThis.fetch = async () => ({ ok: true, status: 200, text: async () => JSON.stringify({ ok: true }) });
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => {
    globalThis.window?.unload?.();
    globalThis.fetch = origFetch;
    delete globalThis.chrome;
    delete globalThis.document;
    delete globalThis.window;
  });

  await import("../popup.js?url-rules-stale-save");
  await setImmediate();
  assert.equal(renderedChips.length, 2);

  // Click remove on the first chip ("alpha.example"); its storage write stays pending.
  const firstDelBtn = renderedChips[0].children[1];
  const delPromise = firstDelBtn.click();
  assert.deepEqual(renderedChips.map(li => li.children[0].textContent), ["beta.example"],
    "chip removal should update rendered chips immediately");

  // User types a third rule while the first storage write is still in flight.
  element("url-rules-list").value = "beta.example\ngamma.example";
  element("url-rules-list").input();
  assert.deepEqual(renderedChips.map(li => li.children[0].textContent), ["beta.example", "gamma.example"]);

  // When the earlier chip-delete save resolves, it must not clobber the newer rendered chips.
  pendingSaves.shift()();
  await delPromise;
  assert.deepEqual(renderedChips.map(li => li.children[0].textContent), ["beta.example", "gamma.example"],
    "late chip-delete save must not revert newer chips");

  // Trigger a mode change whose save resolves AFTER signing out (leaving connected view).
  element("url-rules-mode").value = "whitelist";
  const modePromise = element("url-rules-mode").change();
  await setImmediate();
  assert.equal(pendingSaves.length, 1);

  element(popup.signOutBtn.elementId).click();
  await element(popup.signOutYesBtn.elementId).click();
  assert.equal(element("view-setup").hidden, false);
  assert.equal(element("url-rules-saved").hidden, true);

  pendingSaves.shift()();
  await modePromise;
  assert.equal(element("url-rules-saved").hidden, true,
    "late saveUrlRules resolution after leaving connected view must not re-show saved badge");
});

test("seeded state-machine: connected sign-out and URL-rules interleavings preserve button, chip, and badge invariants", async t => {
  const nextRand = state => {
    state.s = (state.s * 1664525 + 1013904223) >>> 0;
    return state.s / 0x100000000;
  };
  const origFetch = globalThis.fetch;
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => {
    globalThis.fetch = origFetch;
    delete globalThis.chrome;
    delete globalThis.document;
    delete globalThis.window;
  });

  for (let seed = 0; seed < 24; seed++) {
    const rng = { s: seed + 1 };
    const elements = new Map();
    let renderedChips = [];
    const pendingSaves = [];
    const pendingRevokes = [];
    let inFlightRevokes = 0;
    let maxConcurrentRevokes = 0;
    let unloaded = false;
    const data = {
      "persona.hubUrl": "https://hub.example.com",
      "persona.deviceToken": "tok-seed",
      "persona.deviceId": `dev-${seed}`,
      "persona.urlRulesList": "a.example\nb.example",
    };
    const element = id => {
      if (!elements.has(id)) elements.set(id, {
        hidden: false, disabled: false, checked: false, value: "", textContent: "",
        classList: { toggle() {} }, dataset: {}, closest: () => element(id + "-line"),
        replaceChildren() {},
        appendChild(child) {
          if (id === "url-rules-chips") renderedChips.push(child);
        },
        addEventListener(event, handler) { this[event] = handler; },
      });
      return elements.get(id);
    };
    Object.defineProperty(element("url-rules-chips"), "textContent", {
      get() { return ""; },
      set(v) { if (v === "") renderedChips = []; },
    });
    globalThis.document = {
      getElementById: element, querySelector: element, querySelectorAll: () => [],
      head: { append() {} },
      createElement: tag => ({
        tagName: tag.toUpperCase(), className: "", textContent: "", children: [],
        setAttribute() {},
        append(...items) { this.children.push(...items); },
        addEventListener(event, handler) { this[event] = handler; },
      }),
    };
    globalThis.window = { addEventListener(event, handler) { this[event] = handler; }, close() {} };
    globalThis.chrome = {
      storage: {
        local: {
          get: async () => data,
          set: async patch => {
            Object.assign(data, patch);
            if (Object.hasOwn(patch, "persona.urlRulesList") || Object.hasOwn(patch, "persona.urlRulesMode")) {
              await new Promise(resolve => { pendingSaves.push(resolve); });
            }
          },
          remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
        },
      },
      i18n: { getUILanguage: () => "en", getMessage: key => key },
      runtime: {},
      commands: { getAll: cb => cb([]) },
      tabs: {
        create() {},
        query: (_, callback) => {
          const tabs = [{ id: 1, url: "https://site.example.com/" }];
          return callback ? callback(tabs) : Promise.resolve(tabs);
        },
        sendMessage: () => ({ ok: true }),
      },
    };
    globalThis.fetch = async () => {
      inFlightRevokes++;
      maxConcurrentRevokes = Math.max(maxConcurrentRevokes, inFlightRevokes);
      return await new Promise(resolve => {
        pendingRevokes.push(ok => {
          inFlightRevokes--;
          resolve(ok
            ? { ok: true, status: 200, text: async () => JSON.stringify({ ok: true }) }
            : { ok: false, status: 500, text: async () => JSON.stringify({ error: "fail" }) });
        });
      });
    };
    t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));

    await import(`../popup.js?seeded-connected-${seed}`);
    await setImmediate();

    const pendingPromises = [];
    for (let step = 0; step < 18; step++) {
      const r = nextRand(rng);
      if (r < 0.14 && !element("view-connected").hidden) {
        element(popup.signOutBtn.elementId).click();
      } else if (r < 0.30 && !element("view-connected").hidden) {
        pendingPromises.push(element(popup.signOutYesBtn.elementId).click().catch(() => {}));
      } else if (r < 0.40 && !element("view-connected").hidden) {
        element(popup.signOutCancelBtn.elementId).click();
      } else if (r < 0.54 && !element("view-connected").hidden) {
        element("url-rules-mode").value = step % 2 === 0 ? "whitelist" : "blacklist";
        pendingPromises.push(element("url-rules-mode").change().catch(() => {}));
      } else if (r < 0.68 && !element("view-connected").hidden) {
        if (renderedChips.length > 0 && nextRand(rng) < 0.5) {
          pendingPromises.push(renderedChips[0].children[1].click().catch(() => {}));
        } else {
          element("url-rules-list").value = `r${step}.example\nb.example`;
          element("url-rules-list").input();
        }
      } else if (r < 0.80 && pendingSaves.length > 0) {
        pendingSaves.shift()();
      } else if (r < 0.92 && pendingRevokes.length > 0) {
        pendingRevokes.shift()(nextRand(rng) < 0.5);
      } else if (!unloaded && step > 10) {
        unloaded = true;
        globalThis.window.unload();
      } else {
        t.mock.timers.tick(400);
      }
      await setImmediate();

      // Invariants checked after every step.
      assert.ok(maxConcurrentRevokes <= 1, `seed=${seed}: concurrent revokes exceeded 1`);
      if (element("view-connected").hidden || unloaded) {
        assert.equal(element("url-rules-saved").hidden, true,
          `seed=${seed} step=${step}: saved badge must stay hidden after leaving connected view or unload`);
      }
      if (!element("view-connected").hidden && !unloaded) {
        const expectedRules = element("url-rules-list").value
          .split(/\r?\n/).map(s => s.trim()).filter(Boolean);
        assert.deepEqual(
          renderedChips.map(li => li.children[0].textContent),
          expectedRules,
          `seed=${seed} step=${step}: rendered chips drifted from urlRulesList.value`,
        );
      }
    }

    while (pendingSaves.length > 0) pendingSaves.shift()();
    while (pendingRevokes.length > 0) pendingRevokes.shift()(false);
    await Promise.all(pendingPromises);
    await setImmediate();
    assert.equal(element(popup.signOutYesBtn.elementId).disabled, false, `seed=${seed}: signOutYesBtn wedged`);
    assert.equal(element(popup.signOutCancelBtn.elementId).disabled, false, `seed=${seed}: signOutCancelBtn wedged`);
    if (!unloaded) globalThis.window.unload();
  }
});

test("popup transfers preference writes immediately to background so queued writes persist after popup context destruction", async t => {
  const data = {
    "persona.hubUrl": "https://hub.example.com",
    "persona.deviceToken": "tok-1",
    "persona.deviceId": "dev-1",
    "persona.urlRulesList": "alpha.example",
  };
  let urlInFlight = 0;
  let maxUrlConcurrent = 0;
  let selInFlight = 0;
  let maxSelConcurrent = 0;
  const pendingSets = [];
  const bgEvent = () => ({ addListener(fn) { this.fire = fn; } });
  const bgChrome = {
    storage: {
      local: {
        get: async () => ({ ...data }),
        set: async patch => {
          const isUrl = Object.hasOwn(patch, "persona.urlRulesMode") || Object.hasOwn(patch, "persona.urlRulesList");
          const isSel = Object.hasOwn(patch, "persona.showSelectionButton");
          if (isUrl) {
            urlInFlight++;
            maxUrlConcurrent = Math.max(maxUrlConcurrent, urlInFlight);
          }
          if (isSel) {
            selInFlight++;
            maxSelConcurrent = Math.max(maxSelConcurrent, selInFlight);
          }
          try {
            await new Promise((resolve, reject) => pendingSets.push({ patch, resolve, reject }));
            Object.assign(data, patch);
          } finally {
            if (isUrl) urlInFlight--;
            if (isSel) selInFlight--;
          }
        },
        remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
      },
      onChanged: bgEvent(),
    },
    runtime: {
      id: "ext-popup-destroy",
      getURL: path => `chrome-extension://ext-popup-destroy/${path}`,
      onInstalled: bgEvent(),
      onStartup: bgEvent(),
      onMessage: bgEvent(),
    },
    contextMenus: { removeAll(cb) { cb?.(); }, create() {}, onClicked: bgEvent() },
    commands: { onCommand: bgEvent() },
    tabs: { async query() { return []; }, sendMessage() {} },
  };
  globalThis.chrome = bgChrome;
  await import("../background.js?popup-destroy-integration");
  const bgOnMessage = bgChrome.runtime.onMessage.fire;

  // Now mount popup.js with a sendMessage bridge that stops delivering callbacks once the popup context is destroyed.
  let popupDestroyed = false;
  let writeCallbacksDelivered = 0;
  const elements = new Map();
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      hidden: id === "url-rules-saved", disabled: false, checked: false, value: "", textContent: "",
      classList: { toggle() {} }, dataset: {}, closest: () => element(id + "-line"),
      replaceChildren() {}, appendChild() {},
      addEventListener(event, handler) { this[event] = handler; },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} },
    createElement: () => ({ className: "", textContent: "", setAttribute() {}, addEventListener() {}, append() {} }),
  };
  globalThis.window = { addEventListener(event, handler) { this[event] = handler; }, close() {} };
  globalThis.chrome = {
    ...bgChrome,
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    commands: { getAll: cb => cb([]) },
    runtime: {
      id: "ext-popup-destroy",
      getURL: bgChrome.runtime.getURL,
      sendMessage(message, cb) {
        if (popupDestroyed) return;
        const sender = { id: "ext-popup-destroy", frameId: 0, url: "chrome-extension://ext-popup-destroy/popup.html" };
        bgOnMessage(message, sender, response => {
          if (popupDestroyed) return; // Destroyed popup VM can never run reply callbacks or .then() continuations.
          if (message.type !== "persona.flushPreferenceWrites") writeCallbacksDelivered++;
          cb?.(response);
        });
      },
    },
    tabs: {
      create() {},
      query: (_, callback) => {
        const tabs = [{ id: 1, url: "https://blocked.example.com/path" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: () => ({ ok: true }),
    },
  };
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
  t.after(() => {
    if (!popupDestroyed) globalThis.window?.unload?.();
    delete globalThis.chrome;
    delete globalThis.document;
    delete globalThis.window;
  });

  await import("../popup.js?popup-destroy-integration");
  await setImmediate();

  // Trigger two URL-rule edits and two rapid toggle clicks, then immediately destroy the popup before any write finishes.
  element("url-rules-mode").value = "whitelist";
  void element("url-rules-mode").change();
  void element(popup.urlRuleCurrentSiteBtn.elementId).click();
  element(popup.toggleSelectionBtn.elementId).checked = true;
  void element(popup.toggleSelectionBtn.elementId).change();
  element(popup.toggleSelectionBtn.elementId).checked = false;
  void element(popup.toggleSelectionBtn.elementId).change();

  // Simulate Chrome closing the popup and destroying its JS context while the first writes are still pending.
  popupDestroyed = true;
  globalThis.window.unload();
  delete globalThis.document;
  delete globalThis.window;
  globalThis.chrome = bgChrome;

  // Drain background worker writes after popup destruction.
  for (let tick = 0; tick < 20; tick++) {
    await setImmediate();
    while (pendingSets.length > 0) {
      pendingSets.shift().resolve();
      await setImmediate();
    }
  }

  assert.equal(writeCallbacksDelivered, 0, "no popup write callback ran after popup context destruction");
  assert.equal(maxUrlConcurrent, 1, "background worker must serialize URL-rule writes");
  assert.equal(maxSelConcurrent, 1, "background worker must serialize toggle writes");
  assert.equal(data["persona.urlRulesMode"], "blacklist", "queued disable-current-site must survive popup destruction");
  assert.equal(data["persona.urlRulesList"], "alpha.example\nblocked.example.com");
  assert.equal(data["persona.showSelectionButton"], false, "queued OFF toggle must survive popup destruction");

  // Reopen a second popup while a background write is still queued; it must wait for the write before reading state.
  bgOnMessage(
    { type: "persona.saveUrlRules", patch: { mode: "whitelist", rulesText: "alpha.example\nblocked.example.com\nqueued.example" } },
    { id: "ext-popup-destroy", frameId: 0, url: "chrome-extension://ext-popup-destroy/popup.html" },
    () => {},
  );
  await setImmediate();
  assert.equal(pendingSets.length, 1, "background write should be queued before popup reopens");

  const elements2 = new Map();
  const element2 = id => {
    if (!elements2.has(id)) elements2.set(id, {
      hidden: id === "url-rules-saved", disabled: false, checked: false, value: "", textContent: "",
      classList: { toggle() {} }, dataset: {}, closest: () => element2(id + "-line"),
      replaceChildren() {}, appendChild() {},
      addEventListener(event, handler) { this[event] = handler; },
    });
    return elements2.get(id);
  };
  globalThis.document = {
    getElementById: element2, querySelector: element2, querySelectorAll: () => [],
    head: { append() {} },
    createElement: () => ({ className: "", textContent: "", setAttribute() {}, addEventListener() {}, append() {} }),
  };
  globalThis.window = { addEventListener(event, handler) { this[event] = handler; }, close() {} };
  globalThis.chrome = {
    ...bgChrome,
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    commands: { getAll: cb => cb([]) },
    runtime: {
      id: "ext-popup-destroy",
      getURL: bgChrome.runtime.getURL,
      sendMessage(message, cb) {
        const sender = { id: "ext-popup-destroy", frameId: 0, url: "chrome-extension://ext-popup-destroy/popup.html" };
        bgOnMessage(message, sender, response => cb?.(response));
      },
    },
    tabs: {
      create() {},
      query: (_, callback) => {
        const tabs = [{ id: 1, url: "https://blocked.example.com/path" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: () => ({ ok: true }),
    },
  };
  popupDestroyed = false;
  await import("../popup.js?popup-reopen-waits");
  await setImmediate();
  assert.equal(element2("url-rules-list").value, "", "reopened popup must wait for queued background writes before rendering");

  pendingSets.shift().resolve();
  await setImmediate();
  await setImmediate();
  assert.equal(element2("url-rules-mode").value, "whitelist", "reopened popup must reflect committed mode");
  assert.equal(element2("url-rules-list").value, "alpha.example\nblocked.example.com\nqueued.example",
    "reopened popup must reflect committed rulesText");
  globalThis.window.unload();
});

test("saveUrlRules rolls back failed fields to committed state, suppresses premature saved flashes, and recovers cleanly", async t => {
  const elements = new Map();
  const pendingSets = [];
  const data = {
    "persona.hubUrl": "https://hub.example.com",
    "persona.deviceToken": "tok-1",
    "persona.deviceId": "dev-1",
    "persona.urlRulesList": "alpha.example",
  };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      hidden: id === "url-rules-saved", disabled: false, checked: false, value: "", textContent: "",
      classList: { toggle() {} }, dataset: {}, closest: () => element(id + "-line"),
      replaceChildren() {}, appendChild() {},
      addEventListener(event, handler) { this[event] = handler; },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} },
    createElement: () => ({ className: "", textContent: "", setAttribute() {}, addEventListener() {}, append() {} }),
  };
  globalThis.window = { addEventListener(event, handler) { this[event] = handler; }, close() {} };
  globalThis.chrome = {
    storage: {
      local: {
        get: async () => data,
        set: async patch => {
          await new Promise((resolve, reject) => pendingSets.push({ patch, resolve, reject }));
          Object.assign(data, patch);
        },
        remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
      },
    },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: { getAll: cb => cb([]) },
    tabs: {
      create() {},
      query: (_, callback) => {
        const tabs = [{ id: 1, url: "https://blocked.example.com/path" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: () => ({ ok: true }),
    },
  };
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => {
    globalThis.window?.unload?.();
    delete globalThis.chrome;
    delete globalThis.document;
    delete globalThis.window;
  });

  await import("../popup.js?url-rules-rollback");
  await setImmediate();
  assert.equal(element("url-rules-saved").hidden, true);

  // Two writes in flight: finishing the first must not flash Saved while the second is still pending.
  element("url-rules-mode").value = "whitelist";
  const modePromise = element("url-rules-mode").change();
  const disablePromise = element(popup.urlRuleCurrentSiteBtn.elementId).click();
  assert.equal(pendingSets.length, 2, "both writes must dispatch immediately without waiting on popup continuations");
  pendingSets.shift().resolve();
  await modePromise;
  assert.equal(element("url-rules-saved").hidden, true, "superseded write must not flash saved while newer write is pending");
  pendingSets.shift().resolve();
  await disablePromise;
  assert.equal(data["persona.urlRulesMode"], "blacklist");
  assert.equal(data["persona.urlRulesList"], "alpha.example\nblocked.example.com");
  assert.equal(element("url-rules-saved").hidden, false);

  // Failed mode write must roll back selector so a subsequent rules-text save never displays reversed mode as Saved.
  t.mock.timers.tick(1400);
  assert.equal(element("url-rules-saved").hidden, true);
  element("url-rules-mode").value = "whitelist";
  const failedMode = element("url-rules-mode").change();
  assert.equal(pendingSets.length, 1);
  pendingSets.shift().reject(new Error("quota exceeded"));
  await failedMode;
  assert.equal(element("url-rules-saved").hidden, true, "failed storage write must not flash saved badge");
  assert.equal(element("url-rules-mode").value, "blacklist", "failed mode write must roll back selector to committed mode");
  assert.equal(data["persona.urlRulesMode"], "blacklist");

  element("url-rules-list").value = "alpha.example\nblocked.example.com\ngamma.example";
  element("url-rules-list").input();
  t.mock.timers.tick(350);
  await setImmediate();
  assert.equal(pendingSets.length, 1);
  pendingSets.shift().resolve();
  await setImmediate();
  assert.equal(data["persona.urlRulesMode"], "blacklist");
  assert.equal(element("url-rules-mode").value, "blacklist");
  assert.equal(data["persona.urlRulesList"], "alpha.example\nblocked.example.com\ngamma.example");
  assert.equal(element("url-rules-saved").hidden, false);

  // Failed rules-text write rolls back textarea when no newer edit is pending.
  t.mock.timers.tick(1400);
  element("url-rules-list").value = "transient-fail.example";
  element("url-rules-list").input();
  t.mock.timers.tick(350);
  await setImmediate();
  assert.equal(pendingSets.length, 1);
  pendingSets.shift().reject(new Error("disk full"));
  await setImmediate();
  assert.equal(element("url-rules-list").value, "alpha.example\nblocked.example.com\ngamma.example",
    "failed rulesText write must roll back textarea to last committed value");
  assert.equal(element("url-rules-saved").hidden, true);

  // Typing new text hides an existing Saved badge and suppresses Saved on an earlier in-flight mode write until debounce commits.
  element("url-rules-mode").value = "whitelist";
  const inFlightMode = element("url-rules-mode").change();
  assert.equal(pendingSets.length, 1);
  element("url-rules-list").value = "alpha.example\npending-debounce.example";
  element("url-rules-list").input();
  assert.equal(element("url-rules-saved").hidden, true, "new input must hide Saved badge");
  pendingSets.shift().resolve();
  await inFlightMode;
  assert.equal(element("url-rules-saved").hidden, true, "Saved must stay hidden while debounced text has not been saved");
  t.mock.timers.tick(350);
  await setImmediate();
  assert.equal(pendingSets.length, 1);
  pendingSets.shift().resolve();
  await setImmediate();
  assert.equal(data["persona.urlRulesList"], "alpha.example\npending-debounce.example");
  assert.equal(element("url-rules-saved").hidden, false, "Saved should appear once debounced text commits");
});

test("page-tool toggles cancel picker retries immediately, roll back on failure, and fence post-signout updates", async t => {
  const elements = new Map();
  let pickerSendCount = 0;
  let getAllCalls = 0;
  const pendingWrites = [];
  const data = {
    "persona.hubUrl": "https://hub.example.com",
    "persona.deviceToken": "tok-1",
    "persona.deviceId": "dev-1",
    "persona.annotateEnabled": true,
  };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      hidden: false, disabled: false, checked: false, value: "", textContent: "",
      classList: { toggle() {} }, dataset: {}, closest: () => element(id + "-line"),
      replaceChildren() {}, appendChild() {},
      addEventListener(event, handler) { this[event] = handler; },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} },
    createElement: () => ({ className: "", textContent: "", setAttribute() {}, addEventListener() {}, append() {} }),
  };
  globalThis.window = { addEventListener(event, handler) { this[event] = handler; }, close() {} };
  globalThis.chrome = {
    storage: {
      local: {
        get: async () => data,
        set: async patch => {
          await new Promise((resolve, reject) => pendingWrites.push({ patch, resolve, reject }));
          Object.assign(data, patch);
        },
        remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
      },
    },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: {
      getAll: cb => {
        getAllCalls++;
        cb([]);
      },
    },
    tabs: {
      create() {},
      query: (_, callback) => {
        const tabs = [{ id: 5, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: (_tabId, message, callback) => {
        if (message.type === popup.pickElementBtn.message) {
          pickerSendCount++;
          callback?.(undefined);
          return;
        }
        return { ok: true };
      },
    },
  };
  const origFetch = globalThis.fetch;
  globalThis.fetch = async () => ({ ok: true, status: 200, text: async () => JSON.stringify({ ok: true }) });
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => {
    globalThis.window?.unload?.();
    globalThis.fetch = origFetch;
    delete globalThis.chrome;
    delete globalThis.document;
    delete globalThis.window;
  });

  await import("../popup.js?toggle-rollback-fence");
  await setImmediate();

  // Case 1: Unchecking annotate immediately cancels pending picker retry even before storage resolves.
  element(popup.pickElementBtn.elementId).click();
  assert.equal(pickerSendCount, 1);
  element(popup.toggleAnnotateBtn.elementId).checked = false;
  const annOff = element(popup.toggleAnnotateBtn.elementId).change();
  element(popup.toggleAnnotateBtn.elementId).checked = true;
  const annOn = element(popup.toggleAnnotateBtn.elementId).change();
  t.mock.timers.tick(250);
  assert.equal(pickerSendCount, 1, "toggling annotate off must cancel pending picker retry synchronously");
  while (pendingWrites.length > 0) pendingWrites.shift().resolve();
  await Promise.all([annOff, annOn]);

  // Case 2: Storage failure rolls back checkbox and dependent UI without unhandled rejection.
  element(popup.toggleInPageHotkeys.elementId).checked = true;
  const hotkeysFail = element(popup.toggleInPageHotkeys.elementId).change();
  assert.equal(pendingWrites.length, 1);
  pendingWrites.shift().reject(new Error("storage write failed"));
  await hotkeysFail;
  assert.equal(element(popup.toggleInPageHotkeys.elementId).checked, false, "failed toggle write must roll back checkbox");
  assert.equal(element(".shortcuts-hint").hidden, true, "failed hotkeys write must restore hidden shortcut hint");

  // Case 3: Signing out while a toggle write is in flight fences post-signout UI refreshes.
  const callsBeforeChange = getAllCalls;
  element(popup.toggleInPageHotkeys.elementId).checked = true;
  const hotkeysStale = element(popup.toggleInPageHotkeys.elementId).change();
  const callsAfterChange = getAllCalls;
  assert.ok(callsAfterChange >= callsBeforeChange);
  element(popup.signOutBtn.elementId).click();
  await element(popup.signOutYesBtn.elementId).click();
  assert.equal(element("view-setup").hidden, false);
  pendingWrites.shift().reject(new Error("late failure after signout"));
  await hotkeysStale;
  assert.equal(getAllCalls, callsAfterChange, "stale toggle settlement after sign-out must not re-run refreshShortcutLabel");
});

test("pickElementBtn waits for pending annotate enable write and tolerates content-script settings sync delay", async t => {
  const elements = new Map();
  let pickerSendCount = 0;
  let closeCalls = 0;
  let contentObservedEnabled = false;
  const pendingWrites = [];
  const data = {
    "persona.hubUrl": "https://hub.example.com",
    "persona.deviceToken": "tok-1",
    "persona.deviceId": "dev-1",
    "persona.annotateEnabled": false,
  };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      hidden: false, disabled: false, checked: false, value: "", textContent: "",
      classList: { toggle() {} }, dataset: {}, closest: () => element(id + "-line"),
      replaceChildren() {}, appendChild() {},
      addEventListener(event, handler) { this[event] = handler; },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} },
    createElement: () => ({ className: "", textContent: "", setAttribute() {}, addEventListener() {}, append() {} }),
  };
  globalThis.window = {
    addEventListener(event, handler) { this[event] = handler; },
    close() { closeCalls++; },
  };
  globalThis.chrome = {
    storage: {
      local: {
        get: async () => data,
        set: async patch => {
          await new Promise((resolve, reject) => pendingWrites.push({ patch, resolve, reject }));
          Object.assign(data, patch);
        },
        remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
      },
    },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: { getAll: cb => cb([]) },
    tabs: {
      create() {},
      query: (_, callback) => {
        const tabs = [{ id: 9, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: (_tabId, message, callback) => {
        if (message.type === popup.pickElementBtn.message) {
          pickerSendCount++;
          callback?.(contentObservedEnabled ? { ok: true } : { ok: false, reason: "disabled" });
          return;
        }
        return { ok: true };
      },
    },
  };
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => {
    globalThis.window?.unload?.();
    delete globalThis.chrome;
    delete globalThis.document;
    delete globalThis.window;
  });

  await import("../popup.js?picker-awaits-annotate");
  await setImmediate();
  assert.equal(element(popup.pickElementBtn.elementId).hidden, true);

  // Enable annotate: CTA appears immediately, but clicking it waits for the write to commit.
  element(popup.toggleAnnotateBtn.elementId).checked = true;
  const enableWrite = element(popup.toggleAnnotateBtn.elementId).change();
  assert.equal(element(popup.pickElementBtn.elementId).hidden, false);
  const launch = element(popup.pickElementBtn.elementId).click();
  await setImmediate();
  assert.equal(pickerSendCount, 0, "picker must wait for pending annotate enable write before messaging content.js");

  // Commit the enable write; content.js initially still replies disabled while refreshing settings, then observes true.
  pendingWrites.shift().resolve();
  await enableWrite;
  await launch;
  assert.equal(pickerSendCount, 1);
  assert.equal(element("pick-element-status").hidden, true, "transient disabled reply during sync must not flash error");

  contentObservedEnabled = true;
  t.mock.timers.tick(250);
  assert.equal(pickerSendCount, 2);
  assert.equal(closeCalls, 1, "picker launch should succeed once content.js observes annotateEnabled=true");
});

test("popup startup and async tab/command callbacks are fenced against unload, sign-out, and view switches", async t => {
  // Part A: Unloading while initial readPendingPairing is in flight must not start QR polling.
  {
    const elements = new Map();
    let resolvePendingRead;
    let fetchCalls = 0;
    const data = {
      "persona.hubUrl": "https://hub.example.com",
      "persona.pendingPairing": {
        hubUrl: "https://hub.example.com",
        hubName: "Example Hub",
        id: "req-unload",
        secret: "sec-unload",
        qr: null,
        expiresAt: "2099-01-01T00:00:00Z",
      },
    };
    const element = id => {
      if (!elements.has(id)) elements.set(id, {
        hidden: true, disabled: false, checked: false, value: "", textContent: "",
        classList: { toggle() {} }, dataset: {}, closest: () => element(id + "-line"),
        replaceChildren() {}, appendChild() {}, focus() {},
        addEventListener(event, handler) { this[event] = handler; },
      });
      return elements.get(id);
    };
    globalThis.document = {
      getElementById: element, querySelector: element, querySelectorAll: () => [],
      head: { append() {} },
      createElement: () => ({ className: "", textContent: "", setAttribute() {}, addEventListener() {}, append() {} }),
    };
    globalThis.window = { addEventListener(event, handler) { this[event] = handler; }, close() {} };
    let getCount = 0;
    globalThis.chrome = {
      storage: {
        local: {
          get: async () => {
            getCount++;
            if (getCount === 2) {
              return await new Promise(resolve => { resolvePendingRead = () => resolve(data); });
            }
            return data;
          },
          set: async patch => Object.assign(data, patch),
          remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
        },
      },
      i18n: { getUILanguage: () => "en", getMessage: key => key },
      runtime: {},
      commands: { getAll: cb => cb([]) },
      tabs: { create() {}, query: () => Promise.resolve([]), sendMessage: () => ({ ok: true }) },
    };
    const origFetch = globalThis.fetch;
    globalThis.fetch = async () => {
      fetchCalls++;
      return { ok: true, status: 200, text: async () => JSON.stringify({ state: "pending" }) };
    };
    t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
    try {
      await import("../popup.js?unload-bootstrap");
      await setImmediate();
      assert.ok(resolvePendingRead, "expected readPendingPairing to be awaiting");
      globalThis.window.unload();
      resolvePendingRead();
      await setImmediate();
      await setImmediate();
      assert.equal(fetchCalls, 0, "unloaded popup must not start pollOnce when readPendingPairing resolves late");
      assert.equal(element("view-qr").hidden, true, "unloaded popup must not render QR view after unload");
    } finally {
      globalThis.fetch = origFetch;
      delete globalThis.chrome;
      delete globalThis.document;
      delete globalThis.window;
    }
  }

  // Part B: Late tabs.query / commands.getAll callbacks must not mutate controls after sign-out.
  {
    const elements = new Map();
    const tabCallbacks = [];
    const commandCallbacks = [];
    const data = {
      "persona.hubUrl": "https://hub.example.com",
      "persona.deviceToken": "tok-1",
      "persona.deviceId": "dev-1",
      "persona.inPageHotkeys": true,
    };
    const element = id => {
      if (!elements.has(id)) elements.set(id, {
        hidden: false, disabled: false, checked: false, value: "", textContent: "",
        classList: { toggle() {} }, dataset: {}, closest: () => element(id + "-line"),
        replaceChildren() {}, appendChild() {}, focus() {},
        addEventListener(event, handler) { this[event] = handler; },
      });
      return elements.get(id);
    };
    globalThis.document = {
      getElementById: element, querySelector: element, querySelectorAll: () => [],
      head: { append() {} },
      createElement: () => ({ className: "", textContent: "", setAttribute() {}, addEventListener() {}, append() {} }),
    };
    globalThis.window = { addEventListener(event, handler) { this[event] = handler; }, close() {} };
    globalThis.chrome = {
      storage: {
        local: {
          get: async () => data,
          set: async patch => Object.assign(data, patch),
          remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
        },
      },
      i18n: { getUILanguage: () => "en", getMessage: key => key },
      runtime: {},
      commands: { getAll: cb => commandCallbacks.push(cb) },
      tabs: {
        create() {},
        query: (_, callback) => {
          if (callback) {
            tabCallbacks.push(callback);
            return;
          }
          return Promise.resolve([{ id: 1, url: "https://article.example.com/" }]);
        },
        sendMessage: () => ({ ok: true }),
      },
    };
    const origFetch = globalThis.fetch;
    globalThis.fetch = async () => ({ ok: true, status: 200, text: async () => JSON.stringify({ ok: true }) });
    t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
    try {
      await import("../popup.js?fenced-callbacks");
      await setImmediate();
      assert.equal(tabCallbacks.length, 1);
      assert.equal(commandCallbacks.length, 1);
      const staleConnectedTabCb = tabCallbacks.shift();
      const staleCommandsCb = commandCallbacks.shift();

      element(popup.signOutBtn.elementId).click();
      await element(popup.signOutYesBtn.elementId).click();
      assert.equal(element("view-setup").hidden, false);
      const labelBefore = element(shortcuts.toggle.label).textContent;

      staleConnectedTabCb([{ id: 1, url: "https://stale.example.com/" }]);
      staleCommandsCb([{ name: shortcuts.toggle.command, shortcut: "Ctrl+Alt+Z" }]);
      assert.equal(element(popup.urlRuleCurrentSiteBtn.elementId).hidden, true);
      assert.equal(element(popup.urlRuleCurrentSiteBtn.elementId).dataset.host, "");
      assert.equal(element(shortcuts.toggle.label).textContent, labelBefore);
      globalThis.window.unload();
    } finally {
      globalThis.fetch = origFetch;
      delete globalThis.chrome;
      delete globalThis.document;
      delete globalThis.window;
    }
  }

  // Part C: Stale prefillFromActivePersonaTab callback must not overwrite hubUrlInput after auth flow starts.
  {
    const elements = new Map();
    const tabCallbacks = [];
    const data = {};
    let resolveHealth;
    const element = id => {
      if (!elements.has(id)) elements.set(id, {
        hidden: false, disabled: false, checked: false, value: "", textContent: "",
        classList: { toggle() {} }, dataset: {}, closest: () => element(id + "-line"),
        replaceChildren() {}, appendChild() {}, focus() {},
        addEventListener(event, handler) { this[event] = handler; },
      });
      return elements.get(id);
    };
    globalThis.document = {
      getElementById: element, querySelector: element, querySelectorAll: () => [],
      head: { append() {} },
      createElement: () => ({ className: "", textContent: "", setAttribute() {}, addEventListener() {}, append() {} }),
    };
    globalThis.window = { addEventListener(event, handler) { this[event] = handler; }, close() {} };
    globalThis.chrome = {
      storage: {
        local: {
          get: async () => data,
          set: async patch => Object.assign(data, patch),
          remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
        },
      },
      i18n: { getUILanguage: () => "en", getMessage: key => key },
      runtime: {},
      commands: { getAll: cb => cb([]) },
      tabs: {
        create() {},
        query: (_, callback) => {
          if (callback) tabCallbacks.push(callback);
          return Promise.resolve([]);
        },
        sendMessage: () => ({ ok: true }),
      },
    };
    const origFetch = globalThis.fetch;
    globalThis.fetch = async () => await new Promise(resolve => { resolveHealth = resolve; });
    t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
    try {
      await import("../popup.js?fenced-prefill");
      await setImmediate();
      await setImmediate();
      assert.equal(tabCallbacks.length, 1);
      const stalePrefillCb = tabCallbacks.shift();

      element("hub-url-input").value = "https://chosen.example.com";
      element(popup.connectForm.elementId).submit({ preventDefault() {} });
      element("hub-url-input").value = "";

      stalePrefillCb([{ id: 2, title: "Persona", url: "https://wrong-tab.example.com/chat" }]);
      assert.equal(element("hub-url-input").value, "");
      resolveHealth?.({ ok: false, status: 503, text: async () => JSON.stringify({ error: "offline" }) });
      await setImmediate();
      globalThis.window.unload();
    } finally {
      globalThis.fetch = origFetch;
      delete globalThis.chrome;
      delete globalThis.document;
      delete globalThis.window;
    }
  }
});

test("seeded state-machine: background-serialized URL-rules and toggle writes converge UI with storage across failures and popup destruction", async t => {
  const nextRand = state => {
    state.s = (state.s * 1664525 + 1013904223) >>> 0;
    return state.s / 0x100000000;
  };
  const origFetch = globalThis.fetch;
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => {
    globalThis.fetch = origFetch;
    delete globalThis.chrome;
    delete globalThis.document;
    delete globalThis.window;
  });

  for (let seed = 0; seed < 24; seed++) {
    const rng = { s: seed + 701 };
    const elements = new Map();
    const pendingByChannel = new Map();
    const inFlightByChannel = new Map();
    const maxConcurrentByChannel = new Map();
    const data = {
      "persona.hubUrl": "https://hub.example.com",
      "persona.deviceToken": "tok-seed",
      "persona.deviceId": `dev-${seed}`,
      "persona.urlRulesList": "init.example",
      "persona.urlRulesMode": "blacklist",
    };
    const channelFor = patch => {
      if (Object.hasOwn(patch, "persona.urlRulesList") || Object.hasOwn(patch, "persona.urlRulesMode")) return "urlRules";
      return Object.keys(patch).sort().join(",");
    };
    const bgEvent = () => ({ addListener(fn) { this.fire = fn; } });
    const bgChrome = {
      storage: {
        local: {
          get: async () => ({ ...data }),
          set: async patch => {
            const ch = channelFor(patch);
            const c = (inFlightByChannel.get(ch) || 0) + 1;
            inFlightByChannel.set(ch, c);
            maxConcurrentByChannel.set(ch, Math.max(maxConcurrentByChannel.get(ch) || 0, c));
            try {
              await new Promise((resolve, reject) => {
                if (!pendingByChannel.has(ch)) pendingByChannel.set(ch, []);
                pendingByChannel.get(ch).push({ resolve, reject });
              });
              Object.assign(data, patch);
            } finally {
              inFlightByChannel.set(ch, (inFlightByChannel.get(ch) || 1) - 1);
            }
          },
          remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
        },
        onChanged: bgEvent(),
      },
      runtime: {
        id: `ext-seed-${seed}`,
        getURL: path => `chrome-extension://ext-seed-${seed}/${path}`,
        onInstalled: bgEvent(),
        onStartup: bgEvent(),
        onMessage: bgEvent(),
      },
      contextMenus: { removeAll(cb) { cb?.(); }, create() {}, onClicked: bgEvent() },
      commands: { onCommand: bgEvent() },
      tabs: { async query() { return []; }, sendMessage() {} },
    };
    globalThis.chrome = bgChrome;
    await import(`../background.js?seeded-bg-${seed}`);
    const bgOnMessage = bgChrome.runtime.onMessage.fire;

    const element = id => {
      if (!elements.has(id)) elements.set(id, {
        hidden: id === "url-rules-saved", disabled: false, checked: false, value: "", textContent: "",
        classList: { toggle() {} }, dataset: {}, closest: () => element(id + "-line"),
        replaceChildren() {}, appendChild() {},
        addEventListener(event, handler) { this[event] = handler; },
      });
      return elements.get(id);
    };
    globalThis.document = {
      getElementById: element, querySelector: element, querySelectorAll: () => [],
      head: { append() {} },
      createElement: () => ({ className: "", textContent: "", setAttribute() {}, addEventListener() {}, append() {} }),
    };
    globalThis.window = { addEventListener(event, handler) { this[event] = handler; }, close() {} };
    globalThis.chrome = {
      ...bgChrome,
      i18n: { getUILanguage: () => "en", getMessage: key => key },
      commands: { getAll: cb => cb([]) },
      runtime: {
        id: bgChrome.runtime.id,
        getURL: bgChrome.runtime.getURL,
        sendMessage(message, cb) {
          const sender = { id: bgChrome.runtime.id, frameId: 0, url: bgChrome.runtime.getURL("popup.html") };
          bgOnMessage(message, sender, response => cb?.(response));
        },
      },
      tabs: {
        create() {},
        query: (_, callback) => {
          const tabs = [{ id: 1, url: "https://site.example.com/" }];
          return callback ? callback(tabs) : Promise.resolve(tabs);
        },
        sendMessage: () => ({ ok: true }),
      },
    };
    globalThis.fetch = async () => ({ ok: true, status: 200, text: async () => JSON.stringify({ ok: true }) });
    t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));

    await import(`../popup.js?seeded-writes-${seed}`);
    await setImmediate();

    const ops = [];
    for (let step = 0; step < 22; step++) {
      const r = nextRand(rng);
      if (r < 0.20) {
        element("url-rules-mode").value = nextRand(rng) < 0.5 ? "whitelist" : "blacklist";
        ops.push(element("url-rules-mode").change());
      } else if (r < 0.35) {
        ops.push(element(popup.urlRuleCurrentSiteBtn.elementId).click());
      } else if (r < 0.50) {
        element(popup.toggleSelectionBtn.elementId).checked = !element(popup.toggleSelectionBtn.elementId).checked;
        ops.push(element(popup.toggleSelectionBtn.elementId).change());
      } else if (r < 0.65) {
        element(popup.toggleInPageHotkeys.elementId).checked = !element(popup.toggleInPageHotkeys.elementId).checked;
        ops.push(element(popup.toggleInPageHotkeys.elementId).change());
      } else {
        const channels = [...pendingByChannel.entries()].filter(([, q]) => q.length > 0);
        if (channels.length > 0) {
          const [, q] = channels[Math.floor(nextRand(rng) * channels.length)];
          const item = q.shift();
          if (nextRand(rng) < 0.2) item.reject(new Error("transient write fail"));
          else item.resolve();
        }
      }
      await setImmediate();
      for (const [ch, maxC] of maxConcurrentByChannel.entries()) {
        assert.ok(maxC <= 1, `seed=${seed} step=${step} channel=${ch}: concurrent writes exceeded 1`);
      }
    }

    // Drain remaining queued writes cleanly with success so final writes converge.
    let progress = true;
    while (progress) {
      progress = false;
      for (const q of pendingByChannel.values()) {
        while (q.length > 0) {
          progress = true;
          q.shift().resolve();
        }
      }
      await setImmediate();
    }
    await Promise.all(ops);

    assert.equal(data["persona.urlRulesMode"], element("url-rules-mode").value,
      `seed=${seed}: urlRulesMode UI diverged from storage`);
    assert.equal(data["persona.urlRulesList"], element("url-rules-list").value,
      `seed=${seed}: urlRulesList UI diverged from storage`);
    assert.equal(Boolean(data["persona.showSelectionButton"]), element(popup.toggleSelectionBtn.elementId).checked,
      `seed=${seed}: toggleSelectionBtn UI diverged from storage`);
    assert.equal(Boolean(data["persona.inPageHotkeys"]), element(popup.toggleInPageHotkeys.elementId).checked,
      `seed=${seed}: toggleInPageHotkeys UI diverged from storage`);
    assert.equal(element(".shortcuts-hint").hidden, !element(popup.toggleInPageHotkeys.elementId).checked,
      `seed=${seed}: shortcuts hint visibility diverged from toggleInPageHotkeys`);
    globalThis.window.unload();
  }
});

test("qrRefreshBtn surfaces refresh failures on view-qr, clears stale QR/pairing state, and prevents overlapping refreshes", async t => {
  const elements = new Map();
  let healthCalls = 0;
  let resolveHealth;
  const data = {
    "persona.hubUrl": "https://hub.example.com",
    "persona.pendingPairing": {
      hubUrl: "https://hub.example.com",
      hubName: "Example Hub",
      id: "req-stale",
      secret: "sec-stale",
      qr: { rows: ["10", "01"] },
      expiresAt: "2099-01-01T00:00:00Z",
    },
  };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      hidden: false,
      disabled: false,
      value: "",
      textContent: "",
      innerHTML: "",
      classList: { toggle() {} },
      dataset: {},
      closest: () => element(id + "-line"),
      replaceChildren() {},
      appendChild() {},
      focus() {},
      addEventListener(event, handler) { this[event] = handler; },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} },
    createElement: () => ({
      className: "", textContent: "",
      setAttribute() {}, addEventListener() {}, append() {},
    }),
  };
  globalThis.window = {
    addEventListener(event, handler) { this[event] = handler; },
    close() {},
  };
  globalThis.chrome = {
    storage: {
      local: {
        get: async () => data,
        set: async patch => Object.assign(data, patch),
        remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
      },
    },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: { getAll: cb => cb([]) },
    tabs: {
      create() {},
      query: (_, callback) => {
        const tabs = [{ id: 1, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: () => ({ ok: true }),
    },
  };
  const origFetch = globalThis.fetch;
  globalThis.fetch = async url => {
    const u = String(url);
    if (u.endsWith("/poll")) {
      return { ok: true, status: 200, text: async () => JSON.stringify({ state: "pending" }) };
    }
    if (u.endsWith("/health")) {
      healthCalls++;
      return await new Promise(resolve => { resolveHealth = resolve; });
    }
    return { ok: true, status: 200, text: async () => JSON.stringify({ ok: true }) };
  };
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => {
    globalThis.window?.unload?.();
    globalThis.fetch = origFetch;
    delete globalThis.chrome;
    delete globalThis.document;
    delete globalThis.window;
  });

  await import("../popup.js?qr-refresh-errors");
  await setImmediate();
  await setImmediate();
  assert.equal(element("view-qr").hidden, false);
  assert.equal(element("qr-box").hidden, false);
  assert.equal(element("qr-error").hidden, true);

  // Rapid double-click on New code must disable the button and send only one health check.
  element(popup.qrRefreshBtn.elementId).click();
  assert.equal(element(popup.qrRefreshBtn.elementId).disabled, true, "qrRefreshBtn must disable while refresh is in flight");
  assert.equal(element("qr-box").hidden, true, "stale QR code must hide once refresh stops polling it");
  element(popup.qrRefreshBtn.elementId).click();
  await setImmediate();
  assert.equal(healthCalls, 1, "rapid double-click on qrRefreshBtn must not start overlapping refreshes");

  // Hub outage during refresh must show the error on visible #view-qr, clear pendingPairing, and re-enable retry.
  resolveHealth({ ok: false, status: 503, text: async () => JSON.stringify({ error: "Hub restarting" }) });
  await setImmediate();
  await setImmediate();
  assert.equal(element("view-qr").hidden, false, "popup must remain on view-qr on refresh failure");
  assert.equal(element("view-setup").hidden, true);
  assert.equal(element("qr-error").hidden, false, "refresh error must be visible in qr-error");
  assert.equal(element("qr-error").textContent, "Hub restarting");
  assert.equal(element("setup-error").textContent, "", "refresh error must not be hidden inside setup-error");
  assert.equal(element("qr-box").hidden, true);
  assert.equal(element("qr-web-auth-btn").hidden, true);
  assert.equal(element("confirm-form").hidden, true);
  assert.equal(element("qr-status").textContent, "");
  assert.equal(data["persona.pendingPairing"], undefined, "stale pending pairing must be cleared when refresh fails");
  assert.equal(element(popup.qrRefreshBtn.elementId).disabled, false, "qrRefreshBtn must re-enable after failure");

  // Retry when hub reports no QR login support must also surface on #view-qr.
  element(popup.qrRefreshBtn.elementId).click();
  await setImmediate();
  assert.equal(healthCalls, 2);
  resolveHealth({ ok: true, status: 200, text: async () => JSON.stringify({ ok: true, hub_name: "Old Hub", features: [] }) });
  await setImmediate();
  await setImmediate();
  assert.equal(element("view-qr").hidden, false);
  assert.equal(element("qr-error").hidden, false);
  assert.equal(element("qr-error").textContent, "popupErrorNoQrSupport");
  assert.equal(element(popup.qrRefreshBtn.elementId).disabled, false);

  // Leaving view-qr via Back while a refresh is in flight must re-enable qrRefreshBtn for future visits.
  element(popup.qrRefreshBtn.elementId).click();
  assert.equal(element(popup.qrRefreshBtn.elementId).disabled, true);
  await element(popup.qrBackBtn.elementId).click();
  assert.equal(element("view-setup").hidden, false);
  assert.equal(element(popup.qrRefreshBtn.elementId).disabled, false);
});

test("confirmForm blocks duplicate concurrent submits, keeps confirmBtn disabled while typing mid-flight, and validates length on error", async t => {
  const elements = new Map();
  let confirmCalls = 0;
  let resolveConfirm;
  const data = {
    "persona.hubUrl": "https://hub.example.com",
    "persona.pendingPairing": {
      hubUrl: "https://hub.example.com",
      hubName: "Example Hub",
      id: "req-confirm",
      secret: "sec-confirm",
      qr: null,
      expiresAt: "2099-01-01T00:00:00Z",
    },
  };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      hidden: false, disabled: false, value: "", textContent: "",
      classList: { toggle() {} }, dataset: {}, closest: () => element(id + "-line"),
      replaceChildren() {}, appendChild() {}, focus() {},
      addEventListener(event, handler) { this[event] = handler; },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} },
    createElement: () => ({ className: "", textContent: "", setAttribute() {}, addEventListener() {}, append() {} }),
  };
  globalThis.window = { addEventListener(event, handler) { this[event] = handler; }, close() {} };
  globalThis.chrome = {
    storage: {
      local: {
        get: async () => data,
        set: async patch => Object.assign(data, patch),
        remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
      },
    },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: { getAll: cb => cb([]) },
    tabs: {
      create() {},
      query: (_, callback) => {
        const tabs = [{ id: 1, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: () => ({ ok: true }),
    },
  };
  const origFetch = globalThis.fetch;
  globalThis.fetch = async url => {
    const u = String(url);
    if (u.endsWith("/poll")) return { ok: true, status: 200, text: async () => JSON.stringify({ state: "confirm" }) };
    if (u.endsWith("/confirm")) {
      confirmCalls++;
      return await new Promise(resolve => { resolveConfirm = resolve; });
    }
    return { ok: true, status: 200, text: async () => JSON.stringify({ ok: true }) };
  };
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => {
    globalThis.window?.unload?.();
    globalThis.fetch = origFetch;
    delete globalThis.chrome;
    delete globalThis.document;
    delete globalThis.window;
  });

  await import("../popup.js?confirm-in-flight");
  await setImmediate();
  await setImmediate();
  assert.equal(element("confirm-form").hidden, false);

  element("confirm-number").value = "42";
  element("confirm-number").input();
  assert.equal(element("confirm-btn").disabled, false);

  // Submit twice rapidly (e.g. pressing Enter twice) -> only one confirm request.
  const first = element(popup.confirmForm.elementId).submit({ preventDefault() {} });
  assert.equal(element("confirm-btn").disabled, true);
  const second = element(popup.confirmForm.elementId).submit({ preventDefault() {} });
  await setImmediate();
  assert.equal(confirmCalls, 1, "duplicate submit while confirm is in flight must be ignored");
  await second;

  // Editing confirm-number to another 2-digit value while in flight must keep confirmBtn disabled.
  element("confirm-number").value = "43";
  element("confirm-number").input();
  assert.equal(element("confirm-btn").disabled, true, "typing while confirming must not re-enable confirmBtn");

  // Erasing down to 1 digit before the request fails must keep confirmBtn disabled after failure.
  element("confirm-number").value = "4";
  element("confirm-number").input();
  resolveConfirm({ ok: false, status: 400, text: async () => JSON.stringify({ error: "wrong number" }) });
  await first;
  assert.equal(element("qr-error").hidden, false);
  assert.equal(element("confirm-btn").disabled, true, "confirmBtn must stay disabled after error when input has < 2 digits");

  // Completing 2 digits re-enables confirmBtn and allows retrying.
  element("confirm-number").value = "44";
  element("confirm-number").input();
  assert.equal(element("confirm-btn").disabled, false);
  const retry = element(popup.confirmForm.elementId).submit({ preventDefault() {} });
  assert.equal(confirmCalls, 2);
  resolveConfirm({ ok: true, status: 200, text: async () => JSON.stringify({ state: "approved", token: "tok-2", id: "dev-2" }) });
  await retry;
  await setImmediate();
  assert.equal(element("view-connected").hidden, false);
});

test("commentForm fences stale replies after sign-out and deduplicates concurrent submits", async t => {
  const elements = new Map();
  let sendCount = 0;
  let resolveSend;
  let closeCalls = 0;
  const data = {
    "persona.hubUrl": "https://hub.example.com",
    "persona.deviceToken": "tok-1",
    "persona.deviceId": "dev-1",
  };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      hidden: false, disabled: false, checked: false, value: "", textContent: "",
      classList: { toggle() {} }, dataset: {}, closest: () => element(id + "-line"),
      replaceChildren() {}, appendChild() {}, focus() {},
      addEventListener(event, handler) { this[event] = handler; },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} },
    createElement: () => ({ className: "", textContent: "", setAttribute() {}, addEventListener() {}, append() {} }),
  };
  globalThis.window = {
    addEventListener(event, handler) { this[event] = handler; },
    close() { closeCalls++; },
  };
  globalThis.chrome = {
    storage: {
      local: {
        get: async () => data,
        set: async patch => Object.assign(data, patch),
        remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
      },
    },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: { getAll: cb => cb([]) },
    tabs: {
      create() {},
      query: (_, callback) => {
        const tabs = [{ id: 1, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: (_tabId, message) => {
        if (message.type === popup.commentForm.message) {
          sendCount++;
          return new Promise(resolve => { resolveSend = resolve; });
        }
        return { ok: true };
      },
    },
  };
  const origFetch = globalThis.fetch;
  globalThis.fetch = async () => ({ ok: true, status: 200, text: async () => JSON.stringify({ ok: true }) });
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
  t.after(() => {
    globalThis.window?.unload?.();
    globalThis.fetch = origFetch;
    delete globalThis.chrome;
    delete globalThis.document;
    delete globalThis.window;
  });

  await import("../popup.js?comment-fence");
  await setImmediate();

  const first = element(popup.commentForm.elementId).submit({ preventDefault() {} });
  await setImmediate();
  const duplicate = element(popup.commentForm.elementId).submit({ preventDefault() {} });
  await setImmediate();
  assert.equal(sendCount, 1, "concurrent commentForm submit must not send duplicate messages");
  await duplicate;

  // Sign out while sendMessage is still pending.
  element(popup.signOutBtn.elementId).click();
  await element(popup.signOutYesBtn.elementId).click();
  assert.equal(element("view-setup").hidden, false);

  // Stale ok reply after sign-out must not close the setup popup.
  resolveSend({ ok: true });
  await first;
  assert.equal(closeCalls, 0, "stale commentForm reply after sign-out must not close popup");
  assert.equal(element("comment-selection-error").hidden, true);
});

test("seeded state-machine: confirmForm input, submit, flow reset, and settlement interleavings preserve single-flight and button invariants", async t => {
  const nextRand = state => {
    state.s = (state.s * 1664525 + 1013904223) >>> 0;
    return state.s / 0x100000000;
  };
  const origFetch = globalThis.fetch;
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => {
    globalThis.fetch = origFetch;
    delete globalThis.chrome;
    delete globalThis.document;
    delete globalThis.window;
  });

  for (let seed = 0; seed < 24; seed++) {
    const rng = { s: seed + 101 };
    const elements = new Map();
    const pendingConfirms = [];
    const inFlightByChallenge = new Map();
    let maxConcurrentPerChallenge = 0;
    let reqCounter = 0;
    const data = {
      "persona.hubUrl": "https://hub.example.com",
      "persona.pendingPairing": {
        hubUrl: "https://hub.example.com",
        hubName: "Example Hub",
        id: `req-${seed}-0`,
        secret: `sec-${seed}-0`,
        qr: null,
        expiresAt: "2099-01-01T00:00:00Z",
      },
    };
    const element = id => {
      if (!elements.has(id)) elements.set(id, {
        hidden: false, disabled: false, value: "", textContent: "", innerHTML: "",
        classList: { toggle() {} }, dataset: {}, closest: () => element(id + "-line"),
        replaceChildren() {}, appendChild() {}, focus() {},
        addEventListener(event, handler) { this[event] = handler; },
      });
      return elements.get(id);
    };
    globalThis.document = {
      getElementById: element, querySelector: element, querySelectorAll: () => [],
      head: { append() {} },
      createElement: () => ({ className: "", textContent: "", setAttribute() {}, addEventListener() {}, append() {} }),
    };
    globalThis.window = { addEventListener(event, handler) { this[event] = handler; }, close() {} };
    globalThis.chrome = {
      storage: {
        local: {
          get: async () => data,
          set: async patch => Object.assign(data, patch),
          remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
        },
      },
      i18n: { getUILanguage: () => "en", getMessage: key => key },
      runtime: {},
      commands: { getAll: cb => cb([]) },
      tabs: {
        create() {},
        query: (_, callback) => {
          const tabs = [{ id: 1, url: "https://article.example.com/" }];
          return callback ? callback(tabs) : Promise.resolve(tabs);
        },
        sendMessage: () => ({ ok: true }),
      },
    };
    globalThis.fetch = async (url, init) => {
      const u = String(url);
      if (u.endsWith("/health")) {
        return { ok: true, status: 200, text: async () => JSON.stringify({ ok: true, hub_name: "Example Hub", features: ["browser_qr_login"] }) };
      }
      if (u.endsWith("/start")) {
        const idx = ++reqCounter;
        return { ok: true, status: 200, text: async () => JSON.stringify({ id: `req-${seed}-${idx}`, secret: `sec-${seed}-${idx}`, expires_at: "2099-01-01T00:00:00Z" }) };
      }
      if (u.endsWith("/poll")) {
        return { ok: true, status: 200, text: async () => JSON.stringify({ state: "confirm" }) };
      }
      if (u.endsWith("/confirm")) {
        const body = JSON.parse(String(init?.body || "{}"));
        const key = String(body.id || "");
        const count = (inFlightByChallenge.get(key) || 0) + 1;
        inFlightByChallenge.set(key, count);
        maxConcurrentPerChallenge = Math.max(maxConcurrentPerChallenge, count);
        return await new Promise(resolve => {
          pendingConfirms.push(outcome => {
            inFlightByChallenge.set(key, (inFlightByChallenge.get(key) || 1) - 1);
            if (outcome === "bad") {
              resolve({ ok: false, status: 400, text: async () => JSON.stringify({ error: "wrong number" }) });
            } else if (outcome === "expired") {
              resolve({ ok: false, status: 410, text: async () => JSON.stringify({ error: "expired" }) });
            } else {
              resolve({ ok: true, status: 200, text: async () => JSON.stringify({ state: "confirm" }) });
            }
          });
        });
      }
      return { ok: true, status: 200, text: async () => JSON.stringify({ ok: true }) };
    };
    t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));

    await import(`../popup.js?seeded-confirm-${seed}`);
    await setImmediate();
    await setImmediate();

    const submits = [];
    for (let step = 0; step < 20; step++) {
      const r = nextRand(rng);
      if (r < 0.28) {
        const vals = ["", "5", "42", "99"];
        element("confirm-number").value = vals[Math.floor(nextRand(rng) * vals.length)];
        element("confirm-number").input();
      } else if (r < 0.56) {
        submits.push(element(popup.confirmForm.elementId).submit({ preventDefault() {} }));
      } else if (r < 0.78 && pendingConfirms.length > 0) {
        const idx = Math.floor(nextRand(rng) * pendingConfirms.length);
        const [finish] = pendingConfirms.splice(idx, 1);
        const outcomes = ["bad", "retry", "expired"];
        finish(outcomes[Math.floor(nextRand(rng) * outcomes.length)]);
      } else if (r < 0.90) {
        element(popup.qrRefreshBtn.elementId).click();
        await setImmediate();
        await setImmediate();
        t.mock.timers.tick(1500);
      } else {
        t.mock.timers.tick(1500);
      }
      await setImmediate();
      await setImmediate();

      assert.ok(maxConcurrentPerChallenge <= 1,
        `seed=${seed} step=${step}: concurrent confirms for the same challenge exceeded 1`);
      if (!element("confirm-form").hidden && element("confirm-number").value.length !== 2) {
        assert.equal(element("confirm-btn").disabled, true,
          `seed=${seed} step=${step}: confirmBtn must never be enabled with <2 digits`);
      }
    }

    while (pendingConfirms.length > 0) pendingConfirms.shift()("bad");
    await Promise.all(submits);
    await setImmediate();
    if (!element("confirm-form").hidden) {
      assert.equal(element("confirm-btn").disabled, element("confirm-number").value.length !== 2,
        `seed=${seed}: confirmBtn must match digit validity after all requests settle`);
    }
    globalThis.window.unload();
  }
});
