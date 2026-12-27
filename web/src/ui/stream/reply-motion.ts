// "Reply animation" (settings, on by default, kept in the browser): replies fade in word by word only when it and the system's
// reduced motion (motion.ts) both allow it. For Markdown and the settings, which load after the first screen.
import { useSyncExternalStore } from "react";
import { REDUCE, prefersReducedMotion } from "./motion";

const KEY = "persona.replyMotion";

const listeners = new Set<() => void>();

/** Whether "Reply animation" is on (the setting alone; see useReplyMotion for what applies). */
export function replyMotionEnabled(): boolean {
  try {
    return localStorage.getItem(KEY) !== "0";
  } catch {
    return true;
  }
}

export function setReplyMotionEnabled(on: boolean): void {
  try {
    if (on) localStorage.removeItem(KEY);
    else localStorage.setItem(KEY, "0");
  } catch {
    // storage unavailable: nothing is kept, the default (on) stays
  }
  listeners.forEach((l) => l());
}

function subscribe(l: () => void) {
  listeners.add(l);
  const q = typeof matchMedia === "function" ? matchMedia(REDUCE) : null;
  q?.addEventListener("change", l);
  window.addEventListener("storage", l);
  return () => {
    listeners.delete(l);
    q?.removeEventListener("change", l);
    window.removeEventListener("storage", l);
  };
}

/** Whether replies fade in: "Reply animation" is on and the system doesn't ask for reduced motion. */
export function replyMotion(): boolean {
  return replyMotionEnabled() && !prefersReducedMotion();
}

/** The "Reply animation" setting for the settings page's switch. */
export function useReplyMotionSetting(): boolean {
  return useSyncExternalStore(subscribe, replyMotionEnabled, () => true);
}

/** Whether replies fade in now (the setting and reduced motion). */
export function useReplyMotion(): boolean {
  return useSyncExternalStore(subscribe, replyMotion, () => false);
}
