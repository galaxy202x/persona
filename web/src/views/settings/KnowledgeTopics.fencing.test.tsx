// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setPairedToken, setToken } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { createPrng } from "../../test/mbt-engine";
import { KnowledgeTopicsSwitch } from "./KnowledgeTopics";

interface ApiCall {
  id: number;
  method: "GET" | "PUT";
  manager: string;
  owner: string;
  json?: { kb_topics: boolean };
  signal?: AbortSignal;
  settled: boolean;
  resolve: (v: { kb_topics?: boolean }) => void;
  reject: (e: Error) => void;
}

const calls: ApiCall[] = [];
const toasts: { text: string; tone?: string }[] = [];
let nextCallId = 1;

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: (
      _path: string,
      options?: {
        method?: "PUT";
        headers?: Record<string, string>;
        json?: { kb_topics: boolean };
        signal?: AbortSignal;
      },
    ) =>
      new Promise<{ kb_topics?: boolean }>((resolve, reject) => {
        const entry: ApiCall = {
          id: nextCallId++,
          method: options?.method ?? "GET",
          manager: options?.headers?.[MANAGER_HEADER] ?? "",
          owner: actual.credentialOwner(),
          json: options?.json,
          signal: options?.signal,
          settled: false,
          resolve: (v) => {
            entry.settled = true;
            resolve(v);
          },
          reject: (e) => {
            entry.settled = true;
            reject(e);
          },
        };
        calls.push(entry);
      }),
  };
});

vi.mock("../../ui/atoms", async (orig) => {
  const actual = await orig<typeof import("../../ui/atoms")>();
  return {
    ...actual,
    toast: (text: string, tone?: string) => {
      toasts.push({ text, tone });
    },
  };
});

let host: HTMLDivElement;
let root: Root;

const getSwitch = () => host.querySelector<HTMLButtonElement>('[role="switch"]');

beforeEach(async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  await initI18n("en");
  calls.length = 0;
  toasts.length = 0;
  nextCallId = 1;
  setToken("kt-init");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  await initI18n("zh-Hans");
});

