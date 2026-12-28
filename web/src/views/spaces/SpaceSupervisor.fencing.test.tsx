// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { chooseManager, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import type { Track } from "../../lib/tracks";
import type { Session } from "../../lib/types";
import { createPrng } from "../../test/mbt-engine";

interface DeferredWrite {
  slug: string;
  id: string;
  scopeKey: string;
  epoch: number;
  resolve: () => void;
  reject: (reason?: unknown) => void;
}

const state = vi.hoisted(() => ({
  currentOwner: "owner-a",
  ownerListeners: new Set<() => void>(),
  writes: [] as DeferredWrite[],
  trackRefreshes: [] as { slug: string; scopeAtCall: string }[],
  treeRefreshes: [] as { scopeAtCall: string }[],
  tagEpoch: 1,
  tagScopeKey: "owner-a/assistant",
}));

const setOwner = (next: string) => {
  state.currentOwner = next;
  state.ownerListeners.forEach((fn) => fn());
};

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  credentialOwner: () => state.currentOwner,
  subscribeCredentialOwner: (listener: () => void) => {
    state.ownerListeners.add(listener);
    return () => state.ownerListeners.delete(listener);
  },
}));

vi.mock("../../lib/tracks", async (orig) => ({
  ...(await orig<typeof import("../../lib/tracks")>()),
  setSpaceSupervisor: (slug: string, id: string) =>
    new Promise<void>((resolve, reject) => {
      state.writes.push({ slug, id, scopeKey: state.tagScopeKey, epoch: state.tagEpoch, resolve, reject });
    }),
  refreshSpaceTrack: (slug: string) => {
    state.trackRefreshes.push({ slug, scopeAtCall: state.tagScopeKey });
    return Promise.resolve();
  },
}));

vi.mock("../../lib/direction-tree", async (orig) => ({
  ...(await orig<typeof import("../../lib/direction-tree")>()),
  refreshDirectionTree: () => {
    state.treeRefreshes.push({ scopeAtCall: state.tagScopeKey });
    return Promise.resolve(true);
  },
}));

const { SpaceSupervisor } = await import("./SpaceSupervisor");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const makeTrack = (slug: string, supervisorId?: string): Track => ({
  slug,
  title: `Space ${slug}`,
  ...(supervisorId ? { supervisor: { conversation_id: supervisorId, name: `Sup ${supervisorId}` } } : {}),
}) as unknown as Track;

const makeConversations = (prefix: string): Session[] => [
  { session_id: `${prefix}-c1`, title: `Conv ${prefix} 1`, archived: false } as unknown as Session,
  { session_id: `${prefix}-c2`, title: `Conv ${prefix} 2`, archived: false } as unknown as Session,
];

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();
  });
};

const selectEl = () => host.querySelector<HTMLSelectElement>("select");
const submitBtn = () => host.querySelector<HTMLButtonElement>('button[type="submit"]');
const retryBtn = () => [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === t("common.retry") || b.textContent?.trim() === "Retry");

const chooseSelect = (value: string) => {
  const el = selectEl()!;
  el.value = value;
  el.dispatchEvent(new Event("change", { bubbles: true }));
};

beforeEach(async () => {
  await initI18n("en");
  resetManagerChoice();
  setRosterDefault("assistant");
  state.currentOwner = "owner-a";
  state.ownerListeners.clear();
  state.writes.length = 0;
  state.trackRefreshes.length = 0;
  state.treeRefreshes.length = 0;
  state.tagEpoch = 1;
  state.tagScopeKey = "owner-a/assistant";
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetManagerChoice();
});

