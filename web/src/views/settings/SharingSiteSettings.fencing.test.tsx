// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { ApiError, credentialOwner, setPairedToken, setToken } from "../../lib/api";
import type { SharingSite } from "../../sharing/types";
import { createPrng } from "../../test/mbt-engine";
import { SharingSiteSettings } from "./SharingSiteSettings";

interface ApiCall {
  id: number;
  method: "GET" | "PUT";
  owner: string;
  json?: { origin: string };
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
    api: (_path: string, options?: { method?: string; json?: { origin: string }; signal?: AbortSignal }) =>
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

const mkSite = (origin: string, source: "default" | "settings" = "default"): SharingSite => ({
  origin,
  default_origin: "https://default.example.com",
  source,
  ready: Boolean(origin),
  http: false,
  can_edit: true,
});

let host: HTMLDivElement;
let root: Root;

const getCurrentOrigin = () => host.querySelector("[data-settings-sharing-current]")?.textContent ?? null;
const getInput = () => host.querySelector<HTMLInputElement>("input[type=url]");
const getSaveBtn = () => host.querySelector<HTMLButtonElement>('[data-testid="settings-sharing-save"]');

function typeUrl(el: HTMLInputElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  setter.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

beforeEach(async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  await initI18n("en");
  calls.length = 0;
  toasts.length = 0;
  nextCallId = 1;
  setToken("sharing-site-init");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  await initI18n("zh-Hans");
});

describe("SharingSiteSettings fencing", () => {
  it("resets site, draft input, error, and busy lock on credentialOwner switch, aborts prior GET, and drops stale PUTs", async () => {
    await act(async () => setToken("sharing-owner-a"));
    const ownerA = credentialOwner();

    await act(async () => root.render(<SharingSiteSettings />));
    expect(calls).toHaveLength(1);
    expect(calls[0]).toMatchObject({ method: "GET", owner: ownerA });
    expect(calls[0].signal).toBeInstanceOf(AbortSignal);
    expect(calls[0].signal?.aborted).toBe(false);

    // Owner A hub lacks /sharing/site -> hidden.
    await act(async () => calls[0].reject(new ApiError(404, "not found", {})));
    expect(getCurrentOrigin()).toBeNull();

    // Switch to Owner B -> must immediately query Owner B.
    await act(async () => setPairedToken("sharing-owner-b"));
    const ownerB = credentialOwner();
    expect(ownerB).not.toBe(ownerA);
    expect(calls).toHaveLength(2);
    expect(calls[1]).toMatchObject({ method: "GET", owner: ownerB });

    await act(async () => calls[1].resolve(mkSite("https://owner-b.example.com")));
    expect(getCurrentOrigin()).toBe("https://owner-b.example.com");

    // Type draft and start PUT under Owner B.
    await act(async () => typeUrl(getInput()!, "https://custom-b.example.com"));
    await act(async () => getSaveBtn()!.click());
    const putB = calls[2];
    expect(putB).toMatchObject({ method: "PUT", owner: ownerB, json: { origin: "https://custom-b.example.com" } });
    expect(getSaveBtn()!.disabled).toBe(true);

    // Switch to Owner C before Owner B's PUT settles.
    await act(async () => setPairedToken("sharing-owner-c"));
    const ownerC = credentialOwner();
    // Owner B's section must disappear synchronously while Owner C loads.
    expect(getCurrentOrigin()).toBeNull();
    expect(calls[3]).toMatchObject({ method: "GET", owner: ownerC });

    // Owner B's late PUT resolution must NOT leak into Owner C or emit a toast.
    await act(async () => putB.resolve(mkSite("https://custom-b.example.com", "settings")));
    expect(getCurrentOrigin()).toBeNull();
    expect(toasts).toHaveLength(0);

    // Owner C loads cleanly and is NOT locked by Owner B's PUT.
    await act(async () => calls[3].resolve(mkSite("https://owner-c.example.com")));
    expect(getCurrentOrigin()).toBe("https://owner-c.example.com");
    expect(getInput()?.value).toBe("");
    await act(async () => typeUrl(getInput()!, "https://custom-c.example.com"));
    expect(getSaveBtn()!.disabled).toBe(false);
  });

  it("aborts in-flight GET on owner switch and unmount", async () => {
    await act(async () => setToken("sharing-abort-a"));
    await act(async () => root.render(<SharingSiteSettings />));
    const getA = calls[0];
    expect(getA.signal?.aborted).toBe(false);

    await act(async () => setPairedToken("sharing-abort-b"));
    expect(getA.signal?.aborted).toBe(true);
    const getB = calls[1];
    expect(getB.signal?.aborted).toBe(false);

    await act(async () => root.unmount());
    expect(getB.signal?.aborted).toBe(true);
  });

  it("bounded seeded interleaving property holds across owner switches, double-submits, errors, and unmount", async () => {
    const seeds = [53, 83, 127, 157, 191];
    const tokens = ["tok-a", "tok-b"] as const;
    const hits = {
      ownerSwitch: 0,
      staleGetAborted: 0,
      stalePutDropped: 0,
      livePutSucceeded: 0,
      livePutFailed: 0,
      doubleSubmitBlocked: 0,
      unmountDrop: 0,
    };

    for (const seed of seeds) {
      const rng = createPrng(seed);
      calls.length = 0;
      toasts.length = 0;
      nextCallId = 1;

      await act(async () => setPairedToken(`ss-init-s${seed}`));
      let curOwner = credentialOwner();
      let mounted = true;
      let ownerEpoch = 1;
      let activeGetId: number | null = null;
      const model: {
        origin: string | null;
        busy: boolean;
        hasError: boolean;
        expectedToasts: number;
      } = { origin: null, busy: false, hasError: false, expectedToasts: 0 };

      interface Tracked {
        call: ApiCall;
        ownerEpoch: number;
      }
      const tracked = new Map<number, Tracked>();
      const syncNewCalls = () => {
        for (const c of calls) {
          if (!tracked.has(c.id)) {
            tracked.set(c.id, { call: c, ownerEpoch });
            if (c.method === "GET") activeGetId = c.id;
          }
        }
      };
      const startNewOwner = () => {
        ownerEpoch++;
        activeGetId = null;
        model.origin = null;
        model.busy = false;
        model.hasError = false;
      };

      await act(async () => root.render(<SharingSiteSettings />));
      syncNewCalls();

      const assertInvariants = () => {
        for (const req of tracked.values()) {
          if (req.call.method === "GET" && (!mounted || req.ownerEpoch !== ownerEpoch || req.call.id !== activeGetId)) {
            expect(req.call.signal?.aborted).toBe(true);
          }
        }
        const livePuts = [...tracked.values()].filter(
          (r) => !r.call.settled && r.call.method === "PUT" && mounted && r.ownerEpoch === ownerEpoch,
        );
        expect(livePuts.length).toBeLessThanOrEqual(1);
        expect(toasts.length).toBe(model.expectedToasts);

        if (!mounted) return;
        const text = host.textContent ?? "";
        for (const req of tracked.values()) {
          if (req.call.owner !== curOwner) {
            expect(text).not.toContain(`https://o-${req.call.owner}-${req.call.id}.example.com`);
          }
        }
        if (model.origin === null) {
          expect(getCurrentOrigin()).toBeNull();
        } else {
          expect(getCurrentOrigin()).toBe(model.origin);
          expect(Boolean(host.querySelector('[role="alert"]'))).toBe(model.hasError);
          if (model.busy) {
            expect(getSaveBtn()?.disabled).toBe(true);
          }
        }
      };

      for (let step = 0; step < 38; step++) {
        assertInvariants();
        const pending = [...tracked.values()].filter((r) => !r.call.settled);
        const liveGet = pending.find((r) => r.call.method === "GET" && mounted && r.ownerEpoch === ownerEpoch);
        const livePut = pending.find((r) => r.call.method === "PUT" && mounted && r.ownerEpoch === ownerEpoch);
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
              if (rng.bool(0.5)) req.call.resolve(mkSite(`https://o-${req.call.owner}-${req.call.id}.example.com`, "settings"));
              else req.call.reject(new ApiError(400, "bad", { code: "site_invalid" }));
            });
          } else {
            mounted = true;
            startNewOwner();
            root = createRoot(host);
            await act(async () => root.render(<SharingSiteSettings />));
            syncNewCalls();
          }
          continue;
        }

        if (action < 24 && liveGet) {
          if (rng.bool(0.8)) {
            const origin = `https://o-${liveGet.call.owner}-${liveGet.call.id}.example.com`;
            model.origin = origin;
            await act(async () => liveGet.call.resolve(mkSite(origin, "default")));
          } else {
            model.origin = null;
            await act(async () => liveGet.call.reject(new ApiError(404, "not found", {})));
          }
        } else if (action < 52 && livePut) {
          if (rng.bool(0.55)) {
            const nextOrigin = livePut.call.json?.origin || "https://default.example.com";
            model.origin = nextOrigin;
            model.busy = false;
            model.hasError = false;
            model.expectedToasts++;
            hits.livePutSucceeded++;
            await act(async () => livePut.call.resolve(mkSite(nextOrigin, "settings")));
          } else {
            model.busy = false;
            model.hasError = true;
            hits.livePutFailed++;
            await act(async () => livePut.call.reject(new ApiError(400, "private", { code: "site_private_address" })));
          }
        } else if (action < 62 && staleReqs.length > 0) {
          const req = rng.pick(staleReqs);
          if (req.call.method === "GET") {
            expect(req.call.signal?.aborted).toBe(true);
            hits.staleGetAborted++;
          } else {
            hits.stalePutDropped++;
          }
          await act(async () => {
            if (rng.bool(0.5)) req.call.resolve(mkSite(`https://o-${req.call.owner}-${req.call.id}.example.com`, "settings"));
            else req.call.reject(new ApiError(400, "bad", { code: "site_invalid" }));
          });
        } else if (action < 78 && model.origin !== null && !model.busy) {
          const input = getInput();
          const btn = getSaveBtn();
          if (input && btn) {
            const draft = `https://next-${seed}-${step}.example.com`;
            await act(async () => typeUrl(input, draft));
            const before = calls.length;
            const doDouble = rng.bool(0.45);
            model.busy = true;
            model.hasError = false;
            await act(async () => {
              btn.click();
              if (doDouble) btn.click();
            });
            expect(calls.length - before).toBe(1);
            if (doDouble) hits.doubleSubmitBlocked++;
            syncNewCalls();
          }
        } else if (action >= 78 && action < 90) {
          const tok = rng.pick(tokens);
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
          curOwner = credentialOwner();
          hits.ownerSwitch++;
          startNewOwner();
          syncNewCalls();
        } else if (action >= 90) {
          mounted = false;
          startNewOwner();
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
    expect(hits.livePutFailed).toBeGreaterThan(0);
    expect(hits.doubleSubmitBlocked).toBeGreaterThan(0);
    expect(hits.unmountDrop).toBeGreaterThan(0);
  });
});
