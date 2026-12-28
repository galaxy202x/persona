import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";

const read = (path) => readFileSync(new URL(`../${path}`, import.meta.url), "utf8");

function makeNode(tag) {
  const children = [];
  const selectors = new Map();
  const node = {
    tagName: tag.toUpperCase(),
    isConnected: true,
    style: {
      setProperty() {},
      removeProperty() {},
    },
    classList: {
      add() {},
      remove() {},
      toggle() {},
    },
    setAttribute() {},
    addEventListener() {},
    contains() { return false; },
    remove() { this.isConnected = false; },
    append(...items) { children.push(...items); },
    appendChild(item) { children.push(item); return item; },
    insertBefore(item) { children.push(item); return item; },
    focus() {},
    querySelector(sel) {
      if (sel === "img") return children.find((c) => c.tagName === "IMG") || null;
      if (!selectors.has(sel)) selectors.set(sel, makeNode("div"));
      return selectors.get(sel);
    },
    querySelectorAll() { return []; },
    attachShadow() { return makeNode("shadow"); },
  };
  return node;
}

async function runCropScenario({ rect, viewport = { width: 1000, height: 800, dpr: 2 } }) {
  const draws = [];
  const listeners = new Map();
  const targetEl = {
    nodeType: 1,
    tagName: "ARTICLE",
    id: "post",
    isConnected: true,
    classList: [],
    getAttribute: () => null,
    innerText: "Article body",
    getBoundingClientRect: () => ({
      x: rect.x,
      y: rect.y,
      width: rect.width,
      height: rect.height,
    }),
  };

  const document = {
    hidden: false,
    title: "Test Page",
    documentElement: makeNode("html"),
    elementFromPoint: () => targetEl,
    addEventListener(type, fn) { listeners.set(type, fn); },
    removeEventListener(type) { listeners.delete(type); },
    createElement(tag) {
      if (tag === "canvas") {
        const canvas = {
          width: 0,
          height: 0,
          getContext() {
            return {
              drawImage(img, sx, sy, sw, sh, dx, dy, dw, dh) {
                draws.push({ imgW: img.width, imgH: img.height, sx, sy, sw, sh, dx, dy, dw, dh, canvasW: canvas.width, canvasH: canvas.height });
              },
            };
          },
          toDataURL() { return "data:image/jpeg;base64,AAAA"; },
        };
        return canvas;
      }
      return makeNode(tag);
    },
  };

  class FakeImage {
    set src(value) {
      this._src = value;
      this.width = viewport.width * viewport.dpr;
      this.height = viewport.height * viewport.dpr;
      queueMicrotask(() => this.onload?.());
    }
  }

  const world = vm.createContext({
    document,
    Image: FakeImage,
    URL,
    DOMRect: class { constructor(x, y, width, height) { Object.assign(this, { x, y, width, height }); } },
    location: { href: "https://example.com/article" },
    innerWidth: viewport.width,
    innerHeight: viewport.height,
    scrollX: 0,
    scrollY: 0,
    devicePixelRatio: viewport.dpr,
    setTimeout: (fn, ms = 0) => {
      if (ms < 500) queueMicrotask(fn);
      return 1;
    },
    clearTimeout() {},
    chrome: {
      i18n: { getMessage: (k) => k },
      runtime: {
        id: "test-ext",
        sendMessage(_msg, cb) {
          queueMicrotask(() => cb({ ok: true, dataUrl: "data:image/png;base64,FULL" }));
        },
      },
    },
    PersonaExtensionTheme: { apply() {} },
    PersonaDestinationPicker: { css: "" },
    PersonaDrafts: {
      hideForCapture: () => () => {},
      destinationControl: () => ({ section: makeNode("div"), setDisabled() {}, dispose() {} }),
      sender: () => ({ locked: () => false, send: async () => ({ ok: true }) }),
      destination: () => null,
    },
  });
  world.globalThis = world;
  world.window = world;

  for (const script of ["lib/compatibility.js", "lib/annotation-logic.js", "annotation-mode.js"]) {
    vm.runInContext(read(script), world, { filename: script });
  }

  assert.equal(world.__personaStartAnnotation(), true);
  listeners.get("mouseup")({
    button: 0,
    clientX: 100,
    clientY: 100,
    shiftKey: false,
    composedPath: () => [],
    preventDefault() {},
    stopPropagation() {},
  });
  // Flush microtasks for capture delay, screenshot callback, FakeImage onload, and crop.
  for (let i = 0; i < 10; i++) await new Promise((r) => setImmediate(r));
  world.__personaStopAnnotation();
  return draws;
}

test("cropScreenshot clips negative top/left off-screen bounds to the visible element portion", async () => {
  // Element spans x=[-100..200], y=[-400..200] in a 1000x800 viewport at dpr=2 (image 2000x1600).
  // Visible intersection is x=[0..200], y=[0..200] -> device pixels (0, 0, 400, 400).
  const draws = await runCropScenario({ rect: { x: -100, y: -400, width: 300, height: 600 } });
  assert.equal(draws.length, 1);
  assert.deepEqual(
    { sx: draws[0].sx, sy: draws[0].sy, sw: draws[0].sw, sh: draws[0].sh, canvasW: draws[0].canvasW, canvasH: draws[0].canvasH },
    { sx: 0, sy: 0, sw: 400, sh: 400, canvasW: 400, canvasH: 400 },
  );
});

test("cropScreenshot omits the screenshot when an annotated element lies completely off-screen", async () => {
  const above = await runCropScenario({ rect: { x: 50, y: -500, width: 200, height: 100 } });
  const below = await runCropScenario({ rect: { x: 50, y: 900, width: 200, height: 100 } });
  const left = await runCropScenario({ rect: { x: -300, y: 50, width: 100, height: 100 } });
  const right = await runCropScenario({ rect: { x: 1100, y: 50, width: 100, height: 100 } });
  assert.deepEqual(above, [], "element completely above viewport must not crop top of page");
  assert.deepEqual(below, [], "element completely below viewport must not draw zero-height canvas");
  assert.deepEqual(left, [], "element completely left of viewport must not crop left edge of page");
  assert.deepEqual(right, [], "element completely right of viewport must not draw zero-width canvas");
});

