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

async function popoverPage(data = {}) {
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
    popover() { return created.find(el => el.className === "popover"); },
    open() {
      let result;
      for (const listener of messages) listener({ type: "persona.commentSelection" }, { id: "test" }, res => { result = res; });
      return result;
    },
    async set(key, value) {
      if (value === undefined) delete data[key];
      else data[key] = value;
      changed({ [key]: { newValue: value } }, "local");
      await new Promise(setImmediate);
    },
    resolvePrepare(value) { preparePending?.resolve(value); },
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
