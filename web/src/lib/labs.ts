import { uiLabPreference } from "./ui-lab-preferences";
import { localUILabChoice, uiLabStorageKey } from "./labs-catalog";
import { useSyncExternalStore } from "react";
import { useStore } from "./store";
import { usePublicUIPlacements, type PublicPlacements } from "./ui-placements-client";
import { effectiveUIPlacements } from "./ui-placements-effective";
import { scopeLayers, webUIPlacementScope } from "./ui-placements-projection";
import { NARROW, useMedia } from "./viewport";

// Browser-kept Labs preferences (docs/web/web.md "Labs"). The terminal renderer switch graduated in #36568: both
// terminal views always start with WebGL (and fall back as before), and a saved persona.terminal.webgl is not read.

export function storePreference(key: string, raw: string | null, subscribers: ReadonlySet<() => void>): boolean {
  try {
    if (raw === null) localStorage.removeItem(key);
    else localStorage.setItem(key, raw);
    if (localStorage.getItem(key) !== raw) return false;
  } catch {
    return false;
  }
  subscribers.forEach((listener) => listener());
  return true;
}

export function subscribePreference(key: string, subscribers: Set<() => void>, listener: (event?: StorageEvent) => void): () => void {
  subscribers.add(listener);
  const storage = (e: StorageEvent) => {
    if (e.key === null || e.key === key) listener(e);
  };
  if (typeof window !== "undefined") window.addEventListener("storage", storage);
  return () => {
    subscribers.delete(listener);
    if (typeof window !== "undefined") window.removeEventListener("storage", storage);
  };
}

export const SIDEBAR_KEEP_PLACE_KEY = uiLabStorageKey("sidebar_keep_place");
export const DEFAULT_SIDEBAR_KEEP_PLACE = false;
export const readSidebarKeepPlace = () => localUILabChoice("sidebar_keep_place");
export const sidebarKeepPlacePreference = uiLabPreference("sidebar_keep_place");
export const sidebarKeepPlace = sidebarKeepPlacePreference.read;
export const writeSidebarKeepPlace = sidebarKeepPlacePreference.writeLocal;
export const subscribeSidebarKeepPlace = sidebarKeepPlacePreference.subscribe;

export const VERIFY_DRAWER_KEY = uiLabStorageKey("verify_drawer");
export const verifyDrawerEnabledPreference = uiLabPreference("verify_drawer");
export const verifyDrawerEnabled = verifyDrawerEnabledPreference.read;
export const writeVerifyDrawer = verifyDrawerEnabledPreference.writeLocal;
export const subscribeVerifyDrawer = verifyDrawerEnabledPreference.subscribe;

export const REVIEW_REPORT_KEY = uiLabStorageKey("review_report");
export const reviewReportLabPreference = uiLabPreference("review_report");
export const reviewReportLab = reviewReportLabPreference.read;
export const writeReviewReportLab = reviewReportLabPreference.writeLocal;
export const subscribeReviewReportLab = reviewReportLabPreference.subscribe;

export const SIDEBAR_DERIVED_NAV_KEY = "persona.labs.sidebar_derived_nav";

const sidebarDerivedNavListeners = new Set<() => void>();

/** Whether the 3-tab Assistant sidebar & derived work navigation lab is explicitly set in this browser (`null` when unset). */
export function localSidebarDerivedNavChoice(): boolean | null {
  try {
    const raw = localStorage.getItem(SIDEBAR_DERIVED_NAV_KEY);
    return raw === "1" ? true : raw === "0" ? false : null;
  } catch {
    return null;
  }
}

/** Whether the 3-tab Assistant sidebar & derived work navigation is enabled locally in this browser (false when unset). */
export function sidebarDerivedNav(): boolean {
  return localSidebarDerivedNavChoice() === true;
}

export function writeSidebarDerivedNav(on: boolean | null): boolean {
  return storePreference(
    SIDEBAR_DERIVED_NAV_KEY,
    on === null ? null : on ? "1" : "0",
    sidebarDerivedNavListeners,
  );
}

export function subscribeSidebarDerivedNav(listener: () => void): () => void {
  return subscribePreference(SIDEBAR_DERIVED_NAV_KEY, sidebarDerivedNavListeners, () => listener());
}

