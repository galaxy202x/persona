// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ReorganizeDirectionOption, TodoReorganizeRequest } from "../lib/todo-reorganize";
import type { Todo } from "../lib/todos";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../test/mbt-engine";
import { BatchReorganizeBar } from "./BatchReorganizeBar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const makeTodo = (id: string, title: string): Todo => ({
  id,
  title,
  created_at: "2026-11-24T10:00:00.000Z",
  updated_at: "2026-11-24T10:00:00.000Z",
});

const TODOS: readonly Todo[] = [
  makeTodo("t1", "Task 1"),
  makeTodo("t2", "Task 2"),
  makeTodo("p1", "Parent 1"),
];

const DIRECTIONS: readonly ReorganizeDirectionOption[] = [
  { id: "dir-a", label: "Alpha", active: true },
  { id: "dir-b", label: "Beta", active: true },
];

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 4; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
});

describe("BatchReorganizeBar concurrency and stale-target fencing", () => {
  it("blocks synchronous double-click on Apply before parent sets submitting=true", async () => {
    let resolveApply!: (ok: boolean) => void;
    const onApply = vi.fn(() => new Promise<boolean>((resolve) => { resolveApply = resolve; }));

    await act(async () => {
      root.render(
        <BatchReorganizeBar
          todos={TODOS}
          visibleIds={["t1", "t2"]}
          selectedIds={new Set(["t1"])}
          directions={DIRECTIONS}
          submitting={false}
          error={null}
          feedback={null}
          onSelectAll={() => {}}
          onClearSelection={() => {}}
          onApply={onApply}
          onExit={() => {}}
        />,
      );
    });
    await flush();

    const dirSelect = host.querySelector<HTMLSelectElement>("[data-testid=reorganize-direction]")!;
    await act(async () => {
      dirSelect.value = "dir-a";
      dirSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    const applyBtn = host.querySelector<HTMLButtonElement>("[data-testid=reorganize-apply]")!;
    await act(async () => {
      applyBtn.click();
      applyBtn.click();
    });
    expect(onApply).toHaveBeenCalledTimes(1);

    await act(async () => resolveApply(true));
    await flush();
    expect(host.querySelector<HTMLSelectElement>("[data-testid=reorganize-direction]")!.value).toBe("__keep__");
  });

  it("resets direction target to keep when the selected direction is removed from directions prop", async () => {
    const onApply = vi.fn(async () => true);

    await act(async () => {
      root.render(
        <BatchReorganizeBar
          todos={TODOS}
          visibleIds={["t1", "t2"]}
          selectedIds={new Set(["t1"])}
          directions={DIRECTIONS}
          submitting={false}
          error={null}
          feedback={null}
          onSelectAll={() => {}}
          onClearSelection={() => {}}
          onApply={onApply}
          onExit={() => {}}
        />,
      );
    });
    await flush();

    const dirSelect = host.querySelector<HTMLSelectElement>("[data-testid=reorganize-direction]")!;
    await act(async () => {
      dirSelect.value = "dir-b";
      dirSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(host.querySelector<HTMLButtonElement>("[data-testid=reorganize-apply]")!.disabled).toBe(false);

    // dir-b is removed from directions; direction state must reset to keep so Apply disables and cannot submit stale id
    await act(async () => {
      root.render(
        <BatchReorganizeBar
          todos={TODOS}
          visibleIds={["t1", "t2"]}
          selectedIds={new Set(["t1"])}
          directions={[DIRECTIONS[0]!]}
          submitting={false}
          error={null}
          feedback={null}
          onSelectAll={() => {}}
          onClearSelection={() => {}}
          onApply={onApply}
          onExit={() => {}}
        />,
      );
    });
    await flush();

    expect(host.querySelector<HTMLSelectElement>("[data-testid=reorganize-direction]")!.value).toBe("__keep__");
    expect(host.querySelector<HTMLButtonElement>("[data-testid=reorganize-apply]")!.disabled).toBe(true);
  });

  it("recovers lock after a rejected onApply and does not wipe edits when stale apply settles after unmount", async () => {
    let rejectFirst!: (err: Error) => void;
    let resolveSecond!: (ok: boolean) => void;
    let call = 0;
    const onApply = vi.fn(() => {
      call += 1;
      if (call === 1) return new Promise<boolean>((_, rej) => { rejectFirst = rej; });
      return new Promise<boolean>((res) => { resolveSecond = res; });
    });

    await act(async () => {
      root.render(
        <BatchReorganizeBar
          todos={TODOS}
          visibleIds={["t1", "t2"]}
          selectedIds={new Set(["t1"])}
          directions={DIRECTIONS}
          submitting={false}
          error={null}
          feedback={null}
          onSelectAll={() => {}}
          onClearSelection={() => {}}
          onApply={onApply}
          onExit={() => {}}
        />,
      );
    });
    await flush();

    const dirSelect = host.querySelector<HTMLSelectElement>("[data-testid=reorganize-direction]")!;
    await act(async () => {
      dirSelect.value = "dir-a";
      dirSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    const applyBtn = host.querySelector<HTMLButtonElement>("[data-testid=reorganize-apply]")!;
    await act(async () => applyBtn.click());
    expect(onApply).toHaveBeenCalledTimes(1);

    // Rejecting onApply must release the lock cleanly without unhandled rejection so retry works
    await act(async () => rejectFirst(new Error("network down")));
    await flush();

    await act(async () => applyBtn.click());
    expect(onApply).toHaveBeenCalledTimes(2);

    // Unmount before second resolves; settling after unmount must not throw
    await act(async () => root.unmount());
    await act(async () => resolveSecond(true));
    await flush();

    root = createRoot(host);
  });

  it("preserves single-flight, target-validity, and reset invariants across bounded seeded interleavings", async () => {
    interface PendingApply {
      id: number;
      mountEpoch: number;
      req: TodoReorganizeRequest;
      resolve: (ok: boolean) => void;
      reject: (err: Error) => void;
    }

    type Action =
      | { kind: "pick_dir"; value: string }
      | { kind: "pick_parent"; value: string }
      | { kind: "submit" }
      | { kind: "double_submit" }
      | { kind: "toggle_dir_b" }
      | { kind: "toggle_select_p1" }
      | { kind: "settle"; reqId: number; outcome: "ok" | "false" | "reject" }
      | { kind: "remount" };

    interface ModelState {
      mountEpoch: number;
      hasDirB: boolean;
      selectedP1: boolean;
      partOf: string;
      direction: string;
      inFlightId: number | null;
      pending: PendingApply[];
    }

    const cov = {
      doubleSubmitBlocked: 0,
      dirDropReset: 0,
      parentDropReset: 0,
      settleOkReset: 0,
      settleFalseKept: 0,
      settleRejectRecovered: 0,
      staleSettleAfterRemount: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      let pendingQueue: PendingApply[] = [];
      let applyCalls = 0;
      let mountEpoch = 1;
      let nextId = 1;

      const onApply = vi.fn((req: TodoReorganizeRequest) => {
        applyCalls += 1;
        return new Promise<boolean>((resolve, reject) => {
          pendingQueue.push({ id: nextId++, mountEpoch, req, resolve, reject });
        });
      });

      const renderCurrent = async (hasDirB: boolean, selectedP1: boolean) => {
        const dirs = hasDirB ? DIRECTIONS : [DIRECTIONS[0]!];
        const selected = selectedP1 ? new Set(["t1", "p1"]) : new Set(["t1"]);
        await act(async () => {
          root.render(
            <BatchReorganizeBar
              todos={TODOS}
              visibleIds={["t1", "t2", "p1"]}
              selectedIds={selected}
              directions={dirs}
              submitting={false}
              error={null}
              feedback={null}
              onSelectAll={() => {}}
              onClearSelection={() => {}}
              onApply={onApply}
              onExit={() => {}}
            />,
          );
        });
        await flush();
      };

      const hasChange = (s: Pick<ModelState, "partOf" | "direction">) =>
        s.partOf !== "__keep__" || s.direction !== "__keep__";

      const model: AsyncMbtModel<
        ModelState,
        Action,
        { applyDelta: number; partVal: string; dirVal: string; busy: boolean; applyDisabled: boolean }
      > = {
        name: "batch-reorganize-bar-fencing",
        async initial() {
          pendingQueue = [];
          applyCalls = 0;
          mountEpoch = 1;
          nextId = 1;
          await act(async () => root.unmount());
          root = createRoot(host);
          await renderCurrent(true, false);
          return {
            mountEpoch: 1,
            hasDirB: true,
            selectedP1: false,
            partOf: "__keep__",
            direction: "__keep__",
            inFlightId: null,
            pending: [],
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          if (s.inFlightId === null) {
            const dirChoices = s.hasDirB ? ["__keep__", "__clear__", "dir-a", "dir-b"] : ["__keep__", "__clear__", "dir-a"];
            const parentChoices = s.selectedP1 ? ["__keep__", "__clear__"] : ["__keep__", "__clear__", "p1"];
            list.push({ kind: "pick_dir", value: rng.pick(dirChoices) });
            list.push({ kind: "pick_parent", value: rng.pick(parentChoices) });
            if (hasChange(s)) {
              list.push({ kind: "submit" });
              list.push({ kind: "double_submit" });
            }
          } else {
            list.push({ kind: "submit" });
          }
          list.push({ kind: "toggle_dir_b" });
          list.push({ kind: "toggle_select_p1" });
          if (s.pending.length > 0) {
            const p = rng.pick(s.pending);
            list.push({ kind: "settle", reqId: p.id, outcome: rng.pick(["ok", "false", "reject"] as const) });
          }
          list.push({ kind: "remount" });
          return list;
        },
        async step(s: ModelState, action: Action) {
          const callsBefore = applyCalls;
          let next: ModelState = { ...s, pending: [...s.pending] };

          switch (action.kind) {
            case "pick_dir": {
              const sel = host.querySelector<HTMLSelectElement>("[data-testid=reorganize-direction]")!;
              await act(async () => {
                sel.value = action.value;
                sel.dispatchEvent(new Event("change", { bubbles: true }));
              });
              await flush();
              next = { ...next, direction: action.value };
              break;
            }
            case "pick_parent": {
              const sel = host.querySelector<HTMLSelectElement>("[data-testid=reorganize-part-of]")!;
              await act(async () => {
                sel.value = action.value;
                sel.dispatchEvent(new Event("change", { bubbles: true }));
              });
              await flush();
              next = { ...next, partOf: action.value };
              break;
            }
            case "submit": {
              const btn = host.querySelector<HTMLButtonElement>("[data-testid=reorganize-apply]")!;
              await act(async () => btn.click());
              await flush();
              if (s.inFlightId === null && hasChange(s)) {
                const created = pendingQueue[pendingQueue.length - 1]!;
                next = { ...next, inFlightId: created.id, pending: [...next.pending, created] };
              }
              break;
            }
            case "double_submit": {
              const btn = host.querySelector<HTMLButtonElement>("[data-testid=reorganize-apply]")!;
              await act(async () => {
                btn.click();
                btn.click();
              });
              await flush();
              cov.doubleSubmitBlocked += 1;
              if (s.inFlightId === null && hasChange(s)) {
                const created = pendingQueue[pendingQueue.length - 1]!;
                next = { ...next, inFlightId: created.id, pending: [...next.pending, created] };
              }
              break;
            }
            case "toggle_dir_b": {
              const nextHas = !s.hasDirB;
              await renderCurrent(nextHas, s.selectedP1);
              let nextDir = s.direction;
              if (!nextHas && s.direction === "dir-b") {
                nextDir = "__keep__";
                cov.dirDropReset += 1;
              }
              next = { ...next, hasDirB: nextHas, direction: nextDir };
              break;
            }
            case "toggle_select_p1": {
              const nextSel = !s.selectedP1;
              await renderCurrent(s.hasDirB, nextSel);
              let nextParent = s.partOf;
              if (nextSel && s.partOf === "p1") {
                nextParent = "__keep__";
                cov.parentDropReset += 1;
              }
              next = { ...next, selectedP1: nextSel, partOf: nextParent };
              break;
            }
            case "settle": {
              const target = next.pending.find((p) => p.id === action.reqId)!;
              next.pending = next.pending.filter((p) => p.id !== action.reqId);
              const isCurrent = target.mountEpoch === s.mountEpoch && s.inFlightId === target.id;
              await act(async () => {
                if (action.outcome === "ok") target.resolve(true);
                else if (action.outcome === "false") target.resolve(false);
                else target.reject(new Error(`err-${target.id}`));
              });
              await flush();
              if (isCurrent) {
                if (action.outcome === "ok") {
                  cov.settleOkReset += 1;
                  next = { ...next, inFlightId: null, partOf: "__keep__", direction: "__keep__" };
                } else if (action.outcome === "false") {
                  cov.settleFalseKept += 1;
                  next = { ...next, inFlightId: null };
                } else {
                  cov.settleRejectRecovered += 1;
                  next = { ...next, inFlightId: null };
                }
              } else {
                cov.staleSettleAfterRemount += 1;
              }
              break;
            }
            case "remount": {
              mountEpoch += 1;
              await act(async () => root.unmount());
              root = createRoot(host);
              await renderCurrent(s.hasDirB, s.selectedP1);
              next = {
                ...next,
                mountEpoch,
                partOf: "__keep__",
                direction: "__keep__",
                inFlightId: null,
              };
              break;
            }
          }

          const partSel = host.querySelector<HTMLSelectElement>("[data-testid=reorganize-part-of]")!;
          const dirSel = host.querySelector<HTMLSelectElement>("[data-testid=reorganize-direction]")!;
          const btn = host.querySelector<HTMLButtonElement>("[data-testid=reorganize-apply]")!;
          return {
            state: next,
            observed: {
              applyDelta: applyCalls - callsBefore,
              partVal: partSel.value,
              dirVal: dirSel.value,
              busy: btn.getAttribute("aria-busy") === "true",
              applyDisabled: btn.disabled,
            },
          };
        },
        invariants({ stateBefore, stateAfter, action, observed }) {
          const errs: string[] = [];
          const expectedApply =
            (action.kind === "submit" || action.kind === "double_submit") &&
            stateBefore.inFlightId === null &&
            hasChange(stateBefore)
              ? 1
              : 0;
          if (observed.applyDelta !== expectedApply) {
            errs.push(`applyDelta=${observed.applyDelta} expected=${expectedApply} on ${action.kind}`);
          }
          if (observed.partVal !== stateAfter.partOf) {
            errs.push(`partVal=${observed.partVal} expected=${stateAfter.partOf}`);
          }
          if (observed.dirVal !== stateAfter.direction) {
            errs.push(`dirVal=${observed.dirVal} expected=${stateAfter.direction}`);
          }
          const expectedBusy = stateAfter.inFlightId !== null;
          if (observed.busy !== expectedBusy) {
            errs.push(`busy=${String(observed.busy)} expected=${String(expectedBusy)}`);
          }
          const expectedDisabled = expectedBusy || !hasChange(stateAfter);
          if (observed.applyDisabled !== expectedDisabled) {
            errs.push(`applyDisabled=${String(observed.applyDisabled)} expected=${String(expectedDisabled)}`);
          }
          return errs;
        },
      };

      const res = await runMbtAsync(model, seed, { steps });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
    };

    for (let seed = 1; seed <= 25; seed++) {
      await runSeed(seed, 30);
    }

    expect(cov.doubleSubmitBlocked).toBeGreaterThan(0);
    expect(cov.dirDropReset).toBeGreaterThan(0);
    expect(cov.parentDropReset).toBeGreaterThan(0);
    expect(cov.settleOkReset).toBeGreaterThan(0);
    expect(cov.settleFalseKept).toBeGreaterThan(0);
    expect(cov.settleRejectRecovered).toBeGreaterThan(0);
    expect(cov.staleSettleAfterRemount).toBeGreaterThan(0);
  });
});
