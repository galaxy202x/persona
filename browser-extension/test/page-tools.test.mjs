import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { readState } from "../lib/storage.js";

const read = path => readFileSync(new URL("../" + path, import.meta.url), "utf8");
const scripts = JSON.parse(read("manifest.json")).content_scripts[0].js;

// Run the actual classic scripts in manifest order. Record page interactions
// at the DOM boundary, without depending on the layout of either shadow tree.
async function page(data = {}, getSettings = readState) {
  const handlers = new Map(), messages = [], requests = [];
  const listeners = {
    addEventListener(type, fn) {
      if (!handlers.has(type)) handlers.set(type, new Set());
      handlers.get(type).add(fn);
    },
    removeEventListener(type, fn) { handlers.get(type)?.delete(fn); },
  };
  const fire = (type, event) => handlers.get(type)?.forEach(fn => fn(event));
  const area = { get: async () => data };
  const hosts = new Set();
  const document = {
    ...listeners,
    documentElement: {
      appendChild(el) { hosts.add(el); },
      contains(el) { return hosts.has(el); },
    },
    querySelectorAll() { return []; },
    querySelector() { return null; },
    createElement() {
      return {
        ownerDocument: document,
        style: {},
        addEventListener() {}, setAttribute() {}, append() {}, appendChild() {},
        querySelector() { return null; },
        attachShadow() { return document.createElement(); },
        remove() { hosts.delete(this); },
      };
    },
  };
  let changed, selectionReads = 0;
  const world = vm.createContext({
    ...listeners, document, URL, location: { href: "https://article.example.com/" },
    getSelection() { selectionReads++; return null; },
    clearTimeout() {}, setTimeout(fn) { fn(); },
    chrome: {
      runtime: {
        id: "test",
        onMessage: { addListener(fn) { messages.push(fn); } },
        sendMessage({ type }, callback) {
          requests.push(type);
          if (type === "persona.getSettings") return getSettings(area).then(callback);
          if (type === "persona.getCommandBindings") callback({ ok: true, commands: [] });
        },
      },
      storage: { onChanged: { addListener(fn) { changed = fn; } } },
    },
  });
  world.window = world;
  for (const path of scripts) vm.runInContext(read(path), world, { filename: path });
  await new Promise(setImmediate);
  return {
    hosts, requests, runtime: world.chrome.runtime,
    message(type) {
      let result;
      for (const listener of messages) listener({ type }, { id: "test" }, res => { result = res; });
      return result;
    },
    async set(key, value) {
      if (value === undefined) delete data[key];
      else data[key] = value;
      changed({ [key]: { newValue: value } }, "local");
      await new Promise(setImmediate);
    },
    select() {
      const before = selectionReads;
      fire("mouseup", { composedPath: () => [] });
      return selectionReads > before;
    },
    key(key) {
      let intercepted = false;
      fire("keydown", {
        isTrusted: true, key, ctrlKey: true, shiftKey: true,
        preventDefault() { intercepted = true; }, stopPropagation() {},
      });
      return intercepted;
    },
  };
}

test("a clean page leaves text and shortcuts alone but accepts an explicit popup request", async () => {
  const p = await page();
  assert.equal(p.select(), false);
  assert.equal(p.key("e"), false);
  assert.equal(p.key("p"), false);
  assert.equal(p.message("persona.startAnnotationFromPopup").reason, "disabled");
  assert.equal(p.message("persona.openPopover").ok, false);
  assert.equal(p.message("persona.commentSelection").reason, "no-selection");
  assert.equal(p.hosts.size, 0);
  assert.deepEqual(p.requests, ["persona.getSettings"]);
});

test("selection, menu and shortcuts opt in independently and reset on removal", async () => {
  const p = await page({ "persona.showSelectionButton": true });
  assert.equal(p.select(), true);
  await p.set("persona.showSelectionButton", undefined);
  assert.equal(p.select(), false);
  await p.set("persona.contextMenusEnabled", true);
  assert.equal(p.message("persona.openPopover").reason, "no-selection");
  assert.equal(p.select(), false);
  await p.set("persona.inPageHotkeys", true);
  assert.equal(p.key("p"), true);
  assert.ok(p.requests.includes("persona.toggleEnabled"));
  assert.equal(p.key("e"), false);
  await p.set("persona.inPageHotkeys", undefined);
  assert.equal(p.key("p"), false);
  assert.equal(p.hosts.size, 0);
});

