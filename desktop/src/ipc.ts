import type { DesktopSwitchHubResult, DesktopSwitchHubOptions, DesktopHubRosterEntry } from "../../spec/desktop-bridge.js";
import { app, Notification } from "electron";
import { DesktopDictation, dictationHelperPath } from "./dictation.js";
import { DesktopMeetingTranscription, meetingTranscriptionHelperPath } from "./meeting-transcription.js";
import { setBadge } from "./badge.js";
import type { BrowserWindow } from "electron";
import { inHub } from "./urls.js";
import { notificationRoute } from "./contract.cjs";
import type { HubAddress } from "./urls.js";
import type { IslandStatus } from "./island-model.js";
import type { PageRoutes } from "./page-routes.js";
import type { DesktopSurfaceStyle, DesktopThemeSource, DesktopWindowChrome } from "../../spec/desktop-bridge.js";
import { unverifiedHtmlSandboxStatus } from "./html-sandbox-policy.js";
import type { DesktopHtmlSandboxIPC } from "./html-sandbox-policy.js";
import { parseDesktopThemeSource } from "./theme-source.js";
import { formatHubPrefix } from "./multi-hub.js";

function text(value: unknown, maximum: number): string {
  return typeof value === "string" ? value.trim().slice(0, maximum) : "";
}

export class DesktopNotifications {
  private readonly notifications = new Map<string, Notification>();
  constructor(private readonly open: (route: string) => void, private readonly prefix?: () => string | undefined) {}

  show(value: unknown, hub: HubAddress | undefined): boolean {
    if (!value || typeof value !== "object") return false;
    const v = value as Record<string, unknown>;
    const title = text(v.title, 200), body = text(v.body, 500), tag = text(v.tag, 300);
    const route = typeof v.route === "string" ? notificationRoute(v.route) : undefined;
    if (!title || !tag || !route || !hub) return false;
    const target = new URL(route, hub.url);
    if (!inHub(hub, target)) return false;
    this.close(tag);
    const notification = new Notification({ title: formatHubPrefix(this.prefix?.(), title, 200), body, silent: v.silent === true });
    this.notifications.set(tag, notification);
    notification.on("click", () => this.open(route));
    notification.on("close", () => {
      if (this.notifications.get(tag) === notification) this.notifications.delete(tag);
    });
    try {
      notification.show();
      return true;
    } catch {
      this.close(tag);
      return false;
    }
  }

  close(tag: string): void {
    const notification = this.notifications.get(tag);
    this.notifications.delete(tag);
    try {
      notification?.close();
    } catch {
      // Native notifications may already be invalidated; keep cleanup and IPC teardown moving.
    }
  }

  closeAll(): void {
    for (const tag of [...this.notifications.keys()]) this.close(tag);
  }
}