/** Whether the 3-tab Assistant sidebar & derived work navigation is active: an explicit Interface Layout variant always wins; otherwise preserves three-column for assistants or browsers that previously enabled the retired sidebar_derived_nav lab, and defaults to single-column ("default"). */
export function useSidebarDerivedNav(): boolean {
  const server = useStore((s) => s.assistant?.sidebar_derived_nav);
  const localChoice = useSyncExternalStore(subscribeSidebarDerivedNav, localSidebarDerivedNavChoice, () => null);
  const placements = usePublicUIPlacements();
  const narrow = useMedia(NARROW);
  return sidebarNavChoice(placements, narrow, localChoice, server).active;
}

/** Resolve whether the 3-tab sidebar is active: explicit ui_placements variant wins, else legacy opt-in keeps three-column, else single-column default. */
export function sidebarNavChoice(placements: PublicPlacements | undefined, narrow: boolean, localChoice: boolean | null, server?: boolean) {
  const scope = webUIPlacementScope(narrow ? "compact" : "regular");
  const region = "core/navigation.sidebar-conversations";
  const scopes = scopeLayers(scope);
  const explicit = placements?.layout.overrides.some((b) => b.region_id === region && scopes.includes(b.scope) && Boolean(b.variant));
  const variant = effectiveUIPlacements(placements, scope).find((bucket) => bucket.region_id === region)?.variant;
  if (explicit && (variant === "default" || variant === "compact" || variant === "three-column")) {
    return { active: variant === "three-column", fixed: true };
  }
  if (server === true || localChoice === true) {
    return { active: true, fixed: false };
  }
  return { active: false, fixed: false };
}

// Settings › Labs: graph cards that stay readable at phone width. Local to this browser (localStorage), off by
// default. Off, a graph is drawn exactly as before: the view's own `direction` (right when it sets none), one line per
// node title, no arrowheads, and a card in the chat that is the full canvas. On, in a narrow card a graph with no
// `direction` is laid out top to bottom, opens fitted, lets the chat's own scroll through, draws a small arrowhead at
// the end of each edge, and wraps a node's title to two lines. Nothing is written to the hub: the look depends on the
// browser's width, which the hub cannot see.
export const GRAPH_NARROW_KEY = "persona.labs.graph_narrow";

const graphNarrowListeners = new Set<() => void>();

/** Whether the graph-card lab is on in this browser; an unreadable store reads as off. */
export function graphNarrowLab(): boolean {
  try {
    return localStorage.getItem(GRAPH_NARROW_KEY) === "1";
  } catch {
    return false;
  }
}

export function writeGraphNarrowLab(on: boolean): boolean {
  return storePreference(GRAPH_NARROW_KEY, on ? "1" : null, graphNarrowListeners);
}

export function subscribeGraphNarrowLab(listener: () => void): () => void {
  return subscribePreference(GRAPH_NARROW_KEY, graphNarrowListeners, () => listener());
}

/** The lab's value for drawing, subscribing so a toggle redraws open graphs: `useGraphNarrowLab`. */
export function useGraphNarrowLab(): boolean {
  return useSyncExternalStore(subscribeGraphNarrowLab, graphNarrowLab, () => false);
}

export const WORKSPACE_LAB_KEY = uiLabStorageKey("side_workspace");
const workspacePreference = uiLabPreference("side_workspace");
export const workspaceLab = workspacePreference.read;
export function useWorkspaceLab(): boolean {
  return useSyncExternalStore(workspacePreference.subscribe, workspaceLab, () => false);
}

// Settings › Labs › Direction question outline (#38708). Local to this browser and off by default: off, Overview keeps
// its follow-up list and digest, and no conversation, direction page or message bar draws the outline or asks the hub
// for it. lib/labs-direction-outline.ts draws the switch.
export const DIRECTION_OUTLINE_LAB_KEY = "persona.labs.direction_outline";
const directionOutlineListeners = new Set<() => void>();

/** Whether the direction outline lab is on in this browser; unset, unknown or unreadable values read as off. */
export function directionOutlineLab(): boolean {
  try {
    return localStorage.getItem(DIRECTION_OUTLINE_LAB_KEY) === "1";
  } catch {
    return false;
  }
}

export function writeDirectionOutlineLab(on: boolean): boolean {
  return storePreference(DIRECTION_OUTLINE_LAB_KEY, on ? "1" : null, directionOutlineListeners);
}

export function subscribeDirectionOutlineLab(listener: () => void): () => void {
  return subscribePreference(DIRECTION_OUTLINE_LAB_KEY, directionOutlineListeners, () => listener());
}

export function useDirectionOutlineLab(): boolean {
  return useSyncExternalStore(subscribeDirectionOutlineLab, directionOutlineLab, () => false);
}
