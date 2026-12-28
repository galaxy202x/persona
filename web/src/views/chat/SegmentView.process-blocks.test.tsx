// @vitest-environment jsdom
import { act, useSyncExternalStore } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementEntry,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";

const processPlacementsState = vi.hoisted(() => {
  const listeners = new Set<() => void>();
  return {
    value: undefined as PublicPlacements | undefined,
    narrow: false,
    set(next: PublicPlacements | undefined) {
      this.value = next;
      for (const fn of listeners) fn();
    },
    subscribe(fn: () => void) {
      listeners.add(fn);
      return () => { listeners.delete(fn); };
    },
  };
});

vi.mock("../../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../../lib/ui-placements-client")>()),
  usePublicUIPlacements: () =>
    useSyncExternalStore(processPlacementsState.subscribe, () => processPlacementsState.value, () => processPlacementsState.value),
  publicPlacementsSnapshot: () => processPlacementsState.value,
}));

vi.mock("../../lib/viewport", async (original) => ({
  ...(await original<typeof import("../../lib/viewport")>()),
  useMedia: () => processPlacementsState.narrow,
}));

import { getState, patchAssistant, reset as resetStore } from "../../lib/store";
import { resetTurnChangesSettingForTest, setTurnChangesSettingForTest } from "../../lib/turn-changes-shown";
import { segments } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { ChatContext, type ChatContextValue } from "./chat-context";
import {
  DEFAULT_MESSAGE_PROCESS_BLOCKS,
  DEFAULT_PROCESS_BLOCK_ORDER,
  MESSAGE_ANSWER_BODY,
  MESSAGE_BACKGROUND_ACTIVITY,
  MESSAGE_PROCESS_BLOCKS_REGION,
  MESSAGE_THINKING_BLOCK,
  MESSAGE_TURN_CHANGES,
  MESSAGE_TURN_MEMORY,
  MESSAGE_TURN_SOURCES,
  MESSAGE_WORK_STEPS,
  projectBackgroundActivityFolded,
  projectMessageProcessBlocks,
} from "./message-process-blocks-placements";
import { projectMessageDisplayMode } from "../shell/chat/message-display-mode";
import { messageStream } from "../shell/chat/MessageStream";
import { SegmentView } from "./SegmentView";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const owner = { kind: "hub_public" as const, hub_scope: "test-hub", manager_id: uIPlacementManagerID("assistant") };

function webEntry(id: string, visibility: UIPlacementVisibility): UIPlacementEntry {
  return { id: uIPlacementID(id), visibility, binding: { hosts: ["web"] } };
}

function makeProcessBlocksSnapshot(opts: {
  entries?: UIPlacementEntry[];
  order?: string[];
} = {}): PublicPlacements {
  const region_id = uIPlacementRegionID(MESSAGE_PROCESS_BLOCKS_REGION);
  const baselineEntries = DEFAULT_PROCESS_BLOCK_ORDER.map((id) => webEntry(id, "pinned"));
  return {
    layout: {
      owner,
      revision: uIPlacementRevision("rev-proc-1"),
      baseline: [{ scope: uIPlacementScope("global"), region_id, entries: baselineEntries }],
      overrides:
        opts.entries?.length || opts.order?.length
          ? [
              {
                scope: uIPlacementScope("web:regular"),
                region_id,
                entries: opts.entries,
                order: opts.order?.map(uIPlacementID),
              },
            ]
          : [],
    },
    recommendation: {
      digest: "digest-proc",
      baseline: [{ scope: uIPlacementScope("global"), region_id, entries: baselineEntries }],
    },
  };
}

