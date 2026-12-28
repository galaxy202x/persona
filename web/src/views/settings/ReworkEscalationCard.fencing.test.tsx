// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { credentialOwner, setPairedToken, setToken } from "../../lib/api";
import type { ReworkEscalationRequester } from "../../lib/rework-escalation-api";
import { createPrng } from "../../test/mbt-engine";
import { ReworkEscalationCard } from "./ReworkEscalationCard";

interface ApiCall {
  id: number;
  manager: string;
  owner: string;
  method: "GET" | "PUT";
  json?: Record<string, unknown>;
  signal?: AbortSignal;
  settled: boolean;
  resolve: (v: unknown) => void;
  reject: (e: Error) => void;
}

const calls: ApiCall[] = [];
const toasts: { text: string; tone?: string }[] = [];
let nextCallId = 1;

vi.mock("../../ui/atoms", async (orig) => {
  const actual = await orig<typeof import("../../ui/atoms")>();
  return {
    ...actual,
    toast: (text: string, tone?: string) => {
      toasts.push({ text, tone });
    },
  };
});

function makeRequester(manager: string): ReworkEscalationRequester {
  return (<T,>(_path: string, options?: { method?: string; json?: unknown; signal?: AbortSignal }) =>
    new Promise<T>((resolve, reject) => {
      const entry: ApiCall = {
        id: nextCallId++,
        manager,
        owner: credentialOwner(),
        method: options?.method === "PUT" ? "PUT" : "GET",
        json: options?.json as Record<string, unknown> | undefined,
        signal: options?.signal,
        settled: false,
        resolve: (v) => {
          entry.settled = true;
          resolve(v as T);
        },
        reject: (e) => {
          entry.settled = true;
          reject(e);
        },
      };
      calls.push(entry);
    })) as ReworkEscalationRequester;
}

let host: HTMLDivElement;
let root: Root;

const masterSwitch = () =>
  host.querySelector<HTMLButtonElement>('[data-rework-escalation] button[role="switch"]');
const saveButton = () =>
  [...host.querySelectorAll<HTMLButtonElement>("[data-rework-escalation] button")].find(
    (b) => b.textContent?.trim() === t("common.save"),
  ) ?? null;
const savedCheck = () =>
  [...host.querySelectorAll<HTMLSpanElement>("[data-rework-escalation] span")].find(
    (s) => s.textContent?.trim() === "✓",
  ) ?? null;

beforeEach(async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  await initI18n("en");
  calls.length = 0;
  toasts.length = 0;
  nextCallId = 1;
  setToken("rework-init");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  await initI18n("zh-Hans");
});

