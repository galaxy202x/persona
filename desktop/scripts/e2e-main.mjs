import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { app, BaseWindow, BrowserWindow, ipcMain, dialog, nativeTheme, Notification, powerMonitor, powerSaveBlocker, shell, Tray, webContents } from "electron";
import { buildViewportProbeScript, waitForTargetInViewport } from "./e2e-viewport.mjs";

/**
 * Development-only end-to-end acceptance smoke for the desktop shell (#6770).
 *
 * This file is Electron's entry point instead of dist/main.js: it puts observers on the main-process boundary, then
 * loads the unmodified production main module and drives the real window. It is never packaged (electron-builder
 * ships dist/ only), refuses to run packaged or without its explicit switch, exposes nothing to the hub renderer and
 * adds no IPC channel: the renderer keeps exactly the production preload.
 *
 * What is replaced, and why a headless runner needs it:
 * - `Notification.prototype.show` / `close` record the request instead of asking the OS notification center, which a
 *   headless runner cannot show or click. Everything up to that call is production code (web → preload → IPC →
 *   DesktopNotifications), and a click is simulated by emitting the notification's own `click` event.
 * - `Notification.isSupported` and `powerMonitor.getSystemIdleTime` answer "supported" and "just used": a runner has
 *   no notification service and nobody at the keyboard. Lock and unlock are the power monitor's own events, emitted.
 * - `shell.openExternal` records the address instead of starting a browser.
 * - `NotchIsland.prototype.setState` is only observed (it still runs, island.ts): the island draws only on a Mac, but
 *   what it keeps, the rows of the web's last state, is checked across a hub change on every runner.
 */
const output = process.env.PERSONA_DESKTOP_E2E ? resolve(process.env.PERSONA_DESKTOP_E2E) : "";
const scenario = process.env.PERSONA_DESKTOP_E2E_SCENARIO ?? "";
const hubURL = process.env.PERSONA_DESKTOP_E2E_HUB_URL ?? "";
const restart = process.env.PERSONA_DESKTOP_E2E_RESTART === "1";
const otherHubURL = process.env.PERSONA_DESKTOP_E2E_OTHER_HUB_URL ?? "";
const mock = process.env.PERSONA_DESKTOP_E2E_MOCK ?? "";
const otherMock = process.env.PERSONA_DESKTOP_E2E_OTHER_MOCK ?? "";
const token = process.env.PERSONA_DESKTOP_E2E_TOKEN ?? ""; // a temporary pairing code, as `personad hub pair` makes
const otherToken = process.env.PERSONA_DESKTOP_E2E_OTHER_TOKEN ?? "";
let card; // a pending permission or question card of the synthetic hub, chosen by the caller
try { card = JSON.parse(process.env.PERSONA_DESKTOP_E2E_CARD ?? "null"); } catch { card = undefined; }
// The link that starts the app (#10282): macOS hands it over as open-url before any window exists (emitted below).
const coldLink = scenario === "root" && card?.session_id
  ? `persona://open/s/${encodeURIComponent(card.machine_id)}/${encodeURIComponent(card.session_id)}` : undefined;
const local = value => /^http:\/\/127\.0\.0\.1:\d+\//.test(value);
const otherHub = otherHubURL ? new URL(otherHubURL) : undefined;
const headless = process.platform === "linux" && !process.env.DISPLAY && !process.env.WAYLAND_DISPLAY;
if (app.isPackaged || !output || !process.argv.includes("--desktop-e2e") || !["root", "subpath", "hub-change", "hub-prefix-parent", "multi-hub"].includes(scenario) || !local(hubURL) || !local(`${mock}/`) || !token || (["hub-change", "hub-prefix-parent", "multi-hub"].includes(scenario) && (!otherHub || !otherToken || !local(`${otherMock}/`)))) {
  console.error("desktop e2e: refused (development-only; needs --desktop-e2e, an output directory and a local synthetic hub)");
  process.exit(2);
}

const hub = new URL(hubURL);
const startupHub = restart ? otherHub : hub;
if (!startupHub || (restart && (scenario !== "multi-hub" || process.env.PERSONA_HUB_URL !== undefined))) {
  throw new Error("The restart smoke must use the existing desktop profile without a Hub override");
}
// A disposable smoke profile does not register Persona as a protocol handler on this computer.
app.setAsDefaultProtocolClient = () => true;
const prefix = hub.pathname.replace(/\/$/, ""); // "" at the root; unchanged for the whole scenario
const DEVICE = "Persona desktop";
const shown = []; // notifications that reached Notification.show()
const closed = [];
const external = []; // addresses handed to the system browser
let island; // the shell's notch island (island.ts), seen with the web's first state
/** The rows the island keeps: the web's last ones, none once their page is gone. */
const islandRows = () => island?.state.rows.length ?? 0;
/** What a Mac draws: the island's page from the shell's own scheme, as a packaged app must load it (its fuses keep
 *  file:// out of the asar), with its stylesheet (the pill opaque and near black, whatever its exact shade: #050506
 *  since #14553; transparent without the stylesheet) and its script (the leading count). */
async function islandDrawn() {
  const w = island?.window;
  if (!w || w.isDestroyed()) throw new Error("no island window");
  const url = w.webContents.getURL();
  const seen = w.webContents.isLoading() ? { loading: true } : await w.webContents.executeJavaScript(
    "({ pill: getComputedStyle(document.querySelector('#island')).backgroundColor, left: document.querySelector('#left').textContent })");
  const pill = /^rgb\((\d+), (\d+), (\d+)\)$/.exec(seen.pill ?? "");
  if (url !== "persona-island://app/island.html" || !pill || pill.slice(1).some(c => Number(c) > 16) || !/^\d+\+?$/.test(seen.left ?? "")) {
    throw new Error(`the island's page at ${url} shows ${JSON.stringify(seen)}`);
  }
  return seen;
}
// Test-only view facades: the production preload and bridge are unchanged.
const observedHubWindows = new WeakMap();
function allWindows() {
  const windows = BrowserWindow.getAllWindows();
  for (const host of BaseWindow.getAllWindows()) {
    if (windows.includes(host)) continue;
    for (const view of host.contentView.children) {
      const contents = view.webContents;
      if (!contents || contents.isDestroyed() || !/^https?:/.test(contents.getURL())) continue;
      let window = observedHubWindows.get(contents);
      if (!window) {
        window = new Proxy(host, { get(target, key) {
          if (key === "webContents") return contents;
          if (key === "isDestroyed") return () => contents.isDestroyed() || host.isDestroyed();
          if (key === "isVisible") return () => view.getVisible() && host.isVisible();
          if (key === "loadURL") return contents.loadURL.bind(contents);
          const value = Reflect.get(target, key);
          return typeof value === "function" ? value.bind(target) : value;
        } });
        observedHubWindows.set(contents, window);
      }
      windows.push(window);
    }
  }
  return windows;
}
const focusedContents = [];
const hubSwitchRequests = [];
app.on("web-contents-created", (_event, contents) => {
  contents.on("focus", () => focusedContents.push(contents.id));
  const ipc = contents.ipc;
  const handle = ipc.handle.bind(ipc);
  ipc.handle = (channel, handler) => handle(channel, async (...args) => {
    const result = await handler(...args);
    if (channel === "desktop:switch-hub") {
      hubSwitchRequests.push({ url: safeURL(args[1]), managerId: args[2]?.managerId });
      hubSwitchResults.push(result);
    }
    return result;
  });
  const on = ipc.on.bind(ipc);
  ipc.on = (channel, listener) => on(channel, (event, ...args) => {
    const result = listener(event, ...args);
    if (channel === "desktop:presence" || channel === "desktop:notification-permission") recordPresence("ipc-result", { channel, reply: event.returnValue });
    return result;
  });
  contents.on("did-finish-load", () => {
    if (!headless || !/^https?:/.test(contents.getURL())) return;
    const window = allWindows().find(w => w.webContents === contents);
    window?.setBounds({ x: 0, y: 0, width: 1280, height: 840 });
  });
  on("desktop:notify", (_event, value) => { if (value && typeof value === "object") notifyRequests.push({ title: value.title, body: value.body, tag: value.tag, route: value.route }); });
  on("desktop:badge", (_event, value) => { if (win?.webContents === contents) badges.push(value); });
});
const notifyRequests = []; // what the renderer asked for over the production IPC
const badges = []; // every count the renderer sent
const shellBadges = new Map();
let latestShellBadge;
const setBadgeCount = app.setBadgeCount.bind(app);
app.setBadgeCount = count => {
  latestShellBadge = count;
  shellBadges.set(shellBadges.size, count);
  return setBadgeCount(count);
};
let liveBlocker;
const startBlocking = powerSaveBlocker.start.bind(powerSaveBlocker);
powerSaveBlocker.start = kind => { liveBlocker = startBlocking(kind); return liveBlocker; };
const hubSwitchResults = [];
const productionHandle = ipcMain.handle.bind(ipcMain);
ipcMain.handle = (channel, handler) => productionHandle(channel, async (...args) => {
  const result = await handler(...args);
  if (channel === "desktop:switch-hub") hubSwitchResults.push(result);
  return result;
});
const localSettings = []; // the shell-owned options window, observed without exposing it to the hub page
const presenceDiagnostics = [];
const safeURL = value => {
  try { const url = new URL(value); return `${url.origin}${url.pathname}`; } catch { return ""; }
};
const recordPresence = (kind, value) => presenceDiagnostics.push({ kind, at: Date.now(), ...value });
app.on("browser-window-created", (_event, window) => {
  recordPresence("window-created", { visible: window.isVisible(), focused: window.isFocused(), destroyed: window.isDestroyed() });
  window.once("ready-to-show", () => recordPresence("ready-to-show", { visible: window.isVisible(), focused: window.isFocused(), destroyed: window.isDestroyed() }));
  window.once("closed", () => recordPresence("window-closed", { destroyed: window.isDestroyed() }));
  const record = url => {
    if (url.endsWith("/setup.html") && !localSettings.includes(window)) {
      localSettings.push(window);
      // Chromium's headless platform gives new native windows a 1x1 off-screen frame. Exercise the same request the
      // person made by making that test window visible; on native runners production show()/focus() already did this.
      if (headless) {
        window.setBounds({ x: 0, y: 0, width: 720, height: 640 });
        window.show();
      }
    }
    if (headless && !url.endsWith("/setup.html") && !url.startsWith("devtools:") && window.getBounds().width < 600) {
      // A replacement hub window has the same headless sizing issue as the first one.
      window.setBounds({ x: 0, y: 0, width: 1280, height: 840 });
      window.show();
      window.focus();
    }
  };
  window.webContents.on("did-start-navigation", (_event, url) => record(url));
  record(window.webContents.getURL());
});
Notification.isSupported = () => true;
Notification.prototype.show = function show() { shown.push({ title: this.title, body: this.body, notification: this }); };
Notification.prototype.close = function close() { closed.push(this.title); };
powerMonitor.getSystemIdleTime = () => 0;
const productionOn = ipcMain.on.bind(ipcMain);
ipcMain.on = (channel, listener) => productionOn(channel, (event, ...args) => {
  const result = listener(event, ...args);
  if (channel === "desktop:presence" || channel === "desktop:notification-permission") recordPresence("ipc-result", { channel, reply: event.returnValue, supported: Notification.isSupported(), idle: powerMonitor.getSystemIdleTime(), destroyed: win.isDestroyed(), focused: win.isFocused(), visible: win.isVisible(), page: safeURL(event.senderFrame.url) });
  return result;
});
shell.openExternal = async url => { external.push(String(url)); };
// Linux is not a shipping platform, and GTK cannot build the tray's menu without a display server: on a headless
// build machine the tray keeps its icon and click, and its menu is left out. macOS and Windows run it unchanged.
if (headless) Tray.prototype.setContextMenu = () => {};

