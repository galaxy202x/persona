// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { setToken } from "../../lib/api";
import { runMbtAsync } from "../../test/mbt-engine";
import { recording } from "./module";
import { useMinutesDays, useMinutesRequests, type RecordingAuth } from "./RecordingMinutes";

const toastSpy = vi.hoisted(() => vi.fn());
vi.mock("../../ui/atoms", async (original) => ({
  ...(await original<typeof import("../../ui/atoms")>()),
  toast: toastSpy,
}));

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

interface PendingFetch {
  id: number;
  url: string;
  method: string;
  authHeader: string;
  managerHeader: string;
  signal: AbortSignal | undefined;
  d: Deferred<Response>;
  settled: boolean;
}

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

async function flush(): Promise<void> {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

let fetches: PendingFetch[];
let nextFetchId: number;
let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en", recording.locales!);
  localStorage.clear();
  setToken("minutes-owner-A");
  toastSpy.mockReset();
  fetches = [];
  nextFetchId = 1;
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const headers = new Headers(init?.headers);
      const d = deferred<Response>();
      fetches.push({
        id: nextFetchId++,
        url,
        method: init?.method ?? "GET",
        authHeader: headers.get("Authorization") ?? "",
        managerHeader: headers.get("X-Persona-Manager") ?? "",
        signal: init?.signal ?? undefined,
        d,
        settled: false,
      });
      return d.promise;
    }),
  );
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("RecordingMinutes auth/manager scope fencing", () => {
  it("resets busy, inFlight, and needsRefresh when auth owner or manager changes on the same recording id, and blocks stale settlement interference", async () => {
    let latest!: ReturnType<typeof useMinutesRequests>;
    let refreshImpl: () => Promise<boolean> = async () => true;
    const onSaved = vi.fn();
    const refreshCalls: string[] = [];

    function Harness({ id, auth }: { id: string; auth: RecordingAuth }) {
      const scopeTag = `${id}|${auth.tokenOwner}|${auth.headers["X-Persona-Manager"]}`;
      latest = useMinutesRequests({
        id,
        version: 1,
        pending: false,
        auth,
        current: () => true,
        refresh: () => {
          refreshCalls.push(scopeTag);
          return refreshImpl();
        },
        onSaved,
      });
      return null;
    }

    const authA1: RecordingAuth = { token: "tok-A", tokenOwner: "owner-A", headers: { "X-Persona-Manager": "mgr-1" } };
    const authB1: RecordingAuth = { token: "tok-B", tokenOwner: "owner-B", headers: { "X-Persona-Manager": "mgr-1" } };
    const authB2: RecordingAuth = { token: "tok-B", tokenOwner: "owner-B", headers: { "X-Persona-Manager": "mgr-2" } };

    // 1. Start a POST on Owner A / mgr-1 on rec-1.
    act(() => root.render(<Harness id="rec-1" auth={authA1} />));
    let pA!: Promise<void>;
    await act(async () => {
      pA = latest.run();
    });
    expect(latest.busy).toBe(true);
    expect(fetches).toHaveLength(1);
    const postA = fetches[0]!;
    expect(postA.authHeader).toBe("Bearer tok-A");

    // 2. Switch credential owner to Owner B on the SAME recording id while postA is still in flight.
    act(() => root.render(<Harness id="rec-1" auth={authB1} />));
    expect(latest.busy).toBe(false);
    expect(latest.needsRefresh).toBe(false);

    // Owner B must be able to submit immediately while Owner A's postA is still pending.
    let pB!: Promise<void>;
    await act(async () => {
      pB = latest.run();
    });
    expect(latest.busy).toBe(true);
    expect(fetches).toHaveLength(2);
    const postB = fetches[1]!;
    expect(postB.authHeader).toBe("Bearer tok-B");

    // 3. Owner A's postA settles late (error 500): must NOT toast, call refresh/onSaved, or unlock Owner B's active busy state!
    await act(async () => {
      postA.settled = true;
      postA.d.resolve(json({ error: "stale A failure" }, 500));
      await pA;
    });
    await flush();
    expect(toastSpy).not.toHaveBeenCalled();
    expect(refreshCalls).toEqual([]);
    expect(onSaved).not.toHaveBeenCalled();
    expect(latest.busy).toBe(true);

    // 4. Owner B's postB succeeds, then its readback refresh returns false -> needsRefresh becomes true.
    refreshImpl = async () => false;
    await act(async () => {
      postB.settled = true;
      postB.d.resolve(json({ ok: true }));
      await pB;
    });
    await flush();
    expect(latest.busy).toBe(false);
    expect(latest.needsRefresh).toBe(true);

    // 5. Switch manager to mgr-2 on the SAME recording id and owner: needsRefresh must reset immediately and allow a write.
    refreshImpl = async () => true;
    act(() => root.render(<Harness id="rec-1" auth={authB2} />));
    expect(latest.needsRefresh).toBe(false);
    expect(latest.busy).toBe(false);

    let pB2!: Promise<void>;
    await act(async () => {
      pB2 = latest.run();
    });
    expect(fetches).toHaveLength(3);
    const postB2 = fetches[2]!;
    expect(postB2.managerHeader).toBe("mgr-2");
    await act(async () => {
      postB2.settled = true;
      postB2.d.resolve(json({ ok: true }));
      await pB2;
    });
    await flush();
    expect(latest.busy).toBe(false);
    expect(latest.needsRefresh).toBe(false);
    expect(onSaved).toHaveBeenCalledTimes(1);
  });

  it("useMinutesDays clears retention days synchronously on auth/manager/trimmedAt changes, aborts stale /assistant reads, and drops late responses", async () => {
    let days: unknown = Symbol("unset");

    function Harness({ trimmedAt, auth }: { trimmedAt?: string; auth: RecordingAuth }) {
      days = useMinutesDays(trimmedAt, auth, () => true);
      return null;
    }

    const authA: RecordingAuth = { token: "tok-A", tokenOwner: "owner-A", headers: { "X-Persona-Manager": "mgr-1" } };
    const authB: RecordingAuth = { token: "tok-B", tokenOwner: "owner-B", headers: { "X-Persona-Manager": "mgr-1" } };
    const authB2: RecordingAuth = { token: "tok-B", tokenOwner: "owner-B", headers: { "X-Persona-Manager": "mgr-2" } };

    // Account A trimmed recording loads minutes_days: 0 ("kept forever").
    act(() => root.render(<Harness trimmedAt="2026-11-01T00:00:00Z" auth={authA} />));
    expect(days).toBeUndefined();
    expect(fetches).toHaveLength(1);
    const reqA = fetches[0]!;
    await act(async () => {
      reqA.settled = true;
      reqA.d.resolve(json({ minutes_days: 0 }));
    });
    await flush();
    expect(days).toBe(0);

    // Switch to Account B on a trimmed recording: must NOT flash Account A's 0 ("kept forever").
    act(() => root.render(<Harness trimmedAt="2026-11-01T00:00:00Z" auth={authB} />));
    expect(days).toBeUndefined();
    expect(fetches).toHaveLength(2);
    const reqB1 = fetches[1]!;
    expect(reqB1.authHeader).toBe("Bearer tok-B");

    // Switch manager to mgr-2 before reqB1 settles: reqB1 must abort and mgr-2 must fetch immediately.
    act(() => root.render(<Harness trimmedAt="2026-11-01T00:00:00Z" auth={authB2} />));
    expect(days).toBeUndefined();
    expect(reqB1.signal?.aborted).toBe(true);
    expect(fetches).toHaveLength(3);
    const reqB2 = fetches[2]!;
    expect(reqB2.managerHeader).toBe("mgr-2");

    // Late resolution of reqB1 must be ignored.
    await act(async () => {
      reqB1.settled = true;
      reqB1.d.resolve(json({ minutes_days: 999 }));
    });
    await flush();
    expect(days).toBeUndefined();

    // Resolving reqB2 commits 30.
    await act(async () => {
      reqB2.settled = true;
      reqB2.d.resolve(json({ minutes_days: 30 }));
    });
    await flush();
    expect(days).toBe(30);

    // Clearing trimmedAt resets days immediately.
    act(() => root.render(<Harness trimmedAt={undefined} auth={authB2} />));
    expect(days).toBeUndefined();
  });

  it("MBT: preserves write/readback isolation, lock hygiene, and retention-day fencing under seeded interleavings", async () => {
    const cov = {
      ownerSwitched: 0,
      managerSwitched: 0,
      idSwitched: 0,
      staleWriteDropped: 0,
      staleRefreshDropped: 0,
      newScopeWriteWhileOldInFlight: 0,
      needsRefreshResetOnScopeSwitch: 0,
      freshWriteSaved: 0,
      daysResetOnScopeSwitch: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      fetches = [];
      nextFetchId = 1;
      toastSpy.mockReset();

      let curId: "r1" | "r2" = "r1";
      let curOwner: "A" | "B" = "A";
      let curMgr: "m1" | "m2" = "m1";
      let curEpoch = 1;
      let curScope = `${curId}|${curOwner}|${curMgr}`;
      let activeWriteScope: string | null = null;
      let activeWriteEpoch: number | null = null;
      let activeNeedsRefresh = false;

      interface PendingRefresh {
        scope: string;
        epoch: number;
        d: Deferred<boolean>;
        settled: boolean;
      }
      const pendingRefreshes: PendingRefresh[] = [];
      const savedEvents: Array<{ scope: string; epoch: number }> = [];
      let foreignSavedViolation: string | null = null;
      let foreignToastViolation: string | null = null;

      toastSpy.mockImplementation(() => {
        // Any toast emitted when the active scope has no active write/readback is a cross-scope leak.
        if (activeWriteScope !== curScope || activeWriteEpoch !== curEpoch) {
          foreignToastViolation = `stale toast fired under ${curScope} epoch ${curEpoch}`;
        }
      });

      let latestReq!: ReturnType<typeof useMinutesRequests>;
      let latestDays: unknown;

      function Harness({
        id,
        auth,
        scope,
        epoch,
      }: {
        id: string;
        auth: RecordingAuth;
        scope: string;
        epoch: number;
      }) {
        latestReq = useMinutesRequests({
          id,
          version: 1,
          pending: false,
          auth,
          current: () => true,
          refresh: () => {
            const d = deferred<boolean>();
            pendingRefreshes.push({ scope, epoch, d, settled: false });
            return d.promise;
          },
          onSaved: () => {
            if (scope !== curScope || epoch !== curEpoch) {
              foreignSavedViolation = `onSaved from ${scope} epoch ${epoch} fired under ${curScope} epoch ${curEpoch}`;
            }
            savedEvents.push({ scope, epoch });
          },
        });
        latestDays = useMinutesDays(id === "r1" ? "2026-11-01T00:00:00Z" : "2026-11-02T00:00:00Z", auth, () => true);
        return null;
      }

      const renderCur = () => {
        const auth: RecordingAuth = {
          token: `tok-${curOwner}`,
          tokenOwner: `owner-${curOwner}`,
          headers: { "X-Persona-Manager": curMgr },
        };
        act(() => {
          root.render(<Harness id={curId} auth={auth} scope={curScope} epoch={curEpoch} />);
        });
      };

      interface TrackedFetch {
        req: PendingFetch;
        scope: string;
        epoch: number;
        expectedDays: number;
      }
      const tracked: TrackedFetch[] = [];
      let captured = 0;
      const daysForScope = (scope: string) => {
        let h = 1;
        for (let i = 0; i < scope.length; i++) h = (h * 31 + scope.charCodeAt(i)) % 900 + 10;
        return h;
      };
      const capture = () => {
        while (captured < fetches.length) {
          tracked.push({
            req: fetches[captured]!,
            scope: curScope,
            epoch: curEpoch,
            expectedDays: daysForScope(curScope),
          });
          captured += 1;
        }
      };

      renderCur();
      capture();

      const switchTo = (kind: "owner" | "manager" | "id") => {
        const hadNeedsRefresh = latestReq.needsRefresh;
        const hadDays = latestDays !== undefined;
        if (kind === "owner") {
          curOwner = curOwner === "A" ? "B" : "A";
          cov.ownerSwitched += 1;
        } else if (kind === "manager") {
          curMgr = curMgr === "m1" ? "m2" : "m1";
          cov.managerSwitched += 1;
        } else {
          curId = curId === "r1" ? "r2" : "r1";
          cov.idSwitched += 1;
        }
        curScope = `${curId}|${curOwner}|${curMgr}`;
        curEpoch += 1;
        activeWriteScope = null;
        activeWriteEpoch = null;
        activeNeedsRefresh = false;
        renderCur();
        capture();
        if (hadNeedsRefresh) cov.needsRefreshResetOnScopeSwitch += 1;
        if (hadDays && latestDays === undefined) cov.daysResetOnScopeSwitch += 1;
      };

      type Action =
        | { type: "switchOwner" }
        | { type: "switchManager" }
        | { type: "switchId" }
        | { type: "runMinutes" }
        | { type: "retryRefresh" }
        | { type: "settleLatestPost"; outcome: "ok" | "stale" | "err" }
        | { type: "settleLatestRefresh"; outcome: "true" | "false" | "throw" }
        | { type: "settlePost"; index: number; outcome: "ok" | "stale" | "err" }
        | { type: "settleRefresh"; index: number; outcome: "true" | "false" | "throw" }
        | { type: "settleAssistant"; index: number; ok: boolean };

      const result = await runMbtAsync<Record<string, never>, Action, Record<string, never>>(
        {
          name: "recording.minutes.fencing",
          initial: () => ({}),
          actions: (_state, rng) => {
            const pendingPosts = tracked.filter((t) => t.req.method === "POST" && !t.req.settled);
            const pendingAsst = tracked.filter((t) => t.req.method === "GET" && !t.req.settled);
            const openRefreshes = pendingRefreshes.filter((r) => !r.settled);
            const hasCurPost = pendingPosts.some((t) => t.scope === curScope && t.epoch === curEpoch);
            const hasCurRefresh = openRefreshes.some((r) => r.scope === curScope && r.epoch === curEpoch);
            const choices: Action[] = [
              { type: "switchOwner" },
              { type: "switchManager" },
              { type: "switchId" },
              { type: "runMinutes" },
              { type: "runMinutes" },
            ];
            if (activeNeedsRefresh && activeWriteScope === null) {
              choices.push({ type: "retryRefresh" });
            }
            if (hasCurPost) {
              choices.push(
                { type: "settleLatestPost", outcome: "ok" },
                { type: "settleLatestPost", outcome: "ok" },
                { type: "settleLatestPost", outcome: "stale" },
                { type: "settleLatestPost", outcome: "err" },
              );
            }
            if (hasCurRefresh) {
              choices.push(
                { type: "settleLatestRefresh", outcome: "true" },
                { type: "settleLatestRefresh", outcome: "true" },
                { type: "settleLatestRefresh", outcome: "false" },
                { type: "settleLatestRefresh", outcome: "throw" },
              );
            }
            if (pendingPosts.length > 0) {
              const idx = rng.int(pendingPosts.length);
              const outcomes: Array<"ok" | "stale" | "err"> = ["ok", "stale", "err"];
              choices.push({ type: "settlePost", index: idx, outcome: outcomes[rng.int(outcomes.length)]! });
            }
            if (openRefreshes.length > 0) {
              const idx = rng.int(openRefreshes.length);
              const outcomes: Array<"true" | "false" | "throw"> = ["true", "false", "throw"];
              choices.push({ type: "settleRefresh", index: idx, outcome: outcomes[rng.int(outcomes.length)]! });
            }
            if (pendingAsst.length > 0) {
              const idx = rng.int(pendingAsst.length);
              choices.push({ type: "settleAssistant", index: idx, ok: rng.int(4) !== 0 });
            }
            return choices;
          },
          step: async (state, action) => {
            if (action.type === "switchOwner") {
              switchTo("owner");
            } else if (action.type === "switchManager") {
              switchTo("manager");
            } else if (action.type === "switchId") {
              switchTo("id");
            } else if (action.type === "runMinutes") {
              const hadOldPendingPost = tracked.some(
                (t) => t.req.method === "POST" && !t.req.settled && t.epoch !== curEpoch,
              );
              const beforeCount = fetches.length;
              await act(async () => {
                void latestReq.run();
              });
              capture();
              if (fetches.length > beforeCount) {
                activeWriteScope = curScope;
                activeWriteEpoch = curEpoch;
                if (hadOldPendingPost) cov.newScopeWriteWhileOldInFlight += 1;
              }
            } else if (action.type === "retryRefresh") {
              const beforeRef = pendingRefreshes.length;
              await act(async () => {
                void latestReq.run(undefined, true);
              });
              if (pendingRefreshes.length > beforeRef) {
                activeWriteScope = curScope;
                activeWriteEpoch = curEpoch;
              }
            } else if (action.type === "settleLatestPost" || action.type === "settlePost") {
              const pendingPosts = tracked.filter((t) => t.req.method === "POST" && !t.req.settled);
              const pick =
                action.type === "settleLatestPost"
                  ? pendingPosts.find((t) => t.scope === curScope && t.epoch === curEpoch)
                  : pendingPosts.length > 0
                    ? pendingPosts[action.index % pendingPosts.length]
                    : undefined;
              if (pick) {
                const isCur = pick.scope === curScope && pick.epoch === curEpoch;
                await act(async () => {
                  pick.req.settled = true;
                  if (action.outcome === "ok") {
                    pick.req.d.resolve(json({ ok: true }));
                  } else if (action.outcome === "stale") {
                    pick.req.d.resolve(json({ error: "stale", code: "minutes_stale" }, 409));
                  } else {
                    pick.req.d.resolve(json({ error: "boom" }, 500));
                  }
                });
                await flush();
                capture();
                if (!isCur) {
                  cov.staleWriteDropped += 1;
                } else if (action.outcome === "err") {
                  activeWriteScope = null;
                  activeWriteEpoch = null;
                } else {
                  activeNeedsRefresh = true;
                }
              }
            } else if (action.type === "settleLatestRefresh" || action.type === "settleRefresh") {
              const openRefreshes = pendingRefreshes.filter((r) => !r.settled);
              const pick =
                action.type === "settleLatestRefresh"
                  ? openRefreshes.find((r) => r.scope === curScope && r.epoch === curEpoch)
                  : openRefreshes.length > 0
                    ? openRefreshes[action.index % openRefreshes.length]
                    : undefined;
              if (pick) {
                const isCur = pick.scope === curScope && pick.epoch === curEpoch;
                await act(async () => {
                  pick.settled = true;
                  if (action.outcome === "true") pick.d.resolve(true);
                  else if (action.outcome === "false") pick.d.resolve(false);
                  else pick.d.reject(new Error("refresh failed"));
                });
                await flush();
                if (!isCur) {
                  cov.staleRefreshDropped += 1;
                } else {
                  activeWriteScope = null;
                  activeWriteEpoch = null;
                  if (action.outcome === "true") {
                    activeNeedsRefresh = false;
                    cov.freshWriteSaved += 1;
                  }
                }
              }
            } else if (action.type === "settleAssistant") {
              const pendingAsst = tracked.filter((t) => t.req.method === "GET" && !t.req.settled);
              if (pendingAsst.length > 0) {
                const pick = pendingAsst[action.index % pendingAsst.length]!;
                await act(async () => {
                  pick.req.settled = true;
                  if (action.ok) pick.req.d.resolve(json({ minutes_days: pick.expectedDays }));
                  else pick.req.d.resolve(json({ error: "assistant err" }, 500));
                });
                await flush();
              }
            }
            return { state, observed: {} };
          },
          invariants: () => {
            const violations: string[] = [];
            if (foreignSavedViolation) violations.push(foreignSavedViolation);
            if (foreignToastViolation) violations.push(foreignToastViolation);
            // busy must strictly match whether the CURRENT scope/epoch has an active write or readback.
            const expectedBusy = activeWriteScope === curScope && activeWriteEpoch === curEpoch;
            if (latestReq.busy !== expectedBusy) {
              violations.push(`busy=${latestReq.busy} expected=${expectedBusy} under ${curScope} epoch ${curEpoch}`);
            }
            // needsRefresh must strictly match the current scope's pending readback state.
            if (latestReq.needsRefresh !== activeNeedsRefresh) {
              violations.push(
                `needsRefresh=${latestReq.needsRefresh} expected=${activeNeedsRefresh} under ${curScope} epoch ${curEpoch}`,
              );
            }
            // minutesDays must NEVER show another scope's retention days.
            if (latestDays !== undefined && latestDays !== daysForScope(curScope)) {
              violations.push(
                `foreign minutesDays=${String(latestDays)} shown under ${curScope} (expected ${daysForScope(curScope)})`,
              );
            }
            // Every superseded /assistant GET must be aborted.
            for (const t of tracked) {
              if (t.req.method === "GET" && !t.req.settled && t.epoch !== curEpoch && !t.req.signal?.aborted) {
                violations.push(`superseded /assistant GET #${t.req.id} (${t.scope} epoch ${t.epoch}) not aborted`);
              }
            }
            return violations;
          },
        },
        seed,
        { steps: 25 },
      );

      expect(result.ok, result.violation ? result.violation.message : undefined).toBe(true);
      await act(async () => root.unmount());
      root = createRoot(host);
    }

    expect(cov.ownerSwitched).toBeGreaterThan(0);
    expect(cov.managerSwitched).toBeGreaterThan(0);
    expect(cov.idSwitched).toBeGreaterThan(0);
    expect(cov.staleWriteDropped).toBeGreaterThan(0);
    expect(cov.staleRefreshDropped).toBeGreaterThan(0);
    expect(cov.newScopeWriteWhileOldInFlight).toBeGreaterThan(0);
    expect(cov.needsRefreshResetOnScopeSwitch).toBeGreaterThan(0);
    expect(cov.freshWriteSaved).toBeGreaterThan(0);
    expect(cov.daysResetOnScopeSwitch).toBeGreaterThan(0);
  });
});
