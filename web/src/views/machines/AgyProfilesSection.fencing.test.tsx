// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import type { AgyProfilesResponse } from "../../lib/agy-profiles";
import { createPrng } from "../../test/mbt-engine";

interface DeferredReq {
  method: "GET" | "PATCH" | "DELETE";
  mid: string;
  ownerAtStart: string;
  signal?: AbortSignal;
  aborted: boolean;
  body?: unknown;
  resolve: (res: AgyProfilesResponse) => void;
  reject: (err: unknown) => void;
}

const harness = vi.hoisted(() => ({
  currentOwner: "owner-a",
  ownerListeners: new Set<() => void>(),
  requests: [] as DeferredReq[],
  toasts: [] as { text: string; tone?: string }[],
}));

const setOwner = (next: string) => {
  harness.currentOwner = next;
  harness.ownerListeners.forEach((fn) => fn());
};

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  credentialOwner: () => harness.currentOwner,
  subscribeCredentialOwner: (listener: () => void) => {
    harness.ownerListeners.add(listener);
    return () => harness.ownerListeners.delete(listener);
  },
}));

vi.mock("../../lib/agy-profiles", async (orig) => ({
  ...(await orig<typeof import("../../lib/agy-profiles")>()),
  loadAgyProfiles: (mid: string, signal?: AbortSignal) =>
    new Promise<AgyProfilesResponse>((resolve, reject) => {
      const req: DeferredReq = {
        method: "GET",
        mid,
        ownerAtStart: harness.currentOwner,
        signal,
        aborted: Boolean(signal?.aborted),
        resolve,
        reject,
      };
      signal?.addEventListener("abort", () => {
        req.aborted = true;
        reject(new DOMException("Aborted", "AbortError"));
      });
      harness.requests.push(req);
    }),
  patchAgyProfile: (mid: string, body: unknown) =>
    new Promise<AgyProfilesResponse>((resolve, reject) => {
      harness.requests.push({
        method: "PATCH",
        mid,
        ownerAtStart: harness.currentOwner,
        aborted: false,
        body,
        resolve,
        reject,
      });
    }),
  deleteAgyProfile: (mid: string, id: string) =>
    new Promise<AgyProfilesResponse>((resolve, reject) => {
      harness.requests.push({
        method: "DELETE",
        mid,
        ownerAtStart: harness.currentOwner,
        aborted: false,
        body: { id },
        resolve,
        reject,
      });
    }),
}));

vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  toast: (text: string, tone?: string) => {
    harness.toasts.push({ text, tone });
  },
}));

const { AgyProfilesSection } = await import("./AgyProfilesSection");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const makeResponse = (marker: string, mode: "explicit" | "pooled" = "explicit"): AgyProfilesResponse => ({
  profiles: [
    { launcher: "agy", enabled: true, signed_in: true, isolation_mode: "keychain" },
    { id: "work", display_name: `Work ${marker}`, launcher: "agy@work", enabled: true, signed_in: true, isolation_mode: "file" },
  ],
  pool_mode: mode,
});

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();
  });
};

const removeBtn = () => host.querySelector<HTMLButtonElement>("button[data-remove]");
const removeConfirmBtn = () => document.body.querySelector<HTMLButtonElement>('[role="dialog"] button[data-remove-confirm]');
const poolBtn = (mode: string) => host.querySelector<HTMLButtonElement>(`button[data-pool-mode="${mode}"]`);
const crossConfirmBtn = () => document.body.querySelector<HTMLButtonElement>('[role="dialog"] button[data-cross-confirm]');
const toggleSwitch = () => host.querySelector<HTMLButtonElement>('[role="switch"]');

