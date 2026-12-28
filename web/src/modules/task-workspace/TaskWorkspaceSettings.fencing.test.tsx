// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { resetTodosV2StateForTest } from "../../lib/settings/task-attention";
import { runMbtAsync } from "../../test/mbt-engine";
import enTaskWorkspace from "./locales/en/task-workspace.json";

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
  toasts: [] as Array<{ msg: string; tone?: string }>,
  refreshTodosCalls: [] as Array<{ ownerAtCall: string; mountedAtCall: boolean }>,
  refreshAssistantCalls: [] as Array<{ ownerAtCall: string; mountedAtCall: boolean }>,
  patchAssistantCalls: [] as Array<{ patch: Record<string, unknown>; ownerAtCall: string; mountedAtCall: boolean }>,
  ownerGetter: (() => "") as () => string,
  mountedFlag: true,
}));

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  toast: vi.fn((msg: string, tone?: string) => {
    mocks.toasts.push({ msg, tone });
  }),
}));

vi.mock("../../lib/store", async (orig) => {
  const actual = await orig<typeof import("../../lib/store")>();
  return {
    ...actual,
    patchAssistant: vi.fn((patch: Record<string, unknown>) => {
      mocks.patchAssistantCalls.push({
        patch,
        ownerAtCall: mocks.ownerGetter(),
        mountedAtCall: mocks.mountedFlag,
      });
      actual.patchAssistant(patch);
    }),
    refreshTodos: vi.fn(async () => {
      mocks.refreshTodosCalls.push({
        ownerAtCall: mocks.ownerGetter(),
        mountedAtCall: mocks.mountedFlag,
      });
    }),
    refreshAssistant: vi.fn(async () => {
      mocks.refreshAssistantCalls.push({
        ownerAtCall: mocks.ownerGetter(),
        mountedAtCall: mocks.mountedFlag,
      });
    }),
  };
});

import { credentialOwner, setToken } from "../../lib/api";
import { getState, reset as resetStore } from "../../lib/store";
import { clearWorkspaceCache } from "./api";
import { TaskWorkspaceSettings } from "./TaskWorkspaceSettings";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function jsonResp(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

async function flush(): Promise<void> {
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

function findDigestButton(rootEl: HTMLElement, minutes: 0 | 30 | 60 | 120): HTMLButtonElement | undefined {
  const group = rootEl.querySelector<HTMLElement>('[data-todos-v2-pref="todos_v2_digest_window_minutes"]');
  if (!group) return undefined;
  const label = minutes === 0
    ? t("settings-labs.todos_v2_digest_off")
    : t("settings-labs.todos_v2_minutes", { minutes });
  return [...group.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === label);
}

interface PendingPut {
  minutes: number;
  ownerAtStart: string;
  d: Deferred<Response>;
  settled: boolean;
}

interface PendingPatch {
  next: boolean;
  ownerAtStart: string;
  d: Deferred<Response>;
  settled: boolean;
}

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  mocks.ownerGetter = () => credentialOwner();
  mocks.mountedFlag = true;
  mocks.toasts = [];
  mocks.refreshTodosCalls = [];
  mocks.refreshAssistantCalls = [];
  mocks.patchAssistantCalls = [];

  await initI18n("en", {
    en: async () => ({
      default: Object.fromEntries(Object.entries(enTaskWorkspace).map(([k, v]) => [`task-workspace.${k}`, v])),
      fallbacks: {},
    }),
  });
  localStorage.clear();
  resetStore();
  resetTodosV2StateForTest();
  resetManagerChoice();
  setRosterDefault("assistant");
  clearWorkspaceCache();
  setToken("tw-owner-A");
  Object.assign(getState(), {
    loaded: true,
    machines: [{ id: "m-dev", name: "Dev Mac", online: true }],
    assistant: {
      manager: "assistant",
      todos_v2: true,
      todos_v2_digest_window_minutes: 30,
    },
  });
  history.replaceState(null, "", "/settings?tab=integrations&integration=builtin_module%3Atask-workspace");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  mocks.mountedFlag = false;
  act(() => root.unmount());
  host.remove();
  resetStore();
  resetTodosV2StateForTest();
  resetManagerChoice();
  clearWorkspaceCache();
  localStorage.clear();
  vi.unstubAllGlobals();
});

