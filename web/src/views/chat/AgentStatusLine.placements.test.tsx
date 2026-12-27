// @vitest-environment jsdom
import { composerModes, composerPlacements } from "../../test/composer-placements";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import {
  uIPlacementEntryVariantID,
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  uIPlacementSlotID,
  type UIPlacementBucket,
  type UIPlacementEntry,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";

const statusPlacementsState = vi.hoisted(() => ({
  value: undefined as PublicPlacements | undefined,
  narrow: false,
}));

vi.mock("../../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => statusPlacementsState.value,
  publicPlacementsSnapshot: () => statusPlacementsState.value,
}));

vi.mock("../../lib/viewport", async (original) => ({
  ...(await original<typeof import("../../lib/viewport")>()),
  useMedia: () => statusPlacementsState.narrow,
}));

import * as api from "../../lib/api";
import { t } from "../../i18n";
import { openFirstScreenGate } from "../../lib/first-screen-gate";
import { writeLocalUILab } from "../../lib/ui-lab-preferences";
import { readStatusLinePrefs, resetStatusLinePrefs, writeStatusLinePrefs } from "../../lib/status-line-prefs";
import { chatLines, mergeItems, withoutOldest } from "../../lib/turns";
import type { Item, Session } from "../../lib/types";
import { AgentStatusLine } from "../shell/chat/AgentStatusLine";
import { useEarlierStretches } from "./useEarlierStretches";
import { RefinedAgentStatusLine } from "../shell/chat/RefinedAgentStatusLine";
import { ComposerBottomActionSlot, ComposerLayout } from "../shell/chat/composer-layout/host";
import { ModelPill } from "./ModelPill";
import { PermissionPicker } from "./PermissionPicker";
import { COMPOSER_VOICE_CALL, resolveComposerLayout } from "./composer-layout/resolve";
import { COMPOSER_ACTIONS_REGION } from "./composer-actions-placements";
import {
  COMPOSER_STATUS_BAR_REGION,
  COMPOSER_STATUS_QUOTA,
  COMPOSER_STATUS_SOURCE,
  COMPOSER_STATUS_WORKSPACE,
} from "./composer-status-bar-placements";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const owner = { kind: "hub_public" as const, hub_scope: "test-hub", manager_id: uIPlacementManagerID("assistant") };

function webEntry(id: string, visibility: UIPlacementVisibility): UIPlacementEntry {
  return { id: uIPlacementID(id), visibility, binding: { hosts: ["web"] } };
}

function makeStatusSnapshot(opts: {
  statusOverrides?: UIPlacementEntry[];
  statusOrder?: string[];
  contextMeterVis?: UIPlacementVisibility;
} = {}): PublicPlacements {
  const statusRegion = uIPlacementRegionID(COMPOSER_STATUS_BAR_REGION);
  const statusEntries = [
    webEntry(COMPOSER_STATUS_SOURCE, "pinned"),
    webEntry(COMPOSER_STATUS_WORKSPACE, "pinned"),
    webEntry(COMPOSER_STATUS_QUOTA, "pinned"),
  ];
  const composerEntries = [
    webEntry("core/composer.open-attachments", "pinned"),
    webEntry("core/composer.model", "pinned"),
    webEntry("module/voice/dictation", "pinned"),
    webEntry("core/composer.context-meter", "pinned"),
    webEntry("core/composer.permission-mode", "pinned"),
  ];
  const overrides: UIPlacementBucket[] = [];
  if (opts.statusOverrides?.length || opts.statusOrder?.length) {
    overrides.push({
      scope: uIPlacementScope("web:regular"),
      region_id: statusRegion,
      entries: opts.statusOverrides,
      order: opts.statusOrder?.map(uIPlacementID),
    });
  }
  if (opts.contextMeterVis) {
    overrides.push({
      scope: uIPlacementScope("web:regular"),
      region_id: COMPOSER_ACTIONS_REGION,
      entries: [{ id: uIPlacementID("core/composer.context-meter"), visibility: opts.contextMeterVis }],
    });
  }
  return {
    layout: {
      owner,
      revision: uIPlacementRevision("rev-status-1"),
      baseline: [
        { scope: uIPlacementScope("global"), region_id: statusRegion, entries: statusEntries },
        { scope: uIPlacementScope("global"), region_id: COMPOSER_ACTIONS_REGION, entries: composerEntries },
      ],
      overrides,
    },
    recommendation: {
      digest: "digest-status",
      baseline: [
        { scope: uIPlacementScope("global"), region_id: statusRegion, entries: statusEntries },
        { scope: uIPlacementScope("global"), region_id: COMPOSER_ACTIONS_REGION, entries: composerEntries },
      ],
    },
  };
}

