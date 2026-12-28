// @vitest-environment jsdom
// Shared machine extension control hook: per-machine request ordering, stale write/error suppression,
// visibility-aware polling, merge reconciliation, toggle/action/recheck flows.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  const kept = new Map<string, string>();
  const g = globalThis as unknown as { localStorage: Pick<Storage, "getItem" | "setItem" | "removeItem"> };
  g.localStorage = { getItem: (k: string) => kept.get(k) ?? null, setItem: (k: string, v: string) => void kept.set(k, v), removeItem: (k: string) => void kept.delete(k) };
});

const toasts = vi.hoisted(() => [] as { text: string; tone?: string }[]);
vi.mock("../../ui/atoms", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ui/atoms")>()),
  toast: (text: string, tone?: string) => void toasts.push({ text, tone }),
}));

import { createPrng } from "../../test/mbt-engine";
import { useMachineExtensionControl, type MachineExtensionControlOptions } from "./useMachineExtensionControl";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface SampleState {
  enabled: boolean;
  step?: string;
  version?: number;
}

type Pending = {
  method: string;
  path: string;
  body?: unknown;
  answer: (v: unknown, status?: number) => void;
};

let pending: Pending[] = [];
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
function hub(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  return new Promise((resolve) => {
    pending.push({
      method: init?.method ?? "GET",
      path: String(input).split("?")[0]!,
      body: init?.body ? JSON.parse(String(init.body)) : undefined,
      answer: (v, status = 200) => resolve(json(v, status)),
    });
  });
}

let host: HTMLDivElement;
let root: Root;
let latest: ReturnType<typeof useMachineExtensionControl<SampleState>> | null = null;

function Harness(props: MachineExtensionControlOptions<SampleState>) {
  latest = useMachineExtensionControl(props);
  return <div data-step={latest.shown.step ?? ""} data-enabled={String(latest.enabled)} data-checking={String(latest.checking)} data-acting={String(latest.acting)} />;
}

const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await Promise.resolve(); await Promise.resolve(); });
};

const render = (props: Partial<MachineExtensionControlOptions<SampleState>> & { mid: string; initial: SampleState }) =>
  act(() => {
    root.render(
      <Harness
        resource="sample"
        online
        pollEvery={() => 0}
        toggleError={(on, error) => `${on ? "on" : "off"}:${error}`}
        {...props}
      />,
    );
  });