function createAnnotationHarness({ viewport = { width: 1000, height: 800, dpr: 1 }, elementAtPoint, composerHeight } = {}) {
  const docListeners = new Map();
  const winListeners = new Map();
  let appliedCss = "";
  let captureCalls = 0;
  const draftAdds = [];

  function makeRichNode(tag) {
    const children = [];
    const classes = new Set();
    const nodeListeners = new Map();
    const node = {
      tagName: tag.toUpperCase(),
      isConnected: true,
      className: "",
      textContent: "",
      value: "",
      hidden: false,
      disabled: false,
      style: {
        setProperty() {},
        removeProperty() {},
      },
      classList: {
        add(...names) { for (const n of names) classes.add(n); },
        remove(...names) { for (const n of names) classes.delete(n); },
        contains(n) { return classes.has(n); },
        toggle(n, force) {
          const on = force === undefined ? !classes.has(n) : Boolean(force);
          if (on) classes.add(n); else classes.delete(n);
          return on;
        },
      },
      setAttribute() {},
      addEventListener(type, fn) { nodeListeners.set(type, fn); },
      dispatch(type, ev = {}) { nodeListeners.get(type)?.(ev); },
      contains(target) { return target === node || children.some((c) => c.contains?.(target)); },
      remove() {
        this.isConnected = false;
        if (this.parentNode) {
          const i = this.parentNode._children.indexOf(this);
          if (i >= 0) this.parentNode._children.splice(i, 1);
        }
      },
      _children: children,
      append(...items) {
        for (const item of items) {
          item.parentNode = node;
          children.push(item);
        }
      },
      appendChild(item) {
        item.parentNode = node;
        children.push(item);
        return item;
      },
      insertBefore(item) {
        item.parentNode = node;
        children.unshift(item);
        return item;
      },
      focus() {},
      matches() { return false; },
      querySelector(sel) {
        const matchNode = (n) => {
          if (sel === "img") return n.tagName === "IMG";
          if (sel.startsWith(".")) {
            const cls = sel.slice(1).split(".").pop().split(" ").pop();
            return n.className.split(/\s+/).includes(cls) || n.classList.contains(cls);
          }
          return n.tagName.toLowerCase() === sel.toLowerCase();
        };
        const walk = (list) => {
          for (const c of list) {
            if (matchNode(c)) return c;
            const nested = walk(c._children || []);
            if (nested) return nested;
          }
          return null;
        };
        const found = walk(children);
        if (found) return found;
        if (node._innerParts?.has(sel)) return node._innerParts.get(sel);
        return null;
      },
      querySelectorAll(sel) {
        const out = [];
        const cls = sel.startsWith(".") ? sel.slice(1) : "";
        const walk = (list) => {
          for (const c of list) {
            if (cls && (c.className.split(/\s+/).includes(cls) || c.classList.contains(cls))) out.push(c);
            walk(c._children || []);
          }
        };
        walk(children);
        return out;
      },
      attachShadow() {
        node.shadowRoot = makeRichNode("shadow");
        return node.shadowRoot;
      },
    };
    Object.defineProperty(node, "innerHTML", {
      set() {
        // Populate the standard composer sub-elements when annotation-mode builds `.composer`.
        node._innerParts = new Map([
          ["h4", makeRichNode("h4")],
          [".meta", makeRichNode("div")],
          ["textarea", makeRichNode("textarea")],
          [".destination", makeRichNode("div")],
          [".err", makeRichNode("div")],
          [".cancel", makeRichNode("button")],
          [".draft", makeRichNode("button")],
          [".send", makeRichNode("button")],
        ]);
      },
      get() { return ""; },
    });
    Object.defineProperty(node, "offsetWidth", {
      get() { return node.className === "composer" ? Math.min(360, viewport.width - 24) : 0; },
    });
    Object.defineProperty(node, "offsetHeight", {
      get() {
        if (node.className !== "composer") return 0;
        const hasImg = Boolean(node.querySelector("img"));
        return composerHeight ? composerHeight(hasImg) : (hasImg ? 420 : 240);
      },
    });
    return node;
  }

  let shadowRef = null;
  const docEl = makeRichNode("html");
  const document = {
    hidden: false,
    visibilityState: "visible",
    title: "Test Page",
    documentElement: docEl,
    elementFromPoint: (x, y) => elementAtPoint?.(x, y) ?? null,
    addEventListener(type, fn) { docListeners.set(type, fn); },
    removeEventListener(type, fn) { if (docListeners.get(type) === fn) docListeners.delete(type); },
    createElement(tag) {
      if (tag === "canvas") {
        const canvas = {
          width: 0,
          height: 0,
          getContext: () => ({ drawImage() {} }),
          toDataURL: () => "data:image/jpeg;base64,AAAA",
        };
        return canvas;
      }
      return makeRichNode(tag);
    },
  };

  class FakeImage {
    set src(value) {
      this._src = value;
      this.width = viewport.width * viewport.dpr;
      this.height = viewport.height * viewport.dpr;
      queueMicrotask(() => this.onload?.());
    }
  }

  const world = vm.createContext({
    document,
    Image: FakeImage,
    URL,
    DOMRect: class { constructor(x, y, width, height) { Object.assign(this, { x, y, width, height }); } },
    location: { href: "https://example.com/page" },
    innerWidth: viewport.width,
    innerHeight: viewport.height,
    scrollX: 0,
    scrollY: 0,
    devicePixelRatio: viewport.dpr,
    scrollTo() {},
    addEventListener(type, fn) { winListeners.set(type, fn); },
    removeEventListener(type, fn) { if (winListeners.get(type) === fn) winListeners.delete(type); },
    setTimeout: (fn, ms = 0) => {
      if (ms < 500) queueMicrotask(fn);
      return 1;
    },
    clearTimeout() {},
    chrome: {
      i18n: { getMessage: (k) => k },
      runtime: {
        id: "test-ext",
        sendMessage(msg, cb) {
          if (msg?.type === "persona.captureScreenshot") captureCalls += 1;
          queueMicrotask(() => cb({ ok: true, dataUrl: "data:image/png;base64,FULL" }));
        },
      },
    },
    PersonaExtensionTheme: {
      apply(shadow, css) {
        shadowRef = shadow;
        appliedCss = css;
      },
    },
    PersonaDestinationPicker: { css: "" },
    PersonaDrafts: {
      hideForCapture: () => () => {},
      destinationControl: () => ({ section: makeRichNode("div"), setDisabled() {}, dispose() {} }),
      sender: () => ({ locked: () => false, send: async () => ({ ok: true }) }),
      destination: () => null,
      add(data, anchor) {
        draftAdds.push({ data, anchor });
        return null;
      },
    },
  });
  world.globalThis = world;
  world.window = world;

  for (const script of ["lib/compatibility.js", "lib/annotation-logic.js", "annotation-mode.js"]) {
    vm.runInContext(read(script), world, { filename: script });
  }

  return {
    world,
    document,
    docListeners,
    winListeners,
    draftAdds,
    get shadow() { return shadowRef; },
    get css() { return appliedCss; },
    get captureCalls() { return captureCalls; },
    flush: async () => { for (let i = 0; i < 10; i++) await new Promise((r) => setImmediate(r)); },
  };
}

