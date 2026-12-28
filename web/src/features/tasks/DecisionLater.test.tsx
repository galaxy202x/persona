// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { ApiError, credentialOwner, setToken } from "../../lib/api";
import { setRosterDefault } from "../../lib/manager-choice";
import { getState, putTodo, reset } from "../../lib/store";
import type { Todo, TodoDecisionLater, TodoDecisionLaterReceipt } from "../../lib/todos";
import { runMbtAsync, type AsyncMbtModel } from "../../test/mbt-engine";
import { useDecisionLater } from "./DecisionLater";

type ToastAction = { label: string; durationMs?: number; run: () => unknown };

const mocks = vi.hoisted(() => ({
  api: vi.fn(),
  toast: vi.fn(),
  refreshTodos: vi.fn(async () => {}),
}));

vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return { ...real, api: mocks.api };
});

vi.mock("../../lib/store", async (orig) => {
  const real = await orig<typeof import("../../lib/store")>();
  return { ...real, refreshTodos: mocks.refreshTodos };
});

vi.mock("../../ui/atoms", async (orig) => {
  const real = await orig<typeof import("../../ui/atoms")>();
  return { ...real, toast: mocks.toast };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type Deferred<T> = { promise: Promise<T>; resolve: (v: T) => void; reject: (e: unknown) => void };
function defer<T>(): Deferred<T> {
  let resolve!: (v: T) => void;
  let reject!: (e: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const makeTodo = (id: string, round: string, manager = "assistant"): Todo => ({
  id,
  manager,
  title: `Todo ${id}`,
  created_at: round,
  updated_at: round,
  ask: { outcome: "decide", asked_at: round, verdict: "Choose" },
});

const makeReceipt = (round: string, tag: string): TodoDecisionLater => ({
  round_at: round,
  later_until: "2026-12-20T09:00:00Z",
  receipt: tag as TodoDecisionLaterReceipt,
});

const settle = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

type HookSnapshot = ReturnType<typeof useDecisionLater>;

function Harness({
  id,
  manager,
  round,
  core,
  onSaved,
  onPending,
  capture,
}: {
  id?: string;
  manager?: string;
  round?: string;
  core?: { canWrite: boolean };
  onSaved?: (value: TodoDecisionLater | undefined) => void;
  onPending?: (pending: boolean) => void;
  capture: (snap: HookSnapshot) => void;
}) {
  const snap = useDecisionLater({ id, manager, round, core, onSaved, onPending });
  capture(snap);
  return <span data-busy={String(snap.busy)} data-can={String(snap.canDefer)} />;
}

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  reset();
  setToken("owner-a");
  setRosterDefault("assistant");
  Object.assign(getState(), { features: ["todo_decision_later"] });
  mocks.api.mockReset();
  mocks.toast.mockReset();
  mocks.refreshTodos.mockClear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  setToken("");
  reset();
});

describe("useDecisionLater concurrency and scope fencing", () => {
  it("isolates busy state and admission across task switches so an in-flight write on task A neither blocks nor clears task B", async () => {
    const round = "2026-12-10T08:00:00Z";
    putTodo(makeTodo("task-a", round), true);
    putTodo(makeTodo("task-b", round), true);

    const reqA = defer<TodoDecisionLater>();
    const reqB = defer<TodoDecisionLater>();
    mocks.api
      .mockImplementationOnce(() => reqA.promise)
      .mockImplementationOnce(() => reqB.promise);

    let snap!: HookSnapshot;
    const renderFor = (id: string) =>
      act(() => {
        root.render(<Harness id={id} manager="assistant" round={round} capture={(s) => { snap = s; }} />);
      });

    renderFor("task-a");
    expect(snap.busy).toBe(false);

    // Start deferring task A.
    act(() => snap.defer());
    expect(snap.busy).toBe(true);
    expect(mocks.api).toHaveBeenCalledTimes(1);

    // Switch the same view to task B while task A's PUT is still in flight.
    renderFor("task-b");
    expect(snap.busy).toBe(false);

    // Task B must be allowed to defer immediately without waiting for task A.
    act(() => snap.defer());
    expect(mocks.api).toHaveBeenCalledTimes(2);
    expect(snap.busy).toBe(true);

    // Task A's PUT settles while task B's PUT is still in flight: task B must remain busy and protected from duplicates.
    await act(async () => { reqA.resolve(makeReceipt(round, "r-a")); });
    await settle();
    expect(snap.busy).toBe(true);

    // Duplicate defer click on task B while its PUT is still in flight must be suppressed.
    act(() => snap.defer());
    expect(mocks.api).toHaveBeenCalledTimes(2);

    await act(async () => { reqB.resolve(makeReceipt(round, "r-b")); });
    await settle();
    expect(snap.busy).toBe(false);
  });

  it("allows task A's toast Undo to run while task B is writing, without mutating task B's busy state", async () => {
    const round = "2026-12-10T08:00:00Z";
    putTodo(makeTodo("task-a", round), true);
    putTodo(makeTodo("task-b", round), true);

    const receiptA = makeReceipt(round, "r-a");
    const reqB = defer<TodoDecisionLater>();
    const undoA = defer<void>();

    mocks.api
      .mockResolvedValueOnce(receiptA) // PUT task-a
      .mockImplementationOnce(() => reqB.promise) // PUT task-b
      .mockImplementationOnce(() => undoA.promise); // DELETE task-a (Undo)

    let snap!: HookSnapshot;
    const renderFor = (id: string) =>
      act(() => {
        root.render(<Harness id={id} manager="assistant" round={round} capture={(s) => { snap = s; }} />);
      });

    renderFor("task-a");
    act(() => snap.defer());
    await settle();
    expect(getState().todos.find((x) => x.id === "task-a")?.decision_later).toEqual(receiptA);

    const toastAction = mocks.toast.mock.calls.at(-1)?.[2] as ToastAction | undefined;
    expect(toastAction?.run).toBeTypeOf("function");

    // Switch to task B and start deferring task B.
    renderFor("task-b");
    act(() => snap.defer());
    expect(snap.busy).toBe(true);

    // Clicking Undo on task A's toast must fire task A's DELETE even though task B is busy.
    act(() => { void toastAction!.run(); });
    expect(mocks.api).toHaveBeenCalledTimes(3);
    expect(mocks.api.mock.calls[2]![0]).toContain("/todos/task-a/decision-later");
    expect(mocks.api.mock.calls[2]![1]?.method).toBe("DELETE");

    // Task A's Undo settling must NOT clear task B's busy indicator.
    await act(async () => { undoA.resolve(undefined); });
    await settle();
    expect(snap.busy).toBe(true);
    expect(getState().todos.find((x) => x.id === "task-a")?.decision_later).toBeUndefined();

    // Clean up task B.
    await act(async () => { reqB.resolve(makeReceipt(round, "r-b")); });
    await settle();
    expect(snap.busy).toBe(false);
  });

  it("deduplicates concurrent resume and toast Undo across separate hook instances for the same target", async () => {
    const round = "2026-12-10T08:00:00Z";
    const receiptA = makeReceipt(round, "r-shared");
    putTodo(makeTodo("task-a", round), true);

    const delA = defer<void>();
    mocks.api
      .mockResolvedValueOnce(receiptA) // PUT from card instance
      .mockImplementationOnce(() => delA.promise); // shared DELETE

    let cardSnap!: HookSnapshot;
    let detailSnap!: HookSnapshot;

    await act(async () => {
      root.render(
        <>
          <Harness id="task-a" manager="assistant" round={round} capture={(s) => { cardSnap = s; }} />
          <Harness id="task-a" manager="assistant" round={round} capture={(s) => { detailSnap = s; }} />
        </>,
      );
    });

    act(() => cardSnap.defer());
    await settle();
    const toastAction = mocks.toast.mock.calls.at(-1)?.[2] as ToastAction;

    // Trigger both Resume from the detail instance and Undo from the toast at the same time.
    act(() => {
      detailSnap.resume(receiptA);
      void toastAction.run();
    });
    expect(mocks.api).toHaveBeenCalledTimes(2);
    expect(detailSnap.busy).toBe(true);
    expect(cardSnap.busy).toBe(true);

    await act(async () => { delA.resolve(undefined); });
    await settle();
    expect(detailSnap.busy).toBe(false);
    expect(cardSnap.busy).toBe(false);
  });

  it("preserves per-scope admission, busy, and undo invariants across seeded interleavings", async () => {
    type PendingWrite = {
      reqId: number;
      scopeKey: string;
      owner: string;
      id: string;
      round: string;
      method: "PUT" | "DELETE";
      receipt?: TodoDecisionLater;
      deferred: Deferred<TodoDecisionLater | undefined>;
      settled: boolean;
    };

    type ToastEntry = {
      owner: string;
      id: string;
      round: string;
      receipt: TodoDecisionLater;
      run: () => unknown;
    };

    type RefState = {
      token: string;
      owner: string;
      shownId: string;
      shownRound: string;
      mounted: boolean;
      activeKeys: Set<string>;
      pending: PendingWrite[];
      toasts: ToastEntry[];
      apiCount: number;
      nextReqId: number;
      todoLater: Map<string, TodoDecisionLater | undefined>;
      snap: HookSnapshot | null;
      hostEl: HTMLDivElement;
      rootEl: Root;
    };

    type Action =
      | { kind: "defer" }
      | { kind: "resume" }
      | { kind: "toast-undo"; toastIndex: number }
      | { kind: "settle"; reqId: number; ok: boolean }
      | { kind: "switch-target"; id: string; round: string }
      | { kind: "switch-owner" }
      | { kind: "toggle-mount" };

    type Observed = {
      busyOk: boolean;
      apiCount: number;
      expectedApiCount: number;
      storeOk: boolean;
    };

    const cov = {
      concurrentDifferentTargets: 0,
      duplicateSameTargetBlocked: 0,
      toastUndoWhileOtherBusy: 0,
      toastUndoAfterUnmount: 0,
      staleSettlementAfterOwnerSwitch: 0,
      writeFailureRecovered: 0,
      resumeSucceeded: 0,
    };

    const IDS = ["t1", "t2"] as const;
    const ROUNDS = ["2026-12-10T08:00:00Z", "2026-12-10T09:00:00Z"] as const;
    const OWNERS = ["owner-a", "owner-b"] as const;

    const keyOf = (owner: string, id: string, round: string) => `${owner}\0todos\0assistant\0${id}\0${round}`;
    let activeState: RefState | null = null;

    const renderHarness = (s: RefState) => {
      act(() => {
        if (!s.mounted) {
          s.rootEl.render(null);
          s.snap = null;
        } else {
          s.rootEl.render(
            <Harness
              id={s.shownId}
              manager="assistant"
              round={s.shownRound}
              capture={(snap) => { s.snap = snap; }}
            />,
          );
        }
      });
    };

    const model: AsyncMbtModel<RefState, Action, Observed> = {
      name: "decision-later-scope-fencing",
      initial: () => {
        reset();
        setToken("owner-a");
        setRosterDefault("assistant");
        Object.assign(getState(), { features: ["todo_decision_later"] });
        mocks.api.mockReset();
        mocks.toast.mockReset();

        const hostEl = document.createElement("div");
        document.body.append(hostEl);
        const rootEl = createRoot(hostEl);

        for (const id of IDS) putTodo(makeTodo(id, ROUNDS[0]), true);

        const pendingQueue: Array<Deferred<TodoDecisionLater | undefined>> = [];
        mocks.api.mockImplementation(() => {
          const next = pendingQueue.shift();
          if (!next) throw new Error("unexpected api call");
          return next.promise;
        });

        const s: RefState & { _q?: typeof pendingQueue } = {
          token: "owner-a",
          owner: credentialOwner(),
          shownId: IDS[0],
          shownRound: ROUNDS[0],
          mounted: true,
          activeKeys: new Set(),
          pending: [],
          toasts: [],
          apiCount: 0,
          nextReqId: 0,
          todoLater: new Map(IDS.map((id) => [id, undefined])),
          snap: null,
          hostEl,
          rootEl,
          _q: pendingQueue,
        };
        activeState = s;
        renderHarness(s);
        return s;
      },
      actions: (s, rng) => {
        const list: Action[] = [];
        const open = s.pending.filter((p) => !p.settled);
        if (s.mounted && open.length < 4) {
          list.push({ kind: "defer" }, { kind: "defer" }, { kind: "defer" });
          list.push({ kind: "resume" }, { kind: "resume" });
        }
        if (s.toasts.length > 0 && open.length < 4) {
          list.push({ kind: "toast-undo", toastIndex: rng.int(s.toasts.length) });
          list.push({ kind: "toast-undo", toastIndex: rng.int(s.toasts.length) });
        }
        if (open.length > 0) {
          for (let i = 0; i < 6; i++) {
            const p = rng.pick(open);
            list.push({ kind: "settle", reqId: p.reqId, ok: rng.bool(0.65) });
          }
        }
        list.push({ kind: "switch-target", id: rng.pick(IDS), round: rng.pick(ROUNDS) });
        list.push({ kind: "switch-target", id: rng.pick(IDS), round: rng.pick(ROUNDS) });
        list.push({ kind: "toggle-mount" });
        list.push({ kind: "switch-owner" });
        return list;
      },
      step: async (s, action) => {
        const q = (s as RefState & { _q: Array<Deferred<TodoDecisionLater | undefined>> })._q;

        if (action.kind === "defer") {
          const sk = keyOf(s.owner, s.shownId, s.shownRound);
          if (s.activeKeys.has(sk)) {
            cov.duplicateSameTargetBlocked++;
            act(() => s.snap!.defer());
          } else {
            if (s.activeKeys.size > 0) cov.concurrentDifferentTargets++;
            const d = defer<TodoDecisionLater | undefined>();
            q.push(d);
            s.activeKeys.add(sk);
            s.apiCount++;
            s.pending.push({
              reqId: ++s.nextReqId,
              scopeKey: sk,
              owner: s.owner,
              id: s.shownId,
              round: s.shownRound,
              method: "PUT",
              deferred: d,
              settled: false,
            });
            act(() => s.snap!.defer());
          }
        } else if (action.kind === "resume") {
          const sk = keyOf(s.owner, s.shownId, s.shownRound);
          const rec = s.todoLater.get(s.shownId) ?? makeReceipt(s.shownRound, `rec-${s.nextReqId}`);
          if (s.activeKeys.has(sk)) {
            cov.duplicateSameTargetBlocked++;
            act(() => s.snap!.resume(rec));
          } else {
            if (s.activeKeys.size > 0) cov.concurrentDifferentTargets++;
            const d = defer<TodoDecisionLater | undefined>();
            q.push(d);
            s.activeKeys.add(sk);
            s.apiCount++;
            s.pending.push({
              reqId: ++s.nextReqId,
              scopeKey: sk,
              owner: s.owner,
              id: s.shownId,
              round: s.shownRound,
              method: "DELETE",
              receipt: rec,
              deferred: d,
              settled: false,
            });
            act(() => s.snap!.resume(rec));
          }
        } else if (action.kind === "toast-undo") {
          const entry = s.toasts[action.toastIndex]!;
          const sk = keyOf(entry.owner, entry.id, entry.round);
          const sameOwner = entry.owner === s.owner;
          if (!sameOwner || s.activeKeys.has(sk)) {
            if (sameOwner) cov.duplicateSameTargetBlocked++;
            act(() => { void entry.run(); });
          } else {
            if (!s.mounted) cov.toastUndoAfterUnmount++;
            if (s.activeKeys.size > 0) cov.toastUndoWhileOtherBusy++;
            const d = defer<TodoDecisionLater | undefined>();
            q.push(d);
            s.activeKeys.add(sk);
            s.apiCount++;
            s.pending.push({
              reqId: ++s.nextReqId,
              scopeKey: sk,
              owner: entry.owner,
              id: entry.id,
              round: entry.round,
              method: "DELETE",
              receipt: entry.receipt,
              deferred: d,
              settled: false,
            });
            act(() => { void entry.run(); });
          }
        } else if (action.kind === "settle") {
          const req = s.pending.find((p) => p.reqId === action.reqId)!;
          req.settled = true;
          const sameOwner = req.owner === s.owner;
          const toastsBefore = mocks.toast.mock.calls.length;
          if (action.ok) {
            if (req.method === "PUT") {
              const value = makeReceipt(req.round, `r-${req.reqId}`);
              if (sameOwner) {
                const row = getState().todos.find((x) => x.id === req.id);
                if (row && row.ask?.asked_at === req.round) s.todoLater.set(req.id, value);
              } else {
                cov.staleSettlementAfterOwnerSwitch++;
              }
              await act(async () => { req.deferred.resolve(value); });
              await settle();
              if (sameOwner && mocks.toast.mock.calls.length > toastsBefore) {
                const actObj = mocks.toast.mock.calls.at(-1)?.[2] as ToastAction | undefined;
                if (actObj?.run) {
                  s.toasts.push({ owner: req.owner, id: req.id, round: req.round, receipt: value, run: actObj.run });
                  if (s.toasts.length > 4) s.toasts.shift();
                }
              }
            } else {
              if (sameOwner) {
                cov.resumeSucceeded++;
                const row = getState().todos.find((x) => x.id === req.id);
                if (row && row.ask?.asked_at === req.round && row.decision_later?.receipt === req.receipt?.receipt) {
                  s.todoLater.set(req.id, undefined);
                }
              } else {
                cov.staleSettlementAfterOwnerSwitch++;
              }
              await act(async () => { req.deferred.resolve(undefined); });
              await settle();
            }
          } else {
            if (sameOwner) cov.writeFailureRecovered++;
            else cov.staleSettlementAfterOwnerSwitch++;
            await act(async () => { req.deferred.reject(new ApiError(503, "busy", {})); });
            await settle();
          }
          s.activeKeys.delete(req.scopeKey);
        } else if (action.kind === "switch-target") {
          s.shownId = action.id;
          s.shownRound = action.round;
          const cur = getState().todos.find((x) => x.id === action.id);
          if (!cur || cur.ask?.asked_at !== action.round) {
            act(() => putTodo({ ...makeTodo(action.id, action.round), decision_later: undefined }, true));
            s.todoLater.set(action.id, undefined);
          }
          if (s.mounted) renderHarness(s);
        } else if (action.kind === "toggle-mount") {
          s.mounted = !s.mounted;
          renderHarness(s);
        } else if (action.kind === "switch-owner") {
          const nextToken = s.token === OWNERS[0] ? OWNERS[1] : OWNERS[0];
          s.token = nextToken;
          act(() => setToken(nextToken));
          s.owner = credentialOwner();
          if (s.mounted) renderHarness(s);
        }

        await settle();
        const curKey = keyOf(s.owner, s.shownId, s.shownRound);
        const busyOk = !s.mounted || s.snap?.busy === s.activeKeys.has(curKey);
        let storeOk = true;
        for (const id of IDS) {
          const actual = getState().todos.find((x) => x.id === id)?.decision_later;
          const expected = s.todoLater.get(id);
          if (JSON.stringify(actual) !== JSON.stringify(expected)) storeOk = false;
        }
        return {
          state: s,
          observed: {
            busyOk,
            apiCount: mocks.api.mock.calls.length,
            expectedApiCount: s.apiCount,
            storeOk,
          },
        };
      },
      invariants: ({ observed }) => {
        const errs: string[] = [];
        if (!observed.busyOk) errs.push("busy state disagreed with per-scope activeWrites");
        if (observed.apiCount !== observed.expectedApiCount) {
          errs.push(`api call count mismatch: actual=${observed.apiCount} expected=${observed.expectedApiCount}`);
        }
        if (!observed.storeOk) errs.push("store decision_later disagreed with reference model");
        return errs;
      },
    };

    for (let seed = 1; seed <= 60; seed++) {
      try {
        const res = await runMbtAsync(model, seed, { steps: 45 });
        if (!res.ok) {
          throw new Error(`seed=${seed} step=${res.violation?.stepIndex} action=${JSON.stringify(res.violation?.action)}: ${res.violation?.message}`);
        }
      } finally {
        const current = activeState as RefState | null;
        if (current) {
          await act(async () => {
            for (const p of current.pending) {
              if (!p.settled) {
                p.settled = true;
                p.deferred.resolve(undefined);
              }
            }
          });
          await settle();
          await act(async () => current.rootEl.unmount());
          current.hostEl.remove();
          activeState = null;
        }
      }
    }

    expect(cov.concurrentDifferentTargets).toBeGreaterThan(0);
    expect(cov.duplicateSameTargetBlocked).toBeGreaterThan(0);
    expect(cov.toastUndoWhileOtherBusy).toBeGreaterThan(0);
    expect(cov.toastUndoAfterUnmount).toBeGreaterThan(0);
    expect(cov.staleSettlementAfterOwnerSwitch).toBeGreaterThan(0);
    expect(cov.writeFailureRecovered).toBeGreaterThan(0);
    expect(cov.resumeSucceeded).toBeGreaterThan(0);
  });
});