test("a stale tab handles a rejected toggle without changing the selection preference", async () => {
  const p = await page({ "persona.inPageHotkeys": true });
  p.runtime.sendMessage = () => Promise.reject(new Error("Extension context invalidated"));
  assert.equal(p.key("p"), true);
  await new Promise(setImmediate);
  assert.equal(p.select(), false);
});

test("picker requires its own opt-in, stops on removal and obeys site rules", async () => {
  const p = await page({ "persona.annotateEnabled": true });
  assert.equal(p.message("persona.startAnnotation").ok, false);
  assert.equal(p.message("persona.startAnnotationFromPopup").ok, true);
  assert.equal([...p.hosts][0].id, "persona-annotation-host");
  await p.set("persona.annotateEnabled", undefined);
  assert.equal(p.hosts.size, 0);
  await p.set("persona.inPageHotkeys", true);
  await p.set("persona.annotateEnabled", true);
  assert.equal(p.key("e"), true);
  assert.equal(p.hosts.size, 1);
  await p.set("persona.urlRulesList", "article.example.com");
  assert.equal(p.hosts.size, 0);
  assert.equal(p.key("e"), false);
  assert.equal(p.message("persona.startAnnotationFromPopup").reason, "url-blocked");
  assert.equal(p.message("persona.commentSelection").reason, "url-blocked");
  assert.equal(p.hosts.size, 0);
});

test("a cached pre-update worker cannot present implicit defaults as saved choices", async () => {
  const p = await page({}, async () => ({
    showSelectionButton: true, annotateEnabled: true, inPageHotkeys: true,
    urlRulesMode: "blacklist", urlRules: "", hubUrl: "",
  }));
  assert.equal(p.select(), false);
  assert.equal(p.key("e"), false);
  assert.equal(p.message("persona.startAnnotationFromPopup").ok, false);
  assert.equal(p.hosts.size, 0);
});

test("a late settings reply cannot re-enable injection after all page tools are turned off", async () => {
  const first = Promise.withResolvers();
  let reads = 0;
  const p = await page({}, area => reads++ ? readState(area) : first.promise);
  const keys = ["showSelectionButton", "inPageHotkeys", "annotateEnabled", "contextMenusEnabled"];
  for (const key of keys) await p.set("persona." + key, true);
  assert.equal(p.select(), true);
  assert.equal(p.key("e"), true);
  assert.equal(p.hosts.size, 1);
  for (const key of keys) await p.set("persona." + key, false);
  const before = p.requests.length;
  first.resolve(Object.fromEntries(keys.map(k => [k, true])));
  await new Promise(setImmediate);
  assert.equal(p.select(), false);
  assert.equal(p.key("e"), false);
  assert.equal(p.key("p"), false);
  for (const type of ["persona.startAnnotation", "persona.startAnnotationFromPopup", "persona.openPopover"]) {
    assert.equal(p.message(type).reason, "disabled");
  }
  assert.equal(p.message("persona.unregistered"), undefined);
  assert.equal(p.message("persona.commentSelection").reason, "no-selection");
  assert.equal(p.requests.length, before);
  assert.equal(p.hosts.size, 0);
});