test("annotation composer fits short viewports and repositions after async screenshot attaches", async () => {
  const el = {
    nodeType: 1,
    tagName: "SECTION",
    id: "card",
    isConnected: true,
    classList: [],
    getAttribute: () => null,
    innerText: "Short viewport target",
    getBoundingClientRect: () => ({ x: 80, y: 180, width: 200, height: 60 }),
  };

  // 1) Very short viewport (height=300): composer must not pin at top=70 and CSS must constrain max-height.
  const shortRun = createAnnotationHarness({
    viewport: { width: 1000, height: 300, dpr: 1 },
    elementAtPoint: () => el,
    composerHeight: () => 276,
  });
  assert.equal(shortRun.world.__personaStartAnnotation(), true);
  assert.match(shortRun.css, /\.composer\{[^}]*max-height:\s*calc\(100vh - 24px\)/);
  assert.match(shortRun.css, /\.composer\{[^}]*overflow-y:\s*auto/);
  shortRun.docListeners.get("mouseup")({
    button: 0, clientX: 100, clientY: 200, shiftKey: false,
    composedPath: () => [], preventDefault() {}, stopPropagation() {},
  });
  const shortComposer = shortRun.shadow.querySelector(".composer");
  assert.ok(shortComposer, "composer should mount");
  assert.equal(Number.parseFloat(shortComposer.style.top), 12, "short viewport must drop top to 12px margin");
  await shortRun.flush();
  shortRun.world.__personaStopAnnotation();

  // 2) Medium viewport (height=520): target at y=180..240; composer starts at 240px tall (top=252),
  // then grows to 420px tall once screenshot attaches and must reposition so bottom stays <= 508.
  const growRun = createAnnotationHarness({
    viewport: { width: 1000, height: 520, dpr: 1 },
    elementAtPoint: () => el,
    composerHeight: (hasImg) => (hasImg ? 420 : 240),
  });
  assert.equal(growRun.world.__personaStartAnnotation(), true);
  growRun.docListeners.get("mouseup")({
    button: 0, clientX: 100, clientY: 200, shiftKey: false,
    composedPath: () => [], preventDefault() {}, stopPropagation() {},
  });
  const growComposer = growRun.shadow.querySelector(".composer");
  assert.equal(Number.parseFloat(growComposer.style.top), 252);
  await growRun.flush();
  assert.ok(growComposer.querySelector("img"), "cropped screenshot image should attach");
  const topAfterImg = Number.parseFloat(growComposer.style.top);
  assert.ok(topAfterImg + 420 <= 520 - 12, `composer should move up after image attaches (got top=${topAfterImg})`);
  growRun.world.__personaStopAnnotation();
});

test("multi-selecting collapsed 0x0 elements does not crash captureAndCompose when unionRect is null", async () => {
  const zeroA = {
    nodeType: 1, tagName: "SPAN", id: "a", isConnected: true, classList: [],
    getAttribute: () => null, innerText: "Hidden A",
    getBoundingClientRect: () => ({ x: 0, y: 0, width: 0, height: 0 }),
    scrollIntoView() {},
  };
  const zeroB = {
    nodeType: 1, tagName: "SPAN", id: "b", isConnected: true, classList: [],
    getAttribute: () => null, innerText: "Hidden B",
    getBoundingClientRect: () => ({ x: 0, y: 0, width: 0, height: 0 }),
    scrollIntoView() {},
  };
  let nextEl = zeroA;
  const run = createAnnotationHarness({
    viewport: { width: 1000, height: 700, dpr: 1 },
    elementAtPoint: () => nextEl,
  });
  assert.equal(run.world.__personaStartAnnotation(), true);

  // Shift+click both collapsed elements, then press Enter to commit the multi-selection.
  run.docListeners.get("mouseup")({
    button: 0, clientX: 10, clientY: 10, shiftKey: true,
    composedPath: () => [], preventDefault() {}, stopPropagation() {},
  });
  nextEl = zeroB;
  run.docListeners.get("mouseup")({
    button: 0, clientX: 20, clientY: 20, shiftKey: true,
    composedPath: () => [], preventDefault() {}, stopPropagation() {},
  });
  assert.doesNotThrow(() => {
    run.docListeners.get("keydown")({
      key: "Enter", code: "Enter", target: null,
      composedPath: () => [], preventDefault() {}, stopPropagation() {},
    });
  });
  await run.flush();
  const composer = run.shadow.querySelector(".composer");
  assert.ok(composer, "composer should open even when unionRect is null");
  assert.match(composer.querySelector(".meta").textContent, /2 elements/);
  assert.equal(run.captureCalls, 0, "collapsed elements must skip screenshot capture");

  // Adding the collapsed multi-selection to drafts must produce a non-crashing anchor.
  composer.querySelector(".draft").dispatch("click", { isTrusted: true });
  assert.equal(run.draftAdds.length, 1);
  assert.equal(run.draftAdds[0].anchor.rect(), null);
  assert.doesNotThrow(() => run.draftAdds[0].anchor.visit());
});

test("Space passthrough resets on window blur and document visibilitychange and cleans up listeners", async () => {
  const el = {
    nodeType: 1, tagName: "BUTTON", id: "cta", isConnected: true, classList: [],
    getAttribute: () => null, innerText: "Click",
    getBoundingClientRect: () => ({ x: 50, y: 80, width: 100, height: 32 }),
  };
  const run = createAnnotationHarness({
    viewport: { width: 1000, height: 700, dpr: 1 },
    elementAtPoint: () => el,
  });
  assert.equal(run.world.__personaStartAnnotation(), true);
  const veil = run.shadow.querySelector(".veil");
  const holdSpace = () => run.docListeners.get("keydown")({
    code: "Space", key: " ", target: null,
    composedPath: () => [], preventDefault() {}, stopPropagation() {},
  });
  const clickPage = () => run.docListeners.get("mouseup")({
    button: 0, clientX: 60, clientY: 90, shiftKey: false,
    composedPath: () => [], preventDefault() {}, stopPropagation() {},
  });

  // 1) Window blur while Space is held must exit passthrough so picking works on return.
  holdSpace();
  assert.equal(veil.classList.contains("passthrough"), true);
  clickPage();
  assert.equal(run.shadow.querySelector(".composer"), null, "clicks pass through while Space is held");

  assert.ok(run.winListeners.has("blur"), "startAnnotation should subscribe to window blur");
  run.winListeners.get("blur")();
  assert.equal(veil.classList.contains("passthrough"), false, "window blur must clear passthrough");
  clickPage();
  assert.ok(run.shadow.querySelector(".composer"), "picking must work after window blur clears Space");
  run.shadow.querySelector(".composer").remove();

  // 2) Tab hide (visibilitychange) while Space is held must also clear passthrough.
  holdSpace();
  assert.equal(veil.classList.contains("passthrough"), true);
  assert.ok(run.docListeners.has("visibilitychange"), "startAnnotation should subscribe to visibilitychange");
  run.document.hidden = true;
  run.document.visibilityState = "hidden";
  run.docListeners.get("visibilitychange")();
  run.document.hidden = false;
  run.document.visibilityState = "visible";
  assert.equal(veil.classList.contains("passthrough"), false, "visibilitychange must clear passthrough");
  clickPage();
  assert.ok(run.shadow.querySelector(".composer"), "picking must work after visibilitychange clears Space");

  // 3) Stopping annotation must remove both listeners.
  run.world.__personaStopAnnotation();
  assert.equal(run.winListeners.has("blur"), false, "stopAnnotation must remove blur listener");
  assert.equal(run.docListeners.has("visibilitychange"), false, "stopAnnotation must remove visibilitychange listener");
});

