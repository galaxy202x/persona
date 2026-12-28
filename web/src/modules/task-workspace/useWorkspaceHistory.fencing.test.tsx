// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { credentialOwner, setToken } from "../../lib/api";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";
import * as apiModule from "./api";
import {
  useWorkspaceHistoryFeed,
  type UseWorkspaceHistoryOptions,
  type WorkspaceHistoryFeed,
} from "./useWorkspaceHistory";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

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

function makeItem(id: string): apiModule.WorkspaceHistoryItem {
  return {
    id,
    title: `Task ${id}`,
    phase: "done",
    updated_at: "2026-12-10T00:00:00Z",
    direction_id: "",
    direction_label: "",
    part_of: "",
    parent_title: "",
  };
}

function switchCredentialFromAnotherTab(nextToken: string): void {
  const prev = localStorage.getItem("persona.token");
  localStorage.setItem("persona.token", nextToken);
  localStorage.setItem("jarvis.token", nextToken);
  window.dispatchEvent(new StorageEvent("storage", {
    key: "persona.token",
    oldValue: prev,
    newValue: nextToken,
    storageArea: localStorage,
  }));
}

async function flush(): Promise<void> {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

let container: HTMLDivElement;
let root: Root;
let seq = 0;

beforeEach(() => {
  localStorage.clear();
  setToken(`wh-owner-a-${++seq}`);
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
  vi.restoreAllMocks();
});

function mountFeed(initial: UseWorkspaceHistoryOptions) {
  let latest!: WorkspaceHistoryFeed;

  function Harness({ opts }: { opts: UseWorkspaceHistoryOptions }) {
    latest = useWorkspaceHistoryFeed(opts);
    return null;
  }

  const rerender = (opts: UseWorkspaceHistoryOptions) => {
    act(() => {
      root.render(<Harness opts={opts} />);
    });
  };

  rerender(initial);
  return {
    get current() {
      return latest;
    },
    rerender,
  };
}

describe("useWorkspaceHistoryFeed concurrency and credential fencing", () => {
  it("deduplicates synchronous double loadMore() and retry() calls without aborting the active cursor fetch", async () => {
    const page2 = deferred<apiModule.WorkspaceHistoryPage>();
    const page2Retry = deferred<apiModule.WorkspaceHistoryPage>();
    const signals: (AbortSignal | undefined)[] = [];

    const fetchSpy = vi.spyOn(apiModule, "fetchWorkspaceHistory").mockImplementation((params = {}) => {
      signals.push(params.signal);
      if (!params.cursor) {
        return Promise.resolve({
          items: [makeItem("p1-a")],
          total_count: 3,
          next_cursor: "cur-1",
        });
      }
      if (signals.length === 2) return page2.promise;
      return page2Retry.promise;
    });

    const owner = credentialOwner();
    const h = mountFeed({
      enabled: true,
      status: "done",
      repositories: [],
      q: "",
      manager: "mgr-1",
      owner,
      refreshKey: 0,
    });
    await flush();
    expect(fetchSpy).toHaveBeenCalledTimes(1);
    expect(h.current.nextCursor).toBe("cur-1");

    // Synchronous double invocation before React commits loadingMore=true must NOT abort request #1 or fire request #2.
    act(() => {
      h.current.loadMore();
      h.current.loadMore();
    });
    expect(fetchSpy).toHaveBeenCalledTimes(2);
    expect(signals[1]?.aborted).toBe(false);

    // Fail page 2 so errorSource becomes "more", then double-invoke retry() synchronously.
    await act(async () => {
      page2.reject(new Error("page 2 transient failure"));
    });
    await flush();
    expect(h.current.error).toBeInstanceOf(Error);

    act(() => {
      h.current.retry();
      h.current.retry();
    });
    expect(fetchSpy).toHaveBeenCalledTimes(3);
    expect(signals[2]?.aborted).toBe(false);

    await act(async () => {
      page2Retry.resolve({
        items: [makeItem("p2-a")],
        total_count: 3,
        next_cursor: undefined,
      });
    });
    await flush();
    expect(h.current.items.map((x) => x.id)).toEqual(["p1-a", "p2-a"]);
    expect(h.current.loadingMore).toBe(false);
  });

  it("clears items, aborts in-flight requests, and blocks stale loadMore on cross-tab credential switches before parent updates owner prop", async () => {
    const page2 = deferred<apiModule.WorkspaceHistoryPage>();
    const signals: (AbortSignal | undefined)[] = [];
    const fetchSpy = vi.spyOn(apiModule, "fetchWorkspaceHistory").mockImplementation((params = {}) => {
      signals.push(params.signal);
      if (!params.cursor) {
        return Promise.resolve({
          items: [makeItem(`item-${params.owner ?? ""}`)],
          total_count: 2,
          next_cursor: `cur-${params.owner ?? ""}`,
        });
      }
      return page2.promise;
    });

    const ownerA = credentialOwner();
    const baseOpts: UseWorkspaceHistoryOptions = {
      enabled: true,
      status: "done",
      repositories: [],
      q: "",
      manager: "mgr-1",
      owner: ownerA,
      refreshKey: 0,
    };

    const h = mountFeed(baseOpts);
    await flush();
    expect(h.current.items.map((x) => x.id)).toEqual([`item-${ownerA}`]);

    // Start loadMore under Owner A.
    act(() => {
      h.current.loadMore();
    });
    expect(fetchSpy).toHaveBeenCalledTimes(2);
    const loadMoreSignalA = signals[1]!;
    expect(loadMoreSignalA.aborted).toBe(false);

    // Cross-tab credential switch BEFORE parent updates `owner` prop.
    await act(async () => {
      switchCredentialFromAnotherTab(`wh-owner-b-${++seq}`);
    });
    await flush();

    // Owner A's in-flight loadMore must be aborted, Owner A's items cleared immediately, and no wasted request fired for stale ownerA.
    expect(loadMoreSignalA.aborted).toBe(true);
    expect(h.current.items).toEqual([]);
    expect(h.current.totalCount).toBeNull();
    expect(h.current.nextCursor).toBeUndefined();
    expect(fetchSpy).toHaveBeenCalledTimes(2);

    // Calling loadMore while parent still passes stale ownerA must do nothing.
    act(() => {
      h.current.loadMore();
    });
    expect(fetchSpy).toHaveBeenCalledTimes(2);

    // Late resolution of Owner A's page 2 must be ignored.
    await act(async () => {
      page2.resolve({
        items: [makeItem("owner-a-stale-page2")],
        total_count: 2,
        next_cursor: undefined,
      });
    });
    await flush();
    expect(h.current.items).toEqual([]);

    // Once parent passes updated ownerB, page 1 loads cleanly for Owner B.
    const ownerB = credentialOwner();
    h.rerender({ ...baseOpts, owner: ownerB });
    await flush();
    expect(fetchSpy).toHaveBeenCalledTimes(3);
    expect(h.current.items.map((x) => x.id)).toEqual([`item-${ownerB}`]);

    // Pre-storage-event localStorage write blocks loadMore synchronously without issuing a request.
    const nextToken = `wh-owner-c-${++seq}`;
    localStorage.setItem("persona.token", nextToken);
    localStorage.setItem("jarvis.token", nextToken);
    act(() => {
      h.current.loadMore();
    });
    await flush();
    expect(fetchSpy).toHaveBeenCalledTimes(3);
    expect(h.current.items).toEqual([]);
  });

  it("maintains pagination single-flight and credential isolation invariants across bounded seeded interleavings", async () => {
    interface PendingReq {
      id: number;
      kind: "page1" | "more";
      ownerId: string;
      ownerSeq: number;
      direction: string;
      cursor: string | undefined;
      signal: AbortSignal | undefined;
      d: Deferred<apiModule.WorkspaceHistoryPage>;
    }

    type Dir = "dir-a" | "dir-b";
    type Action =
      | { kind: "toggleEnabled"; enabled: boolean }
      | { kind: "changeDirection"; direction: Dir }
      | { kind: "refresh" }
      | { kind: "doubleLoadMore" }
      | { kind: "retry" }
      | { kind: "switchOwner"; crossTab: boolean; syncProp: boolean }
      | { kind: "syncOwnerProp" }
      | { kind: "settle"; reqId: number; ok: boolean };

    interface ModelState {
      enabled: boolean;
      direction: Dir;
      refreshKey: number;
      ownerSeq: number;
      liveOwnerId: string;
      propOwnerId: string;
      storedDirection: Dir | null;
      storedItems: string[];
      storedCursor: string | undefined;
      storedErrorSource: "initial" | "more" | null;
      loading: boolean;
      loadingMore: boolean;
      activePage1Id: number | null;
      activeMoreId: number | null;
      pending: PendingReq[];
    }

    const cov = {
      doubleLoadMoreDeduped: 0,
      crossTabSwitchWithoutPropSync: 0,
      propSyncedAfterSwitch: 0,
      stalePage1Dropped: 0,
      staleMoreDropped: 0,
      sameOwnerMoreSucceeded: 0,
      sameOwnerMoreFailedAndRetried: 0,
      disableMidFlight: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      vi.restoreAllMocks();
      let ownerCounter = 1;
      let nextReqId = 1;
      const allReqs = new Map<number, PendingReq>();
      const capturedIds = new Set<number>();

      vi.spyOn(apiModule, "fetchWorkspaceHistory").mockImplementation((params = {}) => {
        const d = deferred<apiModule.WorkspaceHistoryPage>();
        const req: PendingReq = {
          id: nextReqId++,
          kind: params.cursor ? "more" : "page1",
          ownerId: params.owner ?? "",
          ownerSeq: ownerCounter,
          direction: params.direction ?? "",
          cursor: params.cursor,
          signal: params.signal,
          d,
        };
        allReqs.set(req.id, req);
        return d.promise;
      });

      let feed!: ReturnType<typeof mountFeed>;
      let curOpts!: UseWorkspaceHistoryOptions;

      const collectNewReqs = (): PendingReq[] => {
        const created: PendingReq[] = [];
        for (const [id, req] of allReqs) {
          if (!capturedIds.has(id)) {
            capturedIds.add(id);
            created.push(req);
          }
        }
        return created;
      };

      const model: AsyncMbtModel<
        ModelState,
        Action,
        {
          items: string[];
          nextCursor: string | undefined;
          loading: boolean;
          loadingMore: boolean;
          hasError: boolean;
          foreignLeak: boolean;
          duplicateActiveMore: boolean;
        }
      > = {
        name: "workspace-history-fencing",
        async initial() {
          allReqs.clear();
          capturedIds.clear();
          nextReqId = 1;
          ownerCounter = 1;
          await act(async () => root.unmount());
          root = createRoot(container);
          setToken(`mbt-wh-owner-${seed}-${ownerCounter}`);
          const initialOwner = credentialOwner();
          curOpts = {
            enabled: true,
            status: "done",
            direction: "dir-a",
            repositories: [],
            q: "",
            manager: "mgr-1",
            owner: initialOwner,
            refreshKey: 0,
          };
          feed = mountFeed(curOpts);
          const created = collectNewReqs();
          expect(created).toHaveLength(1);
          return {
            enabled: true,
            direction: "dir-a",
            refreshKey: 0,
            ownerSeq: ownerCounter,
            liveOwnerId: initialOwner,
            propOwnerId: initialOwner,
            storedDirection: "dir-a",
            storedItems: [],
            storedCursor: undefined,
            storedErrorSource: null,
            loading: true,
            loadingMore: false,
            activePage1Id: created[0]!.id,
            activeMoreId: null,
            pending: [...created],
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          const visibleMatch = s.storedDirection === s.direction;
          const visibleCursor = visibleMatch ? s.storedCursor : undefined;
          const visibleError = visibleMatch ? s.storedErrorSource : null;
          if (s.propOwnerId !== s.liveOwnerId) {
            list.push({ kind: "syncOwnerProp" });
          }
          list.push({ kind: "toggleEnabled", enabled: !s.enabled });
          const otherDir: Dir = s.direction === "dir-a" ? "dir-b" : "dir-a";
          list.push({ kind: "changeDirection", direction: otherDir });
          if (s.enabled && s.propOwnerId === s.liveOwnerId) {
            list.push({ kind: "refresh" });
            if (visibleCursor && !s.loading && !s.loadingMore) {
              list.push({ kind: "doubleLoadMore" });
              list.push({ kind: "doubleLoadMore" });
            }
            if (visibleError !== null) {
              list.push({ kind: "retry" });
              list.push({ kind: "retry" });
            }
          }
          list.push({ kind: "switchOwner", crossTab: rng.bool(), syncProp: rng.bool() });
          if (s.pending.length > 0) {
            const active = s.pending.filter((r) => r.id === s.activePage1Id || r.id === s.activeMoreId);
            const staleMore = s.pending.filter((r) => r.kind === "more" && r.id !== s.activeMoreId);
            if (active.length > 0) {
              const a = rng.pick(active);
              list.push({ kind: "settle", reqId: a.id, ok: true });
              list.push({ kind: "settle", reqId: a.id, ok: false });
            }
            const otherPool = staleMore.length > 0 ? staleMore : s.pending;
            const r = rng.pick(otherPool);
            list.push({ kind: "settle", reqId: r.id, ok: rng.bool() });
          }
          return list;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = {
            ...s,
            storedItems: [...s.storedItems],
            pending: [...s.pending],
          };

          switch (action.kind) {
            case "toggleEnabled": {
              if (!action.enabled && (s.loading || s.loadingMore)) cov.disableMidFlight += 1;
              curOpts = { ...curOpts, enabled: action.enabled };
              feed.rerender(curOpts);
              const created = collectNewReqs();
              next.enabled = action.enabled;
              next.pending.push(...created);
              if (!action.enabled) {
                next.loading = false;
                next.loadingMore = false;
                next.activePage1Id = null;
                next.activeMoreId = null;
              } else if (s.propOwnerId === s.liveOwnerId) {
                expect(created).toHaveLength(1);
                if (s.storedDirection !== s.direction) {
                  next.storedDirection = s.direction;
                  next.storedItems = [];
                  next.storedCursor = undefined;
                }
                next.storedErrorSource = null;
                next.loading = true;
                next.loadingMore = false;
                next.activePage1Id = created[0]!.id;
                next.activeMoreId = null;
              }
              break;
            }
            case "changeDirection": {
              curOpts = { ...curOpts, direction: action.direction };
              feed.rerender(curOpts);
              const created = collectNewReqs();
              next.direction = action.direction;
              next.loadingMore = false;
              next.activeMoreId = null;
              next.pending.push(...created);
              if (s.enabled && s.propOwnerId === s.liveOwnerId) {
                expect(created).toHaveLength(1);
                next.storedDirection = action.direction;
                next.storedItems = [];
                next.storedCursor = undefined;
                next.storedErrorSource = null;
                next.loading = true;
                next.activePage1Id = created[0]!.id;
              } else {
                expect(created).toHaveLength(0);
                next.loading = false;
                next.activePage1Id = null;
              }
              break;
            }
            case "refresh": {
              curOpts = { ...curOpts, refreshKey: s.refreshKey + 1 };
              feed.rerender(curOpts);
              const created = collectNewReqs();
              expect(created).toHaveLength(1);
              next.refreshKey = s.refreshKey + 1;
              next.loading = true;
              next.loadingMore = false;
              next.storedErrorSource = null;
              next.activePage1Id = created[0]!.id;
              next.activeMoreId = null;
              next.pending.push(...created);
              break;
            }
            case "doubleLoadMore": {
              act(() => {
                feed.current.loadMore();
                feed.current.loadMore();
              });
              const created = collectNewReqs();
              expect(created).toHaveLength(1);
              expect(created[0]!.signal?.aborted).toBe(false);
              cov.doubleLoadMoreDeduped += 1;
              next.loadingMore = true;
              next.storedErrorSource = null;
              next.activeMoreId = created[0]!.id;
              next.pending.push(...created);
              break;
            }
            case "retry": {
              const visibleMatch = s.storedDirection === s.direction;
              const retryingMore = visibleMatch && s.storedErrorSource === "more" && s.storedItems.length > 0 && Boolean(s.storedCursor);
              act(() => {
                feed.current.retry();
              });
              const created = collectNewReqs();
              expect(created).toHaveLength(1);
              next.pending.push(...created);
              if (retryingMore) {
                cov.sameOwnerMoreFailedAndRetried += 1;
                next.loadingMore = true;
                next.storedErrorSource = null;
                next.activeMoreId = created[0]!.id;
              } else {
                next.loading = true;
                next.loadingMore = false;
                next.storedErrorSource = null;
                next.activePage1Id = created[0]!.id;
                next.activeMoreId = null;
              }
              break;
            }
            case "switchOwner": {
              ownerCounter += 1;
              const nextToken = `mbt-wh-owner-${seed}-${ownerCounter}`;
              await act(async () => {
                if (action.crossTab) switchCredentialFromAnotherTab(nextToken);
                else setToken(nextToken);
              });
              await flush();
              const newOwnerId = credentialOwner();
              next.ownerSeq = ownerCounter;
              next.liveOwnerId = newOwnerId;
              next.storedDirection = null;
              next.storedItems = [];
              next.storedCursor = undefined;
              next.storedErrorSource = null;
              next.loading = false;
              next.loadingMore = false;
              next.activePage1Id = null;
              next.activeMoreId = null;
              if (action.syncProp) {
                curOpts = { ...curOpts, owner: newOwnerId };
                feed.rerender(curOpts);
                const created = collectNewReqs();
                next.propOwnerId = newOwnerId;
                next.pending.push(...created);
                if (s.enabled) {
                  expect(created).toHaveLength(1);
                  next.storedDirection = s.direction;
                  next.loading = true;
                  next.activePage1Id = created[0]!.id;
                }
              } else {
                if (action.crossTab) cov.crossTabSwitchWithoutPropSync += 1;
                expect(collectNewReqs()).toHaveLength(0);
              }
              break;
            }
            case "syncOwnerProp": {
              cov.propSyncedAfterSwitch += 1;
              curOpts = { ...curOpts, owner: s.liveOwnerId };
              feed.rerender(curOpts);
              const created = collectNewReqs();
              next.propOwnerId = s.liveOwnerId;
              next.pending.push(...created);
              if (s.enabled) {
                expect(created).toHaveLength(1);
                next.storedDirection = s.direction;
                next.loading = true;
                next.activePage1Id = created[0]!.id;
              }
              break;
            }
            case "settle": {
              const req = next.pending.find((r) => r.id === action.reqId)!;
              next.pending = next.pending.filter((r) => r.id !== action.reqId);
              const isActivePage1 = req.id === s.activePage1Id && !req.signal?.aborted && req.ownerId === s.liveOwnerId;
              const isActiveMore = req.id === s.activeMoreId && !req.signal?.aborted && req.ownerId === s.liveOwnerId;

              await act(async () => {
                if (action.ok) {
                  const idPrefix = `${req.ownerId}:${req.direction}:${req.kind}:${req.id}`;
                  req.d.resolve({
                    items: [makeItem(idPrefix)],
                    total_count: 2,
                    next_cursor: req.kind === "page1" ? `cur-${req.id}` : undefined,
                  });
                } else {
                  req.d.reject(new Error(`Synthetic ${req.kind} error`));
                }
              });
              await flush();

              if (isActivePage1) {
                next.activePage1Id = null;
                next.loading = false;
                if (action.ok) {
                  next.storedDirection = s.direction;
                  next.storedItems = [`${req.ownerId}:${req.direction}:page1:${req.id}`];
                  next.storedCursor = `cur-${req.id}`;
                  next.storedErrorSource = null;
                } else {
                  next.storedErrorSource = "initial";
                }
              } else if (isActiveMore) {
                next.activeMoreId = null;
                next.loadingMore = false;
                if (action.ok) {
                  cov.sameOwnerMoreSucceeded += 1;
                  const newId = `${req.ownerId}:${req.direction}:more:${req.id}`;
                  if (!next.storedItems.includes(newId)) next.storedItems.push(newId);
                  next.storedCursor = undefined;
                  next.storedErrorSource = null;
                } else {
                  next.storedErrorSource = "more";
                }
              } else {
                if (req.kind === "page1") cov.stalePage1Dropped += 1;
                else cov.staleMoreDropped += 1;
              }
              break;
            }
          }

          const observedItems = feed.current.items.map((x) => x.id);
          const foreignLeak = observedItems.some(
            (id) => !id.startsWith(`${next.liveOwnerId}:${next.direction}:`),
          );
          const activeMoreCount = next.pending.filter(
            (r) => r.kind === "more" && !r.signal?.aborted && r.ownerId === next.liveOwnerId,
          ).length;

          return {
            state: next,
            observed: {
              items: observedItems,
              nextCursor: feed.current.nextCursor,
              loading: feed.current.loading,
              loadingMore: feed.current.loadingMore,
              hasError: feed.current.error !== null,
              foreignLeak,
              duplicateActiveMore: activeMoreCount > 1,
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          const visibleMatch = stateAfter.storedDirection === stateAfter.direction;
          const expectItems = visibleMatch ? stateAfter.storedItems : [];
          const expectCursor = visibleMatch ? stateAfter.storedCursor : undefined;
          const expectLoading = visibleMatch ? stateAfter.loading : false;
          const expectLoadingMore = visibleMatch ? stateAfter.loadingMore : false;
          const expectHasError = visibleMatch ? stateAfter.storedErrorSource !== null : false;
          if (observed.foreignLeak) errs.push(`foreignLeak in items=${JSON.stringify(observed.items)}`);
          if (observed.duplicateActiveMore) errs.push("duplicate active loadMore request");
          if (JSON.stringify(observed.items) !== JSON.stringify(expectItems)) {
            errs.push(`items=${JSON.stringify(observed.items)} expected=${JSON.stringify(expectItems)}`);
          }
          if (observed.nextCursor !== expectCursor) {
            errs.push(`nextCursor=${String(observed.nextCursor)} expected=${String(expectCursor)}`);
          }
          if (observed.loading !== expectLoading) {
            errs.push(`loading=${String(observed.loading)} expected=${String(expectLoading)}`);
          }
          if (observed.loadingMore !== expectLoadingMore) {
            errs.push(`loadingMore=${String(observed.loadingMore)} expected=${String(expectLoadingMore)}`);
          }
          if (observed.hasError !== expectHasError) {
            errs.push(`hasError=${String(observed.hasError)} expected=${String(expectHasError)}`);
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

    expect(cov.doubleLoadMoreDeduped).toBeGreaterThan(0);
    expect(cov.crossTabSwitchWithoutPropSync).toBeGreaterThan(0);
    expect(cov.propSyncedAfterSwitch).toBeGreaterThan(0);
    expect(cov.stalePage1Dropped).toBeGreaterThan(0);
    expect(cov.staleMoreDropped).toBeGreaterThan(0);
    expect(cov.sameOwnerMoreSucceeded).toBeGreaterThan(0);
    expect(cov.sameOwnerMoreFailedAndRetried).toBeGreaterThan(0);
    expect(cov.disableMidFlight).toBeGreaterThan(0);
  });
});