describe("SpaceSupervisor concurrency and scope fencing", () => {
  it("resets failure/selection across track.slug switches so Retry cannot write Space A's conversation to Space B", async () => {
    act(() => {
      root.render(
        <SpaceSupervisor
          track={makeTrack("space-a")}
          conversations={makeConversations("a")}
          loadError=""
          onReload={async () => {}}
        />,
      );
    });

    act(() => chooseSelect("a-c1"));
    act(() => submitBtn()!.click());
    expect(state.writes).toHaveLength(1);
    expect(state.writes[0]!.slug).toBe("space-a");
    expect(state.writes[0]!.id).toBe("a-c1");

    state.writes.shift()!.reject(new Error("temporary-a"));
    await flush();
    expect(host.textContent).toContain(t("spaces.supervisor_failed"));
    expect(retryBtn()).toBeTruthy();

    // Switch to space-b in place -> space-a's failure banner and selected value must clear immediately.
    act(() => {
      root.render(
        <SpaceSupervisor
          track={makeTrack("space-b")}
          conversations={makeConversations("b")}
          loadError=""
          onReload={async () => {}}
        />,
      );
    });
    expect(host.textContent).not.toContain(t("spaces.supervisor_failed"));
    expect(selectEl()!.value).toBe("");
    expect(retryBtn()).toBeUndefined();
  });

  it("reconciles refreshSpaceTrack and refreshDirectionTree on same-scope unmount but suppresses them on account/manager switch", async () => {
    act(() => {
      root.render(
        <SpaceSupervisor
          track={makeTrack("space-a")}
          conversations={makeConversations("a")}
          loadError=""
          onReload={async () => {}}
        />,
      );
    });

    act(() => chooseSelect("a-c1"));
    act(() => submitBtn()!.click());
    const sameScopeWrite = state.writes.shift()!;

    // Local unmount in the SAME (owner-a, assistant) scope -> global track & direction caches MUST reconcile.
    act(() => root.unmount());
    sameScopeWrite.resolve();
    await flush();
    expect(state.trackRefreshes).toEqual([{ slug: "space-a", scopeAtCall: "owner-a/assistant" }]);
    expect(state.treeRefreshes).toHaveLength(1);

    // Remount, start write, then switch credentialOwner -> reconciliation MUST be suppressed!
    state.trackRefreshes.length = 0;
    state.treeRefreshes.length = 0;
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    act(() => {
      root.render(
        <SpaceSupervisor
          track={makeTrack("space-a")}
          conversations={makeConversations("a")}
          loadError=""
          onReload={async () => {}}
        />,
      );
    });

    act(() => chooseSelect("a-c2"));
    act(() => submitBtn()!.click());
    const crossScopeWrite = state.writes.shift()!;

    state.tagScopeKey = "owner-b/assistant";
    await act(async () => setOwner("owner-b"));
    await flush();

    crossScopeWrite.resolve();
    await flush();
    expect(state.trackRefreshes).toHaveLength(0);
    expect(state.treeRefreshes).toHaveLength(0);
  });

  it("holds lock, slug/account/manager isolation, and same-scope unmount reconciliation across seeded interleavings (MBT)", async () => {
    const hits = {
      dupSubmitBlocked: 0,
      crossScopeDropped: 0,
      sameScopeUnmountReconciled: 0,
      slugSwitch: 0,
      abaSlugSwitch: 0,
      ownerSwitch: 0,
      managerSwitch: 0,
      liveWriteCommitted: 0,
    };

    const slugs = ["space-a", "space-b", "space-c"];
    const managers = ["assistant", "work"];

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 3571);
      state.writes.length = 0;
      state.trackRefreshes.length = 0;
      state.treeRefreshes.length = 0;
      resetManagerChoice();
      setRosterDefault("assistant");
      state.currentOwner = "owner-a";
      let activeManager = "assistant";
      let activeSlug = slugs[0]!;
      let prevSlug = "";
      let mounted = true;
      state.tagEpoch = 1;
      state.tagScopeKey = `${state.currentOwner}/${activeManager}`;

      const renderCur = () => {
        act(() => {
          root.render(
            <SpaceSupervisor
              track={makeTrack(activeSlug)}
              conversations={makeConversations(activeSlug)}
              loadError=""
              onReload={async () => {}}
            />,
          );
        });
      };

      renderCur();
      await flush();

      for (let step = 0; step < 32; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (state.writes.length > 0 && rng.bool(0.75)) {
            const sameIdx = state.writes.findIndex((w) => w.scopeKey === state.tagScopeKey);
            const idx = sameIdx >= 0 && rng.bool(0.6) ? sameIdx : rng.int(state.writes.length);
            const [op] = state.writes.splice(idx, 1);
            const tracksBefore = state.trackRefreshes.length;
            const treesBefore = state.treeRefreshes.length;
            const fail = rng.bool(0.25);
            if (fail) op!.reject(new Error("unm-err"));
            else op!.resolve();
            await flush();
            if (!fail && op!.scopeKey === state.tagScopeKey) {
              expect(state.trackRefreshes.length).toBe(tracksBefore + 1);
              expect(state.treeRefreshes.length).toBe(treesBefore + 1);
              hits.sameScopeUnmountReconciled += 1;
            } else {
              expect(state.trackRefreshes.length).toBe(tracksBefore);
              expect(state.treeRefreshes.length).toBe(treesBefore);
              if (op!.scopeKey !== state.tagScopeKey) hits.crossScopeDropped += 1;
            }
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            state.tagEpoch += 1;
            renderCur();
            await flush();
          }
          continue;
        }

        if (roll < 16) {
          const others = slugs.filter((s) => s !== activeSlug);
          const next = prevSlug && prevSlug !== activeSlug && rng.bool(0.5) ? prevSlug : rng.pick(others);
          if (next === prevSlug) hits.abaSlugSwitch += 1;
          prevSlug = activeSlug;
          activeSlug = next;
          state.tagEpoch += 1;
          hits.slugSwitch += 1;
          renderCur();
          await flush();
        } else if (roll < 24) {
          const nextMgr = managers.find((m) => m !== activeManager)!;
          activeManager = nextMgr;
          state.tagEpoch += 1;
          state.tagScopeKey = `${state.currentOwner}/${activeManager}`;
          await act(async () => chooseManager(nextMgr));
          hits.managerSwitch += 1;
          await flush();
        } else if (roll < 31) {
          const nextOwner = state.currentOwner === "owner-a" ? "owner-b" : "owner-a";
          state.tagEpoch += 1;
          state.tagScopeKey = `${nextOwner}/${activeManager}`;
          await act(async () => setOwner(nextOwner));
          hits.ownerSwitch += 1;
          await flush();
        } else if (roll < 42) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          state.tagEpoch += 1;
        } else if (roll < 72) {
          const sel = selectEl();
          if (sel && !sel.disabled) {
            act(() => chooseSelect(`${activeSlug}-c1`));
            const btn = submitBtn();
            if (btn && !btn.disabled) {
              const before = state.writes.length;
              act(() => {
                btn.click();
                btn.click();
              });
              expect(state.writes.length - before).toBeLessThanOrEqual(1);
              if (state.writes.length - before === 1) hits.dupSubmitBlocked += 1;
              await flush();
            }
          }
        } else if (state.writes.length > 0) {
          const crossIdx = state.writes.findIndex((w) => w.scopeKey !== state.tagScopeKey);
          const idx = crossIdx >= 0 && rng.bool(0.6) ? crossIdx : rng.int(state.writes.length);
          const [op] = state.writes.splice(idx, 1);
          const sameScope = op!.scopeKey === state.tagScopeKey;
          const sameEpoch = op!.epoch === state.tagEpoch;
          const fail = rng.bool(0.35);
          const tracksBefore = state.trackRefreshes.length;
          const treesBefore = state.treeRefreshes.length;
          const errMarker = `err-${seed}-${step}-e${op!.epoch}`;

          if (fail) op!.reject(new Error(errMarker));
          else op!.resolve();
          await flush();

          if (!sameScope) {
            expect(state.trackRefreshes.length).toBe(tracksBefore);
            expect(state.treeRefreshes.length).toBe(treesBefore);
            expect(host.textContent).not.toContain(errMarker);
            hits.crossScopeDropped += 1;
          } else if (!sameEpoch) {
            // Different slug within the same owner/manager scope: error must not bleed onto new slug.
            expect(host.textContent).not.toContain(errMarker);
          } else if (!fail) {
            expect(state.trackRefreshes.length).toBe(tracksBefore + 1);
            expect(state.treeRefreshes.length).toBe(treesBefore + 1);
            hits.liveWriteCommitted += 1;
          }
        }
      }

      if (mounted) {
        act(() => root.unmount());
        host.remove();
      }
      host = document.createElement("div");
      document.body.append(host);
      root = createRoot(host);
    }

    expect(hits.dupSubmitBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.crossScopeDropped).toBeGreaterThanOrEqual(3);
    expect(hits.sameScopeUnmountReconciled).toBeGreaterThanOrEqual(2);
    expect(hits.slugSwitch).toBeGreaterThanOrEqual(4);
    expect(hits.abaSlugSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.ownerSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.managerSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.liveWriteCommitted).toBeGreaterThanOrEqual(4);
  });
});