test("annotation composer focuses textarea only after screenshot capture unhides host and ignores IME composition keys", async () => {
  const el = {
    nodeType: 1, tagName: "BUTTON", id: "cta", isConnected: true, classList: [],
    getAttribute: () => null, innerText: "Click",
    getBoundingClientRect: () => ({ x: 50, y: 80, width: 100, height: 32 }),
  };
  const focusWhenVisible = [];
  let hostHidden = false;
  let captureCallback = null;
  const scheduled = [];
  const docListeners = new Map();
  let shadowRef = null;
  let sendCount = 0;

  function makeNode(tag) {
    const children = [];
    const classes = new Set();
    const nodeListeners = new Map();
    const props = new Map();
    const node = {
      tagName: tag.toUpperCase(),
      isConnected: true,
      className: "",
      textContent: "",
      value: "",
      hidden: false,
      disabled: false,
      style: {
        setProperty(k, v) { props.set(k, v); if (k === "visibility") hostHidden = v === "hidden"; },
        removeProperty(k) { props.delete(k); if (k === "visibility") hostHidden = false; },
        getPropertyValue(k) { return props.get(k) || ""; },
        get visibility() { return props.get("visibility") || ""; },
      },
      classList: {
        add(...names) { for (const n of names) classes.add(n); },
        remove(...names) { for (const n of names) classes.delete(n); },
        contains(n) { return classes.has(n); },
        toggle(n, force) { const on = force === undefined ? !classes.has(n) : Boolean(force); if (on) classes.add(n); else classes.delete(n); return on; },
      },
      setAttribute() {},
      addEventListener(type, fn) { nodeListeners.set(type, fn); },
      dispatch(type, ev = {}) { nodeListeners.get(type)?.(ev); },
      contains(target) { return target === node || children.some((c) => c.contains?.(target)); },
      remove() { this.isConnected = false; },
      _children: children,
      append(...items) { for (const item of items) { item.parentNode = node; children.push(item); } },
      appendChild(item) { item.parentNode = node; children.push(item); return item; },
      insertBefore(item) { item.parentNode = node; children.unshift(item); return item; },
      focus() { if (tag === "textarea") focusWhenVisible.push(!hostHidden); },
      matches() { return false; },
      querySelector(sel) {
        if (node._innerParts?.has(sel)) return node._innerParts.get(sel);
        const matchNode = (n) => sel.startsWith(".") ? n.className.split(/\s+/).includes(sel.slice(1)) : n.tagName.toLowerCase() === sel.toLowerCase();
        for (const c of children) {
          if (matchNode(c)) return c;
          const nested = c.querySelector?.(sel);
          if (nested) return nested;
        }
        return null;
      },
      querySelectorAll() { return []; },
      attachShadow() { const s = makeNode("shadow"); shadowRef = s; return s; },
    };
    Object.defineProperty(node, "innerHTML", {
      set() {
        node._innerParts = new Map([
          ["h4", makeNode("h4")],
          [".meta", makeNode("div")],
          ["textarea", makeNode("textarea")],
          [".destination", makeNode("div")],
          [".err", makeNode("div")],
          [".cancel", makeNode("button")],
          [".draft", makeNode("button")],
          [".send", makeNode("button")],
        ]);
      },
      get() { return ""; },
    });
    return node;
  }

  const docEl = makeNode("html");
  const document = {
    hidden: false, visibilityState: "visible", title: "Test", documentElement: docEl,
    elementFromPoint: () => el,
    addEventListener(type, fn) { docListeners.set(type, fn); },
    removeEventListener(type, fn) { if (docListeners.get(type) === fn) docListeners.delete(type); },
    createElement(tag) {
      if (tag === "canvas") return { width: 0, height: 0, getContext: () => ({ drawImage() {} }), toDataURL: () => "data:image/jpeg;base64,AA" };
      return makeNode(tag);
    },
  };
  class FakeImage {
    set src(_v) { this.width = 1000; this.height = 700; queueMicrotask(() => this.onload?.()); }
  }
  const world = vm.createContext({
    document, Image: FakeImage, URL,
    DOMRect: class { constructor(x, y, width, height) { Object.assign(this, { x, y, width, height }); } },
    location: { href: "https://example.com/page" }, innerWidth: 1000, innerHeight: 700, scrollX: 0, scrollY: 0, devicePixelRatio: 1,
    scrollTo() {}, addEventListener() {}, removeEventListener() {},
    setTimeout(fn, ms = 0) { scheduled.push({ fn, ms }); return scheduled.length; },
    clearTimeout() {},
    chrome: {
      i18n: { getMessage: (k) => k },
      runtime: {
        id: "test-ext",
        sendMessage(msg, cb) { if (msg?.type === "persona.captureScreenshot") captureCallback = cb; },
      },
    },
    PersonaExtensionTheme: { apply() {} },
    PersonaDestinationPicker: { css: "" },
    PersonaDrafts: {
      hideForCapture: () => () => {},
      destinationControl: () => ({ section: makeNode("div"), setDisabled() {}, dispose() {} }),
      sender: () => ({ locked: () => false, send: async () => { sendCount += 1; return { ok: true }; } }),
      destination: () => null,
    },
  });
  world.globalThis = world;
  world.window = world;
  for (const script of ["lib/compatibility.js", "lib/annotation-logic.js", "annotation-mode.js"]) {
    vm.runInContext(read(script), world, { filename: script });
  }

  assert.equal(world.__personaStartAnnotation(), true);
  docListeners.get("mouseup")({ button: 0, clientX: 60, clientY: 90, shiftKey: false, composedPath: () => [], preventDefault() {}, stopPropagation() {} });

  // Run any short 30ms timers while the host is still hidden awaiting the 60ms capture delay + screenshot.
  for (const t of scheduled.filter((entry) => entry.ms < 60)) t.fn();
  assert.equal(hostHidden, true);
  assert.equal(focusWhenVisible.includes(false), false, "must not call ta.focus() while host is visibility:hidden");

  // Complete capture delay + screenshot reply so host unhides.
  for (const t of scheduled.filter((entry) => entry.ms >= 60 && entry.ms < 500)) t.fn();
  await new Promise(setImmediate);
  captureCallback({ ok: true, dataUrl: "data:image/png;base64,FULL" });
  for (let i = 0; i < 6; i++) await new Promise(setImmediate);

  assert.equal(hostHidden, false);
  assert.deepEqual(focusWhenVisible, [true], "ta.focus() must run once the host overlay is visible again");

  const composer = shadowRef.querySelector(".composer");
  const ta = composer.querySelector("textarea");
  // IME composition Escape and Cmd+Enter must neither close annotation mode nor submit.
  ta.dispatch("keydown", { isTrusted: true, isComposing: true, key: "Escape", preventDefault() {} });
  ta.dispatch("keydown", { isTrusted: true, keyCode: 229, key: "Escape", preventDefault() {} });
  assert.equal(composer.isConnected, true, "IME Escape must not close annotation composer");
  ta.dispatch("keydown", { isTrusted: true, isComposing: true, metaKey: true, key: "Enter", preventDefault() {} });
  await new Promise(setImmediate);
  assert.equal(sendCount, 0, "IME Cmd+Enter must not submit annotation");

  world.__personaStopAnnotation();
});