const steps = [];
const shots = [];
let win;
const sleep = ms => new Promise(done => setTimeout(done, ms));
const page = code => win.webContents.executeJavaScript(code, true);

/** Polls a real condition (DOM, main-process state or the synthetic hub); never a fixed wait. */
async function until(label, probe, timeout = 30_000) {
  const deadline = Date.now() + timeout;
  let last;
  for (;;) {
    try { last = await probe(); if (last) return last; } catch (error) { last = String(error); }
    if (Date.now() > deadline) throw new Error(`${label}: not reached in ${timeout} ms (last: ${JSON.stringify(last)?.slice(0, 300)})`);
    await sleep(100);
  }
}

async function step(name, run) {
  const started = Date.now();
  try {
    const detail = await run();
    steps.push({ name, ok: true, ms: Date.now() - started, ...(detail ? { detail } : {}) });
  } catch (error) {
    steps.push({ name, ok: false, ms: Date.now() - started, error: error instanceof Error ? error.message : String(error) });
    throw error;
  }
}

/** The synthetic hub's own control endpoints (/mock/…), which take no credential; this process never holds a device token. */
async function hubGet(path, address = mock) {
  const response = await fetch(`${address}${path}`, { signal: AbortSignal.timeout(5000) });
  if (!response.ok) throw new Error(`${path.split("?")[0]} answered ${response.status}`);
  return response.json();
}

/** The settled frame of the screen: fonts in, no entrance transition still running. */
async function shot(name) {
  await until(`${name} settled`, () => page("document.fonts.status === 'loaded' && document.getAnimations().every(a => a.playState !== 'running' || a.effect?.getComputedTiming().iterations === Infinity)"), 15_000);
  const image = await win.webContents.capturePage();
  const size = image.getSize();
  if (size.width < 600 || size.height < 400) throw new Error(`${name}: the captured page is ${size.width}x${size.height}`);
  await writeFile(join(output, `${name}.png`), image.toPNG());
  // What the page held when it was captured, so a verdict can be checked against the picture.
  const dom = await page("({title: document.title, heading: document.querySelector('header h1, main h1, h1')?.textContent?.trim().slice(0, 80) ?? '', testids: [...new Set([...document.querySelectorAll('[data-testid]')].map(e => e.dataset.testid))].slice(0, 40), links: document.querySelectorAll('a[href]').length, buttons: document.querySelectorAll('button').length})");
  shots.push({ name: `${name}.png`, ...size, ...dom });
}

/** In-app navigation as the router sees a link: the address changes, the page does not reload. */
const go = route => page(`history.pushState({}, "", ${JSON.stringify(prefix + route)}); window.dispatchEvent(new PopStateEvent("popstate")); true`);
const text = () => page("document.body.innerText");
const path = () => page("location.pathname");
/** The Needs-you count the web shows: the "(n)" its tab title starts with (lib/attention.ts tabTitle). */
const webCount = () => page("Number(/^\\((\\d+)\\)/.exec(document.title)?.[1] ?? 0)");
const lastBadge = () => badges[badges.length - 1];
let activeMock = mock;
const desktops = () => hubGet("/mock/desktops", activeMock);
const signedIn = () => page("!!window.personaDesktop && !location.search.includes('token') && !document.querySelector('input[type=password]') && !!document.querySelector('nav a[href], aside a[href]')");

async function signIn() {
  await step("signed out: the hub's own sign-in page", async () => {
    await until("sign-in page", () => page("!!document.querySelector('input[type=\"password\"]') || document.body.innerText.includes('Let this browser in from a device')"));
    if (!(await path()).startsWith(`${prefix}/`)) throw new Error(`the sign-in page is at ${await path()}`);
    await shot("01-sign-in");
  });
  await step("sign-in through the pairing deep link", async () => {
    // The production path of persona://pair: second-instance → navigateFromDeepLink → the hub's own sign-in exchange.
    app.emit("second-instance", {}, [`persona://pair?url=${encodeURIComponent(hub.href)}&token=${encodeURIComponent(token)}`]);
    await until("signed-in page", signedIn);
    const bridge = await page("({version: window.personaDesktop.version, platform: window.personaDesktop.platform, deviceName: window.personaDesktop.deviceName, keys: Object.keys(window.personaDesktop).sort()})");
    if (bridge.version !== 1 || bridge.deviceName !== DEVICE) throw new Error(`unexpected bridge ${JSON.stringify(bridge)}`);
    if (await page("typeof require !== 'undefined' || typeof process !== 'undefined'")) throw new Error("the hub page can reach Node");
    return { bridge: bridge.keys, platform: bridge.platform };
  });
}

async function screen(name, route, ready, file) {
  await step(name, async () => {
    await go(route);
    await until(`${name} DOM`, async () => (await path()) === prefix + route.split("?")[0] && page(ready));
    if (file) await shot(file);
    return { path: await path() };
  });
}

/** The switch in Settings › Notifications is this page's own storage flag (lib/notify.ts); set it the way the page reads it. */
async function enableNotifications() {
  await step("register_desktop on the authenticated socket", async () => {
    await page("localStorage.setItem('persona.systemNotify', '1'); window.dispatchEvent(new StorageEvent('storage', {key: 'persona.systemNotify'})); true");
    const state = await until("registration at the hub", async () => { const s = await desktops(); return s.registered.includes(DEVICE) && s; });
    if (await page("window.personaDesktop.notificationPermission()") !== "granted") throw new Error("the bridge does not report notifications as granted");
    return { registered: state.registered };
  });
}

async function lockWithdraws(expected) {
  await step(`lock withdraws the registration (${expected})`, async () => {
    const before = (await desktops()).log.length;
    powerMonitor.emit("lock-screen");
    const state = await until("withdrawal at the hub", async () => { const s = await desktops(); return s.registered.length === 0 && s; });
    const events = state.log.slice(before).map(entry => entry.event);
    if (!events.includes(expected)) throw new Error(`withdrawn by ${JSON.stringify(events)}, expected ${expected}`);
    const presence = await page("window.personaDesktop.desktopPresence()");
    if (presence.active || presence.notifies) throw new Error(`presence while locked: ${JSON.stringify(presence)}`);
    return { events };
  });
  await step("unlock registers again", async () => {
    powerMonitor.emit("unlock-screen");
    const state = await until("registration after unlock", async () => { const s = await desktops(); return s.registered.includes(DEVICE) && s; });
    return { events: state.log.map(entry => entry.event) };
  });
}