export function installDesktopIPC(window: BrowserWindow, deps: {
  readonly hub: () => HubAddress | undefined;
  /** Omitted for the single-window shell; background Hub views cannot control foreground features. */
  readonly foreground?: () => boolean;
  readonly notifications: DesktopNotifications;
  readonly presence: () => { active: boolean; notifies: boolean };
  readonly openLocalSettings: () => void;
  readonly badge?: (value: number) => void;
  readonly hubBadges?: () => Readonly<Record<string, number>>;
  readonly setHubRoster?: (report: unknown) => void;
  readonly hubRosters?: () => readonly DesktopHubRosterEntry[];
  readonly onHubRostersChange?: (callback: (rosters: readonly DesktopHubRosterEntry[]) => void) => () => void;
  readonly selectManagerReady?: () => void;
  readonly syncKnownHubs?: (entries: unknown) => void;
  readonly switchHub?: (url: string, options?: DesktopSwitchHubOptions) => Promise<DesktopSwitchHubResult>;
  /** This window's routes, which wait until its page listens (page-routes.ts, #10282). */
  readonly routes: PageRoutes;
  /** The island at the MacBook notch (#7669, island.ts): its status, turning it on or off (kept), the web's state. */
  readonly island: {
    readonly status: () => IslandStatus;
    readonly set: (enabled: boolean) => Promise<IslandStatus>;
    readonly state: (value: unknown) => void;
  };
  /** Unified macOS titlebar state & surface style (#16607, #16776). */
  readonly windowChrome: () => DesktopWindowChrome;
  readonly setSurfaceStyle: (style: DesktopSurfaceStyle) => void;
  readonly setThemeSource: (theme: DesktopThemeSource) => void;
  /** What the page keeps live (live.ts, #21379): what it sent, and nothing once its document is gone. */
  readonly live: { readonly set: (value: unknown) => void; readonly clear: () => void };
  /** Calls ringing in the page (ring.ts, #21403): rung, stopped, and all stopped once its document is gone. */
  readonly ring: { readonly ring: (value: unknown) => void; readonly stop: (id: unknown) => void; readonly stopAll: () => void };
  /** Electron Tier 1 native HTML sandbox controller (ADR-2); omitted defaults fail closed (`verified: false`). */
  readonly htmlSandbox?: DesktopHtmlSandboxIPC;
}): () => void {
  const ipc = window.webContents.ipc;
  let disposed = false;
  const webContentsAlive = (): boolean => {
    try {
      return !window.isDestroyed() && !window.webContents.isDestroyed();
    } catch {
      return false;
    }
  };
  const authorized = (event: Electron.IpcMainEvent | Electron.IpcMainInvokeEvent): boolean => {
    if (disposed || !webContentsAlive() || event.sender !== window.webContents) return false;
    if (!event.senderFrame || event.senderFrame.detached || event.senderFrame !== event.sender.mainFrame) return false;
    const hub = deps.hub();
    return !!hub && inHub(hub, event.senderFrame.url);
  };
  const foregroundAuthorized = (event: Electron.IpcMainEvent | Electron.IpcMainInvokeEvent): boolean =>
    authorized(event) && (deps.foreground?.() ?? true);
  const send = (channel: string, event: unknown): void => {
    if (webContentsAlive()) window.webContents.send(channel, event);
  };
  const dictation = new DesktopDictation(event => send("desktop:dictation-event", event), dictationHelperPath(app.getAppPath()));
  const meetingTranscription = new DesktopMeetingTranscription(event => send("desktop:meeting-transcribe-event", event), meetingTranscriptionHelperPath(app.getAppPath()));
  // A document that goes (navigated away, crashed, closed) takes its dictation, meeting transcription, calls, recordings and detached HTML views with it.
  const cleanupDictation = () => { dictation.cancel(); meetingTranscription.cancel(); deps.live.clear(); deps.ring.stopAll(); deps.htmlSandbox?.closeAll(); };
  const onBackground = () => dictation.cancel();
  const onNavigation = (_event: Electron.Event, _url: string, isInPlace: boolean, isMainFrame: boolean) => { if (isMainFrame && !isInPlace) cleanupDictation(); };
  window.webContents.on("did-start-navigation", onNavigation);
  window.webContents.on("render-process-gone", cleanupDictation);
  window.on("closed", cleanupDictation);
  (window as unknown as NodeJS.EventEmitter).on("desktop-background", onBackground);
  const onQuit = (event: Electron.Event) => { if (!event.defaultPrevented) cleanupDictation(); }; // kept on: nothing ends
  app.on("before-quit", onQuit);
  const handlers = ["desktop:switch-hub", "desktop:dictation-start", "desktop:meeting-transcribe-start", "desktop:login-get", "desktop:login-set", "desktop:island-get", "desktop:island-set", "desktop:html-sandbox-open", "desktop:html-sandbox-update", "desktop:html-sandbox-close"];
  const listeners: Array<[string, Parameters<typeof ipc.on>[1]]> = [];
  const listen = (name: string, handler: Parameters<typeof ipc.on>[1]) => {
    listeners.push([name, handler]);
    ipc.on(name, handler);
  };
  ipc.handle("desktop:switch-hub", (event, url: unknown, options: unknown) => {
    if (!authorized(event) || typeof url !== "string" || !deps.switchHub) return { ok: false, error: "unavailable" };
    let managerId: string | undefined;
    if (options !== undefined) {
      if (!options || typeof options !== "object" || Array.isArray(options)) return { ok: false, error: "invalid manager" };
      const raw = (options as Record<string, unknown>).managerId;
      if (raw !== undefined) {
        if (typeof raw !== "string") return { ok: false, error: "invalid manager" };
        managerId = raw.trim();
        if (!managerId || managerId.length > 128 || /[\u0000-\u001f\u007f]/.test(managerId)) return { ok: false, error: "invalid manager" };
      }
    }
    return deps.switchHub(url, managerId ? { managerId } : undefined);
  });
  listen("desktop:hub-roster", (event, report: unknown) => { if (authorized(event)) deps.setHubRoster?.(report); });
  listen("desktop:hub-rosters", event => { event.returnValue = authorized(event) ? deps.hubRosters?.() ?? [] : []; });
  listen("desktop:select-manager-ready", event => { if (authorized(event)) deps.selectManagerReady?.(); });
  listen("desktop:known-hubs", (event, entries: unknown) => { if (authorized(event)) deps.syncKnownHubs?.(entries); });
  listen("desktop:dictation-supported", event => { event.returnValue = foregroundAuthorized(event) && dictation.supported(); });
  listen("desktop:hub-badges", event => { event.returnValue = authorized(event) ? deps.hubBadges?.() ?? {} : {}; });
  listen("desktop:dictation-stop", event => { if (foregroundAuthorized(event)) dictation.stop(); });
  listen("desktop:dictation-cancel", event => { if (foregroundAuthorized(event)) dictation.cancel(); });
  ipc.handle("desktop:dictation-start", (event, options: unknown) => {
    if (!foregroundAuthorized(event)) return { ok: false, error: "unavailable" };
    const lang = options && typeof options === "object" && "lang" in options && typeof options.lang === "string" ? options.lang : undefined;
    return dictation.start(lang) ? { ok: true } : { ok: false, error: "unavailable" };
  });
  listen("desktop:meeting-transcribe-supported", event => { event.returnValue = foregroundAuthorized(event) && meetingTranscription.supported(); });
  listen("desktop:meeting-transcribe-pause", (event, paused: unknown) => { if (authorized(event) && typeof paused === "boolean") meetingTranscription.pause(paused); });
  listen("desktop:meeting-transcribe-stop", event => { if (authorized(event)) meetingTranscription.stop(); });
  listen("desktop:meeting-transcribe-cancel", event => { if (authorized(event)) meetingTranscription.cancel(); });
  ipc.handle("desktop:meeting-transcribe-start", (event, options: unknown) => {
    if (!foregroundAuthorized(event)) return { ok: false, error: "unavailable" };
    const lang = options && typeof options === "object" && "lang" in options && typeof options.lang === "string" ? options.lang : undefined;
    return meetingTranscription.start(lang) ? { ok: true } : { ok: false, error: "unavailable" };
  });
  listen("desktop:notification-permission", (event: Electron.IpcMainEvent) => {
    event.returnValue = authorized(event) && Notification.isSupported() ? "granted" : "denied";
  });
  listen("desktop:badge", (event: Electron.IpcMainEvent, value: unknown) => {
    if (!authorized(event)) return;
    if (typeof value !== "number" || !Number.isSafeInteger(value) || value < 0 || value > 1_000_000) return;
    if (deps.badge) deps.badge(value);
    else if (deps.foreground?.() ?? true) setBadge(window, value);
  });
  listen("desktop:notify", (event: Electron.IpcMainEvent, value: unknown) => {
    event.returnValue = authorized(event) ? deps.notifications.show(value, deps.hub()) : false;
  });
  listen("desktop:notifications-clear", (event: Electron.IpcMainEvent) => {
    if (authorized(event)) deps.notifications.closeAll();
  });
  listen("desktop:notification-close", (event: Electron.IpcMainEvent, value: unknown) => {
    if (!authorized(event) || typeof value !== "string") return;
    deps.notifications.close(value);
  });
  listen("desktop:presence", (event: Electron.IpcMainEvent) => {
    event.returnValue = authorized(event) ? deps.presence() : { active: false, notifies: false };
  });
  listen("desktop:open-local-settings", (event: Electron.IpcMainEvent) => {
    // A request to show the separate local window only. No Link command, hub credential or local data crosses here.
    if (foregroundAuthorized(event)) deps.openLocalSettings();
  });
  // The preload: a new document started (its app does not listen yet), and its app now listens for routes.
  listen("desktop:page-started", (event: Electron.IpcMainEvent) => {
    if (authorized(event)) deps.routes.started();
  });
  listen("desktop:notification-listening", (event: Electron.IpcMainEvent) => {
    if (authorized(event)) deps.routes.listen();
  });
  ipc.handle("desktop:login-get", function loginGet(event) {
    if (!foregroundAuthorized(event)) return { enabled: false };
    const settings = app.getLoginItemSettings();
    return { enabled: settings.openAtLogin, requiresApproval: process.platform === "darwin" && settings.status === "requires-approval" };
  });
  ipc.handle("desktop:login-set", function loginSet(event, enabled: unknown) {
    if (!foregroundAuthorized(event)) return { enabled: false };
    if (typeof enabled !== "boolean") throw new TypeError("Launch at login expects a boolean");
    app.setLoginItemSettings({ openAtLogin: enabled });
    const settings = app.getLoginItemSettings();
    return { enabled: settings.openAtLogin, requiresApproval: process.platform === "darwin" && settings.status === "requires-approval" };
  });
  listen("desktop:island-state", (event: Electron.IpcMainEvent, value: unknown) => {
    if (authorized(event)) deps.island.state(value);
  });
  ipc.handle("desktop:island-get", function islandGet(event) {
    return authorized(event) ? deps.island.status() : { supported: false, enabled: false };
  });
  ipc.handle("desktop:island-set", function islandSet(event, enabled: unknown) {
    if (!authorized(event)) return { supported: false, enabled: false };
    if (typeof enabled !== "boolean") throw new TypeError("The island expects a boolean");
    return deps.island.set(enabled);
  });
  listen("desktop:window-chrome", (event: Electron.IpcMainEvent) => {
    event.returnValue = foregroundAuthorized(event) ? deps.windowChrome() : { unifiedTitlebar: false, fullScreen: false, focused: false };
  });
  listen("desktop:surface-style", (event: Electron.IpcMainEvent, value: unknown) => {
    if (!foregroundAuthorized(event)) return;
    if (value === "default" || value === "liquid-glass") deps.setSurfaceStyle(value);
  });
  listen("desktop:live", (event: Electron.IpcMainEvent, value: unknown) => {
    if (authorized(event)) deps.live.set(value);
  });
  listen("desktop:ring", (event: Electron.IpcMainEvent, value: unknown) => {
    if (authorized(event)) deps.ring.ring(value);
  });
  listen("desktop:ring-stop", (event: Electron.IpcMainEvent, id: unknown) => {
    if (authorized(event)) deps.ring.stop(id);
  });
  listen("desktop:theme-source", (event: Electron.IpcMainEvent, value: unknown) => {
    if (!foregroundAuthorized(event)) return;
    const theme = parseDesktopThemeSource(value);
    if (theme) deps.setThemeSource(theme);
  });
  listen("desktop:html-sandbox-status", (event: Electron.IpcMainEvent) => {
    event.returnValue = authorized(event) && deps.htmlSandbox
      ? deps.htmlSandbox.status()
      : unverifiedHtmlSandboxStatus();
  });
  ipc.handle("desktop:html-sandbox-open", (event, options: unknown) => {
    if (!authorized(event) || !deps.htmlSandbox) return { ok: false, error: "sandbox_unverified" };
    return deps.htmlSandbox.openDetached(options);
  });
  ipc.handle("desktop:html-sandbox-update", (event, options: unknown) => {
    if (!authorized(event) || !deps.htmlSandbox) return { ok: false, error: "sandbox_unverified" };
    return deps.htmlSandbox.updateDetached(options);
  });
  ipc.handle("desktop:html-sandbox-close", (event, id: unknown) => {
    if (!authorized(event) || !deps.htmlSandbox) return undefined;
    return deps.htmlSandbox.closeDetached(id);
  });
  return () => {
    if (disposed) return;
    disposed = true;
    cleanupDictation();
    if (webContentsAlive()) {
      try { window.webContents.removeListener("did-start-navigation", onNavigation); } catch {}
      try { window.webContents.removeListener("render-process-gone", cleanupDictation); } catch {}
    }
    if (!window.isDestroyed()) {
      try { window.removeListener("closed", cleanupDictation); } catch {}
      try { (window as unknown as NodeJS.EventEmitter).removeListener("desktop-background", onBackground); } catch {}
    }
    app.removeListener("before-quit", onQuit);
    deps.notifications.closeAll();
    for (const [name, handler] of listeners) {
      try { ipc.removeListener(name, handler); } catch {}
    }
    for (const name of handlers) {
      try { ipc.removeHandler(name); } catch {}
    }
  };
}
