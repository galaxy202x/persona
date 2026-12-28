// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import type { Todo, TodoDecision } from "../../lib/todos";
import type { Machine, Session } from "../../lib/types";
import { runMbtAsync } from "../../test/mbt-engine";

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

interface PendingDecisionCall {
  todoId: string;
  ownerAtStart: string;
  scopeGenAtStart: number;
  d: Deferred<TodoDecision[]>;
  settled: boolean;
}

interface PendingSendCall {
  mid: string;
  sid: string;
  text: string;
  ownerAtStart: string;
  scopeGenAtStart: number;
  d: Deferred<boolean>;
  settled: boolean;
}

interface PendingApiMsg {
  path: string;
  ownerAtStart: string;
  d: Deferred<unknown>;
  settled: boolean;
}

const mocks = vi.hoisted(() => ({
  decisions: [] as PendingDecisionCall[],
  queuedSends: [] as PendingSendCall[],
  adopted: [] as Array<{ manager: string | undefined; sid: string; mid: string; ownerAtCall: string }>,
  apiMsgs: [] as PendingApiMsg[],
  openNewCalls: [] as Array<{ todoId: string; onStarted?: () => void }>,
  openFromPage: vi.fn(),
  refreshTodos: vi.fn(async () => {}),
  refresh: vi.fn(async () => {}),
  refreshAssistant: vi.fn(async () => {}),
  updateTodo: vi.fn(async () => ({})),
  askPersonaOf: vi.fn(async () => ({ sent: Promise.resolve(true) })),
  currentOwnerGetter: (() => "") as () => string,
  currentScopeGenGetter: (() => 0) as () => number,
}));

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  mocks.currentOwnerGetter = () => actual.credentialOwner();
  return {
    ...actual,
    api: vi.fn((path: string) => {
      if (path.includes("/messages")) {
        const d = deferred<unknown>();
        mocks.apiMsgs.push({ path, ownerAtStart: actual.credentialOwner(), d, settled: false });
        return d.promise;
      }
      return Promise.resolve({});
    }),
  };
});

vi.mock("./todo-history", () => ({
  fetchTodoDecisions: vi.fn((todoId: string) => {
    const d = deferred<TodoDecision[]>();
    mocks.decisions.push({
      todoId,
      ownerAtStart: mocks.currentOwnerGetter(),
      scopeGenAtStart: mocks.currentScopeGenGetter(),
      d,
      settled: false,
    });
    return d.promise;
  }),
}));

vi.mock("../../lib/outbox-ask", () => ({
  adoptConversation: vi.fn((manager: string | undefined, sid: string, mid: string) => {
    mocks.adopted.push({ manager, sid, mid, ownerAtCall: mocks.currentOwnerGetter() });
  }),
  queueToSession: vi.fn((mid: string, sid: string, payload: { text: string }) => {
    const d = deferred<boolean>();
    const entry: PendingSendCall = {
      mid,
      sid,
      text: payload.text,
      ownerAtStart: mocks.currentOwnerGetter(),
      scopeGenAtStart: mocks.currentScopeGenGetter(),
      d,
      settled: false,
    };
    mocks.queuedSends.push(entry);
    return { id: `outbox-${mocks.queuedSends.length}`, sent: d.promise };
  }),
}));

vi.mock("../../lib/ask-persona", () => ({
  askPersonaOf: (...args: unknown[]) => mocks.askPersonaOf(...(args as [])),
}));

vi.mock("../../lib/new-agent", () => ({
  openNewAgent: vi.fn((opts: { continuation?: { todo?: { id: string } }; onStarted?: () => void }) => {
    mocks.openNewCalls.push({
      todoId: opts.continuation?.todo?.id ?? "",
      onStarted: opts.onStarted,
    });
  }),
}));

vi.mock("../../lib/handoff", () => ({
  openFromPage: (...args: unknown[]) => mocks.openFromPage(...args),
}));

vi.mock("../../lib/todo-writes", () => ({
  updateTodo: (...args: unknown[]) => mocks.updateTodo(...(args as [])),
}));