async function chatAndAgents() {
  // The conversation the hub holds is on the page (a message of the person's and a reply) and the composer can send.
  const chat = "!!document.querySelector('main [data-chat-content] [data-user-bubble]') && !!document.querySelector('main [data-chat-content] [data-answer]') && !!document.querySelector('[data-testid=\"composer-send\"]')";
  await step("main chat (Persona), light", async () => {
    nativeTheme.themeSource = "light";
    await go("/");
    await until("chat DOM", async () => (await path()) === `${prefix}/` && page(chat));
    await until("light theme", () => page("!matchMedia('(prefers-color-scheme: dark)').matches"));
    await shot("02-chat-light");
  });
  await step("main chat (Persona), dark", async () => {
    nativeTheme.themeSource = "dark";
    await until("dark theme", () => page("matchMedia('(prefers-color-scheme: dark)').matches"));
    await shot("03-chat-dark");
    nativeTheme.themeSource = "light";
    await until("light theme", () => page("!matchMedia('(prefers-color-scheme: dark)').matches"));
  });
  // The hub's agents are listed in the page itself (not only the sidebar), each row a link to its session.
  // #26611 replaced the /agents in-main tree with the lazy AgentsDirectory: rows are
  // `li[data-agent-directory-row]` (list `[data-testid="agents-directory-list"]`), not the old
  // SidebarTree `[data-tree-branch-row]`. Keep the session-link assertion so the row's anchor contract
  // (`/s/<machine>/<session>` or a `/t/` terminal route) is still exercised (#26692).
  await screen("Agents list", "/agents", "!!document.querySelector('main [data-agent-directory-row]') && document.querySelectorAll('main a[href*=\"/s/\"], main a[href*=\"/t/\"]').length > 0", "04-agents");
}

async function rootScenario() {
  await signIn();
  await step("the persona:// link that started the app opens its page once the page listens", async () => {
    // The signed-out page did not listen, so the route waited through sign-in for the app (page-routes.ts).
    if (!coldLink) throw new Error("no cold-start link: the synthetic hub has no pending card");
    await until("cold-start route", async () => (await path()).startsWith(`${prefix}/`) && (await path()).endsWith(`/${card.session_id}`));
    const there = await path();
    await go("/"); // the steps after this one start where sign-in leaves the page
    return { path: there };
  });
  await enableNotifications();
  await chatAndAgents();
  await step("Agent session with a waiting card", async () => {
    if (!card?.session_id) throw new Error("the synthetic hub has no pending permission or question card");
    const route = `/s/${card.machine_id}/${card.session_id}`;
    await go(route);
    // The router may show the session inside its terminal tab's address; the session id stays the last segment.
    const there = async () => (await path()).startsWith(`${prefix}/`) && (await path()).endsWith(`/${card.session_id}`);
    await until("session card DOM", async () => await there() && page(`!!document.querySelector('main [data-card=${JSON.stringify(card.id)}] button') && !!document.querySelector('main [data-card-actions]')`));
    await shot("05-session-card");
    return { kind: card.kind, path: await path() };
  });
  await screen("Inbox", "/inbox", "document.querySelectorAll('main [data-inbox-list-scroll] [data-item]').length > 0", "06-inbox");
  await screen("To-dos", "/todos", "document.querySelectorAll('main ul li a[href*=\"id=\"]').length > 0 && /To-dos/.test(document.querySelector('main h1')?.textContent || '')", "07-todos");
  // #27498 routes a confirmed legacy Manager to the read-only link list
  // (TodosLinkPages.TodoLinkList), not the old master-detail Todos workbench:
  // rows are plain anchors and opening one renders the standalone detail.
  await step("legacy To-dos row opens its read-only detail", async () => {
    const firstTitle = await page("document.querySelector('main ul li a > span')?.textContent?.trim() ?? ''");
    if (!firstTitle) throw new Error("first legacy todo row title missing");
    await page("document.querySelector('main ul li a').click(); true");
    // `path()` is pathname-only; the detail id lives in the ?id= query.
    await until("legacy todo detail DOM", async () => page("location.search.includes('id=') && !!document.querySelector('main h2')"));
    const detailTitle = await page("document.querySelector('main h2')?.textContent?.trim() ?? ''");
    if (!detailTitle || !detailTitle.includes(firstTitle)) throw new Error(`detail title ${JSON.stringify(detailTitle)} does not match row ${JSON.stringify(firstTitle)}`);
    await shot("07b-todo-detail");
    return { firstTitle, detailTitle };
  });
  await step("signed-in desktop options keep the hub session and Link separate", async () => {
    await go("/settings?tab=appearance");
    await until("appearance choices", () => page("[...document.querySelectorAll('[data-settings-row=\"theme\"] button[aria-pressed]')].length === 3"));
    await shot("08-settings-light");
    nativeTheme.themeSource = "dark";
    await page("[...document.querySelectorAll('[data-settings-row=\"theme\"] button[aria-pressed]')].find(b => b.textContent.trim() === 'Dark').click(); true");
    await until("the app's Dark choice is selected", () => page("document.documentElement.classList.contains('dark') && [...document.querySelectorAll('[data-settings-row=\"theme\"] button[aria-pressed]')].some(b => b.getAttribute('aria-pressed') === 'true' && b.textContent.trim() === 'Dark')"));
    await shot("09-settings-dark");
    nativeTheme.themeSource = "light";
    await page("[...document.querySelectorAll('[data-settings-row=\"theme\"] button[aria-pressed]')].find(b => b.textContent.trim() === 'Light').click(); true");
    await until("the app's Light choice is selected", () => page("!document.documentElement.classList.contains('dark') && [...document.querySelectorAll('[data-settings-row=\"theme\"] button[aria-pressed]')].some(b => b.getAttribute('aria-pressed') === 'true' && b.textContent.trim() === 'Light')"));
    // Settings v2 GA (#27722) moved DesktopSettings (the data-settings-group="desktop-options"
    // group) from General to the Devices category; bare /settings is General again (#28213).
    await go("/settings?tab=devices");
    await revealDesktopOptions();
    const before = localSettings.length;
    await waitForTargetInViewport({
      label: "settings entry in the captured viewport",
      probe: ({ scroll }) => page(buildViewportProbeScript({
        targetSelector: '[data-settings-group="desktop-options"]',
        controlSelector: "[data-row]",
        scroll,
      })),
    });
    await page("document.querySelector('[data-settings-group=\"desktop-options\"] [data-row]').click(); true");
    const options = await until("local options window", () => localSettings[before]);
    options.show();
    await until("visible settled local options", async () => options.isVisible() && options.getBounds().width >= 600 && await options.webContents.executeJavaScript("document.fonts.status === 'loaded' && (document.querySelector('details').open = true)"));
    await until("absent-Link explanation", () => options.webContents.executeJavaScript("document.querySelector('#link-state').textContent.includes('not installed') && !!document.querySelector('#link-install-guide') && !document.querySelector('#link-install-guide').hidden"));
    const image = await options.webContents.capturePage();
    if (image.getSize().width < 600 || image.getSize().height < 400) throw new Error(`local options capture ${JSON.stringify(image.getSize())}`);
    await writeFile(join(output, "10-local-options.png"), image.toPNG());
    const boundary = await options.webContents.executeJavaScript("({node: typeof require !== 'undefined', hub: !!window.personaDesktop, commands: Object.keys(window.desktopSetup).sort()})");
    if (boundary.node || boundary.hub) throw new Error(`local window boundary ${JSON.stringify(boundary)}`);
    options.close();
    await until("hub window stays signed in", async () => !win.isDestroyed() && await signedIn() && (await path()) === `${prefix}/settings`);
    const login = await page("window.personaDesktop.getLaunchAtLogin()");
    if (typeof login.enabled !== "boolean") throw new Error(`the hub window lost its login-item IPC: ${JSON.stringify(login)}`);
    const setLogin = await page(`window.personaDesktop.setLaunchAtLogin(${JSON.stringify(login.enabled)})`);
    if (typeof setLogin.enabled !== "boolean") throw new Error(`the hub window lost its login-item setter: ${JSON.stringify(setLogin)}`);
    return { localWindows: localSettings.length, boundary, hubPath: await path() };
  });
  await step("the notch island turns on and off and keeps the app in the Dock", async () => {
    // Only a Mac draws it (#7669). Electron's default for a window over full-screen apps would make the whole app a
    // background one, without its Dock icon and badge.
    const mac = process.platform === "darwin";
    const before = await page("window.personaDesktop.getIsland()");
    if (before.supported !== mac || before.enabled) throw new Error(`the island before anyone turned it on: ${JSON.stringify(before)}`);
    const on = await page("window.personaDesktop.setIslandEnabled(true)");
    const dock = mac ? app.dock.isVisible() : undefined;
    const off = await page("window.personaDesktop.setIslandEnabled(false)");
    if (on.enabled !== mac || off.enabled) throw new Error(`the island answered ${JSON.stringify(on)}, then ${JSON.stringify(off)}`);
    if (dock === false) throw new Error("turning the island on took the app out of the Dock");
    return { on, off, ...(dock !== undefined ? { dock } : {}) };
  });

  let target;

  await step("window closed to the tray", async () => {
    await go("/");
    await until("chat again", async () => (await path()) === `${prefix}/`);
    await until("badge matches the web", async () => lastBadge() !== undefined && lastBadge() === await webCount());
    win.close();
    await until("hidden window", () => !win.isDestroyed() && !win.isVisible());
    return { visible: win.isVisible(), destroyed: win.isDestroyed(), badge: lastBadge() };
  });
  await step("a new Needs-you item reaches the main process as a notification", async () => {
    const before = { badge: lastBadge(), notify: notifyRequests.length, shown: shown.length };
    const bump = await hubGet("/mock/bump?what=screen", activeMock);
    const route = `${prefix}/s/${bump.key}`;
    const request = await until("notification request", () =>
      notifyRequests.slice(before.notify).find(n => n.route === `${route}?view=chat`));
    if (!request.title || !request.tag.includes(bump.key)) throw new Error(`unexpected request ${JSON.stringify(request)}`);
    target = await until("Notification.show", () => shown.slice(before.shown).find(n => n.title === request.title));
    await until("badge after the new item", async () => lastBadge() === before.badge + 1 && lastBadge() === await webCount());
    const dock = process.platform === "darwin" ? app.getBadgeCount() : undefined;
    if (dock !== undefined && dock !== lastBadge()) throw new Error(`the Dock badge is ${dock}, the web shows ${lastBadge()}`);
    if (win.isVisible()) throw new Error("the window came forward by itself");
    target.session = bump.key.split("/")[1];
    return { title: request.title, body: request.body, tag: request.tag, route: request.route, badgeBefore: before.badge, badge: lastBadge(), webCount: await webCount(), ...(dock !== undefined ? { dockBadge: dock } : {}) };
  });
  await step("clicking the notification shows the window on that session", async () => {
    target.notification.emit("click");
    await until("visible window", () => win.isVisible());
    // The page opens the route the notification carried; its router may then show the session in its tab's address.
    await until("session route", async () => (await path()).startsWith(`${prefix}/`) && (await path()).endsWith(`/${target.session}`));
    await shot("08-after-notification-click");
    return { visible: win.isVisible(), path: await path() };
  });
  await lockWithdraws("unregister");
}

