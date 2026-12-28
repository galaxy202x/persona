// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { createPrng } from "../../test/mbt-engine";

interface DeferredCall {
  kind: "summary" | "run";
  path: string;
  manager: string | null;
  epoch: number;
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

const calls: DeferredCall[] = [];
let tagEpoch = 1;

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  credentialOwner: () => currentOwner,
  subscribeCredentialOwner: (listener: () => void) => {
    ownerListeners.add(listener);
    return () => ownerListeners.delete(listener);
  },
  api: (path: string, init?: { method?: string; headers?: Record<string, string>; signal?: AbortSignal }) =>
    new Promise((resolve, reject) => {
      calls.push({
        kind: path.includes("/run") ? "run" : "summary",
        path,
        manager: init?.headers?.["X-Persona-Manager"] ?? null,
        epoch: tagEpoch,
        signal: init?.signal,
        resolve,
        reject,
      });
    }),
}));

const toasts: { text: string; tone?: string }[] = [];
vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  toast: (text: string, tone?: string) => toasts.push({ text, tone }),
}));

const { WorkspaceCleanupRetentionRow } = await import("./WorkspaceCleanupRetention");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const summaryPayload = (count: number, mb = 2) => ({
  worktree_count: count,
  estimated_bytes: count * mb * 1024 * 1024,
  online_machines: 1,
  offline_machines: 0,
  scanned_machines: 1,
  machines: [{ machine_id: "box-1", name: "Box", reachable: true, worktree_count: count, estimated_bytes: count * mb * 1024 * 1024 }],
});

const runPayload = (removed: number) => ({
  dry_run: false,
  removed_count: removed,
  skipped_count: 0,
  estimated_bytes: removed * 1024 * 1024,
  freed_bytes: removed * 1024 * 1024,
});

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
};

const checkBtn = () => host.querySelector<HTMLButtonElement>("[data-workspace-reclaim-check]");
const cleanBtn = () => host.querySelector<HTMLButtonElement>("[data-workspace-reclaim-clean]");
const confirmBtn = () => document.querySelector<HTMLButtonElement>("[data-workspace-reclaim-confirm]");
const statusText = () => host.querySelector("[data-workspace-reclaim-status]")?.textContent ?? "";

