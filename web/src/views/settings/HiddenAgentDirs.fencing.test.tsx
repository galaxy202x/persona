// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { HiddenAgentDirs, type HiddenAgentDirsState } from "./HiddenAgentDirs";
import { credentialOwner, setPairedToken, setToken } from "../../lib/api";
import { t } from "../../i18n";
import { createPrng } from "../../test/mbt-engine";

interface ApiCall {
  id: number;
  path: string;
  method: "GET" | "PUT";
  machine: string;
  owner: string;
  json?: HiddenAgentDirsState;
  signal?: AbortSignal;
  settled: boolean;
  resolve: (v: unknown) => void;
  reject: (e: Error) => void;
}

const calls: ApiCall[] = [];
let nextCallId = 1;

function parseMachine(path: string): string {
  const match = /^\/machines\/([^/]+)\/agent-dirs\/hidden/.exec(path);
  return match ? decodeURIComponent(match[1]) : "";
}

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: (path: string, options?: { method?: string; json?: HiddenAgentDirsState; signal?: AbortSignal }) =>
      new Promise((resolve, reject) => {
        const entry: ApiCall = {
          id: nextCallId++,
          path,
          method: options?.method === "PUT" ? "PUT" : "GET",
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
  setToken("hidden-dirs-owner-init");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const getToggle = () =>
  host.querySelector<HTMLButtonElement>('[data-settings-group="agent-folders"] [data-group-title] button[aria-expanded]');

async function ensureExpanded() {
  const btn = getToggle();
  if (btn && btn.getAttribute("aria-expanded") === "false") {
    await act(async () => btn.click());
  }
}

const getMachineSelect = () =>
  host.querySelector<HTMLSelectElement>(`select[aria-label="${t("hidden-agent-dirs.machine")}"]`);

const getActionSelect = () =>
  host.querySelector<HTMLSelectElement>(`select[aria-label="${t("hidden-agent-dirs.action")}"]`);

const getPatternInput = () =>
  host.querySelector<HTMLInputElement>(`input[aria-label="${t("hidden-agent-dirs.pattern")}"]`);

const getFirstSwitch = () =>
  host.querySelector<HTMLButtonElement>('[role="switch"]');

async function typeDraft(value: string) {
  const input = getPatternInput();
  expect(input).not.toBeNull();
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input!, value);
    input!.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

describe("HiddenAgentDirs fencing", () => {
  it("reloads and resets state, machine selection, draft pattern, and action when credentialOwner switches with the same machine ID, dropping prior owner GET/PUT", async () => {
    await act(async () => setToken("hidden-owner-a"));
    const ownerA = credentialOwner();

    await act(async () => root.render(<HiddenAgentDirs />));
    expect(calls).toHaveLength(1);
    expect(calls[0]).toMatchObject({ method: "GET", machine: "computer", owner: ownerA });
    expect(calls[0].signal).toBeInstanceOf(AbortSignal);
    expect(calls[0].signal?.aborted).toBe(false);

    await act(async () =>
      calls[0].resolve({
        rules: [{ pattern: "/opt/owner-a", enabled: true, action: "block" }],
      } satisfies HiddenAgentDirsState),
    );
    await ensureExpanded();

    // Switch to "other", resolve its GET, modify draft pattern & action picker, and start a PUT under Owner A.
    const machineSel = getMachineSelect()!;
    await act(async () => {
      machineSel.value = "other";
      machineSel.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(calls).toHaveLength(2);
    expect(calls[1]).toMatchObject({ method: "GET", machine: "other", owner: ownerA });
    await act(async () =>
      calls[1].resolve({
        rules: [{ pattern: "/opt/owner-a-other", enabled: true, action: "block" }],
      } satisfies HiddenAgentDirsState),
    );
    await typeDraft("/opt/draft-a");
    const actionSel = getActionSelect()!;
    await act(async () => {
      actionSel.value = "hide";
      actionSel.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(getActionSelect()!.value).toBe("hide");

    await act(async () => getFirstSwitch()!.click());
    const ownerAPut = calls.at(-1)!;
    expect(ownerAPut).toMatchObject({
      method: "PUT",
      machine: "other",
      owner: ownerA,
      json: { rules: [{ pattern: "/opt/owner-a-other", enabled: false, action: "block" }] },
    });

    // Switch credential owner while machine list still exposes both IDs.
    await act(async () => setToken("hidden-owner-b"));
    const ownerB = credentialOwner();
    expect(ownerB).not.toBe(ownerA);

    // Must immediately clear Owner A's rules, reset selection back to machines[0] ("computer"), and start Owner B GET.
    expect(host.textContent).not.toContain("/opt/owner-a-other");
    expect(getMachineSelect()!.value).toBe("computer");
    const ownerBGet = calls.at(-1)!;
    expect(ownerBGet).toMatchObject({ method: "GET", machine: "computer", owner: ownerB });
    expect(ownerBGet.signal?.aborted).toBe(false);

    // Late Owner A PUT failure must not leak into Owner B.
    await act(async () => ownerAPut.reject(new Error("owner-a-put-failed")));
    expect(host.textContent).not.toContain("owner-a-put-failed");

    // Resolve Owner B's GET and verify draft input and action picker reset to defaults.
    await act(async () =>
      ownerBGet.resolve({
        rules: [{ pattern: "/opt/owner-b", enabled: true, action: "block" }],
      } satisfies HiddenAgentDirsState),
    );
    await ensureExpanded();
    expect(host.textContent).toContain("/opt/owner-b");
    expect(host.textContent).not.toContain("/opt/owner-a-other");
    expect(getPatternInput()!.value).toBe("");
    expect(getActionSelect()!.value).toBe("block");

    // Trigger a Retry GET under Owner B on "computer", then switch to Owner C on the exact same machine ID.
    await act(async () => getFirstSwitch()!.click());
    const ownerBPut = calls.at(-1)!;
    await act(async () => ownerBPut.reject(new Error("temp-b-err")));
    const retryBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent === t("hidden-agent-dirs.retry"),
    )!;
    await act(async () => retryBtn.click());
    const ownerBRetryGet = calls.at(-1)!;
    expect(ownerBRetryGet).toMatchObject({ method: "GET", machine: "computer", owner: ownerB });
    expect(ownerBRetryGet.signal?.aborted).toBe(false);

    await act(async () => setToken("hidden-owner-c"));
    const ownerC = credentialOwner();
    expect(ownerBRetryGet.signal?.aborted).toBe(true);
    const ownerCGet = calls.at(-1)!;
    expect(ownerCGet).toMatchObject({ method: "GET", machine: "computer", owner: ownerC });

    // Stale Owner B GET settling late must be ignored.
    await act(async () =>
      ownerBRetryGet.resolve({
        rules: [{ pattern: "/opt/owner-b-leaked", enabled: true, action: "block" }],
      } satisfies HiddenAgentDirsState),
    );
    expect(host.textContent).not.toContain("/opt/owner-b-leaked");

    await act(async () =>
      ownerCGet.resolve({
        rules: [{ pattern: "/opt/owner-c", enabled: true, action: "block" }],
      } satisfies HiddenAgentDirsState),
    );
    expect(host.textContent).toContain("/opt/owner-c");
    expect(host.textContent).not.toContain("/opt/owner-b-leaked");
  });

  it("aborts in-flight GET on machine switch, Retry, and unmount, and fences same-tick double-click and ABA owner re-entry", async () => {
    await act(async () => setToken("hidden-aba-1"));
    await act(async () => root.render(<HiddenAgentDirs />));
    const get1 = calls[0];
    expect(get1.signal?.aborted).toBe(false);

    // Machine switch aborts GET 1.
    const machineSel = getMachineSelect()!;
    await act(async () => {
      machineSel.value = "other";
      machineSel.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(get1.signal?.aborted).toBe(true);
    const get2 = calls[1];
    expect(get2.signal?.aborted).toBe(false);

    // Resolve GET 2 and double-click switch in the exact same tick -> only 1 PUT allowed.
    await act(async () =>
      get2.resolve({
        rules: [{ pattern: "/opt/dup-rule", enabled: true, action: "block" }],
      } satisfies HiddenAgentDirsState),
    );
    await ensureExpanded();
    const sw = getFirstSwitch()!;
    const beforePuts = calls.length;
    await act(async () => {
      sw.click();
      sw.click();
    });
    expect(calls.length - beforePuts).toBe(1);
    const abaPut = calls.at(-1)!;

    // ABA owner switch (same token via setPairedToken): old PUT must still be fenced.
    await act(async () => setPairedToken("hidden-aba-1"));
    const postAbaGet = calls.at(-1)!;
    expect(postAbaGet.method).toBe("GET");
    await act(async () =>
      postAbaGet.resolve({
        rules: [{ pattern: "/opt/post-aba", enabled: true, action: "block" }],
      } satisfies HiddenAgentDirsState),
    );
    await act(async () =>
      abaPut.resolve({
        rules: [{ pattern: "/opt/stale-aba", enabled: false, action: "block" }],
      } satisfies HiddenAgentDirsState),
    );
    expect(host.textContent).toContain("/opt/post-aba");
    expect(host.textContent).not.toContain("/opt/stale-aba");

    // Unmount aborts an active GET cleanly.
    const selAfter = getMachineSelect()!;
    await act(async () => {
      selAfter.value = "other";
      selAfter.dispatchEvent(new Event("change", { bubbles: true }));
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
    const tokens = ["mbt-hd-a", "mbt-hd-b", "mbt-hd-c"] as const;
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
      const rng = createPrng(seed * 7331);
      calls.length = 0;
      nextCallId = 1;
      scope.machines = bothMachines;
      await act(async () => setToken(`${tokens[0]}-s${seed}`));

      let mounted = true;
      let curOwner = credentialOwner();
      let curMachine = "computer";
      let viewEpoch = 1;
      let expectedState: HiddenAgentDirsState | null = null;
      let expectedError = "";
      let expectedBusy = false;
      let activeGetId: number | null = null;
      let activePutPrev: HiddenAgentDirsState | null = null;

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

      await act(async () => root.render(<HiddenAgentDirs />));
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
        // No foreign owner or foreign machine rule/error leakage.
        for (const req of tracked.values()) {
          if (req.call.owner !== curOwner || req.call.machine !== curMachine) {
            expect(text).not.toContain(`/opt/${req.call.owner}/${req.call.machine}/${req.call.id}`);
            expect(text).not.toContain(`gerr-${req.call.owner}-${req.call.machine}-${req.call.id}`);
            expect(text).not.toContain(`perr-${req.call.owner}-${req.call.machine}-${req.call.id}`);
          }
        }

        if (expectedError) {
          expect(text).toContain(expectedError);
        }
        if (expectedState) {
          for (const r of expectedState.rules) {
            expect(text).toContain(r.pattern);
          }
          const sw = getFirstSwitch();
          if (sw) expect(sw.disabled).toBe(expectedBusy);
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
                  rules: [{ pattern: `/opt/${req.call.owner}/${req.call.machine}/${req.call.id}`, enabled: true, action: "block" }],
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
            await act(async () => root.render(<HiddenAgentDirs />));
            syncNewCalls();
            await ensureExpanded();
          }
          continue;
        }

        if (action < 22 && liveGet) {
          if (rng.bool(0.8)) {
            const nextState: HiddenAgentDirsState = {
              rules: [{ pattern: `/opt/${liveGet.call.owner}/${liveGet.call.machine}/${liveGet.call.id}`, enabled: true, action: "block" }],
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
          if (rng.bool(0.6)) {
            const nextState: HiddenAgentDirsState = {
              rules: livePut.call.json?.rules ?? [],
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
                rules: [{ pattern: `/opt/${req.call.owner}/${req.call.machine}/${req.call.id}`, enabled: true, action: "block" }],
              });
            } else {
              const prefix = req.call.method === "GET" ? "gerr" : "perr";
              req.call.reject(new Error(`${prefix}-${req.call.owner}-${req.call.machine}-${req.call.id}`));
            }
          });
        } else if (action < 70 && expectedState && !expectedBusy) {
          await ensureExpanded();
          const sw = getFirstSwitch();
          if (sw) {
            const before = calls.length;
            const doDouble = rng.bool(0.45);
            const curState: HiddenAgentDirsState = expectedState;
            activePutPrev = curState;
            const toggledRules = curState.rules.map((r, idx) => (idx === 0 ? { ...r, enabled: !r.enabled } : r));
            expectedState = { ...curState, rules: toggledRules };
            expectedError = "";
            expectedBusy = true;
            await act(async () => {
              sw.click();
              if (doDouble) sw.click();
            });
            expect(calls.length - before).toBe(1);
            if (doDouble) hits.doubleClickBlocked++;
            syncNewCalls();
          }
        } else if (action < 80) {
          const prevMachine = curMachine;
          const tok = rng.pick(tokens);
          await act(async () => setPairedToken(`${tok}-s${seed}`));
          curOwner = credentialOwner();
          curMachine = scope.machines[0]?.id ?? "";
          if (curMachine === prevMachine) hits.ownerSwitchSameMachine++;
          startNewView();
          syncNewCalls();
        } else if (action < 88 && !expectedBusy) {
          const nextMachine = curMachine === "computer" ? "other" : "computer";
          const machineSel = getMachineSelect();
          if (machineSel) {
            curMachine = nextMachine;
            startNewView();
            await act(async () => {
              machineSel.value = nextMachine;
              machineSel.dispatchEvent(new Event("change", { bubbles: true }));
            });
            syncNewCalls();
          }
        } else if (action < 94 && expectedError) {
          const retryBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
            (b) => b.textContent === t("hidden-agent-dirs.retry"),
          );
          if (retryBtn) {
            startNewView();
            await act(async () => retryBtn.click());
            syncNewCalls();
          }
        } else {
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
