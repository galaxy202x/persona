// @vitest-environment jsdom
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { setToken } from "../../lib/api";
import type { KBDetail } from "../../lib/kb";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";
import { recording } from "./module";
import type { RecordingAuth } from "./RecordingMinutes";
import { useRecordingSpeakers, type SpeakersController } from "./RecordingSpeakersDialog";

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

const jsonResp = (data: unknown, status = 200) =>
  new Response(JSON.stringify(data), { status, headers: { "Content-Type": "application/json" } });

const authFor = (manager: string, owner = "owner"): RecordingAuth => ({
  token: "token",
  tokenOwner: owner,
  headers: { "X-Persona-Manager": manager },
});

function makeDetail(id: string, name = "", rev = 1): KBDetail {
  return {
    kind: "recordings",
    id,
    path: `recordings/${id}`,
    meta: {
      title: `Recording ${id}`,
      kind: "meeting",
      complete: true,
      started_at: "2026-11-10T14:00:00+08:00",
      duration: 600,
      device: "phone",
      language: "en",
      minutes_state: "ready",
      minutes_asked: true,
    },
    segments: [{ start: 0, end: 10, text: "Hello", speaker: "s1" }],
    speakers: {
      state: "ready",
      quality: "ok",
      rev,
      people: [{ id: "s1", name, seconds: 10, lines: 1 }],
    },
  };
}

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 4; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

beforeEach(async () => {
  await initI18n("en", recording.locales!);
  setToken("token", "owner");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.restoreAllMocks();
});