/** Open the existing action after its settings group is disclosed; the header button only expands the group. */
async function revealDesktopOptions() {
  await until("desktop options group", () => page("!!document.querySelector('[data-settings-group=\"desktop-options\"]')"));
  await page("document.querySelector('[data-settings-group=\"desktop-options\"] [data-group-title] button[aria-expanded=\"false\"]')?.click(); true");
  await until("desktop options action", () => page("!!document.querySelector('[data-settings-group=\"desktop-options\"] [data-row]')"));
}

async function hubChangeScenario() {
  await signIn();
  const originalSession = win.webContents.session;
  await step("changing the hub replaces its window, session and IPC authorization together", async () => {
    if (!otherHub || !otherToken) throw new Error("the second synthetic hub is missing");
    // The island on (#7669), with the first hub's agents in it: none of them may stay once that hub's window is gone.
    await page("window.personaDesktop.setIslandEnabled(true)");
    const firstHubRows = await until("the first hub's agents in the island", islandRows);
    const drawn = process.platform === "darwin" ? await until("the island's page drawing the first hub's agents", islandDrawn) : undefined;
    await page("window.personaDesktop.setLaunchAtLogin(true)");
    // Linux has no login-item service; the production getter truthfully reports false there. The round trip must
    // work on the shipping platforms, while the hub-change assertion here is about IPC surviving, not a Linux autostart.
    const replacedLogin = await page("window.personaDesktop.getLaunchAtLogin()");
    if (typeof replacedLogin.enabled !== "boolean" || (process.platform !== "linux" && !replacedLogin.enabled)) throw new Error(`the login setting did not round-trip before the hub change: ${JSON.stringify(replacedLogin)}`);
    // DesktopSettings lives on the Devices category since the Settings v2 GA (#27722/#28213).
    await go("/settings?tab=devices");
    await revealDesktopOptions();
    await page("document.querySelector('[data-settings-group=\"desktop-options\"] [data-row]').click(); true");
    const options = await until("local options for hub change", () => localSettings.at(-1));
    await until("local hub form", async () => !options.isDestroyed() && options.webContents.executeJavaScript("document.querySelector('#hub').value.length > 0 && !!document.querySelector('#connect button')"));
    const previousSession = win.webContents.session.storagePath;
    const saved = options.webContents.executeJavaScript(`(() => { const form = document.querySelector('#connect'); document.querySelector('#hub').value = ${JSON.stringify(otherHub.href)}; form.requestSubmit(); return true; })()`);
    if (!await saved) throw new Error("the local Continue form did not submit");
    const replacement = await until("a new hub window", () => allWindows().find(candidate => candidate !== win && candidate !== options && !candidate.isDestroyed() && candidate.webContents.getURL().startsWith(otherHub.href)), 45_000);
    if (!win.isDestroyed()) throw new Error("the old hub window is still alive after the hub changed");
    win = replacement;
    activeMock = otherMock;
    const liveHubWindows = allWindows().filter(candidate => candidate !== options && !candidate.isDestroyed() && (candidate.webContents.getURL().startsWith(otherHub.href) || candidate === win));
    if (liveHubWindows.length !== 1 || liveHubWindows[0] !== win) throw new Error(`hub replacement left ${liveHubWindows.length} eligible hub windows instead of one`);
    const targetURL = win.webContents.getURL();
    const targetSession = win.webContents.session.storagePath;
    if (targetURL !== otherHub.href || targetSession === previousSession) throw new Error(`wrong replacement window or session: ${JSON.stringify({ targetURL, expected: otherHub.href, previousSession, targetSession })}`);
    if (!win.webContents.getURL().startsWith(otherHub.href)) throw new Error("the replacement still shows the previous hub");
    await until("second hub window is shown", () => !win.isDestroyed() && win.isVisible() && !win.webContents.isLoading());
    await until("second hub sign-in page", () => page("!!document.querySelector('input[type=password]') || document.body.innerText.includes('Let this browser in from a device')"));
    if (islandRows() !== 0) throw new Error(`the first hub's agents stayed in the island after the hub changed (${islandRows()} rows)`);
    // The driver forces notification support and idle=0. A denial here is therefore an IPC authorization failure,
    // not evidence that the native OS denied notification permission. Never substitute a visible/focused window for it.
    const permission = await page("window.personaDesktop.notificationPermission()");
    if (permission !== "granted") throw new Error(`the second hub's notification IPC was not authorized: ${JSON.stringify({permission})}`);
    const loginItemState = await page("window.personaDesktop.getLaunchAtLogin().then(state => ({ok: true, state}), error => ({ok: false, error: String(error)}))");
    if (!loginItemState.ok || typeof loginItemState.state?.enabled !== "boolean") throw new Error(`the second hub lost its public login-item IPC: ${JSON.stringify(loginItemState)}`);
    const loginItemSet = await page(`window.personaDesktop.setLaunchAtLogin(${JSON.stringify(loginItemState.state.enabled)}).then(state => ({ok: true, state}), error => ({ok: false, error: String(error)}))`);
    if (!loginItemSet.ok || typeof loginItemSet.state?.enabled !== "boolean") throw new Error(`the second hub lost its public login-item setter: ${JSON.stringify(loginItemSet)}`);
    // A development Electron bundle may decline to persist a login item on macOS. The observable required here is
    // the surviving authorized get/set IPC and its truthful readback, not an unproven operating-system autostart.
    await until("second hub login item is still available", () => page(`window.personaDesktop.getLaunchAtLogin().then(state => typeof state.enabled === 'boolean')`));
    await page("window.personaDesktop.setLaunchAtLogin(false)");
    const presence = await page("window.personaDesktop.desktopPresence()");
    const windowState = { visible: win.isVisible(), focused: win.isFocused(), enabled: win.isEnabled(), loading: win.webContents.isLoading(), url: safeURL(win.webContents.getURL()) };
    if (!presence.active) throw new Error(`the second hub's presence was not authorized under forced support, zero idle and unlocked inputs: ${JSON.stringify({presence, permission, loginItemState, windowState})}`);
    app.emit("second-instance", {}, [`persona://pair?url=${encodeURIComponent(otherHub.href)}&token=${encodeURIComponent(otherToken)}`]);
    await until("second hub signed in", signedIn);
    await until("Local Options replaces the recent Hub list on disk", async () => {
      const state = JSON.parse(await readFile(statePath(), "utf8"));
      return JSON.stringify(state.recentHubs) === JSON.stringify([hubKey(otherHub)]);
    });
    const secondHubRows = await until("the second hub's agents in the island", islandRows);
    await page("window.personaDesktop.setIslandEnabled(false)");
    if (!win.webContents.session.storagePath) throw new Error("the replacement window has no persisted origin-isolated session");
    await go("/");
    await until("second hub chat", () => page("!!document.querySelector('[data-testid=\"composer-send\"]')"));
    await enableNotifications();
    const original = await until("withdrawal at the first hub", async () => {
      const state = await hubGet("/mock/desktops", mock);
      return !state.registered.includes(DEVICE) && state;
    });
    const route = "/s/macbook/a1f3c2d4-0000-4000-8000-000000000002";
    const accepted = await page(`window.personaDesktop.notify({title: 'Second hub notification', body: 'Bridge after the hub change', tag: 'second-hub-smoke', route: ${JSON.stringify(route)}})`);
    if (!accepted) throw new Error("the replacement hub's production notify IPC was refused");
    await until("second hub native notification", () => shown.find(n => n.title === "Second hub notification"));
    return { oldWindowDestroyed: true, permission, presence, nativeNotification: accepted, targetURL, sessionChanged: targetSession !== previousSession, loginItemState, previousHubWithdrawn: original.registered.length === 0, islandRows: { firstHub: firstHubRows, afterChange: 0, secondHub: secondHubRows }, ...(drawn ? { islandDrawn: drawn } : {}) };
  });
  await step("the production switchHub bridge preserves isolated sign-in sessions on a round trip", async () => {
    const secondSession = win.webContents.session;
    const handed = external.length;
    const switches = [];
    const identities = new Map([[otherHub.href, win.webContents]]);
    const loads = new Map();
    const mark = async () => {
      const contents = win.webContents;
      if (loads.has(contents)) return;
      loads.set(contents, 0);
      contents.on("did-finish-load", () => loads.set(contents, loads.get(contents) + 1));
      await page("window.__hubViewMarker = document.createElement('span'); window.__hubViewMarker.id = 'hub-view-retained'; document.body.append(window.__hubViewMarker); sessionStorage.setItem('hub-view-retained', String(performance.timeOrigin)); true");
    };
    await mark();
    const liveHub = win;
    const prompts = [];
    const showDialog = dialog.showMessageBoxSync;
    await page(`(() => {
      window.__smokeLiveActions = [];
      window.personaDesktop.onLiveAction(action => window.__smokeLiveActions.push(action));
      window.personaDesktop.setLive({ call: { name: "Smoke call" }, recording: { name: "Smoke meeting" }, offers: {} });
      return true;
    })()`);
    const staleHubURL = "https://stale-handoff.example";
    const addedHubURL = "https://added-handoff.example";
    let handoffVerified = false;
    for (const [stepIndex, [target, mockAddress, expectedSession]] of [
      [hub, mock, originalSession], [otherHub, otherMock, secondSession], [hub, mock, originalSession],
    ].entries()) {
      const retired = win;
      const completed = hubSwitchResults.length;
      const started = Date.now();
      const handoffPayload = stepIndex === 2
        ? [
            { url: addedHubURL, name: "Third Handoff Hub", added: 2000 },
            { removed: staleHubURL, at: 3000 },
          ]
        : [
            { url: hub.href, name: "First Hub" },
            { url: otherHub.href, name: "Second Hub", label: "Work" },
          ];
      const initial = `${target.href}?token=discard#${new URLSearchParams({ hubs: JSON.stringify(handoffPayload) })}&token=discard&other=discard`;
      dialog.showMessageBoxSync = options => { prompts.push(options.message); return 1; };
      try {
        await page(`void window.personaDesktop.switchHub(${JSON.stringify(initial)}).catch(() => {}); true`);
        await until("the switch transaction committed", () => hubSwitchResults.length > completed, 45_000);
      } finally {
        dialog.showMessageBoxSync = showDialog;
      }
      if (!hubSwitchResults.at(-1)?.ok) throw new Error(`switchHub failed: ${JSON.stringify(hubSwitchResults.at(-1))}`);
      win = await until("a foreground Hub view", () => allWindows().find(candidate =>
        candidate !== retired && !candidate.isDestroyed() && candidate.isVisible() &&
        candidate.webContents.session === expectedSession && safeURL(candidate.webContents.getURL()).startsWith(target.href)), 45_000);
      const elapsedMs = Date.now() - started;
      activeMock = mockAddress;
      await until("the original sign-in session restored without pairing again", signedIn);
      if (retired.isDestroyed()) throw new Error("a retained Hub page was destroyed");
      if (win.webContents.session !== expectedSession) throw new Error("switchHub did not restore the hub's persistent partition");
      if (identities.has(target.href)) {
        if (identities.get(target.href) !== win.webContents) throw new Error("a cached Hub got new WebContents");
        const retained = await page("document.getElementById('hub-view-retained') === window.__hubViewMarker && sessionStorage.getItem('hub-view-retained') === String(performance.timeOrigin)");
        if (!retained || loads.get(win.webContents) !== 0) throw new Error("cached Hub DOM/session state reloaded");
        if (elapsedMs >= 1000) throw new Error(`cached switch exceeded one second: ${elapsedMs}`);
        if (stepIndex === 2) {
          await until("cached Hub localStorage reflects #hubs= handoff without reload", async () => {
            const raw = await page("localStorage.getItem('persona.hubs')");
            const list = JSON.parse(raw || "[]");
            return list.some(h => h.url === addedHubURL && h.name === "Third Handoff Hub") && !list.some(h => h.url === staleHubURL);
          });
          const storageEvents = await page("window.__hubsHandoffEvents || []");
          if (!storageEvents.includes("persona.hubs")) throw new Error(`cached Hub did not receive storage event: ${JSON.stringify(storageEvents)}`);
          // Verify the live switcher menu immediately reflects the added/removed hubs with zero reload.
          await page("document.querySelector('[data-assistant-switcher]')?.click(); true");
          await until("live hub menu shows handed-off hub and hides removed hub", () => page(
            `(() => { const menu = document.querySelector('[role="menu"]'); return !!menu && menu.innerText.includes('Third Handoff Hub') && !menu.innerText.includes('Stale Handoff Hub'); })()`,
          ));
          await page("window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true })); true");
          if (loads.get(win.webContents) !== 0) throw new Error("cached Hub reloaded while applying #hubs= handoff");
          handoffVerified = true;
        }
      } else {
        identities.set(target.href, win.webContents);
        await mark();
        if (stepIndex === 0) {
          await page(`(() => {
            window.__hubsHandoffEvents = [];
            window.addEventListener('storage', e => window.__hubsHandoffEvents.push(e.key));
            localStorage.setItem('persona.hubs', JSON.stringify([
              { url: location.origin, name: 'First Hub', added: 1000 },
              { url: ${JSON.stringify(staleHubURL)}, name: 'Stale Handoff Hub', added: 1000 },
            ]));
            window.dispatchEvent(new StorageEvent('storage', { key: 'persona.hubs' }));
            return true;
          })()`);
        }
      }
      const remaining = allWindows().filter(candidate => !candidate.isDestroyed() &&
        [originalSession, secondSession].includes(candidate.webContents.session));
      if (remaining.length !== 2) throw new Error(`switchHub retained ${remaining.length} Hub views instead of two`);
      if (external.length !== handed) throw new Error("switchHub opened the system browser");
      switches.push({ target: target === hub ? "first" : "second", elapsedMs, signedIn: true, sessionRestored: true, previousViewAlive: true, reloads: loads.get(win.webContents) });
    }
    if (!handoffVerified) throw new Error("cached #hubs= handoff verification did not run");
    if (originalSession === secondSession || originalSession.storagePath === secondSession.storagePath) throw new Error("Hub login partitions overlap");
    if (prompts.length) throw new Error(`live switch opened a dialog: ${prompts.join(", ")}`);
    await until("background call and recording remain in the island", () =>
      island?.live.call?.name === "[Work] Smoke call" && island.live.recording?.name === "[Work] Smoke meeting");
    island.onLive("mute");
    island.onLive("pause-recording");
    const backgroundLiveActions = await until("live controls reach the background Hub without hang-up or stop", async () => {
      const actions = await liveHub.webContents.executeJavaScript("window.__smokeLiveActions");
      return JSON.stringify(actions) === '["mute","pause-recording"]' && actions;
    });
    if (liveBlocker === undefined || !powerSaveBlocker.isStarted(liveBlocker)) throw new Error("the background call and recording lost their power blocker");
    let quitPrompt;
    dialog.showMessageBoxSync = options => { quitPrompt = options; return 1; };
    try {
      app.quit();
      await until("quit confirmation while the background Hub is live", () => quitPrompt?.type === "warning" && quitPrompt.cancelId === 1);
    } finally {
      dialog.showMessageBoxSync = showDialog;
    }
    if (liveHub.isDestroyed() || win.isDestroyed()) throw new Error("cancelling quit closed a Hub");
    await liveHub.webContents.executeJavaScript("window.personaDesktop.setLive({offers: {}}); true");
    await until("the power blocker is released when no Hub is live", () => !powerSaveBlocker.isStarted(liveBlocker));
    return { switches, externalCalls: external.length - handed, sanitized: true, isolatedPartitions: true, cachedHubsHandoff: true, switchPrompts: prompts.length, quitCancelled: true, powerBlockerReleased: true, backgroundLiveActions };
  });
  await step("retained Hubs share badges and island counts, and background clicks open the owning Hub", async () => {
    const first = win;
    const second = allWindows().find(candidate => candidate !== first && candidate.webContents.getURL().startsWith(otherHub.href));
    if (!second) throw new Error("the background Hub is unavailable");
    const firstRoute = `${new URL("inbox", hub).pathname}?source=desktop-smoke`;
    const secondRoute = `${new URL("inbox", otherHub).pathname}?source=desktop-smoke`;
    const sendState = (window, route, title, count) => window.webContents.executeJavaScript(`(() => {
      window.personaDesktop.setHubRoster({ phase: "online", hasRoster: true, assistants: [], totalBadge: ${count} });
      window.personaDesktop.setBadge(${count});
      window.personaDesktop.setIslandState({ needsYou: ${count}, working: 1, unread: 2,
        rows: [{ title: ${JSON.stringify(title)}, state: "needs_you", route: ${JSON.stringify(route)} }] });
      window.__smokeOpened = [];
      window.personaDesktop.onOpenNotification(route => window.__smokeOpened.push(route));
      return true;
    })()`);
    await sendState(first, firstRoute, "First item", 17);
    await sendState(second, secondRoute, "Second item", 23);
    const firstKey = hub.href.replace(/\/+$/, "");
    const secondKey = otherHub.href.replace(/\/+$/, "");
    const readBadges = () => first.webContents.executeJavaScript("window.personaDesktop.hubBadges()");
    await until("retained Hub badge snapshot", async () => {
      const badges = await readBadges();
      return badges[firstKey] === 17 && badges[secondKey] === 23;
    });
    await first.webContents.executeJavaScript("window.__hubBadgeEvents = []; window.personaDesktop.onHubBadgesChange(value => window.__hubBadgeEvents.push(value)); true");
    await second.webContents.executeJavaScript("window.personaDesktop.setHubRoster({ phase: \"online\", hasRoster: true, assistants: [], totalBadge: 0 }); window.personaDesktop.setBadge(0); true");
    await until("background Hub badge clears in the live subscription", async () => {
      const state = await first.webContents.executeJavaScript("window.__hubBadgeEvents.at(-1)");
      return state && Object.keys(state).length === 1 && state[firstKey] === 17 && !(secondKey in state);
    });
    await second.webContents.executeJavaScript("window.personaDesktop.setHubRoster({ phase: \"online\", hasRoster: true, assistants: [], totalBadge: 23 }); window.personaDesktop.setBadge(23); true");
    await until("background Hub badge returns", async () => {
      const last = await first.webContents.executeJavaScript("window.__hubBadgeEvents.at(-1)");
      return last?.[secondKey] === 23 && (await readBadges())[secondKey] === 23;
    });
    const eventCount = await first.webContents.executeJavaScript("window.__hubBadgeEvents.length");
    if (eventCount !== 2) throw new Error(`expected two distinct badge events, got ${eventCount}`);
    await until("combined badge and island state", () => latestShellBadge === 40 &&
      island?.state.needsYou === 40 && island.state.working === 2 && island.state.unread === 4 &&
      island.state.rows.map(row => row.title).join("|") === "[First Hub] First item|[Work] Second item");
    const loads = new Map([[first, 0], [second, 0]]);
    for (const window of loads.keys()) window.webContents.on("did-finish-load", () => loads.set(window, loads.get(window) + 1));
    const click = async (window, route, activate) => {
      const start = Date.now();
      activate();
      await until("click opens the original route in the owning Hub", async () => window.isVisible() &&
        await window.webContents.executeJavaScript(`(() => {
          const route = ${JSON.stringify(route)};
          return window.__smokeOpened?.includes(route) && location.pathname + location.search === route;
        })()`));
      const elapsed = Date.now() - start;
      if (elapsed >= 1000 || loads.get(window) !== 0) throw new Error(`click took ${elapsed} ms with ${loads.get(window)} reloads`);
      return elapsed;
    };
    const request = { title: "Background item", body: "Smoke test", tag: "background-item", route: secondRoute };
    if (!await second.webContents.executeJavaScript(`window.personaDesktop.notify(${JSON.stringify(request)})`)) throw new Error("background notification was refused");
    const notification = shown.findLast(item => item.title === "[Work] Background item");
    if (!notification) throw new Error("background notification has no Hub prefix");
    const notificationMs = await click(second, secondRoute, () => notification.notification.emit("click"));
    const row = island.state.rows.find(row => row.title === "[First Hub] First item");
    if (!row || (firstRoute === secondRoute && row.route === firstRoute)) throw new Error("the island did not disambiguate its Hub routes");
    // The island window is Mac-only. Invoke the same production callback on every runner.
    const islandMs = await click(first, firstRoute, () => island.openRoute(row.route));

    await first.webContents.executeJavaScript('window.personaDesktop.setLive({call: {name: "Smoke call"}, offers: {}}); true');
    await second.webContents.executeJavaScript('window.personaDesktop.setLive({recording: {name: "Smoke recording"}, offers: {}}); true');
    await until("separate Hubs own the call and recording", () =>
      island.live.call?.name === "[First Hub] Smoke call" && island.live.recording?.name === "[Work] Smoke recording");
    island.onLive("open", "recording");
    await until("recording row opens the recording Hub", () => second.isVisible());
    island.onLive("open", "call");
    await until("call row returns to the calling Hub", () => first.isVisible());
    for (const window of [first, second]) {
      await window.webContents.executeJavaScript("window.personaDesktop.setLive({offers: {}}); true");
    }

    const ringRequest = { id: "smoke-ring", title: "Incoming", body: "Smoke test", answer: "Answer", decline: "Decline" };
    const ringFromSecond = () => second.webContents.executeJavaScript(`(() => {
      window.__smokeRingActions = [];
      window.__stopSmokeRingListener?.();
      window.__stopSmokeRingListener = window.personaDesktop.onRingAction((id, action) => window.__smokeRingActions.push([id, action]));
      window.personaDesktop.ring(${JSON.stringify(ringRequest)});
      return true;
    })()`);
    await ringFromSecond();
    const firstRing = await until("background ring appears with its Hub label", () => island.live.ring?.title === "[Work] Incoming" && island.live.ring);
    if (!shown.some(item => item.title === "[Work] Incoming")) throw new Error("the native ring notification is missing its Hub label");
    island.onLive("decline", firstRing.id);
    await until("decline reaches the background Hub without switching", async () => first.isVisible() &&
      JSON.stringify(await second.webContents.executeJavaScript("window.__smokeRingActions")) === '[["smoke-ring","decline"]]');
    await ringFromSecond();
    const secondRing = await until("second background ring", () => island.live.ring);
    island.onLive("answer", secondRing.id);
    await until("answer reaches its Hub and switches foreground", async () => second.isVisible() &&
      JSON.stringify(await second.webContents.executeJavaScript("window.__smokeRingActions")) === '[["smoke-ring","answer"]]');
    win = second;
    activeMock = otherMock;
    await first.webContents.executeJavaScript("window.personaDesktop.setHubRoster({ phase: \"online\", hasRoster: true, assistants: [], totalBadge: 17 }); window.personaDesktop.setBadge(17); true");
    await second.webContents.executeJavaScript("window.personaDesktop.setHubRoster({ phase: \"online\", hasRoster: true, assistants: [], totalBadge: 23 }); window.personaDesktop.setBadge(23); true");
    await until("both badge counts are set before navigating", () => latestShellBadge === 40);
    const badgeStart = shellBadges.size;
    await first.webContents.loadURL(new URL("inbox", hub).href);
    await until("navigation clears only the retired page's badge", () => [...shellBadges.values()].slice(badgeStart).includes(23));
    return { bridgeBadges: true, liveRowOwners: true, combinedBadge: 40, afterNavigation: 23, notificationMs, islandMs, routeCollision: firstRoute === secondRoute, clickReloads: 0, backgroundRing: ["decline", "answer"] };
  });
  await step("a failed bridge load restores the previous signed-in hub without saving the failed connection", async () => {
    const statePath = join(app.getPath("userData"), "desktop-state.json");
    const previousState = JSON.parse(await readFile(statePath, "utf8"));
    const failURL = new URL("uncached-failure/", otherHub).href;
    const show = dialog.showMessageBoxSync;
    const errors = [];
    let failed = false;
    const completed = hubSwitchResults.length;
    const retired = win;
    const previousSession = retired.webContents.session;
    const previousURL = retired.webContents.getURL();
    const failNewContents = (_event, contents) => {
      const load = contents.loadURL.bind(contents);
      contents.loadURL = (url, ...args) => {
        if (safeURL(url) === failURL) { failed = true; return Promise.reject(new Error("Synthetic load failure")); }
        return load(url, ...args);
      };
    };
    app.on("web-contents-created", failNewContents);
    dialog.showMessageBoxSync = options => { errors.push(options); return 0; };
    try {
      await page(`void window.personaDesktop.switchHub(${JSON.stringify(failURL)}).catch(() => {}); true`);
      await until("failed switch rollback completed", () => hubSwitchResults.length > completed, 45_000);
      await until("restored hub stays signed in", signedIn);
      const result = hubSwitchResults.at(-1);
      if (!failed || result?.ok || !result?.error || errors.length !== 1) throw new Error("the failed switch did not explain its rollback");
      const nextState = JSON.parse(await readFile(statePath, "utf8"));
      for (const key of ["hub", "hubRoute", "hubRoutes"]) {
        if (JSON.stringify(previousState[key]) !== JSON.stringify(nextState[key])) throw new Error(`rollback changed saved ${key}`);
      }
      if (retired.isDestroyed() || !retired.isVisible() || retired.webContents.session !== previousSession ||
          retired.webContents.getURL() !== previousURL || allWindows().some(window => safeURL(window.webContents.getURL()) === failURL)) {
        throw new Error("rollback disturbed the foreground page, its session or the retained view pool");
      }
      return { failedLoad: failed, signedIn: true, savedConnectionUnchanged: true, errorShown: true };
    } finally {
      app.removeListener("web-contents-created", failNewContents);
      dialog.showMessageBoxSync = show;
    }
  });
}

