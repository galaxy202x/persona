import type { WebContents } from "electron";
import type { MultiHubShellAggregator } from "./multi-hub.js";

/** Keep timers running for this Hub's call or recording, even when another Hub is foreground. */
export function setHubViewLive(
  shell: MultiHubShellAggregator,
  key: string,
  page: Pick<WebContents, "isDestroyed" | "getBackgroundThrottling" | "setBackgroundThrottling">,
  value: unknown,
): void {
  shell.setLive(key, value);
  if (page.isDestroyed()) return;
  const allowThrottling = !shell.hubBusy(key);
  if (page.getBackgroundThrottling() !== allowThrottling) page.setBackgroundThrottling(allowThrottling);
}

/** In-memory leases only: disposing a view must never clear its persistent session. */
export interface HubViewLease {
  readonly key: string;
  setForeground(active: boolean): void;
  protected(): boolean;
  usable?(): boolean;
  dispose(): void;
}

/** A loaded candidate stays provisional until preferences have been saved successfully. */
export class HubViewManager<T extends HubViewLease> {
  private readonly pool = new Map<string, T>();
  private foreground: T | undefined;
  constructor(readonly limit = 3) {
    if (!Number.isInteger(limit) || limit < 1) throw new RangeError("Invalid Hub view limit");
  }
  get active(): T | undefined { return this.foreground; }
  get views(): readonly T[] { return [...this.pool.values()]; }
  get(key: string): T | undefined { return this.pool.get(key); }

  retainBackground(view: T): boolean {
    if (!this.isUsable(view) || this.pool.has(view.key) || this.pool.size >= this.limit) return false;
    view.setForeground(false);
    const entries = [...this.pool.entries()];
    this.pool.clear();
    for (const [key, existing] of entries) {
      if (existing === this.foreground) this.pool.set(view.key, view);
      this.pool.set(key, existing);
    }
    if (!this.pool.has(view.key)) this.pool.set(view.key, view);
    return true;
  }

  private isUsable(view: T): boolean {
    return view.usable ? view.usable() : true;
  }

  private protectedSurvivors(incomingKey: string): number {
    let count = 0;
    for (const view of this.pool.values()) {
      if (view.key !== incomingKey && this.isUsable(view) && view.protected()) count++;
    }
    return count;
  }

  private disposeSafely(view: T): void {
    try { view.dispose(); } catch { /* Best-effort teardown of retiring views. */ }
  }

  private evictUnusableBackground(): void {
    for (const view of this.views) {
      if (view !== this.foreground && !this.isUsable(view)) {
        this.pool.delete(view.key);
        this.disposeSafely(view);
      }
    }
  }

  async prepare(key: string, create: () => Promise<T>): Promise<{ view: T; fresh: boolean }> {
    const cached = this.pool.get(key);
    if (cached) {
      if (this.isUsable(cached)) return { view: cached, fresh: false };
      if (this.foreground !== cached) {
        this.pool.delete(key);
        this.disposeSafely(cached);
      }
    }
    this.evictUnusableBackground();
    // Refuse rather than evict a protected page if no idle slot will remain after committing the new view.
    if (this.protectedSurvivors(key) >= this.limit) {
      throw new Error("All background Hub views are busy");
    }
    const view = await create();
    view.setForeground(false);
    return { view, fresh: true };
  }

  commit(view: T): void {
    if (!this.isUsable(view)) throw new Error("Hub view crashed before commit");
    // Protection can change while the candidate loads or preferences are being saved.
    const obsolete = this.views.filter(existing => existing !== view &&
      (existing.key === view.key || !this.isUsable(existing)));
    const retained = this.views.filter(existing => existing !== view && !obsolete.includes(existing));
    const needsSlot = retained.length >= this.limit;
    const victim = needsSlot ? retained.find(existing => !existing.protected()) : undefined;
    if (needsSlot && !victim) throw new Error("No idle Hub view to suspend");
    const retiring = victim ? [...obsolete, victim] : obsolete;
    if (this.foreground !== view && this.foreground) {
      try { this.foreground.setForeground(false); } catch { /* Best-effort deactivation of retiring/destroyed foreground view. */ }
    }
    for (const existing of retiring) this.pool.delete(existing.key);
    this.pool.delete(view.key);
    this.pool.set(view.key, view); // insertion order is foreground-use order, never background activity
    this.foreground = view;
    view.setForeground(true);
    for (const existing of retiring) this.disposeSafely(existing);
  }

