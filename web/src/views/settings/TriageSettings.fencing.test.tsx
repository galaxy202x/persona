// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { ApiError, credentialOwner, setPairedToken, setToken } from "../../lib/api";
import type { TriageSwitches } from "../../lib/types";
import { createPrng } from "../../test/mbt-engine";
import { TriageSettings } from "./TriageSettings";

interface ApiCall {
  id: number;
  method: "GET" | "PUT";
  owner: string;
  json?: TriageSwitches;
  signal?: AbortSignal;
  settled: boolean;
  resolve: (v: unknown) => void;
  reject: (e: Error) => void;
}

const calls: ApiCall[] = [];
const toasts: { text: string; tone?: string }[] = [];
let nextCallId = 1;

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: (_path: string, options?: { method?: string; json?: TriageSwitches; signal?: AbortSignal }) =>
      new Promise((resolve, reject) => {
        const entry: ApiCall = {
          id: nextCallId++,
          method: options?.method === "PUT" ? "PUT" : "GET",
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

const ON: TriageSwitches = { enabled: true, auto_continue: true, wake: true, decide: true };
const OFF: TriageSwitches = { enabled: false, auto_continue: false, wake: false, decide: false };

let host: HTMLDivElement;
let root: Root;

const getMainSwitch = () =>
  [...host.querySelectorAll<HTMLButtonElement>('[role="switch"]')].find(
    (b) => b.getAttribute("aria-label") === t("settings-triagesettings.title"),
  );

const getRetryBtn = () =>
  [...host.querySelectorAll<HTMLButtonElement>("button")].find(
    (b) => b.textContent === t("settings-triagesettings.retry"),
  );

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  calls.length = 0;
  toasts.length = 0;
  nextCallId = 1;
  setToken("triage-init");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("TriageSettings fencing", () => {
  it("resets switches, unsupported 404 state, and busy lock on credentialOwner switch and drops stale PUTs", async () => {
    await act(async () => setToken("triage-owner-a"));
    const ownerA = credentialOwner();

    await act(async () => root.render(<TriageSettings />));
    expect(calls).toHaveLength(1);
    expect(calls[0]).toMatchObject({ method: "GET", owner: ownerA });
    expect(calls[0].signal).toBeInstanceOf(AbortSignal);
    expect(calls[0].signal?.aborted).toBe(false);

    // Owner A hub lacks the route (404 -> unsupported).
    await act(async () => calls[0].reject(new ApiError(404, "not found", {})));
    expect(host.textContent).toContain(t("settings-triagesettings.unsupported"));

    // Switch to Owner B -> unsupported latch MUST clear synchronously and GET fires for Owner B.
    await act(async () => setPairedToken("triage-owner-b"));
    const ownerB = credentialOwner();
    expect(ownerB).not.toBe(ownerA);
    expect(host.textContent).not.toContain(t("settings-triagesettings.unsupported"));
    expect(calls).toHaveLength(2);
    expect(calls[1]).toMatchObject({ method: "GET", owner: ownerB });

    await act(async () => calls[1].resolve(ON));
    expect(getMainSwitch()?.getAttribute("aria-checked")).toBe("true");

    // Start a PUT on Owner B, then switch to Owner C.
    await act(async () => getMainSwitch()!.click());
    const putB = calls[2];
    expect(putB).toMatchObject({ method: "PUT", owner: ownerB });
    expect(getMainSwitch()?.disabled).toBe(true);

    await act(async () => setPairedToken("triage-owner-c"));
    const ownerC = credentialOwner();
    // Owner B's switches must clear synchronously while Owner C loads.
    expect(getMainSwitch()).toBeUndefined();
    expect(calls[3]).toMatchObject({ method: "GET", owner: ownerC });

    // Owner B's late PUT rejection must not resurrect switches or show an error toast in Owner C.
    await act(async () => putB.reject(new Error("owner-b-put-failed")));
    expect(getMainSwitch()).toBeUndefined();
    expect(toasts).toHaveLength(0);

    // Owner C loads OFF and must NOT be locked by Owner B's PUT.
    await act(async () => calls[3].resolve(OFF));
    expect(getMainSwitch()?.getAttribute("aria-checked")).toBe("false");
    expect(getMainSwitch()?.disabled).toBe(false);
  });

  it("aborts in-flight GET on owner switch and unmount", async () => {
    await act(async () => setToken("triage-abort-a"));
    await act(async () => root.render(<TriageSettings />));
    const getA = calls[0];
    expect(getA.signal?.aborted).toBe(false);

    await act(async () => setPairedToken("triage-abort-b"));
    expect(getA.signal?.aborted).toBe(true);
    const getB = calls[1];
    expect(getB.signal?.aborted).toBe(false);

    await act(async () => root.unmount());
    expect(getB.signal?.aborted).toBe(true);
  });

  it("bounded seeded interleaving property holds across owner switches, retries, double-clicks, and unmount", async () => {
    const seeds = [47, 79, 113, 149, 181];
    const tokens = ["tok-a", "tok-b"] as const;
    const hits = {
      ownerSwitch: 0,
      staleGetAborted: 0,
      stalePutDropped: 0,
      livePutSucceeded: 0,
      livePutRollback: 0,
      doubleClickBlocked: 0,
      unsupportedRecoveredOnSwitch: 0,
      retryDispatched: 0,
      unmountDrop: 0,
    };

    for (const seed of seeds) {
      const rng = createPrng(seed);
      calls.length = 0;
      toasts.length = 0;
      nextCallId = 1;

      await act(async () => setPairedToken(`tr-init-s${seed}`));
      let curOwner = credentialOwner();
      let mounted = true;
      let viewEpoch = 1;
      let activeGetId: number | null = null;
      const model: {
        enabled: boolean | null;
        busy: boolean;
        prevEnabled: boolean | null;
        unsupported: boolean;
        error: string | null;
        expectedToasts: number;
      } = { enabled: null, busy: false, prevEnabled: null, unsupported: false, error: null, expectedToasts: 0 };

      interface Tracked {
        call: ApiCall;
        viewEpoch: number;
      }
      const tracked = new Map<number, Tracked>();
      const syncNewCalls = () => {
        for (const c of calls) {
          if (!tracked.has(c.id)) {
            tracked.set(c.id, { call: c, viewEpoch });
            if (c.method === "GET") activeGetId = c.id;
          }
        }
      };
      const startNewView = () => {
        viewEpoch++;
        activeGetId = null;
        model.enabled = null;
        model.busy = false;
        model.prevEnabled = null;
        model.unsupported = false;
        model.error = null;
      };

      await act(async () => root.render(<TriageSettings />));
      syncNewCalls();

      const assertInvariants = () => {
        for (const req of tracked.values()) {
          if (req.call.method === "GET" && (!mounted || req.viewEpoch !== viewEpoch || req.call.id !== activeGetId)) {
            expect(req.call.signal?.aborted).toBe(true);
          }
        }
        const livePuts = [...tracked.values()].filter(
          (r) => !r.call.settled && r.call.method === "PUT" && mounted && r.viewEpoch === viewEpoch,
        );
        expect(livePuts.length).toBeLessThanOrEqual(1);
        expect(toasts.length).toBe(model.expectedToasts);

        if (!mounted) return;
        const text = host.textContent ?? "";
        for (const req of tracked.values()) {
          if (req.call.owner !== curOwner) {
            expect(text).not.toContain(`gerr-${req.call.owner}-${req.call.id}`);
          }
        }
        const sw = getMainSwitch();
        if (model.enabled === null) {
          expect(sw).toBeUndefined();
          if (model.unsupported) expect(text).toContain(t("settings-triagesettings.unsupported"));
          if (model.error) expect(text).toContain(model.error);
        } else {
          expect(sw).toBeTruthy();
          expect(sw!.getAttribute("aria-checked")).toBe(String(model.enabled));
          expect(sw!.disabled).toBe(model.busy);
        }
      };

      for (let step = 0; step < 40; step++) {
        assertInvariants();
        const pending = [...tracked.values()].filter((r) => !r.call.settled);
        const liveGet = pending.find((r) => r.call.method === "GET" && mounted && r.viewEpoch === viewEpoch);
        const livePut = pending.find((r) => r.call.method === "PUT" && mounted && r.viewEpoch === viewEpoch);
        const staleReqs = pending.filter((r) => r !== liveGet && r !== livePut);
        const action = rng.int(100);

        if (!mounted) {
          if (staleReqs.length > 0 && action < 55) {
            const req = rng.pick(staleReqs);
            if (req.call.method === "GET") {
              expect(req.call.signal?.aborted).toBe(true);
              hits.staleGetAborted++;
            } else {
              hits.stalePutDropped++;
            }
            hits.unmountDrop++;
            await act(async () => {
              if (rng.bool(0.5)) req.call.resolve(ON);
              else req.call.reject(new Error(`gerr-${req.call.owner}-${req.call.id}`));
            });
          } else {
            mounted = true;
            startNewView();
            root = createRoot(host);
            await act(async () => root.render(<TriageSettings />));
            syncNewCalls();
          }
          continue;
        }

        if (action < 24 && liveGet) {
          const outcome = rng.int(10);
          if (outcome < 6) {
            const nextOn = rng.bool(0.5);
            model.enabled = nextOn;
            model.unsupported = false;
            model.error = null;
            await act(async () => liveGet.call.resolve(nextOn ? ON : OFF));
          } else if (outcome < 8) {
            model.enabled = null;
            model.unsupported = true;
            model.error = null;
            await act(async () => liveGet.call.reject(new ApiError(404, "not found", {})));
          } else {
            const msg = `gerr-${liveGet.call.owner}-${liveGet.call.id}`;
            model.enabled = null;
            model.unsupported = false;
            model.error = msg;
            await act(async () => liveGet.call.reject(new Error(msg)));
          }
        } else if (action < 44 && livePut) {
          if (rng.bool(0.55)) {
            const echoed = livePut.call.json?.enabled ?? false;
            model.enabled = echoed;
            model.busy = false;
            model.prevEnabled = null;
            hits.livePutSucceeded++;
            await act(async () => livePut.call.resolve(echoed ? ON : OFF));
          } else {
            model.enabled = model.prevEnabled;
            model.busy = false;
            model.prevEnabled = null;
            model.expectedToasts++;
            hits.livePutRollback++;
            await act(async () => livePut.call.reject(new Error(`perr-${livePut.call.id}`)));
          }
        } else if (action < 58 && staleReqs.length > 0) {
          const req = rng.pick(staleReqs);
          if (req.call.method === "GET") {
            expect(req.call.signal?.aborted).toBe(true);
            hits.staleGetAborted++;
          } else {
            hits.stalePutDropped++;
          }
          await act(async () => {
            if (rng.bool(0.5)) req.call.resolve(ON);
            else req.call.reject(new Error(`gerr-${req.call.owner}-${req.call.id}`));
          });
        } else if (action < 72 && model.enabled !== null && !model.busy) {
          const sw = getMainSwitch()!;
          const before = calls.length;
          const doDouble = rng.bool(0.45);
          model.prevEnabled = model.enabled;
          model.enabled = !model.enabled;
          model.busy = true;
          await act(async () => {
            sw.click();
            if (doDouble) sw.click();
          });
          expect(calls.length - before).toBe(1);
          if (doDouble) hits.doubleClickBlocked++;
          syncNewCalls();
        } else if (action < 80 && model.error) {
          const retryBtn = getRetryBtn();
          if (retryBtn) {
            startNewView();
            hits.retryDispatched++;
            await act(async () => retryBtn.click());
            syncNewCalls();
          }
        } else if (action < 92) {
          const wasUnsupported = model.unsupported;
          const tok = rng.pick(tokens);
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
          curOwner = credentialOwner();
          hits.ownerSwitch++;
          if (wasUnsupported) hits.unsupportedRecoveredOnSwitch++;
          startNewView();
          syncNewCalls();
        } else {
          mounted = false;
          startNewView();
          await act(async () => root.unmount());
        }
      }

      assertInvariants();
      if (mounted) {
        await act(async () => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.ownerSwitch).toBeGreaterThan(0);
    expect(hits.staleGetAborted).toBeGreaterThan(0);
    expect(hits.stalePutDropped).toBeGreaterThan(0);
    expect(hits.livePutSucceeded).toBeGreaterThan(0);
    expect(hits.livePutRollback).toBeGreaterThan(0);
    expect(hits.doubleClickBlocked).toBeGreaterThan(0);
    expect(hits.unsupportedRecoveredOnSwitch).toBeGreaterThan(0);
    expect(hits.retryDispatched).toBeGreaterThan(0);
    expect(hits.unmountDrop).toBeGreaterThan(0);
  });
});
