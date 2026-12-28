// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";
import type { ScreenTarget } from "./screen";

interface MockRFB extends EventTarget {
  id: number;
  url: string;
  viewOnly: boolean;
  disconnected: boolean;
  keys: Array<[number, string | null, boolean | undefined]>;
  sentCredentials: unknown[];
  canvas: HTMLCanvasElement;
  disconnect(): void;
}

const mocks = vi.hoisted(() => ({
  rfbs: [] as MockRFB[],
  nextRfbId: 0,
  throwOnRfbConstruct: null as Error | null,
  emitDisconnectOnTeardown: false,
  apiImpl: null as ((path: string, init?: { token?: string; signal?: AbortSignal; json?: unknown }) => Promise<unknown>) | null,
}));

vi.mock("@novnc/novnc", () => ({
  default: class extends EventTarget {
    id = ++mocks.nextRfbId;
    url: string;
    viewOnly = true;
    disconnected = false;
    keys: Array<[number, string | null, boolean | undefined]> = [];
    sentCredentials: unknown[] = [];
    canvas = document.createElement("canvas");
    constructor(target: HTMLElement, channel: { url?: string }) {
      super();
      if (mocks.throwOnRfbConstruct) {
        const err = mocks.throwOnRfbConstruct;
        mocks.throwOnRfbConstruct = null;
        throw err;
      }
      this.url = channel?.url ?? "";
      target.append(this.canvas);
      mocks.rfbs.push(this as unknown as MockRFB);
    }
    sendKey(keysym: number, code: string | null, down?: boolean) {
      this.keys.push([keysym, code, down]);
    }
    sendCredentials(c: unknown) {
      this.sentCredentials.push(c);
    }
    clipboardPasteFrom() {}
    focus() {}
    disconnect() {
      this.disconnected = true;
      this.canvas.remove();
      if (mocks.emitDisconnectOnTeardown) {
        this.dispatchEvent(new CustomEvent("disconnect", { detail: { clean: true } }));
      }
    }
  },
}));

vi.mock("../../views/theme", () => ({}));
vi.mock("./aes", () => ({ ensureSubtleAES: () => {} }));
vi.mock("../../lib/api", async (actual) => {
  const real = await actual<typeof import("../../lib/api")>();
  const { mockUrlSignResponse } = await import("../../test/url-sign-fixture");
  return {
    ...real,
    api: (path: string, init?: { token?: string; signal?: AbortSignal; json?: unknown }) => {
      if (path === "/auth/url-sign") return Promise.resolve(mockUrlSignResponse(init));
      if (mocks.apiImpl) return mocks.apiImpl(path, init);
      return Promise.resolve({ enabled: true, screen_sharing: true });
    },
  };
});

import { ScreenView } from "./ScreenView";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

class FakeSocket {
  url: string;
  closed = false;
  constructor(url: string) {
    this.url = url;
  }
  close() {
    this.closed = true;
  }
}

let host: HTMLDivElement;
let root: Root;

