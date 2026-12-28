// @vitest-environment jsdom
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import { machineID, sessionID } from "../../lib/ids-wire";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";
import type { MenuItem } from "../../ui/atoms";
import type { PersonalTodo, PersonalTodoHandoffOffers } from "./api";
import { personalTodos } from "./module";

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
  getOffers: vi.fn<
    (itemId: string, all?: boolean, signal?: AbortSignal, manager?: string) => Promise<PersonalTodoHandoffOffers>
  >(),
  handoffToMain: vi.fn(),
  recordHandoff: vi.fn(),
  startConversation: vi.fn(),
  openNewAgent: vi.fn(),
  adoptConversation: vi.fn(),
  noteSent: vi.fn(),
  queueToSession: vi.fn(),
  refreshAssistant: vi.fn((..._args: unknown[]) => Promise.resolve()),
  lastMenuItems: [] as MenuItem[],
}));

vi.mock("./api", async (orig) => ({
  ...(await orig<typeof import("./api")>()),
  getPersonalTodoHandoffOffers: (id: string, all?: boolean, signal?: AbortSignal, manager?: string) =>
    mocks.getOffers(id, all, signal, manager),
  handoffPersonalTodoToMain: (...args: unknown[]) => mocks.handoffToMain(...args),
  recordPersonalTodoHandoff: (...args: unknown[]) => mocks.recordHandoff(...args),
}));

vi.mock("../../lib/assistant-start", () => ({
  startConversation: (...args: unknown[]) => mocks.startConversation(...args),
}));

vi.mock("../../lib/new-agent", async (orig) => ({
  ...(await orig<typeof import("../../lib/new-agent")>()),
  openNewAgent: (...args: unknown[]) => mocks.openNewAgent(...args),
}));

vi.mock("../../lib/outbox-ask", async (orig) => ({
  ...(await orig<typeof import("../../lib/outbox-ask")>()),
  adoptConversation: (...args: unknown[]) => mocks.adoptConversation(...args),
  noteSent: (...args: unknown[]) => mocks.noteSent(...args),
  queueToSession: (...args: unknown[]) => mocks.queueToSession(...args),
}));

vi.mock("../../lib/store", async (orig) => ({
  ...(await orig<typeof import("../../lib/store")>()),
  refreshAssistant: (...args: unknown[]) => mocks.refreshAssistant(...args),
}));

vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  Menu: ({ items }: { items: MenuItem[] }) => {
    mocks.lastMenuItems = items;
    return <div data-testid="mock-menu" />;
  },
}));

import { PersonalTodoHandOffBar } from "./PersonalTodoHandOff";
import {
  personalTodoHandOffs,
  queuePersonalTodoHandOff,
  resetPersonalTodoHandoffsForTests,
} from "./handoff";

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

function makeTodo(id: string, title = `Todo ${id}`): PersonalTodo {
  return {
    id,
    title,
    notes: "",
    created_at: "2026-12-01T08:00:00Z",
    updated_at: "2026-12-01T08:00:00Z",
  };
}

function makeOffers(tag: string, moreConversations = 1): PersonalTodoHandoffOffers {
  return {
    main: null,
    presets: [{ id: "handle", title: `Preset ${tag}`, ask: `Ask ${tag}` }],
    targets: [],
    more: 0,
    conversations: [
      {
        machine_id: machineID("m1"),
        session_id: sessionID(`conv-${tag}`),
        title: `Chat ${tag}`,
        active_at: "2026-12-10T10:00:00Z",
      },
    ],
    more_conversations: moreConversations,
  };
}

function targetText(): string {
  return host.querySelector('[data-testid="personal-todo-handoff-target"]')?.textContent ?? "";
}

function openMenu() {
  const btn = host.querySelector<HTMLButtonElement>('[data-testid="personal-todo-handoff-target"]')!;
  act(() => btn.click());
}

