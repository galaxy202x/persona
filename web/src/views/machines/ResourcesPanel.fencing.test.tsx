// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { chooseManager, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { createPrng } from "../../test/mbt-engine";
import type { ResourceStatus } from "./ResourcesPanel";

interface DeferredReq {
  method: string;
  path: string;
  epoch: number;
  body?: string;
  signal?: AbortSignal;
  resolve: (value: unknown) => void;
  reject: (reason?: unknown) => void;
}

let currentOwner = "owner-a";
const ownerListeners = new Set<() => void>();
const setOwner = (next: string) => {
  currentOwner = next;
  ownerListeners.forEach((fn) => fn());
};

const requests: DeferredReq[] = [];
let tagEpoch = 1;

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  credentialOwner: () => currentOwner,
  subscribeCredentialOwner: (listener: () => void) => {
    ownerListeners.add(listener);
    return () => ownerListeners.delete(listener);
  },
  api: (path: string, init?: { method?: string; body?: string; signal?: AbortSignal }) =>
    new Promise((resolve, reject) => {
      requests.push({
        method: init?.method ?? "GET",
        path,
        epoch: tagEpoch,
        body: init?.body,
        signal: init?.signal,
        resolve,
        reject,
      });
    }),
}));

const { ResourcesPanel } = await import("./ResourcesPanel");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const makeResource = (id: string, capacity = 2): ResourceStatus => ({
  id,
  capacity,
  mirror: { machine: "box-1", target: `${id}.example.com` },
  mirror_state: { unknown: false, observed_at: "2026-12-28T10:00:00Z" },
  leases: [],
});

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
};

const findButton = (text: string) =>
  [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === text) as HTMLButtonElement | undefined;

beforeEach(async () => {
  await initI18n("en");
  resetManagerChoice();
  setRosterDefault("assistant");
  currentOwner = "owner-a";
  ownerListeners.clear();
  requests.length = 0;
  tagEpoch = 1;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetManagerChoice();
});