const hubKey = url => url.href.replace(/\/+$/, "");
const rosterSnapshot = window => window.webContents.executeJavaScript("window.personaDesktop.hubRosters()");
const hubAName = "Home Hub";
const hubBName = "Work Hub";
const statePath = () => join(app.getPath("userData"), "desktop-state.json");
const hubAContents = () => webContents.getAllWebContents().find(contents => contents.getURL().startsWith(hub.href));

const remoteAssistantRows = `(() => {
  const menu = document.querySelector('[role="menu"]');
  const section = [...(menu?.querySelectorAll('[data-hub-phase]') ?? [])]
    .find(dot => dot.parentElement.innerText === ${JSON.stringify(hubAName)})?.parentElement;
  const rows = [];
  for (let row = section?.nextElementSibling; row?.matches('button:has([data-assistant-avatar])'); row = row.nextElementSibling) {
    rows.push(row);
  }
  return rows;
})()`;

async function clickRemoteAssistant(managerId) {
  const clicked = await page(`(() => {
    const row = ${remoteAssistantRows}.find(item => item.querySelector('[data-assistant-avatar]').dataset.assistantAvatar === ${JSON.stringify(managerId)});
    row?.click();
    return Boolean(row);
  })()`);
  if (!clicked) throw new Error("the remote assistant row could not be clicked");
}