function createCaptureConcurrencyHarness() {
  const docListeners = new Map();
  let shadowRef = null;
  let currentEl = null;
  let captureId = 0;
  const delayTimers = [];
  const pendingRpcs = [];
  let sendCount = 0;
  let focusEvents = [];
  let activeAnnotationHost = null;

  function makeNode(tag) {
    const children = [];
    const classes = new Set();
    const nodeListeners = new Map();
    const styleProps = new Map();
    const attrs = new Map();
    const node = {
      tagName: tag.toUpperCase(),
      className: "",
      isConnected: true,
      hidden: false,
      disabled: false,
      value: "",
      textContent: "",
      offsetWidth: 320,
      offsetHeight: 220,
      style: {
        setProperty(k, v) { styleProps.set(k, v); },
        getPropertyValue(k) { return styleProps.get(k) || ""; },
        removeProperty(k) { styleProps.delete(k); },
      },
      classList: {
        add(...names) { for (const n of names) classes.add(n); },
        remove(...names) { for (const n of names) classes.delete(n); },
        contains(n) { return classes.has(n); },
        toggle(n, force) { const on = force === undefined ? !classes.has(n) : Boolean(force); if (on) classes.add(n); else classes.delete(n); return on; },
      },
      setAttribute(k, v) {
        attrs.set(k, String(v));
      },
      getAttribute(k) { return attrs.get(k) ?? null; },
      addEventListener(type, fn) { nodeListeners.set(type, fn); },
      dispatch(type, ev = {}) { nodeListeners.get(type)?.(ev); },
      contains(target) { return target === node || children.some((c) => c.contains?.(target)); },
      remove() {
        this.isConnected = false;
        if (this.parentNode?._children) {
          const idx = this.parentNode._children.indexOf(this);
          if (idx >= 0) this.parentNode._children.splice(idx, 1);
        }
        if (activeAnnotationHost === this) activeAnnotationHost = null;
      },
      children,
      _children: children,
      append(...items) { for (const item of items) { item.parentNode = node; children.push(item); } },
      appendChild(item) { item.parentNode = node; children.push(item); return item; },
      insertBefore(item) { item.parentNode = node; children.unshift(item); return item; },
      replaceChildren(...items) {
        children.length = 0;
        for (const item of items) { item.parentNode = node; children.push(item); }
      },
      focus() {
        if (tag === "textarea") {
          const hidden = activeAnnotationHost?.style.getPropertyValue("visibility") === "hidden";
          focusEvents.push({ visible: !hidden });
        }
      },
      matches() { return false; },
      querySelector(sel) {
        if (node._innerParts?.has(sel)) return node._innerParts.get(sel);
        const matchNode = (n) => sel.startsWith(".") ? n.className.split(/\s+/).includes(sel.slice(1)) : n.tagName.toLowerCase() === sel.toLowerCase();
        for (const c of children) {
          if (matchNode(c)) return c;
          const nested = c.querySelector?.(sel);
          if (nested) return nested;
        }
        return null;
      },
      querySelectorAll() { return []; },
      attachShadow() {
        const s = makeNode("shadow");
        this.shadow = s;
        if (this.id === "persona-annotation-host") {
          activeAnnotationHost = this;
          shadowRef = s;
        }
        return s;
      },
    };
    Object.defineProperty(node, "innerHTML", {
      set() {
        node._innerParts = new Map([
          ["h4", makeNode("h4")],
          [".meta", makeNode("div")],
          ["textarea", makeNode("textarea")],
          [".destination", makeNode("div")],
          [".err", makeNode("div")],
          [".cancel", makeNode("button")],
          [".draft", makeNode("button")],
          [".send", makeNode("button")],
        ]);
        node._innerParts.get(".err").hidden = true;
      },
      get() { return ""; },
    });
    return node;
  }

  const docEl = makeNode("html");
  const document = {
    hidden: false, visibilityState: "visible", title: "Test", documentElement: docEl,
    elementFromPoint: () => currentEl,
    addEventListener(type, fn) { docListeners.set(type, fn); },
    removeEventListener(type, fn) { if (docListeners.get(type) === fn) docListeners.delete(type); },
    createElement(tag) {
      if (tag === "canvas") return { width: 0, height: 0, getContext: () => ({ drawImage() {} }), toDataURL: () => "data:image/jpeg;base64,AA" };
      return makeNode(tag);
    },
  };
  class FakeImage {
    set src(_v) { this.width = 1000; this.height = 700; queueMicrotask(() => this.onload?.()); }
  }
  const location = { href: "https://example.com/page-a" };
  const world = vm.createContext({
    document, Image: FakeImage, URL,
    DOMRect: class { constructor(x, y, width, height) { Object.assign(this, { x, y, width, height }); } },
    location, innerWidth: 1000, innerHeight: 700, scrollX: 0, scrollY: 0, devicePixelRatio: 1,
    scrollTo() {}, addEventListener() {}, removeEventListener() {},
    setTimeout(fn, ms = 0) {
      const entry = { fn, ms, cancelled: false, fired: false };
      if (ms < 500) delayTimers.push(entry);
      return entry;
    },
    clearTimeout(entry) { if (entry) entry.cancelled = true; },
    chrome: {
      i18n: { getMessage: (k) => k, getUILanguage: () => "en" },
      runtime: {
        id: "test-ext",
        onMessage: { addListener() {} },
        sendMessage(msg, cb) {
          if (msg?.type === "persona.captureScreenshot") {
            const rpc = { id: ++captureId, cb, settled: false };
            pendingRpcs.push(rpc);
            return;
          }
          if (typeof cb === "function") cb({ ok: true });
          return Promise.resolve({ ok: true });
        },
      },
    },
    PersonaExtensionTheme: { apply() {} },
    PersonaDestinationPicker: {
      css: "",
      create: () => ({ section: makeNode("div"), setSelected() {}, setDisabled() {}, dispose() {} }),
    },
    __personaAnnotationSent() {},
  });
  world.globalThis = world;
  world.window = world;
  for (const script of ["lib/compatibility.js", "lib/annotation-logic.js", "lib/draft-queue.js", "annotation-mode.js"]) {
    vm.runInContext(read(script), world, { filename: script });
  }

  // Wrap PersonaDrafts.sender so tests can count annotation sends deterministically.
  world.PersonaDrafts.sender = () => ({
    locked: () => false,
    send: async () => { sendCount += 1; return { ok: true }; },
  });

  // Seed one draft so the real PersonaDrafts host element exists on the page.
  assert.equal(world.PersonaDrafts.add({ kind: "element", comment: "existing" }, { rect: () => ({ x: 10, y: 10, width: 20, height: 20 }) }), "");
  const draftHost = docEl._children.find((c) => c.getAttribute("data-persona-role") === "annotation-drafts");
  assert.ok(draftHost, "draft host should be mounted");

  const makeTarget = (id, rect) => ({
    nodeType: 1, tagName: "DIV", id, isConnected: true, classList: [],
    getAttribute: () => null, innerText: id,
    getBoundingClientRect: () => rect,
  });

  const clickTarget = (el) => {
    currentEl = el;
    docListeners.get("mouseup")({
      button: 0, clientX: 50, clientY: 50, shiftKey: false,
      composedPath: () => [], preventDefault() {}, stopPropagation() {},
    });
  };

  const flushMicrotasks = async () => {
    for (let i = 0; i < 6; i++) await new Promise(setImmediate);
  };

  return {
    world, location, draftHost, delayTimers, pendingRpcs, docListeners, makeTarget, clickTarget, flushMicrotasks,
    getAnnotationHost: () => activeAnnotationHost,
    getShadow: () => shadowRef,
    getSendCount: () => sendCount,
    getFocusEvents: () => focusEvents,
    resetFocusEvents: () => { focusEvents = []; },
  };
}

