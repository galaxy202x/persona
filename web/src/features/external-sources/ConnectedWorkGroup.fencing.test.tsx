// @vitest-environment jsdom
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";
import type { BindingMatch, ExternalBindingSummary } from "./api";
import enExternal from "../../i18n/locales/en/external-sources.json";
import enTodos from "../../i18n/locales/en/todos.json";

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
  externalBindingSummary: vi.fn<
    (
      manager: string,
      provider?: string,
      channel?: string,
      signal?: AbortSignal,
      status?: string,
      page?: { limit: number; offset: number },
    ) => Promise<ExternalBindingSummary>
  >(),
  externalFinishedBindingSummary: vi.fn<
    (
      manager: string,
      provider?: string,
      channel?: string,
      signal?: AbortSignal,
      doneOnlySupported?: boolean,
      page?: { limit: number; offset: number },
    ) => Promise<{ bindings: BindingMatch[]; totalCount: number; rawCount: number; nextOffset: number; page?: { limit: number; offset: number; total: number; has_more: boolean } }>
  >(),
  readExternalDirections: vi.fn(async () => []),
}));

vi.mock("./api", async (orig) => ({
  ...(await orig<typeof import("./api")>()),
  externalBindingSummary: (
    manager: string,
    provider?: string,
    channel?: string,
    signal?: AbortSignal,
    status?: string,
    page?: { limit: number; offset: number },
  ) => mocks.externalBindingSummary(manager, provider, channel, signal, status, page),
  externalFinishedBindingSummary: (
    manager: string,
    provider?: string,
    channel?: string,
    signal?: AbortSignal,
    doneOnlySupported?: boolean,
    page?: { limit: number; offset: number },
  ) => mocks.externalFinishedBindingSummary(manager, provider, channel, signal, doneOnlySupported, page),
  readExternalDirections: () => mocks.readExternalDirections(),
}));

import { ConnectedWorkGroup, type ExternalBindingSummaryRead } from "./ConnectedWorkGroup";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function makeBindings(prefix: string, start: number, count: number, status: "active" | "completed" = "active"): BindingMatch[] {
  return Array.from({ length: count }, (_, idx) => {
    const n = start + idx + 1;
    return {
      source: "repository_link",
      repository_role: "delivery",
      target_kind: "todo",
      target_id: `${prefix}-todo-${n}`,
      target_title: `${prefix} Item ${n}`,
      target_status: status === "completed" ? "completed" : "open",
      external_ref: { provider: "github", item: { kind: "issue", id: `${prefix}#${n}` } },
    };
  });
}

function makeSummaryData(prefix: string, total = 15, omittedDone = 4): ExternalBindingSummary {
  return {
    bindings: makeBindings(prefix, 0, 5, "active"),
    omitted_done_count: omittedDone,
    total_count: total,
    done_only_supported: true,
    page: { limit: 5, offset: 0, total, has_more: total > 5 },
  };
}

function makeSummaryRead(data: ExternalBindingSummary): ExternalBindingSummaryRead {
  return { data, loading: false, retry: () => {} };
}

function renderedItems(): string[] {
  return [...host.querySelectorAll("li")].map((li) => li.textContent ?? "");
}

function showMoreBtn(): HTMLButtonElement | null {
  return host.querySelector<HTMLButtonElement>("[data-connected-work-load-more]");
}

function buttonByText(needle: string): HTMLButtonElement | null {
  return [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes(needle)) ?? null;
}

