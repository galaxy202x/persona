// @vitest-environment jsdom
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { setToken } from "../../lib/api";
import type { DuePatch } from "../../lib/todo-calendar";
import type { Todo } from "../../lib/todos";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";
import type { PersonalCalendarEntry } from "./api";
import { personalTodos } from "./module";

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

const mocks = vi.hoisted(() => ({
  fetchCalendar: vi.fn<
    (from: string, to: string, includeDone: boolean, signal?: AbortSignal, manager?: string) => Promise<{ entries: PersonalCalendarEntry[] }>
  >(),
  lastCalendarProps: null as null | {
    todos: Todo[];
    onMove: (id: string, patch: DuePatch) => Promise<void>;
  },
}));

vi.mock("./api", async (orig) => ({
  ...(await orig<typeof import("./api")>()),
  fetchPersonalCalendar: (from: string, to: string, includeDone: boolean, signal?: AbortSignal, manager?: string) =>
    mocks.fetchCalendar(from, to, includeDone, signal, manager),
}));

vi.mock("../../views/TodoCalendar", () => ({
  TodoCalendar: (props: { todos: Todo[]; onMove: (id: string, patch: DuePatch) => Promise<void> }) => {
    mocks.lastCalendarProps = { todos: props.todos, onMove: props.onMove };
    return (
      <div data-testid="mock-calendar">
        {props.todos.map((todo) => (
          <div key={todo.id} data-todo-id={todo.id} data-due={todo.due_date ?? todo.due_at ?? ""} data-manager={todo.manager ?? ""}>
            {todo.title}
          </div>
        ))}
      </div>
    );
  },
}));

import { PersonalCalendarView } from "./PersonalCalendarView";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const ANCHOR = Date.UTC(2026, 11, 10);

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function makeEntry(id: string, day: string, title = `Task ${id}`): PersonalCalendarEntry {
  return {
    id,
    title,
    day,
    due_at: null,
    all_day: true,
    done: false,
    reminding: false,
  };
}

function todoDue(id: string): string | undefined {
  return mocks.lastCalendarProps?.todos.find((x) => x.id === id)?.due_date ?? undefined;
}

beforeEach(async () => {
  await initI18n("en", personalTodos.locales!);
  setToken("tok-a", "owner-a");
  mocks.fetchCalendar.mockReset();
  mocks.lastCalendarProps = null;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  setToken("");
  vi.restoreAllMocks();
});

