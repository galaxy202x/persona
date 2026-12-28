// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { HerdrSessions, type HerdrSessionsState } from "./HerdrSessions";
import { credentialOwner, setPairedToken, setToken } from "../../lib/api";
import { t } from "../../i18n";
import { createPrng } from "../../test/mbt-engine";

interface ApiCall {
  id: number;
  path: string;
  method: "GET" | "PUT";
  machine: string;
  owner: string;
  json?: { blocked: string[] };
  signal?: AbortSignal;
  settled: boolean;
  resolve: (v: unknown) => void;
  reject: (e: Error) => void;
}

const calls: ApiCall[] = [];
let nextCallId = 1;

function parseMachine(path: string): string {
  const match = /^\/machines\/([^/]+)\/herdr\/sessions/.exec(path);
  return match ? decodeURIComponent(match[1]) : "";
}

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: (path: string, options?: { method?: string; json?: { blocked: string[] }; signal?: AbortSignal }) =>
      new Promise((resolve, reject) => {
        const entry: ApiCall = {
          id: nextCallId++,
          path,
          method: (options?.method === "PUT" ? "PUT" : "GET"),
          machine: parseMachine(path),
          owner: actual.credentialOwner(),
          json: options?.json,
          signal: options?.signal,
          settled: false,
          resolve: (v) => {
            entry.settled = true;
            resolve(v);
          },
          reject: (e) => {
            entry.settled = true;
            reject(e);
          },
        };
        calls.push(entry);
      }),
  };
});

const scope = vi.hoisted(() => ({
  machines: [] as { id: string; name: string; online: boolean }[],
}));

const bothMachines = [
  { id: "computer", name: "Computer", online: true },
  { id: "other", name: "Other", online: true },
];

vi.mock("../../lib/current-assistant", () => ({
  useScopedMachines: () => scope.machines,
}));

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  calls.length = 0;
  nextCallId = 1;
  scope.machines = bothMachines;
  setToken("herdr-owner-init");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const getToggle = () =>
  host.querySelector<HTMLButtonElement>('[data-settings-group="herdr-sessions"] [data-group-title] button[aria-expanded]');

async function ensureExpanded() {
  const btn = getToggle();
  if (btn && btn.getAttribute("aria-expanded") === "false") {
    await act(async () => btn.click());
  }
}

function getInput() {
  return host.querySelector<HTMLInputElement>(`input[aria-label="${t("herdr-sessions.session")}"]`);
}

async function typeDraft(value: string) {
  const input = getInput();
  expect(input).not.toBeNull();
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input!, value);
    input!.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

