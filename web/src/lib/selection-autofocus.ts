// Whether picking words focuses the note (Labs): for the comments and the Labs page, which load after the first screen.
import { useSyncExternalStore } from "react";
import { storePreference, subscribePreference } from "./labs";

// Read on mouse release so a change in any tab applies to the next selection.
export const SELECTION_AUTOFOCUS_KEY = "persona.labs.selection_autofocus";

const selectionAutofocusListeners = new Set<() => void>();

export function selectionAutofocusLab(): boolean {
  try {
    return localStorage.getItem(SELECTION_AUTOFOCUS_KEY) === "1";
  } catch {
    return false;
  }
}

export function writeSelectionAutofocusLab(on: boolean | null): boolean {
  return storePreference(SELECTION_AUTOFOCUS_KEY, on === null ? null : on ? "1" : "0", selectionAutofocusListeners);
}

export function subscribeSelectionAutofocusLab(listener: () => void): () => void {
  return subscribePreference(SELECTION_AUTOFOCUS_KEY, selectionAutofocusListeners, listener);
}

export function useSelectionAutofocusLab(): boolean {
  return useSyncExternalStore(subscribeSelectionAutofocusLab, selectionAutofocusLab, () => false);
}