describe("PersonalCalendarView move, reload, manager, and credential-owner fencing", () => {
  it("prevents an older out-of-order move from reverting a newer move on the same entry", async () => {
    mocks.fetchCalendar.mockResolvedValue({
      entries: [makeEntry("todo-1", "2026-12-08")],
    });
    const moveDefs: Deferred<boolean>[] = [];
    const onMove = vi.fn(() => {
      const d = deferred<boolean>();
      moveDefs.push(d);
      return d.promise;
    });

    await act(async () => {
      root.render(
        <StrictMode>
          <PersonalCalendarView
            manager="m1"
            refreshSeq={0}
            mode="month"
            anchor={ANCHOR}
            onMode={() => {}}
            onAnchor={() => {}}
            onOpen={() => {}}
            onToggleDone={() => {}}
            onMove={onMove}
            onAdd={() => {}}
            onShowList={() => {}}
          />
        </StrictMode>,
      );
    });
    await flush();
    expect(todoDue("todo-1")).toBe("2026-12-08");

    // Start Move 1 -> Dec 10, then overlapping Move 2 -> Dec 12
    let p1!: Promise<void>;
    let p2!: Promise<void>;
    await act(async () => {
      p1 = mocks.lastCalendarProps!.onMove("todo-1", { due_date: "2026-12-10" });
      p2 = mocks.lastCalendarProps!.onMove("todo-1", { due_date: "2026-12-12" });
    });
    expect(moveDefs).toHaveLength(2);

    // Move 2 settles first -> Dec 12
    await act(async () => {
      moveDefs[1]!.resolve(true);
      await p2;
    });
    await flush();
    expect(todoDue("todo-1")).toBe("2026-12-12");

    // Stale Move 1 settles second -> must NOT revert Dec 12 back to Dec 10
    await act(async () => {
      moveDefs[0]!.resolve(true);
      await p1;
    });
    await flush();
    expect(todoDue("todo-1")).toBe("2026-12-12");
  });

  it("drops a stale move that settles after a fresh calendar reload", async () => {
    const loadDefs: Deferred<{ entries: PersonalCalendarEntry[] }>[] = [];
    mocks.fetchCalendar.mockImplementation(() => {
      const d = deferred<{ entries: PersonalCalendarEntry[] }>();
      loadDefs.push(d);
      return d.promise;
    });
    const moveDef = deferred<boolean>();
    const onMove = vi.fn(() => moveDef.promise);

    const renderView = async (refreshSeq: number) => {
      await act(async () => {
        root.render(
          <PersonalCalendarView
            manager="m1"
            refreshSeq={refreshSeq}
            mode="month"
            anchor={ANCHOR}
            onMode={() => {}}
            onAnchor={() => {}}
            onOpen={() => {}}
            onToggleDone={() => {}}
            onMove={onMove}
            onAdd={() => {}}
            onShowList={() => {}}
          />,
        );
      });
      await flush();
    };

    await renderView(0);
    await act(async () => {
      loadDefs[0]!.resolve({ entries: [makeEntry("todo-1", "2026-12-08")] });
    });
    await flush();
    expect(todoDue("todo-1")).toBe("2026-12-08");

    // Start Move 1 -> Dec 10
    let pMove!: Promise<void>;
    await act(async () => {
      pMove = mocks.lastCalendarProps!.onMove("todo-1", { due_date: "2026-12-10" });
    });

    // Authoritative reload brings back Dec 18 before Move 1 settles
    await renderView(1);
    await act(async () => {
      loadDefs[1]!.resolve({ entries: [makeEntry("todo-1", "2026-12-18")] });
    });
    await flush();
    expect(todoDue("todo-1")).toBe("2026-12-18");

    // Stale Move 1 settles late -> must NOT overwrite authoritative Dec 18 with Dec 10
    await act(async () => {
      moveDef.resolve(true);
      await pMove;
    });
    await flush();
    expect(todoDue("todo-1")).toBe("2026-12-18");
  });

  it("clears entries and ignores late load/move settlements across credentialOwner and manager switches", async () => {
    const loadDefs: Deferred<{ entries: PersonalCalendarEntry[] }>[] = [];
    mocks.fetchCalendar.mockImplementation(() => {
      const d = deferred<{ entries: PersonalCalendarEntry[] }>();
      loadDefs.push(d);
      return d.promise;
    });
    const moveDef = deferred<boolean>();
    const onMove = vi.fn(() => moveDef.promise);

    const renderWithManager = async (manager: string) => {
      await act(async () => {
        root.render(
          <PersonalCalendarView
            manager={manager}
            refreshSeq={0}
            mode="month"
            anchor={ANCHOR}
            onMode={() => {}}
            onAnchor={() => {}}
            onOpen={() => {}}
            onToggleDone={() => {}}
            onMove={onMove}
            onAdd={() => {}}
            onShowList={() => {}}
          />,
        );
      });
      await flush();
    };

    await renderWithManager("m1");
    await act(async () => {
      loadDefs[0]!.resolve({ entries: [makeEntry("shared-id", "2026-12-08", "OwnerA Task")] });
    });
    await flush();
    expect(todoDue("shared-id")).toBe("2026-12-08");

    // Start a move under owner-a/m1
    let pMove!: Promise<void>;
    await act(async () => {
      pMove = mocks.lastCalendarProps!.onMove("shared-id", { due_date: "2026-12-11" });
    });

    // Switch credential owner to owner-b while a load is in flight for owner-a
    const oldLoadCount = loadDefs.length;
    await act(async () => {
      setToken("tok-b", "owner-b");
    });
    await flush();
    expect(mocks.lastCalendarProps!.todos).toEqual([]);
    expect(loadDefs.length).toBeGreaterThan(oldLoadCount);

    // Resolve owner-b's calendar with Dec 20
    await act(async () => {
      loadDefs[loadDefs.length - 1]!.resolve({ entries: [makeEntry("shared-id", "2026-12-20", "OwnerB Task")] });
    });
    await flush();
    expect(todoDue("shared-id")).toBe("2026-12-20");

    // Late move from owner-a resolves -> must NOT overwrite owner-b's Dec 20
    await act(async () => {
      moveDef.resolve(true);
      await pMove;
    });
    await flush();
    expect(todoDue("shared-id")).toBe("2026-12-20");
  });

  it("preserves entry dates and scope isolation across bounded seeded load/move/switch interleavings", async () => {
    type Scope = { owner: "owner-a" | "owner-b"; manager: "m1" | "m2" };
    const SCOPES: readonly Scope[] = [
      { owner: "owner-a", manager: "m1" },
      { owner: "owner-a", manager: "m2" },
      { owner: "owner-b", manager: "m1" },
    ];
    const scopeKeyOf = (sc: Scope) => `${sc.owner}\0${sc.manager}`;
    const DAYS = ["2026-12-08", "2026-12-10", "2026-12-12", "2026-12-15"] as const;

    interface PendingLoad {
      id: number;
      scope: string;
      seq: number;
      signal?: AbortSignal;
      deferred: Deferred<{ entries: PersonalCalendarEntry[] }>;
    }

    interface PendingMove {
      id: number;
      scope: string;
      epoch: number;
      moveSeq: number;
      targetDay: string;
      deferred: Deferred<boolean>;
    }

    type Action =
      | { kind: "switch_scope"; scope: Scope }
      | { kind: "refresh" }
      | { kind: "resolve_load"; loadId: number; day: string }
      | { kind: "start_move"; day: string }
      | { kind: "resolve_move"; moveId: number; ok: boolean };

    interface ModelState {
      scope: Scope;
      refreshSeq: number;
      loadSeq: number;
      moveEpoch: number;
      moveSeq: number;
      shownDay: string | null;
      pendingLoads: PendingLoad[];
      pendingMoves: PendingMove[];
    }

    const cov = {
      overlappingMoves: 0,
      staleMoveDroppedByNewerMove: 0,
      staleMoveDroppedByReload: 0,
      staleMoveDroppedByScope: 0,
      freshMoveApplied: 0,
      staleLoadDropped: 0,
      freshLoadApplied: 0,
    };

    for (let seed = 1; seed <= 25; seed++) {
      let nextLoadId = 1;
      let nextMoveId = 1;
      let activeScopeKey = scopeKeyOf(SCOPES[0]!);
      let modelLoadSeq = 0;
      let modelMoveEpoch = 0;
      let modelMoveSeq = 0;
      let loadQueue: PendingLoad[] = [];
      let moveQueue: PendingMove[] = [];

      mocks.fetchCalendar.mockImplementation((_from, _to, _done, signal) => {
        const d = deferred<{ entries: PersonalCalendarEntry[] }>();
        const rec: PendingLoad = {
          id: nextLoadId++,
          scope: activeScopeKey,
          seq: ++modelLoadSeq,
          signal,
          deferred: d,
        };
        loadQueue.push(rec);
        return d.promise;
      });

      const onMove = vi.fn((_entry: PersonalCalendarEntry, patch: DuePatch) => {
        const d = deferred<boolean>();
        const rec: PendingMove = {
          id: nextMoveId++,
          scope: activeScopeKey,
          epoch: modelMoveEpoch,
          moveSeq: ++modelMoveSeq,
          targetDay: patch.due_date!,
          deferred: d,
        };
        moveQueue.push(rec);
        return d.promise;
      });

      const renderCurrent = async (manager: string, refreshSeq: number) => {
        await act(async () => {
          root.render(
            <PersonalCalendarView
              manager={manager}
              refreshSeq={refreshSeq}
              mode="month"
              anchor={ANCHOR}
              onMode={() => {}}
              onAnchor={() => {}}
              onOpen={() => {}}
              onToggleDone={() => {}}
              onMove={onMove}
              onAdd={() => {}}
              onShowList={() => {}}
            />,
          );
        });
        await flush();
      };

      const model: AsyncMbtModel<ModelState, Action, { shownDay: string | null }> = {
        name: "personal-calendar-move-and-load-fencing",
        async initial() {
          nextLoadId = 1;
          nextMoveId = 1;
          activeScopeKey = scopeKeyOf(SCOPES[0]!);
          modelLoadSeq = 0;
          modelMoveEpoch = 0;
          modelMoveSeq = 0;
          loadQueue = [];
          moveQueue = [];
          await act(async () => root.unmount());
          root = createRoot(host);
          setToken("tok-a", "owner-a");
          await renderCurrent("m1", 0);
          const firstLoad = loadQueue.shift()!;
          return {
            scope: SCOPES[0]!,
            refreshSeq: 0,
            loadSeq: firstLoad.seq,
            moveEpoch: 0,
            moveSeq: 0,
            shownDay: null,
            pendingLoads: [firstLoad],
            pendingMoves: [],
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          const others = SCOPES.filter((sc) => scopeKeyOf(sc) !== scopeKeyOf(s.scope));
          list.push({ kind: "switch_scope", scope: rng.pick(others) });
          list.push({ kind: "refresh" });
          if (s.pendingLoads.length > 0) {
            const p = rng.pick(s.pendingLoads);
            list.push({ kind: "resolve_load", loadId: p.id, day: rng.pick(DAYS) });
            const latest = s.pendingLoads.find((l) => l.seq === s.loadSeq);
            if (latest) list.push({ kind: "resolve_load", loadId: latest.id, day: rng.pick(DAYS) });
          }
          if (s.shownDay !== null) {
            list.push({ kind: "start_move", day: rng.pick(DAYS) });
            list.push({ kind: "start_move", day: rng.pick(DAYS) });
          }
          if (s.pendingMoves.length > 0) {
            const m = rng.pick(s.pendingMoves);
            list.push({ kind: "resolve_move", moveId: m.id, ok: rng.bool(0.8) });
          }
          return list;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = {
            ...s,
            pendingLoads: [...s.pendingLoads],
            pendingMoves: [...s.pendingMoves],
          };

          switch (action.kind) {
            case "switch_scope": {
              const nextKey = scopeKeyOf(action.scope);
              activeScopeKey = nextKey;
              modelMoveEpoch += 1;
              modelMoveSeq = 0;
              await act(async () => {
                setToken(action.scope.owner === "owner-a" ? "tok-a" : "tok-b", action.scope.owner);
              });
              await renderCurrent(action.scope.manager, s.refreshSeq);
              while (loadQueue.length > 0) next.pendingLoads.push(loadQueue.shift()!);
              next.scope = action.scope;
              next.loadSeq = modelLoadSeq;
              next.moveEpoch = modelMoveEpoch;
              next.moveSeq = 0;
              next.shownDay = null;
              break;
            }
            case "refresh": {
              next.refreshSeq = s.refreshSeq + 1;
              await renderCurrent(s.scope.manager, next.refreshSeq);
              while (loadQueue.length > 0) next.pendingLoads.push(loadQueue.shift()!);
              next.loadSeq = modelLoadSeq;
              break;
            }
            case "resolve_load": {
              const req = next.pendingLoads.find((l) => l.id === action.loadId)!;
              next.pendingLoads = next.pendingLoads.filter((l) => l.id !== action.loadId);
              const isFresh = req.scope === activeScopeKey && req.seq === s.loadSeq && !req.signal?.aborted;
              await act(async () => {
                req.deferred.resolve({ entries: [makeEntry("todo-1", action.day)] });
              });
              await flush();
              if (isFresh) {
                cov.freshLoadApplied += 1;
                modelMoveEpoch += 1;
                modelMoveSeq = 0;
                next.moveEpoch = modelMoveEpoch;
                next.moveSeq = 0;
                next.shownDay = action.day;
              } else {
                cov.staleLoadDropped += 1;
              }
              break;
            }
            case "start_move": {
              if (s.pendingMoves.some((m) => m.scope === activeScopeKey && m.epoch === s.moveEpoch)) {
                cov.overlappingMoves += 1;
              }
              await act(async () => {
                void mocks.lastCalendarProps!.onMove("todo-1", { due_date: action.day });
              });
              await flush();
              const started = moveQueue.shift()!;
              next.moveSeq = started.moveSeq;
              next.pendingMoves.push(started);
              break;
            }
            case "resolve_move": {
              const req = next.pendingMoves.find((m) => m.id === action.moveId)!;
              next.pendingMoves = next.pendingMoves.filter((m) => m.id !== action.moveId);
              await act(async () => {
                req.deferred.resolve(action.ok);
              });
              await flush();
              if (action.ok) {
                if (req.scope !== activeScopeKey) {
                  cov.staleMoveDroppedByScope += 1;
                } else if (req.epoch !== s.moveEpoch) {
                  cov.staleMoveDroppedByReload += 1;
                } else if (req.moveSeq !== s.moveSeq) {
                  cov.staleMoveDroppedByNewerMove += 1;
                } else {
                  cov.freshMoveApplied += 1;
                  next.shownDay = req.targetDay;
                }
              }
              break;
            }
          }

          return {
            state: next,
            observed: { shownDay: todoDue("todo-1") ?? null },
          };
        },
        invariants({ stateAfter, observed }) {
          if (observed.shownDay !== stateAfter.shownDay) {
            return [`shownDay=${String(observed.shownDay)} expected=${String(stateAfter.shownDay)}`];
          }
          return [];
        },
      };

      const res = await runMbtAsync(model, seed, { steps: 30 });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
    }

    expect(cov.overlappingMoves).toBeGreaterThan(0);
    expect(cov.staleMoveDroppedByNewerMove).toBeGreaterThan(0);
    expect(cov.staleMoveDroppedByReload).toBeGreaterThan(0);
    expect(cov.staleMoveDroppedByScope).toBeGreaterThan(0);
    expect(cov.freshMoveApplied).toBeGreaterThan(0);
    expect(cov.staleLoadDropped).toBeGreaterThan(0);
    expect(cov.freshLoadApplied).toBeGreaterThan(0);
  });
});