vi.mock("../../lib/sessions", () => ({
  useFullAgentSessions: vi.fn(() => ({
    sessions: [
      {
        machine_id: "m1",
        session_id: "agent-1",
        title: "Worker One",
        cwd: "/repo",
        updated_at: "2026-12-20T10:00:00Z",
        capabilities: { send: true },
      } as Session,
    ],
    loaded: true,
    error: null,
  })),
}));

vi.mock("../../lib/store", async (orig) => {
  const actual = await orig<typeof import("../../lib/store")>();
  return {
    ...actual,
    refreshTodos: (...args: unknown[]) => mocks.refreshTodos(...(args as [])),
    refresh: (...args: unknown[]) => mocks.refresh(...(args as [])),
    refreshAssistant: (...args: unknown[]) => mocks.refreshAssistant(...(args as [])),
  };
});

import { credentialOwner, setToken } from "../../lib/api";
import { getState } from "../../lib/store";
import { HandoverDialog } from "./HandoverDialog";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MACHINES: Machine[] = [
  { id: "m1", name: "Mac Studio", online: true } as Machine,
];

const TODO_A: Todo = {
  id: "todo-a",
  title: "Todo Alpha",
  notes: "Notes for Alpha",
  manager: "mgr-a",
  created_at: "2026-12-20T09:00:00Z",
  updated_at: "2026-12-20T09:00:00Z",
  agents: [],
};

const TODO_B: Todo = {
  id: "todo-b",
  title: "Todo Beta",
  notes: "Notes for Beta",
  manager: "mgr-b",
  created_at: "2026-12-20T09:05:00Z",
  updated_at: "2026-12-20T09:05:00Z",
  agents: [],
};

const beforeStore = { ...getState() };

async function flush(): Promise<void> {
  await act(async () => {
    for (let i = 0; i < 6; i++) await Promise.resolve();
  });
}

function buttonByText(label: string): HTMLButtonElement | undefined {
  return [...document.querySelectorAll<HTMLButtonElement>("button")].find(
    (b) => b.textContent?.trim() === label,
  );
}

function setTextValue(el: HTMLTextAreaElement | HTMLInputElement, value: string): Promise<void> {
  return act(async () => {
    const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
    Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
    el.dispatchEvent(new Event("change", { bubbles: true }));
  });
}

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: false,
    media: query,
    addListener() {},
    removeListener() {},
    addEventListener() {},
    removeEventListener() {},
  }));
  setToken("handover-owner-1");
  mocks.decisions = [];
  mocks.queuedSends = [];
  mocks.adopted = [];
  mocks.apiMsgs = [];
  mocks.openNewCalls = [];
  mocks.openFromPage.mockClear();
  mocks.refreshTodos.mockClear();
  mocks.refresh.mockClear();
  mocks.refreshAssistant.mockClear();
  mocks.updateTodo.mockClear();
  mocks.askPersonaOf.mockClear();
  Object.assign(getState(), {
    assistant: {
      manager: "mgr-a",
      machine_id: "m1",
      main: "main-session",
      conversations: [
        {
          machine_id: "m1",
          session_id: "main-session",
          title: "Main",
          assistant: true,
          capabilities: { send: true },
        },
      ],
      leaders: [],
    },
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  Object.assign(getState(), beforeStore);
  vi.unstubAllGlobals();
});