test("overlapping captureAndCompose skips stale screenshot RPC, preserves hidden overlays, and restores drafts immediately on stop", async () => {
  const h = createCaptureConcurrencyHarness();
  const elA = h.makeTarget("el-a", { x: 20, y: 30, width: 120, height: 40 });
  const elB = h.makeTarget("el-b", { x: 200, y: 130, width: 120, height: 40 });
  const elC = h.makeTarget("el-c", { x: 300, y: 230, width: 120, height: 40 });

  assert.equal(h.world.__personaStartAnnotation(), true);
  // Capture 1 starts; Capture 2 supersedes Capture 1 during its 60ms settle delay.
  h.clickTarget(elA);
  const timer1 = h.delayTimers[0];
  h.clickTarget(elB);
  const timer2 = h.delayTimers[1];
  assert.equal(h.getAnnotationHost().style.getPropertyValue("visibility"), "hidden");
  assert.equal(h.draftHost.style.getPropertyValue("visibility"), "hidden");

  // Firing superseded Capture 1's 60ms timer must NOT issue a stale RPC and must NOT unhide either host.
  timer1.fired = true;
  timer1.fn();
  await h.flushMicrotasks();
  assert.equal(h.pendingRpcs.length, 0, "superseded capture must not send persona.captureScreenshot");
  assert.equal(h.getAnnotationHost().style.getPropertyValue("visibility"), "hidden", "annotation host must stay hidden for active Capture 2");
  assert.equal(h.draftHost.style.getPropertyValue("visibility"), "hidden", "draft host must stay hidden for active Capture 2");

  // Now Capture 2 enters persona.captureScreenshot; Capture 3 supersedes it while Capture 2's RPC is still in flight.
  timer2.fired = true;
  timer2.fn();
  await h.flushMicrotasks();
  assert.equal(h.pendingRpcs.length, 1);
  const rpc2 = h.pendingRpcs[0];

  h.clickTarget(elC);
  const timer3 = h.delayTimers[2];
  timer3.fired = true;
  timer3.fn();
  await h.flushMicrotasks();
  assert.equal(h.pendingRpcs.length, 2);
  const rpc3 = h.pendingRpcs[1];

  // Capture 3 completes BEFORE Capture 2's slow RPC resolves: overlays must unhide immediately and focus textarea.
  h.resetFocusEvents();
  rpc3.settled = true;
  rpc3.cb({ ok: true, dataUrl: "data:image/png;base64,C" });
  await h.flushMicrotasks();
  assert.equal(h.getAnnotationHost().style.getPropertyValue("visibility"), "");
  assert.equal(h.draftHost.style.getPropertyValue("visibility"), "");
  assert.deepEqual(h.getFocusEvents(), [{ visible: true }]);

  // Late completion of superseded rpc2 must be a no-op.
  rpc2.settled = true;
  rpc2.cb({ ok: true, dataUrl: "data:image/png;base64,B" });
  await h.flushMicrotasks();
  assert.equal(h.getAnnotationHost().style.getPropertyValue("visibility"), "");
  assert.equal(h.draftHost.style.getPropertyValue("visibility"), "");

  // Stopping annotation mode while a capture RPC is still pending must unhide drafts immediately.
  h.clickTarget(elA);
  const timer4 = h.delayTimers[3];
  timer4.fired = true;
  timer4.fn();
  await h.flushMicrotasks();
  assert.equal(h.draftHost.style.getPropertyValue("visibility"), "hidden");
  h.world.__personaStopAnnotation();
  assert.equal(h.draftHost.style.getPropertyValue("visibility"), "", "stopAnnotation must restore draft visibility immediately");
});