describe("useRecordingSpeakers scope and failed-override fencing", () => {
  it("does not resurrect a failed optimistic edit when returning after switching recordings", async () => {
    const defA = deferred<Response>();
    vi.spyOn(globalThis, "fetch").mockImplementation(() => defA.promise);

    const reload = vi.fn().mockResolvedValue(true);
    let latest!: SpeakersController;

    function Harness({ detail, manager }: { detail: KBDetail; manager: string }) {
      latest = useRecordingSpeakers(detail, authFor(manager), () => true, manager, reload);
      return null;
    }

    const detailA = makeDetail("rec-a", "", 3);
    const detailB = makeDetail("rec-b", "", 3);

    await act(async () => root.render(<Harness detail={detailA} manager="m1" />));
    expect(latest.speakers?.people[0]?.name ?? "").toBe("");

    let editPromise!: Promise<boolean>;
    await act(async () => {
      editPromise = latest.edit([{ op: "name", id: "s1", name: "Alice" }], "Named Alice");
    });
    expect(latest.speakers?.people[0]?.name).toBe("Alice");

    // Navigate away to rec-b while rec-a's POST is still in flight.
    await act(async () => root.render(<Harness detail={detailB} manager="m1" />));

    // rec-a's POST fails on the server while rec-b is active.
    await act(async () => {
      defA.resolve(jsonResp({ error: "server_error" }, 500));
      await editPromise;
    });
    await flush();

    // Returning to rec-a (still rev=3, unnamed on the hub) must NOT resurrect failed "Alice".
    await act(async () => root.render(<Harness detail={detailA} manager="m1" />));
    await flush();
    expect(latest.speakers?.people[0]?.name ?? "").toBe("");
  });

  it("does not resurrect an unsent queued edit when returning after switching recordings", async () => {
    const def1 = deferred<Response>();
    let fetchCount = 0;
    vi.spyOn(globalThis, "fetch").mockImplementation(() => {
      fetchCount += 1;
      return def1.promise;
    });

    const reload = vi.fn().mockResolvedValue(true);
    let latest!: SpeakersController;

    function Harness({ detail, manager }: { detail: KBDetail; manager: string }) {
      latest = useRecordingSpeakers(detail, authFor(manager), () => true, manager, reload);
      return null;
    }

    const detailA = makeDetail("rec-a", "", 3);
    const detailB = makeDetail("rec-b", "", 3);

    await act(async () => root.render(<Harness detail={detailA} manager="m1" />));

    // Queue Edit 1 ("Ada") and Edit 2 ("Grace") on rec-a; only Edit 1 hits the network.
    let p1!: Promise<boolean>;
    let p2!: Promise<boolean>;
    await act(async () => {
      p1 = latest.edit([{ op: "name", id: "s1", name: "Ada" }], "Named Ada");
      p2 = latest.edit([{ op: "name", id: "s1", name: "Grace" }], "Named Grace");
    });
    expect(fetchCount).toBe(1);
    expect(latest.speakers?.people[0]?.name).toBe("Grace");

    // Switch to rec-b before Edit 1 settles.
    await act(async () => root.render(<Harness detail={detailB} manager="m1" />));

    // Edit 1 fails (or finishes before detailA refreshes), and queued Edit 2 sees !valid and is never sent.
    await act(async () => {
      def1.resolve(jsonResp({ speakers: makeDetail("rec-a", "Ada", 4).speakers }));
      await Promise.all([p1, p2]);
    });
    expect(fetchCount).toBe(1);

    // Return to rec-a while cached detail still shows rev=3; unsent "Grace" must NOT be resurrected.
    await act(async () => root.render(<Harness detail={detailA} manager="m1" />));
    await flush();
    expect(latest.speakers?.people[0]?.name ?? "").not.toBe("Grace");
  });

  it("isolates optimistic override, undo state, errors, and settlements across manager switches with the same recording id", async () => {
    const defM1 = deferred<Response>();
    vi.spyOn(globalThis, "fetch").mockImplementation(() => defM1.promise);

    const reload = vi.fn().mockResolvedValue(true);
    let latest!: SpeakersController;

    function Harness({ detail, manager }: { detail: KBDetail; manager: string }) {
      latest = useRecordingSpeakers(detail, authFor(manager), () => true, manager, reload);
      return null;
    }

    const detailM1 = makeDetail("same-id", "", 2);
    const detailM2 = makeDetail("same-id", "Manager2Name", 2);

    await act(async () => root.render(<Harness detail={detailM1} manager="m1" />));
    let pM1!: Promise<boolean>;
    await act(async () => {
      pM1 = latest.edit([{ op: "name", id: "s1", name: "Manager1Optimistic" }], "Named M1");
    });
    expect(latest.speakers?.people[0]?.name).toBe("Manager1Optimistic");

    // Switch to manager m2 with the same recording id.
    await act(async () => root.render(<Harness detail={detailM2} manager="m2" />));
    await flush();
    expect(latest.speakers?.people[0]?.name).toBe("Manager2Name");
    expect(latest.busy).toBe(false);

    // Late m1 settlement must NOT overwrite m2's speakers, undo bar, or error.
    await act(async () => {
      defM1.resolve(
        jsonResp({
          speakers: makeDetail("same-id", "Manager1Saved", 5).speakers,
          undo: [{ op: "name", id: "s1", name: "" }],
        }),
      );
      await pM1;
    });
    await flush();
    expect(latest.speakers?.people[0]?.name).toBe("Manager2Name");
    expect(latest.lastUndo).toBeNull();
    expect(latest.error).toBe("");
  });

  it("keeps edit and undo working after React StrictMode mount-effect replay", async () => {
    const fetchSpy = vi.spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(
        jsonResp({
          speakers: makeDetail("rec-strict", "Alice", 2).speakers,
          undo: [{ op: "name", id: "s1", name: "" }],
        }),
      )
      .mockResolvedValueOnce(
        jsonResp({
          speakers: makeDetail("rec-strict", "", 3).speakers,
          undo: [],
        }),
      );

    const reload = vi.fn().mockResolvedValue(true);
    let latest!: SpeakersController;

    function Harness({ detail, manager }: { detail: KBDetail; manager: string }) {
      latest = useRecordingSpeakers(detail, authFor(manager), () => true, manager, reload);
      return null;
    }

    await act(async () => {
      root.render(
        <StrictMode>
          <Harness detail={makeDetail("rec-strict", "", 1)} manager="m1" />
        </StrictMode>,
      );
    });
    await flush();

    let edited = false;
    await act(async () => {
      edited = await latest.edit([{ op: "name", id: "s1", name: "Alice" }], "Named Alice");
    });
    await flush();
    expect(edited).toBe(true);
    expect(fetchSpy).toHaveBeenCalledTimes(1);
    expect(latest.speakers?.people[0]?.name).toBe("Alice");
    expect(latest.lastUndo).not.toBeNull();

    let undone = false;
    await act(async () => {
      undone = await latest.undo();
    });
    await flush();
    expect(undone).toBe(true);
    expect(fetchSpy).toHaveBeenCalledTimes(2);
    expect(latest.speakers?.people[0]?.name ?? "").toBe("");
    expect(latest.lastUndo).toBeNull();
  });

  it("preserves scope isolation and never resurrects failed or skipped edits across bounded seeded interleavings", async () => {
    interface PendingFetch {
      id: number;
      scope: string;
      visit: number;
      name: string;
      deferred: Deferred<Response>;
    }

    type ScopeSpec = { recId: "rec-a" | "rec-b"; manager: "m1" | "m2" };
    const SCOPES: readonly ScopeSpec[] = [
      { recId: "rec-a", manager: "m1" },
      { recId: "rec-b", manager: "m1" },
      { recId: "rec-a", manager: "m2" },
    ];
    const scopeKeyOf = (sc: ScopeSpec) => `owner\0${sc.manager}\0${sc.recId}`;

    type Action =
      | { kind: "edit"; name: string }
      | { kind: "switch"; target: ScopeSpec }
      | { kind: "settle"; fetchId: number; outcome: "ok" | "error" | "stale_409" };

    interface ServerState {
      rev: number;
      name: string;
    }

    interface ModelState {
      scope: ScopeSpec;
      visit: number;
      server: Record<string, ServerState>;
      /** Authoritative name currently rendered in the active visit's detail/override base. */
      renderedName: string;
      /** Latest hub-acknowledged name known to ackRef for the active scope. */
      ackName: string;
      /** Active visit's in-flight/queued edit names (in order). */
      activeQueue: Array<{ name: string; fetchId: number | null }>;
      pendingFetches: PendingFetch[];
      hasUndo: boolean;
      hasError: boolean;
    }

    const cov = {
      queuedMultipleOnSameScope: 0,
      switchDuringFlight: 0,
      returnedAfterFailedEdit: 0,
      returnedAfterSkippedEdit: 0,
      staleOkDropped: 0,
      staleErrorDropped: 0,
      sameIdDifferentManagerSwitch: 0,
      freshOkApplied: 0,
      freshErrorReverted: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      let latest!: SpeakersController;
      let nextFetchId = 1;
      const pendingById = new Map<number, PendingFetch>();
      const failedScopes = new Set<string>();
      const skippedScopes = new Set<string>();
      let currentVisit = 1;
      let currentScopeKey = scopeKeyOf(SCOPES[0]!);
      let serverState: Record<string, ServerState> = {};
      const reload = vi.fn().mockResolvedValue(true);

      vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
        const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
        const m = /\/recordings\/([^/]+)\/speakers/.exec(url);
        const recId = m ? decodeURIComponent(m[1]!) : "rec-a";
        const hdrs = new Headers(init?.headers);
        const mgr = hdrs.get("X-Persona-Manager") ?? "m1";
        const body = init?.body ? (JSON.parse(String(init.body)) as { ops?: Array<{ name?: string }> }) : {};
        const name = body.ops?.[0]?.name ?? "";
        const d = deferred<Response>();
        const entry: PendingFetch = {
          id: nextFetchId++,
          scope: `owner\0${mgr}\0${recId}`,
          visit: currentVisit,
          name,
          deferred: d,
        };
        pendingById.set(entry.id, entry);
        return d.promise;
      });

      function Harness({ scope, srv }: { scope: ScopeSpec; srv: ServerState }) {
        latest = useRecordingSpeakers(
          makeDetail(scope.recId, srv.name, srv.rev),
          authFor(scope.manager),
          () => true,
          scope.manager,
          reload,
        );
        return null;
      }

      const renderScope = async (scope: ScopeSpec, srv: Record<string, ServerState>) => {
        const key = scopeKeyOf(scope);
        await act(async () => root.render(<Harness scope={scope} srv={srv[key]!} />));
        await flush();
      };

      const model: AsyncMbtModel<ModelState, Action, { shownName: string; busy: boolean; hasUndo: boolean; hasError: boolean }> = {
        name: "recording-speakers-scope-fencing",
        async initial() {
          pendingById.clear();
          failedScopes.clear();
          skippedScopes.clear();
          nextFetchId = 1;
          currentVisit = 1;
          currentScopeKey = scopeKeyOf(SCOPES[0]!);
          serverState = {
            [scopeKeyOf(SCOPES[0]!)]: { rev: 1, name: "InitA1" },
            [scopeKeyOf(SCOPES[1]!)]: { rev: 1, name: "InitB1" },
            [scopeKeyOf(SCOPES[2]!)]: { rev: 1, name: "InitA2" },
          };
          await act(async () => root.unmount());
          root = createRoot(host);
          await renderScope(SCOPES[0]!, serverState);
          return {
            scope: SCOPES[0]!,
            visit: 1,
            server: structuredClone(serverState),
            renderedName: "InitA1",
            ackName: "InitA1",
            activeQueue: [],
            pendingFetches: [],
            hasUndo: false,
            hasError: false,
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          if (s.activeQueue.length < 2) {
            list.push({ kind: "edit", name: rng.pick(["Ada", "Grace", "Lin", "Bo"]) });
          }
          const others = SCOPES.filter((sc) => scopeKeyOf(sc) !== scopeKeyOf(s.scope));
          list.push({ kind: "switch", target: rng.pick(others) });
          if (s.pendingFetches.length > 0) {
            const p = rng.pick(s.pendingFetches);
            list.push({ kind: "settle", fetchId: p.id, outcome: rng.pick(["ok", "error", "stale_409"] as const) });
          }
          return list;
        },
        async step(s: ModelState, action: Action) {
          let next: ModelState = {
            ...s,
            server: structuredClone(s.server),
            activeQueue: [...s.activeQueue],
            pendingFetches: [...s.pendingFetches],
          };

          switch (action.kind) {
            case "edit": {
              const beforePending = new Set(pendingById.keys());
              if (s.activeQueue.length >= 1) cov.queuedMultipleOnSameScope += 1;
              await act(async () => {
                void latest.edit([{ op: "name", id: "s1", name: action.name }], `Named ${action.name}`);
              });
              await flush();
              let startedId: number | null = null;
              for (const [fid, entry] of pendingById) {
                if (!beforePending.has(fid)) {
                  startedId = fid;
                  next.pendingFetches.push(entry);
                }
              }
              next.activeQueue.push({ name: action.name, fetchId: startedId });
              next.hasError = false;
              break;
            }
            case "switch": {
              const fromKey = scopeKeyOf(s.scope);
              const toKey = scopeKeyOf(action.target);
              if (s.scope.recId === action.target.recId && s.scope.manager !== action.target.manager) {
                cov.sameIdDifferentManagerSwitch += 1;
              }
              if (s.activeQueue.length > 0) cov.switchDuringFlight += 1;
              if (s.activeQueue.length > 1) skippedScopes.add(fromKey);
              if (failedScopes.has(toKey)) cov.returnedAfterFailedEdit += 1;
              if (skippedScopes.has(toKey)) cov.returnedAfterSkippedEdit += 1;
              currentVisit += 1;
              currentScopeKey = toKey;
              await renderScope(action.target, next.server);
              next = {
                ...next,
                scope: action.target,
                visit: currentVisit,
                renderedName: next.server[toKey]!.name,
                ackName: next.server[toKey]!.name,
                activeQueue: [],
                hasUndo: false,
                hasError: false,
              };
              break;
            }
            case "settle": {
              const target = next.pendingFetches.find((p) => p.id === action.fetchId)!;
              next.pendingFetches = next.pendingFetches.filter((p) => p.id !== action.fetchId);
              pendingById.delete(action.fetchId);
              const beforePending = new Set(pendingById.keys());
              const isActive = target.scope === currentScopeKey && target.visit === next.visit;
              if (action.outcome === "ok") {
                const srv = next.server[target.scope]!;
                srv.rev += 1;
                srv.name = target.name;
                await act(async () => {
                  target.deferred.resolve(
                    jsonResp({
                      speakers: makeDetail(target.scope.split("\0")[2]!, srv.name, srv.rev).speakers,
                      undo: [{ op: "name", id: "s1", name: "" }],
                    }),
                  );
                });
              } else if (action.outcome === "stale_409") {
                if (!isActive) failedScopes.add(target.scope);
                await act(async () => {
                  target.deferred.resolve(jsonResp({ code: "speakers_stale", error: "stale" }, 409));
                });
              } else {
                if (!isActive) failedScopes.add(target.scope);
                await act(async () => {
                  target.deferred.resolve(jsonResp({ error: "boom" }, 500));
                });
              }
              await flush();
              // Re-render current scope if its server state changed so fromDetail matches authoritative rev.
              if (action.outcome === "ok" && target.scope === currentScopeKey) {
                next.ackName = target.name;
              }
              if (isActive) {
                next.activeQueue.shift();
                // Any next queued edit on the active visit has now entered fetch.
                for (const [fid, entry] of pendingById) {
                  if (!beforePending.has(fid)) {
                    next.pendingFetches.push(entry);
                    if (next.activeQueue[0] && next.activeQueue[0].fetchId === null) {
                      next.activeQueue[0] = { ...next.activeQueue[0], fetchId: fid };
                    }
                  }
                }
                if (action.outcome === "ok") {
                  cov.freshOkApplied += 1;
                  next.renderedName = target.name;
                  next.hasUndo = true;
                  next.hasError = false;
                } else {
                  cov.freshErrorReverted += 1;
                  next.renderedName = next.ackName;
                  next.hasError = true;
                }
              } else {
                // Any newly started fetch from another scope? Must NOT happen for inactive visits!
                for (const [fid, entry] of pendingById) {
                  if (!beforePending.has(fid)) {
                    next.pendingFetches.push(entry);
                  }
                }
                if (action.outcome === "ok") cov.staleOkDropped += 1;
                else cov.staleErrorDropped += 1;
              }
              break;
            }
          }

          return {
            state: next,
            observed: {
              shownName: latest.speakers?.people[0]?.name ?? "",
              busy: latest.busy,
              hasUndo: latest.lastUndo !== null,
              hasError: latest.error !== "",
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          const key = scopeKeyOf(stateAfter.scope);
          const expectedName =
            stateAfter.activeQueue.length > 0
              ? stateAfter.activeQueue[stateAfter.activeQueue.length - 1]!.name
              : stateAfter.renderedName;
          if (observed.shownName !== expectedName) {
            errs.push(`shownName=${observed.shownName} expected=${expectedName} for ${key}`);
          }
          const expectedBusy = stateAfter.activeQueue.length > 0;
          if (observed.busy !== expectedBusy) {
            errs.push(`busy=${String(observed.busy)} expected=${String(expectedBusy)}`);
          }
          if (observed.hasError !== stateAfter.hasError) {
            errs.push(`hasError=${String(observed.hasError)} expected=${String(stateAfter.hasError)}`);
          }
          return errs;
        },
      };

      const res = await runMbtAsync(model, seed, { steps });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
    };

    for (let seed = 1; seed <= 30; seed++) {
      await runSeed(seed, 30);
    }

    expect(cov.queuedMultipleOnSameScope).toBeGreaterThan(0);
    expect(cov.switchDuringFlight).toBeGreaterThan(0);
    expect(cov.returnedAfterFailedEdit).toBeGreaterThan(0);
    expect(cov.returnedAfterSkippedEdit).toBeGreaterThan(0);
    expect(cov.staleOkDropped).toBeGreaterThan(0);
    expect(cov.staleErrorDropped).toBeGreaterThan(0);
    expect(cov.sameIdDifferentManagerSwitch).toBeGreaterThan(0);
    expect(cov.freshOkApplied).toBeGreaterThan(0);
    expect(cov.freshErrorReverted).toBeGreaterThan(0);
  });
});