describe("HerdrSessions fencing", () => {
  it("reloads and resets state, selection, and draft input when credentialOwner switches with the same machine ID, dropping prior owner GET/PUT", async () => {
    await act(async () => setToken("herdr-owner-a"));
    const ownerA = credentialOwner();

    await act(async () => root.render(<HerdrSessions />));
    expect(calls).toHaveLength(1);
    expect(calls[0]).toMatchObject({ method: "GET", machine: "computer", owner: ownerA });
    expect(calls[0].signal).toBeInstanceOf(AbortSignal);
    expect(calls[0].signal?.aborted).toBe(false);

    await act(async () =>
      calls[0].resolve({
        sessions: [{ name: "owner-a-sess", running: true, blocked: false }],
        blocked: [],
        live: true,
      } satisfies HerdrSessionsState),
    );
    await ensureExpanded();

    // Switch to "other", resolve its GET, type a draft, and start a PUT under Owner A.
    const select = host.querySelector<HTMLSelectElement>("select")!;
    await act(async () => {
      select.value = "other";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(calls).toHaveLength(2);
    expect(calls[1]).toMatchObject({ method: "GET", machine: "other", owner: ownerA });
    await act(async () =>
      calls[1].resolve({
        sessions: [{ name: "owner-a-other", running: true, blocked: false }],
        blocked: [],
        live: true,
      } satisfies HerdrSessionsState),
    );
    await typeDraft("owner-a-draft");

    const blockBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent === t("herdr-sessions.block"),
    )!;
    await act(async () => blockBtn.click());
    const ownerAPut = calls.at(-1)!;
    expect(ownerAPut).toMatchObject({
      method: "PUT",
      machine: "other",
      owner: ownerA,
      json: { blocked: ["owner-a-other"] },
    });

    // Switch credential owner while machine list still contains both IDs.
    await act(async () => setToken("herdr-owner-b"));
    const ownerB = credentialOwner();
    expect(ownerB).not.toBe(ownerA);

    // Must immediately clear Owner A's rows, reset machine selection back to machines[0] ("computer"), and start Owner B GET.
    expect(host.textContent).not.toContain("owner-a-other");
    expect(host.querySelector<HTMLSelectElement>("select")!.value).toBe("computer");
    const ownerBGet = calls.at(-1)!;
    expect(ownerBGet).toMatchObject({ method: "GET", machine: "computer", owner: ownerB });
    expect(ownerBGet.signal?.aborted).toBe(false);

    // Owner A's stale PUT rejects/resolves late: must NOT show error or overwrite Owner B.
    await act(async () => ownerAPut.reject(new Error("owner-a-put-failed")));
    expect(host.textContent).not.toContain("owner-a-put-failed");

    // Resolve Owner B's GET and verify draft input was cleared and Owner B's view is interactive.
    await act(async () =>
      ownerBGet.resolve({
        sessions: [{ name: "owner-b-sess", running: false, blocked: false }],
        blocked: [],
        live: true,
      } satisfies HerdrSessionsState),
    );
    await ensureExpanded();
    expect(host.textContent).toContain("owner-b-sess");
    expect(host.textContent).not.toContain("owner-a-other");
    expect(getInput()!.value).toBe("");

    // Switch to Owner C while Owner B has an in-flight GET after Retry/same machine ID ("computer").
    const ownerBBlock = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent === t("herdr-sessions.block"),
    )!;
    await act(async () => ownerBBlock.click());
    const ownerBPut = calls.at(-1)!;
    await act(async () => ownerBPut.reject(new Error("temp-b-err")));
    const retryBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent === t("herdr-sessions.retry"),
    )!;
    await act(async () => retryBtn.click());
    const ownerBRetryGet = calls.at(-1)!;
    expect(ownerBRetryGet).toMatchObject({ method: "GET", machine: "computer", owner: ownerB });
    expect(ownerBRetryGet.signal?.aborted).toBe(false);

    // Switch to Owner C with the exact same machine ("computer"): Owner B's GET must be aborted!
    await act(async () => setToken("herdr-owner-c"));
    const ownerC = credentialOwner();
    expect(ownerBRetryGet.signal?.aborted).toBe(true);
    const ownerCGet = calls.at(-1)!;
    expect(ownerCGet).toMatchObject({ method: "GET", machine: "computer", owner: ownerC });

    // Stale Owner B GET settling late must be ignored.
    await act(async () =>
      ownerBRetryGet.resolve({
        sessions: [{ name: "owner-b-leaked", running: true, blocked: false }],
        blocked: [],
        live: true,
      } satisfies HerdrSessionsState),
    );
    expect(host.textContent).not.toContain("owner-b-leaked");

    await act(async () =>
      ownerCGet.resolve({
        sessions: [{ name: "owner-c-sess", running: true, blocked: false }],
        blocked: [],
        live: true,
      } satisfies HerdrSessionsState),
    );
    expect(host.textContent).toContain("owner-c-sess");
    expect(host.textContent).not.toContain("owner-b-leaked");
  });

  it("aborts in-flight GET on machine switch, Retry, and unmount, and fences same-tick double-click and ABA owner re-entry", async () => {
    await act(async () => setToken("herdr-aba-1"));
    await act(async () => root.render(<HerdrSessions />));
    const get1 = calls[0];
    expect(get1.signal?.aborted).toBe(false);

    // Machine switch aborts GET 1.
    const select = host.querySelector<HTMLSelectElement>("select")!;
    await act(async () => {
      select.value = "other";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(get1.signal?.aborted).toBe(true);
    const get2 = calls[1];
    expect(get2.signal?.aborted).toBe(false);

    // Resolve GET 2 and double-click Block in the exact same tick -> only 1 PUT allowed.
    await act(async () =>
      get2.resolve({
        sessions: [{ name: "dup-sess", running: true, blocked: false }],
        blocked: [],
        live: true,
      } satisfies HerdrSessionsState),
    );
    await ensureExpanded();
    const blockBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent === t("herdr-sessions.block"),
    )!;
    const beforePuts = calls.length;
    await act(async () => {
      blockBtn.click();
      blockBtn.click();
    });
    expect(calls.length - beforePuts).toBe(1);
    const abaPut = calls.at(-1)!;

    // ABA owner switch (same token via setPairedToken): old PUT must still be fenced!
    await act(async () => setPairedToken("herdr-aba-1"));
    const postAbaGet = calls.at(-1)!;
    expect(postAbaGet.method).toBe("GET");
    await act(async () =>
      postAbaGet.resolve({
        sessions: [{ name: "post-aba-sess", running: true, blocked: false }],
        blocked: [],
        live: true,
      } satisfies HerdrSessionsState),
    );
    await act(async () =>
      abaPut.resolve({
        sessions: [{ name: "stale-aba-sess", running: true, blocked: true }],
        blocked: ["stale-aba-sess"],
        live: true,
      } satisfies HerdrSessionsState),
    );
    expect(host.textContent).toContain("post-aba-sess");
    expect(host.textContent).not.toContain("stale-aba-sess");

    // Unmount aborts an active GET cleanly.
    await act(async () => {
      select.value = "other";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    const unmountGet = calls.at(-1)!;
    expect(unmountGet.method).toBe("GET");
    expect(unmountGet.signal?.aborted).toBe(false);
    await act(async () => root.unmount());
    expect(unmountGet.signal?.aborted).toBe(true);
    await act(async () => unmountGet.reject(new Error("aborted-after-unmount")));
    root = createRoot(host);
  });

  it("satisfies owner/machine fencing, GET-abort, and single-flight PUT invariants across bounded interleavings (16 seeds)", async () => {
    const tokens = ["mbt-tok-a", "mbt-tok-b", "mbt-tok-c"] as const;
    const hits = {
      ownerSwitchSameMachine: 0,
      staleGetAborted: 0,
      stalePutDropped: 0,
      livePutSucceeded: 0,
      livePutRollback: 0,
      doubleClickBlocked: 0,
      unmountDrop: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 9137);
      calls.length = 0;
      nextCallId = 1;
      scope.machines = bothMachines;
      await act(async () => setToken(`${tokens[0]}-s${seed}`));

      let mounted = true;
      let curOwner = credentialOwner();
      let curMachine = "computer";
      let viewEpoch = 1;
      let expectedState: HerdrSessionsState | null = null;
      let expectedError = "";
      let expectedBusy = false;
      let activeGetId: number | null = null;
      let activePutPrev: HerdrSessionsState | null = null;

      interface TrackedReq {
        call: ApiCall;
        viewEpoch: number;
      }
      const tracked = new Map<number, TrackedReq>();
      let syncedCount = 0;

      const syncNewCalls = () => {
        while (syncedCount < calls.length) {
          const c = calls[syncedCount++];
          tracked.set(c.id, { call: c, viewEpoch });
          if (c.method === "GET") activeGetId = c.id;
        }
      };

      const startNewView = () => {
        viewEpoch++;
        expectedState = null;
        expectedError = "";
        expectedBusy = false;
        activeGetId = null;
        activePutPrev = null;
      };

      await act(async () => root.render(<HerdrSessions />));
      syncNewCalls();
      await ensureExpanded();

      const assertInvariants = () => {
        // Every superseded GET must have its AbortSignal aborted.
        for (const req of tracked.values()) {
          if (req.call.method === "GET" && (!mounted || req.viewEpoch !== viewEpoch || req.call.id !== activeGetId)) {
            expect(req.call.signal?.aborted).toBe(true);
          }
        }
        // At most one live PUT in flight for the current view.
        const livePuts = [...tracked.values()].filter(
          (r) => !r.call.settled && r.call.method === "PUT" && mounted && r.viewEpoch === viewEpoch,
        );
        expect(livePuts.length).toBeLessThanOrEqual(1);

        if (!mounted) return;
        const text = host.textContent ?? "";
        // No foreign owner or foreign machine session/error leakage.
        for (const req of tracked.values()) {
          if (req.call.owner !== curOwner || req.call.machine !== curMachine) {
            expect(text).not.toContain(`s-${req.call.owner}-${req.call.machine}-${req.call.id}`);
            expect(text).not.toContain(`gerr-${req.call.owner}-${req.call.machine}-${req.call.id}`);
            expect(text).not.toContain(`perr-${req.call.owner}-${req.call.machine}-${req.call.id}`);
          }
        }

        if (expectedError) {
          expect(text).toContain(expectedError);
        }
        if (expectedState) {
          for (const s of expectedState.sessions) {
            expect(text).toContain(s.name);
          }
          const rowBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
            (b) => b.textContent === t("herdr-sessions.block") || b.textContent === t("herdr-sessions.unblock"),
          );
          if (rowBtn) expect(rowBtn.disabled).toBe(expectedBusy);
        }
      };

      for (let step = 0; step < 40; step++) {
        assertInvariants();
        const pending = [...tracked.values()].filter((r) => !r.call.settled);
        const liveGet = pending.find((r) => r.call.method === "GET" && mounted && r.viewEpoch === viewEpoch);
        const livePut = pending.find((r) => r.call.method === "PUT" && mounted && r.viewEpoch === viewEpoch);
        const staleReqs = pending.filter((r) => !mounted || r.viewEpoch !== viewEpoch);

        const action = rng.int(100);

        if (!mounted) {
          if (staleReqs.length > 0 && action < 55) {
            const req = rng.pick(staleReqs);
            if (req.call.method === "GET") {
              expect(req.call.signal?.aborted).toBe(true);
              hits.staleGetAborted++;
            } else {
              hits.stalePutDropped++;
            }
            hits.unmountDrop++;
            await act(async () => {
              if (rng.bool(0.5)) {
                req.call.resolve({
                  sessions: [{ name: `s-${req.call.owner}-${req.call.machine}-${req.call.id}`, running: true, blocked: false }],
                  blocked: [],
                  live: true,
                });
              } else {
                req.call.reject(new Error(`gerr-${req.call.owner}-${req.call.machine}-${req.call.id}`));
              }
            });
          } else {
            mounted = true;
            curMachine = scope.machines[0]?.id ?? "";
            startNewView();
            root = createRoot(host);
            await act(async () => root.render(<HerdrSessions />));
            syncNewCalls();
            await ensureExpanded();
          }
          continue;
        }

        // Mounted actions
        if (action < 22 && liveGet) {
          // Settle live GET
          if (rng.bool(0.8)) {
            const nextState: HerdrSessionsState = {
              sessions: [{ name: `s-${liveGet.call.owner}-${liveGet.call.machine}-${liveGet.call.id}`, running: true, blocked: false }],
              blocked: [],
              live: true,
            };
            expectedState = nextState;
            expectedError = "";
            await act(async () => liveGet.call.resolve(nextState));
            await ensureExpanded();
          } else {
            const msg = `gerr-${liveGet.call.owner}-${liveGet.call.machine}-${liveGet.call.id}`;
            expectedState = null;
            expectedError = msg;
            await act(async () => liveGet.call.reject(new Error(msg)));
          }
        } else if (action < 40 && livePut) {
          // Settle live PUT
          if (rng.bool(0.6)) {
            const nextBlocked = livePut.call.json?.blocked ?? [];
            const nextState: HerdrSessionsState = {
              sessions: (expectedState?.sessions ?? []).map((s) => ({ ...s, blocked: nextBlocked.includes(s.name) })),
              blocked: nextBlocked,
              live: true,
            };
            expectedState = nextState;
            expectedBusy = false;
            activePutPrev = null;
            hits.livePutSucceeded++;
            await act(async () => livePut.call.resolve(nextState));
          } else {
            const msg = `perr-${livePut.call.owner}-${livePut.call.machine}-${livePut.call.id}`;
            expectedState = activePutPrev;
            expectedError = msg;
            expectedBusy = false;
            activePutPrev = null;
            hits.livePutRollback++;
            await act(async () => livePut.call.reject(new Error(msg)));
          }
        } else if (action < 54 && staleReqs.length > 0) {
          // Settle a stale request while mounted on a newer view
          const req = rng.pick(staleReqs);
          if (req.call.method === "GET") {
            expect(req.call.signal?.aborted).toBe(true);
            hits.staleGetAborted++;
          } else {
            hits.stalePutDropped++;
          }
          await act(async () => {
            if (rng.bool(0.5)) {
              req.call.resolve({
                sessions: [{ name: `s-${req.call.owner}-${req.call.machine}-${req.call.id}`, running: true, blocked: false }],
                blocked: [],
                live: true,
              });
            } else {
              const prefix = req.call.method === "GET" ? "gerr" : "perr";
              req.call.reject(new Error(`${prefix}-${req.call.owner}-${req.call.machine}-${req.call.id}`));
            }
          });
        } else if (action < 70 && expectedState && !expectedBusy) {
          // Trigger Block/Unblock (occasionally double-click in same tick)
          await ensureExpanded();
          const targetBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
            (b) => b.textContent === t("herdr-sessions.block") || b.textContent === t("herdr-sessions.unblock"),
          );
          if (targetBtn) {
            const before = calls.length;
            const doDouble = rng.bool(0.45);
            const curState: HerdrSessionsState = expectedState;
            activePutPrev = curState;
            const firstSess = curState.sessions[0]!;
            const nextBlocked = firstSess.blocked
              ? curState.blocked.filter((x) => x !== firstSess.name)
              : [...curState.blocked, firstSess.name];
            expectedState = {
              ...curState,
              blocked: nextBlocked,
              sessions: curState.sessions.map((s) => ({ ...s, blocked: nextBlocked.includes(s.name) })),
            };
            expectedError = "";
            expectedBusy = true;
            await act(async () => {
              targetBtn.click();
              if (doDouble) targetBtn.click();
            });
            expect(calls.length - before).toBe(1);
            if (doDouble) hits.doubleClickBlocked++;
            syncNewCalls();
          }
        } else if (action < 80) {
          // Switch credential owner (often keeping the exact same machine "computer")
          const prevMachine = curMachine;
          const tok = rng.pick(tokens);
          await act(async () => setPairedToken(`${tok}-s${seed}`));
          curOwner = credentialOwner();
          curMachine = scope.machines[0]?.id ?? "";
          if (curMachine === prevMachine) hits.ownerSwitchSameMachine++;
          startNewView();
          syncNewCalls();
        } else if (action < 88 && !expectedBusy) {
          // Switch machine dropdown
          const nextMachine = curMachine === "computer" ? "other" : "computer";
          const select = host.querySelector<HTMLSelectElement>("select");
          if (select) {
            curMachine = nextMachine;
            startNewView();
            await act(async () => {
              select.value = nextMachine;
              select.dispatchEvent(new Event("change", { bubbles: true }));
            });
            syncNewCalls();
          }
        } else if (action < 94 && expectedError) {
          // Click Retry
          const retryBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
            (b) => b.textContent === t("herdr-sessions.retry"),
          );
          if (retryBtn) {
            startNewView();
            await act(async () => retryBtn.click());
            syncNewCalls();
          }
        } else {
          // Unmount (possibly with GET or PUT in flight)
          mounted = false;
          startNewView();
          await act(async () => root.unmount());
        }
      }

      assertInvariants();
      if (mounted) {
        await act(async () => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.ownerSwitchSameMachine).toBeGreaterThan(0);
    expect(hits.staleGetAborted).toBeGreaterThan(0);
    expect(hits.stalePutDropped).toBeGreaterThan(0);
    expect(hits.livePutSucceeded).toBeGreaterThan(0);
    expect(hits.livePutRollback).toBeGreaterThan(0);
    expect(hits.doubleClickBlocked).toBeGreaterThan(0);
    expect(hits.unmountDrop).toBeGreaterThan(0);
  });
});
