// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { setToken } from "../../lib/api";
import { loadPages } from "../../lib/lazy-page";
import { getState, reset } from "../../lib/store";
import type { TaskSummary } from "../../lib/task-core-wire";
import { taskSummaryToTodo } from "../../lib/todo-domain-wire";
import type { Todo } from "../../lib/todos";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";
import { RelatedTasksPage, REREAD_AFTER_MS } from "./RelatedTasksPage";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
beforeAll(() => loadPages(), 60_000);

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

const at = "2026-12-01T01:00:00Z";
const makeTodo = (id: string, conversation: string, manager = "work", extra: Partial<Todo> = {}): Todo => ({
  id,
  title: `Task ${id}`,
  created_at: at,
  updated_at: at,
  origin: conversation,
  manager,
  view: { phase: "working", section: "working", reason: "agent_running", rank: 0 },
  ...extra,
});
const makeSummary = (id: string, manager = "work") =>
  taskSummaryToTodo({
    id,
    manager,
    title: `Task ${id}`,
    phase: "working",
    updated_at: "2026-12-01T09:00:00Z",
  } as TaskSummary);

let host: HTMLDivElement;
let root: Root;
let tokenSeq = 0;

const titles = (): string[] => [...host.querySelectorAll("[data-conversation-task]")].map((row) => row.getAttribute("data-conversation-task") ?? "");
const filterBtn = (id: string) => host.querySelector<HTMLButtonElement>(`[data-filter="${id}"]`)!;

const flush = async () => {
  for (let i = 0; i < 4; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function switchOwner(tag: string) {
  setToken(`related-tasks-${tag}-${++tokenSeq}`);
}

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  reset();
  switchOwner("owner-a");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
});

