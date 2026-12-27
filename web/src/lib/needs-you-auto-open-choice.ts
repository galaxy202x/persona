// Whether Needs you opens by itself, as Settings › General shows and saves it. The first screen only reads it (needs-you-auto-open.ts).
import { useSyncExternalStore } from "react";
import { KEY, needsYouAutoOpen } from "./needs-you-auto-open";

const listeners = new Set<() => void>();

export function setNeedsYouAutoOpen(on: boolean): void {
  try {
    if (on) localStorage.setItem(KEY, "1");
    else localStorage.removeItem(KEY);
  } catch {
    // Storage unavailable: nothing is kept and the default (off) stays in force.
  }
  listeners.forEach((listener) => listener());
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  window.addEventListener("storage", listener);
  return () => {
    listeners.delete(listener);
    window.removeEventListener("storage", listener);
  };
}

export const useNeedsYouAutoOpen = () => useSyncExternalStore(subscribe, needsYouAutoOpen, () => false);
