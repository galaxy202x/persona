// The account menu's rows for the other hubs (#1014, lib/hubs.ts). Kept apart from Hubs.tsx so the first screen, which
// draws that menu in the assistant switcher, does not load Settings' hub list and dialogs (and SettingsParts with them,
// #13319).
import { useCallback, useMemo, useRef, useSyncExternalStore } from "react";
import type { DesktopBridge, DesktopSwitchHubResult } from "../../../spec/desktop-bridge";
import { here, hubTitle, loadHubs, onHubsChange, switchURL, type SavedHub } from "../lib/hubs";
import { sameValue } from "../lib/stable-lines";
import { errorText } from "../lib/api";
import { toast, type MenuItem } from "../ui/atoms";
import { t } from "../i18n";

export interface UseHubsDeps {
  /** Controlled hubs list or getter (bypasses `loadHubs`, `onHubsChange`, and `storage` events when supplied). */
  hubs?: readonly SavedHub[] | (() => readonly SavedHub[]);
  /** Subscribe to controlled hubs updates (bypasses default hub subscriptions when supplied). */
  subscribeHubs?: (listener: () => void) => () => void;
}

export interface GoToHubDeps {
  /** Controlled hubs list or getter carried in `#hubs=` (defaults to `loadHubs`). */
  hubs?: readonly SavedHub[] | (() => readonly SavedHub[]);
  /** Custom switch URL builder (defaults to `lib/hubs.switchURL`). */
  buildSwitchURL?: (target: string, list: SavedHub[]) => string;
  /** Custom navigation callback (defaults to the desktop bridge or assigning `location.href`). */
  navigateTo?: (url: string, hub: SavedHub) => void | Promise<unknown>;
  /** Optional error handler for fire-and-forget menu callers; omitted lets callers await or catch failures. */
  onError?: (error: unknown) => void;
}

export interface HubMenuItemsDeps extends GoToHubDeps {
  /** Controlled current hub URL (defaults to `here()`). */
  current?: string | (() => string);
  /** Custom switch callback (defaults to calling `goToHub(hub, deps)`). */
  onSwitch?: (hub: SavedHub) => void | Promise<unknown>;
  badges?: Readonly<Record<string, number>>;
}

const EMPTY_HUB_BADGES: Readonly<Record<string, number>> = Object.freeze({});

export function useHubBadges(deps?: {
  readonly bridge?: Pick<DesktopBridge, "hubBadges" | "onHubBadgesChange">;
  readonly enabled?: boolean;
}): Readonly<Record<string, number>> {
  const bridge = deps?.enabled === false ? undefined : deps?.bridge ?? (typeof window === "undefined" ? undefined : window.personaDesktop);
  const store = useMemo(() => {
    const read = bridge?.hubBadges;
    const listen = bridge?.onHubBadgesChange;
    if (typeof read !== "function" || typeof listen !== "function") return emptyHubBadgeStore;
    let snapshot = cleanHubBadges(read());
    return {
      getSnapshot: () => snapshot,
      subscribe(listener: () => void) {
        const update = (raw: Readonly<Record<string, number>>) => {
          const next = cleanHubBadges(raw);
          if (sameValue(snapshot, next)) return;
          snapshot = next;
          listener();
        };
        const unsubscribe = listen(update);
        update(read());
        return unsubscribe;
      },
    };
  }, [bridge]);
  return useSyncExternalStore(store.subscribe, store.getSnapshot, emptyHubBadgeStore.getSnapshot);
}

function cleanHubBadges(value: Readonly<Record<string, number>> | undefined): Readonly<Record<string, number>> {
  if (!value || typeof value !== "object") return EMPTY_HUB_BADGES;
  const cleaned: Record<string, number> = {};
  for (const [key, count] of Object.entries(value)) {
    const normalized = key.replace(/\/+$/, "");
    if (normalized && Number.isSafeInteger(count) && count > 0) cleaned[normalized] = count;
  }
  return Object.keys(cleaned).length ? cleaned : EMPTY_HUB_BADGES;
}

