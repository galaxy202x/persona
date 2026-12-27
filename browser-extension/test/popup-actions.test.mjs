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
