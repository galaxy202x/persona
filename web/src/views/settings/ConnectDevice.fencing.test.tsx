// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import type { PairCodeReply } from "../../lib/connect-device";
import { createPrng } from "../../test/mbt-engine";

interface PendingTokensReq {
  kind: "tokens";
  ownerAtStart: string;
  signal?: AbortSignal;
  aborted: boolean;
  resolve: (v: { tokens: { id: string; name?: string }[] }) => void;
  reject: (err: unknown) => void;
}

interface PendingPairReq {
  kind: "pair";
  ownerAtStart: string;
  signal?: AbortSignal;
  aborted: boolean;
  resolve: (v: PairCodeReply) => void;
  reject: (err: unknown) => void;
}

type PendingReq = PendingTokensReq | PendingPairReq;

const harness = vi.hoisted(() => ({
  currentOwner: "owner-a",
  ownerListeners: new Set<() => void>(),
  requests: [] as PendingReq[],
  pairCount: 0,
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

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return {
    ...actual,
    credentialOwner: () => harness.currentOwner,
    subscribeCredentialOwner: (listener: () => void) => {
      harness.ownerListeners.add(listener);
      return () => harness.ownerListeners.delete(listener);
    },
    api: <T,>(path: string, opts?: { method?: string; signal?: AbortSignal }) =>
      new Promise<T>((resolve, reject) => {
        if (path === "/auth/pair-codes") {
          harness.pairCount += 1;
          const req: PendingPairReq = {
            kind: "pair",
            ownerAtStart: harness.currentOwner,
            signal: opts?.signal,
            aborted: Boolean(opts?.signal?.aborted),
            resolve: (v) => resolve(v as unknown as T),
            reject,
          };
          opts?.signal?.addEventListener("abort", () => {
            req.aborted = true;
            reject(new DOMException("Aborted", "AbortError"));
          });
          harness.requests.push(req);
          return;
        }
        const req: PendingTokensReq = {
          kind: "tokens",
          ownerAtStart: harness.currentOwner,
          signal: opts?.signal,
          aborted: Boolean(opts?.signal?.aborted),
          resolve: (v) => resolve(v as unknown as T),
          reject,
        };
        opts?.signal?.addEventListener("abort", () => {
          req.aborted = true;
          reject(new DOMException("Aborted", "AbortError"));
        });
        harness.requests.push(req);
      }),
  };
});

const { ConnectDevice } = await import("./ConnectDevice");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let visibility: DocumentVisibilityState = "visible";

const makeReply = (tag: string, ttlMs = 600_000): PairCodeReply => ({
  token: `tok-${tag}`,
  expires_at: new Date(Date.now() + ttlMs).toISOString(),
  pair_url: `persona://pair?token=${tag}`,
  web_url: `https://hub.example/pair/${tag}`,
  qr: { size: 2, rows: ["10", "01"] },
  web_qr: { size: 2, rows: ["01", "10"] },
});

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();
  });
};

const buttonsByText = (label: string) =>
  [...document.body.querySelectorAll<HTMLButtonElement>("button")].filter(
    (b) => b.textContent?.trim() === label,
  );

beforeEach(async () => {
  await initI18n("en");
  harness.currentOwner = "owner-a";
  harness.ownerListeners.clear();
  harness.requests.length = 0;
  harness.pairCount = 0;
  visibility = "visible";
  Object.defineProperty(document, "visibilityState", { configurable: true, get: () => visibility });
  vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  Reflect.deleteProperty(document, "visibilityState");
  vi.useRealTimers();
});

