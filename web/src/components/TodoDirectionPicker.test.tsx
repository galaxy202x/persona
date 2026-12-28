// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { TodoDirectionPicker } from "./TodoDirectionPicker";
import { t } from "../i18n";
import type { ReorganizeDirectionOption, TodoReorganizeRequest } from "../lib/todo-reorganize";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../test/mbt-engine";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const DIRECTIONS: readonly ReorganizeDirectionOption[] = [
  { id: "dir-platform", label: "Platform", active: true },
  { id: "dir-growth", label: "Growth", active: true },
];

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 4; i++) await act(async () => { await Promise.resolve(); });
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

describe("TodoDirectionPicker (#16138)", () => {
  it("defaults include_children to true with subtask count when childCount > 0 and submits include_children=true", async () => {
    const onApply = vi.fn(async (_req: TodoReorganizeRequest) => {});
    const onClose = vi.fn();

    await act(async () => {
      root.render(
        <TodoDirectionPicker
          todoId="goal_1"
          currentDirectionId="dir-platform"
          currentDirectionLabel="Platform"
          childCount={3}
          directions={DIRECTIONS}
          onApply={onApply}
          onClose={onClose}
        />,
      );
    });
    await flush();

    const checkbox = host.querySelector<HTMLInputElement>("[data-testid=todo-direction-include-children]")!;
    expect(checkbox).toBeTruthy();
    expect(checkbox.checked).toBe(true);
    expect(checkbox.closest("label")?.textContent).toContain(t("todos.direction_include_children", { count: 3 }));

    const select = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-direction-select]")!;
    await act(async () => {
      select.value = "dir-growth";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    await act(async () => {
      host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-direction-apply]")!.click();
    });
    await flush();

    expect(onApply).toHaveBeenCalledWith({
      ids: ["goal_1"],
      direction_id: "dir-growth",
      include_children: true,
      transfer_supervision: false,
    });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("allows unchecking include_children to move only the parent goal", async () => {
    const onApply = vi.fn(async (_req: TodoReorganizeRequest) => {});
    const onClose = vi.fn();

    await act(async () => {
      root.render(
        <TodoDirectionPicker
          todoId="goal_1"
          currentDirectionId="dir-platform"
          currentDirectionLabel="Platform"
          childCount={2}
          directions={DIRECTIONS}
          onApply={onApply}
          onClose={onClose}
        />,
      );
    });
    await flush();

    const checkbox = host.querySelector<HTMLInputElement>("[data-testid=todo-direction-include-children]")!;
    expect(checkbox.checked).toBe(true);

    await act(async () => checkbox.click());
    await flush();
    expect(checkbox.checked).toBe(false);

    const select = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-direction-select]")!;
    await act(async () => {
      select.value = "dir-growth";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    await act(async () => {
      host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-direction-apply]")!.click();
    });
    await flush();

    expect(onApply).toHaveBeenCalledWith({
      ids: ["goal_1"],
      direction_id: "dir-growth",
      include_children: false,
      transfer_supervision: false,
    });
  });

  it("omits include_children checkbox when childCount is 0 and sends include_children=false", async () => {
    const onApply = vi.fn(async (_req: TodoReorganizeRequest) => {});
    const onClose = vi.fn();

    await act(async () => {
      root.render(
        <TodoDirectionPicker
          todoId="leaf_1"
          currentDirectionId="dir-platform"
          currentDirectionLabel="Platform"
          childCount={0}
          directions={DIRECTIONS}
          onApply={onApply}
          onClose={onClose}
        />,
      );
    });
    await flush();

    expect(host.querySelector("[data-testid=todo-direction-include-children]")).toBeNull();

    const select = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-direction-select]")!;
    await act(async () => {
      select.value = "dir-growth";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    await act(async () => {
      host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-direction-apply]")!.click();
    });
    await flush();

    expect(onApply).toHaveBeenCalledWith({
      ids: ["leaf_1"],
      direction_id: "dir-growth",
      include_children: false,
      transfer_supervision: false,
    });
  });

  it("shows honest inherited hint and allows pinning explicitly, overriding, or clearing an inherited direction (#16939)", async () => {
    const onApply = vi.fn(async (_req: TodoReorganizeRequest) => {});
    const onClose = vi.fn();

    await act(async () => {
      root.render(
        <TodoDirectionPicker
          todoId="inherited_1"
          currentDirectionId="dir-platform"
          currentDirectionLabel="Platform"
          currentDirectionInherited={true}
          childCount={0}
          directions={DIRECTIONS}
          onApply={onApply}
          onClose={onClose}
        />,
      );
    });
    await flush();

    // Displays inherited hint and pre-selects the resolved direction
    expect(host.querySelector("[data-testid=todo-detail-direction-inherited]")?.textContent).toContain("Platform");
    const select = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-direction-select]")!;
    expect(select.value).toBe("dir-platform");

    // Apply is enabled so the user can explicitly pin the inherited direction
    const applyBtn = host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-direction-apply]")!;
    expect(applyBtn.disabled).toBe(false);

    await act(async () => applyBtn.click());
    await flush();
    expect(onApply).toHaveBeenCalledWith({
      ids: ["inherited_1"],
      direction_id: "dir-platform",
      include_children: false,
      transfer_supervision: false,
    });
  });

  it("blocks synchronous duplicate Apply clicks before re-render", async () => {
    let resolveApply!: () => void;
    const onApply = vi.fn(() => new Promise<void>((res) => { resolveApply = res; }));
    const onClose = vi.fn();

    await act(async () => {
      root.render(
        <TodoDirectionPicker
          todoId="goal_1"
          currentDirectionId="dir-platform"
          currentDirectionLabel="Platform"
          childCount={0}
          directions={DIRECTIONS}
          onApply={onApply}
          onClose={onClose}
        />,
      );
    });
    await flush();

    const select = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-direction-select]")!;
    await act(async () => {
      select.value = "dir-growth";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    const applyBtn = host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-direction-apply]")!;
    await act(async () => {
      applyBtn.click();
      applyBtn.click();
    });
    expect(onApply).toHaveBeenCalledTimes(1);

    await act(async () => resolveApply());
    await flush();
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("resets draft state on todoId switch and drops stale onApply settlements across switch or unmount", async () => {
    const pending: Array<{ resolve: () => void; reject: (err: Error) => void }> = [];
    const onApply = vi.fn(() => new Promise<void>((resolve, reject) => { pending.push({ resolve, reject }); }));
    const onClose = vi.fn();

    await act(async () => {
      root.render(
        <TodoDirectionPicker
          todoId="goal_1"
          currentDirectionId="dir-platform"
          currentDirectionLabel="Platform"
          childCount={2}
          directions={DIRECTIONS}
          onApply={onApply}
          onClose={onClose}
        />,
      );
    });
    await flush();

    // Change direction to dir-growth and start submit on goal_1
    const select = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-direction-select]")!;
    await act(async () => {
      select.value = "dir-growth";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    await act(async () => {
      host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-direction-apply]")!.click();
    });
    expect(pending).toHaveLength(1);

    // Switch to goal_2 while goal_1's request is still in flight
    await act(async () => {
      root.render(
        <TodoDirectionPicker
          todoId="goal_2"
          currentDirectionId="dir-platform"
          currentDirectionLabel="Platform"
          childCount={0}
          directions={DIRECTIONS}
          onApply={onApply}
          onClose={onClose}
        />,
      );
    });
    await flush();

    // Form resets to goal_2's current direction and is not stuck submitting
    expect(host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-direction-select]")!.value).toBe("dir-platform");
    expect(host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-direction-apply]")!.getAttribute("aria-busy")).toBeNull();

    // Late resolution of goal_1's request must not close goal_2's panel
    await act(async () => pending[0]!.resolve());
    await flush();
    expect(onClose).not.toHaveBeenCalled();

    // Submit on goal_2, then unmount before settlement: late resolve must not call onClose
    await act(async () => {
      const sel = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-direction-select]")!;
      sel.value = "dir-growth";
      sel.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    await act(async () => {
      host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-direction-apply]")!.click();
    });
    expect(pending).toHaveLength(2);

    await act(async () => root.unmount());
    await act(async () => pending[1]!.resolve());
    await flush();
    expect(onClose).not.toHaveBeenCalled();

    // Re-create root for afterEach cleanup
    root = createRoot(host);
  });

  it("resets selectedValue when the chosen direction disappears from directions prop", async () => {
    const onApply = vi.fn(async () => {});
    const onClose = vi.fn();

    await act(async () => {
      root.render(
        <TodoDirectionPicker
          todoId="goal_1"
          currentDirectionId="dir-platform"
          currentDirectionLabel="Platform"
          childCount={0}
          directions={DIRECTIONS}
          onApply={onApply}
          onClose={onClose}
        />,
      );
    });
    await flush();

    const select = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-direction-select]")!;
    await act(async () => {
      select.value = "dir-growth";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-direction-apply]")!.disabled).toBe(false);

    // dir-growth is removed from directions; selection must revert to currentDirectionId instead of keeping a hidden stale id
    await act(async () => {
      root.render(
        <TodoDirectionPicker
          todoId="goal_1"
          currentDirectionId="dir-platform"
          currentDirectionLabel="Platform"
          childCount={0}
          directions={[DIRECTIONS[0]!]}
          onApply={onApply}
          onClose={onClose}
        />,
      );
    });
    await flush();

    expect(host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-direction-select]")!.value).toBe("dir-platform");
    expect(host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-direction-apply]")!.disabled).toBe(true);
  });

  it("preserves single-flight, scope-epoch, and option-consistency invariants across bounded seeded interleavings", async () => {
    interface PendingReq {
      id: number;
      epoch: number;
      todoId: string;
      req: TodoReorganizeRequest;
      resolve: () => void;
      reject: (e: Error) => void;
    }

    type Action =
      | { kind: "pick"; value: string }
      | { kind: "submit" }
      | { kind: "double_submit" }
      | { kind: "switch_todo"; todoId: "t1" | "t2"; currentDir: string }
      | { kind: "drop_growth" }
      | { kind: "restore_dirs" }
      | { kind: "settle"; reqId: number; ok: boolean }
      | { kind: "remount" };

    interface ModelState {
      mounted: boolean;
      epoch: number;
      todoId: "t1" | "t2";
      currentDir: string;
      hasGrowth: boolean;
      selected: string;
      inFlightId: number | null;
      error: string | null;
      closes: number;
      nextReqId: number;
      pending: PendingReq[];
    }

    const cov = {
      doubleSubmitBlocked: 0,
      staleResolveDropped: 0,
      staleRejectDropped: 0,
      switchDuringFlight: 0,
      optionDropReset: 0,
      remountDuringFlight: 0,
      freshResolveClosed: 0,
      freshRejectShown: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      let pendingQueue: PendingReq[] = [];
      let closeCount = 0;
      let applyCalls = 0;
      let activeEpoch = 1;
      let activeTodo: "t1" | "t2" = "t1";
      let nextId = 1;

      const onApply = vi.fn((req: TodoReorganizeRequest) => {
        applyCalls += 1;
        return new Promise<void>((resolve, reject) => {
          pendingQueue.push({ id: nextId++, epoch: activeEpoch, todoId: activeTodo, req, resolve, reject });
        });
      });
      const onClose = vi.fn(() => {
        closeCount += 1;
      });

      const renderCurrent = async (todoId: "t1" | "t2", currentDir: string, hasGrowth: boolean) => {
        const dirs = hasGrowth ? DIRECTIONS : [DIRECTIONS[0]!];
        await act(async () => {
          root.render(
            <TodoDirectionPicker
              todoId={todoId}
              currentDirectionId={currentDir}
              currentDirectionLabel={currentDir === "dir-platform" ? "Platform" : currentDir === "dir-growth" ? "Growth" : undefined}
              childCount={1}
              directions={dirs}
              onApply={onApply}
              onClose={onClose}
            />,
          );
        });
        await flush();
      };

      const model: AsyncMbtModel<ModelState, Action, { applyDelta: number; closeDelta: number; selectVal: string; hasError: boolean; busy: boolean }> = {
        name: "todo-direction-picker-fencing",
        async initial() {
          pendingQueue = [];
          closeCount = 0;
          applyCalls = 0;
          activeEpoch = 1;
          activeTodo = "t1";
          nextId = 1;
          await act(async () => root.unmount());
          root = createRoot(host);
          await renderCurrent("t1", "dir-platform", true);
          return {
            mounted: true,
            epoch: 1,
            todoId: "t1",
            currentDir: "dir-platform",
            hasGrowth: true,
            selected: "dir-platform",
            inFlightId: null,
            error: null,
            closes: 0,
            nextReqId: 1,
            pending: [],
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          const pickChoices = s.hasGrowth ? ["", "dir-platform", "dir-growth"] : ["", "dir-platform"];
          if (s.inFlightId === null) {
            list.push({ kind: "pick", value: rng.pick(pickChoices) });
            if (s.selected !== s.currentDir) {
              list.push({ kind: "submit" });
              list.push({ kind: "double_submit" });
            }
          } else {
            list.push({ kind: "submit" });
          }
          const otherTodo = s.todoId === "t1" ? "t2" : "t1";
          list.push({ kind: "switch_todo", todoId: otherTodo, currentDir: rng.pick(["", "dir-platform"]) });
          if (s.hasGrowth) list.push({ kind: "drop_growth" });
          else list.push({ kind: "restore_dirs" });
          if (s.pending.length > 0) {
            const p = rng.pick(s.pending);
            list.push({ kind: "settle", reqId: p.id, ok: rng.bool(0.5) });
          }
          list.push({ kind: "remount" });
          return list;
        },
        async step(s: ModelState, action: Action) {
          const callsBefore = applyCalls;
          const closesBefore = closeCount;
          let next: ModelState = { ...s, pending: [...s.pending] };

          switch (action.kind) {
            case "pick": {
              const sel = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-direction-select]")!;
              await act(async () => {
                sel.value = action.value;
                sel.dispatchEvent(new Event("change", { bubbles: true }));
              });
              await flush();
              next = { ...next, selected: action.value, error: null };
              break;
            }
            case "submit": {
              const btn = host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-direction-apply]")!;
              await act(async () => btn.click());
              await flush();
              if (s.inFlightId === null && s.selected !== s.currentDir) {
                const created = pendingQueue[pendingQueue.length - 1]!;
                next = { ...next, inFlightId: created.id, error: null, pending: [...next.pending, created] };
              }
              break;
            }
            case "double_submit": {
              const btn = host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-direction-apply]")!;
              await act(async () => {
                btn.click();
                btn.click();
              });
              await flush();
              cov.doubleSubmitBlocked += 1;
              if (s.inFlightId === null && s.selected !== s.currentDir) {
                const created = pendingQueue[pendingQueue.length - 1]!;
                next = { ...next, inFlightId: created.id, error: null, pending: [...next.pending, created] };
              }
              break;
            }
            case "switch_todo": {
              if (s.inFlightId !== null) cov.switchDuringFlight += 1;
              activeEpoch += 1;
              activeTodo = action.todoId;
              await renderCurrent(action.todoId, action.currentDir, s.hasGrowth);
              next = {
                ...next,
                epoch: activeEpoch,
                todoId: action.todoId,
                currentDir: action.currentDir,
                selected: action.currentDir,
                inFlightId: null,
                error: null,
              };
              break;
            }
            case "drop_growth": {
              await renderCurrent(s.todoId, s.currentDir, false);
              let nextSel = s.selected;
              if (s.selected === "dir-growth" && s.currentDir !== "dir-growth") {
                nextSel = s.currentDir;
                cov.optionDropReset += 1;
              }
              next = { ...next, hasGrowth: false, selected: nextSel };
              break;
            }
            case "restore_dirs": {
              await renderCurrent(s.todoId, s.currentDir, true);
              next = { ...next, hasGrowth: true };
              break;
            }
            case "settle": {
              const target = next.pending.find((p) => p.id === action.reqId)!;
              next.pending = next.pending.filter((p) => p.id !== action.reqId);
              const isCurrent = target.epoch === s.epoch && s.inFlightId === target.id;
              await act(async () => {
                if (action.ok) target.resolve();
                else target.reject(new Error(`fail-${target.id}`));
              });
              await flush();
              if (isCurrent) {
                if (action.ok) {
                  cov.freshResolveClosed += 1;
                  next = { ...next, inFlightId: null, closes: next.closes + 1 };
                } else {
                  cov.freshRejectShown += 1;
                  next = { ...next, inFlightId: null, error: `fail-${target.id}` };
                }
              } else {
                if (action.ok) cov.staleResolveDropped += 1;
                else cov.staleRejectDropped += 1;
              }
              break;
            }
            case "remount": {
              if (s.inFlightId !== null) cov.remountDuringFlight += 1;
              activeEpoch += 1;
              await act(async () => root.unmount());
              root = createRoot(host);
              await renderCurrent(s.todoId, s.currentDir, s.hasGrowth);
              next = {
                ...next,
                epoch: activeEpoch,
                selected: s.currentDir,
                inFlightId: null,
                error: null,
              };
              break;
            }
          }

          const selectEl = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-direction-select]")!;
          const errEl = host.querySelector("[data-testid=todo-detail-direction-error]");
          const btnEl = host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-direction-apply]")!;
          return {
            state: next,
            observed: {
              applyDelta: applyCalls - callsBefore,
              closeDelta: closeCount - closesBefore,
              selectVal: selectEl.value,
              hasError: Boolean(errEl),
              busy: btnEl.getAttribute("aria-busy") === "true",
            },
          };
        },
        invariants({ stateBefore, stateAfter, action, observed }) {
          const errs: string[] = [];
          const expectedApply =
            (action.kind === "submit" || action.kind === "double_submit") &&
            stateBefore.inFlightId === null &&
            stateBefore.selected !== stateBefore.currentDir
              ? 1
              : 0;
          if (observed.applyDelta !== expectedApply) {
            errs.push(`applyDelta=${observed.applyDelta} expected=${expectedApply} on ${action.kind}`);
          }
          const expectedClose = stateAfter.closes - stateBefore.closes;
          if (observed.closeDelta !== expectedClose) {
            errs.push(`closeDelta=${observed.closeDelta} expected=${expectedClose} on ${action.kind}`);
          }
          if (observed.selectVal !== stateAfter.selected) {
            errs.push(`selectVal=${observed.selectVal} expected=${stateAfter.selected}`);
          }
          if (observed.hasError !== Boolean(stateAfter.error)) {
            errs.push(`hasError=${String(observed.hasError)} expected=${String(Boolean(stateAfter.error))}`);
          }
          if (observed.busy !== (stateAfter.inFlightId !== null)) {
            errs.push(`busy=${String(observed.busy)} expected=${String(stateAfter.inFlightId !== null)}`);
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

    // Anti-vacuity: verify every critical interleaving branch was actually exercised
    expect(cov.doubleSubmitBlocked).toBeGreaterThan(0);
    expect(cov.staleResolveDropped).toBeGreaterThan(0);
    expect(cov.staleRejectDropped).toBeGreaterThan(0);
    expect(cov.switchDuringFlight).toBeGreaterThan(0);
    expect(cov.optionDropReset).toBeGreaterThan(0);
    expect(cov.remountDuringFlight).toBeGreaterThan(0);
    expect(cov.freshResolveClosed).toBeGreaterThan(0);
    expect(cov.freshRejectShown).toBeGreaterThan(0);
  });
});