describe("KnowledgeTopicsSwitch fencing", () => {
  it("blocks same-tick double-clicks, reloads on manager/owner switch, and suppresses stale GET/PUT responses and toasts", async () => {
    await act(async () => setToken("kt-owner-a"));
    await act(async () => root.render(<KnowledgeTopicsSwitch manager="mgr-a" />));
    expect(calls).toHaveLength(1);
    const getA = calls[0];
    expect(getA).toMatchObject({ method: "GET", manager: "mgr-a" });
    expect(getSwitch()?.disabled).toBe(true);

    await act(async () => getA.resolve({ kb_topics: true }));
    expect(getSwitch()?.disabled).toBe(false);
    expect(getSwitch()?.getAttribute("aria-checked")).toBe("true");

    // Same-tick double-click dispatches only one PUT.
    await act(async () => {
      getSwitch()!.click();
      getSwitch()!.click();
    });
    expect(calls).toHaveLength(2);
    const putA = calls[1];
    expect(putA).toMatchObject({ method: "PUT", manager: "mgr-a", json: { kb_topics: false } });
    expect(getSwitch()?.disabled).toBe(true);

    // Switch manager in place while putA is in flight: must reload mgr-b and reset loading state.
    await act(async () => root.render(<KnowledgeTopicsSwitch manager="mgr-b" />));
    expect(calls).toHaveLength(3);
    const getB = calls[2];
    expect(getB).toMatchObject({ method: "GET", manager: "mgr-b" });
    expect(getSwitch()?.disabled).toBe(true);

    // Stale putA rejection must not toast or mutate mgr-b.
    await act(async () => putA.reject(new Error("mgr-a-failed")));
    expect(toasts).toHaveLength(0);
    expect(getSwitch()?.disabled).toBe(true);

    // Switch credential owner before getB resolves: getB must be aborted and ignored even if resolved.
    await act(async () => setPairedToken("kt-owner-b"));
    expect(getB.signal?.aborted).toBe(true);
    expect(calls).toHaveLength(4);
    const getB2 = calls[3];
    await act(async () => getB.resolve({ kb_topics: false }));
    expect(getSwitch()?.disabled).toBe(true);

    await act(async () => getB2.resolve({ kb_topics: true }));
    expect(getSwitch()?.disabled).toBe(false);
    expect(getSwitch()?.getAttribute("aria-checked")).toBe("true");
  });

  it("suppresses post-unmount PUT failure toast when unmounted mid-save", async () => {
    await act(async () => setToken("kt-unm"));
    await act(async () => root.render(<KnowledgeTopicsSwitch manager="mgr-a" />));
    await act(async () => calls[0].resolve({ kb_topics: true }));

    await act(async () => getSwitch()!.click());
    const put = calls[1];
    await act(async () => root.unmount());
    await act(async () => put.reject(new Error("after-unmount")));
    expect(toasts).toHaveLength(0);
  });

  it("bounded seeded interleaving property holds across GET/PUT races, manager/owner switches, double-clicks, and unmount", async () => {
    const seeds = [17, 43, 67, 101, 139];
    const managers = ["mgr-a", "mgr-b"] as const;
    const tokens = ["kt-tok-a", "kt-tok-b"] as const;
    const hits = {
      getResolvedLive: 0,
      getResolvedStale: 0,
      putSucceededLive: 0,
      putRollbackLive: 0,
      putStaleSuppressed: 0,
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

      await act(async () => setPairedToken(`kt-init-s${seed}`));
      let curOwner = credentialOwner();
      let curManager: string = managers[0];
      let mounted = true;
      let scopeEpoch = 1;
      let mountToken = 1;
      const model: {
        on: boolean | null;
        busy: boolean;
        prevOn: boolean | null;
        hasError: boolean;
        expectedToasts: number;
      } = {
        on: null,
        busy: false,
        prevOn: null,
        hasError: false,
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
        await act(async () => root.render(<KnowledgeTopicsSwitch manager={curManager} />));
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
        const sw = getSwitch();
        expect(sw).not.toBeNull();
        expect(sw!.getAttribute("aria-checked")).toBe(String(model.on ?? true));
        expect(sw!.disabled).toBe(model.on === null || model.busy);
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
            if (req.call.method === "GET") hits.getResolvedStale++;
            else hits.putStaleSuppressed++;
            if (rng.bool(0.5)) await act(async () => req.call.resolve({ kb_topics: rng.bool(0.5) }));
            else await act(async () => req.call.reject(new Error(`unm-err-${req.call.id}`)));
          } else {
            mounted = true;
            mountToken++;
            scopeEpoch++;
            model.on = null;
            model.busy = false;
            model.prevOn = null;
            model.hasError = false;
            root = createRoot(host);
            await renderCurrent();
          }
          continue;
        }

        if (action < 22 && liveGet) {
          const val = rng.bool(0.5);
          if (rng.bool(0.8)) {
            model.on = val;
            model.hasError = false;
            hits.getResolvedLive++;
            await act(async () => liveGet.call.resolve({ kb_topics: val }));
          } else {
            model.hasError = true;
            await act(async () => liveGet.call.reject(new Error(`get-err-${liveGet.call.id}`)));
          }
        } else if (action < 44 && livePut) {
          if (rng.bool(0.6)) {
            const nextVal = livePut.call.json!.kb_topics;
            model.on = nextVal;
            model.busy = false;
            model.prevOn = null;
            hits.putSucceededLive++;
            await act(async () => livePut.call.resolve({ kb_topics: nextVal }));
          } else {
            model.on = model.prevOn;
            model.busy = false;
            model.prevOn = null;
            model.expectedToasts++;
            hits.putRollbackLive++;
            await act(async () => livePut.call.reject(new Error(`put-err-${livePut.call.id}`)));
          }
        } else if (action < 60 && staleReqs.length > 0) {
          const req = rng.pick(staleReqs);
          if (req.call.method === "GET") hits.getResolvedStale++;
          else hits.putStaleSuppressed++;
          if (rng.bool(0.5)) await act(async () => req.call.resolve({ kb_topics: rng.bool(0.5) }));
          else await act(async () => req.call.reject(new Error(`stale-err-${req.call.id}`)));
        } else if (action < 78 && model.on !== null && !model.busy) {
          const sw = getSwitch()!;
          const before = calls.length;
          const doDouble = rng.bool(0.45);
          model.prevOn = model.on;
          model.on = !model.on;
          model.busy = true;
          await act(async () => {
            sw.click();
            if (doDouble) sw.click();
          });
          expect(calls.length - before).toBe(1);
          if (doDouble) hits.doubleClickBlocked++;
          syncNewCalls();
        } else if (action < 85) {
          const tok = rng.pick(tokens);
          scopeEpoch++;
          model.on = null;
          model.busy = false;
          model.prevOn = null;
          model.hasError = false;
          hits.ownerSwitch++;
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
          curOwner = credentialOwner();
          void curOwner;
          syncNewCalls();
        } else if (action < 92) {
          curManager = curManager === managers[0] ? managers[1] : managers[0];
          scopeEpoch++;
          model.on = null;
          model.busy = false;
          model.prevOn = null;
          model.hasError = false;
          hits.managerSwitch++;
          await renderCurrent();
        } else {
          if (livePut || liveGet) hits.unmountMidFlight++;
          mounted = false;
          model.on = null;
          model.busy = false;
          model.prevOn = null;
          model.hasError = false;
          await act(async () => root.unmount());
        }
      }

      assertInvariants();
      if (mounted) {
        await act(async () => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.getResolvedLive).toBeGreaterThan(0);
    expect(hits.getResolvedStale).toBeGreaterThan(0);
    expect(hits.putSucceededLive).toBeGreaterThan(0);
    expect(hits.putRollbackLive).toBeGreaterThan(0);
    expect(hits.putStaleSuppressed).toBeGreaterThan(0);
    expect(hits.managerSwitch).toBeGreaterThan(0);
    expect(hits.ownerSwitch).toBeGreaterThan(0);
    expect(hits.doubleClickBlocked).toBeGreaterThan(0);
    expect(hits.unmountMidFlight).toBeGreaterThan(0);
  });
});