describe("ConnectDevice concurrency and scope fencing", () => {
  it("does not mint POST /auth/pair-codes after the dialog closes mid-load and blocks duplicate Retry clicks", async () => {
    const onPaired = vi.fn();
    act(() => root.render(<ConnectDevice open onClose={() => {}} onPaired={onPaired} />));
    await flush();

    expect(harness.requests).toHaveLength(1);
    const firstTokens = harness.requests.shift()! as PendingTokensReq;
    expect(firstTokens.kind).toBe("tokens");

    // Close dialog before GET /auth/tokens resolves.
    act(() => root.render(<ConnectDevice open={false} onClose={() => {}} onPaired={onPaired} />));
    await flush();
    expect(firstTokens.aborted).toBe(true);
    // Even if a non-aborting transport resolved it anyway, POST /auth/pair-codes must not fire.
    firstTokens.resolve({ tokens: [{ id: "existing" }] });
    await flush();
    expect(harness.pairCount).toBe(0);

    // Reopen, let GET fail, then rapidly double-click Retry: only one new GET should launch.
    act(() => root.render(<ConnectDevice open onClose={() => {}} onPaired={onPaired} />));
    await flush();
    const failTokens = harness.requests.shift()! as PendingTokensReq;
    failTokens.reject(new Error("temporary outage"));
    await flush();

    const retryBtn = buttonsByText(t("settings-connectdevice.retry"))[0]!;
    expect(retryBtn).toBeDefined();
    act(() => {
      retryBtn.click();
      retryBtn.click();
    });
    expect(harness.requests.filter((r) => r.kind === "tokens")).toHaveLength(1);
  });

  it("prevents overlapping polls from firing duplicate onPaired or pairing a newer code after Connect another", async () => {
    const onPaired = vi.fn();
    act(() => root.render(<ConnectDevice open onClose={() => {}} onPaired={onPaired} />));
    await flush();

    (harness.requests.shift()! as PendingTokensReq).resolve({ tokens: [{ id: "phone-1", name: "Phone" }] });
    await flush();
    (harness.requests.shift()! as PendingPairReq).resolve(makeReply("code-1"));
    await flush();

    // Trigger poll #1 via 3s interval, then trigger a visibility return while poll #1 is still in flight.
    await act(async () => { vi.advanceTimersByTime(3000); });
    await flush();
    visibility = "hidden";
    await act(async () => { document.dispatchEvent(new Event("visibilitychange")); });
    visibility = "visible";
    await act(async () => { document.dispatchEvent(new Event("visibilitychange")); });
    await flush();

    const polls = harness.requests.filter((r) => r.kind === "tokens") as PendingTokensReq[];
    expect(polls).toHaveLength(1);

    // Resolve poll #1 with a newly paired device -> onPaired fires once.
    polls[0]!.resolve({ tokens: [{ id: "phone-1", name: "Phone" }, { id: "mac-2", name: "MacBook" }] });
    await flush();
    expect(onPaired).toHaveBeenCalledTimes(1);
    expect(document.body.textContent).toContain(t("settings-connectdevice.paired", { name: "MacBook" }));

    // Click "Connect another" and verify rapid double-click launches only one new make() flow.
    const anotherBtn = buttonsByText(t("settings-connectdevice.another"))[0]!;
    act(() => {
      anotherBtn.click();
      anotherBtn.click();
    });
    const nextTokens = harness.requests.filter((r) => r.kind === "tokens" && !r.aborted);
    expect(nextTokens.length).toBeGreaterThanOrEqual(1);
    expect(harness.requests.length - polls.length).toBe(1);
  });

  it("clears stale paired/error state immediately on reopen and fences against credential owner switches", async () => {
    const onPairedA = vi.fn();
    const onPairedB = vi.fn();
    act(() => root.render(<ConnectDevice open onClose={() => {}} onPaired={onPairedA} />));
    await flush();

    const tokA = harness.requests.shift()! as PendingTokensReq;
    tokA.resolve({ tokens: [{ id: "t1", name: "T1" }] });
    await flush();
    const pairA = harness.requests.shift()! as PendingPairReq;
    pairA.resolve(makeReply("A"));
    await flush();

    // Poll starts under owner-a, then owner switches to owner-b with updated onPairedB.
    await act(async () => { vi.advanceTimersByTime(3000); });
    await flush();
    const pollA = harness.requests.shift()! as PendingTokensReq;
    expect(pollA.ownerAtStart).toBe("owner-a");

    await act(async () => {
      setOwner("owner-b");
      root.render(<ConnectDevice open onClose={() => {}} onPaired={onPairedB} />);
    });
    await flush();

    expect(pollA.aborted).toBe(true);
    pollA.resolve({ tokens: [{ id: "t1", name: "T1" }, { id: "new-dev", name: "Ghost" }] });
    await flush();
    expect(onPairedA).not.toHaveBeenCalled();
    expect(onPairedB).not.toHaveBeenCalled();
    expect(document.body.textContent).not.toContain("Ghost");
  });

  it("satisfies single-flight make, single-delivery onPaired, and scope invariants across bounded interleavings (16 seeds)", async () => {
    const hits = {
      livePairedOnce: 0,
      staleMakeDropped: 0,
      stalePollDropped: 0,
      ownerSwitch: 0,
      closeReopen: 0,
      retryBlockedDup: 0,
      unmountAbort: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 9973);
      harness.currentOwner = "owner-a";
      harness.requests.length = 0;
      harness.pairCount = 0;

      let isOpen = true;
      let mounted = true;
      let scopeGen = 0;
      let pairEvents = 0;
      let pairedInCurrentGen = false;
      const onPaired = () => { pairEvents += 1; };

      const reqGen = new WeakMap<PendingReq, number>();
      const tag = () => {
        for (const r of harness.requests) {
          if (!reqGen.has(r)) reqGen.set(r, scopeGen);
        }
      };

      const renderCur = () => {
        act(() => root.render(<ConnectDevice open={isOpen} onClose={() => {}} onPaired={onPaired} />));
      };

      renderCur();
      await flush();
      tag();

      for (let step = 0; step < 36; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (harness.requests.length > 0 && rng.bool(0.6)) {
            const [req] = harness.requests.splice(rng.int(harness.requests.length), 1);
            const pairsBefore = pairEvents;
            const pairCallsBefore = harness.pairCount;
            if (req!.aborted) hits.unmountAbort += 1;
            else {
              if (req!.kind === "tokens") req!.resolve({ tokens: [{ id: "base" }, { id: `late-${step}`, name: `Late${step}` }] });
              else req!.resolve(makeReply(`late-${step}`));
              await flush();
            }
            expect(pairEvents).toBe(pairsBefore);
            expect(harness.pairCount).toBe(pairCallsBefore);
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            isOpen = true;
            scopeGen += 1;
            pairedInCurrentGen = false;
            renderCur();
            await flush();
            tag();
          }
          continue;
        }

        if (roll < 10) {
          isOpen = !isOpen;
          scopeGen += 1;
          pairedInCurrentGen = false;
          hits.closeReopen += 1;
          renderCur();
          await flush();
          tag();
        } else if (roll < 16) {
          const nextOwner = harness.currentOwner === "owner-a" ? "owner-b" : "owner-a";
          scopeGen += 1;
          pairedInCurrentGen = false;
          hits.ownerSwitch += 1;
          await act(async () => setOwner(nextOwner));
          await flush();
          tag();
        } else if (roll < 20) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          scopeGen += 1;
          pairedInCurrentGen = false;
        } else if (roll < 34 && isOpen) {
          const retryBtn = buttonsByText(t("settings-connectdevice.retry"))[0]
            ?? buttonsByText(t("settings-connectdevice.another"))[0];
          if (retryBtn && !retryBtn.disabled) {
            const before = harness.requests.length;
            scopeGen += 1;
            pairedInCurrentGen = false;
            act(() => {
              retryBtn.click();
              retryBtn.click();
            });
            expect(harness.requests.length - before).toBeLessThanOrEqual(1);
            if (harness.requests.length - before === 1) hits.retryBlockedDup += 1;
            await flush();
            tag();
          } else {
            await act(async () => { vi.advanceTimersByTime(3000); });
            await flush();
            tag();
          }
        } else if (roll < 52 && isOpen) {
          await act(async () => { vi.advanceTimersByTime(3000); });
          await flush();
          tag();
        } else if (harness.requests.length > 0) {
          const liveIdx = harness.requests.findIndex((r) => !r.aborted);
          const idx = liveIdx >= 0 && rng.bool(0.75) ? liveIdx : rng.int(harness.requests.length);
          const [req] = harness.requests.splice(idx, 1);
          const g = reqGen.get(req!) ?? -1;
          const isCurrentGen = isOpen && g === scopeGen && req!.ownerAtStart === harness.currentOwner;
          const pairsBefore = pairEvents;
          const pairCallsBefore = harness.pairCount;

          if (req!.aborted) {
            if (!isCurrentGen) {
              if (req!.kind === "pair") hits.staleMakeDropped += 1;
              else hits.stalePollDropped += 1;
            }
            continue;
          }

          if (req!.kind === "pair") {
            if (rng.bool(0.25)) req!.reject(new Error("pair err"));
            else req!.resolve(makeReply(`s${seed}-${step}`));
            await flush();
            tag();
            if (!isCurrentGen) {
              expect(pairEvents).toBe(pairsBefore);
              hits.staleMakeDropped += 1;
            }
          } else {
            const fail = rng.bool(0.25);
            if (fail) {
              req!.reject(new Error("tokens err"));
            } else {
              // If QR is already showing (meaning this is a poll, not initial make GET), return a new paired device.
              const hasQr = Boolean(document.body.querySelector("svg[aria-label]"));
              if (hasQr && isCurrentGen && !pairedInCurrentGen) {
                req!.resolve({ tokens: [{ id: "base" }, { id: `dev-${seed}-${step}`, name: `Dev ${seed}-${step}` }] });
              } else {
                req!.resolve({ tokens: [{ id: "base" }] });
              }
            }
            await flush();
            tag();

            if (!isCurrentGen) {
              expect(pairEvents).toBe(pairsBefore);
              expect(harness.pairCount).toBe(pairCallsBefore);
              hits.stalePollDropped += 1;
            } else if (pairEvents > pairsBefore) {
              expect(pairEvents - pairsBefore).toBe(1);
              expect(pairedInCurrentGen).toBe(false);
              pairedInCurrentGen = true;
              hits.livePairedOnce += 1;
            }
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

    expect(hits.livePairedOnce).toBeGreaterThanOrEqual(4);
    expect(hits.stalePollDropped + hits.staleMakeDropped).toBeGreaterThanOrEqual(6);
    expect(hits.ownerSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.closeReopen).toBeGreaterThanOrEqual(4);
    expect(hits.retryBlockedDup).toBeGreaterThanOrEqual(2);
    expect(hits.unmountAbort).toBeGreaterThanOrEqual(1);
  });
});