export const noopSubscribe = () => () => {};

const emptyHubBadgeStore = { subscribe: noopSubscribe, getSnapshot: () => EMPTY_HUB_BADGES };

function subscribeDefaultHubs(listener: () => void): () => void {
  const off = onHubsChange(listener);
  if (typeof addEventListener === "undefined") return off;
  // another tab of this hub's page changed it
  const storage = (e: StorageEvent) => {
    if (e.key === "persona.hubs" || e.key === null) listener();
  };
  addEventListener("storage", storage);
  return () => {
    off();
    removeEventListener("storage", storage);
  };
}

export function useHubs(deps?: UseHubsDeps): SavedHub[] {
  const controlled = deps?.hubs !== undefined || deps?.subscribeHubs !== undefined;
  const hubsDep = deps?.hubs;
  const subscribe = controlled
    ? (hubsDep !== undefined && typeof hubsDep !== "function" ? noopSubscribe : (deps?.subscribeHubs ?? noopSubscribe))
    : subscribeDefaultHubs;
  const cache = useRef<{ has: boolean; value: SavedHub[] }>({ has: false, value: [] });
  const getSnapshot = useCallback((): SavedHub[] => {
    const raw = hubsDep !== undefined ? (typeof hubsDep === "function" ? hubsDep() : hubsDep) : loadHubs();
    const next = raw as SavedHub[];
    if (cache.current.has && sameValue(cache.current.value, next)) {
      return cache.current.value;
    }
    cache.current = { has: true, value: next };
    return next;
  }, [hubsDep]);
  return useSyncExternalStore(subscribe, getSnapshot, getSnapshot);
}

function reportHubSwitchError(error: unknown) {
  toast(errorText(error) || t("lib-api.hub_unavailable", { detail: t("hubs.switch") }), "error");
}

async function containHubSwitch(run: () => void | Promise<unknown>, onError: (error: unknown) => void): Promise<void> {
  try {
    await run();
  } catch (error) {
    onError(error);
  }
}

/** Open another hub's page, handing it the list. */
export function goToHub(h: SavedHub, deps?: GoToHubDeps) {
  const run = () => {
    const list = deps?.hubs !== undefined
      ? ([...(typeof deps.hubs === "function" ? deps.hubs() : deps.hubs)] as SavedHub[])
      : loadHubs();
    const targetUrl = (deps?.buildSwitchURL ?? switchURL)(h.url, list);
    if (deps?.navigateTo) return deps.navigateTo(targetUrl, h);
    if (typeof window !== "undefined" && window.personaDesktop?.switchHub) {
      return window.personaDesktop.switchHub(targetUrl).then((result: DesktopSwitchHubResult) => {
        if (!result.ok && !result.cancelled) throw new Error(result.error?.trim() || t("lib-api.hub_unavailable", { detail: t("hubs.switch") }));
      });
    }
    location.href = targetUrl;
  };
  return deps?.onError ? containHubSwitch(run, deps.onError) : run();
}

/** The account menu's rows for the other hubs (none when there is no other one). */
export function hubMenuItems(list: readonly SavedHub[], deps?: HubMenuItemsDeps): MenuItem[] {
  const cur = deps?.current !== undefined ? (typeof deps.current === "function" ? deps.current() : deps.current) : here();
  const onError = deps?.onError ?? reportHubSwitchError;
  return list
    .filter((h) => h.url !== cur)
    .map((h, i) => {
      const count = deps?.badges?.[h.url.replace(/\/+$/, "")] ?? 0;
      return {
        key: `hub:${h.url}`,
        label: hubTitle(h),
        hint: t("hubs.switch"),
        ...(count > 0 ? { badge: count } : {}),
        icon: "hub" as const,
        divider: i === 0,
        onSelect: () => {
          if (deps?.onSwitch) return containHubSwitch(() => deps.onSwitch!(h), onError);
          return goToHub(h, { ...deps, onError });
        },
      };
    });
}