async function openGroupedMenu(roster, target, inboxCount) {
  const snapshot = await until("both Hub rosters available in the active page", async () => {
    const rosters = await rosterSnapshot(win);
    return rosters.length === 2 && rosters.every(item => item.phase === "online" && item.hasRoster) && rosters;
  });
  const a = snapshot.find(item => item.url === hub.href);
  const b = snapshot.find(item => item.url === otherHub.href);
  if (!a || !b || a.label !== hubAName || b.label !== hubBName) throw new Error("the saved Hub labels were not applied");
  const count = a.assistants.find(item => item.id === target)?.badge;
  if (count < inboxCount || !count) throw new Error("the synthetic non-default assistant's Inbox count is missing");
  const expectedTotal = a.totalBadge + b.totalBadge;
  const background = hubAContents();
  // The old renderer badge is narrower. A later update must leave the roster count in the system badge.
  await background.executeJavaScript("window.personaDesktop.setBadge(0); true");
  await until("runtime roster counts reach the system badge and the active viewer", async () => {
    const badges = await page("window.personaDesktop.hubBadges()");
    return latestShellBadge === expectedTotal && badges[hubKey(hub)] === a.totalBadge;
  });
  await until("active Hub subtitle and remote waiting dot", () => page(`(() => {
    const head = document.querySelector('[data-assistant-switcher]');
    const status = document.getElementById(head?.getAttribute('aria-describedby'));
    const waiting = head?.querySelector('[data-avatar-waiting]');
    const hubName = status?.lastElementChild;
    return status?.getBoundingClientRect().height > 1 && hubName?.innerText.includes(${JSON.stringify(hubBName)}) &&
      hubName.scrollWidth <= hubName.clientWidth + 1 &&
      waiting?.getBoundingClientRect().width > 0 && waiting.classList.contains('bg-status-needs');
  })()`));
  await page("document.querySelector('[data-assistant-switcher]').click(); true");
  const menu = await until("grouped menu includes every Hub A assistant, state dots and the needs-you badge", () => page(`(() => {
    const menu = document.querySelector('[role="menu"]');
    if (!menu) return false;
    const sections = [...menu.querySelectorAll('[data-hub-phase]')];
    const headings = sections.map(dot => ({ name: dot.parentElement.innerText, phase: dot.dataset.hubPhase,
      dotWidth: dot.getBoundingClientRect().width, textTransform: getComputedStyle(dot.parentElement).textTransform }));
    if (headings.length !== 2 || headings[0].name !== ${JSON.stringify(hubBName)} || headings[1].name !== ${JSON.stringify(hubAName)} ||
        headings.some(group => group.phase !== 'online' || group.dotWidth <= 0 || group.textTransform === 'uppercase')) return false;
    const rows = ${remoteAssistantRows};
    const assistants = rows.map(row => row.querySelector('[data-assistant-avatar]').dataset.assistantAvatar);
    const target = rows.find(row => row.querySelector('[data-assistant-avatar]').dataset.assistantAvatar === ${JSON.stringify(target)});
    const badge = Number(target?.querySelector('[data-menu-badge]')?.innerText);
    const defaultFace = rows.find(row => row.querySelector('[data-assistant-avatar]').dataset.assistantAvatar === ${JSON.stringify(roster.default)})
      ?.querySelector('[data-assistant-avatar] svg');
    const expected = ${JSON.stringify(roster.managers.map(manager => manager.id))};
    return assistants.length === expected.length && expected.every(id => assistants.includes(id)) &&
      badge === ${count} && !!defaultFace && { headings, assistants, badge };
  })()`));
  return { ...menu, remoteTotal: a.totalBadge, foregroundTotal: b.totalBadge, shellTotal: expectedTotal, inboxCount, remoteWaitingDot: true };
}