async function popoverPage(data = {}, options = {}) {
  const docHandlers = new Map(), messages = [], requests = [];
  const listeners = {
    addEventListener(type, fn) {
      if (!docHandlers.has(type)) docHandlers.set(type, new Set());
      docHandlers.get(type).add(fn);
    },
    removeEventListener(type, fn) { docHandlers.get(type)?.delete(fn); },
  };
  const area = { get: async () => data };
  const hosts = new Set();
  const makeEl = (tag = "div") => {
    const elHandlers = new Map();
    const childrenBySelector = new Map();
    const el = {
      tagName: tag.toUpperCase(),
      nodeType: 1,
      style: { setProperty() {}, removeProperty() {} },
      className: "",
      type: "",
      hidden: false,
      disabled: false,
      value: "",
      textContent: "",
      title: "",
      placeholder: "",
      innerHTML: "",
      attributes: new Map(),
      addEventListener(type, fn) {
        if (!elHandlers.has(type)) elHandlers.set(type, new Set());
        elHandlers.get(type).add(fn);
      },
      removeEventListener(type, fn) { elHandlers.get(type)?.delete(fn); },
      dispatch(type, event = {}) {
        elHandlers.get(type)?.forEach(fn => fn({
          preventDefault() {},
          stopPropagation() {},
          ...event,
        }));
      },
      setAttribute(k, v) { this.attributes.set(k, String(v)); },
      getAttribute(k) { return this.attributes.get(k) ?? null; },
      removeAttribute(k) { this.attributes.delete(k); },
      closest() { return null; },
      contains() { return false; },
      append() {},
      appendChild() {},
      replaceChildren() {},
      focus() {},
      querySelector(sel) {
        if (!childrenBySelector.has(sel)) childrenBySelector.set(sel, makeEl());
        return childrenBySelector.get(sel);
      },
      querySelectorAll() { return []; },
      attachShadow() {
        const shadowRoot = makeEl("shadow");
        shadowRoot.ownerDocument = document;
        this.shadowRoot = shadowRoot;
        return shadowRoot;
      },
      remove() { hosts.delete(this); },
    };
    return el;
  };
  const created = [];
  const document = {
    ...listeners,
    title: "Test Article",
    hidden: false,
    documentElement: {
      clientHeight: 768,
      append(el) { hosts.add(el); },
      appendChild(el) { hosts.add(el); },
      contains(el) { return hosts.has(el); },
    },
    querySelectorAll() { return []; },
    querySelector() { return null; },
    createElement(tag) {
      const el = makeEl(tag);
      el.ownerDocument = document;
      created.push(el);
      return el;
    },
  };
  let changed;
  let preparePending = null;
  let disablePending = null;
  const world = vm.createContext({
    ...listeners,
    document,
    URL,
    Node: { ELEMENT_NODE: 1 },
    innerWidth: 1024,
    innerHeight: 768,
    location: { href: "https://article.example.com/" },
    requestAnimationFrame(fn) { fn(); },
    getSelection() {
      return {
        isCollapsed: false,
        rangeCount: 1,
        anchorNode: { nodeType: 3, parentElement: { closest: () => null } },
        focusNode: { nodeType: 3, parentElement: { closest: () => null } },
        toString: () => "Selected passage",
        getRangeAt: () => ({
          getBoundingClientRect: () => ({ left: 10, top: 20, bottom: 40, width: 100, height: 20 }),
          cloneRange() { return this; },
        }),
      };
    },
    clearTimeout() {},
    setTimeout() { return 1; },
    chrome: {
      i18n: { getMessage: key => key, getUILanguage: () => "en" },
      runtime: {
        id: "test",
        onMessage: { addListener(fn) { messages.push(fn); } },
        sendMessage(msg, callback) {
          requests.push(msg);
          if (msg.type === "persona.getSettings") return readState(area).then(callback);
          if (msg.type === "persona.getCommandBindings") return callback?.({ ok: true, commands: [] });
          if (msg.type === "persona.disableOnSite") {
            if (options.throwOnDisableSite) throw new Error("Extension context invalidated");
            if (options.deferDisableSite) {
              disablePending = Promise.withResolvers();
              disablePending.promise.then(res => callback?.(res));
              return;
            }
            return callback?.({ ok: true, mode: "blacklist", rulesText: "article.example.com" });
          }
          if (msg.type === "persona.prepareComment") {
            preparePending = Promise.withResolvers();
            return preparePending.promise;
          }
          return Promise.resolve({ ok: false });
        },
      },
      storage: { onChanged: { addListener(fn) { changed = fn; } } },
    },
  });
  world.window = world;
  world.document.defaultView = world;
  for (const path of scripts) vm.runInContext(read(path), world, { filename: path });
  await new Promise(setImmediate);
  return {
    requests,
    world,
    hosts,
    popover() { return created.find(el => el.className === "popover"); },
    open(msg = { type: "persona.commentSelection" }) {
      let result;
      for (const listener of messages) listener(msg, { id: "test" }, res => { result = res; });
      return result;
    },
    async set(key, value) {
      if (value === undefined) delete data[key];
      else data[key] = value;
      changed({ [key]: { newValue: value } }, "local");
      await new Promise(setImmediate);
    },
    resolvePrepare(value) { preparePending?.resolve(value); },
    resolveDisableSite(value) { disablePending?.resolve(value); },
  };
}

