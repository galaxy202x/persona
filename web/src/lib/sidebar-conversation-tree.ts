import { useSyncExternalStore } from "react";

const KEY = "persona.sidebar-conversation-tree";
// Records that this browser profile has already settled the default-on upgrade (#40317), so a pre-upgrade
// profile where the old default-off setter removed KEY keeps its legacy off choice instead of flipping on.
const MIGRATED_KEY = "persona.sidebar-conversation-tree.v2";
const LEGACY_PROFILE_KEYS = [
  "persona.token",
  "persona.tokenId",
  "persona.theme",
  "persona.accent",
  "persona.uiPreset",
  "persona.sidebar-icons",
  "persona.sidebar-recent",
  "persona.sidebar-usage",
  "persona.agentGrouping",
  "persona.agentFilter",
] as const;
const listeners = new Set<() => void>();

function hasLegacyBrowserProfile(): boolean {
  for (const probe of LEGACY_PROFILE_KEYS) {
    if (localStorage.getItem(probe) !== null) return true;
  }
  return false;
}

function resolveStoredValue(): boolean {
  const raw = localStorage.getItem(KEY);
  if (raw === "0") return false;
  if (raw === "1") return true;
  if (localStorage.getItem(MIGRATED_KEY) === "1") return true;
  if (hasLegacyBrowserProfile()) {
    // Pre-upgrade profile with no explicit "1" (either untouched default-off or explicitly disabled via removeItem).
    localStorage.setItem(KEY, "0");
    localStorage.setItem(MIGRATED_KEY, "1");
    return false;
  }
  return true;
}

export function readSidebarConversationTreeEnabled(): boolean {
  try {
    return resolveStoredValue();
  } catch {
    return true;
  }
}

export function writeSidebarConversationTreeEnabled(enabled: boolean): boolean {
  let changed = false;
  try {
    const before = resolveStoredValue();
    const current = localStorage.getItem(KEY);
    const value = enabled ? null : "0";
    if (current === value && localStorage.getItem(MIGRATED_KEY) === "1") return true;
    changed = before !== enabled;
    if (enabled) localStorage.removeItem(KEY);
    else localStorage.setItem(KEY, "0");
    localStorage.setItem(MIGRATED_KEY, "1");
  } catch {
    return false;
  }
  if (changed) listeners.forEach((listener) => listener());
  return true;
}

export function subscribeSidebarConversationTree(listener: () => void): () => void {
  listeners.add(listener);
  const storageChanged = ({ key }: StorageEvent) => {
    if (key === KEY || key === MIGRATED_KEY || key === null) listener();
  };
  if (typeof window !== "undefined") window.addEventListener("storage", storageChanged);
  return () => {
    listeners.delete(listener);
    if (typeof window !== "undefined") window.removeEventListener("storage", storageChanged);
  };
}

export function useSidebarConversationTreeEnabled(): boolean {
  return useSyncExternalStore(subscribeSidebarConversationTree, readSidebarConversationTreeEnabled, () => true);
}