describe("ReworkEscalationCard & ReworkEscalationSettings fencing", () => {
  it("keeps Save available when disabling an enabled config and hides the saved checkmark after a failed save", async () => {
    await act(async () => setToken("rework-disable"));
    const reqA = makeRequester("mgr-a");

    await act(async () => root.render(<ReworkEscalationCard requester={reqA} />));
    expect(calls).toHaveLength(1);
    await act(async () => calls[0].resolve({ enabled: true, idle_failure: true, top_action: "retry_top" }));

    expect(masterSwitch()?.getAttribute("aria-checked")).toBe("true");
    // Toggle OFF: Save button must stay rendered and enabled so disabling can be persisted.
    await act(async () => masterSwitch()!.click());
    expect(masterSwitch()?.getAttribute("aria-checked")).toBe("false");
    expect(saveButton()).not.toBeNull();
    expect(saveButton()!.disabled).toBe(false);

    // Same-tick double-click on Save must dispatch only one PUT.
    await act(async () => {
      saveButton()!.click();
      saveButton()!.click();
    });
    expect(calls).toHaveLength(2);
    const putFail = calls[1];
    expect(putFail.method).toBe("PUT");
    expect(putFail.json?.enabled).toBe(false);

    // Reject PUT: error toast fires, and reverting toggle back to true must NOT show a false ✓ checkmark.
    await act(async () => putFail.reject(new Error("boom")));
    expect(toasts).toHaveLength(1);
    expect(toasts[0].tone).toBe("error");
    await act(async () => masterSwitch()!.click());
    expect(savedCheck()).toBeNull();

    // Toggle OFF again and succeed: ✓ appears and enabled:false is persisted.
    await act(async () => masterSwitch()!.click());
    await act(async () => saveButton()!.click());
    expect(calls).toHaveLength(3);
    await act(async () => calls[2].resolve({ enabled: false, idle_failure: true, top_action: "retry_top" }));
    expect(savedCheck()).not.toBeNull();
    expect(toasts).toHaveLength(2);
    expect(toasts[1].tone).toBe("ok");
  });

  it("fences loads, saves, and toasts across requester (manager) switches and credential-owner switches", async () => {
    await act(async () => setToken("rework-owner-a"));
    const reqA = makeRequester("mgr-a");
    const reqB = makeRequester("mgr-b");

    await act(async () => root.render(<ReworkEscalationCard requester={reqA} />));
    await act(async () => calls[0].resolve({ enabled: false }));
    await act(async () => masterSwitch()!.click());
    await act(async () => saveButton()!.click());
    expect(calls).toHaveLength(2);
    const putA = calls[1];
    expect(putA).toMatchObject({ manager: "mgr-a", method: "PUT" });

    // Switch manager requester to mgr-b while putA is in flight.
    await act(async () => root.render(<ReworkEscalationCard requester={reqB} />));
    expect(calls).toHaveLength(3);
    const getB = calls[2];
    expect(getB).toMatchObject({ manager: "mgr-b", method: "GET" });
    await act(async () => getB.resolve({ enabled: false }));
    expect(masterSwitch()?.getAttribute("aria-checked")).toBe("false");

    // Stale putA resolution from mgr-a must not overwrite mgr-b's config or show a toast.
    await act(async () => putA.resolve({ enabled: true }));
    expect(masterSwitch()?.getAttribute("aria-checked")).toBe("false");
    expect(toasts).toHaveLength(0);

    // Switch credential owner on mgr-b: must re-fetch and abort/fence previous owner's requests.
    await act(async () => masterSwitch()!.click());
    await act(async () => saveButton()!.click());
    expect(calls).toHaveLength(4);
    const putB = calls[3];

    await act(async () => setPairedToken("rework-owner-b"));
    expect(calls).toHaveLength(5);
    const getB2 = calls[4];
    expect(getB2).toMatchObject({ manager: "mgr-b", method: "GET" });

    // Stale putB rejection must not toast or mutate owner B.
    await act(async () => putB.reject(new Error("old-owner-err")));
    expect(toasts).toHaveLength(0);

    await act(async () => getB2.resolve({ enabled: true }));
    expect(masterSwitch()?.getAttribute("aria-checked")).toBe("true");
  });

  it("bounded seeded interleaving property holds across GET/PUT races, manager/owner switches, double-clicks, and unmount", async () => {
    const seeds = [31, 61, 97, 127, 163];
    const reqs = {
      "mgr-a": makeRequester("mgr-a"),
      "mgr-b": makeRequester("mgr-b"),
    } as const;
    const managers = ["mgr-a", "mgr-b"] as const;
    const tokens = ["rw-tok-a", "rw-tok-b"] as const;
    const hits = {
      getLive: 0,
      getStale: 0,
      putSuccessLive: 0,
      putFailLive: 0,
      putStaleSuppressed: 0,
      disableSaved: 0,
      managerSwitch: 0,
      ownerSwitch: 0,
      doubleClickBlocked: 0,
      unmountMidFlight: 0,
    };

    for (const seed of seeds) {
      const rng = createPrng(seed);
      calls.length = 0;
      toasts.length = 0;
      nextCallId = 1;

      await act(async () => setPairedToken(`rw-init-s${seed}`));
      let curManager: (typeof managers)[number] = managers[0];
      let mounted = true;
      let scopeEpoch = 1;
      let mountToken = 1;
      const model: {
        loadState: "loading" | "ready" | "error";
        storedEnabled: boolean;
        draftEnabled: boolean;
        saving: boolean;
        expectedToasts: number;
      } = {
        loadState: "loading",
        storedEnabled: false,
        draftEnabled: false,
        saving: false,
        expectedToasts: 0,
      };

      interface Tracked {
        call: ApiCall;
        scopeEpoch: number;
        mountToken: number;
      }
      const tracked = new Map<number, Tracked>();
      const syncNewCalls = () => {
        for (const c of calls) {
          if (!tracked.has(c.id)) tracked.set(c.id, { call: c, scopeEpoch, mountToken });
        }
      };

      const renderCurrent = async () => {
        await act(async () => root.render(<ReworkEscalationCard requester={reqs[curManager]} />));
        syncNewCalls();
      };
      await renderCurrent();

      const assertInvariants = () => {
        const livePuts = [...tracked.values()].filter(
          (r) => !r.call.settled && r.call.method === "PUT" && mounted && r.scopeEpoch === scopeEpoch && r.mountToken === mountToken,
        );
        expect(livePuts.length).toBeLessThanOrEqual(1);
        expect(toasts.length).toBe(model.expectedToasts);

        if (!mounted) return;
        if (model.loadState === "ready") {
          const sw = masterSwitch();
          expect(sw).not.toBeNull();
          expect(sw!.getAttribute("aria-checked")).toBe(String(model.draftEnabled));
          expect(sw!.disabled).toBe(model.saving);
          const dirty = model.draftEnabled !== model.storedEnabled;
          const btn = saveButton();
          if (model.draftEnabled || dirty) {
            expect(btn).not.toBeNull();
            expect(btn!.disabled).toBe(model.saving || !dirty);
          }
        }
      };

      for (let step = 0; step < 52; step++) {
        assertInvariants();
        const pending = [...tracked.values()].filter((r) => !r.call.settled);
        const liveReqs = pending.filter((r) => mounted && r.scopeEpoch === scopeEpoch && r.mountToken === mountToken);
        const livePut = liveReqs.find((r) => r.call.method === "PUT");
        const liveGet = liveReqs.find((r) => r.call.method === "GET" && !r.call.signal?.aborted);
        const staleReqs = pending.filter((r) => r !== livePut && r !== liveGet);
        const action = rng.int(100);

        if (!mounted) {
          if (staleReqs.length > 0 && action < 55) {
            const req = rng.pick(staleReqs);
            if (req.call.method === "GET") hits.getStale++;
            else hits.putStaleSuppressed++;
            if (rng.bool(0.5)) await act(async () => req.call.resolve({ enabled: rng.bool(0.5) }));
            else await act(async () => req.call.reject(new Error(`unm-err-${req.call.id}`)));
          } else {
            mounted = true;
            mountToken++;
            scopeEpoch++;
            model.loadState = "loading";
            model.saving = false;
            root = createRoot(host);
            await renderCurrent();
          }
          continue;
        }

        if (action < 22 && liveGet) {
          const en = rng.bool(0.5);
          if (rng.bool(0.85)) {
            model.loadState = "ready";
            model.storedEnabled = en;
            model.draftEnabled = en;
            hits.getLive++;
            await act(async () => liveGet.call.resolve({ enabled: en }));
          } else {
            model.loadState = "error";
            await act(async () => liveGet.call.reject(new Error(`get-err-${liveGet.call.id}`)));
          }
        } else if (action < 44 && livePut) {
          if (rng.bool(0.6)) {
            const nextEn = Boolean(livePut.call.json?.enabled);
            if (!nextEn) hits.disableSaved++;
            model.storedEnabled = nextEn;
            model.draftEnabled = nextEn;
            model.saving = false;
            model.expectedToasts++;
            hits.putSuccessLive++;
            await act(async () => livePut.call.resolve({ enabled: nextEn }));
          } else {
            model.saving = false;
            model.expectedToasts++;
            hits.putFailLive++;
            await act(async () => livePut.call.reject(new Error(`put-err-${livePut.call.id}`)));
          }
        } else if (action < 58 && staleReqs.length > 0) {
          const req = rng.pick(staleReqs);
          if (req.call.method === "GET") hits.getStale++;
          else hits.putStaleSuppressed++;
          if (rng.bool(0.5)) await act(async () => req.call.resolve({ enabled: rng.bool(0.5) }));
          else await act(async () => req.call.reject(new Error(`stale-err-${req.call.id}`)));
        } else if (action < 78 && model.loadState === "ready" && !model.saving) {
          if (model.draftEnabled === model.storedEnabled) {
            model.draftEnabled = !model.draftEnabled;
            await act(async () => masterSwitch()!.click());
          } else {
            const btn = saveButton()!;
            const before = calls.length;
            const doDouble = rng.bool(0.45);
            model.saving = true;
            await act(async () => {
              btn.click();
              if (doDouble) btn.click();
            });
            expect(calls.length - before).toBe(1);
            if (doDouble) hits.doubleClickBlocked++;
            syncNewCalls();
          }
        } else if (action < 85) {
          const tok = rng.pick(tokens);
          scopeEpoch++;
          model.loadState = "loading";
          model.saving = false;
          hits.ownerSwitch++;
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
          syncNewCalls();
        } else if (action < 93) {
          curManager = curManager === managers[0] ? managers[1] : managers[0];
          scopeEpoch++;
          model.loadState = "loading";
          model.saving = false;
          hits.managerSwitch++;
          await renderCurrent();
        } else {
          if (livePut || liveGet) hits.unmountMidFlight++;
          mounted = false;
          model.loadState = "loading";
          model.saving = false;
          await act(async () => root.unmount());
        }
      }

      assertInvariants();
      if (mounted) {
        await act(async () => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.getLive).toBeGreaterThan(0);
    expect(hits.getStale).toBeGreaterThan(0);
    expect(hits.putSuccessLive).toBeGreaterThan(0);
    expect(hits.putFailLive).toBeGreaterThan(0);
    expect(hits.putStaleSuppressed).toBeGreaterThan(0);
    expect(hits.disableSaved).toBeGreaterThan(0);
    expect(hits.managerSwitch).toBeGreaterThan(0);
    expect(hits.ownerSwitch).toBeGreaterThan(0);
    expect(hits.doubleClickBlocked).toBeGreaterThan(0);
    expect(hits.unmountMidFlight).toBeGreaterThan(0);
  });
});