const fullTurnItems: Item[] = [
  { id: "1#0", seq: 1, role: "user", kind: "text", text: "Check the docs and update config.ts", ts: "2026-12-12T00:00:00Z" },
  { id: "2#0", seq: 2, role: "assistant", kind: "thinking", text: "Checking how config.ts is structured.", ts: "2026-12-12T00:00:01Z" },
  {
    id: "3#0",
    seq: 3,
    role: "assistant",
    kind: "tool_use",
    tool_use_id: "call_web",
    tool_name: "WebSearch",
    tool_input: { query: "persona docs" },
    ts: "2026-12-12T00:00:02Z",
  },
  {
    id: "4#0",
    seq: 4,
    role: "user",
    kind: "tool_result",
    tool_use_id: "call_web",
    text: "https://example.com/docs",
    ts: "2026-12-12T00:00:03Z",
  },
  {
    id: "5#0",
    seq: 5,
    role: "assistant",
    kind: "tool_use",
    tool_use_id: "call_edit",
    tool_name: "Edit",
    tool_input: { file_path: "/repo/config.ts", old_string: "a", new_string: "b" },
    ts: "2026-12-12T00:00:04Z",
  },
  {
    id: "6#0",
    seq: 6,
    role: "user",
    kind: "tool_result",
    tool_use_id: "call_edit",
    text: "ok",
    ts: "2026-12-12T00:00:05Z",
  },
  { id: "7#0", seq: 7, role: "assistant", kind: "text", text: "Updated config.ts successfully.", ts: "2026-12-12T00:00:06Z" },
];

