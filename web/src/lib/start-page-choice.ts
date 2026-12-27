// The start page as the settings show and save it (start-page.ts opens it): they load after the first screen.
import { useSyncExternalStore } from "react";
import { api } from "./api";
import { LEGACY_HEALTH_START_KEY, HEALTH_EXTENSION_START_KEY, subscribe, startPage, startPageSynced, keepStartPage, noteStartPageSynced } from "./start-page";

/** Resolve a saved start-page key against the currently listed sidebar keys: legacy built-in "health" maps onto
 *  standalone "p:health/home" once installed, without mutating the stored preference. */
export function resolveStartPageKey(key: string, hasKey: (k: string) => boolean): string {
  return key === LEGACY_HEALTH_START_KEY && !hasKey(LEGACY_HEALTH_START_KEY) && hasKey(HEALTH_EXTENSION_START_KEY)
    ? HEALTH_EXTENSION_START_KEY
    : key;
}

export const useStartPage = () => useSyncExternalStore(subscribe, startPage);

export const useStartPageSynced = () => useSyncExternalStore(subscribe, startPageSynced);

/** Saves `key` ("" for the main chat) locally, then to the hub. A hub without the route keeps it here; any other
 *  refusal restores the previous choice and is returned for the caller to report. Kept with the navigation state,
 *  not with the Settings page's larger UI graph or its error strings. */
export async function saveStartPage(key: string): Promise<unknown | undefined> {
  const was = startPage();
  keepStartPage(key);
  if (startPageSynced() === false) return; // this browser only
  try {
    const r = await api<{ start?: string }>("/navigation", { method: "PUT", json: { start: key } });
    noteStartPageSynced();
    if (startPage() === key) keepStartPage(r.start ?? key);
  } catch (e) {
    noteStartPageSynced(e);
    if (startPageSynced() === false) return;
    if (startPage() === key) keepStartPage(was);
    return e;
  }
}