describe("RelatedTasksPage scope and credential fencing", () => {
  it("triggers catch-up re-read when switching conversations in place with a stale readFrom and resets chosen filter", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const todoAOpen = makeTodo("a-open", "conv-a");
    const todoADone = makeTodo("a-done", "conv-a", "work", {
      done_at: "2026-12-01T02:00:00Z",
      view: { phase: "done", section: "done", reason: "finished_unseen", rank: 0 },
    });
    const todoB1 = makeTodo("b-1", "conv-b");
    const todoB2 = makeTodo("b-2", "conv-b");

    const store0 = [makeSummary("a-open")];
    const store1 = [makeSummary("a-open"), makeSummary("b-2")];
    getState().todos = store0;

    const rereadA = vi.fn(async () => [todoAOpen, todoADone]);
    const rereadB = vi.fn(async () => [todoB1, todoB2]);
    const rowsA = [todoAOpen, todoADone];
    const rowsB = [todoB1];

    // Mount Conversation A and manually select the Done filter.
    await act(async () => {
      root.render(
        <RelatedTasksPage
          route={{ name: "tasks", conversation: "conv-a", manager: "work" }}
          manager="work"
          rows={rowsA}
          reread={rereadA}
          readFrom={store0}
        />,
      );
    });
    await act(async () => filterBtn("done").click());
    expect(filterBtn("done").getAttribute("aria-checked")).toBe("true");
    expect(titles()).toEqual(["a-done"]);

    // While Conversation B's initial read was out (readFrom = store0), the store moved to store1.
    // Navigate to Conversation B in place without unmounting RelatedTasksPage.
    getState().todos = store1;
    await act(async () => {
      root.render(
        <RelatedTasksPage
          route={{ name: "tasks", conversation: "conv-b", manager: "work" }}
          manager="work"
          rows={rowsB}
          reread={rereadB}
          readFrom={store0}
        />,
      );
    });

    // Chosen filter from Conversation A ("done") must NOT leak onto Conversation B (which has active work).
    expect(filterBtn("active").getAttribute("aria-checked")).toBe("true");
    expect(titles()).toEqual(["b-1"]);

    // Catch-up re-read for Conversation B must fire because store1 !== readFrom (store0), even though
    // `todos` did not change again after Conversation B rendered.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(REREAD_AFTER_MS);
    });
    expect(rereadB).toHaveBeenCalledTimes(1);
    expect([...titles()].sort()).toEqual(["b-1", "b-2"]);
  });

  it("aborts in-flight reread and drops stale rows when credential owner switches", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const baseRow = makeTodo("base-1", "conv-a");
    const staleOwnerRow = makeTodo("owner-a-secret", "conv-a");
    const read = [baseRow];
    const store0 = [makeSummary("base-1")];
    getState().todos = store0;

    let capturedSignal: AbortSignal | undefined;
    const pendingReread = deferred<Todo[]>();
    const reread = vi.fn((signal: AbortSignal) => {
      capturedSignal = signal;
      return pendingReread.promise;
    });

    await act(async () => {
      root.render(
        <RelatedTasksPage
          route={{ name: "tasks", conversation: "conv-a", manager: "work" }}
          manager="work"
          rows={read}
          reread={reread}
          readFrom={store0}
        />,
      );
    });

    // Store updates -> debounce starts reread under Owner A.
    getState().todos = [makeSummary("base-1"), makeSummary("owner-a-secret")];
    await act(async () => {
      root.render(
        <RelatedTasksPage
          route={{ name: "tasks", conversation: "conv-a", manager: "work" }}
          manager="work"
          rows={read}
          reread={reread}
          readFrom={store0}
        />,
      );
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(REREAD_AFTER_MS);
    });
    expect(reread).toHaveBeenCalledTimes(1);
    expect(capturedSignal?.aborted).toBe(false);

    // Switch credential owner while Owner A's reread is still in flight.
    await act(async () => switchOwner("owner-b"));
    await flush();
    expect(capturedSignal?.aborted).toBe(true);

    // Even if the old promise still resolves, Owner A's secret row must never appear under Owner B.
    await act(async () => {
      pendingReread.resolve([baseRow, staleOwnerRow]);
    });
    await flush();
    expect(titles()).not.toContain("owner-a-secret");
  });

  it("preserves filter isolation, catch-up re-reads, and owner fencing across bounded seeded interleavings", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });

    type ConvId = "conv-a" | "conv-b";
    interface PendingReread {
      id: number;
      epoch: number;
      conv: ConvId;
      signal: AbortSignal;
      d: Deferred<Todo[]>;
    }

    type Action =
      | { kind: "pickFilter"; filter: "active" | "done" }
      | { kind: "storeChange" }
      | { kind: "tickDebounce" }
      | { kind: "switchConv"; conv: ConvId; staleReadFrom: boolean }
      | { kind: "switchOwner" }
      | { kind: "settleReread"; id: number; ok: boolean };

    interface ModelState {
      conv: ConvId;
      epoch: number;
      chosenFilter: "active" | "done" | null;
      shownFreshId: string | null;
      storeTick: number;
      rereadScheduled: boolean;
      rereadInFlight: boolean;
      pending: Array<{ id: number; epoch: number; conv: ConvId; resultId: string }>;
    }

    const cov = {
      filterResetOnConvSwitch: 0,
      catchUpRereadOnConvSwitch: 0,
      ownerSwitchDuringReread: 0,
      staleRereadDropped: 0,
      freshRereadApplied: 0,
      rereadFailedKeptBase: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      let epochCounter = 1;
      let nextRereadId = 1;
      let storeTick = 1;
      const byId = new Map<number, PendingReread>();
      const seenIds = new Set<number>();
      const allPending: PendingReread[] = [];

      const baseRowsFor = (conv: ConvId): Todo[] => [
        makeTodo(`${conv}-base`, conv),
        makeTodo(`${conv}-done`, conv, "work", {
          done_at: "2026-12-01T02:00:00Z",
          view: { phase: "done", section: "done", reason: "finished_unseen", rank: 0 },
        }),
      ];

      let activeRows = baseRowsFor("conv-a");
      let activeConv: ConvId = "conv-a";
      let activeReread = vi.fn((signal: AbortSignal) => {
        const d = deferred<Todo[]>();
        allPending.push({ id: nextRereadId++, epoch: epochCounter, conv: activeConv, signal, d });
        return d.promise;
      });
      let activeReadFrom: Todo[] = [makeSummary("init-1")];

      const renderCurrent = async () => {
        await act(async () => {
          root.render(
            <RelatedTasksPage
              route={{ name: "tasks", conversation: activeConv, manager: "work" }}
              manager="work"
              rows={activeRows}
              reread={activeReread}
              readFrom={activeReadFrom}
            />,
          );
        });
      };

      const captureRereads = () => {
        const added: Array<{ id: number; epoch: number; conv: ConvId; resultId: string }> = [];
        for (const p of allPending) {
          if (!seenIds.has(p.id)) {
            seenIds.add(p.id);
            byId.set(p.id, p);
            added.push({ id: p.id, epoch: p.epoch, conv: p.conv, resultId: `${p.conv}-fresh-${p.id}` });
          }
        }
        return added;
      };

      const model: AsyncMbtModel<
        ModelState,
        Action,
        { activeFilter: "active" | "done"; shownIds: string[] }
      > = {
        name: "related-tasks-page-scope-fencing",
        async initial() {
          allPending.length = 0;
          byId.clear();
          seenIds.clear();
          epochCounter = 1;
          nextRereadId = 1;
          storeTick = 1;
          reset();
          await act(async () => root.unmount());
          root = createRoot(host);
          await act(async () => switchOwner(`mbt-s${seed}-o1`));
          activeConv = "conv-a";
          activeRows = baseRowsFor("conv-a");
          activeReadFrom = [makeSummary(`s-${storeTick}`)];
          getState().todos = activeReadFrom;
          activeReread = vi.fn((signal: AbortSignal) => {
            const d = deferred<Todo[]>();
            allPending.push({ id: nextRereadId++, epoch: epochCounter, conv: activeConv, signal, d });
            return d.promise;
          });
          await renderCurrent();
          return {
            conv: "conv-a",
            epoch: epochCounter,
            chosenFilter: null,
            shownFreshId: null,
            storeTick,
            rereadScheduled: false,
            rereadInFlight: false,
            pending: [],
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [
            { kind: "pickFilter", filter: s.chosenFilter === "done" ? "active" : "done" },
            { kind: "storeChange" },
            { kind: "switchConv", conv: s.conv === "conv-a" ? "conv-b" : "conv-a", staleReadFrom: rng.bool() },
            { kind: "switchOwner" },
          ];
          if (s.rereadScheduled && !s.rereadInFlight) {
            list.push({ kind: "tickDebounce" });
            list.push({ kind: "tickDebounce" });
          }
          const activePending = s.pending.find((p) => p.epoch === s.epoch);
          const stalePending = s.pending.filter((p) => p.epoch !== s.epoch);
          if (activePending) {
            list.push({ kind: "settleReread", id: activePending.id, ok: rng.bool(0.8) });
          }
          if (stalePending.length > 0) {
            const p = rng.pick(stalePending);
            list.push({ kind: "settleReread", id: p.id, ok: rng.bool() });
          }
          return list;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = { ...s, pending: [...s.pending] };
          switch (action.kind) {
            case "pickFilter": {
              await act(async () => filterBtn(action.filter).click());
              next.chosenFilter = action.filter;
              break;
            }
            case "storeChange": {
              storeTick += 1;
              getState().todos = [makeSummary(`s-${storeTick}`)];
              await renderCurrent();
              next.storeTick = storeTick;
              if (!s.rereadInFlight) next.rereadScheduled = true;
              break;
            }
            case "tickDebounce": {
              await act(async () => {
                await vi.advanceTimersByTimeAsync(REREAD_AFTER_MS);
              });
              const added = captureRereads();
              if (added.length > 0) {
                next.rereadScheduled = false;
                next.rereadInFlight = true;
                next.pending.push(...added);
              }
              break;
            }
            case "switchConv": {
              if (s.chosenFilter === "done") cov.filterResetOnConvSwitch += 1;
              epochCounter += 1;
              activeConv = action.conv;
              activeRows = baseRowsFor(action.conv);
              const staleSnap = [makeSummary(`stale-${epochCounter}`)];
              activeReadFrom = action.staleReadFrom ? staleSnap : getState().todos;
              activeReread = vi.fn((signal: AbortSignal) => {
                const d = deferred<Todo[]>();
                allPending.push({ id: nextRereadId++, epoch: epochCounter, conv: activeConv, signal, d });
                return d.promise;
              });
              await renderCurrent();
              next.conv = action.conv;
              next.epoch = epochCounter;
              next.chosenFilter = null;
              next.shownFreshId = null;
              next.rereadInFlight = false;
              next.rereadScheduled = action.staleReadFrom;
              if (action.staleReadFrom) cov.catchUpRereadOnConvSwitch += 1;
              break;
            }
            case "switchOwner": {
              if (s.rereadInFlight) cov.ownerSwitchDuringReread += 1;
              epochCounter += 1;
              await act(async () => switchOwner(`mbt-s${seed}-o${epochCounter}`));
              await flush();
              next.epoch = epochCounter;
              next.chosenFilter = null;
              next.shownFreshId = null;
              next.rereadInFlight = false;
              next.rereadScheduled = activeReadFrom !== getState().todos;
              break;
            }
            case "settleReread": {
              const entry = next.pending.find((p) => p.id === action.id)!;
              next.pending = next.pending.filter((p) => p.id !== action.id);
              const req = byId.get(action.id)!;
              byId.delete(action.id);
              const freshRows = [...baseRowsFor(entry.conv), makeTodo(entry.resultId, entry.conv)];
              await act(async () => {
                if (action.ok) req.d.resolve(freshRows);
                else req.d.reject(new Error("offline"));
              });
              await flush();
              if (entry.epoch !== next.epoch) {
                cov.staleRereadDropped += 1;
              } else {
                next.rereadInFlight = false;
                if (action.ok) {
                  cov.freshRereadApplied += 1;
                  next.shownFreshId = entry.resultId;
                } else {
                  cov.rereadFailedKeptBase += 1;
                }
              }
              break;
            }
          }

          return {
            state: next,
            observed: {
              activeFilter: filterBtn("done").getAttribute("aria-checked") === "true" ? "done" : "active",
              shownIds: titles(),
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          const expectedFilter = stateAfter.chosenFilter ?? "active";
          if (observed.activeFilter !== expectedFilter) {
            errs.push(`filter=${observed.activeFilter} expected=${expectedFilter}`);
          }
          if (expectedFilter === "active") {
            const expectedIds = stateAfter.shownFreshId
              ? [`${stateAfter.conv}-base`, stateAfter.shownFreshId]
              : [`${stateAfter.conv}-base`];
            if (observed.shownIds.join(",") !== expectedIds.join(",")) {
              errs.push(`shownIds=${observed.shownIds.join(",")} expected=${expectedIds.join(",")}`);
            }
          } else {
            const expectedIds = [`${stateAfter.conv}-done`];
            if (observed.shownIds.join(",") !== expectedIds.join(",")) {
              errs.push(`shownIds=${observed.shownIds.join(",")} expected=${expectedIds.join(",")}`);
            }
          }
          return errs;
        },
      };

      const res = await runMbtAsync(model, seed, { steps });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
    };

    for (let seed = 1; seed <= 30; seed++) {
      await runSeed(seed, 25);
    }

    expect(cov.filterResetOnConvSwitch).toBeGreaterThan(0);
    expect(cov.catchUpRereadOnConvSwitch).toBeGreaterThan(0);
    expect(cov.ownerSwitchDuringReread).toBeGreaterThan(0);
    expect(cov.staleRereadDropped).toBeGreaterThan(0);
    expect(cov.freshRereadApplied).toBeGreaterThan(0);
    expect(cov.rereadFailedKeptBase).toBeGreaterThan(0);
  });
});
