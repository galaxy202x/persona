import type { DesktopSwitchHubResult } from "../../spec/desktop-bridge.js";
import { parseSavedHubRoute, type SavedHubRoute } from "./hub-route.js";
import { parseHubAddress, type HubAddress } from "./urls.js";

export interface HubSwitchTarget {
  readonly hub: HubAddress;
  readonly initialURL: string | undefined;
  readonly same: boolean;
}

export type HubHandoffEntry =
  | { readonly url: string; readonly name?: string; readonly label?: string; readonly added?: number }
  | { readonly removed: string; readonly at: number };

/** Copy only address-list fields, including removal markers; nested URLs cannot smuggle credentials either. */
function cleanHubEntries(value: unknown): HubHandoffEntry[] | undefined {
  if (!Array.isArray(value)) return undefined;
  const list: HubHandoffEntry[] = [];
  for (const item of value) {
    if (!item || typeof item !== "object" || Array.isArray(item)) continue;
    const record = item as Record<string, unknown>;
    const key = typeof record.url === "string" ? "url" : "removed";
    const raw: unknown = record[key];
    if (typeof raw !== "string") continue;
    try {
      const address = new URL(raw);
      if (!["http:", "https:"].includes(address.protocol) || address.username || address.password) continue;
      const url = parseHubAddress(address.origin + address.pathname).url.href.replace(/\/$/, "");
      if (key === "removed") {
        if (typeof record.at === "number" && Number.isFinite(record.at) && record.at > 0) {
          list.push({ removed: url, at: record.at });
        }
        continue;
      }
      const entry: { url: string; name?: string; label?: string; added?: number } = { url };
      if (typeof record.name === "string") entry.name = record.name;
      if (typeof record.label === "string") entry.label = record.label;
      if (typeof record.added === "number" && Number.isFinite(record.added) && record.added > 0) entry.added = record.added;
      list.push(entry);
    } catch { /* Invalid addresses are not carried to another Hub. */ }
  }
  return list;
}

function cleanHubList(value: unknown): string | undefined {
  const entries = cleanHubEntries(value);
  return entries ? JSON.stringify(entries) : undefined;
}

/** Extract a validated, non-empty `#hubs=` handoff list from a sanitized initial URL for cached Hub views. */
export function extractHubsHandoff(initialURL?: string): HubHandoffEntry[] | undefined {
  if (!initialURL) return undefined;
  try {
    const url = new URL(initialURL);
    const params = new URLSearchParams(url.hash.slice(1));
    const hubs = params.getAll("hubs");
    if (hubs.length !== 1 || !hubs[0]?.trim()) return undefined;
    const entries = cleanHubEntries(JSON.parse(hubs[0]));
    return entries && entries.length > 0 ? entries : undefined;
  } catch {
    return undefined;
  }
}

/** Only the hub list may cross this boundary; query parameters and other fragment keys never do. */
export function parseHubSwitch(rawUrl: string, current?: HubAddress): HubSwitchTarget {
  if (!rawUrl || rawUrl.length > 65_536 || /[\u0000-\u0020\u007f]/.test(rawUrl)) throw new Error("Invalid hub address.");
  const url = new URL(rawUrl);
  if (!["http:", "https:"].includes(url.protocol) || url.username || url.password) throw new Error("Invalid hub address.");
  const hub = parseHubAddress(url.origin + url.pathname);
  const params = new URLSearchParams(url.hash.slice(1));
  const hubs = params.getAll("hubs");
  let initialURL: string | undefined;
  if (hubs.length === 1 && hubs[0]?.trim()) {
    try {
      // The web carries a JSON list. Malformed or ambiguous handovers are dropped, like the web's takeHubs.
      const list = cleanHubList(JSON.parse(hubs[0]));
      if (list) initialURL = `${hub.url.href}#${new URLSearchParams({ hubs: list })}`;
    } catch { /* An invalid list must not block opening an otherwise valid hub. */ }
  }
  return { hub, initialURL, same: hub.url.href === current?.url.href };
}

/** Read only validated route records, migrating the legacy active route without losing other hubs. */
export function savedHubRoutes(raw: unknown, legacy?: SavedHubRoute, allowLoopbackHTTP = false): Record<string, SavedHubRoute> {
  const routes: Record<string, SavedHubRoute> = {};
  if (raw && typeof raw === "object" && !Array.isArray(raw)) {
    for (const [key, value] of Object.entries(raw)) {
      try {
        const primary = parseHubAddress(key);
        const route = parseSavedHubRoute(value, { expectedPrimary: primary, allowLoopbackHTTP });
        if (route) routes[primary.url.href] = route;
      } catch { /* Ignore malformed local preferences. */ }
    }
  }
  if (legacy) routes[legacy.primary] = legacy;
  return routes;
}

export interface HubConnection {
  readonly hub: HubAddress;
  readonly route: SavedHubRoute | undefined;
}

interface HubSwitchDeps {
  readonly current: () => HubConnection | undefined;
  readonly available: () => boolean;
  readonly confirm: () => boolean;
  readonly resolve: (target: HubAddress) => Promise<HubConnection>;
  readonly open: (target: HubConnection, initialURL?: string) => Promise<void>;
  readonly persist: (target: HubConnection, previous: HubConnection) => Promise<void>;
  readonly commit?: () => void;
  readonly rollback?: () => void;
  readonly recovery: () => Promise<void>;
  readonly active: (value: boolean) => void;
  readonly error: (kind: "invalid" | "unavailable" | "restored" | "recovery") => string;
  readonly report: (error: string) => void;
}

/** Serialize the entire transaction, including persistence and rollback, before accepting another switch. */
export class HubSwitcher {
  private tail: Promise<unknown> = Promise.resolve();
  constructor(private readonly deps: HubSwitchDeps) {}

  switchHub(rawUrl: string): Promise<DesktopSwitchHubResult> {
    const result = this.tail.catch(() => {}).then(() => this.run(rawUrl));
    this.tail = result;
    return result;
  }

  private async run(rawUrl: string): Promise<DesktopSwitchHubResult> {
    const d = this.deps;
    const previous = d.current();
    let target: HubSwitchTarget;
    try { target = parseHubSwitch(rawUrl, previous?.hub); }
    catch { return { ok: false, error: d.error("invalid") }; }
    if (target.same) return { ok: true };
    if (!previous || !d.available()) return { ok: false, error: d.error("unavailable") };
    if (!d.confirm()) return { ok: false, cancelled: true };
    d.active(true);
    let replaced = false;
    let persisted = false;
    let next: HubConnection | undefined;
    try {
      next = await d.resolve(target.hub);
      if (!d.available()) return { ok: false, error: d.error("unavailable") };
      // Rebase the sanitized fragment when a saved route picks a member rather than its primary address.
      const initialURL = target.initialURL ? next.hub.url.href + new URL(target.initialURL).hash : undefined;
      replaced = true;
      await d.open(next, initialURL);
      await d.persist(next, previous);
      persisted = true;
      d.commit?.();
      return { ok: true };
    } catch {
      if (persisted && next) await d.persist(previous, next).catch(() => {});
      let restored = !replaced;
      if (replaced && d.rollback) { d.rollback(); restored = true; }
      else if (replaced) {
        try { await d.open(previous); restored = true; }
        catch { await d.recovery().catch(() => {}); }
      }
      const error = d.error(restored ? "restored" : "recovery");
      d.report(error);
      return { ok: false, error };
    } finally {
      d.active(false);
    }
  }
}