beforeEach(async () => {
  await initI18n("en");
  harness.currentOwner = "owner-a";
  harness.ownerListeners.clear();
  harness.requests.length = 0;
  harness.toasts.length = 0;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("AgyProfilesSection and useAgyProfiles concurrency and owner fencing", () => {
  it("blocks synchronous duplicate DELETE and PATCH mutations on rapid double-clicks", async () => {
    act(() => root.render(<AgyProfilesSection mid="m1" heading={<h3>Agy</h3>} />));
    await flush();
    harness.requests.shift()!.resolve(makeResponse("A"));
    await flush();

    // Open remove dialog and rapidly double-click confirm: only one DELETE must fire.
    act(() => removeBtn()!.click());
    await flush();
    const confirm = removeConfirmBtn()!;
    act(() => {
      confirm.click();
      confirm.click();
    });
    expect(harness.requests.filter((r) => r.method === "DELETE")).toHaveLength(1);
    harness.requests.shift()!.resolve(makeResponse("A-after-del"));
    await flush();
    // Resolve follow-up refresh GET.
    const followGet = harness.requests.find((r) => r.method === "GET" && !r.aborted);
    followGet?.resolve(makeResponse("A-after-del"));
    await flush();

    // Rapid double-click on toggle switch: only one PATCH must fire.
    const sw = toggleSwitch()!;
    act(() => {
      sw.click();
      sw.click();
    });
    expect(harness.requests.filter((r) => r.method === "PATCH")).toHaveLength(1);
  });

  it("clears data, closes dialogs, and fences in-flight reads and mutations on credentialOwner switches", async () => {
    act(() => root.render(<AgyProfilesSection mid="m1" heading={<h3>Agy</h3>} />));
    await flush();
    const getA = harness.requests.shift()!;
    getA.resolve(makeResponse("OWNER-A"));
    await flush();
    expect(host.textContent).toContain("Work OWNER-A");

    // Open cross-account confirm dialog, then switch credential owner: dialog must close and Owner A data must clear.
    act(() => poolBtn("pooled")!.click());
    await flush();
    expect(crossConfirmBtn()).not.toBeNull();

    await act(async () => setOwner("owner-b"));
    await flush();
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
    expect(host.textContent).not.toContain("Work OWNER-A");

    // Resolve Owner B's GET, start a mutation under Owner B, switch back to Owner A, then settle Owner B's mutation.
    const getB = harness.requests.find((r) => r.method === "GET" && r.ownerAtStart === "owner-b")!;
    expect(getB).toBeDefined();
    getB.resolve(makeResponse("OWNER-B"));
    await flush();
    expect(host.textContent).toContain("Work OWNER-B");

    act(() => toggleSwitch()!.click());
    const patchB = harness.requests.find((r) => r.method === "PATCH" && r.ownerAtStart === "owner-b")!;
    expect(patchB).toBeDefined();

    await act(async () => setOwner("owner-a"));
    await flush();
    const getA2 = harness.requests.find((r) => r.method === "GET" && r.ownerAtStart === "owner-a" && !r.aborted)!;
    getA2.resolve(makeResponse("OWNER-A-FRESH"));
    await flush();

    // Owner B's stale PATCH resolves/rejects: must NOT overwrite Owner A's data or emit a toast.
    patchB.reject(new Error("owner-b patch failed"));
    await flush();
    expect(harness.toasts).toHaveLength(0);
    expect(host.textContent).toContain("Work OWNER-A-FRESH");
    expect(host.textContent).not.toContain("Work OWNER-B");
  });

  it("satisfies single-flight mutation and owner/machine isolation invariants across bounded interleavings (16 seeds)", async () => {
    const mids = ["m1", "m2"];
    const hits = {
      dupBlocked: 0,
      liveWriteCommitted: 0,
      liveWriteErrorToasted: 0,
      staleWriteDropped: 0,
      ownerSwitch: 0,
      midSwitch: 0,
      unmountDrop: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 7331);
      harness.currentOwner = "owner-a";
      harness.requests.length = 0;
      harness.toasts.length = 0;

      let activeMidIdx = 0;
      let mounted = true;
      let scopeGen = 0;
      const reqGen = new WeakMap<DeferredReq, number>();
      const tag = () => {
        for (const r of harness.requests) if (!reqGen.has(r)) reqGen.set(r, scopeGen);
      };

      const renderCur = () => {
        act(() => root.render(<AgyProfilesSection mid={mids[activeMidIdx]!} heading={<h3>Agy</h3>} />));
      };

      renderCur();
      await flush();
      tag();

      for (let step = 0; step < 36; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          const mutIdx = harness.requests.findIndex((r) => r.method !== "GET");
          if (mutIdx >= 0 && rng.bool(0.75)) {
            const [req] = harness.requests.splice(mutIdx, 1);
            const toastsBefore = harness.toasts.length;
            if (rng.bool(0.5)) req!.reject(new Error("late fail"));
            else req!.resolve(makeResponse(`unmounted-${step}`));
            await flush();
            expect(harness.toasts.length).toBe(toastsBefore);
            hits.unmountDrop += 1;
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            scopeGen += 1;
            renderCur();
            await flush();
            tag();
          }
          continue;
        }

        if (roll < 12) {
          activeMidIdx = activeMidIdx === 0 ? 1 : 0;
          scopeGen += 1;
          hits.midSwitch += 1;
          renderCur();
          await flush();
          tag();
        } else if (roll < 20) {
          const nextOwner = harness.currentOwner === "owner-a" ? "owner-b" : "owner-a";
          scopeGen += 1;
          hits.ownerSwitch += 1;
          await act(async () => setOwner(nextOwner));
          await flush();
          tag();
        } else if (roll < 28 || (roll < 36 && harness.requests.some((r) => r.method !== "GET"))) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          scopeGen += 1;
        } else if (roll < 56) {
          const sw = toggleSwitch();
          if (sw && !sw.disabled) {
            const before = harness.requests.filter((r) => r.method !== "GET").length;
            act(() => {
              sw.click();
              sw.click();
            });
            const added = harness.requests.filter((r) => r.method !== "GET").length - before;
            expect(added).toBeLessThanOrEqual(1);
            if (added === 1) hits.dupBlocked += 1;
            await flush();
            tag();
          }
        } else if (harness.requests.length > 0) {
          const liveIdx = harness.requests.findIndex((r) => !r.aborted);
          const idx = liveIdx >= 0 && rng.bool(0.7) ? liveIdx : rng.int(harness.requests.length);
          const [req] = harness.requests.splice(idx, 1);
          if (req!.aborted) continue;
          const g = reqGen.get(req!) ?? -1;
          const isCur = g === scopeGen && req!.ownerAtStart === harness.currentOwner && req!.mid === mids[activeMidIdx];
          const toastsBefore = harness.toasts.length;
          const marker = `S${seed}T${step}`;
          const fail = req!.method !== "GET" && rng.bool(0.35);

          if (fail) req!.reject(new Error(`err-${marker}`));
          else req!.resolve(makeResponse(marker));
          await flush();
          tag();

          if (req!.method !== "GET") {
            if (isCur) {
              if (fail) {
                expect(harness.toasts.length).toBe(toastsBefore + 1);
                hits.liveWriteErrorToasted += 1;
              } else {
                expect(harness.toasts.length).toBe(toastsBefore);
                expect(host.textContent).toContain(`Work ${marker}`);
                hits.liveWriteCommitted += 1;
              }
            } else {
              expect(harness.toasts.length).toBe(toastsBefore);
              expect(host.textContent).not.toContain(`Work ${marker}`);
              hits.staleWriteDropped += 1;
            }
          } else if (!isCur) {
            expect(host.textContent).not.toContain(`Work ${marker}`);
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

    expect(hits.dupBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.liveWriteCommitted).toBeGreaterThanOrEqual(4);
    expect(hits.liveWriteErrorToasted).toBeGreaterThanOrEqual(2);
    expect(hits.staleWriteDropped).toBeGreaterThanOrEqual(3);
    expect(hits.ownerSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.midSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.unmountDrop).toBeGreaterThanOrEqual(1);
  });
});