async function multiHubScenario() {
  const roster = JSON.parse(process.env.PERSONA_DESKTOP_E2E_ROSTER ?? "null");
  const target = roster?.managers.find(manager => manager.id !== roster.default && manager.inbox_needs_you > 0);
  if (!target) throw new Error("The synthetic Hub needs a non-default assistant with Inbox items");
  const expectedRecent = [hubKey(otherHub), hubKey(hub)];
  if (restart) {
    await step("restarting from saved state prewarms the second Hub without foregrounding it", async () => {
      const saved = JSON.parse(await readFile(statePath(), "utf8"));
      if (JSON.stringify(saved.recentHubs) !== JSON.stringify(expectedRecent)) throw new Error("the persisted MRU changed on restart");
      await until("foreground Hub B stays signed in after restarting", async () => win.isVisible() && signedIn());
      const background = await until("Hub A prewarmed in a retained view", () => {
        const contents = hubAContents();
        return contents && !contents.isLoading() && contents;
      });
      const prewarmState = {
        backgroundVisible: allWindows().some(candidate => candidate.webContents === background && candidate.isVisible()),
        backgroundFocusEvent: focusedContents.includes(background.id),
        backgroundWebFocus: background.isFocused(),
        backgroundDocumentFocus: await background.executeJavaScript("document.hasFocus()"),
        foregroundVisible: win.isVisible(),
        foregroundWebFocus: win.webContents.isFocused(),
        switches: hubSwitchRequests.length,
        setupWindows: localSettings.length,
      };
      if (prewarmState.backgroundVisible || prewarmState.backgroundFocusEvent || prewarmState.backgroundWebFocus ||
          prewarmState.backgroundDocumentFocus || !prewarmState.foregroundVisible || prewarmState.switches || prewarmState.setupWindows) {
        throw new Error(`prewarming changed foreground ownership: ${JSON.stringify(prewarmState)}`);
      }
      const menu = await openGroupedMenu(roster, target.id, target.inbox_needs_you);
      return { ...menu, recentHubs: saved.recentHubs, hubOverride: false, active: hubBName, prewarmed: hubAName,
        ...prewarmState };
    });
    await step("capture the restarted grouped menu in light and dark", async () => {
      for (const theme of ["light", "dark"]) {
        nativeTheme.themeSource = theme;
        await until(`${theme} theme applied with the menu open`, () => page(`document.documentElement.classList.contains('dark') === ${theme === "dark"} && !!document.querySelector('[role="menu"]')`));
        await shot(`multi-hub-${theme}`);
      }
      return { captures: shots.map(({ name, width, height }) => ({ name, width, height })) };
    });
    await step("selecting a prewarmed Hub attaches its original renderer without reloading", async () => {
      const background = hubAContents();
      const originalDocument = await background.executeJavaScript("performance.timeOrigin");
      const foreground = win;
      await clickRemoteAssistant(roster.default);
      win = await until("prewarmed view attached and showing the chosen assistant", async () => {
        const view = allWindows().find(candidate => candidate.webContents === background && candidate.isVisible());
        return view && await background.executeJavaScript(`document.querySelector('[data-assistant-switcher]')?.dataset.assistantSwitcher === ${JSON.stringify(roster.default)}`) && view;
      });
      if (await background.executeJavaScript("performance.timeOrigin") !== originalDocument) throw new Error("activating a prewarmed Hub reloaded its renderer");
      await page(`void window.personaDesktop.switchHub(${JSON.stringify(otherHub.href)}); true`);
      await until("original foreground Hub visible again", () => foreground.isVisible() && !win.isVisible());
      win = foreground;
      return { attached: true, selected: roster.default, reloads: 0 };
    });
    await step("removing a saved Hub retires its cached view and recent address", async () => {
      const background = hubAContents();
      await page(`window.personaDesktop.syncKnownHubs([{ removed: ${JSON.stringify(hubKey(hub))}, at: Date.now() }]); true`);
      await until("removed Hub view, label and address gone", async () => {
        const saved = JSON.parse(await readFile(statePath(), "utf8"));
        return background.isDestroyed() && win.isVisible() && (await rosterSnapshot(win)).length === 1 &&
          !saved.recentHubs.includes(hubKey(hub)) && !(hubKey(hub) in saved.hubLabels);
      });
      return { removed: hubAName, foreground: hubBName };
    });
    return;
  }

  await signIn();
  const first = win;
  const hubs = [{ url: hubKey(hub), label: hubAName }, { url: hubKey(otherHub), label: hubBName }];
  const selectHubB = `${otherHub.href}#${new URLSearchParams({ hubs: JSON.stringify(hubs) })}`;
  const switchToB = async () => {
    const from = win;
    const completed = hubSwitchResults.length;
    await page(`void window.personaDesktop.switchHub(${JSON.stringify(selectHubB)}); true`);
    await until("the switch to Hub B succeeds", () => hubSwitchResults.length > completed && hubSwitchResults.at(-1)?.ok);
    win = await until("Hub B becomes foreground", () => allWindows().find(candidate =>
      candidate !== from && candidate.isVisible() && candidate.webContents.getURL().startsWith(otherHub.href)));
  };
  await step("pairing two isolated Hub sessions and handing off the Hub directory", async () => {
    await page(`(() => {
      localStorage.setItem('persona.hubs', ${JSON.stringify(JSON.stringify(hubs))});
      window.dispatchEvent(new StorageEvent('storage', { key: 'persona.hubs' }));
      return true;
    })()`);
    await switchToB();
    await until("Hub B consumes the directory before pairing", () => page(`JSON.parse(localStorage.getItem('persona.hubs') || '[]').length === 2`));
    app.emit("second-instance", {}, [`persona://pair?url=${encodeURIComponent(otherHub.href)}&token=${encodeURIComponent(otherToken)}`]);
    await until("Hub B paired", signedIn);
    if (first.webContents.session.storagePath === win.webContents.session.storagePath) throw new Error("the Hub partitions overlap");
    return { signedInHubs: 2, isolatedSessions: true };
  });
  await step("grouped assistant rows and the system badge include remote Inbox attention", () =>
    openGroupedMenu(roster, target.id, target.inbox_needs_you));
  await step("one click selects the non-default assistant on the retained Hub", async () => {
    const second = win;
    const timeOrigin = await first.webContents.executeJavaScript("performance.timeOrigin");
    const completed = hubSwitchRequests.length;
    await clickRemoteAssistant(target.id);
    await until("one atomic switch and the selected assistant in Hub A", async () =>
      first.isVisible() && !second.isVisible() && hubSwitchResults.length === completed + 1 &&
      first.webContents.executeJavaScript(`document.querySelector('[data-assistant-switcher]')?.dataset.assistantSwitcher === ${JSON.stringify(target.id)}`));
    const request = hubSwitchRequests.at(-1);
    if (!hubSwitchResults.at(-1)?.ok || request.url !== hub.href || request.managerId !== target.id ||
        await first.webContents.executeJavaScript("performance.timeOrigin") !== timeOrigin) {
      throw new Error("the assistant row did not make one switchHub request with managerId and zero reloads");
    }
    win = first;
    return { ...request, reloads: 0, selected: target.id, requests: 1 };
  });
  await step("save Hub B as foreground and persist both recent Hubs for the next process", async () => {
    await switchToB();
    const state = await until("recent Hub directory on disk", async () => {
      const value = JSON.parse(await readFile(statePath(), "utf8"));
      return value.hub === otherHub.href && JSON.stringify(value.recentHubs) === JSON.stringify(expectedRecent) &&
        value.hubLabels[hubKey(hub)] === hubAName && value.hubLabels[hubKey(otherHub)] === hubBName && value;
    });
    for (const window of [first, win]) {
      window.webContents.session.flushStorageData();
      await window.webContents.session.cookies.flushStore();
    }
    return { recentHubs: state.recentHubs, hubLabels: state.hubLabels, foreground: hubBName };
  });
}