describe("HandoverDialog credential-owner and todo-scope fencing", () => {
  it("aborts submitPersona across credential owner switch before adoptConversation/queueToSession and before late outbox completion", async () => {
    const onClose = vi.fn();

    await act(async () => {
      root.render(<HandoverDialog open={true} todo={TODO_A} machines={MACHINES} onClose={onClose} />);
    });

    // Click Send to Persona (fetches decisions first).
    await act(async () => {
      buttonByText("Hand to Persona")!.click();
    });
    expect(mocks.decisions).toHaveLength(1);
    const dec1 = mocks.decisions[0];

    // Switch credential owner while fetchTodoDecisions is still in flight.
    await act(async () => {
      setToken("handover-owner-2");
    });
    await flush();

    // Send button must immediately unblock after owner change.
    expect(buttonByText("Hand to Persona")!.disabled).toBe(false);

    // Late decision resolution from owner 1 must NOT adopt/queue/close on owner 2!
    await act(async () => {
      dec1.settled = true;
      dec1.d.resolve([]);
    });
    await flush();
    expect(mocks.adopted).toHaveLength(0);
    expect(mocks.queuedSends).toHaveLength(0);
    expect(onClose).not.toHaveBeenCalled();

    // Start a fresh Persona submit under owner 2, resolve decisions, then switch to owner 3 while entry.sent is pending.
    await act(async () => {
      buttonByText("Hand to Persona")!.click();
    });
    expect(mocks.decisions).toHaveLength(2);
    await act(async () => {
      mocks.decisions[1].settled = true;
      mocks.decisions[1].d.resolve([]);
    });
    await flush();
    expect(mocks.queuedSends).toHaveLength(1);
    const send2 = mocks.queuedSends[0];

    await act(async () => {
      setToken("handover-owner-3");
    });
    await flush();

    await act(async () => {
      send2.settled = true;
      send2.d.resolve(true);
    });
    await flush();
    expect(mocks.refreshAssistant).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
    expect(mocks.openFromPage).not.toHaveBeenCalled();
  });

  it("suppresses submitExisting refresh/close/navigation when credential owner changes while POST /messages is in flight", async () => {
    const onClose = vi.fn();

    await act(async () => {
      root.render(<HandoverDialog open={true} todo={TODO_A} machines={MACHINES} onClose={onClose} />);
    });

    await act(async () => {
      buttonByText("Existing agent")!.click();
    });
    await act(async () => {
      buttonByText("Send and hand over")!.click();
    });
    expect(mocks.apiMsgs).toHaveLength(1);

    // Switch credential owner while POST /messages is in flight.
    await act(async () => {
      setToken("handover-owner-2");
    });
    await flush();

    await act(async () => {
      mocks.apiMsgs[0].settled = true;
      mocks.apiMsgs[0].d.resolve({});
    });
    await flush();

    expect(mocks.refreshTodos).not.toHaveBeenCalled();
    expect(mocks.refresh).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
    expect(mocks.openFromPage).not.toHaveBeenCalled();
  });

  it("resets prompt, search query, and tab when todo changes while open, and fences openNew onStarted to the initiating todo generation", async () => {
    const onClose = vi.fn();

    await act(async () => {
      root.render(<HandoverDialog open={true} todo={TODO_A} machines={MACHINES} onClose={onClose} />);
    });

    // Switch to Existing agent, type a search query and a prompt for Todo A.
    await act(async () => {
      buttonByText("Existing agent")!.click();
    });
    const searchInput = document.querySelector<HTMLInputElement>('[role="dialog"] input')!;
    await setTextValue(searchInput, "Worker");
    const textarea = document.querySelector<HTMLTextAreaElement>("textarea")!;
    await setTextValue(textarea, "Prompt strictly for Todo A");

    // Also launch New agent for Todo A and capture its onStarted callback.
    await act(async () => {
      buttonByText("New agent")!.click();
    });
    await act(async () => {
      buttonByText("Choose Computer and Launcher")!.click();
    });
    await flush();
    expect(mocks.openNewCalls).toHaveLength(1);
    const todoAOnStarted = mocks.openNewCalls[0].onStarted!;

    // Switch todo to Todo B while keeping open={true}.
    await act(async () => {
      root.render(<HandoverDialog open={true} todo={TODO_B} machines={MACHINES} onClose={onClose} />);
    });
    await flush();

    // Prompt must be cleared and tab reset to Persona (not leaking Todo A's prompt or New agent tab).
    expect(document.querySelector<HTMLTextAreaElement>("textarea")!.value).toBe("");
    expect(buttonByText("Hand to Persona")).toBeDefined();

    // Switching to Existing agent on Todo B must have an empty search query.
    await act(async () => {
      buttonByText("Existing agent")!.click();
    });
    const searchB = document.querySelector<HTMLInputElement>('[role="dialog"] input')!;
    expect(searchB.value).toBe("");

    // Late onStarted callback from Todo A's New Agent sheet must NOT close Todo B's dialog.
    act(() => {
      todoAOnStarted();
    });
    expect(onClose).not.toHaveBeenCalled();
  });

  it("MBT: preserves cross-todo and cross-owner fencing across seeded submits, todo switches, owner switches, and late callbacks", async () => {
    const cov = {
      ownerSwitchDuringDecisions: 0,
      ownerSwitchDuringOutbox: 0,
      todoSwitchWhileOpen: 0,
      staleOnStartedIgnored: 0,
      cleanPersonaCommit: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      mocks.decisions = [];
      mocks.queuedSends = [];
      mocks.adopted = [];
      mocks.openNewCalls = [];
      mocks.openFromPage.mockClear();
      mocks.refreshAssistant.mockClear();

      let open = true;
      let todoTag: "A" | "B" = "A";
      let ownerSeq = 1;
      setToken(`mbt-ho-${seed}-${ownerSeq}`);
      let scopeGen = 1;
      mocks.currentScopeGenGetter = () => scopeGen;
      let badAdoptCount = 0;
      let badCloseCount = 0;

      const onClose = () => {
        if (!open) badCloseCount += 1;
        // Record close validity via expectedCloseScope checked in step.
        if (!expectedCloseAllowed) badCloseCount += 1;
        expectedCloseAllowed = false;
      };
      let expectedCloseAllowed = false;

      const renderCurrent = async () => {
        const todo = todoTag === "A" ? TODO_A : TODO_B;
        await act(async () => {
          root.render(<HandoverDialog open={open} todo={todo} machines={MACHINES} onClose={onClose} />);
        });
      };

      await renderCurrent();

      type Action =
        | { type: "typePrompt" }
        | { type: "submitPersona" }
        | { type: "openNew" }
        | { type: "switchTodo" }
        | { type: "switchOwner" }
        | { type: "settleDecision"; idx: number }
        | { type: "settleSend"; idx: number; ok: boolean }
        | { type: "fireNewStarted"; idx: number };

      const newStartedMeta = new Map<number, { scopeGen: number; owner: string }>();

      const result = await runMbtAsync<Record<string, never>, Action, Record<string, never>>(
        {
          name: "HandoverDialog.fencing",
          initial: () => ({}),
          actions: (_state, rng) => {
            const openDecs = mocks.decisions.filter((x) => !x.settled);
            const openSends = mocks.queuedSends.filter((x) => !x.settled);
            const choices: Action[] = [
              { type: "typePrompt" },
              { type: "submitPersona" },
              { type: "submitPersona" },
              { type: "openNew" },
              { type: "switchTodo" },
              { type: "switchOwner" },
            ];
            if (openDecs.length > 0) {
              choices.push({ type: "settleDecision", idx: rng.int(openDecs.length) });
            }
            if (openSends.length > 0) {
              const idx = rng.int(openSends.length);
              choices.push({ type: "settleSend", idx, ok: true }, { type: "settleSend", idx, ok: false });
            }
            if (mocks.openNewCalls.length > 0) {
              choices.push({ type: "fireNewStarted", idx: rng.int(mocks.openNewCalls.length) });
            }
            return choices;
          },
          step: async (state, action) => {
            const curTodo = todoTag === "A" ? TODO_A : TODO_B;
            const curOwner = credentialOwner();
            const openDecs = mocks.decisions.filter((x) => !x.settled);
            const openSends = mocks.queuedSends.filter((x) => !x.settled);

            if (action.type === "typePrompt") {
              const ta = document.querySelector<HTMLTextAreaElement>("textarea");
              if (ta) await setTextValue(ta, `Prompt-${curTodo.id}-${scopeGen}`);
            } else if (action.type === "submitPersona") {
              const personaTab = buttonByText("Persona");
              if (personaTab) {
                await act(async () => {
                  personaTab.click();
                });
              }
              const sendBtn = buttonByText("Hand to Persona");
              if (sendBtn && !sendBtn.disabled) {
                await act(async () => {
                  sendBtn.click();
                });
              }
            } else if (action.type === "openNew") {
              const newTab = buttonByText("New agent");
              if (newTab) {
                await act(async () => {
                  newTab.click();
                });
              }
              const chooseBtn = buttonByText("Choose Computer and Launcher");
              if (chooseBtn && !chooseBtn.disabled) {
                const beforeLen = mocks.openNewCalls.length;
                await act(async () => {
                  chooseBtn.click();
                });
                await flush();
                for (let k = beforeLen; k < mocks.openNewCalls.length; k++) {
                  newStartedMeta.set(k, { scopeGen, owner: curOwner });
                }
              }
            } else if (action.type === "switchTodo") {
              todoTag = todoTag === "A" ? "B" : "A";
              scopeGen += 1;
              cov.todoSwitchWhileOpen += 1;
              await renderCurrent();
            } else if (action.type === "switchOwner") {
              if (openDecs.some((d) => d.ownerAtStart === curOwner)) cov.ownerSwitchDuringDecisions += 1;
              if (openSends.some((s) => s.ownerAtStart === curOwner)) cov.ownerSwitchDuringOutbox += 1;
              ownerSeq += 1;
              scopeGen += 1;
              await act(async () => {
                setToken(`mbt-ho-${seed}-${ownerSeq}`);
              });
              await flush();
            } else if (action.type === "settleDecision" && openDecs.length > 0) {
              const pick = openDecs[action.idx % openDecs.length];
              const adoptBefore = mocks.adopted.length;
              pick.settled = true;
              await act(async () => {
                pick.d.resolve([]);
              });
              await flush();
              if (mocks.adopted.length > adoptBefore) {
                const lastAdopt = mocks.adopted.at(-1)!;
                if (
                  pick.ownerAtStart !== curOwner ||
                  pick.scopeGenAtStart !== scopeGen ||
                  pick.todoId !== curTodo.id ||
                  lastAdopt.ownerAtCall !== pick.ownerAtStart
                ) {
                  badAdoptCount += 1;
                }
              }
            } else if (action.type === "settleSend" && openSends.length > 0) {
              const pick = openSends[action.idx % openSends.length];
              const isFresh =
                action.ok &&
                pick.ownerAtStart === curOwner &&
                pick.scopeGenAtStart === scopeGen &&
                pick.text.includes(`todo_id: ${curTodo.id}`);
              expectedCloseAllowed = isFresh;
              pick.settled = true;
              await act(async () => {
                pick.d.resolve(action.ok);
              });
              await flush();
              if (isFresh && !expectedCloseAllowed) cov.cleanPersonaCommit += 1;
              expectedCloseAllowed = false;
            } else if (action.type === "fireNewStarted" && mocks.openNewCalls.length > 0) {
              const idx = action.idx % mocks.openNewCalls.length;
              const call = mocks.openNewCalls[idx];
              const meta = newStartedMeta.get(idx);
              const isFresh = Boolean(meta && meta.scopeGen === scopeGen && meta.owner === curOwner);
              expectedCloseAllowed = isFresh;
              act(() => {
                call.onStarted?.();
              });
              if (!isFresh) cov.staleOnStartedIgnored += 1;
              expectedCloseAllowed = false;
            }
            return { state, observed: {} };
          },
          invariants: () => {
            const violations: string[] = [];
            if (badAdoptCount > 0) violations.push(`adopted/queued conversation for stale owner or todo (${badAdoptCount})`);
            if (badCloseCount > 0) violations.push(`unauthorized onClose called (${badCloseCount})`);
            const ta = document.querySelector<HTMLTextAreaElement>("textarea");
            const otherId = todoTag === "A" ? "todo-b" : "todo-a";
            if (ta && ta.value.includes(otherId)) {
              violations.push(`leaked prompt "${ta.value}" from ${otherId}`);
            }
            return violations;
          },
        },
        seed,
        { steps: 25 },
      );

      expect(result.ok, result.violation ? result.violation.message : undefined).toBe(true);
      act(() => root.unmount());
      root = createRoot(host);
    }

    expect(cov.ownerSwitchDuringDecisions).toBeGreaterThan(0);
    expect(cov.ownerSwitchDuringOutbox).toBeGreaterThan(0);
    expect(cov.todoSwitchWhileOpen).toBeGreaterThan(0);
    expect(cov.staleOnStartedIgnored).toBeGreaterThan(0);
    expect(cov.cleanPersonaCommit).toBeGreaterThan(0);
  });
});
