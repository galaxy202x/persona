// Whether a row opens its card on a click: for the setting and the panel that ask, which load after the first screen.
import { useCallback, useSyncExternalStore } from "react";
import { localUILabChoice } from "./labs-catalog";
import { sameManager } from "./manager-choice";
import { useStore } from "./store";
import { subscribeLocalUILab } from "./ui-lab-preferences";

/**
 * The derived-sidebar row click keeps opening its popover by default; the new
 * `sidebar_derived_click_popover` lab only adds an explicit opt-out. The manager's saved choice wins, then this
 * browser's, and an unset choice is on. Older managers omit the field entirely, so the browser choice still applies.
 */
export function useSidebarDerivedClickPopover(manager?: string): boolean {
  const saved = useStore(({ assistant }) => sameManager(assistant?.manager, manager) ? assistant?.sidebar_derived_click_popover : undefined);
  const subscribe = useCallback((changed: () => void) => subscribeLocalUILab("sidebar_derived_click_popover", changed), []);
  const local = useSyncExternalStore(subscribe, () => localUILabChoice("sidebar_derived_click_popover"), () => null);
  if (saved !== undefined) return saved ?? local ?? true;
  return local ?? true;
}