describe("core/message.process-blocks placements (#28869 Phase 8-2)", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    processPlacementsState.value = undefined;
    processPlacementsState.narrow = false;
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    setTurnChangesSettingForTest(true);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    resetTurnChangesSettingForTest();
    vi.restoreAllMocks();
  });

  it("keeps tool media with work or before the protected reply when work is hidden", () => {
    const stream = (snapshot: PublicPlacements) => {
      const projection = projectMessageProcessBlocks(snapshot, "regular");
      act(() => root.render(messageStream[MESSAGE_PROCESS_BLOCKS_REGION](projection, <span>media</span>, (id) => (
        id === MESSAGE_TURN_MEMORY ? null : <span>{id}</span>
      ))));
      return Array.from(host.children, (el) => el.textContent);
    };
    const hidden = (id: string) => webEntry(id, "hidden");
    const snapshot = makeProcessBlocksSnapshot({
      entries: [hidden(MESSAGE_TURN_CHANGES), hidden(MESSAGE_TURN_SOURCES)],
      order: [MESSAGE_ANSWER_BODY, MESSAGE_THINKING_BLOCK, MESSAGE_WORK_STEPS],
    });
    expect(stream(snapshot)).toEqual([MESSAGE_ANSWER_BODY, MESSAGE_WORK_STEPS, "media"]);
    const withoutWork = makeProcessBlocksSnapshot({ entries: DEFAULT_PROCESS_BLOCK_ORDER.map(hidden) });
    expect(stream(withoutWork)).toEqual(["media", MESSAGE_ANSWER_BODY]);
  });

  it("reorders only adopted Web slots and combines work only when thinking directly precedes it", () => {
    const snapshot = makeProcessBlocksSnapshot();
    snapshot.layout.baseline[0]!.entries = [
      webEntry(MESSAGE_WORK_STEPS, "pinned"),
      webEntry("core/message.future-block", "pinned"),
      { ...webEntry(MESSAGE_TURN_SOURCES, "hidden"), binding: { hosts: ["ios"] } },
      webEntry(MESSAGE_THINKING_BLOCK, "pinned"),
    ];
    snapshot.recommendation.baseline = snapshot.layout.baseline;
    const blocks = projectMessageProcessBlocks(snapshot, "regular");
    expect(blocks.order).toEqual([
      MESSAGE_WORK_STEPS, MESSAGE_THINKING_BLOCK, MESSAGE_ANSWER_BODY, MESSAGE_TURN_SOURCES, MESSAGE_TURN_CHANGES,
    ]);
    expect(blocks.combineThinkingAndWork).toBe(false);
    expect(blocks.showTurnSources).toBe(true);
  });

  it("enforces host-protected answer-body even when a crafted placement marks it hidden", () => {
    expect(projectMessageProcessBlocks(undefined, "regular")).toEqual(DEFAULT_MESSAGE_PROCESS_BLOCKS);

    const crafted = makeProcessBlocksSnapshot({
      entries: [
        { id: uIPlacementID(MESSAGE_ANSWER_BODY), visibility: "hidden" },
        { id: uIPlacementID(MESSAGE_TURN_SOURCES), visibility: "hidden" },
      ],
      order: [
        MESSAGE_ANSWER_BODY,
        MESSAGE_THINKING_BLOCK,
        MESSAGE_WORK_STEPS,
        MESSAGE_TURN_CHANGES,
        MESSAGE_TURN_SOURCES,
      ],
    });
    const projected = projectMessageProcessBlocks(crafted, "regular");
    expect(projected.showAnswerBody).toBe(true);
    expect(projected.showTurnSources).toBe(false);
    expect(projected.order).toEqual([
      MESSAGE_ANSWER_BODY,
      MESSAGE_THINKING_BLOCK,
      MESSAGE_WORK_STEPS,
      MESSAGE_TURN_CHANGES,
    ]);
  });

  it("renders answer-body even when marked hidden and projects custom vertical block order in SegmentView", async () => {
    const seg = segments(fullTurnItems)[0]!;
    const agentCtx: ChatContextValue = {
      subagents: [],
      tasks: { byId: new Map(), notes: new Map() } as never,
      scope: "demo/chat:",
      lineStyle: "agents",
    };

    processPlacementsState.set(
      makeProcessBlocksSnapshot({
        entries: [
          { id: uIPlacementID(MESSAGE_ANSWER_BODY), visibility: "hidden" },
          { id: uIPlacementID(MESSAGE_TURN_SOURCES), visibility: "hidden" },
        ],
        order: [
          MESSAGE_ANSWER_BODY,
          MESSAGE_WORK_STEPS,
          MESSAGE_THINKING_BLOCK,
          MESSAGE_TURN_CHANGES,
          MESSAGE_TURN_SOURCES,
        ],
      }),
    );

    await act(async () => {
      root.render(
        <ChatContext.Provider value={agentCtx}>
          <SegmentView
            seg={seg}
            live={false}
            mid="demo"
            sid="chat"
            expandFold={async () => {}}
          />
        </ChatContext.Provider>,
      );
    });
    await vi.waitFor(() => {
      expect(host.querySelector("[data-turn-changes]")).not.toBeNull();
    });

    const section = host.querySelector<HTMLElement>("[data-segment]")!;
    const answerEl = section.querySelector<HTMLElement>(`[data-ui-placement="${MESSAGE_ANSWER_BODY}"]`)!;
    const workEl = section.querySelector<HTMLElement>(`[data-ui-placement="${MESSAGE_WORK_STEPS}"]`)!;
    const thinkingEl = section.querySelector<HTMLElement>(`[data-ui-placement="${MESSAGE_THINKING_BLOCK}"]`)!;
    const changesEl = section.querySelector<HTMLElement>("[data-turn-changes]")!;
    expect(answerEl).not.toBeNull();
    expect(workEl).not.toBeNull();
    expect(thinkingEl).not.toBeNull();
    expect(changesEl).not.toBeNull();
    expect(answerEl.dataset.uiProtected).toBe("true");
    expect(answerEl.textContent).toContain("Updated config.ts successfully.");
    // Verify exact vertical top-to-bottom DOM order: answer-body -> work-steps -> thinking-block -> turn-changes!
    expect(answerEl.compareDocumentPosition(workEl) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(workEl.compareDocumentPosition(thinkingEl) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(thinkingEl.compareDocumentPosition(changesEl) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    // Turn sources is hidden.
    expect(section.querySelector("[data-turn-sources]")).toBeNull();
  });

  it("renders all five blocks in default vertical order when unadopted", async () => {
    const seg = segments(fullTurnItems)[0]!;
    const agentCtx: ChatContextValue = {
      subagents: [],
      tasks: { byId: new Map(), notes: new Map() } as never,
      scope: "demo/chat-default:",
      lineStyle: "agents",
    };

    await act(async () => {
      root.render(
        <ChatContext.Provider value={agentCtx}>
          <SegmentView
            seg={seg}
            live={false}
            mid="demo"
            sid="chat-default"
            expandFold={async () => {}}
          />
        </ChatContext.Provider>,
      );
    });
    await vi.waitFor(() => {
      expect(host.querySelector("[data-turn-changes]")).not.toBeNull();
      expect(host.querySelector("[data-turn-sources]")).not.toBeNull();
    });

    const section = host.querySelector<HTMLElement>("[data-segment]")!;
    const workEl = section.querySelector<HTMLElement>(`[data-ui-placement="${MESSAGE_WORK_STEPS}"]`)!;
    const answerEl = section.querySelector<HTMLElement>(`[data-ui-placement="${MESSAGE_ANSWER_BODY}"]`)!;
    const sourcesEl = section.querySelector<HTMLElement>("[data-turn-sources]")!;
    const changesEl = section.querySelector<HTMLElement>("[data-turn-changes]")!;
    expect(workEl.compareDocumentPosition(answerEl) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(answerEl.compareDocumentPosition(sourcesEl) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(sourcesEl.compareDocumentPosition(changesEl) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("hides thinking-block and work-steps independently while keeping live streaming answer-body clean", async () => {
    const seg = segments(fullTurnItems.slice(0, 6))[0]!;

    processPlacementsState.set(
      makeProcessBlocksSnapshot({
        entries: [{ id: uIPlacementID(MESSAGE_WORK_STEPS), visibility: "hidden" }],
        order: [
          MESSAGE_ANSWER_BODY,
          MESSAGE_THINKING_BLOCK,
          MESSAGE_WORK_STEPS,
          MESSAGE_TURN_SOURCES,
          MESSAGE_TURN_CHANGES,
        ],
      }),
    );

    await act(async () => {
      root.render(
        <SegmentView
          seg={seg}
          live
          streaming="Streaming reply above thinking…"
          mid="demo"
          sid="chat"
          expandFold={async () => {}}
        />,
      );
    });

    const answerEl = host.querySelector<HTMLElement>(`[data-ui-placement="${MESSAGE_ANSWER_BODY}"]`)!;
    const thinkingEl = host.querySelector<HTMLElement>(`[data-ui-placement="${MESSAGE_THINKING_BLOCK}"]`)!;
    expect(answerEl).not.toBeNull();
    expect(thinkingEl).not.toBeNull();
    expect(answerEl.compareDocumentPosition(thinkingEl) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(host.querySelector(`[data-ui-placement="${MESSAGE_WORK_STEPS}"]`)).toBeNull();
    expect(host.textContent).toContain("Streaming reply above thinking…");
  });

  it("projects core/message.background-activity hidden/pinned visibility and falls back cleanly on older hubs (#36137)", () => {
    expect(projectBackgroundActivityFolded(undefined, "regular")).toBeUndefined();
    // Legacy hub snapshot lacking core/message.background-activity returns undefined so assistant.main_background_folded is used.
    const legacy = makeProcessBlocksSnapshot();
    expect(projectBackgroundActivityFolded(legacy, "regular")).toBeUndefined();

    const makeWithBg = (visibility: "hidden" | "pinned", hosts = ["web"]): PublicPlacements => {
      const bucket = {
        region_id: uIPlacementRegionID(MESSAGE_PROCESS_BLOCKS_REGION),
        scope: uIPlacementScope("web:regular"),
        entries: [{ id: uIPlacementID(MESSAGE_BACKGROUND_ACTIVITY), visibility, binding: { hosts } }],
      };
      return {
        layout: {
          owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("assistant") },
          revision: uIPlacementRevision("rev-bg"),
          baseline: [bucket],
          overrides: [],
        },
        recommendation: { digest: "digest-bg", baseline: [bucket] },
        effective: [bucket],
      };
    };

    expect(projectBackgroundActivityFolded(makeWithBg("hidden"), "regular")).toBe(true);
    expect(projectBackgroundActivityFolded(makeWithBg("pinned"), "regular")).toBe(false);
    expect(projectBackgroundActivityFolded(makeWithBg("pinned", ["ios"]), "regular")).toBeUndefined();

    const info = { machine_id: "m1", main: "main", leaders: ["lead-1"], main_background_folded: true, conversations: [] };
    expect(projectMessageDisplayMode({ assistantInfo: info as never, sid: "main", isMain: true }, false, false)).toEqual({ foldBackground: false });
    expect(projectMessageDisplayMode({ assistantInfo: { ...info, main_background_folded: false } as never, sid: "main", isMain: true }, false, true)).toEqual({ foldBackground: true });
    expect(projectMessageDisplayMode({ assistantInfo: { ...info, main_background_folded: false } as never, sid: "main", isMain: true }, false, undefined)).toEqual({ foldBackground: false });
    expect(projectMessageDisplayMode({ assistantInfo: null, sid: "main", isMain: true }, false, false)).toEqual({ foldBackground: false });
    expect(projectMessageDisplayMode({ assistantInfo: info as never, sid: "main", isMain: true }, true, true)).toEqual({ foldBackground: false });
  });

  it("coordinates assistant.memory_turn_display with core/message.turn-memory placement without bypassing explicit layout hide or duplicating the capsule", async () => {
    const itemsWithMemories: Item[] = [
      {
        id: "m1#0",
        seq: 1,
        role: "user",
        kind: "text",
        text: "Check the release window",
        memory_injections: [
          { summary: "Release window is Tuesday 10:00", source: "project_shared" },
          { summary: "Enkeep note stays neutral", source: "extension" },
        ],
      },
      {
        id: "m2#0",
        seq: 2,
        role: "assistant",
        kind: "text",
        text: "Tuesday 10:00 is the scheduled release window.",
      },
    ];
    const seg = segments(itemsWithMemories)[0]!;
    await import("./TurnSources");

    const renderSeg = async () => {
      await act(async () => {
        root.render(<SegmentView seg={seg} live={false} mid="demo" sid="chat" expandFold={async () => {}} />);
      });
      for (let i = 0; i < 4; i++) {
        await act(async () => {
          await new Promise((r) => setTimeout(r, 0));
        });
      }
    };

    try {
      // 1. Adopted baseline carries default-hidden turn-memory (no user override):
      //    unset/false memory_turn_display hides it; explicit true shows it ONCE.
      const region_id = uIPlacementRegionID(MESSAGE_PROCESS_BLOCKS_REGION);
      const adoptedDefaultHidden: PublicPlacements = {
        layout: {
          owner,
          revision: uIPlacementRevision("rev-mem-1"),
          baseline: [{
            scope: uIPlacementScope("global"),
            region_id,
            entries: [
              webEntry(MESSAGE_TURN_MEMORY, "hidden"),
              ...DEFAULT_PROCESS_BLOCK_ORDER.map((id) => webEntry(id, "pinned")),
            ],
          }],
          overrides: [],
        },
        recommendation: {
          digest: "digest-mem",
          baseline: [{
            scope: uIPlacementScope("global"),
            region_id,
            entries: [
              webEntry(MESSAGE_TURN_MEMORY, "hidden"),
              ...DEFAULT_PROCESS_BLOCK_ORDER.map((id) => webEntry(id, "pinned")),
            ],
          }],
        },
      };
      expect(projectMessageProcessBlocks(adoptedDefaultHidden, "regular").turnMemoryPlacement).toBe("unset");

      processPlacementsState.set(adoptedDefaultHidden);
      Object.assign(getState(), { assistant: { machine_id: "demo", conversations: [] } });
      await renderSeg();
      expect(host.querySelectorAll('[data-testid="turn-memory-capsule"]')).toHaveLength(0);

      await act(async () => { patchAssistant({ memory_turn_display: true }); });
      await renderSeg();
      expect(host.querySelectorAll('[data-testid="turn-memory-capsule"]')).toHaveLength(1);

      // 2. Explicit layout override to hidden (both adopted-then-overridden and unadopted override)
      //    suppresses the capsule even when memory_turn_display is true.
      const explicitHiddenAdopted: PublicPlacements = {
        ...adoptedDefaultHidden,
        layout: {
          ...adoptedDefaultHidden.layout,
          overrides: [{
            scope: uIPlacementScope("web:regular"),
            region_id,
            entries: [{ id: uIPlacementID(MESSAGE_TURN_MEMORY), visibility: "hidden" }],
          }],
        },
      };
      expect(projectMessageProcessBlocks(explicitHiddenAdopted, "regular").turnMemoryPlacement).toBe("hidden");
      await act(async () => { processPlacementsState.set(explicitHiddenAdopted); });
      await renderSeg();
      expect(host.querySelectorAll('[data-testid="turn-memory-capsule"]')).toHaveLength(0);

      // 3. Explicit layout pinned (adopted + pinned override) renders ONCE inside process blocks
      //    and obeys reordered slot (after answer-body).
      const explicitPinnedAfterAnswer: PublicPlacements = {
        ...adoptedDefaultHidden,
        layout: {
          ...adoptedDefaultHidden.layout,
          overrides: [{
            scope: uIPlacementScope("web:regular"),
            region_id,
            entries: [{ id: uIPlacementID(MESSAGE_TURN_MEMORY), visibility: "pinned" }],
            order: [
              MESSAGE_ANSWER_BODY,
              MESSAGE_TURN_MEMORY,
              MESSAGE_THINKING_BLOCK,
              MESSAGE_WORK_STEPS,
              MESSAGE_TURN_SOURCES,
              MESSAGE_TURN_CHANGES,
            ].map(uIPlacementID),
          }],
        },
      };
      const pinnedProj = projectMessageProcessBlocks(explicitPinnedAfterAnswer, "regular");
      expect(pinnedProj.turnMemoryPlacement).toBe("pinned");
      expect(pinnedProj.showTurnMemory).toBe(true);
      await act(async () => { processPlacementsState.set(explicitPinnedAfterAnswer); });
      await renderSeg();
      const capsules = host.querySelectorAll<HTMLElement>('[data-testid="turn-memory-capsule"]');
      expect(capsules).toHaveLength(1);
      const answerEl = host.querySelector<HTMLElement>(`[data-ui-placement="${MESSAGE_ANSWER_BODY}"]`)!;
      expect(Boolean(answerEl.compareDocumentPosition(capsules[0]!) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);

      // 4. Reload (unmount + remount) preserves the single reordered capsule when setting is on.
      await act(async () => root.unmount());
      root = createRoot(host);
      await renderSeg();
      expect(host.querySelectorAll('[data-testid="turn-memory-capsule"]')).toHaveLength(1);

      // 5. Turning memory_turn_display off hides the capsule even when layout pinned it.
      await act(async () => { patchAssistant({ memory_turn_display: false }); });
      await renderSeg();
      expect(host.querySelectorAll('[data-testid="turn-memory-capsule"]')).toHaveLength(0);

      // 6. Server-resolved snapshot: source="released" hidden lets explicit memory_turn_display=true show once,
      //    while source="override" hidden (even with empty layout.overrides) strictly hides it.
      await act(async () => { patchAssistant({ memory_turn_display: true }); });
      const makeServerResolved = (source: "released" | "override" | "adopted", visibility: "hidden" | "pinned"): PublicPlacements => ({
        layout: { owner, revision: uIPlacementRevision(`rev-srv-${source}-${visibility}`), baseline: [], overrides: [] },
        recommendation: { digest: "digest-srv", baseline: [] },
        resolved: [{
          scope: uIPlacementScope("web:regular"),
          region_id,
          count_rule: "none",
          entries: [
            { id: uIPlacementID(MESSAGE_TURN_MEMORY), visibility, source },
            ...DEFAULT_PROCESS_BLOCK_ORDER.map((id) => ({ id: uIPlacementID(id), visibility: "pinned" as const, source: "adopted" as const })),
          ],
        }],
      });
      const srvReleasedHidden = makeServerResolved("released", "hidden");
      expect(projectMessageProcessBlocks(srvReleasedHidden, "regular").turnMemoryPlacement).toBe("unset");
      await act(async () => { processPlacementsState.set(srvReleasedHidden); });
      await renderSeg();
      expect(host.querySelectorAll('[data-testid="turn-memory-capsule"]')).toHaveLength(1);

      const srvOverrideHidden = makeServerResolved("override", "hidden");
      expect(projectMessageProcessBlocks(srvOverrideHidden, "regular").turnMemoryPlacement).toBe("hidden");
      await act(async () => { processPlacementsState.set(srvOverrideHidden); });
      await renderSeg();
      expect(host.querySelectorAll('[data-testid="turn-memory-capsule"]')).toHaveLength(0);

      // 7. Order-only layout override (reordered while hidden, with no visibility override):
      //    starts with memory_turn_display off (stays hidden), then turning on Settings › Memory=true
      //    renders the capsule ONCE at the user's saved position (after answer-body), and survives reload.
      await act(async () => { patchAssistant({ memory_turn_display: false }); });
      const orderOnlyAfterAnswer: PublicPlacements = {
        ...adoptedDefaultHidden,
        layout: {
          ...adoptedDefaultHidden.layout,
          overrides: [{
            scope: uIPlacementScope("web:regular"),
            region_id,
            order: [
              MESSAGE_ANSWER_BODY,
              MESSAGE_TURN_MEMORY,
              MESSAGE_THINKING_BLOCK,
              MESSAGE_WORK_STEPS,
              MESSAGE_TURN_SOURCES,
              MESSAGE_TURN_CHANGES,
            ].map(uIPlacementID),
          }],
        },
      };
      const orderOnlyProj = projectMessageProcessBlocks(orderOnlyAfterAnswer, "regular");
      expect(orderOnlyProj.turnMemoryPlacement).toBe("unset");
      expect(orderOnlyProj.showTurnMemory).toBe(false);
      expect(orderOnlyProj.order).toEqual([
        MESSAGE_ANSWER_BODY,
        MESSAGE_THINKING_BLOCK,
        MESSAGE_WORK_STEPS,
        MESSAGE_TURN_SOURCES,
        MESSAGE_TURN_CHANGES,
      ]);
      expect(orderOnlyProj.renderOrder).toEqual([
        MESSAGE_ANSWER_BODY,
        MESSAGE_TURN_MEMORY,
        MESSAGE_THINKING_BLOCK,
        MESSAGE_WORK_STEPS,
        MESSAGE_TURN_SOURCES,
        MESSAGE_TURN_CHANGES,
      ]);
      await act(async () => { processPlacementsState.set(orderOnlyAfterAnswer); });
      await renderSeg();
      // Still hidden while memory_turn_display is off.
      expect(host.querySelectorAll('[data-testid="turn-memory-capsule"]')).toHaveLength(0);

      // Turning on memory_turn_display restores the capsule ONCE at the saved order-only position (after answer-body).
      await act(async () => { patchAssistant({ memory_turn_display: true }); });
      await renderSeg();
      const reorderedCapsules = host.querySelectorAll<HTMLElement>('[data-testid="turn-memory-capsule"]');
      expect(reorderedCapsules).toHaveLength(1);
      const reorderedAnswer = host.querySelector<HTMLElement>(`[data-ui-placement="${MESSAGE_ANSWER_BODY}"]`)!;
      expect(Boolean(reorderedAnswer.compareDocumentPosition(reorderedCapsules[0]!) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);

      // Reload (unmount + remount) keeps the single capsule at the saved order-only position.
      await act(async () => root.unmount());
      root = createRoot(host);
      await renderSeg();
      const reloadedOrderOnlyCapsules = host.querySelectorAll<HTMLElement>('[data-testid="turn-memory-capsule"]');
      expect(reloadedOrderOnlyCapsules).toHaveLength(1);
      const reloadedOrderOnlyAnswer = host.querySelector<HTMLElement>(`[data-ui-placement="${MESSAGE_ANSWER_BODY}"]`)!;
      expect(Boolean(reloadedOrderOnlyAnswer.compareDocumentPosition(reloadedOrderOnlyCapsules[0]!) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);

      // 8. Resetting override back to default order restores the single capsule before answer-body when memory_turn_display=true.
      await act(async () => { processPlacementsState.set(adoptedDefaultHidden); });
      await renderSeg();
      const restoredCapsules = host.querySelectorAll<HTMLElement>('[data-testid="turn-memory-capsule"]');
      expect(restoredCapsules).toHaveLength(1);
      const restoredAnswer = host.querySelector<HTMLElement>(`[data-ui-placement="${MESSAGE_ANSWER_BODY}"]`)!;
      expect(Boolean(restoredCapsules[0]!.compareDocumentPosition(restoredAnswer) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);
    } finally {
      resetStore();
    }
  });
});
