// The direction workspace pilot (#42497) is opt-in and off by default. The choice is browser-local and persists under
// `persona.labs.project_workspace`; an explicit "1" enables it, "0" disables it, and removing the key (reset) returns
// to the default off. No build-time or owner-specific override exists.
import { useSyncExternalStore } from "react";

export const field = "project_workspace";
export const key = "persona.labs.project_workspace";
export const listeners = new Set<() => void>();

export function enabled() {
  try {
    return localStorage.getItem(key) === "1";
  } catch {
    return false;
  }
}

export function subscribe(listener: () => void) {
  const changed = (e: StorageEvent) => { if (e.key === key || e.key === null) listener(); };
  listeners.add(listener);
  window.addEventListener("storage", changed);
  return () => { listeners.delete(listener); window.removeEventListener("storage", changed); };
}

export function useProjectWorkspace() {
  return useSyncExternalStore(subscribe, enabled, () => false);
}