test("site-disable button resets when popover reopens and blocks untrusted or mid-send clicks", async () => {
  const p = await popoverPage();
  assert.equal(p.open().ok, true);
  const popover = p.popover();
  const disableBtn = popover.querySelector(".site-disable-btn");
  const sendBtn = popover.querySelector(".send-btn");

  // Untrusted click from host page must not disable the site.
  disableBtn.dispatch("click", { isTrusted: false });
  await new Promise(setImmediate);
  assert.equal(p.requests.filter(r => r.type === "persona.disableOnSite").length, 0);
  assert.equal(popover.hidden, false);

  // Trusted click disables the site and closes the popover.
  disableBtn.dispatch("click", { isTrusted: true });
  await new Promise(setImmediate);
  assert.equal(p.requests.filter(r => r.type === "persona.disableOnSite").length, 1);
  assert.equal(popover.hidden, true);

  // Removing the site rule and reopening the popover on the same tab must re-enable the button.
  await p.set("persona.urlRulesList", "");
  assert.equal(p.open().ok, true);
  assert.equal(disableBtn.disabled, false);

  // While a send is in flight, site-disable must be disabled and ignore clicks.
  sendBtn.dispatch("click", { isTrusted: true });
  assert.equal(disableBtn.disabled, true);
  disableBtn.dispatch("click", { isTrusted: true });
  await new Promise(setImmediate);
  assert.equal(p.requests.filter(r => r.type === "persona.disableOnSite").length, 1);
  assert.equal(popover.hidden, false);

  // After a failed send settles, site-disable is usable again.
  p.resolvePrepare({ ok: false, error: "Temporary failure" });
  await new Promise(setImmediate);
  await new Promise(setImmediate);
  assert.equal(disableBtn.disabled, false);
});

test("selection comment popover ignores IME composition Escape and Cmd+Enter", async () => {
  const p = await popoverPage();
  assert.equal(p.open().ok, true);
  const popover = p.popover();
  const commentInput = popover.querySelector(".comment-input");

  let prevented = false;
  commentInput.dispatch("keydown", { isTrusted: true, isComposing: true, key: "Escape", preventDefault() { prevented = true; } });
  commentInput.dispatch("keydown", { isTrusted: true, keyCode: 229, key: "Escape", preventDefault() { prevented = true; } });
  assert.equal(popover.hidden, false, "IME Escape must not close the comment popover");
  assert.equal(prevented, false);

  commentInput.dispatch("keydown", { isTrusted: true, isComposing: true, metaKey: true, key: "Enter", preventDefault() { prevented = true; } });
  await new Promise(setImmediate);
  assert.equal(p.requests.filter(r => r.type === "persona.prepareComment").length, 0, "IME Cmd+Enter must not submit");

  // Non-composing Escape still closes the popover.
  commentInput.dispatch("keydown", { isTrusted: true, isComposing: false, key: "Escape", preventDefault() { prevented = true; } });
  assert.equal(popover.hidden, true);
  assert.equal(prevented, true);
});

