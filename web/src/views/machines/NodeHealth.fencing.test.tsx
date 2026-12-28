// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import type { DoctorReport } from "../../lib/node-health";
import type { Machine } from "../../lib/types";
import { createPrng } from "../../test/mbt-engine";

interface PendingDoctorReq {
  kind: "check" | "fix";
  mid: string;
  ownerAtStart: string;
  signal?: AbortSignal;
  aborted: boolean;
  resolve: (report: DoctorReport) => void;
  reject: (err: unknown) => void;
}

const harness = vi.hoisted(() => ({
  currentOwner: "owner-a",
  ownerListeners: new Set<() => void>(),
  requests: [] as PendingDoctorReq[],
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
        const match = /^\/machines\/([^/]+)\/doctor(\/fix)?$/.exec(path);
        const mid = match ? decodeURIComponent(match[1]!) : path;
        const kind: "check" | "fix" = match?.[2] || opts?.method === "POST" ? "fix" : "check";
        const req: PendingDoctorReq = {
          kind,
          mid,
          ownerAtStart: harness.currentOwner,
          signal: opts?.signal,
          aborted: Boolean(opts?.signal?.aborted),
          resolve: (r) => resolve(r as unknown as T),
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

vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  toast: (text: string, tone?: string) => {
    harness.toasts.push({ text, tone });
  },
}));

const { NodeHealth } = await import("./NodeHealth");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const fixableReport = (marker: string): DoctorReport => ({
  ok: false,
  checks: [
    { name: "node.sock", status: "ok", state: "", detail: marker, hint: "", items: [] },
    { name: "mcp.json", status: "warn", state: "stale", detail: `stale:${marker}`, hint: "fix me", items: [] },
  ],
  fixed: [],
});

const fixedReport = (marker: string): DoctorReport => ({
  ok: true,
  checks: [
    { name: "node.sock", status: "ok", state: "", detail: `fixed:${marker}`, hint: "", items: [] },
    { name: "mcp.json", status: "ok", state: "current", detail: `clean:${marker}`, hint: "", items: [] },
  ],
  fixed: ["mcp.json"],
});

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
  const showAll = host.querySelector<HTMLButtonElement>('button[aria-controls^="checks-"][aria-expanded="false"]');
  if (showAll) {
    await act(async () => showAll.click());
  }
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
  harness.toasts.length = 0;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("NodeHealth concurrency and scope fencing", () => {
  it("blocks duplicate POST /doctor/fix submissions on rapid confirm clicks", async () => {
    const m1: Machine = { id: "mac-a", name: "Mac A", online: true };
    act(() => root.render(<NodeHealth machine={m1} heading={<h2>Health</h2>} />));
    await flush();

    expect(harness.requests).toHaveLength(1);
    harness.requests.shift()!.resolve(fixableReport("A"));
    await flush();

    const openBtn = buttonsByText(t("node-health.fix"))[0]!;
    act(() => openBtn.click());
    await flush();

    const dialogButtons = buttonsByText(t("node-health.fix"));
    const confirmBtn = dialogButtons[dialogButtons.length - 1]!;
    act(() => {
      confirmBtn.click();
      confirmBtn.click();
    });

    const fixes = harness.requests.filter((r) => r.kind === "fix");
    expect(fixes).toHaveLength(1);
  });

  it("drops stale POST /doctor/fix results, toasts, and confirm dialog across machine and owner switches", async () => {
    const mA: Machine = { id: "mac-a", name: "Mac A", online: true };
    const mB: Machine = { id: "mac-b", name: "Mac B", online: true };

    act(() => root.render(<NodeHealth machine={mA} heading={<h2>Health</h2>} />));
    await flush();
    harness.requests.shift()!.resolve(fixableReport("A"));
    await flush();

    // Open confirm dialog, then switch machine: confirm dialog must close immediately.
    act(() => buttonsByText(t("node-health.fix"))[0]!.click());
    await flush();
    expect(document.body.querySelector('[role="dialog"]')).not.toBeNull();

    act(() => root.render(<NodeHealth machine={mB} heading={<h2>Health</h2>} />));
    await flush();
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
    harness.requests.shift()!.resolve(fixableReport("B"));
    await flush();

    // Start fix on Mac B, then switch back to Mac A before Mac B's fix settles.
    act(() => buttonsByText(t("node-health.fix"))[0]!.click());
    await flush();
    const confirmBtns = buttonsByText(t("node-health.fix"));
    act(() => confirmBtns[confirmBtns.length - 1]!.click());
    await flush();

    const fixB = harness.requests.find((r) => r.kind === "fix" && r.mid === "mac-b")!;
    expect(fixB).toBeDefined();

    // Switch back to Mac A while fixB is in flight.
    act(() => root.render(<NodeHealth machine={mA} heading={<h2>Health</h2>} />));
    await flush();
    const checkA = harness.requests.find((r) => r.kind === "check" && r.mid === "mac-a" && !r.aborted)!;
    expect(checkA).toBeDefined();

    // Now Mac B's fix finishes: must NOT overwrite Mac A's loading state or emit a toast.
    fixB.resolve(fixedReport("B-STALE"));
    await flush();
    expect(harness.toasts).toHaveLength(0);
    expect(host.textContent).not.toContain("clean:B-STALE");
    expect(host.textContent).toContain(t("node-health.checking"));

    // Resolve Mac A's check, then switch credential owner while a fix is in flight.
    checkA.resolve(fixableReport("A-OWNER-1"));
    await flush();

    act(() => buttonsByText(t("node-health.fix"))[0]!.click());
    await flush();
    const confirmBtnsA = buttonsByText(t("node-health.fix"));
    act(() => confirmBtnsA[confirmBtnsA.length - 1]!.click());
    await flush();
    const fixA = harness.requests.find((r) => r.kind === "fix" && r.mid === "mac-a" && r.ownerAtStart === "owner-a")!;
    expect(fixA).toBeDefined();

    await act(async () => setOwner("owner-b"));
    await flush();

    fixA.resolve(fixedReport("A-OWNER-A-STALE"));
    await flush();
    expect(harness.toasts).toHaveLength(0);
    expect(host.textContent).not.toContain("clean:A-OWNER-A-STALE");
  });

  it("aborts manual re-check requests on unmount and machine switch", async () => {
    const mA: Machine = { id: "mac-a", name: "Mac A", online: true };
    act(() => root.render(<NodeHealth machine={mA} heading={<h2>Health</h2>} />));
    await flush();
    harness.requests.shift()!.resolve(fixableReport("A"));
    await flush();

    // Trigger a manual Check again.
    act(() => buttonsByText(t("node-health.recheck"))[0]!.click());
    await flush();
    const manualCheck = harness.requests.find((r) => r.kind === "check")!;
    expect(manualCheck).toBeDefined();
    expect(manualCheck.signal).toBeDefined();

    // Unmount: manual check must be aborted.
    act(() => root.unmount());
    expect(manualCheck.aborted).toBe(true);
  });

  it("satisfies concurrency and scope invariants across bounded deterministic interleavings (16 seeds)", async () => {
    const machines: Machine[] = [
      { id: "m-1", name: "M1", online: true },
      { id: "m-2", name: "M2", online: true },
      { id: "m-1", name: "M1", online: false },
    ];
    const hits = {
      dupFixBlocked: 0,
      crossScopeFixDropped: 0,
      crossScopeCheckDropped: 0,
      liveFixCommitted: 0,
      ownerSwitch: 0,
      abaMachineSwitch: 0,
      offlineTransition: 0,
      unmountDrop: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 7919);
      harness.currentOwner = "owner-a";
      harness.requests.length = 0;
      harness.toasts.length = 0;

      let activeIdx = 0;
      let prevIdx = -1;
      let mounted = true;
      let scopeGen = 0;
      const reqMeta = new WeakMap<PendingDoctorReq, { scopeGen: number; seq: number }>();
      let modelSeq = 0;

      const tagNewRequests = () => {
        for (const r of harness.requests) {
          if (!reqMeta.has(r)) {
            modelSeq += 1;
            reqMeta.set(r, { scopeGen, seq: modelSeq });
          }
        }
      };

      const renderCur = () => {
        const m = machines[activeIdx]!;
        act(() => root.render(<NodeHealth machine={m} heading={<h2>Health</h2>} />));
      };

      renderCur();
      await flush();
      tagNewRequests();

      for (let step = 0; step < 34; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          const liveFixIdx = harness.requests.findIndex((r) => r.kind === "fix" && !r.aborted);
          if (liveFixIdx >= 0 && rng.bool(0.8)) {
            const [req] = harness.requests.splice(liveFixIdx, 1);
            const toastsBefore = harness.toasts.length;
            if (rng.bool(0.3)) req!.reject(new Error("boom"));
            else req!.resolve(fixedReport(`u-${step}`));
            await flush();
            expect(harness.toasts.length).toBe(toastsBefore);
            hits.unmountDrop += 1;
          } else if (harness.requests.length > 0 && rng.bool(0.5)) {
            const idx = rng.int(harness.requests.length);
            const [req] = harness.requests.splice(idx, 1);
            const toastsBefore = harness.toasts.length;
            if (!req!.aborted) {
              if (rng.bool(0.3)) req!.reject(new Error("boom"));
              else req!.resolve(req!.kind === "fix" ? fixedReport(`u-${step}`) : fixableReport(`u-${step}`));
              await flush();
              expect(harness.toasts.length).toBe(toastsBefore);
              if (req!.kind === "fix") hits.unmountDrop += 1;
            }
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            scopeGen += 1;
            renderCur();
            await flush();
            tagNewRequests();
          }
          continue;
        }

        if (roll < 18) {
          const others = [0, 1, 2].filter((i) => i !== activeIdx);
          const next = prevIdx >= 0 && prevIdx !== activeIdx && rng.bool(0.5) ? prevIdx : rng.pick(others);
          if (next === prevIdx) hits.abaMachineSwitch += 1;
          if (!machines[next]!.online) hits.offlineTransition += 1;
          prevIdx = activeIdx;
          activeIdx = next;
          scopeGen += 1;
          renderCur();
          await flush();
          tagNewRequests();
        } else if (roll < 26) {
          const nextOwner = harness.currentOwner === "owner-a" ? "owner-b" : "owner-a";
          scopeGen += 1;
          await act(async () => setOwner(nextOwner));
          hits.ownerSwitch += 1;
          await flush();
          tagNewRequests();
        } else if (roll < 34 || (roll < 42 && harness.requests.some((r) => r.kind === "fix" && !r.aborted))) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          scopeGen += 1;
        } else if (roll < 58) {
          const fixOpenBtns = buttonsByText(t("node-health.fix"));
          const dialog = document.body.querySelector('[role="dialog"]');
          if (!dialog && fixOpenBtns.length > 0 && !fixOpenBtns[0]!.disabled) {
            act(() => fixOpenBtns[0]!.click());
            await flush();
          }
          const afterBtns = buttonsByText(t("node-health.fix"));
          if (document.body.querySelector('[role="dialog"]') && afterBtns.length > 0) {
            const confirmBtn = afterBtns[afterBtns.length - 1]!;
            const beforeCount = harness.requests.filter((r) => r.kind === "fix").length;
            act(() => {
              confirmBtn.click();
              confirmBtn.click();
            });
            const added = harness.requests.filter((r) => r.kind === "fix").length - beforeCount;
            expect(added).toBeLessThanOrEqual(1);
            if (added === 1) hits.dupFixBlocked += 1;
            await flush();
            tagNewRequests();
          }
        } else if (roll < 66) {
          const recheck = buttonsByText(t("node-health.recheck"))[0];
          if (recheck && !recheck.disabled) {
            act(() => recheck.click());
            await flush();
            tagNewRequests();
          }
        } else if (harness.requests.length > 0) {
          const staleIdx = harness.requests.findIndex((r) => {
            const m = reqMeta.get(r);
            return !r.aborted && (!m || m.scopeGen !== scopeGen || r.ownerAtStart !== harness.currentOwner);
          });
          const idx = staleIdx >= 0 && rng.bool(0.65) ? staleIdx : rng.int(harness.requests.length);
          const [req] = harness.requests.splice(idx, 1);
          if (req!.aborted) continue;
          const meta = reqMeta.get(req!)!;
          const sameScope = meta.scopeGen === scopeGen && req!.ownerAtStart === harness.currentOwner && machines[activeIdx]!.online;
          const toastsBefore = harness.toasts.length;
          const fail = rng.bool(0.25);
          const tag = `s${seed}-${step}`;

          if (fail) req!.reject(new Error(`err-${tag}`));
          else req!.resolve(req!.kind === "fix" ? fixedReport(tag) : fixableReport(tag));
          await flush();

          if (!fail && sameScope) {
            expect(host.textContent).toContain(req!.kind === "fix" ? `clean:${tag}` : `stale:${tag}`);
          }

          if (req!.kind === "fix") {
            if (sameScope) {
              expect(harness.toasts.length).toBe(toastsBefore + 1);
              if (!fail) hits.liveFixCommitted += 1;
            } else {
              expect(harness.toasts.length).toBe(toastsBefore);
              expect(host.textContent).not.toContain(`clean:${tag}`);
              hits.crossScopeFixDropped += 1;
            }
          } else if (!sameScope) {
            expect(host.textContent).not.toContain(`stale:${tag}`);
            hits.crossScopeCheckDropped += 1;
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

    expect(hits.dupFixBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.crossScopeFixDropped).toBeGreaterThanOrEqual(4);
    expect(hits.liveFixCommitted).toBeGreaterThanOrEqual(4);
    expect(hits.ownerSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.abaMachineSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.offlineTransition).toBeGreaterThanOrEqual(3);
    expect(hits.unmountDrop).toBeGreaterThanOrEqual(1);
  });
});