async function subpathScenario() {
  if (!prefix) throw new Error("the sub-path scenario needs a prefixed hub address");
  await signIn();
  await chatAndAgents();
  const windows = () => allWindows().length;
  const click = (href, target) => page(`(() => { const a = document.createElement("a"); a.href = ${JSON.stringify(href)}; ${target ? 'a.target = "_blank"; a.rel = "noopener";' : ""} document.body.append(a); a.click(); a.remove(); return true; })()`);
  await step("an in-hub link in a new window stays in this window", async () => {
    const count = windows(), handed = external.length;
    await click(`${hub.origin}${prefix}/inbox`, true);
    await until("in-window navigation", async () => (await path()) === `${prefix}/inbox` && signedIn());
    if (windows() !== count || external.length !== handed) throw new Error("an in-hub link opened a window or the system browser");
    return { path: await path(), windows: windows() };
  });
  const refused = async (name, href, newWindow) => {
    await step(name, async () => {
      const count = windows(), handed = external.length, here = await page("location.href");
      await click(href, newWindow);
      await until("handed to the system browser", () => external.length === handed + 1);
      if (external[handed] !== href) throw new Error(`handed over ${external[handed]}`);
      // The refusal is synchronous in the main process; a page that had navigated would no longer answer here.
      if (windows() !== count || await page("location.href") !== here) throw new Error("the window left the hub");
      return { decision: "refused in the window, handed to the system browser", url: href };
    });
  };
  await refused("an off-hub link in a new window is refused", "https://example.com/elsewhere", true);
  await refused("an off-hub navigation of the window itself is refused", "https://example.com/takeover", false);
  await refused("the same origin outside the prefix is not the hub", `${hub.origin}/outside-the-prefix`, false);
  await enableNotifications();
  await lockWithdraws("close"); // a hub without desktop_unregister: only closing the socket withdraws (docs/desktop/desktop.md)
}

async function main(created) {
  await mkdir(output, { recursive: true });
  win = await created;
  win.webContents.on("console-message", event => { if (event.level === "error") consoleErrors.push(String(event.message).slice(0, 300)); });
  await until("first load", () => !win.webContents.isLoading() && win.webContents.getURL().startsWith(startupHub.href), 45_000);
  // installDesktopIPC clears its channels when it installs; these observers are added after it, beside the real handlers.
  // A headless Linux display gives every window 1x1; a real desktop keeps the size the shell restored.
  if (win.getBounds().width < 600) win.setBounds({ x: 0, y: 0, width: 1280, height: 840 });
  if (scenario === "root") await rootScenario();
  else if (scenario === "subpath") await subpathScenario();
  else if (scenario === "multi-hub") await multiHubScenario();
  else await hubChangeScenario();
}

const consoleErrors = [];
const deadline = setTimeout(() => { void finish(new Error("the scenario did not finish in 150 s")); }, 150_000);
let finished = false;
async function finish(error) {
  if (finished) return;
  finished = true;
  clearTimeout(deadline);
  const ok = !error && steps.length > 0 && steps.every(s => s.ok) && consoleErrors.length === 0;
  const result = {
    ok, scenario, platform: process.platform, electron: process.versions.electron, hub: prefix ? `prefix ${prefix}` : "root",
    ...(error ? { error: error instanceof Error ? error.message : String(error) } : {}),
    steps, screenshots: shots,
    boundary: { notifyRequests, shown: shown.map(n => ({ title: n.title, body: n.body })), closed: closed.length, badges, external },
    window: win && !win.isDestroyed() ? win.getBounds() : undefined,
    presenceDiagnostics,
    consoleErrors: consoleErrors.slice(0, 20),
  };
  try {
    if (!ok && win && !win.isDestroyed()) {
      result.failedAt = { url: safeURL(win.webContents.getURL()), text: String(await text().catch(() => "")).slice(0, 1500) };
      if (scenario === "multi-hub") {
        result.failedAt.switcher = await page(`(() => {
          const head = document.querySelector('[data-assistant-switcher]');
          return { text: head?.innerText, waitingDot: !!head?.querySelector('[data-avatar-waiting]'),
            savedHubs: JSON.parse(localStorage.getItem('persona.hubs') || '[]').length };
        })()`).catch(() => undefined);
      }
      const image = await win.webContents.capturePage().catch(() => undefined);
      if (image && image.getSize().width > 1) await writeFile(join(output, "failure.png"), image.toPNG());
    }
    await writeFile(join(output, "result.json"), `${JSON.stringify(result, null, 2)}\n`, "utf8");
  } catch (writeError) { console.error(writeError); }
  console.log(`desktop e2e ${scenario}: ${ok ? "PASS" : "FAIL"}${error ? ` (${result.error})` : consoleErrors.length ? ` (renderer errors: ${consoleErrors.join(" | ")})` : ""}`);
  if (ok && scenario === "multi-hub" && !restart) app.quit();
  else app.exit(ok ? 0 : 1);
}
// The production entry loads before the app can become ready: it registers the island's scheme as it is evaluated, which
// Electron takes only before ready. The same module instance main.js imports: the island it makes is the one seen here.
const { NotchIsland } = await import(pathToFileURL(join(import.meta.dirname, "..", "dist", "island.js")).href);
const setIslandState = NotchIsland.prototype.setState;
NotchIsland.prototype.setState = function setState(...args) { island = this; return setIslandState.apply(this, args); };
const created = until("the first Hub view attached to its BaseWindow", () => allWindows().find(w => w.webContents.getURL().startsWith(startupHub.href)), 45_000);
await import(pathToFileURL(join(import.meta.dirname, "..", "dist", "main.js")).href);
if (coldLink) app.emit("open-url", { preventDefault() {} }, coldLink);
main(created).then(() => finish(), error => finish(error));