beforeEach(async () => {
  await initI18n("en", personalTodos.locales!);
  setToken("tok-a", "owner-a");
  resetPersonalTodoHandoffsForTests();
  personalTodoHandOffs.configure({ windowMs: 5000, sentMs: 5000 });
  mocks.getOffers.mockReset();
  mocks.handoffToMain.mockReset();
  mocks.recordHandoff.mockReset();
  mocks.startConversation.mockReset();
  mocks.openNewAgent.mockReset();
  mocks.adoptConversation.mockReset();
  mocks.noteSent.mockReset();
  mocks.queueToSession.mockReset();
  mocks.refreshAssistant.mockReset().mockResolvedValue(undefined);
  mocks.lastMenuItems = [];
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  resetPersonalTodoHandoffsForTests();
  setToken("");
  vi.restoreAllMocks();
});

describe("PersonalTodoHandOffBar and deliver() scope & credential-owner fencing", () => {
  it("synchronously resets target and offers across manager and credentialOwner switches without ABA resurrection", async () => {
    const offerDefs: Deferred<PersonalTodoHandoffOffers>[] = [];
    mocks.getOffers.mockImplementation(() => {
      const d = deferred<PersonalTodoHandoffOffers>();
      offerDefs.push(d);
      return d.promise;
    });

    const renderBar = async (item: PersonalTodo, manager: string) => {
      await act(async () => {
        root.render(
          <StrictMode>
            <PersonalTodoHandOffBar item={item} manager={manager} onItemUpdated={() => {}} />
          </StrictMode>,
        );
      });
      await flush();
    };

    const item1 = makeTodo("pt-1");
    await renderBar(item1, "m1");
    // Resolve m1 offers and pick m1's conversation target
    await act(async () => {
      for (const d of offerDefs) d.resolve(makeOffers("M1"));
    });
    await flush();
    openMenu();
    const m1Chat = mocks.lastMenuItems.find((m) => m.label === "Chat M1")!;
    expect(m1Chat).toBeDefined();
    act(() => m1Chat.onSelect());
    await flush();
    expect(targetText()).toContain("Chat M1");

    // Switch to m2: target must reset to Main immediately (even on first render / before m2 offers resolve)
    await renderBar(item1, "m2");
    expect(targetText()).not.toContain("Chat M1");

    // Switch back to m1 (ABA): must NOT resurrect Chat M1 or stale M1 presets before fresh m1 offers resolve
    await renderBar(item1, "m1");
    expect(targetText()).not.toContain("Chat M1");
    expect(host.textContent).not.toContain("Preset M1");

    // Now switch credentialOwner to owner-b while an owner-a offer fetch is still pending
    const staleOwnerADef = offerDefs[offerDefs.length - 1]!;
    await act(async () => {
      setToken("tok-b", "owner-b");
    });
    await flush();
    await act(async () => {
      staleOwnerADef.resolve(makeOffers("StaleOwnerA"));
    });
    await flush();
    expect(host.textContent).not.toContain("Preset StaleOwnerA");
  });

  it("ignores stale launchNewAgent onStarted and onItemUpdated callbacks after manager or owner switches", async () => {
    mocks.getOffers.mockResolvedValue(makeOffers("M1", 0));
    mocks.recordHandoff.mockResolvedValue({ item: makeTodo("pt-1", "Updated M1") });
    let capturedOnStarted: ((s: { machine_id: string; session_id: string; title: string; cwd: string }) => void) | null = null;
    mocks.openNewAgent.mockImplementation((opts: { onStarted: typeof capturedOnStarted }) => {
      capturedOnStarted = opts.onStarted;
    });
    const onItemUpdated = vi.fn();

    const renderBar = async (manager: string) => {
      await act(async () => {
        root.render(<PersonalTodoHandOffBar item={makeTodo("pt-1")} manager={manager} onItemUpdated={onItemUpdated} />);
      });
      await flush();
    };

    await renderBar("m1");
    openMenu();
    const newAgentRow = mocks.lastMenuItems.find((m) => m.key === "new-agent")!;
    act(() => newAgentRow.onSelect());
    expect(capturedOnStarted).not.toBeNull();

    // Switch to m2 before the New Agent sheet finishes starting
    await renderBar("m2");
    await act(async () => {
      capturedOnStarted!({
        machine_id: machineID("m1"),
        session_id: sessionID("agent-m1"),
        title: "Old M1 Agent",
        cwd: "/repo",
      });
    });
    await flush();

    // Manager m2 must NOT adopt m1's agent target or receive m1's onItemUpdated
    expect(targetText()).not.toContain("Old M1 Agent");
    expect(onItemUpdated).not.toHaveBeenCalled();
  });

  it("aborts and drops stale loadMoreConversations responses and onSelect callbacks across manager switches", async () => {
    const moreDefs: Array<{ signal?: AbortSignal; def: Deferred<PersonalTodoHandoffOffers> }> = [];
    mocks.getOffers.mockImplementation((_id, all, signal, mgr) => {
      if (all) {
        const def = deferred<PersonalTodoHandoffOffers>();
        moreDefs.push({ signal, def });
        return def.promise;
      }
      return Promise.resolve(makeOffers(mgr === "m2" ? "M2" : "M1", 2));
    });

    const renderBar = async (manager: string) => {
      await act(async () => {
        root.render(<PersonalTodoHandOffBar item={makeTodo("pt-1")} manager={manager} onItemUpdated={() => {}} />);
      });
      await flush();
    };

    await renderBar("m1");
    openMenu();
    const moreItem = mocks.lastMenuItems.find((m) => m.key === "more-conversations")!;
    const loader = moreItem.children as () => Promise<MenuItem[]>;
    const pendingRowsPromise = loader();
    expect(moreDefs).toHaveLength(1);

    // Capture an m1 row before switching, AND switch to m2 while loadMoreConversations is in flight
    const m1ChatRow = mocks.lastMenuItems.find((m) => m.label === "Chat M1")!;
    await renderBar("m2");

    // In-flight loadMoreConversations signal must be aborted and return no stale m1 rows
    expect(moreDefs[0]!.signal?.aborted).toBe(true);
    moreDefs[0]!.def.resolve({
      main: null,
      presets: [],
      targets: [],
      more: 0,
      conversations: [
        {
          machine_id: machineID("m1"),
          session_id: sessionID("conv-extra-m1"),
          title: "Extra M1 Chat",
          active_at: "2026-12-10T10:00:00Z",
        },
      ],
      more_conversations: 0,
    });
    const rows = await pendingRowsPromise;
    expect(rows).toEqual([]);

    // Invoking a captured stale m1 onSelect callback after switching to m2 must be ignored
    act(() => m1ChatRow.onSelect());
    await flush();
    expect(targetText()).not.toContain("Chat M1");
  });

  it("fences deliver() post-await store mutations when credentialOwner changes in flight", async () => {
    // 1) main hand-off
    const mainDef = deferred<{ session: { machine_id: ReturnType<typeof machineID>; session_id: ReturnType<typeof sessionID> }; reused: boolean; item: PersonalTodo }>();
    mocks.handoffToMain.mockReturnValueOnce(mainDef.promise);
    const onUpdatedMain = vi.fn();

    queuePersonalTodoHandOff(
      { item: makeTodo("pt-main"), manager: "m1", onItemUpdated: onUpdatedMain },
      { kind: "main" },
      { text: "Handle main" },
      true,
    );
    setToken("tok-b", "owner-b");
    mainDef.resolve({
      session: { machine_id: machineID("m1"), session_id: sessionID("s-main") },
      reused: false,
      item: makeTodo("pt-main", "Updated"),
    });
    await flush();
    expect(mocks.adoptConversation).not.toHaveBeenCalled();
    expect(mocks.noteSent).not.toHaveBeenCalled();
    expect(mocks.refreshAssistant).not.toHaveBeenCalled();
    expect(onUpdatedMain).not.toHaveBeenCalled();

    // 2) new conversation hand-off
    setToken("tok-a", "owner-a");
    const newDef = deferred<{ session: { machine_id: ReturnType<typeof machineID>; session_id: ReturnType<typeof sessionID>; title: string; cwd: string; status: string } }>();
    mocks.startConversation.mockReturnValueOnce(newDef.promise);
    const onUpdatedNew = vi.fn();

    queuePersonalTodoHandOff(
      { item: makeTodo("pt-new"), manager: "m1", onItemUpdated: onUpdatedNew },
      { kind: "new" },
      { text: "Start new" },
      true,
    );
    setToken("tok-b", "owner-b");
    newDef.resolve({
      session: { machine_id: machineID("m1"), session_id: sessionID("s-new"), title: "New", cwd: "", status: "idle" },
    });
    await flush();
    expect(mocks.adoptConversation).not.toHaveBeenCalled();
    expect(mocks.noteSent).not.toHaveBeenCalled();
    expect(mocks.recordHandoff).not.toHaveBeenCalled();
    expect(mocks.refreshAssistant).not.toHaveBeenCalled();
    expect(onUpdatedNew).not.toHaveBeenCalled();
  });

  it("maintains target, offers, and agent-callback scope isolation across bounded seeded interleavings", async () => {
    type Scope = { owner: "owner-a" | "owner-b"; manager: "m1" | "m2"; itemId: "pt-1" | "pt-2" };
    const SCOPES: readonly Scope[] = [
      { owner: "owner-a", manager: "m1", itemId: "pt-1" },
      { owner: "owner-a", manager: "m2", itemId: "pt-1" },
      { owner: "owner-a", manager: "m1", itemId: "pt-2" },
      { owner: "owner-b", manager: "m1", itemId: "pt-1" },
    ];
    const mgrScopeOf = (sc: Scope) => `${sc.owner}\0${sc.manager}`;
    const offerScopeOf = (sc: Scope) => `${sc.owner}\0${sc.manager}\0${sc.itemId}`;
    const tagOf = (sc: Scope) => `${sc.owner}-${sc.manager}-${sc.itemId}`;

    interface PendingOffer {
      id: number;
      offerScope: string;
      credOwner: string;
      tag: string;
      signal?: AbortSignal;
      def: Deferred<PersonalTodoHandoffOffers>;
    }

    interface PendingAgent {
      id: number;
      mgrScope: string;
      mgrVisit: number;
      credOwner: string;
      offerScope: string;
      title: string;
      fire: () => void;
    }

    type Action =
      | { kind: "switch_scope"; scope: Scope }
      | { kind: "resolve_offer"; offerId: number }
      | { kind: "select_conv" }
      | { kind: "start_new_agent" }
      | { kind: "fire_agent_started"; agentId: number };

    interface ModelState {
      scope: Scope;
      mgrVisit: number;
      credOwner: string;
      activeTargetLabel: string; // "Main chat" | "Chat <tag>" | "Agent <id>"
      loadedOfferTag: string | null;
      pendingOffers: PendingOffer[];
      pendingAgents: PendingAgent[];
    }

    const cov = {
      staleOfferDropped: 0,
      freshOfferLoaded: 0,
      convSelected: 0,
      staleAgentCallbackDropped: 0,
      freshAgentCallbackApplied: 0,
      managerSwitchResetTarget: 0,
      ownerSwitchResetTarget: 0,
    };

    for (let seed = 1; seed <= 25; seed++) {
      let nextOfferId = 1;
      let nextAgentId = 1;
      let currentScope = SCOPES[0]!;
      let currentMgrVisit = 0;
      let offerQueue: PendingOffer[] = [];
      let agentQueue: PendingAgent[] = [];

      mocks.getOffers.mockImplementation((_itemId, _all, signal) => {
        const def = deferred<PersonalTodoHandoffOffers>();
        const rec: PendingOffer = {
          id: nextOfferId++,
          offerScope: offerScopeOf(currentScope),
          credOwner: credentialOwner(),
          tag: tagOf(currentScope),
          signal,
          def,
        };
        offerQueue.push(rec);
        return def.promise;
      });
      mocks.recordHandoff.mockResolvedValue({ item: undefined });
      mocks.openNewAgent.mockImplementation((opts: { onStarted: (s: { machine_id: string; session_id: string; title: string; cwd: string }) => void }) => {
        const id = nextAgentId++;
        const title = `Agent-${id}`;
        const rec: PendingAgent = {
          id,
          mgrScope: mgrScopeOf(currentScope),
          mgrVisit: currentMgrVisit,
          credOwner: credentialOwner(),
          offerScope: offerScopeOf(currentScope),
          title,
          fire: () => opts.onStarted({ machine_id: machineID("m1"), session_id: sessionID(`ag-${id}`), title, cwd: "/w" }),
        };
        agentQueue.push(rec);
      });

      const renderScope = async (sc: Scope) => {
        await act(async () => {
          root.render(
            <PersonalTodoHandOffBar item={makeTodo(sc.itemId)} manager={sc.manager} onItemUpdated={() => {}} />,
          );
        });
        await flush();
      };

      const model: AsyncMbtModel<ModelState, Action, { targetLabel: string; hasExpectedPreset: boolean; stalePresetFound: boolean }> = {
        name: "personal-todo-handoff-scope-fencing",
        async initial() {
          nextOfferId = 1;
          nextAgentId = 1;
          currentScope = SCOPES[0]!;
          currentMgrVisit = 0;
          offerQueue = [];
          agentQueue = [];
          await act(async () => root.unmount());
          root = createRoot(host);
          setToken("tok-a", "owner-a");
          await renderScope(SCOPES[0]!);
          const first = offerQueue.shift()!;
          return {
            scope: SCOPES[0]!,
            mgrVisit: 0,
            credOwner: credentialOwner(),
            activeTargetLabel: "Main chat",
            loadedOfferTag: null,
            pendingOffers: [first],
            pendingAgents: [],
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          const others = SCOPES.filter((sc) => offerScopeOf(sc) !== offerScopeOf(s.scope));
          list.push({ kind: "switch_scope", scope: rng.pick(others) });
          if (s.pendingOffers.length > 0) {
            const p = rng.pick(s.pendingOffers);
            list.push({ kind: "resolve_offer", offerId: p.id });
            const curr = s.pendingOffers.find((o) => o.offerScope === offerScopeOf(s.scope));
            if (curr) list.push({ kind: "resolve_offer", offerId: curr.id });
          }
          if (s.loadedOfferTag !== null) {
            list.push({ kind: "select_conv" });
            list.push({ kind: "select_conv" });
          }
          if (s.pendingAgents.length < 3) {
            list.push({ kind: "start_new_agent" });
          }
          if (s.pendingAgents.length > 0) {
            const a = rng.pick(s.pendingAgents);
            list.push({ kind: "fire_agent_started", agentId: a.id });
          }
          return list;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = {
            ...s,
            pendingOffers: [...s.pendingOffers],
            pendingAgents: [...s.pendingAgents],
          };

          switch (action.kind) {
            case "switch_scope": {
              const mgrChanged = mgrScopeOf(action.scope) !== mgrScopeOf(s.scope);
              const ownerChanged = action.scope.owner !== s.scope.owner;
              if (mgrChanged && s.activeTargetLabel !== "Main chat") {
                if (ownerChanged) cov.ownerSwitchResetTarget += 1;
                else cov.managerSwitchResetTarget += 1;
              }
              if (mgrChanged) currentMgrVisit += 1;
              currentScope = action.scope;
              await act(async () => {
                setToken(action.scope.owner === "owner-a" ? "tok-a" : "tok-b", action.scope.owner);
              });
              await renderScope(action.scope);
              while (offerQueue.length > 0) next.pendingOffers.push(offerQueue.shift()!);
              next.scope = action.scope;
              next.mgrVisit = currentMgrVisit;
              next.credOwner = credentialOwner();
              next.loadedOfferTag = null;
              if (mgrChanged) next.activeTargetLabel = "Main chat";
              break;
            }
            case "resolve_offer": {
              const req = next.pendingOffers.find((o) => o.id === action.offerId)!;
              next.pendingOffers = next.pendingOffers.filter((o) => o.id !== action.offerId);
              const isFresh = req.offerScope === offerScopeOf(s.scope) && req.credOwner === s.credOwner && !req.signal?.aborted;
              await act(async () => {
                req.def.resolve(makeOffers(req.tag, 0));
              });
              await flush();
              if (isFresh) {
                cov.freshOfferLoaded += 1;
                next.loadedOfferTag = req.tag;
              } else {
                cov.staleOfferDropped += 1;
              }
              break;
            }
            case "select_conv": {
              openMenu();
              const label = `Chat ${s.loadedOfferTag!}`;
              const row = mocks.lastMenuItems.find((m) => m.label === label)!;
              act(() => row.onSelect());
              await flush();
              cov.convSelected += 1;
              next.activeTargetLabel = label;
              break;
            }
            case "start_new_agent": {
              openMenu();
              const row = mocks.lastMenuItems.find((m) => m.key === "new-agent")!;
              act(() => row.onSelect());
              await flush();
              const started = agentQueue.shift()!;
              next.pendingAgents.push(started);
              break;
            }
            case "fire_agent_started": {
              const ag = next.pendingAgents.find((a) => a.id === action.agentId)!;
              next.pendingAgents = next.pendingAgents.filter((a) => a.id !== action.agentId);
              await act(async () => {
                ag.fire();
              });
              await flush();
              if (ag.mgrScope === mgrScopeOf(s.scope) && ag.mgrVisit === s.mgrVisit && ag.credOwner === s.credOwner) {
                cov.freshAgentCallbackApplied += 1;
                next.activeTargetLabel = ag.title;
              } else {
                cov.staleAgentCallbackDropped += 1;
              }
              break;
            }
          }

          const currentTag = tagOf(next.scope);
          const chipTitles = [...host.querySelectorAll('[data-testid^="personal-todo-handoff-chip-"]')].map(
            (el) => el.textContent?.trim() ?? "",
          );
          const expectedChip = next.loadedOfferTag
            ? chipTitles.includes(`Preset ${next.loadedOfferTag}`)
            : true;
          const stalePresetFound = chipTitles.some(
            (title) => title.startsWith("Preset ") && title !== `Preset ${currentTag}`,
          );
          return {
            state: next,
            observed: {
              targetLabel: targetText(),
              hasExpectedPreset: expectedChip,
              stalePresetFound,
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          if (!observed.targetLabel.includes(stateAfter.activeTargetLabel)) {
            errs.push(`targetLabel="${observed.targetLabel}" missing "${stateAfter.activeTargetLabel}"`);
          }
          if (!observed.hasExpectedPreset) {
            errs.push(`missing expected preset for ${String(stateAfter.loadedOfferTag)}`);
          }
          if (observed.stalePresetFound) {
            errs.push(`stale preset rendered for ${tagOf(stateAfter.scope)}`);
          }
          return errs;
        },
      };

      const res = await runMbtAsync(model, seed, { steps: 30 });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
    }

    expect(cov.staleOfferDropped).toBeGreaterThan(0);
    expect(cov.freshOfferLoaded).toBeGreaterThan(0);
    expect(cov.convSelected).toBeGreaterThan(0);
    expect(cov.staleAgentCallbackDropped).toBeGreaterThan(0);
    expect(cov.freshAgentCallbackApplied).toBeGreaterThan(0);
    expect(cov.managerSwitchResetTarget).toBeGreaterThan(0);
    expect(cov.ownerSwitchResetTarget).toBeGreaterThan(0);
  });
});