beforeEach(async () => {
  await initI18n("en", {
    en: async () => ({
      default: {
        ...Object.fromEntries(Object.entries(enExternal).map(([k, v]) => [`external-sources.${k}`, v])),
        ...Object.fromEntries(Object.entries(enTodos).map(([k, v]) => [`todos.${k}`, v])),
      },
      fallbacks: {},
    }),
  });
  setToken("tok-a", "owner-a");
  mocks.externalBindingSummary.mockReset();
  mocks.externalFinishedBindingSummary.mockReset();
  mocks.readExternalDirections.mockReset().mockResolvedValue([]);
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

describe("ConnectedWorkGroup pagination, collapse, and scope/credential fencing", () => {
  it("blocks synchronous duplicate Show more clicks before re-render under StrictMode", async () => {
    const pageDefs: Deferred<ExternalBindingSummary>[] = [];
    mocks.externalBindingSummary.mockImplementation(() => {
      const d = deferred<ExternalBindingSummary>();
      pageDefs.push(d);
      return d.promise;
    });

    const base = makeSummaryData("A", 15, 0);
    await act(async () => {
      root.render(
        <StrictMode>
          <ConnectedWorkGroup manager="m1" summary={makeSummaryRead(base)} />
        </StrictMode>,
      );
    });
    await flush();
    expect(renderedItems()).toHaveLength(5);

    const more = showMoreBtn()!;
    await act(async () => {
      more.click();
      more.click();
    });
    expect(mocks.externalBindingSummary).toHaveBeenCalledTimes(1);

    await act(async () => {
      pageDefs[0]!.resolve({
        bindings: makeBindings("A", 5, 10, "active"),
        total_count: 15,
        page: { limit: 10, offset: 5, total: 15, has_more: false },
      });
    });
    await flush();
    expect(renderedItems()).toHaveLength(15);
  });

  it("aborts and ignores late active/finished page responses after Show fewer or Hide finished", async () => {
    const activeDefs: Array<{ signal?: AbortSignal; def: Deferred<ExternalBindingSummary> }> = [];
    const finishedDefs: Array<{ offset: number; signal?: AbortSignal; def: Deferred<{ bindings: BindingMatch[]; totalCount: number; rawCount: number; nextOffset: number; page?: { limit: number; offset: number; total: number; has_more: boolean } }> }> = [];

    mocks.externalBindingSummary.mockImplementation((_m, _p, _c, signal) => {
      const def = deferred<ExternalBindingSummary>();
      activeDefs.push({ signal, def });
      return def.promise;
    });
    mocks.externalFinishedBindingSummary.mockImplementation((_m, _p, _c, signal, _d, page) => {
      const offset = page?.offset ?? 0;
      if (offset === 0) {
        return Promise.resolve({
          bindings: makeBindings("Done", 0, 5, "completed"),
          totalCount: 12,
          rawCount: 5,
          nextOffset: 5,
          page: { limit: 5, offset: 0, total: 12, has_more: true },
        });
      }
      const def = deferred<{ bindings: BindingMatch[]; totalCount: number; rawCount: number; nextOffset: number; page?: { limit: number; offset: number; total: number; has_more: boolean } }>();
      finishedDefs.push({ offset, signal, def });
      return def.promise;
    });

    // 1) Active page: expand once so Show fewer appears, start loading page 3, then collapse synchronously before re-render
    const base25 = makeSummaryData("A", 25, 0);
    await act(async () => {
      root.render(<ConnectedWorkGroup manager="m1" summary={makeSummaryRead(base25)} />);
    });
    await flush();
    await act(async () => showMoreBtn()!.click());
    await act(async () => {
      activeDefs[0]!.def.resolve({
        bindings: makeBindings("A", 5, 10, "active"),
        total_count: 25,
        page: { limit: 10, offset: 5, total: 25, has_more: true },
      });
    });
    await flush();
    expect(renderedItems()).toHaveLength(15);

    const more = showMoreBtn()!;
    const fewer = buttonByText("Show fewer")!;
    expect(fewer).not.toBeNull();
    // Click Show more (starts page 3 fetch) and synchronously click Show fewer before re-render disables Show fewer
    await act(async () => {
      more.click();
      fewer.click();
    });
    await flush();
    expect(renderedItems()).toHaveLength(5);
    expect(activeDefs).toHaveLength(2);
    expect(activeDefs[1]!.signal?.aborted).toBe(true);

    // Late page 3 resolves anyway (simulating transport ignoring abort): must NOT re-expand back to 25
    await act(async () => {
      activeDefs[1]!.def.resolve({
        bindings: makeBindings("A", 15, 10, "active"),
        total_count: 25,
        page: { limit: 10, offset: 15, total: 25, has_more: false },
      });
    });
    await flush();
    expect(renderedItems()).toHaveLength(5);

    // 2) Finished page: show finished, click Show more (starts finished page 2), then click Hide finished while in flight
    const baseDone = makeSummaryData("B", 5, 12);
    await act(async () => {
      root.render(<ConnectedWorkGroup manager="m2" summary={makeSummaryRead(baseDone)} />);
    });
    await flush();
    await act(async () => buttonByText("finished")!.click());
    await flush();
    expect(renderedItems()).toHaveLength(10); // 5 active + 5 finished

    await act(async () => showMoreBtn()!.click());
    expect(finishedDefs).toHaveLength(1);
    await act(async () => buttonByText("Hide")!.click());
    await flush();
    expect(finishedDefs[0]!.signal?.aborted).toBe(true);
    expect(renderedItems()).toHaveLength(5);

    // Late finished page 2 resolves: must NOT resurrect finished items or expand visibleCount
    await act(async () => {
      finishedDefs[0]!.def.resolve({
        bindings: makeBindings("Done", 5, 7, "completed"),
        totalCount: 12,
        rawCount: 7,
        nextOffset: 12,
        page: { limit: 10, offset: 5, total: 12, has_more: false },
      });
    });
    await flush();
    expect(renderedItems()).toHaveLength(5);
  });

  it("resets pagination and drops in-flight pages on credentialOwner switch and ABA manager switch", async () => {
    const activeDefs: Array<{ signal?: AbortSignal; def: Deferred<ExternalBindingSummary> }> = [];
    mocks.externalBindingSummary.mockImplementation((_m, _p, _c, signal) => {
      const def = deferred<ExternalBindingSummary>();
      activeDefs.push({ signal, def });
      return def.promise;
    });

    const summaryM1 = makeSummaryRead(makeSummaryData("M1", 25, 0));
    const summaryM2 = makeSummaryRead(makeSummaryData("M2", 25, 0));

    await act(async () => {
      root.render(<ConnectedWorkGroup manager="m1" summary={summaryM1} />);
    });
    await flush();

    // Expand m1 to 15 items
    await act(async () => showMoreBtn()!.click());
    await act(async () => {
      activeDefs[0]!.def.resolve({
        bindings: makeBindings("M1", 5, 10, "active"),
        total_count: 25,
        page: { limit: 10, offset: 5, total: 25, has_more: true },
      });
    });
    await flush();
    expect(renderedItems()).toHaveLength(15);

    // Start loading m1 page 3, then switch credentialOwner to owner-b (same manager="m1", same summary object)
    await act(async () => showMoreBtn()!.click());
    expect(activeDefs).toHaveLength(2);
    await act(async () => {
      setToken("tok-b", "owner-b");
    });
    await flush();
    expect(activeDefs[1]!.signal?.aborted).toBe(true);
    expect(renderedItems()).toHaveLength(5);

    // Late owner-a page 3 resolves: must NOT leak into owner-b
    await act(async () => {
      activeDefs[1]!.def.resolve({
        bindings: makeBindings("LeakedOwnerA", 15, 10, "active"),
        total_count: 25,
        page: { limit: 10, offset: 15, total: 25, has_more: false },
      });
    });
    await flush();
    expect(renderedItems()).toHaveLength(5);
    expect(host.textContent).not.toContain("LeakedOwnerA");

    // Expand m1 again under owner-b, then ABA switch m1 -> m2 -> m1: must NOT resurrect expanded state
    await act(async () => showMoreBtn()!.click());
    await act(async () => {
      activeDefs[2]!.def.resolve({
        bindings: makeBindings("M1", 5, 10, "active"),
        total_count: 25,
        page: { limit: 10, offset: 5, total: 25, has_more: true },
      });
    });
    await flush();
    expect(renderedItems()).toHaveLength(15);

    await act(async () => {
      root.render(<ConnectedWorkGroup manager="m2" summary={summaryM2} />);
    });
    await flush();
    await act(async () => {
      root.render(<ConnectedWorkGroup manager="m1" summary={summaryM1} />);
    });
    await flush();
    expect(renderedItems()).toHaveLength(5);
  });

  it("maintains pagination single-flight, collapse fencing, and scope isolation across bounded seeded interleavings", async () => {
    type Scope = { owner: "owner-a" | "owner-b"; manager: "m1" | "m2" };
    const SCOPES: readonly Scope[] = [
      { owner: "owner-a", manager: "m1" },
      { owner: "owner-a", manager: "m2" },
      { owner: "owner-b", manager: "m1" },
    ];
    const scopeId = (sc: Scope) => `${sc.owner}:${sc.manager}`;

    interface PendingPage {
      id: number;
      scope: string;
      credOwner: string;
      seq: number;
      offset: number;
      targetVisible: number;
      signal?: AbortSignal;
      def: Deferred<ExternalBindingSummary>;
    }

    type Action =
      | { kind: "double_show_more" }
      | { kind: "show_fewer" }
      | { kind: "more_then_fewer" }
      | { kind: "switch_scope"; scope: Scope }
      | { kind: "resolve_page"; pageId: number; fail: boolean };

    interface ModelState {
      scope: Scope;
      credOwner: string;
      loadedCount: number; // 5, 15, or 25
      visibleCount: number; // 5, 15, or 25
      inFlightPageId: number | null;
      reqSeq: number;
      pendingPages: PendingPage[];
    }

    const cov = {
      doubleMoreBlocked: 0,
      moreThenFewerCollapsed: 0,
      stalePageDropped: 0,
      freshPageApplied: 0,
      pageErrorHandled: 0,
      scopeSwitchReset: 0,
    };

    const summaries: Record<string, ExternalBindingSummaryRead> = {
      m1: makeSummaryRead(makeSummaryData("M1", 25, 0)),
      m2: makeSummaryRead(makeSummaryData("M2", 25, 0)),
    };

    for (let seed = 1; seed <= 25; seed++) {
      let nextPageId = 1;
      let activeScope = SCOPES[0]!;
      let fetchCalls = 0;
      let pageQueue: PendingPage[] = [];
      let expectedTargetVisible = 15;
      let seqCounter = 0;

      mocks.externalBindingSummary.mockImplementation((_m, _p, _c, signal, _s, page) => {
        fetchCalls += 1;
        const def = deferred<ExternalBindingSummary>();
        const rec: PendingPage = {
          id: nextPageId++,
          scope: scopeId(activeScope),
          credOwner: credentialOwner(),
          seq: ++seqCounter,
          offset: page?.offset ?? 5,
          targetVisible: expectedTargetVisible,
          signal,
          def,
        };
        pageQueue.push(rec);
        return def.promise;
      });

      const renderScope = async (sc: Scope) => {
        await act(async () => {
          root.render(<ConnectedWorkGroup manager={sc.manager} summary={summaries[sc.manager]!} />);
        });
        await flush();
      };

      const model: AsyncMbtModel<
        ModelState,
        Action,
        { fetchDelta: number; shownCount: number }
      > = {
        name: "connected-work-group-pagination-fencing",
        async initial() {
          nextPageId = 1;
          activeScope = SCOPES[0]!;
          fetchCalls = 0;
          pageQueue = [];
          seqCounter = 0;
          await act(async () => root.unmount());
          root = createRoot(host);
          setToken("tok-a", "owner-a");
          await renderScope(SCOPES[0]!);
          return {
            scope: SCOPES[0]!,
            credOwner: credentialOwner(),
            loadedCount: 5,
            visibleCount: 5,
            inFlightPageId: null,
            reqSeq: 0,
            pendingPages: [],
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          if (s.visibleCount < 25 && s.inFlightPageId === null) {
            list.push({ kind: "double_show_more" });
            list.push({ kind: "double_show_more" });
          }
          if (s.visibleCount > 5 && s.inFlightPageId === null) {
            list.push({ kind: "show_fewer" });
          }
          if (s.visibleCount === 15 && s.loadedCount === 15 && s.inFlightPageId === null) {
            list.push({ kind: "more_then_fewer" });
            list.push({ kind: "more_then_fewer" });
          }
          const others = SCOPES.filter((sc) => scopeId(sc) !== scopeId(s.scope));
          list.push({ kind: "switch_scope", scope: rng.pick(others) });
          if (s.pendingPages.length > 0) {
            const p = rng.pick(s.pendingPages);
            list.push({ kind: "resolve_page", pageId: p.id, fail: rng.bool(0.25) });
            const activeP = s.pendingPages.find((x) => x.id === s.inFlightPageId);
            if (activeP) list.push({ kind: "resolve_page", pageId: activeP.id, fail: rng.bool(0.2) });
          }
          return list;
        },
        async step(s: ModelState, action: Action) {
          const beforeCalls = fetchCalls;
          const next: ModelState = {
            ...s,
            pendingPages: [...s.pendingPages],
          };

          switch (action.kind) {
            case "double_show_more": {
              const targetVis = s.visibleCount + 10;
              expectedTargetVisible = targetVis;
              const btn = showMoreBtn()!;
              await act(async () => {
                btn.click();
                btn.click();
              });
              await flush();
              cov.doubleMoreBlocked += 1;
              if (s.loadedCount < targetVis) {
                const spawned = pageQueue.shift()!;
                next.inFlightPageId = spawned.id;
                next.reqSeq = spawned.seq;
                next.pendingPages.push(spawned);
              } else {
                next.visibleCount = Math.min(25, targetVis);
              }
              break;
            }
            case "show_fewer": {
              const btn = buttonByText("Show fewer")!;
              await act(async () => btn.click());
              await flush();
              next.visibleCount = 5;
              next.inFlightPageId = null;
              break;
            }
            case "more_then_fewer": {
              expectedTargetVisible = 25;
              const more = showMoreBtn()!;
              const fewer = buttonByText("Show fewer")!;
              await act(async () => {
                more.click();
                fewer.click();
              });
              await flush();
              cov.moreThenFewerCollapsed += 1;
              const spawned = pageQueue.shift()!;
              next.pendingPages.push(spawned);
              next.visibleCount = 5;
              next.inFlightPageId = null;
              break;
            }
            case "switch_scope": {
              if (s.visibleCount > 5 || s.inFlightPageId !== null) cov.scopeSwitchReset += 1;
              activeScope = action.scope;
              await act(async () => {
                setToken(action.scope.owner === "owner-a" ? "tok-a" : "tok-b", action.scope.owner);
              });
              await renderScope(action.scope);
              next.scope = action.scope;
              next.credOwner = credentialOwner();
              next.loadedCount = 5;
              next.visibleCount = 5;
              next.inFlightPageId = null;
              break;
            }
            case "resolve_page": {
              const req = next.pendingPages.find((p) => p.id === action.pageId)!;
              next.pendingPages = next.pendingPages.filter((p) => p.id !== action.pageId);
              const isFresh =
                req.id === s.inFlightPageId &&
                req.scope === scopeId(s.scope) &&
                req.credOwner === s.credOwner &&
                !req.signal?.aborted;
              if (action.fail) {
                await act(async () => req.def.reject(new Error("network boom")));
              } else {
                const prefix = req.scope.endsWith(":m1") ? "M1" : "M2";
                await act(async () => {
                  req.def.resolve({
                    bindings: makeBindings(prefix, req.offset, 10, "active"),
                    total_count: 25,
                    page: { limit: 10, offset: req.offset, total: 25, has_more: req.offset + 10 < 25 },
                  });
                });
              }
              await flush();
              if (isFresh) {
                next.inFlightPageId = null;
                if (action.fail) {
                  cov.pageErrorHandled += 1;
                } else {
                  cov.freshPageApplied += 1;
                  next.loadedCount = Math.min(25, req.offset + 10);
                  next.visibleCount = Math.min(next.loadedCount, req.targetVisible);
                }
              } else {
                cov.stalePageDropped += 1;
              }
              break;
            }
          }

          return {
            state: next,
            observed: {
              fetchDelta: fetchCalls - beforeCalls,
              shownCount: renderedItems().length,
            },
          };
        },
        invariants({ stateBefore, stateAfter, action, observed }) {
          const errs: string[] = [];
          if (action.kind === "double_show_more") {
            const expectedFetch = stateBefore.loadedCount < stateBefore.visibleCount + 10 ? 1 : 0;
            if (observed.fetchDelta !== expectedFetch) {
              errs.push(`double_show_more fetchDelta=${observed.fetchDelta} expected=${expectedFetch}`);
            }
          }
          if (observed.shownCount !== stateAfter.visibleCount) {
            errs.push(`shownCount=${observed.shownCount} expected=${stateAfter.visibleCount}`);
          }
          return errs;
        },
      };

      const res = await runMbtAsync(model, seed, { steps: 30 });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
    }

    expect(cov.doubleMoreBlocked).toBeGreaterThan(0);
    expect(cov.moreThenFewerCollapsed).toBeGreaterThan(0);
    expect(cov.stalePageDropped).toBeGreaterThan(0);
    expect(cov.freshPageApplied).toBeGreaterThan(0);
    expect(cov.pageErrorHandled).toBeGreaterThan(0);
    expect(cov.scopeSwitchReset).toBeGreaterThan(0);
  });
});