const microFlush = async () => {
  for (let i = 0; i < 10; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function makeTarget(mid: string, over: Partial<ScreenTarget> = {}): ScreenTarget {
  return {
    mid,
    token: `tok-${mid}`,
    embedded: false,
    name: `Init-${mid}`,
    keep: "",
    unlock: false,
    ...over,
  };
}

function currentPhase(): string | null {
  return host.querySelector("[data-screen-phase]")?.getAttribute("data-screen-phase") ?? null;
}

beforeEach(() => {
  mocks.rfbs.length = 0;
  mocks.nextRfbId = 0;
  mocks.throwOnRfbConstruct = null;
  mocks.emitDisconnectOnTeardown = false;
  mocks.apiImpl = null;
  vi.stubGlobal("WebSocket", FakeSocket);
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({
    left: 0,
    top: 0,
    right: 480,
    bottom: 400,
    width: 480,
    height: 400,
    x: 0,
    y: 0,
    toJSON() {},
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
  }
};

afterEach(async () => {
  vi.useRealTimers();
  await act(async () => root.unmount());
  host.remove();
  delete (window as unknown as { personaScreen?: unknown }).personaScreen;
  localStorage.clear();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("ScreenView target-switch and RFB lifecycle fencing", () => {
  it("resets phase and account on target switch, aborts stale discovery, and ignores late previous-target responses", async () => {
    const signals: AbortSignal[] = [];
    const pendingMachines: Array<{ mid: string; resolve: (v: unknown) => void }> = [];

    mocks.apiImpl = (path, init) => {
      if (init?.signal) signals.push(init.signal);
      if (path === "/machines") {
        const mid = init?.token === "tok-mac-a" ? "mac-a" : "mac-b";
        return new Promise((resolve) => {
          pendingMachines.push({ mid, resolve });
        });
      }
      return Promise.resolve({ enabled: true, screen_sharing: true, displays: [] });
    };

    // Open Machine A and bring it to live with account "alice"
    await act(async () => root.render(<ScreenView target={makeTarget("mac-a")} />));
    await flush();
    expect(pendingMachines).toHaveLength(1);
    await act(async () => {
      pendingMachines[0]!.resolve({
        machines: [{ id: "mac-a", name: "Alice Mac", home: "/Users/alice", online: true }],
      });
    });
    await flush();
    const rfbA = mocks.rfbs[0]!;
    await act(async () => void rfbA.dispatchEvent(new CustomEvent("connect", { detail: {} })));
    await flush();
    expect(currentPhase()).toBe("live");

    // Start switching to Machine B while triggering a second in-flight discovery on A -> B
    await act(async () => root.render(<ScreenView target={makeTarget("mac-b")} />));
    await flush();
    // Phase must reset immediately to checking (not stay "live" from mac-a)
    expect(currentPhase()).toBe("checking");
    expect(host.textContent).toContain("Init-mac-b");
    expect(signals.length).toBeGreaterThan(0);

    // Switch quickly to Machine C before Machine B's /machines resolves
    await act(async () => root.render(<ScreenView target={makeTarget("mac-c")} />));
    await flush();
    // Machine B's discovery signal must have been aborted
    const macBReq = pendingMachines[1]!;
    expect(signals.some((s) => s.aborted)).toBe(true);

    // Resolve Machine C first
    const macCReq = pendingMachines[2]!;
    await act(async () => {
      macCReq.resolve({
        machines: [{ id: "mac-c", name: "Charlie Mac", home: "/Users/charlie", online: true }],
      });
    });
    await flush();

    // Now Machine B's stale /machines resolves late with "Bob Mac" / "/Users/bob"
    await act(async () => {
      macBReq.resolve({
        machines: [{ id: "mac-b", name: "Bob Mac", home: "/Users/bob", online: true }],
      });
    });
    await flush();

    // Trigger credentialsrequired on Machine C's RFB: account must be "charlie" (never "alice" or "bob")
    const rfbC = mocks.rfbs.at(-1)!;
    await act(async () => void rfbC.dispatchEvent(new CustomEvent("credentialsrequired", { detail: { types: ["username", "password"] } })));
    await flush();

    expect(host.textContent).toContain("Charlie Mac");
    expect(host.textContent).not.toContain("Bob Mac");
    const accountInput = host.querySelector<HTMLInputElement>('input[autocomplete="username"]')!;
    expect(accountInput.value).toBe("charlie");
  });

  it("ignores synchronous disconnect from torn-down RFB during reconnect and stale RFB events", async () => {
    mocks.emitDisconnectOnTeardown = true;
    mocks.apiImpl = async (path) => {
      if (path === "/machines") return { machines: [{ id: "mac-a", name: "Mac A", online: true }] };
      return { enabled: true, screen_sharing: true, displays: [] };
    };

    await act(async () => root.render(<ScreenView target={makeTarget("mac-a")} />));
    await flush();
    const rfb1 = mocks.rfbs[0]!;
    await act(async () => void rfb1.dispatchEvent(new CustomEvent("disconnect", { detail: { clean: false } })));
    await flush();
    expect(currentPhase()).toBe("closed");

    // Click Reconnect: teardown calls rfb1.disconnect(), which synchronously fires "disconnect".
    // That stale teardown event must NOT clobber the new attempt back to "closed".
    const reconnectBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.length)!;
    await act(async () => reconnectBtn.click());
    await flush();
    expect(mocks.rfbs).toHaveLength(2);
    expect(currentPhase()).toBe("connecting");

    const rfb2 = mocks.rfbs[1]!;
    await act(async () => void rfb2.dispatchEvent(new CustomEvent("connect", { detail: {} })));
    await flush();
    expect(currentPhase()).toBe("live");

    // Late events on stale rfb1 must be ignored while rfb2 is live
    await act(async () => {
      rfb1.dispatchEvent(new CustomEvent("disconnect", { detail: { clean: false } }));
      rfb1.dispatchEvent(new CustomEvent("securityfailure", { detail: { reason: "stale" } }));
    });
    await flush();
    expect(currentPhase()).toBe("live");
  });

  it("transitions to closed cleanly when new RFB constructor throws instead of hanging in connecting", async () => {
    const unhandled: unknown[] = [];
    const onRejection = (e: PromiseRejectionEvent) => {
      e.preventDefault();
      unhandled.push(e.reason);
    };
    window.addEventListener("unhandledrejection", onRejection);
    try {
      mocks.throwOnRfbConstruct = new Error("canvas init failed");
      mocks.apiImpl = async (path) => {
        if (path === "/machines") return { machines: [{ id: "mac-a", name: "Mac A", online: true }] };
        return { enabled: true, screen_sharing: true, displays: [] };
      };

      await act(async () => root.render(<ScreenView target={makeTarget("mac-a")} />));
      await flush();

      expect(currentPhase()).toBe("closed");
      expect(host.textContent).toContain("canvas init failed");
      expect(unhandled).toEqual([]);
    } finally {
      window.removeEventListener("unhandledrejection", onRejection);
    }
  });

  it("cancels personaScreen.unlock password timer on disconnect and unmount", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    try {
      mocks.apiImpl = async (path) => {
        if (path === "/machines") return { machines: [{ id: "mac-a", name: "Mac A", online: true }] };
        return { enabled: true, screen_sharing: true, displays: [] };
      };

      await act(async () => root.render(<ScreenView target={makeTarget("mac-a", { embedded: true, unlock: true })} />));
      await microFlush();
      const rfb1 = mocks.rfbs[0]!;
      await act(async () => void rfb1.dispatchEvent(new CustomEvent("connect", { detail: {} })));
      await microFlush();

      const ps = (window as unknown as { personaScreen?: { unlock: (k: { password?: string } | null) => void } }).personaScreen!;
      act(() => ps.unlock({ password: "secret" }));
      // ShiftLeft was sent immediately to wake lock screen
      expect(rfb1.keys).toHaveLength(1);

      // Disconnect before the 800ms password timer fires
      await act(async () => void rfb1.dispatchEvent(new CustomEvent("disconnect", { detail: { clean: false } })));
      await microFlush();

      act(() => vi.advanceTimersByTime(1000));
      // Password keysyms must NOT be sent to the disconnected RFB
      expect(rfb1.keys).toHaveLength(1);
    } finally {
      vi.useRealTimers();
    }
  });

  it("maintains target isolation and RFB generation fencing across bounded seeded interleavings", async () => {
    mocks.emitDisconnectOnTeardown = true;

    type Mid = "mac-a" | "mac-b";
    interface PendingDiscovery {
      id: number;
      mid: Mid;
      epoch: number;
      resolve: (v: unknown) => void;
    }

    type Action =
      | { kind: "switch_target"; mid: Mid }
      | { kind: "resolve_discovery"; reqId: number }
      | { kind: "rfb_connect"; rfbId: number }
      | { kind: "rfb_disconnect"; rfbId: number; clean: boolean }
      | { kind: "rfb_creds"; rfbId: number }
      | { kind: "reconnect" };

    interface ModelState {
      mid: Mid;
      targetEpoch: number;
      phase: "checking" | "connecting" | "signin" | "live" | "closed";
      activeRfbId: number | null;
      knownRfbIds: number[];
      pendingDiscoveries: PendingDiscovery[];
      expectedAccount: string;
    }

    const cov = {
      staleDiscoveryIgnored: 0,
      staleRfbEventIgnored: 0,
      reconnectRecoveredFromClosed: 0,
      targetSwitchedMidDiscovery: 0,
      targetSwitchedWhileLive: 0,
      credsAccountVerified: 0,
    };

    const HOMES: Record<Mid, { name: string; home: string; account: string }> = {
      "mac-a": { name: "Alpha Mac", home: "/Users/alice", account: "alice" },
      "mac-b": { name: "Beta Mac", home: "/Users/bob", account: "bob" },
    };

    const mbtFlush = async () => {
      for (let i = 0; i < 4; i++) {
        await act(async () => {
          await Promise.resolve();
        });
      }
    };

    for (let seed = 1; seed <= 25; seed++) {
      let nextReqId = 1;
      let activeEpoch = 1;
      let pendingQueue: PendingDiscovery[] = [];

      mocks.apiImpl = (path, init) => {
        if (path === "/machines") {
          const mid: Mid = init?.token === "tok-mac-a" ? "mac-a" : "mac-b";
          return new Promise((resolve) => {
            pendingQueue.push({ id: nextReqId++, mid, epoch: activeEpoch, resolve });
          });
        }
        return Promise.resolve({ enabled: true, screen_sharing: true, displays: [] });
      };

      const model: AsyncMbtModel<
        ModelState,
        Action,
        { phase: string | null; accountVal: string | null }
      > = {
        name: "screen-view-target-and-rfb-fencing",
        async initial() {
          mocks.rfbs.length = 0;
          mocks.nextRfbId = 0;
          nextReqId = 1;
          activeEpoch = 1;
          pendingQueue = [];
          await act(async () => root.unmount());
          root = createRoot(host);
          await act(async () => root.render(<ScreenView target={makeTarget("mac-a")} />));
          await mbtFlush();
          const first = pendingQueue.shift()!;
          return {
            mid: "mac-a",
            targetEpoch: 1,
            phase: "checking",
            activeRfbId: null,
            knownRfbIds: [],
            pendingDiscoveries: [first],
            expectedAccount: "",
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          list.push({ kind: "switch_target", mid: s.mid === "mac-a" ? "mac-b" : "mac-a" });
          if (s.pendingDiscoveries.length > 0) {
            const req = rng.pick(s.pendingDiscoveries);
            list.push({ kind: "resolve_discovery", reqId: req.id });
            // Boost current discovery resolution so live/reconnect paths are deeply exercised
            const curr = s.pendingDiscoveries.find((d) => d.epoch === s.targetEpoch);
            if (curr) list.push({ kind: "resolve_discovery", reqId: curr.id });
          }
          if (s.knownRfbIds.length > 0) {
            const rid = rng.pick(s.knownRfbIds);
            list.push({ kind: "rfb_connect", rfbId: rid });
            list.push({ kind: "rfb_disconnect", rfbId: rid, clean: rng.bool(0.5) });
            list.push({ kind: "rfb_creds", rfbId: rid });
          }
          if (s.phase === "closed") {
            list.push({ kind: "reconnect" });
            list.push({ kind: "reconnect" });
          }
          return list;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = {
            ...s,
            knownRfbIds: [...s.knownRfbIds],
            pendingDiscoveries: [...s.pendingDiscoveries],
          };

          switch (action.kind) {
            case "switch_target": {
              if (s.phase === "checking") cov.targetSwitchedMidDiscovery += 1;
              if (s.phase === "live") cov.targetSwitchedWhileLive += 1;
              activeEpoch += 1;
              await act(async () => root.render(<ScreenView target={makeTarget(action.mid)} />));
              await mbtFlush();
              const spawned = pendingQueue.shift()!;
              next.mid = action.mid;
              next.targetEpoch = activeEpoch;
              next.phase = "checking";
              next.activeRfbId = null;
              next.expectedAccount = "";
              next.pendingDiscoveries.push(spawned);
              break;
            }
            case "resolve_discovery": {
              const req = next.pendingDiscoveries.find((d) => d.id === action.reqId)!;
              next.pendingDiscoveries = next.pendingDiscoveries.filter((d) => d.id !== action.reqId);
              const rfbsBefore = mocks.rfbs.length;
              const info = HOMES[req.mid];
              await act(async () => {
                req.resolve({ machines: [{ id: req.mid, name: info.name, home: info.home, online: true }] });
              });
              await mbtFlush();
              if (req.epoch === s.targetEpoch) {
                next.phase = "connecting";
                next.expectedAccount = info.account;
                if (mocks.rfbs.length > rfbsBefore) {
                  const created = mocks.rfbs[mocks.rfbs.length - 1]!;
                  next.activeRfbId = created.id;
                  next.knownRfbIds.push(created.id);
                }
              } else {
                cov.staleDiscoveryIgnored += 1;
              }
              break;
            }
            case "rfb_connect": {
              const r = mocks.rfbs.find((x) => x.id === action.rfbId)!;
              await act(async () => void r.dispatchEvent(new CustomEvent("connect", { detail: {} })));
              await mbtFlush();
              if (s.activeRfbId === action.rfbId) {
                next.phase = "live";
              } else {
                cov.staleRfbEventIgnored += 1;
              }
              break;
            }
            case "rfb_disconnect": {
              const r = mocks.rfbs.find((x) => x.id === action.rfbId)!;
              await act(async () => void r.dispatchEvent(new CustomEvent("disconnect", { detail: { clean: action.clean } })));
              await mbtFlush();
              if (s.activeRfbId === action.rfbId) {
                next.phase = "closed";
              } else {
                cov.staleRfbEventIgnored += 1;
              }
              break;
            }
            case "rfb_creds": {
              const r = mocks.rfbs.find((x) => x.id === action.rfbId)!;
              await act(async () => {
                r.dispatchEvent(new CustomEvent("credentialsrequired", { detail: { types: ["username", "password"] } }));
              });
              await mbtFlush();
              if (s.activeRfbId === action.rfbId) {
                next.phase = "signin";
                cov.credsAccountVerified += 1;
              } else {
                cov.staleRfbEventIgnored += 1;
              }
              break;
            }
            case "reconnect": {
              const rfbsBefore = mocks.rfbs.length;
              const btn = [...host.querySelectorAll("button")].find((b) => b.textContent?.length)!;
              await act(async () => btn.click());
              await mbtFlush();
              cov.reconnectRecoveredFromClosed += 1;
              next.phase = "connecting";
              if (mocks.rfbs.length > rfbsBefore) {
                const created = mocks.rfbs[mocks.rfbs.length - 1]!;
                next.activeRfbId = created.id;
                next.knownRfbIds.push(created.id);
              }
              break;
            }
          }

          const accountInput = host.querySelector<HTMLInputElement>('input[autocomplete="username"]');
          return {
            state: next,
            observed: {
              phase: currentPhase(),
              accountVal: accountInput ? accountInput.value : null,
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          if (observed.phase !== stateAfter.phase) {
            errs.push(`phase=${String(observed.phase)} expected=${stateAfter.phase}`);
          }
          if (stateAfter.phase === "signin" && observed.accountVal !== stateAfter.expectedAccount) {
            errs.push(`account=${String(observed.accountVal)} expected=${stateAfter.expectedAccount}`);
          }
          return errs;
        },
      };

      const res = await runMbtAsync(model, seed, { steps: 30 });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
    }

    expect(cov.staleDiscoveryIgnored).toBeGreaterThan(0);
    expect(cov.staleRfbEventIgnored).toBeGreaterThan(0);
    expect(cov.reconnectRecoveredFromClosed).toBeGreaterThan(0);
    expect(cov.targetSwitchedMidDiscovery).toBeGreaterThan(0);
    expect(cov.targetSwitchedWhileLive).toBeGreaterThan(0);
    expect(cov.credsAccountVerified).toBeGreaterThan(0);
  });
});
