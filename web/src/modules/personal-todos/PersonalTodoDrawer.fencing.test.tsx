// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { runMbtAsync } from "../../test/mbt-engine";
import type { EditPersonalTodoInput, PersonalTodo } from "./api";

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (err: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

type PendingOp =
  | { kind: "edit"; id: string; manager: string; patch: EditPersonalTodoInput; d: Deferred<PersonalTodo>; settled: boolean }
  | { kind: "markSomeday"; id: string; manager: string; d: Deferred<PersonalTodo>; settled: boolean }
  | { kind: "clearSomeday"; id: string; manager: string; d: Deferred<PersonalTodo>; settled: boolean };

const mocks = vi.hoisted(() => ({
  ops: [] as PendingOp[],
  toasts: [] as Array<{ msg: string; tone?: string }>,
}));

vi.mock("./api", async (orig) => {
  const actual = await orig<typeof import("./api")>();
  return {
    ...actual,
    editPersonalTodo: vi.fn((id: string, patch: EditPersonalTodoInput, manager = "") => {
      const d = deferred<PersonalTodo>();
      mocks.ops.push({ kind: "edit", id, manager, patch, d, settled: false });
      return d.promise;
    }),
    markPersonalTodoSomeday: vi.fn((id: string, _until?: string, manager = "") => {
      const d = deferred<PersonalTodo>();
      mocks.ops.push({ kind: "markSomeday", id, manager, d, settled: false });
      return d.promise;
    }),
    clearPersonalTodoSomeday: vi.fn((id: string, manager = "") => {
      const d = deferred<PersonalTodo>();
      mocks.ops.push({ kind: "clearSomeday", id, manager, d, settled: false });
      return d.promise;
    }),
  };
});

vi.mock("./PersonalTodoHandOff", () => ({
  PersonalTodoHandOffBar: () => null,
}));

vi.mock("../../ui/atoms", async (orig) => {
  const actual = await orig<typeof import("../../ui/atoms")>();
  return {
    ...actual,
    toast: vi.fn((msg: string, tone?: string) => {
      mocks.toasts.push({ msg, tone });
    }),
  };
});

import { setToken } from "../../lib/api";
import { PersonalTodoDrawer } from "./PersonalTodoDrawer";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const NOW = new Date(2026, 11, 20, 12, 0, 0).getTime();
const FUTURE_SOMEDAY = new Date(NOW + 14 * 24 * 60 * 60 * 1000).toISOString();

function baseItem(overrides: Partial<PersonalTodo> = {}): PersonalTodo {
  return {
    id: "pt-1",
    title: "Original Title",
    notes: "",
    created_at: "2026-12-20T08:00:00Z",
    updated_at: "2026-12-20T08:00:00Z",
    ...overrides,
  };
}

async function flush(): Promise<void> {
  await act(async () => {
    for (let i = 0; i < 6; i++) await Promise.resolve();
  });
}

function setTextArea(el: HTMLTextAreaElement, value: string): Promise<void> {
  return act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
    el.dispatchEvent(new Event("change", { bubbles: true }));
  });
}

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  setToken("drawer-owner-1");
  mocks.ops = [];
  mocks.toasts = [];
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("PersonalTodoDrawer write queue, someday toggle, and owner fencing", () => {
  it("preserves confirmed refreshCalendar and server-confirmed item when an earlier calendar write succeeds and a queued write fails", async () => {
    let currentItem = baseItem();
    const changes: Array<{ item: PersonalTodo; refreshCalendar: boolean }> = [];
    const onItemChange = (next: PersonalTodo, opts?: { refreshCalendar?: boolean }) => {
      currentItem = next;
      changes.push({ item: next, refreshCalendar: Boolean(opts?.refreshCalendar) });
    };

    const renderDrawer = () =>
      act(async () => {
        root.render(
          <PersonalTodoDrawer
            item={currentItem}
            now={NOW}
            manager="mgr-a"
            existingSections={[]}
            focusHandoffSeq={0}
            onClose={vi.fn()}
            onItemChange={onItemChange}
            onToggleDone={vi.fn()}
            onDelete={vi.fn()}
            deleting={false}
          />,
        );
      });

    await renderDrawer();

    // Write 1: click "Today" due date (sets refreshCalendar: true).
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="drawer-due-today"]')!.click();
    });
    // Write 2 (queued behind Write 1): click High priority (refreshCalendar: false).
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="drawer-priority-high"]')!.click();
    });
    await flush();

    // Write 1 executes first and SUCCEEDS with server-confirmed due_date.
    expect(mocks.ops).toHaveLength(1);
    const op1 = mocks.ops[0];
    expect(op1.kind).toBe("edit");
    const serverAfter1: PersonalTodo = {
      ...baseItem(),
      due_date: "2026-12-20",
      updated_at: "2026-12-20T12:01:00Z",
    };
    op1.settled = true;
    await act(async () => {
      op1.d.resolve(serverAfter1);
    });
    await flush();

    // Write 2 now starts and FAILS on the server.
    expect(mocks.ops).toHaveLength(2);
    const op2 = mocks.ops[1];
    expect(op2.kind).toBe("edit");
    op2.settled = true;
    await act(async () => {
      op2.d.reject(new Error("priority rejected"));
    });
    await flush();

    // The final reconciliation on Write 2's failure MUST keep serverAfter1 AND deliver refreshCalendar: true!
    const lastChange = changes.at(-1)!;
    expect(lastChange.item.due_date).toBe("2026-12-20");
    expect(lastChange.item.priority).toBeUndefined();
    expect(lastChange.refreshCalendar).toBe(true);
  });

  it("queues mark then clear on rapid double-click of the Someday toggle instead of duplicate mark calls", async () => {
    const item = baseItem();

    await act(async () => {
      root.render(
        <PersonalTodoDrawer
          item={item}
          now={NOW}
          manager="mgr-a"
          existingSections={[]}
          focusHandoffSeq={0}
          onClose={vi.fn()}
          onItemChange={vi.fn()}
          onToggleDone={vi.fn()}
          onDelete={vi.fn()}
          deleting={false}
        />,
      );
    });

    const btn = host.querySelector<HTMLButtonElement>('[data-testid="drawer-someday-toggle"]')!;
    // Rapid double click before the first request resolves.
    await act(async () => {
      btn.click();
      btn.click();
    });
    await flush();

    expect(mocks.ops).toHaveLength(1);
    expect(mocks.ops[0].kind).toBe("markSomeday");

    mocks.ops[0].settled = true;
    await act(async () => {
      mocks.ops[0].d.resolve({ ...item, someday_until: FUTURE_SOMEDAY });
    });
    await flush();

    expect(mocks.ops).toHaveLength(2);
    expect(mocks.ops[1].kind).toBe("clearSomeday");
    mocks.ops[1].settled = true;
    await act(async () => {
      mocks.ops[1].d.resolve({ ...item, someday_until: null });
    });
    await flush();
  });

  it("remounts drawer content on manager/owner change and drops late write callbacks across credential owner switch", async () => {
    const onItemChange = vi.fn();
    const itemA = baseItem({ id: "shared-id", title: "Manager A Title" });
    const itemB = baseItem({ id: "shared-id", title: "Manager B Title" });

    await act(async () => {
      root.render(
        <PersonalTodoDrawer
          item={itemA}
          now={NOW}
          manager="mgr-a"
          existingSections={[]}
          focusHandoffSeq={0}
          onClose={vi.fn()}
          onItemChange={onItemChange}
          onToggleDone={vi.fn()}
          onDelete={vi.fn()}
          deleting={false}
        />,
      );
    });

    // Type an unsaved title draft, then switch manager with the SAME item.id.
    const titleEl = host.querySelector<HTMLTextAreaElement>('[data-testid="drawer-title-input"]')!;
    await setTextArea(titleEl, "Unsaved Draft A");
    await act(async () => {
      root.render(
        <PersonalTodoDrawer
          item={itemB}
          now={NOW}
          manager="mgr-b"
          existingSections={[]}
          focusHandoffSeq={0}
          onClose={vi.fn()}
          onItemChange={onItemChange}
          onToggleDone={vi.fn()}
          onDelete={vi.fn()}
          deleting={false}
        />,
      );
    });
    expect(host.querySelector<HTMLTextAreaElement>('[data-testid="drawer-title-input"]')!.value).toBe("Manager B Title");

    // Start a queued write under owner 1, then switch credential owner to owner 2 before it settles.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="drawer-priority-high"]')!.click();
    });
    await flush();
    expect(mocks.ops).toHaveLength(1);
    onItemChange.mockClear();
    mocks.toasts = [];

    await act(async () => {
      setToken("drawer-owner-2");
    });
    await flush();

    // Late resolution and rejection from owner 1 must not invoke onItemChange or toast under owner 2.
    mocks.ops[0].settled = true;
    await act(async () => {
      mocks.ops[0].d.reject(new Error("stale owner error"));
    });
    await flush();

    expect(onItemChange).not.toHaveBeenCalled();
    expect(mocks.toasts).toHaveLength(0);
  });

  it("MBT: preserves confirmed calendar refresh, server reconciliation, and owner isolation across seeded queued writes", async () => {
    const cov = {
      calendarSuccessThenLaterFailure: 0,
      rapidSomedayDoubleToggle: 0,
      ownerSwitchMidQueue: 0,
      somedayFailureReconciled: 0,
      cleanCalendarCommit: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      mocks.ops = [];
      mocks.toasts = [];
      let ownerSeq = 1;
      setToken(`mbt-ptd-${seed}-${ownerSeq}`);

      let serverItem: PersonalTodo = baseItem({ id: `pt-${seed}` });
      let uiItem: PersonalTodo = serverItem;
      let serverVersion = 0;
      let needsCalendarSync = false;
      let lastDeliveredItem: PersonalTodo = serverItem;
      let staleOwnerCallbackCount = 0;
      let currentOwnerAtRender = `mbt-ptd-${seed}-${ownerSeq}`;
      const opOwner = new WeakMap<PendingOp, string>();
      const ownerOfCurrentCallbacks = () => currentOwnerAtRender;

      const renderDrawer = async () => {
        await act(async () => {
          root.render(
            <PersonalTodoDrawer
              item={uiItem}
              now={NOW}
              manager="mgr-a"
              existingSections={[]}
              focusHandoffSeq={0}
              onClose={vi.fn()}
              onItemChange={(next, opts) => {
                // Capture whether callback belonged to active owner.
                if (ownerOfCurrentCallbacks() !== currentOwnerAtRender) {
                  staleOwnerCallbackCount += 1;
                }
                uiItem = next;
                lastDeliveredItem = next;
                if (opts?.refreshCalendar) needsCalendarSync = false;
              }}
              onToggleDone={vi.fn()}
              onDelete={vi.fn()}
              deleting={false}
            />,
          );
        });
      };

      await renderDrawer();

      type Action =
        | { type: "toggleDueToday" }
        | { type: "setPriority"; value: "" | "high" }
        | { type: "toggleSomeday" }
        | { type: "doubleToggleSomeday" }
        | { type: "settleNext"; ok: boolean }
        | { type: "switchOwner" };

      const result = await runMbtAsync<Record<string, never>, Action, Record<string, never>>(
        {
          name: "PersonalTodoDrawer.fencing",
          initial: () => ({}),
          actions: () => {
            const openOps = mocks.ops.filter((o) => !o.settled);
            const choices: Action[] = [
              { type: "toggleDueToday" },
              { type: "setPriority", value: uiItem.priority === "high" ? "" : "high" },
              { type: "toggleSomeday" },
              { type: "doubleToggleSomeday" },
            ];
            if (openOps.length > 0) {
              if (needsCalendarSync) {
                choices.push(
                  { type: "settleNext", ok: false },
                  { type: "settleNext", ok: false },
                  { type: "settleNext", ok: false },
                  { type: "settleNext", ok: true },
                );
              } else {
                choices.push(
                  { type: "settleNext", ok: true },
                  { type: "settleNext", ok: true },
                  { type: "settleNext", ok: false },
                  { type: "switchOwner" },
                );
              }
            }
            return choices;
          },
          step: async (state, action) => {
            const stampOps = () => {
              for (const o of mocks.ops) {
                if (!opOwner.has(o)) opOwner.set(o, currentOwnerAtRender);
              }
            };

            if (action.type === "toggleDueToday") {
              await act(async () => {
                host.querySelector<HTMLButtonElement>('[data-testid="drawer-due-today"]')!.click();
              });
              await flush();
              stampOps();
              await renderDrawer();
            } else if (action.type === "setPriority") {
              const testId = action.value === "high" ? "drawer-priority-high" : "drawer-priority-normal";
              await act(async () => {
                host.querySelector<HTMLButtonElement>(`[data-testid="${testId}"]`)!.click();
              });
              await flush();
              stampOps();
              await renderDrawer();
            } else if (action.type === "toggleSomeday") {
              await act(async () => {
                host.querySelector<HTMLButtonElement>('[data-testid="drawer-someday-toggle"]')!.click();
              });
              await flush();
              stampOps();
              await renderDrawer();
            } else if (action.type === "doubleToggleSomeday") {
              const btn = host.querySelector<HTMLButtonElement>('[data-testid="drawer-someday-toggle"]')!;
              await act(async () => {
                btn.click();
                btn.click();
              });
              await flush();
              stampOps();
              cov.rapidSomedayDoubleToggle += 1;
              await renderDrawer();
            } else if (action.type === "switchOwner") {
              if (mocks.ops.some((o) => !o.settled && opOwner.get(o) === currentOwnerAtRender)) {
                cov.ownerSwitchMidQueue += 1;
              }
              ownerSeq += 1;
              currentOwnerAtRender = `mbt-ptd-${seed}-${ownerSeq}`;
              serverItem = baseItem({ id: `pt-${seed}` });
              uiItem = serverItem;
              lastDeliveredItem = serverItem;
              needsCalendarSync = false;
              await act(async () => {
                setToken(currentOwnerAtRender);
              });
              await flush();
              await renderDrawer();
            } else if (action.type === "settleNext") {
              const nextOp = mocks.ops.find((o) => !o.settled);
              if (nextOp) {
                const belongedToActive = opOwner.get(nextOp) === currentOwnerAtRender;
                const hadPendingCalSync = needsCalendarSync;
                const prevCallbacks = lastDeliveredItem;
                nextOp.settled = true;

                if (action.ok) {
                  let updated = { ...serverItem, updated_at: `2026-12-20T12:${String(++serverVersion).padStart(2, "0")}:00Z` };
                  let isCalWrite = false;
                  if (nextOp.kind === "edit") {
                    if ("due_date" in nextOp.patch) {
                      updated.due_date = nextOp.patch.due_date ?? undefined;
                      updated.due_at = null;
                      isCalWrite = true;
                    }
                    if ("priority" in nextOp.patch) {
                      updated.priority = nextOp.patch.priority || undefined;
                    }
                  } else if (nextOp.kind === "markSomeday") {
                    updated.someday_until = FUTURE_SOMEDAY;
                    isCalWrite = true;
                  } else if (nextOp.kind === "clearSomeday") {
                    updated.someday_until = null;
                    isCalWrite = true;
                  }
                  if (belongedToActive) {
                    serverItem = updated;
                    if (isCalWrite) needsCalendarSync = true;
                  }
                  await act(async () => {
                    nextOp.d.resolve(updated);
                  });
                  await flush();
                  stampOps();
                  if (!belongedToActive && lastDeliveredItem !== prevCallbacks) {
                    staleOwnerCallbackCount += 1;
                  }
                  if (belongedToActive && isCalWrite && !needsCalendarSync) {
                    cov.cleanCalendarCommit += 1;
                  }
                } else {
                  await act(async () => {
                    nextOp.d.reject(new Error("server refused"));
                  });
                  await flush();
                  stampOps();
                  if (!belongedToActive && lastDeliveredItem !== prevCallbacks) {
                    staleOwnerCallbackCount += 1;
                  }
                  const activeStillPending = mocks.ops.some((o) => !o.settled && opOwner.get(o) === currentOwnerAtRender);
                  if (belongedToActive && !activeStillPending) {
                    if (hadPendingCalSync && !needsCalendarSync) cov.calendarSuccessThenLaterFailure += 1;
                    if (nextOp.kind !== "edit") cov.somedayFailureReconciled += 1;
                  }
                }
                await renderDrawer();
              }
            }
            return { state, observed: {} };
          },
          invariants: () => {
            const violations: string[] = [];
            if (staleOwnerCallbackCount > 0) {
              violations.push(`stale credential owner emitted ${staleOwnerCallbackCount} onItemChange callback(s)`);
            }
            const activePending = mocks.ops.some((o) => !o.settled && opOwner.get(o) === currentOwnerAtRender);
            if (!activePending) {
              if (needsCalendarSync) {
                violations.push("queue drained idle without delivering refreshCalendar:true for committed calendar write");
              }
              if (
                uiItem.due_date !== serverItem.due_date ||
                uiItem.priority !== serverItem.priority ||
                uiItem.someday_until !== serverItem.someday_until
              ) {
                violations.push(
                  `idle UI state ${JSON.stringify(uiItem)} diverged from server confirmed ${JSON.stringify(serverItem)}`,
                );
              }
            }
            return violations;
          },
        },
        seed,
        { steps: 25 },
      );

      expect(result.ok, result.violation ? result.violation.message : undefined).toBe(true);
      act(() => root.unmount());
      root = createRoot(host);
    }

    expect(cov.calendarSuccessThenLaterFailure).toBeGreaterThan(0);
    expect(cov.rapidSomedayDoubleToggle).toBeGreaterThan(0);
    expect(cov.ownerSwitchMidQueue).toBeGreaterThan(0);
    expect(cov.somedayFailureReconciled).toBeGreaterThan(0);
    expect(cov.cleanCalendarCommit).toBeGreaterThan(0);
  });
});