beforeEach(async () => {
  await initI18n("en");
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

describe("WorkspaceCleanupRetentionRow concurrency fencing", () => {
  it("blocks synchronous duplicate destructive POST /workspace-reclaim/run requests", async () => {
    act(() => {
      root.render(
        <WorkspaceCleanupRetentionRow
          value="24h"
          reclaimOnPRMerged={false}
          reclaimOnArchive={false}
          manager="assistant"
          onChange={() => {}}
          onPolicyChange={() => {}}
        />,
      );
    });

    act(() => checkBtn()!.click());
    expect(calls.filter((c) => c.kind === "summary")).toHaveLength(1);
    calls[0]!.resolve(summaryPayload(3));
    await flush();

    act(() => cleanBtn()!.click());
    await flush();

    const confirm = confirmBtn()!;
    act(() => {
      confirm.click();
      confirm.click();
    });
    expect(calls.filter((c) => c.kind === "run")).toHaveLength(1);
    expect(calls.filter((c) => c.kind === "run")[0]!.signal?.aborted).toBe(false);
  });

  it("suppresses post-unmount toasts and leaked follow-up summary fetches when run resolves after unmount", async () => {
    act(() => {
      root.render(
        <WorkspaceCleanupRetentionRow
          value="24h"
          reclaimOnPRMerged={false}
          reclaimOnArchive={false}
          manager="assistant"
          onChange={() => {}}
          onPolicyChange={() => {}}
        />,
      );
    });

    act(() => checkBtn()!.click());
    calls[0]!.resolve(summaryPayload(2));
    await flush();

    act(() => cleanBtn()!.click());
    await flush();
    act(() => confirmBtn()!.click());
    const runCall = calls.find((c) => c.kind === "run")!;
    const summaryCountBeforeUnmount = calls.filter((c) => c.kind === "summary").length;

    // Unmount while POST /run is in flight, then settle the already-resolved promise.
    act(() => root.unmount());
    runCall.resolve(runPayload(2));
    await flush();

    expect(toasts).toHaveLength(0);
    expect(calls.filter((c) => c.kind === "summary")).toHaveLength(summaryCountBeforeUnmount);
  });

  it("resets synchronously and fences in-flight reads/runs across credentialOwner and manager switches including ABA", async () => {
    act(() => {
      root.render(
        <WorkspaceCleanupRetentionRow
          value="24h"
          reclaimOnPRMerged={false}
          reclaimOnArchive={false}
          manager="assistant"
          onChange={() => {}}
          onPolicyChange={() => {}}
        />,
      );
    });

    act(() => checkBtn()!.click());
    calls[0]!.resolve(summaryPayload(4));
    await flush();
    expect(statusText()).toContain("4 worktrees");

    act(() => cleanBtn()!.click());
    await flush();
    act(() => confirmBtn()!.click());
    const ownerARun = calls.find((c) => c.kind === "run")!;

    // Switch credential owner while manager stays "assistant".
    await act(async () => setOwner("owner-b"));
    expect(statusText()).not.toContain("4 worktrees");
    expect(confirmBtn()).toBeNull();

    // Old account's run settles -> must not toast or trigger summary fetch on owner-b.
    const summariesBefore = calls.filter((c) => c.kind === "summary").length;
    ownerARun.resolve(runPayload(4));
    await flush();
    expect(toasts).toHaveLength(0);
    expect(calls.filter((c) => c.kind === "summary")).toHaveLength(summariesBefore);

    // Switch back to owner-a (ABA) -> stale summary from prior epoch must not apply.
    act(() => checkBtn()!.click());
    const ownerBSummary = calls[calls.length - 1]!;
    await act(async () => setOwner("owner-a"));
    ownerBSummary.resolve(summaryPayload(9));
    await flush();
    expect(statusText()).not.toContain("9 worktrees");
  });

  it("holds lock and scope invariants across seeded random interleavings (MBT)", async () => {
    const hits = {
      runDupBlocked: 0,
      staleRunDropped: 0,
      staleSummaryDropped: 0,
      abaSwitch: 0,
      ownerSwitch: 0,
      unmountSettledSafely: 0,
      liveCleanToasted: 0,
    };

    const managers = ["assistant", "work", "ops"];

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 9103);
      calls.length = 0;
      toasts.length = 0;
      currentOwner = "owner-a";
      let mounted = true;
      let activeManager = managers[0]!;
      let prevManager = "";
      tagEpoch = 1;

      const renderCur = () => {
        act(() => {
          root.render(
            <WorkspaceCleanupRetentionRow
              value="24h"
              reclaimOnPRMerged={false}
              reclaimOnArchive={false}
              manager={activeManager}
              onChange={() => {}}
              onPolicyChange={() => {}}
            />,
          );
        });
      };

      renderCur();
      await flush();

      for (let step = 0; step < 38; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (calls.length > 0 && rng.bool(0.7)) {
            const [op] = calls.splice(rng.int(calls.length), 1);
            const toastsBefore = toasts.length;
            const callsBefore = calls.length;
            if (rng.bool(0.4)) op!.reject(new Error("unmounted-err"));
            else op!.resolve(op!.kind === "run" ? runPayload(1) : summaryPayload(2));
            await flush();
            expect(toasts.length).toBe(toastsBefore);
            expect(calls.length).toBe(callsBefore);
            hits.unmountSettledSafely += 1;
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            activeManager = rng.pick(managers);
            tagEpoch += 1;
            renderCur();
            await flush();
          }
          continue;
        }

        if (roll < 15) {
          const others = managers.filter((m) => m !== activeManager);
          const next = prevManager && prevManager !== activeManager && rng.bool(0.5) ? prevManager : rng.pick(others);
          if (next === prevManager) hits.abaSwitch += 1;
          prevManager = activeManager;
          activeManager = next;
          tagEpoch += 1;
          renderCur();
          await flush();
        } else if (roll < 23) {
          tagEpoch += 1;
          await act(async () => setOwner(currentOwner === "owner-a" ? "owner-b" : "owner-a"));
          hits.ownerSwitch += 1;
          await flush();
        } else if (roll < 29) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          tagEpoch += 1;
        } else if (roll < 50) {
          // Click Check/Refresh if enabled.
          const btn = checkBtn();
          if (btn && !btn.disabled) {
            act(() => btn.click());
            await flush();
          }
        } else if (roll < 72) {
          // Open confirm dialog if Clean Now is available, and attempt synchronous double-click on Confirm.
          const cBtn = cleanBtn();
          if (cBtn && !cBtn.disabled && !confirmBtn()) {
            act(() => cBtn.click());
            await flush();
          }
          const ok = confirmBtn();
          if (ok && !ok.disabled) {
            const runsBefore = calls.filter((c) => c.kind === "run").length;
            act(() => {
              ok.click();
              ok.click();
            });
            const runsAfter = calls.filter((c) => c.kind === "run").length;
            expect(runsAfter - runsBefore).toBeLessThanOrEqual(1);
            if (runsAfter - runsBefore === 1) hits.runDupBlocked += 1;
            await flush();
          } else {
            // Prime a summary load/resolution so Clean Now becomes reachable.
            const liveSummaryIdx = calls.findIndex((c) => c.kind === "summary" && c.epoch === tagEpoch);
            if (liveSummaryIdx >= 0) {
              const [op] = calls.splice(liveSummaryIdx, 1);
              op!.resolve(summaryPayload(3));
              await flush();
            } else {
              const btn = checkBtn();
              if (btn && !btn.disabled) {
                act(() => btn.click());
                await flush();
              }
            }
          }
        } else if (calls.length > 0) {
          const staleRunIdx = calls.findIndex((c) => c.kind === "run" && c.epoch !== tagEpoch);
          const staleIdx = staleRunIdx >= 0 ? staleRunIdx : calls.findIndex((c) => c.epoch !== tagEpoch);
          const idx = staleIdx >= 0 && rng.bool(0.65) ? staleIdx : rng.int(calls.length);
          const [op] = calls.splice(idx, 1);
          const isStale = op!.epoch !== tagEpoch;
          const fail = rng.bool(0.35);
          const toastsBefore = toasts.length;
          const statusBefore = statusText();

          if (fail) op!.reject(new Error("rpc-failed"));
          else if (op!.kind === "run") op!.resolve(runPayload(2));
          else op!.resolve(summaryPayload(3));
          await flush();

          if (isStale) {
            expect(toasts.length).toBe(toastsBefore);
            expect(statusText()).toBe(statusBefore);
            if (op!.kind === "run") hits.staleRunDropped += 1;
            else hits.staleSummaryDropped += 1;
          } else if (op!.kind === "run" && !fail) {
            expect(toasts.length).toBe(toastsBefore + 1);
            hits.liveCleanToasted += 1;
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

    expect(hits.runDupBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.staleRunDropped).toBeGreaterThanOrEqual(2);
    expect(hits.staleSummaryDropped).toBeGreaterThanOrEqual(3);
    expect(hits.abaSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.ownerSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
    expect(hits.liveCleanToasted).toBeGreaterThanOrEqual(3);
  });
});
