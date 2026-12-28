// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { createPrng } from "../../test/mbt-engine";

type Call = {
  path: string;
  method: string;
  json?: { on: boolean };
  signal?: AbortSignal;
  epoch: number;
  resolve: (v: unknown) => void;
  reject: (e: unknown) => void;
};

let currentOwner = "owner-a";
const ownerListeners = new Set<() => void>();
const setOwner = (next: string) => {
  currentOwner = next;
  ownerListeners.forEach((fn) => fn());
};

const calls: Call[] = [];
let tagEpoch = 0;
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  credentialOwner: () => currentOwner,
  subscribeCredentialOwner: (listener: () => void) => {
    ownerListeners.add(listener);
    return () => ownerListeners.delete(listener);
  },
  api: (path: string, init?: { method?: string; json?: { on: boolean }; signal?: AbortSignal }) =>
    new Promise((resolve, reject) =>
      calls.push({ path, method: init?.method ?? "GET", json: init?.json, signal: init?.signal, epoch: tagEpoch, resolve, reject }),
    ),
}));

const toasts: { text: string; tone: string }[] = [];
vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  toast: (text: string, tone: string) => toasts.push({ text, tone }),
}));

const { LiveReplies } = await import("./LiveReplies");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;

beforeEach(() => {
  calls.length = 0;
  toasts.length = 0;
  currentOwner = "owner-a";
  ownerListeners.clear();
  tagEpoch = 1;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
};

const NAMES: Record<string, string> = { "m-1": "Work", "m-2": "Home", "m-3": "Lab" };
const name = (id: string) => NAMES[id] ?? id;
const label = () => t("settings-livereplies.label");
const sw = () => host.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${label()}"]`);
const puts = () => calls.filter((c) => c.method === "PUT");
const gets = () => calls.filter((c) => c.method === "GET");

describe("LiveReplies concurrency fencing", () => {
  it("blocks synchronous duplicate PUTs on rapid switch clicks", async () => {
    await act(async () => root.render(<LiveReplies mid="m-1" name={name} others={["m-2"]} />));
    gets()[0]!.resolve({ on: true });
    await flush();

    act(() => {
      sw()!.click();
      sw()!.click();
    });
    expect(puts()).toHaveLength(2); // m-1 + m-2 once, not 4
  });

  it("suppresses stale state updates and error toasts after unmount or machine switch including ABA", async () => {
    await act(async () => root.render(<LiveReplies mid="m-1" name={name} others={[]} />));
    gets()[0]!.resolve({ on: true });
    await flush();

    // Start PUT on m-1 (turning off).
    act(() => sw()!.click());
    const m1Put = puts()[0]!;
    expect(m1Put.path).toBe("/machines/m-1/live-replies");

    // Switch to m-2 in place while m-1 PUT is still in flight.
    await act(async () => root.render(<LiveReplies mid="m-2" name={name} others={[]} />));
    expect(sw()).toBeNull(); // loading m-2, not showing stale m-1 toggle
    const m2Get = gets()[1]!;
    m2Get.resolve({ on: false });
    await flush();
    expect(sw()?.getAttribute("aria-checked")).toBe("false");
    expect(sw()?.disabled).toBe(false);

    // Late m-1 PUT failure must not flip m-2's switch or show a toast.
    m1Put.reject(new Error("m-1 offline"));
    await flush();
    expect(sw()?.getAttribute("aria-checked")).toBe("false");
    expect(toasts).toHaveLength(0);

    // Start PUT on m-2, then unmount before settlement -> no stale toast.
    act(() => sw()!.click());
    const m2Put = puts()[1]!;
    act(() => root.unmount());
    m2Put.resolve({ on: true });
    await flush();
    expect(toasts).toHaveLength(0);
  });

  it("reloads and fences in-flight reads/writes across credentialOwner switches", async () => {
    await act(async () => root.render(<LiveReplies mid="m-1" name={name} others={[]} />));
    gets()[0]!.resolve({ on: true });
    await flush();
    expect(sw()?.getAttribute("aria-checked")).toBe("true");

    act(() => sw()!.click());
    const ownerAPut = puts()[0]!;

    // Switch credential owner while m-1 stays selected.
    await act(async () => setOwner("owner-b"));
    expect(sw()).toBeNull();
    expect(gets()).toHaveLength(2);
    gets()[1]!.resolve({ on: false });
    await flush();
    expect(sw()?.getAttribute("aria-checked")).toBe("false");

    // Old account's PUT resolves -> must not mutate owner-b state or fire toast.
    ownerAPut.resolve({ on: true });
    await flush();
    expect(sw()?.getAttribute("aria-checked")).toBe("false");
    expect(toasts).toHaveLength(0);
  });

  it("preserves scope and lock invariants across seeded random interleavings (MBT)", async () => {
    const hits = {
      dupClickBlocked: 0,
      stalePutDropped: 0,
      staleGetDropped: 0,
      abaSwitch: 0,
      ownerSwitch: 0,
      unmountSettledSafely: 0,
      liveSaveToasted: 0,
    };

    const mids = ["m-1", "m-2", "m-3"];

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 6133);
      calls.length = 0;
      toasts.length = 0;
      currentOwner = "owner-a";
      let mounted = true;
      let activeMid = mids[0]!;
      let prevMid = "";
      tagEpoch = 1;

      const renderCur = () => {
        const others = mids.filter((id) => id !== activeMid);
        act(() => root.render(<LiveReplies mid={activeMid} name={name} others={rng.bool(0.5) ? others.slice(0, 1) : []} />));
      };

      renderCur();
      await flush();

      for (let step = 0; step < 26; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (calls.length > 0 && rng.bool(0.7)) {
            const [op] = calls.splice(rng.int(calls.length), 1);
            const toastsBefore = toasts.length;
            if (rng.bool(0.4)) op!.reject(new Error("unmounted-err"));
            else op!.resolve({ on: op!.json?.on ?? rng.bool(0.5) });
            await flush();
            expect(toasts.length).toBe(toastsBefore);
            hits.unmountSettledSafely += 1;
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            activeMid = rng.pick(mids);
            tagEpoch += 1;
            renderCur();
            await flush();
          }
          continue;
        }

        if (roll < 18) {
          // Switch machine (with ABA).
          const others = mids.filter((id) => id !== activeMid);
          const next = prevMid && prevMid !== activeMid && rng.bool(0.5) ? prevMid : rng.pick(others);
          if (next === prevMid) hits.abaSwitch += 1;
          prevMid = activeMid;
          activeMid = next;
          tagEpoch += 1;
          renderCur();
          await flush();
        } else if (roll < 26) {
          // Switch credential owner.
          tagEpoch += 1;
          await act(async () => setOwner(currentOwner === "owner-a" ? "owner-b" : "owner-a"));
          hits.ownerSwitch += 1;
          await flush();
        } else if (roll < 32) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          tagEpoch += 1;
        } else if (roll < 56) {
          // Rapid double-click on switch when loaded & enabled.
          const toggle = sw();
          if (toggle && !toggle.disabled) {
            const beforePuts = calls.filter((c) => c.method === "PUT").length;
            act(() => {
              toggle.click();
              toggle.click();
            });
            const addedPuts = calls.filter((c) => c.method === "PUT").length - beforePuts;
            // Each batch sends at most 2 PUTs (mid + at most 1 other), never doubled.
            const putTargets = calls.slice(-addedPuts).map((c) => c.path);
            expect(new Set(putTargets).size).toBe(putTargets.length);
            if (addedPuts > 0) hits.dupClickBlocked += 1;
            await flush();
          }
        } else if (calls.length > 0) {
          const staleIdx = calls.findIndex((c) => c.epoch !== tagEpoch);
          const idx = staleIdx >= 0 && rng.bool(0.6) ? staleIdx : rng.int(calls.length);
          const [op] = calls.splice(idx, 1);
          const isStale = op!.epoch !== tagEpoch;
          const fail = rng.bool(0.35);
          const toastsBefore = toasts.length;
          const checkedBefore = sw()?.getAttribute("aria-checked") ?? null;

          if (fail) op!.reject(new Error("boom"));
          else op!.resolve({ on: op!.json?.on ?? rng.bool(0.5) });
          await flush();

          if (isStale) {
            expect(toasts.length).toBe(toastsBefore);
            expect(sw()?.getAttribute("aria-checked") ?? null).toBe(checkedBefore);
            if (op!.method === "PUT") hits.stalePutDropped += 1;
            else hits.staleGetDropped += 1;
          } else if (op!.method === "PUT" && toasts.length > toastsBefore) {
            hits.liveSaveToasted += 1;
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

    expect(hits.dupClickBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.stalePutDropped).toBeGreaterThanOrEqual(3);
    expect(hits.staleGetDropped).toBeGreaterThanOrEqual(3);
    expect(hits.abaSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.ownerSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
    expect(hits.liveSaveToasted).toBeGreaterThanOrEqual(4);
  });
});
