import { useSyncExternalStore } from "react";

const KEY = "persona.sidebar-conversation-tree";
const listeners = new Set<() => void>();

export function readSidebarConversationTreeEnabled(): boolean {
  try {
    return localStorage.getItem(KEY) !== "0";
  } catch {
    return true;
  }
}

export function writeSidebarConversationTreeEnabled(enabled: boolean): boolean {
  let changed = false;
  try {
    const current = localStorage.getItem(KEY);
    const value = enabled ? null : "0";
    if (current === value) return true;
    changed = (current !== "0") !== enabled;
    if (enabled) localStorage.removeItem(KEY);
    else localStorage.setItem(KEY, "0");
  } catch {
    return false;
  }
  if (changed) listeners.forEach((listener) => listener());
  return true;
}

export function subscribeSidebarConversationTree(listener: () => void): () => void {
  listeners.add(listener);
  const storageChanged = ({ key }: StorageEvent) => {
    if (key === KEY || key === null) listener();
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