  discard(candidate: { view: T; fresh: boolean }): void {
    if (candidate.fresh && this.pool.get(candidate.view.key) !== candidate.view) this.disposeSafely(candidate.view);
  }

  forget(view: T): void {
    if (this.pool.get(view.key) === view) this.pool.delete(view.key);
    if (this.foreground === view) this.foreground = undefined;
  }
  dispose(): void {
    const views = this.views;
    this.pool.clear();
    this.foreground = undefined;
    for (const view of views) this.disposeSafely(view);
  }
}

export interface RouteControllerLike {
  readonly active: { readonly url: { readonly href: string } };
  start(): void;
  stop(): void;
}

/** Coordinates the single foreground route controller without reusing stopped instances or aborting active reroutes. */
export class ActiveRouteController<TRoute, TWindow, TController extends RouteControllerLike> {
  private controller: TController | undefined;
  private route: TRoute | undefined;
  private window: TWindow | undefined;
  private reroutingController: TController | undefined;
  private rerouteDepth = 0;

  get current(): TController | undefined { return this.controller; }
  get currentRoute(): TRoute | undefined { return this.route; }
  get currentWindow(): TWindow | undefined { return this.window; }
  get isRerouting(): boolean {
    return this.rerouteDepth > 0 && this.reroutingController !== undefined && this.reroutingController === this.controller;
  }

  stop(): void {
    this.controller?.stop();
    this.controller = undefined;
    this.route = undefined;
    this.window = undefined;
    this.reroutingController = undefined;
    this.rerouteDepth = 0;
  }

  windowClosed(window: TWindow): void {
    if (this.window !== window) return;
    this.window = undefined;
    if (!this.isRerouting) this.stop();
  }

  async withReroute<T>(run: () => Promise<T>, keepAlive: () => boolean): Promise<T> {
    const owner = this.controller;
    if (!owner) return run();
    if (this.reroutingController !== owner) {
      this.reroutingController = owner;
      this.rerouteDepth = 0;
    }
    this.rerouteDepth++;
    try {
      return await run();
    } finally {
      if (this.reroutingController === owner) {
        this.rerouteDepth = Math.max(0, this.rerouteDepth - 1);
        if (this.rerouteDepth === 0) this.reroutingController = undefined;
      }
      if (this.controller === owner && !this.isRerouting && !keepAlive()) this.stop();
    }
  }

  sync(options: {
    readonly enabled: boolean;
    readonly route: TRoute | undefined;
    readonly window: TWindow | undefined;
    readonly activeHref: string | undefined;
    readonly create: () => TController | undefined;
  }): TController | undefined {
    const { enabled, route, window, activeHref, create } = options;
    if (!enabled || !route || !window || !activeHref) {
      this.stop();
      return undefined;
    }
    if (
      this.controller &&
      this.route === route &&
      (this.isRerouting || (this.window === window && this.controller.active.url.href === activeHref))
    ) {
      this.window = window;
      return this.controller;
    }
    this.stop();
    const next = create();
    if (!next) return undefined;
    this.controller = next;
    this.route = route;
    this.window = window;
    next.start();
    return next;
  }
}

export interface HubSessionHandlers {
  readonly webRequest: { onErrorOccurred(listener: null): void };
  setPermissionRequestHandler(handler: null): void;
  setPermissionCheckHandler(handler: null): void;
  setDisplayMediaRequestHandler(handler: null): void;
}

/** Tracks active view leases on a shared Electron Session so closing an older or failed
 *  same-partition view never resets security handlers owned by a surviving view. */
export class SessionHandlerOwners<S extends HubSessionHandlers = HubSessionHandlers> {
  private readonly owners = new WeakMap<S, Set<object>>();

  claim(session: S): object {
    const token = {};
    let active = this.owners.get(session);
    if (!active) {
      active = new Set();
      this.owners.set(session, active);
    }
    active.add(token);
    return token;
  }

  release(session: S, token: object): boolean {
    const active = this.owners.get(session);
    if (!active || !active.delete(token) || active.size > 0) return false;
    this.owners.delete(session);
    try { session.webRequest.onErrorOccurred(null); } catch {}
    try { session.setPermissionRequestHandler(null); } catch {}
    try { session.setPermissionCheckHandler(null); } catch {}
    try { session.setDisplayMediaRequestHandler(null); } catch {}
    return true;
  }
}