test("bounded seeded state-machine model: annotation capture interleavings maintain visibility and RPC invariants", async () => {
  const mulberry32 = (seed) => {
    let a = seed >>> 0;
    return () => {
      a = (a + 0x6d2b79f5) >>> 0;
      let t = Math.imul(a ^ (a >>> 15), 1 | a);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  };

  for (const seed of [101, 202, 303, 404]) {
    const rand = mulberry32(seed);
    const h = createCaptureConcurrencyHarness();
    const visibleTarget = h.makeTarget("vis", { x: 10, y: 10, width: 100, height: 50 });
    const emptyTarget = h.makeTarget("empty", { x: 10, y: 10, width: 0, height: 0 });
    let active = false;
    let latestCaptureId = 0;
    // Track state of each logical capture: { id, phase: 'delay'|'rpc'|'done', rpcObj }
    let latest = null;
    const timersMeta = [];
    const rpcsMeta = [];

    const checkInvariants = (step) => {
      const expectHidden = active && latest !== null && latest.phase !== "done";
      const expectedVis = expectHidden ? "hidden" : "";
      assert.equal(
        h.draftHost.style.getPropertyValue("visibility"),
        expectedVis,
        `seed=${seed} step=${step}: draftHost visibility mismatch`,
      );
      if (active) {
        assert.equal(
          h.getAnnotationHost().style.getPropertyValue("visibility"),
          expectedVis,
          `seed=${seed} step=${step}: annotationHost visibility mismatch`,
        );
      }
    };

    for (let step = 0; step < 35; step++) {
      const pick = rand();
      const pendingDelay = timersMeta.filter((m) => !m.fired);
      const pendingRpc = rpcsMeta.filter((m) => !m.settled);

      if (!active) {
        assert.equal(h.world.__personaStartAnnotation(), true);
        active = true;
        latest = null;
      } else if (pick < 0.25) {
        // Trigger a new capture with a visible crop rect.
        const beforeTimers = h.delayTimers.length;
        h.clickTarget(visibleTarget);
        assert.equal(h.delayTimers.length, beforeTimers + 1);
        const cap = { id: ++latestCaptureId, phase: "delay" };
        latest = cap;
        timersMeta.push({ entry: h.delayTimers[beforeTimers], cap, fired: false });
      } else if (pick < 0.38) {
        // Trigger a capture with a 0x0 rect (no screenshot).
        h.clickTarget(emptyTarget);
        latest = { id: ++latestCaptureId, phase: "done" };
      } else if (pick < 0.62 && pendingDelay.length > 0) {
        const idx = Math.floor(rand() * pendingDelay.length);
        const item = pendingDelay[idx];
        item.fired = true;
        const rpcsBefore = h.pendingRpcs.length;
        item.entry.fired = true;
        item.entry.fn();
        await h.flushMicrotasks();
        const isCurrent = active && latest && latest.id === item.cap.id;
        if (isCurrent) {
          assert.equal(h.pendingRpcs.length, rpcsBefore + 1, `seed=${seed} step=${step}: active capture must send RPC`);
          item.cap.phase = "rpc";
          rpcsMeta.push({ rpc: h.pendingRpcs[rpcsBefore], cap: item.cap, settled: false });
        } else {
          assert.equal(h.pendingRpcs.length, rpcsBefore, `seed=${seed} step=${step}: superseded capture must not send RPC`);
          item.cap.phase = "done";
        }
      } else if (pick < 0.85 && pendingRpc.length > 0) {
        const idx = Math.floor(rand() * pendingRpc.length);
        const item = pendingRpc[idx];
        item.settled = true;
        item.rpc.settled = true;
        item.rpc.cb(rand() < 0.8 ? { ok: true, dataUrl: "data:image/png;base64,OK" } : { ok: false });
        await h.flushMicrotasks();
        item.cap.phase = "done";
      } else {
        h.world.__personaStopAnnotation();
        active = false;
        latest = null;
      }
      checkInvariants(step);
    }

    // Drain any remaining timers/RPCs after stop and verify no stray visibility corruption.
    h.world.__personaStopAnnotation();
    active = false;
    latest = null;
    for (const item of timersMeta) {
      if (!item.fired) { item.fired = true; item.entry.fn(); }
    }
    await h.flushMicrotasks();
    for (const item of rpcsMeta) {
      if (!item.settled) { item.settled = true; item.rpc.cb({ ok: true, dataUrl: "data:image/png;base64,LATE" }); }
    }
    await h.flushMicrotasks();
    checkInvariants("drain");
  }
});

test("SPA navigation before or during annotation submit keeps textarea enabled and shows an error instead of wedging", async () => {
  const h = createCaptureConcurrencyHarness();
  const el = h.makeTarget("el-nav", { x: 20, y: 30, width: 120, height: 40 });
  assert.equal(h.world.__personaStartAnnotation(), true);
  h.clickTarget(el);

  const composer1 = h.getShadow().querySelector(".composer");
  const ta1 = composer1.querySelector("textarea");
  const sendBtn1 = composer1.querySelector(".send");
  const addBtn1 = composer1.querySelector(".draft");
  const err1 = composer1.querySelector(".err");
  ta1.value = "important note to keep";

  // Click Send while shotPromise is still awaiting its delay timer, then navigate via SPA.
  sendBtn1.dispatch("click", { isTrusted: true });
  assert.equal(ta1.disabled, true);
  h.location.href = "https://example.com/page-b";

  // Finish the pending capture delay; shotPromise resolves null due to URL change.
  h.delayTimers[0].fired = true;
  h.delayTimers[0].fn();
  await h.flushMicrotasks();

  assert.equal(h.getSendCount(), 0, "must not send annotation after SPA navigation");
  assert.equal(ta1.disabled, false, "textarea must be re-enabled so the user can copy their note");
  assert.equal(sendBtn1.disabled, true);
  assert.equal(addBtn1.disabled, true);
  assert.equal(err1.hidden, false, "error banner must explain why sending stopped");
  assert.ok(err1.textContent.length > 0);

  // Also test clicking Send/Add after SPA navigation has already occurred.
  h.clickTarget(el);
  const composer2 = h.getShadow().querySelector(".composer");
  const ta2 = composer2.querySelector("textarea");
  const addBtn2 = composer2.querySelector(".draft");
  const sendBtn2 = composer2.querySelector(".send");
  const err2 = composer2.querySelector(".err");
  h.location.href = "https://example.com/page-c";
  addBtn2.dispatch("click", { isTrusted: true });
  assert.equal(ta2.disabled, false);
  assert.equal(sendBtn2.disabled, true);
  assert.equal(addBtn2.disabled, true);
  assert.equal(err2.hidden, false);
  assert.ok(err2.textContent.length > 0);

  h.world.__personaStopAnnotation();
});

test("in-flight annotation submission blocks dismissal, mode switches, Escape, and page re-picking until settled", async () => {
  const h = createCaptureConcurrencyHarness();
  let resolveSend;
  let locked = false;
  let calls = 0;
  h.world.PersonaDrafts.sender = () => ({
    locked: () => locked,
    send: () => {
      calls += 1;
      return new Promise((resolve) => { resolveSend = resolve; });
    },
  });

  const elA = h.makeTarget("el-a", { x: 20, y: 30, width: 120, height: 40 });
  const elB = h.makeTarget("el-b", { x: 160, y: 80, width: 120, height: 40 });
  assert.equal(h.world.__personaStartAnnotation(), true);
  h.clickTarget(elA);

  // Finish the screenshot capture so submit() enters sender.send().
  h.delayTimers[0].fired = true;
  h.delayTimers[0].fn();
  await h.flushMicrotasks();
  h.pendingRpcs[0].settled = true;
  h.pendingRpcs[0].cb({ ok: true, dataUrl: "data:image/png;base64,OK" });
  await h.flushMicrotasks();

  const shadow = h.getShadow();
  const bar = shadow.querySelector(".bar");
  const barButtons = bar._children.filter((c) => c.tagName === "BUTTON");
  const modeBtn = barButtons[0];
  const exitBtn = barButtons[1];
  const composer = shadow.querySelector(".composer");
  const ta = composer.querySelector("textarea");
  const cancelBtn = composer.querySelector(".cancel");
  const sendBtn = composer.querySelector(".send");
  const addBtn = composer.querySelector(".draft");
  const err = composer.querySelector(".err");

  sendBtn.dispatch("click", { isTrusted: true });
  await h.flushMicrotasks();
  assert.equal(calls, 1);
  assert.equal(cancelBtn.disabled, true, "composer Cancel button must be disabled while sending");
  assert.equal(modeBtn.disabled, true, "top-bar mode button must be disabled while sending");
  assert.equal(exitBtn.disabled, true, "top-bar Exit button must be disabled while sending");

  // None of Cancel, Exit, Mode toggle, Escape, or clicking another element may dismiss or replace the composer.
  cancelBtn.dispatch("click", { isTrusted: true });
  exitBtn.dispatch("click", { isTrusted: true });
  modeBtn.dispatch("click", { isTrusted: true, stopPropagation() {} });
  ta.dispatch("keydown", { isTrusted: true, key: "Escape", preventDefault() {}, stopPropagation() {} });
  h.docListeners.get("keydown")({ key: "Escape", composedPath: () => [], preventDefault() {}, stopPropagation() {} });
  h.clickTarget(elB);
  assert.equal(composer.isConnected, true, "in-flight composer must remain mounted");
  assert.equal(shadow.querySelector(".composer"), composer, "page click must not replace in-flight composer");
  assert.equal(modeBtn.classList.contains?.("mode-on") ?? false, false);

  // Uncertain failure re-enables Cancel, top bar, and Retry while keeping locked controls disabled.
  locked = true;
  resolveSend({ ok: false, error: "Network uncertain" });
  await h.flushMicrotasks();
  assert.equal(composer.isConnected, true);
  assert.equal(cancelBtn.disabled, false, "Cancel must re-enable after failed send");
  assert.equal(modeBtn.disabled, false, "top-bar mode button must re-enable after failed send");
  assert.equal(exitBtn.disabled, false, "top-bar Exit button must re-enable after failed send");
  assert.equal(sendBtn.disabled, false, "Retry button must re-enable after failed send");
  assert.equal(addBtn.disabled, true, "Draft button stays locked when sender is locked");
  assert.equal(ta.disabled, true, "Textarea stays locked when sender is locked");
  assert.equal(err.hidden, false);
  assert.equal(err.textContent, "Network uncertain");

  // Once settled, Cancel cleanly exits annotation mode.
  cancelBtn.dispatch("click", { isTrusted: true });
  assert.equal(composer.isConnected, false);
});

test("annotation submit recovers from unexpected sender rejection, missing toast hook, and detached stale settlement", async () => {
  const h = createCaptureConcurrencyHarness();
  let nextAction = () => Promise.reject(new Error("transport crashed"));
  h.world.PersonaDrafts.sender = () => ({
    locked: () => false,
    send: () => nextAction(),
  });
  h.world.__personaAnnotationSent = undefined;

  const el = h.makeTarget("el-reject", { x: 20, y: 30, width: 120, height: 40 });
  assert.equal(h.world.__personaStartAnnotation(), true);
  h.clickTarget(el);
  h.delayTimers[0].fired = true;
  h.delayTimers[0].fn();
  await h.flushMicrotasks();
  h.pendingRpcs[0].settled = true;
  h.pendingRpcs[0].cb({ ok: false });
  await h.flushMicrotasks();

  const shadow1 = h.getShadow();
  const composer1 = shadow1.querySelector(".composer");
  const cancelBtn1 = composer1.querySelector(".cancel");
  const sendBtn1 = composer1.querySelector(".send");
  const addBtn1 = composer1.querySelector(".draft");
  const ta1 = composer1.querySelector("textarea");
  const err1 = composer1.querySelector(".err");

  // Rejected sender.send must not leave controls wedged.
  sendBtn1.dispatch("click", { isTrusted: true });
  await h.flushMicrotasks();
  assert.equal(cancelBtn1.disabled, false);
  assert.equal(sendBtn1.disabled, false);
  assert.equal(addBtn1.disabled, false);
  assert.equal(ta1.disabled, false);
  assert.equal(err1.hidden, false);
  assert.equal(err1.textContent, "transport crashed");

  // Succeeding without __personaAnnotationSent hook must close cleanly without throwing.
  nextAction = () => Promise.resolve({ ok: true });
  sendBtn1.dispatch("click", { isTrusted: true });
  await h.flushMicrotasks();
  assert.equal(composer1.isConnected, false);

  // Programmatic stop during send1 + starting send2: late settlement of detached send1 must not unlock send2.
  let resolveSend1;
  let resolveSend2;
  nextAction = () => new Promise((resolve) => { resolveSend1 = resolve; });
  assert.equal(h.world.__personaStartAnnotation(), true);
  h.clickTarget(h.makeTarget("el-s1", { x: 0, y: 0, width: 0, height: 0 }));
  const composerA = h.getShadow().querySelector(".composer");
  composerA.querySelector(".send").dispatch("click", { isTrusted: true });
  await h.flushMicrotasks();
  h.world.__personaStopAnnotation();

  nextAction = () => new Promise((resolve) => { resolveSend2 = resolve; });
  assert.equal(h.world.__personaStartAnnotation(), true);
  h.clickTarget(h.makeTarget("el-s2", { x: 0, y: 0, width: 0, height: 0 }));
  const composerB = h.getShadow().querySelector(".composer");
  const cancelBtnB = composerB.querySelector(".cancel");
  composerB.querySelector(".send").dispatch("click", { isTrusted: true });
  await h.flushMicrotasks();
  assert.equal(cancelBtnB.disabled, true);

  // Late settlement of detached send1 must not clear composerSending for composerB.
  resolveSend1({ ok: false, error: "stale" });
  await h.flushMicrotasks();
  cancelBtnB.dispatch("click", { isTrusted: true });
  assert.equal(composerB.isConnected, true, "detached send1 settlement must not unlock active composerB");

  resolveSend2({ ok: true });
  await h.flushMicrotasks();
  assert.equal(composerB.isConnected, false);
});

test("Add to drafts awaits an in-flight screenshot capture instead of aborting it and guards SPA navigation", async () => {
  const h = createCaptureConcurrencyHarness();
  const added = [];
  const origAdd = h.world.PersonaDrafts.add;
  let nextAddError = "";
  h.world.PersonaDrafts.add = (data, anchor, image) => {
    if (nextAddError) return nextAddError;
    added.push({ data, anchor, images: image?.() || [] });
    return origAdd(data, anchor, image);
  };

  const el = h.makeTarget("el-quick-draft", { x: 20, y: 30, width: 120, height: 40 });
  assert.equal(h.world.__personaStartAnnotation(), true);
  h.clickTarget(el);

  const composer = h.getShadow().querySelector(".composer");
  const ta = composer.querySelector("textarea");
  const addBtn = composer.querySelector(".draft");
  const sendBtn = composer.querySelector(".send");
  const cancelBtn = composer.querySelector(".cancel");
  ta.value = "capture me";

  // Click Add to drafts BEFORE the 60ms capture delay + screenshot RPC finishes.
  addBtn.dispatch("click", { isTrusted: true });
  assert.equal(added.length, 0, "draft must wait for in-flight screenshot capture before committing");
  assert.equal(composer.isConnected, true, "composer must stay mounted until capture completes");
  assert.equal(addBtn.disabled, true, "Add to drafts button must lock while awaiting screenshot");
  assert.equal(sendBtn.disabled, true);
  assert.equal(cancelBtn.disabled, true);

  // Duplicate click while awaiting must be ignored.
  addBtn.dispatch("click", { isTrusted: true });

  // Complete capture delay + screenshot RPC.
  h.delayTimers[0].fired = true;
  h.delayTimers[0].fn();
  await h.flushMicrotasks();
  assert.equal(h.pendingRpcs.length, 1, "capture must not be aborted before persona.captureScreenshot runs");
  h.pendingRpcs[0].settled = true;
  h.pendingRpcs[0].cb({ ok: true, dataUrl: "data:image/png;base64,FULL" });
  await h.flushMicrotasks();

  assert.equal(added.length, 1, "draft must be added once capture finishes");
  assert.equal(added[0].data.comment, "capture me");
  assert.deepEqual(JSON.parse(JSON.stringify(added[0].images)), [{ mime: "image/jpeg", data: "AA" }], "draft must keep the cropped screenshot");
  assert.equal(composer.isConnected, false, "annotation mode must close after draft is added");

  // Case 2: If drafts.add returns a budget error after capture finishes, controls must unlock and show error.
  nextAddError = "errorBatchBudget";
  assert.equal(h.world.__personaStartAnnotation(), true);
  h.clickTarget(el);
  const composer2 = h.getShadow().querySelector(".composer");
  const addBtn2 = composer2.querySelector(".draft");
  const sendBtn2 = composer2.querySelector(".send");
  const cancelBtn2 = composer2.querySelector(".cancel");
  const ta2 = composer2.querySelector("textarea");
  const err2 = composer2.querySelector(".err");
  addBtn2.dispatch("click", { isTrusted: true });
  h.delayTimers[1].fired = true;
  h.delayTimers[1].fn();
  await h.flushMicrotasks();
  h.pendingRpcs[1].settled = true;
  h.pendingRpcs[1].cb({ ok: true, dataUrl: "data:image/png;base64,FULL" });
  await h.flushMicrotasks();
  assert.equal(composer2.isConnected, true);
  assert.equal(err2.hidden, false);
  assert.equal(err2.textContent, "errorBatchBudget");
  assert.equal(addBtn2.disabled, false);
  assert.equal(sendBtn2.disabled, false);
  assert.equal(cancelBtn2.disabled, false);
  assert.equal(ta2.disabled, false);
  h.world.__personaStopAnnotation();

  // Case 3: SPA navigation while Add to drafts awaits capture must abort adding the draft and keep textarea readable.
  nextAddError = "";
  assert.equal(h.world.__personaStartAnnotation(), true);
  h.clickTarget(el);
  const composer3 = h.getShadow().querySelector(".composer");
  const addBtn3 = composer3.querySelector(".draft");
  const ta3 = composer3.querySelector("textarea");
  const err3 = composer3.querySelector(".err");
  ta3.value = "unsaved draft note";
  addBtn3.dispatch("click", { isTrusted: true });
  h.location.href = "https://example.com/page-b";
  h.delayTimers[2].fired = true;
  h.delayTimers[2].fn();
  await h.flushMicrotasks();
  assert.equal(added.length, 1, "must not add stale draft after SPA navigation");
  assert.equal(ta3.disabled, false, "textarea must unlock so user can copy note");
  assert.equal(err3.hidden, false);
  h.world.__personaStopAnnotation();
});