test("in-flight comment send blocks pick-element dismissal and popover re-open, and recovers from unexpected send errors", async () => {
  const p = await popoverPage({
    "persona.annotateEnabled": true,
    "persona.contextMenusEnabled": true,
  });
  assert.equal(p.open().ok, true);
  const popover = p.popover();
  const pickBtn = popover.querySelector(".pick-element-btn");
  const sendBtn = popover.querySelector(".send-btn");
  const cancelBtn = popover.querySelector(".cancel-btn");
  const commentInput = popover.querySelector(".comment-input");
  const errorBox = popover.querySelector(".error-box");

  commentInput.value = "do not lose me";
  sendBtn.dispatch("click", { isTrusted: true });

  // Header pick-element button must be disabled and ignore clicks while sending.
  assert.equal(pickBtn.disabled, true, "pick-element-btn must be disabled while comment send is in flight");
  pickBtn.dispatch("click", { isTrusted: true });
  assert.equal(popover.hidden, false, "pick-element-btn must not close popover while sending");
  assert.equal([...p.hosts].some(el => el.id === "persona-annotation-host"), false, "pick-element-btn must not launch annotation mode while sending");

  // Incoming popup/menu popover-open messages must not clobber an in-flight send.
  const fromPopup = p.open({ type: "persona.commentSelection" });
  assert.equal(fromPopup.ok, false);
  assert.equal(fromPopup.reason, "busy");
  const fromMenu = p.open({ type: "persona.openPopover", selectionText: "Other quote" });
  assert.equal(fromMenu.ok, false);
  assert.equal(fromMenu.reason, "busy");
  assert.equal(commentInput.value, "do not lose me", "re-open messages must not wipe comment input mid-send");

  // After a failed send settles, pick-element-btn re-enables.
  p.resolvePrepare({ ok: false, error: "Temporary failure" });
  await new Promise(setImmediate);
  await new Promise(setImmediate);
  assert.equal(pickBtn.disabled, false, "pick-element-btn must re-enable after send settles");

  // An unexpected rejection inside submitComment must recover UI controls rather than wedging sending=true.
  const origDest = p.world.PersonaDrafts.destination;
  p.world.PersonaDrafts.destination = () => { throw new Error("unexpected runtime error"); };
  try {
    sendBtn.dispatch("click", { isTrusted: true });
    await new Promise(setImmediate);
    await new Promise(setImmediate);
  } finally {
    p.world.PersonaDrafts.destination = origDest;
  }
  assert.equal(sendBtn.disabled, false, "sendBtn must recover after unexpected send error");
  assert.equal(cancelBtn.disabled, false, "cancelBtn must recover after unexpected send error");
  assert.equal(pickBtn.disabled, false, "pickBtn must recover after unexpected send error");
  assert.equal(errorBox.hidden, false);
  assert.equal(errorBox.textContent, "unexpected runtime error");
});

test("in-flight site-disable blocks concurrent send, draft, pick, dismiss, and re-open, and restores locked retry state on failure", async () => {
  const p = await popoverPage(
    { "persona.annotateEnabled": true, "persona.contextMenusEnabled": true },
    { deferDisableSite: true },
  );
  assert.equal(p.open().ok, true);
  const popover = p.popover();
  const disableBtn = popover.querySelector(".site-disable-btn");
  const sendBtn = popover.querySelector(".send-btn");
  const cancelBtn = popover.querySelector(".cancel-btn");
  const pickBtn = popover.querySelector(".pick-element-btn");
  const draftBtn = popover.querySelector(".draft-btn");
  const commentInput = popover.querySelector(".comment-input");

  // Trigger an in-flight site-disable request.
  disableBtn.dispatch("click", { isTrusted: true });
  assert.equal(p.requests.filter(r => r.type === "persona.disableOnSite").length, 1);
  assert.equal(sendBtn.disabled, true, "sendBtn must be disabled while site-disable is in flight");
  assert.equal(cancelBtn.disabled, true, "cancelBtn must be disabled while site-disable is in flight");
  assert.equal(pickBtn.disabled, true, "pickBtn must be disabled while site-disable is in flight");
  assert.equal(draftBtn.disabled, true, "draftBtn must be disabled while site-disable is in flight");
  assert.equal(commentInput.disabled, true, "commentInput must be disabled while site-disable is in flight");

  // Concurrent send click, Cmd+Enter, Escape, and re-open must all be ignored/rejected.
  sendBtn.dispatch("click", { isTrusted: true });
  commentInput.dispatch("keydown", { isTrusted: true, metaKey: true, key: "Enter" });
  commentInput.dispatch("keydown", { isTrusted: true, key: "Escape" });
  assert.equal(p.requests.filter(r => r.type === "persona.prepareComment").length, 0,
    "must not start a comment send while site-disable is in flight");
  assert.equal(popover.hidden, false, "must not dismiss popover while site-disable is in flight");
  assert.equal(p.open({ type: "persona.commentSelection" }).reason, "busy");

  // If site-disable fails, controls restore cleanly so the user can still send or dismiss.
  p.resolveDisableSite({ ok: false });
  await new Promise(setImmediate);
  await new Promise(setImmediate);
  assert.equal(popover.hidden, false);
  assert.equal(disableBtn.disabled, false);
  assert.equal(sendBtn.disabled, false);
  assert.equal(cancelBtn.disabled, false);
  assert.equal(pickBtn.disabled, false);
  assert.equal(draftBtn.disabled, false);
  assert.equal(commentInput.disabled, false);

  // If sendMessage throws synchronously (extension context invalidated), recover without unhandled rejection.
  let unhandled;
  const onUnhandled = (reason) => { unhandled = reason; };
  process.on("unhandledRejection", onUnhandled);
  try {
    const p2 = await popoverPage({}, { throwOnDisableSite: true });
    assert.equal(p2.open().ok, true);
    const pop2 = p2.popover();
    pop2.querySelector(".site-disable-btn").dispatch("click", { isTrusted: true });
    await new Promise(setImmediate);
    await new Promise(setImmediate);
    assert.equal(unhandled, undefined, "synchronous sendMessage throw must not leak unhandledRejection");
    assert.equal(pop2.querySelector(".send-btn").disabled, false);
    assert.equal(pop2.querySelector(".site-disable-btn").disabled, false);
  } finally {
    process.off("unhandledRejection", onUnhandled);
  }
});

