// The last Agents list this browser showed, drawn at once on a reload while the hub is read again (local first, the
// owner's choice of 2026-12-01). A display snapshot, never an authority: it never enters the store (a chat page must not
// take one of its rows for a fresh detail), its rows open their chats, which read the hub, and nothing in it changes
// anything until the hub has answered. The sidebar says it is the last list and when it was read. The hub's first
// complete refresh replaces it for good. Kept under the feed cache's hub and sign-in, so signing out removes it.
import { useEffect, useSyncExternalStore } from "react";
import { onCredentialChange } from "./api";
import { feedCacheScope, scopedKey } from "./feed-cache";
import type { selectSidebarMachines } from "./sidebar-machines";
import { useStore } from "./store";
import type { Session } from "./types";

/** The computers as the sidebar reads them (lib/sidebar-machines.ts): names and online, no telemetry. */
type SnapshotMachine = ReturnType<typeof selectSidebarMachines>[number];

const VERSION = 1;
const NAME = "agents-list";
/** The newest rows kept: the first screens of the list, not its whole history. */
export const SNAPSHOT_MAX_ROWS = 300;
/** Past this the snapshot keeps half as many rows, then gives up: storage is shared with the chats' feed cache. */
export const SNAPSHOT_MAX_BYTES = 512 * 1024;
/** A list that keeps changing (working Agents) is written at most this often. */
const WRITE_EVERY_MS = 3_000;

export interface AgentsSnapshot {
  /** When the hub's list was last read, ms. */
  at: number;
  machines: SnapshotMachine[];
  sessions: Session[];
}

const key = () => scopedKey(feedCacheScope(), NAME);
const object = (value: unknown): value is Record<string, unknown> => !!value && typeof value === "object" && !Array.isArray(value);
const rows = (value: unknown, ok: (row: Record<string, unknown>) => boolean) => Array.isArray(value) && value.every((row) => object(row) && ok(row));

export function readAgentsSnapshot(): AgentsSnapshot | null {
  try {
    const k = key();
    const value: unknown = k ? JSON.parse(localStorage.getItem(k) ?? "null") : null;
    if (!object(value) || value.version !== VERSION || typeof value.at !== "number") return null;
    if (!rows(value.machines, (m) => typeof m.id === "string")) return null;
    if (!rows(value.sessions, (s) => typeof s.machine_id === "string" && typeof s.session_id === "string")) return null;
    const sessions = value.sessions as Session[];
    return sessions.length ? { at: value.at, machines: value.machines as SnapshotMachine[], sessions } : null;
  } catch {
    return null; // storage off, malformed, signed out or another sign-in
  }
}

/** The JSON written for `snap`: its newest rows, fewer when it would be too large; null when even half is. */
export function snapshotJSON(snap: AgentsSnapshot): string | null {
  const newest = [...snap.sessions].sort((a, b) => (b.updated_at ?? "").localeCompare(a.updated_at ?? "")).slice(0, SNAPSHOT_MAX_ROWS);
  for (const n of [newest.length, Math.ceil(newest.length / 2)]) {
    const raw = JSON.stringify({ version: VERSION, at: snap.at, machines: snap.machines, sessions: newest.slice(0, n) });
    if (raw.length <= SNAPSHOT_MAX_BYTES) return raw;
  }
  return null;
}

let next: { scope: string; snap: AgentsSnapshot } | undefined;
let timer: ReturnType<typeof setTimeout> | undefined;
let lastWrite = 0;
function clearPending() {
  clearTimeout(timer);
  timer = undefined;
  next = undefined;
}
function flush() {
  const pending = next;
  clearPending();
  if (!pending) return;
  try {
    const k = scopedKey(pending.scope, NAME);
    if (!k) return;
    lastWrite = Date.now();
    const raw = snapshotJSON(pending.snap);
    if (raw) localStorage.setItem(k, raw);
    else localStorage.removeItem(k);
  } catch { /* full or disabled storage: the next reload waits for the hub, as before */ }
}

/** Keeps the list as the hub has it now, written within a few seconds (and when the page is hidden or closed). */
export function keepAgentsSnapshot(machines: SnapshotMachine[], sessions: Session[], now = Date.now()) {
  const scope = feedCacheScope();
  if (!sessions.length || !scope) return;
  next = { scope, snap: { at: now, machines, sessions } };
  timer ??= setTimeout(flush, Math.max(0, lastWrite + WRITE_EVERY_MS - Date.now()));
}

if (typeof window !== "undefined") {
  window.addEventListener("pagehide", flush);
  document.addEventListener("visibilitychange", () => { if (document.visibilityState === "hidden") flush(); });
}

// The snapshot this page shows: read on first use under the sign-in it belongs to (read again only when that changes:
// the credential's first publication on every page load is no change), and dropped for good once the hub's list is in
let shown: AgentsSnapshot | null | undefined;
let shownScope: string | null = null;
let answered = false;
const listeners = new Set<() => void>();
const changed = () => listeners.forEach((l) => l());
function drop() {
  if (answered) return;
  answered = true;
  shown = null;
  changed();
}
onCredentialChange(() => {
  const scope = feedCacheScope();
  if (next && next.scope !== scope) clearPending();
  if (scope === shownScope) return;
  clearPending();
  shown = undefined;
  shownScope = null;
  answered = false;
  changed();
});
const subscribe = (l: () => void) => {
  listeners.add(l);
  return () => { listeners.delete(l); };
};
function current(): AgentsSnapshot | null {
  if (answered) return null;
  if (shown === undefined) {
    shownScope = feedCacheScope();
    shown = readAgentsSnapshot();
  }
  return shown;
}

/** The last list while the hub has not answered this page's first refresh; null once it has (and with none kept). */
export function useAgentsSnapshot(): AgentsSnapshot | null {
  const loaded = useStore((s) => s.loaded);
  const snap = useSyncExternalStore(subscribe, current, current);
  useEffect(() => { if (loaded) drop(); }, [loaded]);
  return loaded ? null : snap;
}

/** Test seam: forget what this page read and what waits to be written. */
export function resetAgentsSnapshot() {
  clearTimeout(timer);
  timer = undefined;
  next = undefined;
  lastWrite = 0;
  shown = undefined;
  shownScope = null;
  answered = false;
}
