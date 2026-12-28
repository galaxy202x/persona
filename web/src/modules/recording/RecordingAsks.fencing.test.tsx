// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { setToken } from "../../lib/api";
import type { KBDetail, RecordingAsk, RecordingLive } from "../../lib/kb";
import { getState } from "../../lib/store";
import { runMbtAsync } from "../../test/mbt-engine";
import { recording } from "./module";
import { RecordingAsks } from "./RecordingAsks";
import { recordingView } from "./recording-view";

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

interface PendingReq {
  id: number;
  url: string;
  recId: string;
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

function makeDetail(id: string, partial: boolean): KBDetail {
  return {
    kind: "recordings",
    id,
    path: `recordings/${id}`,
    meta: {
      title: `Meeting ${id}`,
      started_at: "2026-11-10T14:00:00Z",
      complete: !partial,
      kind: "meeting",
      attendance: "participant",
    },
    segments: [{ start: 0, end: 4, text: "Opening line." }],
  };
}

function makeLive(question: string, extra: Partial<RecordingLive> = {}): RecordingLive {
  const ask: RecordingAsk = {
    id: `ask-${question}`,
    question,
    question_source: "typed",
    at: 30,
    state: "answered",
    answer: `Answer for ${question}`,
    asked_at: "2026-11-10T14:00:30Z",
    answered_at: "2026-11-10T14:00:35Z",
  };
  return {
    next: 4,
    fed: 4,
    attendance: "participant",
    asks: [ask],
    ...extra,
  };
}

const initialFeatures = getState().features;
let requests: PendingReq[];
let nextReqId: number;
let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en", recording.locales!);
  localStorage.clear();
  setToken("asks-owner-A");
  requests = [];
  nextReqId = 1;
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const match = /\/recordings\/([^/]+)\/live/.exec(url);
      const recId = match ? decodeURIComponent(match[1]) : "";
      const headers = new Headers(init?.headers);
      const d = deferred<Response>();
      requests.push({
        id: nextReqId++,
        url,
        recId,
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
  Object.assign(getState(), { features: initialFeatures });
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const section = () => host.querySelector<HTMLElement>("[data-recording-asks]");

describe("RecordingAsks concurrency and scope fencing", () => {
  it("resets live/gone state, aborts in-flight read, and re-fetches when auth owner or manager changes on the same recording id", async () => {
    const recId = "rec-shared-1";
    const alwaysCurrent = () => true;
    const renderScope = (tokenOwner: string, token: string, manager: string, partial = false) => {
      const detail = makeDetail(recId, partial);
      const rec = recordingView(detail.kind, detail.meta, detail.segments)!;
      act(() => {
        root.render(
          <RecordingAsks
            detail={detail}
            rec={rec}
            auth={{ token, tokenOwner, headers: { "X-Persona-Manager": manager } }}
            current={alwaysCurrent}
          />,
        );
      });
    };

    // Owner A / mgr-1 gets 404 (gone = true).
    renderScope("owner-A", "tok-A", "mgr-1");
    expect(requests).toHaveLength(1);
    const reqA404 = requests[0]!;
    await act(async () => {
      reqA404.settled = true;
      reqA404.d.resolve(json({ error: "Not found" }, 404));
    });
    await flush();
    expect(section()).toBeNull();

    // Switching manager to mgr-2 on the same recording id must clear gone=true and issue a fresh fetch.
    renderScope("owner-A", "tok-A", "mgr-2");
    expect(requests).toHaveLength(2);
    const reqMgr2 = requests[1]!;
    expect(reqMgr2.managerHeader).toBe("mgr-2");
    await act(async () => {
      reqMgr2.settled = true;
      reqMgr2.d.resolve(json(makeLive("Question from mgr-2")));
    });
    await flush();
    expect(section()?.textContent).toContain("Question from mgr-2");

    // Start a live read on Owner A / mgr-2 (partial=true), then switch credential owner to Owner B mid-flight.
    renderScope("owner-A", "tok-A", "mgr-2", true);
    expect(requests).toHaveLength(3);
    const reqOwnerAPending = requests[2]!;

    renderScope("owner-B", "tok-B", "mgr-2", true);
    // Owner A's live asks must clear immediately, in-flight request must abort, and Owner B must fetch immediately.
    expect(section()).toBeNull();
    expect(reqOwnerAPending.signal?.aborted).toBe(true);
    expect(requests).toHaveLength(4);
    const reqOwnerB = requests[3]!;
    expect(reqOwnerB.authHeader).toBe("Bearer tok-B");

    // Late resolution of Owner A's request must not overwrite Owner B.
    await act(async () => {
      reqOwnerAPending.settled = true;
      reqOwnerAPending.d.resolve(json(makeLive("Stale Owner A question")));
    });
    await flush();
    expect(section()).toBeNull();

    await act(async () => {
      reqOwnerB.settled = true;
      reqOwnerB.d.resolve(json(makeLive("Fresh Owner B question")));
    });
    await flush();
    expect(section()?.textContent).toContain("Fresh Owner B question");
    expect(section()?.textContent).not.toContain("Stale Owner A question");
  });

  it("aborts superseded requests when partial changes or component unmounts and bypasses hung GET dedupe", async () => {
    const recId = "rec-partial-1";
    const auth = { token: "tok-A", tokenOwner: "owner-A", headers: { "X-Persona-Manager": "mgr-1" } };
    const alwaysCurrent = () => true;
    const renderPartial = (partial: boolean) => {
      const detail = makeDetail(recId, partial);
      const rec = recordingView(detail.kind, detail.meta, detail.segments)!;
      act(() => {
        root.render(<RecordingAsks detail={detail} rec={rec} auth={auth} current={alwaysCurrent} />);
      });
    };

    // Start live poll while recording is partial.
    renderPartial(true);
    expect(requests).toHaveLength(1);
    const hungPoll = requests[0]!;

    // Meeting finishes (partial -> false) while hungPoll is still in flight.
    // Must abort hungPoll and issue a fresh final GET (bypassing dedupe on the hung GET).
    renderPartial(false);
    expect(hungPoll.signal?.aborted).toBe(true);
    expect(requests).toHaveLength(2);
    const finalRead = requests[1]!;

    // Resolve finalRead first, then resolve hungPoll late: hungPoll must be dropped.
    await act(async () => {
      finalRead.settled = true;
      finalRead.d.resolve(json(makeLive("Final completed asks")));
    });
    await flush();
    expect(section()?.textContent).toContain("Final completed asks");

    await act(async () => {
      hungPoll.settled = true;
      hungPoll.d.resolve(json(makeLive("Stale partial asks")));
    });
    await flush();
    expect(section()?.textContent).toContain("Final completed asks");
    expect(section()?.textContent).not.toContain("Stale partial asks");

    // Unmounting while a request is in flight must abort it.
    renderPartial(true);
    expect(requests).toHaveLength(3);
    const reqBeforeUnmount = requests[2]!;
    await act(async () => root.unmount());
    expect(reqBeforeUnmount.signal?.aborted).toBe(true);
    root = createRoot(host);
  });

  it("MBT: preserves scope isolation, abort cancellation, and error resilience under seeded interleavings", async () => {
    const cov = {
      ownerSwitched: 0,
      managerSwitched: 0,
      recordingSwitched: 0,
      staleDropped: 0,
      freshCommitted: 0,
      goneResetOnScopeChange: 0,
      transientErrorPreservedLive: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      requests = [];
      nextReqId = 1;
      vi.useFakeTimers();
      vi.spyOn(document, "visibilityState", "get").mockReturnValue("visible");

      type OwnerTag = "A" | "B";
      type ManagerTag = "m1" | "m2";
      type RecTag = "r1" | "r2";

      let curOwner: OwnerTag = "A";
      let curMgr: ManagerTag = "m1";
      let curRec: RecTag = "r1";
      let curPartial = true;
      let curScope = `${curRec}|${curOwner}|${curMgr}`;
      let curScopeEpoch = 1;
      const scopeGone = new Set<string>();
      const scopeHasLive = new Set<string>();

      const alwaysCurrent = () => true;
      const renderCur = () => {
        const detail = makeDetail(curRec, curPartial);
        const rec = recordingView(detail.kind, detail.meta, detail.segments)!;
        act(() => {
          root.render(
            <RecordingAsks
              detail={detail}
              rec={rec}
              auth={{
                token: `tok-${curOwner}`,
                tokenOwner: `owner-${curOwner}`,
                headers: { "X-Persona-Manager": curMgr },
              }}
              current={alwaysCurrent}
            />,
          );
        });
      };

      interface Tracked {
        req: PendingReq;
        scope: string;
        epoch: number;
      }
      const tracked: Tracked[] = [];
      let captured = 0;
      const capture = () => {
        while (captured < requests.length) {
          tracked.push({ req: requests[captured]!, scope: curScope, epoch: curScopeEpoch });
          captured += 1;
        }
      };

      renderCur();
      capture();

      type Action =
        | { type: "switchOwner" }
        | { type: "switchManager" }
        | { type: "switchRecording" }
        | { type: "togglePartial" }
        | { type: "pollTick" }
        | { type: "settleLatest"; status: 200 | 404 | 500 }
        | { type: "settle"; index: number; status: 200 | 404 | 500 };

      const result = await runMbtAsync<Record<string, never>, Action, Record<string, never>>(
        {
          name: "recording.asks.fencing",
          initial: () => ({}),
          actions: (_state, rng) => {
            const pending = tracked.filter((t) => !t.req.settled);
            const hasLatest = pending.some(
              (t) => t.scope === curScope && t.epoch === curScopeEpoch && !t.req.signal?.aborted,
            );
            const choices: Action[] = [
              { type: "switchOwner" },
              { type: "switchManager" },
              { type: "switchRecording" },
              { type: "togglePartial" },
              { type: "pollTick" },
            ];
            if (hasLatest) {
              choices.push(
                { type: "settleLatest", status: 200 },
                { type: "settleLatest", status: 200 },
                { type: "settleLatest", status: 500 },
                { type: "settleLatest", status: 404 },
              );
            }
            if (pending.length > 0) {
              const idx = rng.int(pending.length);
              const statuses: Array<200 | 404 | 500> = [200, 404, 500];
              choices.push({ type: "settle", index: idx, status: statuses[rng.int(statuses.length)]! });
            }
            return choices;
          },
          step: async (state, action) => {
            if (action.type === "switchOwner") {
              const prevGone = scopeGone.has(curScope);
              curOwner = curOwner === "A" ? "B" : "A";
              curScope = `${curRec}|${curOwner}|${curMgr}`;
              curScopeEpoch += 1;
              scopeGone.delete(curScope);
              scopeHasLive.delete(curScope);
              renderCur();
              capture();
              cov.ownerSwitched += 1;
              if (prevGone) cov.goneResetOnScopeChange += 1;
            } else if (action.type === "switchManager") {
              const prevGone = scopeGone.has(curScope);
              curMgr = curMgr === "m1" ? "m2" : "m1";
              curScope = `${curRec}|${curOwner}|${curMgr}`;
              curScopeEpoch += 1;
              scopeGone.delete(curScope);
              scopeHasLive.delete(curScope);
              renderCur();
              capture();
              cov.managerSwitched += 1;
              if (prevGone) cov.goneResetOnScopeChange += 1;
            } else if (action.type === "switchRecording") {
              const prevGone = scopeGone.has(curScope);
              curRec = curRec === "r1" ? "r2" : "r1";
              curScope = `${curRec}|${curOwner}|${curMgr}`;
              curScopeEpoch += 1;
              scopeGone.delete(curScope);
              scopeHasLive.delete(curScope);
              renderCur();
              capture();
              cov.recordingSwitched += 1;
              if (prevGone) cov.goneResetOnScopeChange += 1;
            } else if (action.type === "togglePartial") {
              curPartial = !curPartial;
              curScopeEpoch += 1;
              renderCur();
              capture();
            } else if (action.type === "pollTick") {
              act(() => {
                vi.advanceTimersByTime(5000);
              });
              capture();
            } else if (action.type === "settleLatest" || action.type === "settle") {
              const pending = tracked.filter((t) => !t.req.settled);
              const pick =
                action.type === "settleLatest"
                  ? pending.find((t) => t.scope === curScope && t.epoch === curScopeEpoch && !t.req.signal?.aborted)
                  : pending.length > 0
                    ? pending[action.index % pending.length]
                    : undefined;
              if (pick) {
                const isLatest = pick.scope === curScope && pick.epoch === curScopeEpoch && !pick.req.signal?.aborted;
                const hadLiveBefore = scopeHasLive.has(curScope);
                await act(async () => {
                  pick.req.settled = true;
                  if (action.status === 200) {
                    pick.req.d.resolve(json(makeLive(`TAG[${pick.scope}]#${pick.req.id}`)));
                  } else if (action.status === 404) {
                    pick.req.d.resolve(json({ error: "Not found" }, 404));
                  } else {
                    pick.req.d.resolve(json({ error: "Server error" }, 500));
                  }
                });
                await flush();
                capture();
                if (!isLatest) {
                  cov.staleDropped += 1;
                } else if (action.status === 200) {
                  scopeHasLive.add(curScope);
                  cov.freshCommitted += 1;
                } else if (action.status === 404) {
                  scopeGone.add(curScope);
                  scopeHasLive.delete(curScope);
                } else if (action.status === 500 && hadLiveBefore) {
                  cov.transientErrorPreservedLive += 1;
                }
              }
            }
            return { state, observed: {} };
          },
          invariants: () => {
            const violations: string[] = [];
            const sec = section();
            const text = sec?.textContent ?? "";
            // Rendered asks must NEVER carry a foreign scope tag.
            const match = /TAG\[([^\]]+)\]/.exec(text);
            if (match && match[1] !== curScope) {
              violations.push(`foreign scope ${match[1]} rendered under active scope ${curScope}`);
            }
            // Any unsettled request from a superseded scope/epoch must be aborted.
            for (const t of tracked) {
              if (!t.req.settled && (t.scope !== curScope || t.epoch !== curScopeEpoch) && !t.req.signal?.aborted) {
                violations.push(`superseded request #${t.req.id} (${t.scope} epoch ${t.epoch}) not aborted under ${curScope} epoch ${curScopeEpoch}`);
              }
            }
            // If current scope already loaded live asks and has not gone 404, transient 500 must keep live asks visible without alert.
            if (scopeHasLive.has(curScope) && !scopeGone.has(curScope)) {
              if (!text.includes(`TAG[${curScope}]`)) {
                violations.push(`expected live asks for ${curScope} to remain rendered after transient failure`);
              }
              if (sec?.querySelector('[role="alert"]')) {
                violations.push(`unexpected error alert while live asks exist for ${curScope}`);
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
      vi.useRealTimers();
      vi.restoreAllMocks();
      root = createRoot(host);
    }

    expect(cov.ownerSwitched).toBeGreaterThan(0);
    expect(cov.managerSwitched).toBeGreaterThan(0);
    expect(cov.recordingSwitched).toBeGreaterThan(0);
    expect(cov.staleDropped).toBeGreaterThan(0);
    expect(cov.freshCommitted).toBeGreaterThan(0);
    expect(cov.goneResetOnScopeChange).toBeGreaterThan(0);
    expect(cov.transientErrorPreservedLive).toBeGreaterThan(0);
  });
});