test("seeded interleaving: site-disable and comment send remain mutually exclusive and preserve retry locks", async () => {
  for (let seed = 1; seed <= 32; seed++) {
    let state = (seed * 2654435761) >>> 0;
    const rand = () => {
      state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
      return state;
    };
    const p = await popoverPage(
      { "persona.annotateEnabled": true, "persona.contextMenusEnabled": true },
      { deferDisableSite: true },
    );
    assert.equal(p.open().ok, true);
    const popover = p.popover();
    const disableBtn = popover.querySelector(".site-disable-btn");
    const sendBtn = popover.querySelector(".send-btn");
    const commentInput = popover.querySelector(".comment-input");

    let sendInFlight = false;
    let disableInFlight = false;
    let sendsStarted = 0;
    let disablesStarted = 0;

    for (let step = 0; step < 12; step++) {
      if (popover.hidden) {
        await p.set("persona.urlRulesList", "");
        assert.equal(p.open().ok, true);
      }
      const op = rand() % 5;
      if (op === 0) {
        disableBtn.dispatch("click", { isTrusted: true });
        const nowDisables = p.requests.filter(r => r.type === "persona.disableOnSite").length;
        if (nowDisables > disablesStarted) {
          assert.equal(sendInFlight, false, `seed=${seed} step=${step}: disable started while send in flight`);
          disablesStarted = nowDisables;
          disableInFlight = true;
        }
      } else if (op === 1) {
        if ((rand() & 1) === 0) sendBtn.dispatch("click", { isTrusted: true });
        else commentInput.dispatch("keydown", { isTrusted: true, metaKey: true, key: "Enter" });
        const nowSends = p.requests.filter(r => r.type === "persona.prepareComment").length;
        if (nowSends > sendsStarted) {
          assert.equal(disableInFlight, false, `seed=${seed} step=${step}: send started while disable in flight`);
          sendsStarted = nowSends;
          sendInFlight = true;
        }
      } else if (op === 2 && disableInFlight) {
        const ok = (rand() % 3) === 0;
        p.resolveDisableSite(ok ? { ok: true, mode: "blacklist", rulesText: "article.example.com" } : { ok: false });
        disableInFlight = false;
        await new Promise(setImmediate);
        await new Promise(setImmediate);
      } else if (op === 3 && sendInFlight) {
        p.resolvePrepare({ ok: false, error: "Temporary failure" });
        sendInFlight = false;
        await new Promise(setImmediate);
        await new Promise(setImmediate);
      } else if (op === 4) {
        commentInput.dispatch("keydown", { isTrusted: true, key: "Escape" });
        if (sendInFlight || disableInFlight) {
          assert.equal(popover.hidden, false, `seed=${seed} step=${step}: Escape dismissed busy popover`);
        }
      }
    }
    if (disableInFlight) p.resolveDisableSite({ ok: false });
    if (sendInFlight) p.resolvePrepare({ ok: false, error: "done" });
    await new Promise(setImmediate);
  }
});