beforeEach(() => {
  pending = [];
  toasts.length = 0;
  latest = null;
  vi.stubGlobal("fetch", vi.fn(hub));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("useMachineExtensionControl", () => {
  it("drops stale write responses and stale write errors after switching machines", async () => {
    render({ mid: "m1", initial: { enabled: false, step: "idle" } });
    await flush();

    let togglePromise!: Promise<void>;
    act(() => {
      togglePromise = latest!.toggle(true);
    });
    const put = pending.find((p) => p.method === "PUT" && p.path === "/api/v1/machines/m1/sample")!;
    expect(put).toBeDefined();

    // Switch to another machine before the PUT fails: neither state nor error toast leaks onto m2.
    render({ mid: "m2", initial: { enabled: true, step: "ready" } });
    await flush();
    put.answer({ error: "boom" }, 500);
    await act(async () => { await togglePromise; });
    await flush();

    expect(toasts).toEqual([]);
    expect(latest!.shown).toEqual({ enabled: true, step: "ready" });
  });

  it("applies custom merge reconciliation, formats toggle errors, and tracks recheck and action states", async () => {
    const merge = (fresh: SampleState | null, initial: SampleState) =>
      fresh && (fresh.version ?? 0) >= (initial.version ?? 0) ? fresh : initial;

    render({ mid: "m1", initial: { enabled: true, step: "list-v2", version: 2 }, merge });
    await flush();
    pending[0]!.answer({ enabled: true, step: "stale-v1", version: 1 });
    await flush();
    expect(latest!.shown.step).toBe("list-v2");

    // Recheck toggles checking while GET is in flight and adopts newer data.
    let recheckPromise!: Promise<void>;
    act(() => {
      recheckPromise = latest!.recheck();
    });
    expect(latest!.checking).toBe(true);
    pending.at(-1)!.answer({ enabled: true, step: "fresh-v3", version: 3 });
    await act(async () => { await recheckPromise; });
    expect(latest!.checking).toBe(false);
    expect(latest!.shown.step).toBe("fresh-v3");

    // postAction forwards JSON payload when provided and reports errors via toast.
    let actionPromise!: Promise<void>;
    act(() => {
      actionPromise = latest!.postAction("pair", { device: "d1" });
    });
    expect(latest!.acting).toBe(true);
    const post = pending.at(-1)!;
    expect(post.method).toBe("POST");
    expect(post.path).toBe("/api/v1/machines/m1/sample/pair");
    expect(post.body).toEqual({ device: "d1" });
    post.answer({ error: "pair failed" }, 500);
    await act(async () => { await actionPromise; });
    expect(latest!.acting).toBe(false);
    expect(toasts).toHaveLength(1);
    expect(toasts[0]!.tone).toBe("error");
    expect(toasts[0]!.text).toContain("pair failed");

    // Toggle formats error via toggleError callback.
    let togglePromise!: Promise<void>;
    act(() => {
      togglePromise = latest!.toggle(false);
    });
    pending.at(-1)!.answer({ error: "denied" }, 500);
    await act(async () => { await togglePromise; });
    expect(toasts).toHaveLength(2);
    expect(toasts[1]!.tone).toBe("error");
    expect(toasts[1]!.text).toContain("off:");
    expect(toasts[1]!.text).toContain("denied");
  });

  it("does not leak previous machine's fresh enabled state or fire a spurious GET when switching to a disabled machine", async () => {
    render({ mid: "m1", initial: { enabled: true, step: "m1-init" } });
    await flush();
    expect(pending).toHaveLength(1);
    pending[0]!.answer({ enabled: true, step: "m1-fresh" });
    await flush();
    expect(latest!.shown).toEqual({ enabled: true, step: "m1-fresh" });

    // Switch to disabled m2: m1's fresh enabled=true must not trigger a GET for m2.
    render({ mid: "m2", initial: { enabled: false, step: "m2-off" } });
    await flush();

    expect(latest!.enabled).toBe(false);
    expect(latest!.shown).toEqual({ enabled: false, step: "m2-off" });
    expect(pending.filter((p) => p.path === "/api/v1/machines/m2/sample")).toHaveLength(0);
  });

  it("isolates saving and acting flags across machine switches so stale completions do not clear the active machine's busy state", async () => {
    render({ mid: "m1", initial: { enabled: true, step: "m1-ready" } });
    await flush();
    pending[0]!.answer({ enabled: true, step: "m1-ready" });
    await flush();

    let m1Toggle!: Promise<void>;
    let m1Action!: Promise<void>;
    act(() => {
      m1Toggle = latest!.toggle(false);
      m1Action = latest!.postAction("pair");
    });
    expect(latest!.saving).toBe(true);
    expect(latest!.acting).toBe(true);
    const m1Put = pending.find((p) => p.method === "PUT" && p.path === "/api/v1/machines/m1/sample")!;
    const m1Post = pending.find((p) => p.method === "POST" && p.path === "/api/v1/machines/m1/sample/pair")!;

    // Switch to m2 while m1's toggle and action are still in flight: m2 must not inherit m1's busy state.
    render({ mid: "m2", initial: { enabled: true, step: "m2-ready" } });
    await flush();
    expect(latest!.saving).toBe(false);
    expect(latest!.acting).toBe(false);

    // Start an action on m2, then settle m1's stale requests: m2's acting flag must stay true.
    let m2Action!: Promise<void>;
    act(() => {
      m2Action = latest!.postAction("connect");
    });
    expect(latest!.acting).toBe(true);
    const m2Post = pending.find((p) => p.method === "POST" && p.path === "/api/v1/machines/m2/sample/connect")!;

    m1Put.answer({ enabled: false, step: "m1-off" });
    m1Post.answer({ enabled: false, step: "m1-paired" });
    await act(async () => { await Promise.all([m1Toggle, m1Action]); });
    await flush();

    expect(latest!.acting).toBe(true);

    m2Post.answer({ enabled: true, step: "m2-connected" });
    await act(async () => { await m2Action; });
    await flush();

    expect(latest!.acting).toBe(false);
    expect(latest!.shown).toEqual({ enabled: true, step: "m2-connected" });
  });

  it("blocks duplicate synchronous toggle/postAction/recheck calls and prevents older writes from clobbering newer writes", async () => {
    render({ mid: "m1", initial: { enabled: true, step: "init" } });
    await flush();
    pending[0]!.answer({ enabled: true, step: "ready" });
    await flush();

    // 1. Synchronous duplicate calls to toggle, postAction, and recheck must each issue only ONE request.
    let t1!: Promise<void>, t2!: Promise<void>;
    let a1!: Promise<void>, a2!: Promise<void>;
    let r1!: Promise<void>, r2!: Promise<void>;
    act(() => {
      t1 = latest!.toggle(false);
      t2 = latest!.toggle(false);
      a1 = latest!.postAction("connect");
      a2 = latest!.postAction("connect");
      r1 = latest!.recheck();
      r2 = latest!.recheck();
    });

    const puts = pending.filter((p) => p.method === "PUT");
    const posts = pending.filter((p) => p.method === "POST");
    const rechecks = pending.filter((p) => p.method === "GET").slice(1);
    expect(puts).toHaveLength(1);
    expect(posts).toHaveLength(1);
    expect(rechecks).toHaveLength(1);

    // 2. Out-of-order write completion: postAction (started AFTER toggle) resolves first with newer state,
    //    then older toggle resolves second with stale state. The older write must NOT overwrite the newer state!
    rechecks[0]!.answer({ enabled: true, step: "recheck-mid" });
    await act(async () => { await Promise.all([r1, r2]); });
    posts[0]!.answer({ enabled: true, step: "newer-post-action" });
    await act(async () => { await Promise.all([a1, a2]); });
    await flush();
    expect(latest!.shown).toEqual({ enabled: true, step: "newer-post-action" });

    puts[0]!.answer({ enabled: false, step: "stale-older-toggle" });
    await act(async () => { await Promise.all([t1, t2]); });
    await flush();
    expect(latest!.shown).toEqual({ enabled: true, step: "newer-post-action" });
  });

  it("enforces single-flight lanes, write ordering, and machine/unmount isolation across seeded interleavings", async () => {
    const machines = ["m1", "m2", "m3"] as const;

    const hits = {
      duplicateToggleBlocked: 0,
      duplicateActionBlocked: 0,
      duplicateRecheckBlocked: 0,
      outOfOrderWriteBlocked: 0,
      abaSwitch: 0,
      staleErrorDropped: 0,
      unmountSettledSafely: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 7027);
      pending = [];
      toasts.length = 0;

      interface TrackedReq {
        kind: "init" | "toggle" | "action" | "recheck";
        mid: string;
        epoch: number;
        writeOrder: number;
        stepLabel: string;
        pendingItem: Pending;
        promise?: Promise<void>;
      }

      const tracked: TrackedReq[] = [];
      let mounted = true;
      let activeMid: string = "m1";
      let prevMid = "";
      let epoch = 0;
      let writeSeqInEpoch = 0;
      let latestAppliedWriteOrder = 0;
      let opCounter = 0;

      render({ mid: activeMid, initial: { enabled: true, step: `${activeMid}-init` } });
      await flush();
      if (pending.length > 0) {
        tracked.push({
          kind: "init",
          mid: activeMid,
          epoch,
          writeOrder: 0,
          stepLabel: `${activeMid}-init-get`,
          pendingItem: pending.shift()!,
        });
      }

      const settleReq = async (idx: number) => {
        const [item] = tracked.splice(idx, 1);
        if (!item) return;
        const staleScope = !mounted || item.epoch !== epoch || item.mid !== activeMid;
        const fail = rng.bool(0.3);
        const toastsBefore = toasts.length;
        const stepBefore = mounted ? latest!.shown.step : "";

        if (fail) {
          item.pendingItem.answer({ error: `err-${item.stepLabel}` }, 500);
        } else {
          item.pendingItem.answer({ enabled: true, step: item.stepLabel });
        }
        if (item.promise) await act(async () => { await item.promise; });
        await flush();

        if (!mounted) {
          expect(toasts.length, `seed=${seed}: unmounted ${item.kind} emitted toast`).toBe(toastsBefore);
          hits.unmountSettledSafely++;
        } else if (staleScope) {
          expect(toasts.length, `seed=${seed}: stale ${item.kind} from ${item.mid} emitted toast`).toBe(toastsBefore);
          expect(latest!.shown.step, `seed=${seed}: stale ${item.kind} leaked into ${activeMid}`).not.toBe(item.stepLabel);
          if (fail && (item.kind === "toggle" || item.kind === "action")) hits.staleErrorDropped++;
        } else if (!fail && (item.kind === "toggle" || item.kind === "action")) {
          if (item.writeOrder < latestAppliedWriteOrder) {
            expect(latest!.shown.step, `seed=${seed}: older write ${item.stepLabel} clobbered newer write`).toBe(stepBefore);
            hits.outOfOrderWriteBlocked++;
          } else {
            latestAppliedWriteOrder = item.writeOrder;
            expect(latest!.shown.step).toBe(item.stepLabel);
          }
        }
      };

      for (let step = 0; step < 16; step++) {
        if (seed % 2 === 0 && step >= 8 && tracked.length > 0) break;
        const roll = rng.next();
        const hasToggle = tracked.some((r) => r.kind === "toggle" && r.epoch === epoch);
        const hasAction = tracked.some((r) => r.kind === "action" && r.epoch === epoch);
        const hasRecheck = tracked.some((r) => r.kind === "recheck" && r.epoch === epoch);

        const currentWrites = tracked
          .map((r, i) => ({ r, i }))
          .filter(({ r }) => r.epoch === epoch && (r.kind === "toggle" || r.kind === "action"));

        if (currentWrites.length >= 2 && rng.bool(0.75)) {
          const newest = currentWrites.reduce((a, b) => (b.r.writeOrder > a.r.writeOrder ? b : a));
          await settleReq(newest.i);
        } else if (currentWrites.length === 1 && currentWrites[0]!.r.writeOrder < latestAppliedWriteOrder && rng.bool(0.75)) {
          await settleReq(currentWrites[0]!.i);
        } else if (roll < 0.28 && !hasToggle) {
          const beforeLen = pending.length;
          let p1!: Promise<void>, p2!: Promise<void>;
          act(() => {
            p1 = latest!.toggle(rng.bool(0.5));
            p2 = latest!.toggle(rng.bool(0.5));
          });
          expect(pending.length).toBe(beforeLen + 1);
          writeSeqInEpoch++;
          tracked.push({
            kind: "toggle",
            mid: activeMid,
            epoch,
            writeOrder: writeSeqInEpoch,
            stepLabel: `${activeMid}-toggle-${++opCounter}`,
            pendingItem: pending.pop()!,
            promise: Promise.all([p1, p2]).then(() => {}),
          });
          hits.duplicateToggleBlocked++;
        } else if (roll < 0.56 && !hasAction) {
          const beforeLen = pending.length;
          let p1!: Promise<void>, p2!: Promise<void>;
          act(() => {
            p1 = latest!.postAction("pair");
            p2 = latest!.postAction("pair");
          });
          expect(pending.length).toBe(beforeLen + 1);
          writeSeqInEpoch++;
          tracked.push({
            kind: "action",
            mid: activeMid,
            epoch,
            writeOrder: writeSeqInEpoch,
            stepLabel: `${activeMid}-action-${++opCounter}`,
            pendingItem: pending.pop()!,
            promise: Promise.all([p1, p2]).then(() => {}),
          });
          hits.duplicateActionBlocked++;
        } else if (roll < 0.7 && !hasRecheck) {
          const beforeLen = pending.length;
          let p1!: Promise<void>, p2!: Promise<void>;
          act(() => {
            p1 = latest!.recheck();
            p2 = latest!.recheck();
          });
          expect(pending.length).toBe(beforeLen + 1);
          tracked.push({
            kind: "recheck",
            mid: activeMid,
            epoch,
            writeOrder: 0,
            stepLabel: `${activeMid}-recheck-${++opCounter}`,
            pendingItem: pending.pop()!,
            promise: Promise.all([p1, p2]).then(() => {}),
          });
          hits.duplicateRecheckBlocked++;
        } else if (roll < 0.82) {
          const others = machines.filter((m) => m !== activeMid);
          const next = prevMid && prevMid !== activeMid && rng.bool(0.5) ? prevMid : rng.pick(others);
          if (next === prevMid) hits.abaSwitch++;
          prevMid = activeMid;
          activeMid = next;
          epoch++;
          writeSeqInEpoch = 0;
          latestAppliedWriteOrder = 0;
          render({ mid: activeMid, initial: { enabled: true, step: `${activeMid}-init` } });
          await flush();
          while (pending.length > 0) {
            tracked.push({
              kind: "init",
              mid: activeMid,
              epoch,
              writeOrder: 0,
              stepLabel: `${activeMid}-init-get-${++opCounter}`,
              pendingItem: pending.shift()!,
            });
          }
        } else if (tracked.length > 0) {
          // Prefer settling a newer in-epoch write before an older in-epoch write to exercise out-of-order writes.
          const currentWrites = tracked
            .map((r, i) => ({ r, i }))
            .filter(({ r }) => r.epoch === epoch && (r.kind === "toggle" || r.kind === "action"));
          if (currentWrites.length >= 2) {
            const newest = currentWrites.reduce((a, b) => (b.r.writeOrder > a.r.writeOrder ? b : a));
            await settleReq(newest.i);
          } else {
            const staleIdx = tracked.findIndex((r) => r.epoch !== epoch);
            await settleReq(staleIdx >= 0 && rng.bool(0.6) ? staleIdx : rng.int(tracked.length));
          }
        }
      }

      if (tracked.length > 0) {
        mounted = false;
        act(() => root.unmount());
        while (tracked.length > 0) await settleReq(0);
      } else {
        mounted = false;
        act(() => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.duplicateToggleBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.duplicateActionBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.duplicateRecheckBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.outOfOrderWriteBlocked).toBeGreaterThanOrEqual(2);
    expect(hits.abaSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
  });
});