describe("ResourcesPanel concurrency fencing", () => {
  it("blocks synchronous duplicate PUT /resources submits and disables Cancel while saving", async () => {
    act(() => root.render(<ResourcesPanel />));
    await flush();
    requests.shift()!.resolve({ resources: [makeResource("runner-a", 2)] });
    await flush();

    act(() => findButton("Configure runners")!.click());
    await flush();

    const saveBtn = findButton("Save")!;
    act(() => {
      saveBtn.click();
      saveBtn.click();
    });
    expect(requests.filter((r) => r.method === "PUT")).toHaveLength(1);
    expect(findButton("Cancel")?.disabled).toBe(true);
  });

  it("drops pre-save GET poll results so they cannot overwrite newly saved resources", async () => {
    act(() => root.render(<ResourcesPanel />));
    await flush();
    const initialGet = requests.shift()!;
    initialGet.resolve({ resources: [makeResource("runner-old", 1)] });
    await flush();
    expect(host.textContent).toContain("runner-old");

    // Open editor and trigger save; simulate an overlapping stale poll GET that was in flight before save.
    act(() => findButton("Configure runners")!.click());
    await flush();
    // Simulate a manager-visible refresh GET arriving before save: trigger focus/visibility? We can test directly via initialGet staying pending!
    act(() => root.unmount());
    host.remove();
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    requests.length = 0;

    act(() => root.render(<ResourcesPanel />));
    await flush();
    const slowInitialGet = requests[0]!; // stays pending!
    act(() => findButton("Configure runners")!.click());
    await flush();
    act(() => findButton("Save")!.click());
    await flush();

    const putReq = requests.find((r) => r.method === "PUT")!;
    expect(putReq).toBeTruthy();
    putReq.resolve({});
    await flush();
    const postSaveGet = requests.filter((r) => r.method === "GET")[1]!;
    postSaveGet.resolve({ resources: [makeResource("runner-fresh", 4)] });
    await flush();
    expect(host.textContent).toContain("runner-fresh");

    // Now the pre-save slowInitialGet finally resolves with stale data -> must be ignored!
    slowInitialGet.resolve({ resources: [makeResource("runner-stale", 1)] });
    await flush();
    expect(host.textContent).toContain("runner-fresh");
    expect(host.textContent).not.toContain("runner-stale");
  });

  it("fences in-flight saves against manager switch, credentialOwner switch, and unmount without firing leaked follow-up GETs", async () => {
    act(() => root.render(<ResourcesPanel />));
    await flush();
    requests.shift()!.resolve({ resources: [makeResource("mgr-a-runner", 2)] });
    await flush();

    act(() => findButton("Configure runners")!.click());
    await flush();
    act(() => findButton("Save")!.click());
    await flush();
    const putA = requests.find((r) => r.method === "PUT")!;

    // Switch manager to work while PUT is in flight.
    await act(async () => chooseManager("work"));
    await flush();
    const getsAfterSwitch = requests.filter((r) => r.method === "GET").length;
    const getWork = requests.filter((r) => r.method === "GET").at(-1)!;
    getWork.resolve({ resources: [makeResource("mgr-work-runner", 3)] });
    await flush();
    expect(host.textContent).toContain("mgr-work-runner");

    // Stale PUT from manager A resolves -> must NOT fire a follow-up GET or overwrite work's resources.
    putA.resolve({});
    await flush();
    expect(requests.filter((r) => r.method === "GET")).toHaveLength(getsAfterSwitch);
    expect(host.textContent).toContain("mgr-work-runner");

    // Switch credential owner -> clears work's resources immediately and triggers fresh load.
    await act(async () => setOwner("owner-b"));
    await flush();
    expect(host.textContent).not.toContain("mgr-work-runner");
    const ownerBGet = requests.filter((r) => r.method === "GET").at(-1)!;
    ownerBGet.resolve({ resources: [makeResource("owner-b-runner", 5)] });
    await flush();
    expect(host.textContent).toContain("owner-b-runner");

    // Start save on owner-b then unmount -> resolving PUT must not fire a post-unmount GET.
    act(() => findButton("Configure runners")!.click());
    await flush();
    act(() => findButton("Save")!.click());
    await flush();
    const putB = requests.filter((r) => r.method === "PUT").at(-1)!;
    const getsBeforeUnmount = requests.filter((r) => r.method === "GET").length;
    act(() => root.unmount());
    putB.resolve({});
    await flush();
    expect(requests.filter((r) => r.method === "GET")).toHaveLength(getsBeforeUnmount);
  });

  it("preserves manager/account isolation and lock invariants across seeded random interleavings (MBT)", async () => {
    const hits = {
      saveDupBlocked: 0,
      stalePutDropped: 0,
      staleGetDropped: 0,
      abaManagerSwitch: 0,
      ownerSwitch: 0,
      unmountSettledSafely: 0,
      liveSaveCommitted: 0,
    };

    const managers = ["assistant", "work", "ops"];

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 4999);
      requests.length = 0;
      resetManagerChoice();
      setRosterDefault("assistant");
      currentOwner = "owner-a";
      let mounted = true;
      let activeManager = "assistant";
      let prevManager = "";
      tagEpoch = 1;

      const renderPanel = () => {
        act(() => root.render(<ResourcesPanel />));
      };

      renderPanel();
      await flush();

      for (let step = 0; step < 32; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (requests.length > 0 && rng.bool(0.7)) {
            const [op] = requests.splice(rng.int(requests.length), 1);
            const beforeCount = requests.length;
            if (rng.bool(0.4)) op!.reject(new Error("unmounted-err"));
            else op!.resolve(op!.method === "PUT" ? {} : { resources: [makeResource(`unm-${seed}-${step}`)] });
            await flush();
            expect(requests.length).toBe(beforeCount);
            hits.unmountSettledSafely += 1;
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            tagEpoch += 1;
            renderPanel();
            await flush();
          }
          continue;
        }

        if (roll < 16) {
          const others = managers.filter((m) => m !== activeManager);
          const next = prevManager && prevManager !== activeManager && rng.bool(0.5) ? prevManager : rng.pick(others);
          if (next === prevManager) hits.abaManagerSwitch += 1;
          prevManager = activeManager;
          activeManager = next;
          tagEpoch += 1;
          await act(async () => chooseManager(next));
          await flush();
        } else if (roll < 24) {
          tagEpoch += 1;
          await act(async () => setOwner(currentOwner === "owner-a" ? "owner-b" : "owner-a"));
          hits.ownerSwitch += 1;
          await flush();
        } else if (roll < 30) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          tagEpoch += 1;
        } else if (roll < 62) {
          // Open editor if not open, and attempt synchronous double-click on Save.
          if (!findButton("Save")) {
            const cfg = findButton("Configure runners");
            if (cfg && !cfg.disabled) {
              act(() => cfg.click());
              await flush();
            }
          }
          const saveBtn = findButton("Save");
          if (saveBtn && !saveBtn.disabled) {
            const putsBefore = requests.filter((r) => r.method === "PUT").length;
            act(() => {
              saveBtn.click();
              saveBtn.click();
            });
            const putsAfter = requests.filter((r) => r.method === "PUT").length;
            expect(putsAfter - putsBefore).toBeLessThanOrEqual(1);
            if (putsAfter - putsBefore === 1) hits.saveDupBlocked += 1;
            await flush();
          }
        } else if (requests.length > 0) {
          const stalePutIdx = requests.findIndex((r) => r.method === "PUT" && r.epoch !== tagEpoch);
          const staleIdx = stalePutIdx >= 0 ? stalePutIdx : requests.findIndex((r) => r.epoch !== tagEpoch);
          const idx = staleIdx >= 0 && rng.bool(0.6) ? staleIdx : rng.int(requests.length);
          const [op] = requests.splice(idx, 1);
          const isStale = op!.epoch !== tagEpoch;
          const fail = rng.bool(0.35);
          const marker = `res-${seed}-${step}-e${op!.epoch}`;
          const reqsBefore = requests.length;

          if (fail) op!.reject(new Error(`err-${marker}`));
          else if (op!.method === "PUT") op!.resolve({});
          else op!.resolve({ resources: [makeResource(marker)] });
          await flush();

          if (isStale) {
            expect(host.textContent).not.toContain(marker);
            expect(requests.length).toBe(reqsBefore);
            if (op!.method === "PUT") hits.stalePutDropped += 1;
            else hits.staleGetDropped += 1;
          } else if (op!.method === "PUT" && !fail) {
            expect(requests.length).toBe(reqsBefore + 1);
            hits.liveSaveCommitted += 1;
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

    expect(hits.saveDupBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.stalePutDropped).toBeGreaterThanOrEqual(3);
    expect(hits.staleGetDropped).toBeGreaterThanOrEqual(3);
    expect(hits.abaManagerSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.ownerSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
    expect(hits.liveSaveCommitted).toBeGreaterThanOrEqual(4);
  });
});