const sampleSession: Session = {
  machine_id: "m1",
  session_id: "s1",
  title: "Example",
  cwd: "/work/persona",
  repo_root: "/work/persona",
  worktree: "/work/persona",
  branch: "main",
  status: "idle",
  agent: "codex",
  source_kind: "codex_app_server",
  context_tokens: 16_000,
  context_window: 128_000,
};

describe("core/composer.status-bar placements (#28869 Phase 8-2)", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    openFirstScreenGate();
    statusPlacementsState.value = undefined;
    statusPlacementsState.narrow = false;
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    vi.spyOn(document, "visibilityState", "get").mockReturnValue("visible");
    vi.spyOn(api, "api").mockResolvedValue({
      accounts: [
        {
          id: "codex",
          provider: "codex",
          name: "Codex",
          sampled_at: new Date().toISOString(),
          windows: [{ label: "5h", window_minutes: 300, used_percent: 12 }],
        },
      ],
    });
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    resetStatusLinePrefs();
    writeLocalUILab("session_insights", false);
    vi.restoreAllMocks();
  });

  it.each([
    ["workspace-branch", "label", "bar", "summary", "full", "label"],
    ["branch", "icon", "ring", "percent", "compact", "compact"],
    ["compact", "icon", "percent", "percent", "compact", "compact"],
  ])("renders six ordered bottom controls with %s workspace and %s source", async (...variants) => {
    const ids = [COMPOSER_STATUS_WORKSPACE, COMPOSER_STATUS_SOURCE, "core/composer.context-meter", COMPOSER_STATUS_QUOTA,
      "core/composer.model", "core/composer.permission-mode"];
    const source = makeStatusSnapshot();
    source.effective = [{ region_id: COMPOSER_ACTIONS_REGION, scope: uIPlacementScope("web:regular"), entries: ids.map((id, index) => ({
      ...webEntry(id, "pinned"), slot: uIPlacementSlotID("bottom-bar"), variant: uIPlacementEntryVariantID(variants[index]),
    })) }];
    const plan = resolveComposerLayout(source, "regular");
    const render = (mode: string) => act(async () => root.render(
      <ComposerLayout.Provider value={plan}>
        <AgentStatusLine session={sampleSession} showSource
          leading={<PermissionPicker session={{ ...sampleSession, permission_mode: mode }} />}
          trailing={<ModelPill current={{ engine: "claude", provider: "anthropic", model: "claude-opus-5-5", effort: "high" }} onOpen={vi.fn()} />} />
      </ComposerLayout.Provider>,
    ));
    await render("default");
    const controls = [...host.querySelectorAll<HTMLElement>("[data-ui-placement]")];
    expect(controls.map((control) => control.dataset.uiPlacement)).toEqual(ids);
    const [place, sourceNode, meter, quota, model, permission] = controls;
    expect(place.textContent).toBe(variants[0] === "compact" ? "" : variants[0] === "branch" ? "main" : "personamain");
    expect(Boolean(sourceNode.querySelector("button"))).toBe(variants[1] === "icon");
    expect(meter.dataset.contextVariant).toBe(variants[2]);
    expect(quota.textContent).toBe(variants[3] === "summary" ? "5h 12%" : "12%");
    expect(Boolean(model.querySelector("[data-pill-effort]"))).toBe(variants[4] === "full");
    if (variants[4] === "full") expect(model.className).not.toContain("@max-[420px]/composer:w-[64px]");
    expect(Boolean(permission.textContent)).toBe(variants[5] === "label");
    await render("bypassPermissions");
    const bypassBtn = host.querySelector<HTMLElement>('[data-mode="bypassPermissions"]')!;
    expect(Boolean(bypassBtn.textContent)).toBe(variants[5] === "label");
    if (variants[5] === "compact") {
      expect(bypassBtn.className).toContain("bg-field");
      expect(bypassBtn.className).not.toContain("orange");
    }
  });

  it("applies progressive container-query compression to in-composer workspace and context-meter controls", async () => {
    const workspaceEntry = {
      id: COMPOSER_STATUS_WORKSPACE,
      slot: "in-composer-left",
      visibility: "pinned",
    } as const;
    const meterEntry = {
      id: "core/composer.context-meter",
      slot: "in-composer-right",
      visibility: "pinned",
    } as const;
    await act(async () => root.render(
      <>
        <AgentStatusLine session={{ ...sampleSession, branch: "feat/very-long-composer-branch-name" }} entry={workspaceEntry} />
        <AgentStatusLine session={sampleSession} entry={meterEntry} />
      </>,
    ));
    const ws = host.querySelector<HTMLElement>(`[data-ui-placement="${COMPOSER_STATUS_WORKSPACE}"]`)!;
    expect(ws.className).toContain("max-w-44");
    expect(ws.className).toContain("@max-[600px]/composer:max-w-[108px]");
    // never narrower than it is tall when the other buttons squeeze it, and a circle once its words are gone
    expect(ws.className).toContain("min-w-composer-tool!");
    expect(ws.className).toContain("@max-md/composer:aspect-square");
    expect(ws.querySelector("[data-workspace-name]")?.className).toContain("@max-[600px]/composer:hidden");
    expect(ws.querySelector("[data-workspace-branch]")?.className).toContain("@max-md/composer:hidden");
    expect(ws.getAttribute("title")).toContain("feat/very-long-composer-branch-name");

    const meter = host.querySelector<HTMLElement>('[data-ui-placement="core/composer.context-meter"]')!;
    expect(meter.querySelector("[data-context-compact-ring]")?.className).toContain("@max-[600px]/composer:inline-flex");
  });

  it("keeps the session-info button reachable when the in-composer source label collapses", async () => {
    // #40697 follow-up: label variant hides the text under @max-md/composer, so it must still expose its info button
    // (the same narrow fallback the full/compact variants use); the bottom-bar label stays text-only.
    const snapshot = makeStatusSnapshot();
    snapshot.effective = [{
      region_id: COMPOSER_ACTIONS_REGION,
      scope: uIPlacementScope("web:regular"),
      entries: [{
        ...webEntry(COMPOSER_STATUS_SOURCE, "pinned"),
        slot: uIPlacementSlotID("in-composer-left"),
        variant: uIPlacementEntryVariantID("label"),
      }],
    }];
    const plan = resolveComposerLayout(snapshot, "regular");
    const entry = {
      id: COMPOSER_STATUS_SOURCE,
      slot: "in-composer-left",
      visibility: "pinned",
    } as const;
    await act(async () => {
      root.render(
        <ComposerLayout.Provider value={plan}>
          <AgentStatusLine session={sampleSession} showSource entry={entry} />
        </ComposerLayout.Provider>,
      );
    });
    const node = host.querySelector<HTMLElement>(`[data-ui-placement="${COMPOSER_STATUS_SOURCE}"]`)!;
    const text = node.querySelector<HTMLElement>("span[title]")!;
    expect(text.className).toContain("@max-md/composer:hidden");
    const infoButton = node.querySelector<HTMLButtonElement>("button");
    expect(infoButton).not.toBeNull();
    expect(infoButton?.className).toContain("hidden");
    expect(infoButton?.className).toContain("@max-md/composer:flex");
  });

  it.each(composerModes)("uses the same projected workspace and context in both styles (%s)", async (mode) => {
    const plan = resolveComposerLayout(composerPlacements(mode), "regular");
    for (const Line of [AgentStatusLine, RefinedAgentStatusLine]) {
      await act(async () => root.render(<ComposerLayout.Provider value={plan}>
        <Line session={sampleSession} showSource />
      </ComposerLayout.Provider>));
      for (const id of [COMPOSER_STATUS_WORKSPACE, "core/composer.context-meter"]) {
        expect(Boolean(host.querySelector(`[data-ui-placement="${id}"]`))).toBe(mode !== "hidden");
      }
    }
  });

  it("opts into the session cache rate, shows a zero hit turn and respects the context placement", async () => {
    const items: Item[] = [
      { id: "u1", seq: 1, role: "user", kind: "text", text: "First" },
      { id: "a1", seq: 2, role: "assistant", kind: "text", text: "One", usage: [{ in: 100, cache_read: 800 }] },
      { id: "u2", seq: 3, role: "user", kind: "text", text: "Second" },
      { id: "a2", seq: 4, role: "assistant", kind: "text", text: "Two", usage: [{ in: 80, cache_write: 20 }] },
    ];
    const render = (feed: Item[], hidden = false, noContext = false) => act(async () => {
      const plan = resolveComposerLayout(hidden ? composerPlacements("hidden") : undefined, "regular");
      root.render(<ComposerLayout.Provider value={plan}>
        <RefinedAgentStatusLine session={sampleSession} items={feed} lines={chatLines(feed)} noContext={noContext} />
      </ComposerLayout.Provider>);
    });
    const cache = () => host.querySelector<HTMLElement>("[data-status-line-cache]");
    const click = (selector: string) => act(async () => document.querySelector<HTMLElement>(selector)!.click());
    await render(items);
    expect(cache()).toBeNull();
    await click("[data-status-line-menu-trigger]");
    await click('[data-status-line-pref="cache"] [role="switch"]');
    expect(readStatusLinePrefs().visible.cache).toBe(true);
    expect(cache()?.querySelector("[aria-hidden]")?.textContent).toBe(t("chat-agent-status.cache", { rate: "80%" }));
    expect(cache()?.title).toBe(t("chat-agent-status.cache_with_turn", { rate: "80%", latest: "0%" }));
    await click("[data-status-line-menu-trigger]");
    await render(items.slice(0, 3));
    expect(cache()?.title).toBe(t("chat-agent-status.cache_session", { rate: "88.9%" }));
    await render(items.slice(2));
    expect(cache()?.querySelector("[aria-hidden]")?.textContent).toBe(t("chat-agent-status.cache", { rate: "0%" }));
    await render([{ ...items[1], usage: [{ in: 100, out: 5 }] }]);
    expect(cache()).toBeNull();
    await click("[data-status-line-menu-trigger]");
    const cachePref = () => document.querySelector('[data-status-line-pref="cache"]')?.textContent;
    expect(cachePref()).toContain(t("chat-agent-status.speed_no_data"));
    await render(items);
    expect(cachePref()).not.toContain(t("chat-agent-status.speed_no_data"));
    await click("[data-status-line-menu-trigger]");
    await render(items, true);
    expect(cache()).toBeNull();
    await render(items, false, true);
    expect(cache()).toBeNull();
  });

  describe("prompt cache hit rate", () => {
    const plan = resolveComposerLayout(undefined, "regular");
    const initial: Item[] = [
      { id: "u1", seq: 1, role: "user", kind: "text", text: "Start" },
      { id: "a1", seq: 2, role: "assistant", kind: "text", text: "Done", usage: [{ in: 20, cache_read: 80 }] },
    ];
    const cache = () => host.querySelector<HTMLElement>("[data-status-line-cache]");
    const render = async (items: Item[], lines = chatLines(items)) => act(async () => {
      root.render(<ComposerLayout.Provider value={plan}>
        <RefinedAgentStatusLine session={sampleSession} items={items} lines={lines} />
      </ComposerLayout.Provider>);
    });

    beforeEach(() => {
      const prefs = readStatusLinePrefs();
      writeStatusLinePrefs({ ...prefs, visible: { ...prefs.visible, cache: true, speed: false } });
    });

    it("shows a complete miss when the wire omits zero counters, but not for output alone", async () => {
      const second: Item = { id: "u2", seq: 3, role: "user", kind: "text", text: "Next" };
      const reply: Item = { ...initial[1], id: "a2", seq: 4, usage: [{ in: 100, out: 5 }] };
      await render([...initial, second, reply]);
      expect(cache()?.title).toBe(t("chat-agent-status.cache_with_turn", { rate: "40%", latest: "0%" }));
      await render([...initial, second, { ...reply, usage: [{ out: 5 }] }]);
      expect(cache()?.title).toBe(t("chat-agent-status.cache_session", { rate: "80%" }));
      await render([second, reply]);
      expect(cache()).toBeNull();
    });

    it("keeps the cumulative rate visible and reuses a long turn across live appends", async () => {
      vi.useFakeTimers();
      try {
        const read = vi.fn(() => 80);
        const rows = mergeItems([], [initial[0], ...Array.from({ length: 500 }, (_, i): Item => ({
          id: "step" + i, seq: i + 2, role: "assistant", kind: "thinking", usage: [{ in: 20, get cache_read() { return read(); } }],
        }))]);
        const draw = async (items: Item[]) => {
          const lines = chatLines(items, { live: true });
          read.mockClear(); // Measure the status line independently of the chat's own projection.
          await render(items, lines);
        };
        await draw(rows);
        await act(async () => { await vi.runAllTimersAsync(); });
        const title = (rate: string) => t("chat-agent-status.cache_with_turn", { rate, latest: rate });
        expect(cache()?.title).toBe(title("80%"));
        const call = mergeItems(rows, [{ id: "c", seq: 502, role: "assistant", kind: "tool_use", tool_use_id: "c", tool_name: "Bash" }]);
        await draw(call);
        expect(cache()?.title).toBe(title("80%"));
        expect(read).not.toHaveBeenCalled();
        await draw(mergeItems(call, [{ ...initial[1], seq: 503, usage: [{ in: 50000 }] }]));
        expect(cache()?.title).toBe(title("40%"));
        await act(async () => { await vi.runAllTimersAsync(); });
        expect(read).not.toHaveBeenCalled();
      } finally {
        vi.useRealTimers();
      }
    });

    it("keeps attributed counts on a plain append and refreshes them when an agent reports again", async () => {
      vi.useFakeTimers();
      try {
        const reports = Array.from({ length: 200 }, (_, i) => ({ id: "agent:" + i, in: 20, cache_read: 80 }));
        const head = mergeItems([], [initial[0], { ...initial[1], usage: reports }]);
        await render(head);
        await act(async () => { await vi.runAllTimersAsync(); });
        const extra = mergeItems(head, [{ ...initial[1], seq: 3, id: "extra", usage: [{ in: 20000 }] }]);
        await render(extra);
        expect(cache()?.title).toBe(t("chat-agent-status.cache_with_turn", { rate: "40%", latest: "40%" }));
        const call = mergeItems(extra, [{ id: "c", seq: 4, role: "assistant", kind: "tool_use", tool_use_id: "c", tool_name: "Bash" }]);
        await render(call);
        expect(cache()?.title).toBe(t("chat-agent-status.cache_with_turn", { rate: "40%", latest: "40%" }));
        const result = mergeItems(call, [{ id: "r", seq: 5, role: "user", kind: "tool_result", tool_use_id: "c", text: "Done" }]);
        await render(result);
        expect(cache()?.title).toBe(t("chat-agent-status.cache_with_turn", { rate: "40%", latest: "40%" }));
        const updated = mergeItems(result, [{ ...initial[1], seq: 6, id: "update", usage: [{ id: "agent:1", in: 40020 }] }]);
        await render(updated);
        expect(cache()?.title).toBe(t("chat-agent-status.cache_session", { rate: "20%" }));
        await act(async () => { await vi.runAllTimersAsync(); });
        expect(cache()?.title).toBe(t("chat-agent-status.cache_with_turn", { rate: "20%", latest: "20%" }));
      } finally {
        vi.useRealTimers();
      }
    });

    it("resumes the filtered live stretch after switching back and invalidates a changed boundary", async () => {
      const read = vi.fn(() => initial[1].usage);
      const time = (n: number) => new Date(n * 1000).toISOString();
      function Switched({ items, until }: { items: Item[]; until: number }) {
        const earlier = useEarlierStretches("m1", "s1", [
          { session_id: "s1", agent: "codex", until: time(2) },
          { session_id: "s2", agent: "claude", until: time(until) },
        ], { items, loading: false, loadingEarlier: false, hasMore: false, loadEarlier: async () => undefined, expandFold: async () => {} });
        const lines = chatLines(earlier.liveItems);
        read.mockClear();
        return <RefinedAgentStatusLine session={sampleSession} items={earlier.liveItems} lines={lines} stretch={earlier.host} />;
      }
      const draw = (items: Item[], until = 3) => act(async () => {
        root.render(<ComposerLayout.Provider value={plan}><Switched items={items} until={until} /></ComposerLayout.Provider>);
      });
      const head = mergeItems([], [
        { ...initial[1], id: "old", ts: time(1), usage: [{ cache_write: 1000 }] },
        { ...initial[0], seq: 3, ts: time(4) },
        { ...initial[1], seq: 4, ts: time(5), get usage() { return read(); } },
      ]);
      await draw(head);
      expect(cache()?.title).toContain("80%");
      const write = mergeItems(head, [{ ...initial[1], id: "w", seq: 5, ts: time(6), usage: [{ cache_write: 100 }] }]);
      await draw(write);
      expect(cache()?.title).toContain("40%");
      expect(read).not.toHaveBeenCalled();
      const next = mergeItems(write, [{ ...initial[1], id: "r", seq: 6, usage: [{ cache_read: 200 }] }]);
      await draw(next);
      expect(cache()?.title).toContain("70%");
      expect(read).not.toHaveBeenCalled();
      await draw(next, 5);
      expect(cache()?.title).toContain("66.7%");
    });

    it("keeps a delayed subagent report with its launch, even after a second user prompt", async () => {
      await render([
        initial[0],
        { id: "call", seq: 2, role: "assistant", kind: "tool_use", tool_use_id: "c", tool_name: "Agent" },
        { id: "start", seq: 3, role: "user", kind: "tool_result", tool_use_id: "c", text: "Started" },
        { ...initial[1], seq: 4, usage: undefined },
        { id: "u2", seq: 5, role: "user", kind: "text", text: "Other work" },
        { id: "report", seq: 6, role: "user", kind: "tool_result", tool_use_id: "notify", text: "Finished",
          task: { kind: "agent", status: "completed", task_id: "bg", tool_use_id: "c" },
          usage: [{ id: "agent:bg", in: 100, cache_read: 800 }] },
        { id: "a2", seq: 7, role: "assistant", kind: "text", text: "Second", usage: [{ in: 80, cache_write: 20 }] },
      ]);
      expect(cache()?.title).toBe(t("chat-agent-status.cache_with_turn", { rate: "80%", latest: "0%" }));
    });

    it("does not look past a folded background round to label an older rate as latest", async () => {
      await render([...initial, { id: "fold", seq: 3, kind: "fold", role: "assistant",
        fold: { items: 3, tools: 0, thoughts: 1, through_seq: 5, scope: "background", rounds: 1 } }]);
      expect(cache()?.title).toBe(t("chat-agent-status.cache_session", { rate: "80%" }));
    });

    it("includes the usage attached to a stopped turn", async () => {
      await render([...initial, { id: "u2", seq: 3, role: "user", kind: "text", text: "Next" },
        { id: "stop", seq: 4, role: "system", kind: "notice", text: "Interrupted", usage: [{ cache_write: 100 }] }]);
      expect(cache()?.title).toBe(t("chat-agent-status.cache_with_turn", { rate: "40%", latest: "0%" }));
    });

    it("bounds initial work, skips the unchanged prefix on live append and recounts corrections", async () => {
      vi.useFakeTimers();
      try {
        const read = vi.fn(() => initial[1].usage);
        const history = mergeItems([], Array.from({ length: 4096 }, (_, i): Item => ({
          ...initial[1], id: String(i), seq: i + 1, get usage() { return read(); },
        })));
        read.mockClear();
        await render(history, []);
        expect(read.mock.calls.length).toBeLessThanOrEqual(128);
        await act(async () => { await vi.runAllTimersAsync(); });
        expect(cache()?.title).toBe(t("chat-agent-status.cache_session", { rate: "80%" }));
        const extra: Item = { ...initial[1], seq: 4097, id: "tail", usage: [{ cache_write: 409600 }] };
        const appended = mergeItems(history, [extra]);
        read.mockClear();
        await render(appended, []);
        await act(async () => { await vi.runAllTimersAsync(); });
        expect(read).not.toHaveBeenCalled();
        expect(cache()?.title).toBe(t("chat-agent-status.cache_session", { rate: "40%" }));
        await render(mergeItems(appended, [{ ...extra, usage: [{ cache_read: 409600 }] }]), []);
        await act(async () => { await vi.runAllTimersAsync(); });
        expect(cache()?.title).toBe(t("chat-agent-status.cache_session", { rate: "90%" }));
      } finally {
        vi.useRealTimers();
      }
    });

    it("invalidates on backfill, trim and branches from the same original list", async () => {
      const head = mergeItems([], initial);
      await render(head);
      const write: Item = { ...initial[1], id: "w", seq: 3, usage: [{ cache_write: 100 }] };
      await render(mergeItems(head, [write]));
      expect(cache()?.title).toContain("40%");
      const branch = mergeItems(head, [{ ...write, usage: [{ cache_read: 100 }] }]);
      await render(branch);
      expect(cache()?.title).toContain("90%");
      await render(withoutOldest(branch, 2));
      expect(cache()?.title).toContain("100%");
      await render(mergeItems(branch, [{ ...write, id: "older", seq: 0 }]));
      expect(cache()?.title).toContain("60%");
    });

    it("resumes a partial fold, takes report maxima across batches and cancels a replaced feed", async () => {
      vi.useFakeTimers();
      try {
        const folded: Item = { id: "f", seq: 1, role: "assistant", kind: "fold",
          fold: { items: 500, tools: 1, thoughts: 0, through_seq: 500,
            usage: Array.from({ length: 500 }, () => ({ id: "agent:bg", cache_read: 40, in: 20 })) } };
        const history = mergeItems([], [folded]);
        await render(history, []);
        expect(cache()).toBeNull();
        const tail = { ...initial[1], seq: 501, usage: [{ id: "agent:bg", cache_read: 80, in: 5 }] };
        await render(mergeItems(history, [tail]), []);
        await act(async () => { await vi.runAllTimersAsync(); });
        expect(cache()?.title).toContain("80%");
        await render([folded], []);
        expect(cache()).toBeNull();
        await render([{ ...initial[1], usage: [{ cache_write: 50 }] }]);
        await act(async () => { await vi.runAllTimersAsync(); });
        expect(cache()?.title).toBe(t("chat-agent-status.cache_with_turn", { rate: "0%", latest: "0%" }));
      } finally {
        vi.useRealTimers();
      }
    });
  });

  it("omits the row when none of the requested status data exists", async () => {
    const session = { ...sampleSession, cwd: "", repo_root: "", branch: "", worktree: "", context_tokens: 0, agent: "claude" };
    await act(async () => root.render(<AgentStatusLine session={session} />));
    expect(host.innerHTML).toBe("");
  });

  it("defaults all 3 status-bar entries to pinned when unadopted", () => {
    expect(resolveComposerLayout(undefined, "regular").bottomBar.map(({ id }) => id)).toEqual([
      COMPOSER_STATUS_WORKSPACE, "core/composer.context-meter", COMPOSER_STATUS_SOURCE, COMPOSER_STATUS_QUOTA,
    ]);
  });

  it("hides individual status items and returns null cleanly when all visible items are hidden", async () => {
    // 1. All visible by default.
    await act(async () => {
      root.render(<AgentStatusLine session={sampleSession} showSource />);
    });
    expect(host.querySelector(`[data-ui-placement="${COMPOSER_STATUS_WORKSPACE}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${COMPOSER_STATUS_QUOTA}"]`)).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/composer.context-meter"]')).not.toBeNull();

    // 2. Hide workspace and quota; context meter remains visible.
    statusPlacementsState.value = makeStatusSnapshot({
      statusOverrides: [
        { id: uIPlacementID(COMPOSER_STATUS_WORKSPACE), visibility: "hidden" },
        { id: uIPlacementID(COMPOSER_STATUS_QUOTA), visibility: "hidden" },
      ],
    });
    await act(async () => {
      root.render(<AgentStatusLine session={sampleSession} showSource />);
    });
    expect(host.querySelector(`[data-ui-placement="${COMPOSER_STATUS_WORKSPACE}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${COMPOSER_STATUS_QUOTA}"]`)).toBeNull();
    expect(host.querySelector('[data-ui-placement="core/composer.context-meter"]')).not.toBeNull();

    // 3. Hide all 3 status items AND context-meter (no externalTrigger) -> returns null cleanly!
    statusPlacementsState.value = makeStatusSnapshot({
      statusOverrides: [
        { id: uIPlacementID(COMPOSER_STATUS_SOURCE), visibility: "hidden" },
        { id: uIPlacementID(COMPOSER_STATUS_WORKSPACE), visibility: "hidden" },
        { id: uIPlacementID(COMPOSER_STATUS_QUOTA), visibility: "hidden" },
      ],
      contextMeterVis: "hidden",
    });
    await act(async () => {
      root.render(<AgentStatusLine session={sampleSession} showSource />);
    });
    expect(host.querySelector("[data-composer-usage]")).toBeNull();
    expect(host.innerHTML).toBe("");

    // 4. With externalTrigger active, the host-protected notice still renders even when all status items are hidden.
    await act(async () => {
      root.render(
        <AgentStatusLine session={{ ...sampleSession, botmux_external_trigger: true }} showSource />,
      );
    });
    expect(host.querySelector('[data-testid="botmux-external-trigger-note"]')).not.toBeNull();
  });

  it("keeps the bottom action portal anchor when the refined status line is enabled", async () => {
    await import("../shell/chat/RefinedAgentStatusLine");
    writeLocalUILab("session_insights", true);
    const source = makeStatusSnapshot();
    source.effective = [{
      region_id: uIPlacementRegionID("core/composer.trailing-actions"),
      scope: uIPlacementScope("web:regular"),
      entries: [{
        ...webEntry(COMPOSER_VOICE_CALL, "pinned"),
        slot: uIPlacementSlotID("bottom-bar"),
      }],
    }];
    const plan = resolveComposerLayout(source, "regular");
    expect(plan.bottomBar.map((entry) => entry.id)).toContain(COMPOSER_VOICE_CALL);
    const setBottomActionEl = vi.fn();
    await act(async () => {
      root.render(
        <ComposerLayout.Provider value={plan}>
          <ComposerBottomActionSlot.Provider value={[null, setBottomActionEl]}>
            <AgentStatusLine session={sampleSession} showSource hasAction />
          </ComposerBottomActionSlot.Provider>
        </ComposerLayout.Provider>,
      );
      await Promise.resolve();
    });
    expect(host.querySelector("[data-refined-status-line]")).not.toBeNull();
    expect(setBottomActionEl).toHaveBeenCalledWith(expect.any(HTMLElement));

    // With no other status surface, the voice-only anchor still keeps the refined row mounted.
    await act(async () => {
      root.render(
        <ComposerLayout.Provider value={plan}>
          <ComposerBottomActionSlot.Provider value={[null, setBottomActionEl]}>
            <AgentStatusLine session={sampleSession} assistant hasAction />
          </ComposerBottomActionSlot.Provider>
        </ComposerLayout.Provider>,
      );
    });
    expect(host.querySelector("[data-refined-status-line]")).not.toBeNull();
    expect(setBottomActionEl).toHaveBeenLastCalledWith(expect.any(HTMLElement));
  });
});
