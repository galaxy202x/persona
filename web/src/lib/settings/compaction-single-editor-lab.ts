// Settings › Labs: converge Web auto-compaction settings onto a single editor in Automation.
// Browser-local preference, off by default so upgrades keep existing layouts, routes, search, and entries unchanged.
// Kept in its own settings-only module (off lib/labs.ts) so FIRST_SCREEN_BUDGET is untouched.
import { useSyncExternalStore } from "react";

export const COMPACTION_SINGLE_EDITOR_LAB_KEY = "persona.labs.compaction_single_editor";

const listeners = new Set<() => void>();

/** Whether the single-editor auto-compaction trial is on in this browser; unset, unknown, or unreadable values read as off. */
export function compactionSingleEditorLab(): boolean {
  try {
    return typeof localStorage !== "undefined" && localStorage.getItem(COMPACTION_SINGLE_EDITOR_LAB_KEY) === "1";
  } catch {
    return false;
  }
}

/** Turns the trial on or off in this browser and notifies open settings views; false when storage did not keep it. */
export function writeCompactionSingleEditorLab(on: boolean | null): boolean {
  const raw = on === true ? "1" : null;
  try {
    if (typeof localStorage === "undefined") return false;
    if (raw === null) localStorage.removeItem(COMPACTION_SINGLE_EDITOR_LAB_KEY);
    else localStorage.setItem(COMPACTION_SINGLE_EDITOR_LAB_KEY, raw);
    if (localStorage.getItem(COMPACTION_SINGLE_EDITOR_LAB_KEY) !== raw) return false;
  } catch {
    return false;
  }
  listeners.forEach((listener) => listener());
  return true;
}

export function subscribeCompactionSingleEditorLab(listener: () => void): () => void {
  listeners.add(listener);
  const onStorage = (event: StorageEvent) => {
    if (event.key === null || event.key === COMPACTION_SINGLE_EDITOR_LAB_KEY) listener();
  };
  if (typeof window !== "undefined") window.addEventListener("storage", onStorage);
  return () => {
    listeners.delete(listener);
    if (typeof window !== "undefined") window.removeEventListener("storage", onStorage);
  };
}

export function useCompactionSingleEditorLab(): boolean {
  return useSyncExternalStore(subscribeCompactionSingleEditorLab, compactionSingleEditorLab, () => false);
}
