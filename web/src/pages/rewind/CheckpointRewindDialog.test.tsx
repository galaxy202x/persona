// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { ApiError } from "../../lib/api";
import type { CheckpointPreview } from "../../lib/rewind";
import { runMbtAsync, type AsyncMbtModel } from "../../test/mbt-engine";
import CheckpointRewindDialog from "./CheckpointRewindDialog";

const mocks = vi.hoisted(() => ({
  loadCheckpointPreview: vi.fn(),
}));

vi.mock("../../lib/rewind-checkpoints", async (original) => ({
  ...(await original<typeof import("../../lib/rewind-checkpoints")>()),
  loadCheckpointPreview: mocks.loadCheckpointPreview,
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("zh-Hans");
  vi.clearAllMocks();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

const settle = () => act(async () => {
  for (let i = 0; i < 6; i++) await new Promise((r) => setTimeout(r, 0));
});

async function show(node: ReactNode) {
  act(() => root.render(node));
  await settle();
}

const samplePreview = (overrides: Partial<CheckpointPreview> = {}): CheckpointPreview => ({
  turn: 2,
  ref: "refs/persona/checkpoints/s1/2",
  hash: "abc123",
  restore_count: 2,
  remove_count: 1,
  restore_files: ["src/app.ts", "src/util.ts"],
  remove_files: ["tmp/new.log"],
  limit: 50,
  truncated: false,
  ...overrides,
});

describe("CheckpointRewindDialog", () => {
  it("shows restored/removed files, safety backup notice, collapse toggle, and confirms rewind", async () => {
    mocks.loadCheckpointPreview.mockResolvedValue(samplePreview());
    const onConfirm = vi.fn(async () => {});
    const onClose = vi.fn();

    await show(
      <CheckpointRewindDialog
        open
        mid="m1"
        sid="s1"
        turn={2}
        changed={2}
        promptPreview="Revert the retry change"
        onConfirm={onConfirm}
        onClose={onClose}
      />,
    );

    expect(mocks.loadCheckpointPreview).toHaveBeenCalledWith("m1", "s1", 2, expect.any(AbortSignal));
    expect(document.querySelector("[data-checkpoint-rewind-safety]")?.textContent).toContain(t("rewind.checkpoint_preview_safety_note"));
    expect(document.querySelector("[data-checkpoint-restore-list]")?.textContent).toContain("src/app.ts");
    expect(document.querySelector("[data-checkpoint-remove-list]")?.textContent).toContain("tmp/new.log");

    // Collapsible file list
    const toggle = document.querySelector<HTMLButtonElement>("[data-checkpoint-preview-toggle]")!;
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    act(() => toggle.click());
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(document.querySelector("[data-checkpoint-preview-files]")).toBeNull();
    act(() => toggle.click());
    expect(document.querySelector("[data-checkpoint-preview-files]")).not.toBeNull();

    // Confirm triggers rewind and closes on success
    const confirmBtn = document.querySelector<HTMLButtonElement>('[data-testid="checkpoint-rewind-confirm"]')!;
    await act(async () => { confirmBtn.click(); });
    await settle();
    expect(onConfirm).toHaveBeenCalledTimes(1);
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("shows truncation notice when the backend truncates path samples", async () => {
    mocks.loadCheckpointPreview.mockResolvedValue(samplePreview({
      restore_count: 65,
      remove_count: 0,
      remove_files: [],
      limit: 50,
      truncated: true,
    }));

    await show(
      <CheckpointRewindDialog
        open
        mid="m1"
        sid="s1"
        turn={2}
        changed={65}
        promptPreview="Large edit"
        onConfirm={async () => {}}
        onClose={() => {}}
      />,
    );

    expect(document.querySelector("[data-checkpoint-preview-truncated]")?.textContent).toContain(
      t("rewind.checkpoint_preview_truncated", { limit: 50 }),
    );
  });

  it("gracefully falls back to turn/file count summary on older hubs or nodes", async () => {
    mocks.loadCheckpointPreview.mockResolvedValue(null);
    const onConfirm = vi.fn(async () => {});

    await show(
      <CheckpointRewindDialog
        open
        mid="m1"
        sid="s1"
        turn={3}
        changed={4}
        promptPreview="Fallback check"
        onConfirm={onConfirm}
        onClose={() => {}}
      />,
    );

    const fallback = document.querySelector("[data-checkpoint-preview-fallback]")?.textContent ?? "";
    expect(fallback).toContain(t("rewind.checkpoint_detail", { turn: 3, files: 4 }));
    const confirmBtn = document.querySelector<HTMLButtonElement>('[data-testid="checkpoint-rewind-confirm"]')!;
    expect(confirmBtn.disabled).toBe(false);
    await act(async () => { confirmBtn.click(); });
    await settle();
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  it("shows retryable error when preview fails, while keeping confirm available", async () => {
    mocks.loadCheckpointPreview
      .mockRejectedValueOnce(new ApiError(502, "node timeout", {}))
      .mockResolvedValueOnce(samplePreview({ restore_count: 0, remove_count: 0, restore_files: [], remove_files: [] }));

    await show(
      <CheckpointRewindDialog
        open
        mid="m1"
        sid="s1"
        turn={2}
        changed={1}
        promptPreview="Retry preview"
        onConfirm={async () => {}}
        onClose={() => {}}
      />,
    );

    expect(document.querySelector("[data-checkpoint-preview-error]")?.textContent).toContain("node timeout");
    const retryBtn = document.querySelector<HTMLButtonElement>("[data-checkpoint-preview-error] button")!;
    act(() => retryBtn.click());
    await settle();
    expect(document.querySelector("[data-checkpoint-preview-empty]")?.textContent).toContain(
      t("rewind.checkpoint_preview_no_diff", { turn: 2 }),
    );
  });

  it("suppresses synchronous double-confirm and resets running state when reopened", async () => {
    mocks.loadCheckpointPreview.mockResolvedValue(samplePreview());
    let resolveConfirm!: () => void;
    const onConfirm = vi.fn(() => new Promise<void>((r) => { resolveConfirm = r; }));
    const onClose = vi.fn();

    await show(
      <CheckpointRewindDialog
        open
        mid="m1"
        sid="s1"
        turn={2}
        changed={2}
        promptPreview="Double click check"
        onConfirm={onConfirm}
        onClose={onClose}
      />,
    );

    const confirmBtn = document.querySelector<HTMLButtonElement>('[data-testid="checkpoint-rewind-confirm"]')!;
    // Rapid double click before React flushes running=true must execute onConfirm only once.
    act(() => {
      confirmBtn.click();
      confirmBtn.click();
    });
    expect(onConfirm).toHaveBeenCalledTimes(1);

    await act(async () => { resolveConfirm(); });
    await settle();
    expect(onClose).toHaveBeenCalledTimes(1);

    // Reopen the same mounted dialog instance for another turn: Cancel and Confirm must not be deadlocked.
    await show(
      <CheckpointRewindDialog
        open={false}
        mid="m1"
        sid="s1"
        turn={2}
        changed={2}
        promptPreview="Double click check"
        onConfirm={onConfirm}
        onClose={onClose}
      />,
    );
    const secondConfirm = vi.fn(async () => {});
    await show(
      <CheckpointRewindDialog
        open
        mid="m1"
        sid="s1"
        turn={3}
        changed={1}
        promptPreview="Second rewind"
        onConfirm={secondConfirm}
        onClose={onClose}
      />,
    );
    const reopenedConfirmBtn = document.querySelector<HTMLButtonElement>('[data-testid="checkpoint-rewind-confirm"]')!;
    expect(reopenedConfirmBtn.disabled).toBe(false);
    await act(async () => { reopenedConfirmBtn.click(); });
    await settle();
    expect(secondConfirm).toHaveBeenCalledTimes(1);
    expect(onClose).toHaveBeenCalledTimes(2);
  });

  it("ignores stale confirm resolution after unmount or target change", async () => {
    mocks.loadCheckpointPreview.mockResolvedValue(samplePreview());
    let resolveFirst!: () => void;
    const firstConfirm = vi.fn(() => new Promise<void>((r) => { resolveFirst = r; }));
    const onClose = vi.fn();

    await show(
      <CheckpointRewindDialog
        open
        mid="m1"
        sid="s1"
        turn={2}
        changed={2}
        promptPreview="First target"
        onConfirm={firstConfirm}
        onClose={onClose}
      />,
    );

    const confirmBtn = document.querySelector<HTMLButtonElement>('[data-testid="checkpoint-rewind-confirm"]')!;
    act(() => { confirmBtn.click(); });
    expect(firstConfirm).toHaveBeenCalledTimes(1);

    // Target switches before the first confirm resolves.
    await show(
      <CheckpointRewindDialog
        open
        mid="m1"
        sid="s1"
        turn={4}
        changed={1}
        promptPreview="Second target"
        onConfirm={vi.fn(async () => {})}
        onClose={onClose}
      />,
    );

    await act(async () => { resolveFirst(); });
    await settle();
    expect(onClose).not.toHaveBeenCalled();
  });

  it("preserves confirm fencing and reopen invariants across seeded interleavings", async () => {
    type Deferred<T> = { promise: Promise<T>; resolve: (v: T) => void; reject: (e: unknown) => void };
    const defer = <T,>(): Deferred<T> => {
      let resolve!: (v: T) => void;
      let reject!: (e: unknown) => void;
      const promise = new Promise<T>((res, rej) => {
        resolve = res;
        reject = rej;
      });
      return { promise, resolve, reject };
    };

    type PendingPreview = { id: number; turn: number; signal?: AbortSignal; deferred: Deferred<CheckpointPreview | null>; settled: boolean };
    type PendingConfirm = { id: number; gen: number; deferred: Deferred<void>; settled: boolean };

    type RefState = {
      mounted: boolean;
      open: boolean;
      turn: number;
      confirmGen: number;
      running: boolean;
      previewReady: boolean;
      confirmCalls: number;
      closeCalls: number;
      pendingPreviews: PendingPreview[];
      pendingConfirms: PendingConfirm[];
      nextId: number;
      hostEl: HTMLDivElement;
      rootEl: Root;
      onConfirmFn: () => Promise<void>;
      onCloseFn: () => void;
    };

    type Action =
      | { kind: "confirm"; clicks: 1 | 2 }
      | { kind: "settle-preview"; id: number; outcome: "ready" | "null" | "error" }
      | { kind: "settle-confirm"; id: number; ok: boolean }
      | { kind: "switch-turn"; turn: number }
      | { kind: "toggle-open" }
      | { kind: "unmount-remount" };

    type Observed = {
      confirmCalls: number;
      expectedConfirmCalls: number;
      closeCalls: number;
      expectedCloseCalls: number;
    };

    const cov = {
      doubleConfirmSuppressed: 0,
      staleConfirmAfterSwitch: 0,
      staleConfirmAfterUnmount: 0,
      reopenAfterSuccess: 0,
      confirmErrorRecovered: 0,
      stalePreviewAborted: 0,
    };

    let activeState: RefState | null = null;

    const renderDlg = (s: RefState) => {
      act(() => {
        if (!s.mounted) {
          s.rootEl.render(null);
        } else {
          s.rootEl.render(
            <CheckpointRewindDialog
              open={s.open}
              mid="m1"
              sid="s1"
              turn={s.turn}
              changed={2}
              promptPreview={`Turn ${s.turn}`}
              onConfirm={s.onConfirmFn}
              onClose={s.onCloseFn}
            />,
          );
        }
      });
    };

    const model: AsyncMbtModel<RefState, Action, Observed> = {
      name: "checkpoint-rewind-dialog-fencing",
      initial: () => {
        mocks.loadCheckpointPreview.mockReset();
        const hostEl = document.createElement("div");
        document.body.append(hostEl);
        const rootEl = createRoot(hostEl);
        const confirmSpy = vi.fn();
        const closeSpy = vi.fn();

        const s: RefState & { _confirmSpy: typeof confirmSpy; _closeSpy: typeof closeSpy } = {
          mounted: true,
          open: true,
          turn: 1,
          confirmGen: 0,
          running: false,
          previewReady: false,
          confirmCalls: 0,
          closeCalls: 0,
          pendingPreviews: [],
          pendingConfirms: [],
          nextId: 0,
          hostEl,
          rootEl,
          _confirmSpy: confirmSpy,
          _closeSpy: closeSpy,
          onConfirmFn: () => {
            confirmSpy();
            const d = defer<void>();
            s.pendingConfirms.push({ id: ++s.nextId, gen: s.confirmGen, deferred: d, settled: false });
            return d.promise;
          },
          onCloseFn: () => {
            closeSpy();
          },
        };

        mocks.loadCheckpointPreview.mockImplementation((_m: string, _s: string, turn: number, signal?: AbortSignal) => {
          const d = defer<CheckpointPreview | null>();
          s.pendingPreviews.push({ id: ++s.nextId, turn, signal, deferred: d, settled: false });
          return d.promise;
        });

        activeState = s;
        renderDlg(s);
        return s;
      },
      actions: (s, rng) => {
        const list: Action[] = [];
        const openPreviews = s.pendingPreviews.filter((p) => !p.settled);
        const openConfirms = s.pendingConfirms.filter((c) => !c.settled);

        if (openPreviews.length > 0) {
          for (let i = 0; i < 5; i++) {
            const p = rng.pick(openPreviews);
            list.push({ kind: "settle-preview", id: p.id, outcome: rng.pick(["ready", "ready", "null", "error"] as const) });
          }
        }
        if (s.mounted && s.open && s.previewReady && openConfirms.length < 3) {
          list.push({ kind: "confirm", clicks: 1 }, { kind: "confirm", clicks: 2 }, { kind: "confirm", clicks: 2 });
        }
        if (openConfirms.length > 0) {
          for (let i = 0; i < 5; i++) {
            const c = rng.pick(openConfirms);
            list.push({ kind: "settle-confirm", id: c.id, ok: rng.bool(0.6) });
          }
        }
        if (s.mounted && s.open) {
          list.push({ kind: "switch-turn", turn: s.turn === 1 ? 2 : 1 });
        }
        list.push({ kind: "toggle-open" }, { kind: "unmount-remount" });
        return list;
      },
      step: async (s, action) => {
        const st = s as RefState & { _confirmSpy: ReturnType<typeof vi.fn>; _closeSpy: ReturnType<typeof vi.fn> };
        if (action.kind === "settle-preview") {
          const p = s.pendingPreviews.find((x) => x.id === action.id)!;
          p.settled = true;
          const aborted = Boolean(p.signal?.aborted);
          if (aborted) cov.stalePreviewAborted++;
          else s.previewReady = true;
          await act(async () => {
            if (action.outcome === "ready") p.deferred.resolve(samplePreview({ turn: p.turn }));
            else if (action.outcome === "null") p.deferred.resolve(null);
            else p.deferred.reject(new ApiError(502, "down", {}));
          });
        } else if (action.kind === "confirm") {
          const btn = document.querySelector<HTMLButtonElement>('[data-testid="checkpoint-rewind-confirm"]');
          if (btn && !btn.disabled) {
            if (!s.running) {
              s.confirmGen++;
              s.running = true;
              s.confirmCalls++;
              if (action.clicks === 2) cov.doubleConfirmSuppressed++;
            } else {
              cov.doubleConfirmSuppressed++;
            }
            act(() => {
              btn.click();
              if (action.clicks === 2) btn.click();
            });
          }
        } else if (action.kind === "settle-confirm") {
          const c = s.pendingConfirms.find((x) => x.id === action.id)!;
          c.settled = true;
          const isFresh = s.mounted && c.gen === s.confirmGen;
          if (!s.mounted) cov.staleConfirmAfterUnmount++;
          else if (c.gen !== s.confirmGen) cov.staleConfirmAfterSwitch++;
          if (isFresh) {
            s.running = false;
            if (action.ok) s.closeCalls++;
            else cov.confirmErrorRecovered++;
          }
          await act(async () => {
            if (action.ok) c.deferred.resolve();
            else c.deferred.reject(new Error("rewind failed"));
          });
        } else if (action.kind === "switch-turn") {
          s.turn = action.turn;
          s.confirmGen++;
          s.running = false;
          s.previewReady = false;
          renderDlg(s);
        } else if (action.kind === "toggle-open") {
          if (!s.mounted) {
            s.mounted = true;
            s.open = true;
          } else {
            if (!s.open && s.closeCalls > 0) cov.reopenAfterSuccess++;
            s.open = !s.open;
          }
          s.confirmGen++;
          s.running = false;
          if (s.open) s.previewReady = false;
          renderDlg(s);
        } else if (action.kind === "unmount-remount") {
          s.mounted = !s.mounted;
          s.confirmGen++;
          s.running = false;
          if (s.mounted && s.open) s.previewReady = false;
          renderDlg(s);
        }

        await act(async () => {
          for (let i = 0; i < 4; i++) await Promise.resolve();
        });

        return {
          state: s,
          observed: {
            confirmCalls: st._confirmSpy.mock.calls.length,
            expectedConfirmCalls: s.confirmCalls,
            closeCalls: st._closeSpy.mock.calls.length,
            expectedCloseCalls: s.closeCalls,
          },
        };
      },
      invariants: ({ observed }) => {
        const errs: string[] = [];
        if (observed.confirmCalls !== observed.expectedConfirmCalls) {
          errs.push(`onConfirm count mismatch: actual=${observed.confirmCalls} expected=${observed.expectedConfirmCalls}`);
        }
        if (observed.closeCalls !== observed.expectedCloseCalls) {
          errs.push(`onClose count mismatch: actual=${observed.closeCalls} expected=${observed.expectedCloseCalls}`);
        }
        return errs;
      },
    };

    for (let seed = 1; seed <= 50; seed++) {
      try {
        const res = await runMbtAsync(model, seed, { steps: 35 });
        if (!res.ok) {
          throw new Error(`seed=${seed} step=${res.violation?.stepIndex} action=${JSON.stringify(res.violation?.action)}: ${res.violation?.message}`);
        }
      } finally {
        const state = activeState as RefState | null;
        if (state) {
          await act(async () => {
            for (const p of state.pendingPreviews) if (!p.settled) { p.settled = true; p.deferred.resolve(null); }
            for (const c of state.pendingConfirms) if (!c.settled) { c.settled = true; c.deferred.resolve(); }
          });
          await act(async () => state.rootEl.unmount());
          state.hostEl.remove();
          activeState = null;
        }
      }
    }

    expect(cov.doubleConfirmSuppressed).toBeGreaterThan(0);
    expect(cov.staleConfirmAfterSwitch).toBeGreaterThan(0);
    expect(cov.staleConfirmAfterUnmount).toBeGreaterThan(0);
    expect(cov.reopenAfterSuccess).toBeGreaterThan(0);
    expect(cov.confirmErrorRecovered).toBeGreaterThan(0);
    expect(cov.stalePreviewAborted).toBeGreaterThan(0);
  });
});