describe("TaskWorkspaceSettings save and credential-owner fencing", () => {
  it("drops stale saveDigestWindow completion after switching credential owner so it cannot patch the new hub store", async () => {
    const puts: PendingPut[] = [];
    let digestByOwner: Record<string, number> = {};

    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://hub.example.com");
      const method = init?.method ?? "GET";
      const manager = new Headers(init?.headers).get(MANAGER_HEADER) ?? "assistant";
      const curOwner = credentialOwner();
      const body = init?.body ? JSON.parse(String(init.body)) : undefined;

      if (url.pathname === "/api/v1/modules/task-workspace/directions") {
        return Promise.resolve(jsonResp({ manager, directions: [] }));
      }
      if (url.pathname === "/api/v1/modules/task-workspace/attention-prefs") {
        if (method === "PUT") {
          const d = deferred<Response>();
          puts.push({ minutes: body.digest_window_minutes, ownerAtStart: curOwner, d, settled: false });
          return d.promise;
        }
        return Promise.resolve(jsonResp({ manager, digest_window_minutes: digestByOwner[curOwner] ?? 30 }));
      }
      if (url.pathname === "/api/v1/assistant") {
        return Promise.resolve(jsonResp({
          manager,
          machine_id: "m-dev",
          todos_v2: true,
          owner_words_triage_enabled: false,
          todos_v2_auto_seen: "all_autonomous",
          todos_v2_pending_review_sla_hours: 24,
          todos_v2_digest_window_minutes: digestByOwner[curOwner] ?? 30,
        }));
      }
      return Promise.resolve(jsonResp({}));
    }));

    await act(async () => {
      root.render(<TaskWorkspaceSettings tab="task-workspace" />);
    });
    await flush();

    // Change digest window from 30 to 120 under owner A (kept in flight).
    const btn120 = findDigestButton(host, 120)!;
    expect(btn120).toBeDefined();
    await act(async () => {
      btn120.click();
    });
    await flush();
    expect(puts).toHaveLength(1);
    const putA = puts[0];
    expect(putA.minutes).toBe(120);

    // Switch to owner B whose hub ALSO uses manager="assistant" with digest window 0.
    await act(async () => {
      setToken("tw-owner-B");
      const ownerB = credentialOwner();
      digestByOwner[ownerB] = 0;
      Object.assign(getState(), {
        assistant: {
          manager: "assistant",
          todos_v2: true,
          todos_v2_digest_window_minutes: 0,
        },
      });
    });
    await flush();

    mocks.patchAssistantCalls = [];
    mocks.refreshTodosCalls = [];

    // Owner A's stale PUT resolves now: must NOT patch Owner B's store or trigger refreshTodos!
    putA.settled = true;
    await act(async () => {
      putA.d.resolve(jsonResp({ manager: "assistant", digest_window_minutes: 120 }));
    });
    await flush();

    expect(mocks.patchAssistantCalls).toHaveLength(0);
    expect(mocks.refreshTodosCalls).toHaveLength(0);
    expect(getState().assistant?.todos_v2_digest_window_minutes).toBe(0);
  });

  it("suppresses patchAssistant and refreshTodos when saveDigestWindow settles after unmount", async () => {
    const puts: PendingPut[] = [];

    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://hub.example.com");
      const method = init?.method ?? "GET";
      const manager = new Headers(init?.headers).get(MANAGER_HEADER) ?? "assistant";
      const body = init?.body ? JSON.parse(String(init.body)) : undefined;

      if (url.pathname === "/api/v1/modules/task-workspace/directions") {
        return Promise.resolve(jsonResp({ manager, directions: [] }));
      }
      if (url.pathname === "/api/v1/modules/task-workspace/attention-prefs") {
        if (method === "PUT") {
          const d = deferred<Response>();
          puts.push({ minutes: body.digest_window_minutes, ownerAtStart: credentialOwner(), d, settled: false });
          return d.promise;
        }
        return Promise.resolve(jsonResp({ manager, digest_window_minutes: 30 }));
      }
      if (url.pathname === "/api/v1/assistant") {
        return Promise.resolve(jsonResp({
          manager,
          machine_id: "m-dev",
          todos_v2: true,
          owner_words_triage_enabled: false,
          todos_v2_auto_seen: "all_autonomous",
          todos_v2_pending_review_sla_hours: 24,
          todos_v2_digest_window_minutes: 30,
        }));
      }
      return Promise.resolve(jsonResp({}));
    }));

    await act(async () => {
      root.render(<TaskWorkspaceSettings tab="task-workspace" />);
    });
    await flush();

    const btn60 = findDigestButton(host, 60)!;
    expect(btn60).toBeDefined();
    await act(async () => {
      btn60.click();
    });
    await flush();
    expect(puts).toHaveLength(1);

    // Unmount settings before PUT finishes.
    mocks.mountedFlag = false;
    act(() => root.unmount());
    root = createRoot(host);

    mocks.patchAssistantCalls = [];
    mocks.refreshTodosCalls = [];

    puts[0].settled = true;
    await act(async () => {
      puts[0].d.resolve(jsonResp({ manager: "assistant", digest_window_minutes: 60 }));
    });
    await flush();

    expect(mocks.patchAssistantCalls).toHaveLength(0);
    expect(mocks.refreshTodosCalls).toHaveLength(0);
  });

  it("suppresses setOwnerWordsTriageEnabled refreshAssistant and toast if credentialOwner changes synchronously before unmount", async () => {
    const patches: PendingPatch[] = [];

    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://hub.example.com");
      const method = init?.method ?? "GET";
      const manager = new Headers(init?.headers).get(MANAGER_HEADER) ?? "assistant";
      const body = init?.body ? JSON.parse(String(init.body)) : undefined;

      if (url.pathname === "/api/v1/modules/task-workspace/directions") {
        return Promise.resolve(jsonResp({ manager, directions: [] }));
      }
      if (url.pathname === "/api/v1/modules/task-workspace/attention-prefs") {
        return Promise.resolve(jsonResp({ manager, digest_window_minutes: 30 }));
      }
      if (url.pathname === "/api/v1/assistant") {
        if (method === "PATCH") {
          const d = deferred<Response>();
          patches.push({ next: Boolean(body.owner_words_triage_enabled), ownerAtStart: credentialOwner(), d, settled: false });
          return d.promise;
        }
        return Promise.resolve(jsonResp({
          manager,
          machine_id: "m-dev",
          todos_v2: true,
          owner_words_triage_enabled: false,
          todos_v2_auto_seen: "all_autonomous",
          todos_v2_pending_review_sla_hours: 24,
          todos_v2_digest_window_minutes: 30,
        }));
      }
      return Promise.resolve(jsonResp({}));
    }));

    await act(async () => {
      root.render(<TaskWorkspaceSettings tab="task-workspace" />);
    });
    await flush();

    const toggle = host.querySelector<HTMLButtonElement>('[role="switch"]')!;
    expect(toggle).not.toBeNull();
    await act(async () => {
      toggle.click();
    });
    await flush();
    expect(patches).toHaveLength(1);

    // Rotate credential via localStorage before React commits unmount while PATCH resolves in the same microtask turn.
    mocks.refreshAssistantCalls = [];
    mocks.toasts = [];
    patches[0].settled = true;
    localStorage.setItem("persona.token", "tw-owner-B-rotated");
    patches[0].d.resolve(jsonResp({ manager: "assistant", owner_words_triage_enabled: true }));
    await flush();

    expect(mocks.refreshAssistantCalls).toHaveLength(0);
    expect(mocks.toasts).toHaveLength(0);
  });

  it("MBT: preserves hub store isolation across seeded digest saves, triage toggles, owner switches, and unmounts", async () => {
    const cov = {
      staleDigestDroppedOnOwnerSwitch: 0,
      staleDigestDroppedOnUnmount: 0,
      staleTriageDropped: 0,
      freshDigestCommitted: 0,
      freshTriageCommitted: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      resetStore();
      resetTodosV2StateForTest();
      clearWorkspaceCache();
      let ownerSeq = 1;
      setToken(`mbt-tw-${seed}-${ownerSeq}`);
      let curOwner = credentialOwner();
      let mounted = true;
      mocks.mountedFlag = true;
      mocks.toasts = [];
      mocks.refreshTodosCalls = [];
      mocks.refreshAssistantCalls = [];
      mocks.patchAssistantCalls = [];

      const puts: PendingPut[] = [];
      const patches: PendingPatch[] = [];
      const digestByOwner = new Map<string, number>([[curOwner, 30]]);
      const triageByOwner = new Map<string, boolean>([[curOwner, false]]);

      const resetStoreForOwner = (ownerKey: string) => {
        const d = digestByOwner.get(ownerKey) ?? 30;
        Object.assign(getState(), {
          loaded: true,
          machines: [{ id: "m-dev", name: "Dev Mac", online: true }],
          assistant: {
            manager: "assistant",
            todos_v2: true,
            todos_v2_digest_window_minutes: d,
          },
        });
      };
      resetStoreForOwner(curOwner);

      let unauthorizedMutation = 0;

      vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const url = new URL(String(input), "http://hub.example.com");
        const method = init?.method ?? "GET";
        const manager = new Headers(init?.headers).get(MANAGER_HEADER) ?? "assistant";
        const reqOwner = credentialOwner();
        const body = init?.body ? JSON.parse(String(init.body)) : undefined;

        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return Promise.resolve(jsonResp({ manager, directions: [] }));
        }
        if (url.pathname === "/api/v1/modules/task-workspace/attention-prefs") {
          if (method === "PUT") {
            const d = deferred<Response>();
            puts.push({ minutes: body.digest_window_minutes, ownerAtStart: reqOwner, d, settled: false });
            return d.promise;
          }
          return Promise.resolve(jsonResp({ manager, digest_window_minutes: digestByOwner.get(reqOwner) ?? 30 }));
        }
        if (url.pathname === "/api/v1/assistant") {
          if (method === "PATCH") {
            const d = deferred<Response>();
            patches.push({ next: Boolean(body.owner_words_triage_enabled), ownerAtStart: reqOwner, d, settled: false });
            return d.promise;
          }
          return Promise.resolve(jsonResp({
            manager,
            machine_id: "m-dev",
            todos_v2: true,
            owner_words_triage_enabled: triageByOwner.get(reqOwner) ?? false,
            todos_v2_auto_seen: "all_autonomous",
            todos_v2_pending_review_sla_hours: 24,
            todos_v2_digest_window_minutes: digestByOwner.get(reqOwner) ?? 30,
          }));
        }
        return Promise.resolve(jsonResp({}));
      }));

      const mountSettings = async () => {
        mounted = true;
        mocks.mountedFlag = true;
        await act(async () => {
          root.render(<TaskWorkspaceSettings tab="task-workspace" />);
        });
        await flush();
      };

      await mountSettings();

      type Action =
        | { type: "changeDigest"; minutes: 0 | 30 | 60 | 120 }
        | { type: "toggleTriage" }
        | { type: "switchOwner" }
        | { type: "toggleMount" }
        | { type: "settlePut"; idx: number; ok: boolean }
        | { type: "settlePatch"; idx: number; ok: boolean };

      const digestChoices: ReadonlyArray<0 | 30 | 60 | 120> = [0, 30, 60, 120];

      const result = await runMbtAsync<Record<string, never>, Action, Record<string, never>>(
        {
          name: "TaskWorkspaceSettings.fencing",
          initial: () => ({}),
          actions: (_state, rng) => {
            const openPuts = puts.filter((p) => !p.settled);
            const openPatches = patches.filter((p) => !p.settled);
            const choices: Action[] = [
              { type: "switchOwner" },
              { type: "toggleMount" },
            ];
            if (mounted) {
              const clickableDigests = digestChoices.filter((m) => {
                const b = findDigestButton(host, m);
                return Boolean(b && !b.disabled && b.getAttribute("aria-pressed") !== "true");
              });
              if (clickableDigests.length > 0) {
                const pick = clickableDigests[rng.int(clickableDigests.length)];
                choices.push({ type: "changeDigest", minutes: pick }, { type: "changeDigest", minutes: pick });
              }
              const sw = host.querySelector<HTMLButtonElement>('[role="switch"]');
              if (sw && !sw.disabled) {
                choices.push({ type: "toggleTriage" }, { type: "toggleTriage" });
              }
            } else {
              choices.push({ type: "toggleMount" }, { type: "toggleMount" });
            }
            if (openPuts.length > 0) {
              const idx = rng.int(openPuts.length);
              choices.push({ type: "settlePut", idx, ok: true }, { type: "settlePut", idx, ok: false });
            }
            if (openPatches.length > 0) {
              const idx = rng.int(openPatches.length);
              choices.push({ type: "settlePatch", idx, ok: true }, { type: "settlePatch", idx, ok: false });
            }
            return choices;
          },
          step: async (state, action) => {
            const openPuts = puts.filter((p) => !p.settled);
            const openPatches = patches.filter((p) => !p.settled);

            if (action.type === "changeDigest" && mounted) {
              const btn = findDigestButton(host, action.minutes);
              if (btn && !btn.disabled) {
                await act(async () => {
                  btn.click();
                });
                await flush();
              }
            } else if (action.type === "toggleTriage" && mounted) {
              const sw = host.querySelector<HTMLButtonElement>('[role="switch"]');
              if (sw && !sw.disabled) {
                await act(async () => {
                  sw.click();
                });
                await flush();
              }
            } else if (action.type === "switchOwner") {
              ownerSeq += 1;
              await act(async () => {
                setToken(`mbt-tw-${seed}-${ownerSeq}`);
                curOwner = credentialOwner();
                digestByOwner.set(curOwner, 30);
                triageByOwner.set(curOwner, false);
                resetStoreForOwner(curOwner);
              });
              await flush();
            } else if (action.type === "toggleMount") {
              if (mounted) {
                mounted = false;
                mocks.mountedFlag = false;
                act(() => root.unmount());
                root = createRoot(host);
              } else {
                await mountSettings();
              }
            } else if (action.type === "settlePut" && openPuts.length > 0) {
              const pick = openPuts[action.idx % openPuts.length];
              const patchBefore = mocks.patchAssistantCalls.length;
              const refreshBefore = mocks.refreshTodosCalls.length;
              const isOwnerStale = pick.ownerAtStart !== curOwner;
              const isUnmounted = !mounted;
              pick.settled = true;
              await act(async () => {
                if (action.ok) {
                  digestByOwner.set(pick.ownerAtStart, pick.minutes);
                  pick.d.resolve(jsonResp({ manager: "assistant", digest_window_minutes: pick.minutes }));
                } else {
                  pick.d.resolve(jsonResp({ error: "save failed" }, 500));
                }
              });
              await flush();

              if (isOwnerStale || isUnmounted) {
                if (mocks.patchAssistantCalls.length > patchBefore || mocks.refreshTodosCalls.length > refreshBefore) {
                  unauthorizedMutation += 1;
                } else if (action.ok) {
                  if (isOwnerStale) cov.staleDigestDroppedOnOwnerSwitch += 1;
                  if (isUnmounted) cov.staleDigestDroppedOnUnmount += 1;
                }
              } else if (action.ok && mocks.patchAssistantCalls.length > patchBefore) {
                cov.freshDigestCommitted += 1;
              }
            } else if (action.type === "settlePatch" && openPatches.length > 0) {
              const pick = openPatches[action.idx % openPatches.length];
              const refreshBefore = mocks.refreshAssistantCalls.length;
              const toastsBefore = mocks.toasts.length;
              const isStale = pick.ownerAtStart !== curOwner || !mounted;
              pick.settled = true;
              await act(async () => {
                if (action.ok) {
                  triageByOwner.set(pick.ownerAtStart, pick.next);
                  pick.d.resolve(jsonResp({ manager: "assistant", owner_words_triage_enabled: pick.next }));
                } else {
                  pick.d.resolve(jsonResp({ error: "patch failed" }, 500));
                }
              });
              await flush();

              if (isStale) {
                if (mocks.refreshAssistantCalls.length > refreshBefore || mocks.toasts.length > toastsBefore) {
                  unauthorizedMutation += 1;
                } else {
                  cov.staleTriageDropped += 1;
                }
              } else if (action.ok && mocks.refreshAssistantCalls.length > refreshBefore) {
                cov.freshTriageCommitted += 1;
              }
            }
            return { state, observed: {} };
          },
          invariants: () => {
            const violations: string[] = [];
            if (unauthorizedMutation > 0) {
              violations.push(`stale/unmounted write mutated global store or toasted (${unauthorizedMutation} times)`);
            }
            return violations;
          },
        },
        seed,
        { steps: 25 },
      );

      expect(result.ok, result.violation ? result.violation.message : undefined).toBe(true);
      mocks.mountedFlag = false;
      act(() => root.unmount());
      root = createRoot(host);
    }

    expect(cov.staleDigestDroppedOnOwnerSwitch).toBeGreaterThan(0);
    expect(cov.staleDigestDroppedOnUnmount).toBeGreaterThan(0);
    expect(cov.staleTriageDropped).toBeGreaterThan(0);
    expect(cov.freshDigestCommitted).toBeGreaterThan(0);
    expect(cov.freshTriageCommitted).toBeGreaterThan(0);
  });
});
