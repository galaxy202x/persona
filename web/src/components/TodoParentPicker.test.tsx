// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Todo } from "../lib/todos";
import type { TodoReorganizeRequest } from "../lib/todo-reorganize";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../test/mbt-engine";
import { TodoParentPicker } from "./TodoParentPicker";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const makeTodo = (id: string, title: string, extra: Partial<Todo> = {}): Todo => ({
  id,
  title,
  created_at: "2026-11-24T10:00:00.000Z",
  updated_at: "2026-11-24T10:00:00.000Z",
  ...extra,
});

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

describe("TodoParentPicker (#16100)", () => {
  const todos: Todo[] = [
    makeTodo("goal_a", "Goal A"),
    makeTodo("goal_b", "Goal B"),
    makeTodo("child_of_a", "Child of A", { part_of: "goal_a" }),
    makeTodo("grandchild_of_a", "Grandchild of A", { part_of: "child_of_a" }),
    makeTodo("done_goal", "Done Goal", { done_at: "2026-11-24T11:00:00.000Z" }),
  ];

  it("lists only eligible top-level open parents, excluding self, descendants, nested children, and done items", async () => {
    const onApply = vi.fn(async () => {});
    const onClose = vi.fn();

    await act(async () => {
      root.render(
        <TodoParentPicker
          todoId="goal_a"
          todos={todos}
          onApply={onApply}
          onClose={onClose}
        />,
      );
    });
    await flush();

    const select = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-parent-select]")!;
    const values = [...select.options].map((o) => o.value);
    expect(values).toEqual(["", "goal_b"]);
    // Already top-level: promote button is omitted and Apply is disabled until changed
    expect(host.querySelector("[data-testid=todo-detail-parent-promote]")).toBeNull();
    expect(host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-parent-apply]")?.disabled).toBe(true);
  });

  it("re-parents a todo via POST /api/v1/todos/reorganize payload with transfer_supervision=false", async () => {
    const onApply = vi.fn(async () => {});
    const onClose = vi.fn();

    await act(async () => {
      root.render(
        <TodoParentPicker
          todoId="goal_a"
          todos={todos}
          onApply={onApply}
          onClose={onClose}
        />,
      );
    });
    await flush();

    const select = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-parent-select]")!;
    await act(async () => {
      select.value = "goal_b";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    const applyBtn = host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-parent-apply]")!;
    expect(applyBtn.disabled).toBe(false);
    await act(async () => applyBtn.click());
    await flush();

    expect(onApply).toHaveBeenCalledWith({
      ids: ["goal_a"],
      part_of: "goal_b",
      include_children: false,
      transfer_supervision: false,
    });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("promotes a nested child to top-level in one click by sending empty part_of", async () => {
    const onApply = vi.fn(async () => {});
    const onClose = vi.fn();

    await act(async () => {
      root.render(
        <TodoParentPicker
          todoId="child_of_a"
          currentParentId="goal_a"
          currentParentTitle="Goal A"
          todos={todos}
          onApply={onApply}
          onClose={onClose}
        />,
      );
    });
    await flush();

    const promoteBtn = host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-parent-promote]")!;
    expect(promoteBtn).toBeTruthy();
    await act(async () => promoteBtn.click());
    await flush();

    expect(onApply).toHaveBeenCalledWith({
      ids: ["child_of_a"],
      part_of: "",
      include_children: false,
      transfer_supervision: false,
    });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("shows an inline error and stays open when onApply rejects", async () => {
    const onApply = vi.fn(async () => {
      throw new Error("parent cycle rejected");
    });
    const onClose = vi.fn();

    await act(async () => {
      root.render(
        <TodoParentPicker
          todoId="child_of_a"
          currentParentId="goal_a"
          currentParentTitle="Goal A"
          todos={todos}
          onApply={onApply}
          onClose={onClose}
        />,
      );
    });
    await flush();

    await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-parent-promote]")!.click());
    await flush();

    expect(host.querySelector("[data-testid=todo-detail-parent-error]")?.textContent).toContain("parent cycle rejected");
    expect(onClose).not.toHaveBeenCalled();
  });

  it("filters eligible parent options by keyword and scopes loading busy state to Promote vs Apply (#18345)", async () => {
    let resolvePromote!: () => void;
    const onApply = vi.fn(
      () =>
        new Promise<void>((resolve) => {
          resolvePromote = resolve;
        }),
    );
    const onClose = vi.fn();

    await act(async () => {
      root.render(
        <TodoParentPicker
          todoId="child_of_a"
          currentParentId="goal_a"
          currentParentTitle="Goal A"
          todos={[
            ...todos,
            makeTodo("goal_search_hit", "Launch web console"),
            makeTodo("goal_other", "Backend database tuning"),
          ]}
          onApply={onApply}
          onClose={onClose}
        />,
      );
    });
    await flush();

    // Keyword search narrows options while keeping current selection intact
    const searchInput = host.querySelector<HTMLInputElement>("[data-testid=todo-detail-parent-search]")!;
    expect(searchInput).toBeTruthy();
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      setter.call(searchInput, "console");
      searchInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
    const select = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-parent-select]")!;
    const filteredValues = [...select.options].map((o) => o.value);
    expect(filteredValues).toContain("goal_search_hit");
    expect(filteredValues).toContain("goal_a");
    expect(filteredValues).not.toContain("goal_other");

    // Non-matching search shows empty hint
    await act(async () => {
      setter.call(searchInput, "no-such-goal-xyz");
      searchInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
    expect(host.querySelector("[data-testid=todo-detail-parent-no-match]")).toBeTruthy();

    // Clicking Promote shows aria-busy ONLY on Promote button, NOT on Apply button
    const promoteBtn = host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-parent-promote]")!;
    const applyBtn = host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-parent-apply]")!;
    await act(async () => {
      promoteBtn.click();
    });
    expect(promoteBtn.getAttribute("aria-busy")).toBe("true");
    expect(applyBtn.getAttribute("aria-busy")).toBeNull();

    await act(async () => {
      resolvePromote();
    });
    await flush();
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("blocks synchronous duplicate Apply and Promote clicks before re-render", async () => {
    let resolveReq!: () => void;
    const onApply = vi.fn(() => new Promise<void>((res) => { resolveReq = res; }));
    const onClose = vi.fn();

    await act(async () => {
      root.render(
        <TodoParentPicker
          todoId="child_of_a"
          currentParentId="goal_a"
          currentParentTitle="Goal A"
          todos={todos}
          onApply={onApply}
          onClose={onClose}
        />,
      );
    });
    await flush();

    const select = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-parent-select]")!;
    await act(async () => {
      select.value = "goal_b";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    const applyBtn = host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-parent-apply]")!;
    const promoteBtn = host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-parent-promote]")!;
    await act(async () => {
      applyBtn.click();
      promoteBtn.click();
      applyBtn.click();
    });
    expect(onApply).toHaveBeenCalledTimes(1);

    await act(async () => resolveReq());
    await flush();
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("resets draft state on todoId switch and drops stale settlements across switch or unmount", async () => {
    const pending: Array<{ resolve: () => void; reject: (err: Error) => void }> = [];
    const onApply = vi.fn(() => new Promise<void>((resolve, reject) => { pending.push({ resolve, reject }); }));
    const onClose = vi.fn();

    await act(async () => {
      root.render(
        <TodoParentPicker
          todoId="child_of_a"
          currentParentId="goal_a"
          currentParentTitle="Goal A"
          todos={todos}
          onApply={onApply}
          onClose={onClose}
        />,
      );
    });
    await flush();

    const searchInput = host.querySelector<HTMLInputElement>("[data-testid=todo-detail-parent-search]")!;
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      setter.call(searchInput, "Goal");
      searchInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-parent-promote]")!.click();
    });
    expect(pending).toHaveLength(1);

    // Switch to goal_a while child_of_a's promote is still in flight
    await act(async () => {
      root.render(
        <TodoParentPicker
          todoId="goal_a"
          todos={todos}
          onApply={onApply}
          onClose={onClose}
        />,
      );
    });
    await flush();

    expect(host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-parent-select]")!.value).toBe("");
    expect(host.querySelector<HTMLInputElement>("[data-testid=todo-detail-parent-search]")!.value).toBe("");

    // Late resolution from child_of_a must not close goal_a's picker
    await act(async () => pending[0]!.resolve());
    await flush();
    expect(onClose).not.toHaveBeenCalled();

    // Start apply on goal_a, then unmount before settlement
    await act(async () => {
      const sel = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-parent-select]")!;
      sel.value = "goal_b";
      sel.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    await act(async () => {
      host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-parent-apply]")!.click();
    });
    expect(pending).toHaveLength(2);

    await act(async () => root.unmount());
    await act(async () => pending[1]!.resolve());
    await flush();
    expect(onClose).not.toHaveBeenCalled();

    root = createRoot(host);
  });

  it("resets selectedValue when the chosen parent becomes ineligible in todos prop", async () => {
    const onApply = vi.fn(async () => {});
    const onClose = vi.fn();

    await act(async () => {
      root.render(
        <TodoParentPicker
          todoId="child_of_a"
          currentParentId="goal_a"
          currentParentTitle="Goal A"
          todos={todos}
          onApply={onApply}
          onClose={onClose}
        />,
      );
    });
    await flush();

    const select = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-parent-select]")!;
    await act(async () => {
      select.value = "goal_b";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-parent-apply]")!.disabled).toBe(false);

    // goal_b is completed externally -> no longer eligible as parent
    const updatedTodos = todos.map((td) => (td.id === "goal_b" ? { ...td, done_at: "2026-11-24T12:00:00.000Z" } : td));
    await act(async () => {
      root.render(
        <TodoParentPicker
          todoId="child_of_a"
          currentParentId="goal_a"
          currentParentTitle="Goal A"
          todos={updatedTodos}
          onApply={onApply}
          onClose={onClose}
        />,
      );
    });
    await flush();

    expect(host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-parent-select]")!.value).toBe("goal_a");
    expect(host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-parent-apply]")!.disabled).toBe(true);
  });

  it("preserves single-flight, scope-epoch, and option-eligibility invariants across bounded seeded interleavings", async () => {
    interface PendingReq {
      id: number;
      epoch: number;
      req: TodoReorganizeRequest;
      resolve: () => void;
      reject: (err: Error) => void;
    }

    type Action =
      | { kind: "pick"; value: string }
      | { kind: "apply" }
      | { kind: "promote" }
      | { kind: "double_submit" }
      | { kind: "switch_todo"; todoId: "goal_a" | "child_of_a" }
      | { kind: "toggle_goal_b_done" }
      | { kind: "settle"; reqId: number; ok: boolean }
      | { kind: "remount" };

    interface ModelState {
      epoch: number;
      todoId: "goal_a" | "child_of_a";
      currentParent: string;
      goalBDone: boolean;
      selected: string;
      inFlightId: number | null;
      inFlightAction: "apply" | "promote" | null;
      error: string | null;
      closes: number;
      pending: PendingReq[];
    }

    const cov = {
      doubleSubmitBlocked: 0,
      staleResolveDropped: 0,
      staleRejectDropped: 0,
      switchDuringFlight: 0,
      optionBecameIneligible: 0,
      remountDuringFlight: 0,
      freshResolveClosed: 0,
      freshRejectShown: 0,
      promoteSucceeded: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      let pendingQueue: PendingReq[] = [];
      let closeCount = 0;
      let applyCalls = 0;
      let activeEpoch = 1;
      let nextId = 1;

      const onApply = vi.fn((req: TodoReorganizeRequest) => {
        applyCalls += 1;
        return new Promise<void>((resolve, reject) => {
          pendingQueue.push({ id: nextId++, epoch: activeEpoch, req, resolve, reject });
        });
      });
      const onClose = vi.fn(() => {
        closeCount += 1;
      });

      const renderCurrent = async (todoId: "goal_a" | "child_of_a", goalBDone: boolean) => {
        const list = goalBDone
          ? todos.map((td) => (td.id === "goal_b" ? { ...td, done_at: "2026-11-24T12:00:00.000Z" } : td))
          : todos;
        await act(async () => {
          root.render(
            <TodoParentPicker
              todoId={todoId}
              currentParentId={todoId === "child_of_a" ? "goal_a" : undefined}
              currentParentTitle={todoId === "child_of_a" ? "Goal A" : undefined}
              todos={list}
              onApply={onApply}
              onClose={onClose}
            />,
          );
        });
        await flush();
      };

      const model: AsyncMbtModel<
        ModelState,
        Action,
        { applyDelta: number; closeDelta: number; selectVal: string; hasError: boolean; applyBusy: boolean; promoteBusy: boolean }
      > = {
        name: "todo-parent-picker-fencing",
        async initial() {
          pendingQueue = [];
          closeCount = 0;
          applyCalls = 0;
          activeEpoch = 1;
          nextId = 1;
          await act(async () => root.unmount());
          root = createRoot(host);
          await renderCurrent("child_of_a", false);
          return {
            epoch: 1,
            todoId: "child_of_a",
            currentParent: "goal_a",
            goalBDone: false,
            selected: "goal_a",
            inFlightId: null,
            inFlightAction: null,
            error: null,
            closes: 0,
            pending: [],
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          const pickChoices = s.todoId === "child_of_a"
            ? (s.goalBDone ? ["", "goal_a"] : ["", "goal_a", "goal_b"])
            : (s.goalBDone ? [""] : ["", "goal_b"]);
          if (s.inFlightId === null) {
            list.push({ kind: "pick", value: rng.pick(pickChoices) });
            if (s.selected !== s.currentParent) {
              list.push({ kind: "apply" });
              list.push({ kind: "double_submit" });
            }
            if (s.currentParent) {
              list.push({ kind: "promote" });
              list.push({ kind: "double_submit" });
            }
          } else {
            list.push({ kind: "apply" });
            if (s.currentParent) list.push({ kind: "promote" });
          }
          list.push({ kind: "switch_todo", todoId: s.todoId === "goal_a" ? "child_of_a" : "goal_a" });
          list.push({ kind: "toggle_goal_b_done" });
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
              const sel = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-parent-select]")!;
              await act(async () => {
                sel.value = action.value;
                sel.dispatchEvent(new Event("change", { bubbles: true }));
              });
              await flush();
              next = { ...next, selected: action.value, error: null };
              break;
            }
            case "apply": {
              const btn = host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-parent-apply]")!;
              await act(async () => btn.click());
              await flush();
              if (s.inFlightId === null && s.selected !== s.currentParent) {
                const created = pendingQueue[pendingQueue.length - 1]!;
                next = { ...next, inFlightId: created.id, inFlightAction: "apply", error: null, pending: [...next.pending, created] };
              }
              break;
            }
            case "promote": {
              const btn = host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-parent-promote]");
              if (btn) {
                await act(async () => btn.click());
                await flush();
                if (s.inFlightId === null && s.currentParent) {
                  const created = pendingQueue[pendingQueue.length - 1]!;
                  next = { ...next, inFlightId: created.id, inFlightAction: "promote", error: null, pending: [...next.pending, created] };
                }
              }
              break;
            }
            case "double_submit": {
              const applyBtn = host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-parent-apply]")!;
              const promoteBtn = host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-parent-promote]");
              await act(async () => {
                if (s.selected !== s.currentParent) {
                  applyBtn.click();
                  if (promoteBtn) promoteBtn.click();
                  applyBtn.click();
                } else if (promoteBtn) {
                  promoteBtn.click();
                  promoteBtn.click();
                }
              });
              await flush();
              cov.doubleSubmitBlocked += 1;
              if (s.inFlightId === null && (s.selected !== s.currentParent || Boolean(s.currentParent))) {
                const created = pendingQueue[pendingQueue.length - 1]!;
                const kind: "apply" | "promote" = s.selected !== s.currentParent ? "apply" : "promote";
                next = { ...next, inFlightId: created.id, inFlightAction: kind, error: null, pending: [...next.pending, created] };
              }
              break;
            }
            case "switch_todo": {
              if (s.inFlightId !== null) cov.switchDuringFlight += 1;
              activeEpoch += 1;
              const nextParent = action.todoId === "child_of_a" ? "goal_a" : "";
              await renderCurrent(action.todoId, s.goalBDone);
              next = {
                ...next,
                epoch: activeEpoch,
                todoId: action.todoId,
                currentParent: nextParent,
                selected: nextParent,
                inFlightId: null,
                inFlightAction: null,
                error: null,
              };
              break;
            }
            case "toggle_goal_b_done": {
              const nextDone = !s.goalBDone;
              await renderCurrent(s.todoId, nextDone);
              let nextSel = s.selected;
              if (nextDone && s.selected === "goal_b" && s.currentParent !== "goal_b") {
                nextSel = s.currentParent;
                cov.optionBecameIneligible += 1;
              }
              next = { ...next, goalBDone: nextDone, selected: nextSel };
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
                  if (s.inFlightAction === "promote") cov.promoteSucceeded += 1;
                  next = { ...next, inFlightId: null, inFlightAction: null, closes: next.closes + 1 };
                } else {
                  cov.freshRejectShown += 1;
                  next = { ...next, inFlightId: null, inFlightAction: null, error: `fail-${target.id}` };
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
              await renderCurrent(s.todoId, s.goalBDone);
              next = {
                ...next,
                epoch: activeEpoch,
                selected: s.currentParent,
                inFlightId: null,
                inFlightAction: null,
                error: null,
              };
              break;
            }
          }

          const selectEl = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-parent-select]")!;
          const errEl = host.querySelector("[data-testid=todo-detail-parent-error]");
          const applyBtn = host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-parent-apply]")!;
          const promoteBtn = host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-parent-promote]");
          return {
            state: next,
            observed: {
              applyDelta: applyCalls - callsBefore,
              closeDelta: closeCount - closesBefore,
              selectVal: selectEl.value,
              hasError: Boolean(errEl),
              applyBusy: applyBtn.getAttribute("aria-busy") === "true",
              promoteBusy: promoteBtn?.getAttribute("aria-busy") === "true",
            },
          };
        },
        invariants({ stateBefore, stateAfter, action, observed }) {
          const errs: string[] = [];
          const canStart =
            stateBefore.inFlightId === null &&
            ((action.kind === "apply" && stateBefore.selected !== stateBefore.currentParent) ||
              (action.kind === "promote" && Boolean(stateBefore.currentParent)) ||
              (action.kind === "double_submit" &&
                (stateBefore.selected !== stateBefore.currentParent || Boolean(stateBefore.currentParent))));
          const expectedApply = canStart ? 1 : 0;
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
          if (observed.applyBusy !== (stateAfter.inFlightAction === "apply")) {
            errs.push(`applyBusy=${String(observed.applyBusy)} expected=${String(stateAfter.inFlightAction === "apply")}`);
          }
          if (observed.promoteBusy !== (stateAfter.inFlightAction === "promote")) {
            errs.push(`promoteBusy=${String(observed.promoteBusy)} expected=${String(stateAfter.inFlightAction === "promote")}`);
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
    expect(cov.staleResolveDropped).toBeGreaterThan(0);
    expect(cov.staleRejectDropped).toBeGreaterThan(0);
    expect(cov.switchDuringFlight).toBeGreaterThan(0);
    expect(cov.optionBecameIneligible).toBeGreaterThan(0);
    expect(cov.remountDuringFlight).toBeGreaterThan(0);
    expect(cov.freshResolveClosed).toBeGreaterThan(0);
    expect(cov.freshRejectShown).toBeGreaterThan(0);
    expect(cov.promoteSucceeded).toBeGreaterThan(0);
  });
});
