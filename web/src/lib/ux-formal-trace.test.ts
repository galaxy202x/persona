// Real-code JSONL trace emitter for the Wave 3 D4 UX state machines (issue #40625).
//
// Drives the production functions exported by chat-scroll-fsm.ts, approval-wait.ts and approval-denied.ts with
// deterministic scenarios and a seeded Mulberry32 PRNG (no Math.random, no stubs, no production
// edits). For ChatScrollU4, 5 of the 14 actions invoke exported functions from chat-scroll-fsm.ts
// directly (ContentArrives and LayoutPin via canPinEndInLayout/writeScrollTop, StartJumpToEnd via
// decideToEndStrategy, AutoLoadEarlier via canAutoLoadEarlier, PointerDown via isScrollbarTrackPress);
// the remaining 9 of 14 mode transitions mirror ChatView.tsx scroll-mode logic in this harness and
// call no production function. When PERSONA_UX_TRACE_DIR is set, each scenario writes one JSONL
// stream into <dir>/chat-scroll/ or <dir>/approval-wait/ for spec/formal/harness/trace_validator.py.
// Without the environment variable the scenarios still run their self-checks and write nothing.
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import {
  canAutoLoadEarlier,
  canPinEndInLayout,
  createScrollWriterState,
  decideToEndStrategy,
  isScrollbarTrackPress,
  writeScrollTop,
  type ScrollMode,
} from "./chat-scroll-fsm";
import {
  assignAwaitingSteps,
  candidatesFromToolSteps,
  commandFromToolInput,
  interactionAwaitsCall,
  resolveAwaitingCall,
  type AwaitingStepCandidate,
  type ToolStepLike,
} from "./approval-wait";
import { resultIsApprovalDenied } from "./approval-denied";
import prefixesRaw from "./approval-denial-prefixes.json?raw";
import type { Interaction, Item } from "./types";

const TRACE_DIR = (process.env.PERSONA_UX_TRACE_DIR ?? "").trim();
const DENIAL_CATALOG = JSON.parse(prefixesRaw) as Record<"en" | "zh-Hans" | "ja", readonly string[]>;
const DENIAL_PREFIX = DENIAL_CATALOG.en[0]!;

interface TraceRow {
  scenario: string;
  seq: number;
  actions: string[];
  state: Record<string, unknown>;
}

function emitTrace(folder: "chat-scroll" | "approval-wait", scenario: string, rows: TraceRow[]): void {
  if (!TRACE_DIR) return;
  const dir = join(TRACE_DIR, folder);
  mkdirSync(dir, { recursive: true });
  writeFileSync(join(dir, `${scenario}.jsonl`), rows.map((row) => JSON.stringify(row)).join("\n") + "\n", "utf8");
}

/** Deterministic 32-bit PRNG; no Math.random anywhere in this file. */
function mulberry32(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

// ---------------------------------------------------------------------------
// ChatScrollU4: mirrors spec/formal/ux/chat-scroll/ChatScrollU4.tla.
// Boundary: 5/14 actions call exported chat-scroll-fsm.ts guards/writeScrollTop directly
// (ContentArrives, LayoutPin, StartJumpToEnd, AutoLoadEarlier, PointerDown); the other 9/14
// mode transitions mirror ChatView.tsx logic in this harness and call no production function.
// ---------------------------------------------------------------------------

const CHAT_TOP = 0;
const CHAT_MIDDLE = 1;
const CHAT_END = 2;

interface ChatScrollState {
  mode: ScrollMode;
  atEnd: boolean;
  scrollTop: number;
  anchorHeld: boolean;
  landingHeld: boolean;
  readerLeftEnd: boolean;
  lastPinMode: "none" | ScrollMode;
  lastAutoLoadMode: "none" | ScrollMode;
  trackPressed: boolean;
  dragging: boolean;
  pressOnView: boolean;
  pressInGutter: boolean;
}

const CHAT_SCROLL_INIT: ChatScrollState = {
  mode: "following",
  atEnd: true,
  scrollTop: CHAT_END,
  anchorHeld: false,
  landingHeld: false,
  readerLeftEnd: false,
  lastPinMode: "none",
  lastAutoLoadMode: "none",
  trackPressed: false,
  dragging: false,
  pressOnView: false,
  pressInGutter: false,
};

interface ChatScrollEnv {
  writer: ReturnType<typeof createScrollWriterState>;
  el: HTMLElement;
}

function makeChatScrollEnv(): ChatScrollEnv {
  let stored = 0;
  const el = {
    get scrollTop() {
      return stored;
    },
    set scrollTop(value: number) {
      stored = Math.max(0, Math.min(CHAT_END, value));
    },
  } as unknown as HTMLElement;
  return { writer: createScrollWriterState(0), el };
}

function scrollTopPx(bounded: number): number {
  if (bounded <= CHAT_TOP) return 0;
  if (bounded === CHAT_MIDDLE) return 600;
  return 1200;
}

function canAutoLoadInState(state: ChatScrollState): boolean {
  return canAutoLoadEarlier({
    mode: state.mode,
    detached: false,
    scrollTop: scrollTopPx(state.scrollTop),
    hasMore: true,
    loadingEarlier: false,
    loading: false,
    replacing: false,
    first: false,
    suppressAutoEarlier: false,
    hasPendingEarlierRead: false,
  });
}

function assertChatScrollSafe(state: ChatScrollState): void {
  expect(state.lastPinMode === "none" || state.lastPinMode === "following").toBe(true);
  expect(state.lastAutoLoadMode === "jumping_to_end" || state.lastAutoLoadMode === "disclosure_anchored").toBe(false);
  if (state.mode === "reading") {
    expect(state.atEnd).toBe(false);
    expect(state.scrollTop).toBeLessThan(CHAT_END);
  }
  if (state.readerLeftEnd) expect(state.mode).not.toBe("following");
  if (state.trackPressed) {
    expect(state.pressOnView).toBe(true);
    expect(state.pressInGutter).toBe(true);
  }
  if (state.dragging) expect(state.trackPressed).toBe(true);
}

type ChatScrollApply = (state: ChatScrollState, env: ChatScrollEnv) => ChatScrollState;
interface ChatScrollStep {
  action: string;
  apply: ChatScrollApply;
}

const chatScrollContentArrives: ChatScrollStep = {
  action: "ContentArrives",
  apply: (state, env) => {
    if (!canPinEndInLayout(state.mode)) return { ...state };
    const clamped = writeScrollTop(env.el, CHAT_END, env.writer, 0);
    expect(clamped).toBe(CHAT_END);
    return { ...state, scrollTop: clamped };
  },
};

const chatScrollLayoutPin: ChatScrollStep = {
  action: "LayoutPin",
  apply: (state, env) => {
    expect(canPinEndInLayout(state.mode)).toBe(true);
    const clamped = writeScrollTop(env.el, CHAT_END, env.writer, 0);
    expect(clamped).toBe(CHAT_END);
    return { ...state, lastPinMode: state.mode, scrollTop: clamped, atEnd: true };
  },
};

const chatScrollUserScrollUp: ChatScrollStep = {
  action: "UserScrollUp",
  apply: (state, _env) => {
    expect(state.mode).not.toBe("jumping_to_end");
    return {
      ...state,
      mode: "reading",
      atEnd: false,
      scrollTop: CHAT_TOP,
      anchorHeld: false,
      landingHeld: false,
      readerLeftEnd: true,
    };
  },
};

const chatScrollRepinNearEnd: ChatScrollStep = {
  action: "RepinNearEnd",
  apply: (state, _env) => {
    expect(state.mode).not.toBe("jumping_to_end");
    expect(state.mode).not.toBe("following");
    return {
      ...state,
      mode: "following",
      atEnd: true,
      scrollTop: CHAT_END,
      anchorHeld: false,
      landingHeld: false,
      readerLeftEnd: false,
    };
  },
};

const chatScrollStartJumpToEnd: ChatScrollStep = {
  action: "StartJumpToEnd",
  apply: (state, _env) => {
    expect(state.mode).not.toBe("jumping_to_end");
    const strategy = decideToEndStrategy({
      distance: state.scrollTop === CHAT_END ? 0 : 400,
      clientHeight: 800,
      hasDeferredBetween: false,
      reducedMotion: false,
    });
    expect(["instant", "short_hop_glide", "glide"]).toContain(strategy);
    return { ...state, mode: "jumping_to_end", atEnd: false, anchorHeld: false, landingHeld: false };
  },
};

const chatScrollFinishJump: ChatScrollStep = {
  action: "FinishJump",
  apply: (state, _env) => {
    expect(state.mode).toBe("jumping_to_end");
    return {
      ...state,
      mode: "following",
      atEnd: true,
      scrollTop: CHAT_END,
      anchorHeld: false,
      landingHeld: false,
      readerLeftEnd: false,
    };
  },
};

const chatScrollLandTarget: ChatScrollStep = {
  action: "LandTarget",
  apply: (state, _env) => {
    expect(state.mode).not.toBe("jumping_to_end");
    return {
      ...state,
      mode: "landing_target",
      atEnd: false,
      anchorHeld: false,
      landingHeld: true,
      scrollTop: CHAT_MIDDLE,
    };
  },
};

const chatScrollReleaseLanding: ChatScrollStep = {
  action: "ReleaseLanding",
  apply: (state, _env) => {
    expect(state.landingHeld).toBe(true);
    return {
      ...state,
      landingHeld: false,
      mode: state.mode === "landing_target" && !state.atEnd ? "reading" : state.mode,
    };
  },
};

const chatScrollAnchorDisclosure: ChatScrollStep = {
  action: "AnchorDisclosure",
  apply: (state, _env) => {
    expect(state.mode).not.toBe("jumping_to_end");
    return {
      ...state,
      mode: "disclosure_anchored",
      atEnd: false,
      anchorHeld: true,
      landingHeld: false,
      scrollTop: CHAT_MIDDLE,
    };
  },
};

const chatScrollClearDisclosureAnchor: ChatScrollStep = {
  action: "ClearDisclosureAnchor",
  apply: (state, _env) => {
    expect(state.anchorHeld).toBe(true);
    return {
      ...state,
      anchorHeld: false,
      mode:
        state.mode === "disclosure_anchored"
          ? state.atEnd
            ? "following"
            : "reading"
          : state.mode,
    };
  },
};

const chatScrollAutoLoadEarlier: ChatScrollStep = {
  action: "AutoLoadEarlier",
  apply: (state, _env) => {
    expect(canAutoLoadInState(state)).toBe(true);
    return { ...state, lastAutoLoadMode: state.mode };
  },
};

function chatScrollPointerDown(onView: boolean, inGutter: boolean): ChatScrollStep {
  return {
    action: "PointerDown",
    apply: (state, _env) => {
      const input = onView
        ? inGutter
          ? { targetIsView: true, clientX: 1432, rectLeft: 0, rectRight: 1440, clientWidth: 1440, offsetWidth: 1440 }
          : { targetIsView: true, clientX: 500, rectLeft: 0, rectRight: 1440, clientWidth: 1440, offsetWidth: 1440 }
        : { targetIsView: false };
      const track = isScrollbarTrackPress(input);
      return { ...state, pressOnView: onView, pressInGutter: inGutter, trackPressed: track, dragging: track };
    },
  };
}

const chatScrollTrackDragLeavesEnd: ChatScrollStep = {
  action: "TrackDragLeavesEnd",
  apply: (state, _env) => {
    expect(state.dragging).toBe(true);
    expect(state.mode).not.toBe("jumping_to_end");
    return {
      ...state,
      dragging: false,
      mode: "reading",
      atEnd: false,
      scrollTop: CHAT_TOP,
      anchorHeld: false,
      landingHeld: false,
      readerLeftEnd: true,
    };
  },
};

const chatScrollReset: ChatScrollStep = {
  action: "Reset",
  apply: (_state, _env) => ({ ...CHAT_SCROLL_INIT }),
};

function chatScrollChoices(state: ChatScrollState, rng: () => number): ChatScrollStep[] {
  const choices: ChatScrollStep[] = [chatScrollContentArrives];
  if (canPinEndInLayout(state.mode)) choices.push(chatScrollLayoutPin);
  if (state.mode !== "jumping_to_end") {
    choices.push(chatScrollUserScrollUp, chatScrollStartJumpToEnd, chatScrollLandTarget, chatScrollAnchorDisclosure);
  }
  if (state.mode !== "jumping_to_end" && state.mode !== "following") choices.push(chatScrollRepinNearEnd);
  if (state.mode === "jumping_to_end") choices.push(chatScrollFinishJump);
  if (state.landingHeld) choices.push(chatScrollReleaseLanding);
  if (state.anchorHeld) choices.push(chatScrollClearDisclosureAnchor);
  if (canAutoLoadInState(state)) choices.push(chatScrollAutoLoadEarlier);
  choices.push(chatScrollPointerDown(rng() < 0.5, rng() < 0.5));
  if (state.dragging && state.mode !== "jumping_to_end") choices.push(chatScrollTrackDragLeavesEnd);
  choices.push(chatScrollReset);
  return choices;
}

function randomChatScrollSteps(seed: number, count: number): ChatScrollStep[] {
  const rng = mulberry32(seed);
  const env = makeChatScrollEnv();
  let state = { ...CHAT_SCROLL_INIT };
  const steps: ChatScrollStep[] = [];
  for (let index = 0; index < count; index += 1) {
    const choices = chatScrollChoices(state, rng);
    const step = choices[Math.floor(rng() * choices.length)]!;
    steps.push(step);
    state = step.apply(state, env);
    assertChatScrollSafe(state);
  }
  return steps;
}

function runChatScrollScenario(name: string, steps: ChatScrollStep[], env: ChatScrollEnv): TraceRow[] {
  let state = { ...CHAT_SCROLL_INIT };
  const rows: TraceRow[] = [
    { scenario: name, seq: 0, actions: [], state: { ...state } as unknown as Record<string, unknown> },
  ];
  steps.forEach((step, index) => {
    state = step.apply(state, env);
    assertChatScrollSafe(state);
    rows.push({
      scenario: name,
      seq: index + 1,
      actions: [step.action],
      state: { ...state } as unknown as Record<string, unknown>,
    });
  });
  emitTrace("chat-scroll", name, rows);
  return rows;
}

// ---------------------------------------------------------------------------
// ApprovalWaitU2: mirrors spec/formal/ux/approval-wait/ApprovalWaitU2.tla
// ---------------------------------------------------------------------------

type ApprovalCardState = "pending" | "approved" | "denied" | "expired" | "superseded";
type ApprovalScope = "in_scope" | "other_session" | "other_machine";
type ApprovalCardKind = "command_only" | "id_old" | "id_new";
type ApprovalAssigned = "none" | "old" | "new";
type ApprovalResultInput = "none" | "outcome" | "error_prefix" | "error_no_prefix" | "success_prefix" | "plain_error";

interface ApprovalState {
  cardState: ApprovalCardState;
  scope: ApprovalScope;
  cardKind: ApprovalCardKind;
  oldFinished: boolean;
  newFinished: boolean;
  assigned: ApprovalAssigned;
  waitingOld: boolean;
  waitingNew: boolean;
  everSettled: boolean;
  resultInput: ApprovalResultInput;
  denialDetected: boolean;
}

const APPROVAL_INIT: ApprovalState = {
  cardState: "pending",
  scope: "in_scope",
  cardKind: "command_only",
  oldFinished: false,
  newFinished: false,
  assigned: "none",
  waitingOld: false,
  waitingNew: false,
  everSettled: false,
  resultInput: "none",
  denialDetected: false,
};

const APPROVAL_SCOPES: readonly ApprovalScope[] = ["in_scope", "other_session", "other_machine"];
const APPROVAL_CARD_KINDS: readonly ApprovalCardKind[] = ["command_only", "id_old", "id_new"];
const APPROVAL_SETTLED: readonly ApprovalCardState[] = ["approved", "denied", "expired", "superseded"];
const APPROVAL_INPUTS: readonly ApprovalResultInput[] = [
  "none",
  "outcome",
  "error_prefix",
  "error_no_prefix",
  "success_prefix",
  "plain_error",
];

function approvalToolSteps(state: ApprovalState): ToolStepLike[] {
  const resultItem = (id: string): Item => ({ id, seq: 9, role: "assistant", kind: "tool_result", text: "done" });
  return [
    {
      id: "old",
      use: {
        id: "use-old",
        seq: 1,
        role: "assistant",
        kind: "tool_use",
        tool_use_id: "u_old",
        tool_input: { command: "rm x" },
        ts: "2026-12-09T09:59:00Z",
      },
      result: state.oldFinished ? resultItem("res-old") : undefined,
    },
    {
      id: "new",
      use: {
        id: "use-new",
        seq: 2,
        role: "assistant",
        kind: "tool_use",
        tool_use_id: "u_new",
        tool_input: { command: "rm x" },
        ts: "2026-12-09T10:00:02Z",
      },
      result: state.newFinished ? resultItem("res-new") : undefined,
    },
  ];
}

function approvalCard(state: ApprovalState): Interaction {
  return {
    id: "card-1",
    kind: "permission",
    machine_id: state.scope === "other_machine" ? "m2" : "m1",
    session_id: state.scope === "other_session" ? "s2" : "s1",
    tool_name: "Bash",
    created_at: "2026-12-09T10:00:05Z",
    tool_use_id: state.cardKind === "id_old" ? "u_old" : state.cardKind === "id_new" ? "u_new" : undefined,
    tool_input: { command: "rm x" },
  };
}

function modelApprovalAssignment(state: ApprovalState): { assigned: ApprovalAssigned; waitingOld: boolean; waitingNew: boolean } {
  if (state.cardState !== "pending" || state.scope !== "in_scope") {
    return { assigned: "none", waitingOld: false, waitingNew: false };
  }
  const assigned: ApprovalAssigned = state.cardKind === "id_old" ? "old" : "new";
  return {
    assigned,
    waitingOld: assigned === "old" && !state.oldFinished,
    waitingNew: assigned === "new" && !state.newFinished,
  };
}

function productionApprovalAssignment(state: ApprovalState): {
  assigned: ApprovalAssigned;
  waitingOld: boolean;
  waitingNew: boolean;
} {
  const candidates = candidatesFromToolSteps(approvalToolSteps(state));
  const card = approvalCard(state);
  const interactions = state.cardState === "pending" ? [card] : [];
  const awaiting = assignAwaitingSteps(interactions, candidates, { mid: "m1", sid: "s1" });
  const chosen =
    state.cardState === "pending" && state.scope === "in_scope"
      ? (resolveAwaitingCall(card, candidates, { includeFinished: true }) as AwaitingStepCandidate | null)
      : null;
  const assigned: ApprovalAssigned = chosen?.key === "old" || chosen?.key === "new" ? chosen.key : "none";
  expect(awaiting.size).toBeLessThanOrEqual(1);
  for (const step of candidates) {
    if (step.hasResult) expect(awaiting.has(step.key)).toBe(false);
  }
  return { assigned, waitingOld: awaiting.has("old"), waitingNew: awaiting.has("new") };
}

function assertApprovalSafe(state: ApprovalState): void {
  if (state.oldFinished) expect(state.waitingOld).toBe(false);
  if (state.newFinished) expect(state.waitingNew).toBe(false);
  if (state.assigned !== "none") expect(state.scope).toBe("in_scope");
  if (state.waitingOld || state.waitingNew) expect(state.scope).toBe("in_scope");
  expect(state.waitingOld && state.waitingNew).toBe(false);
  if (state.everSettled) expect(state.cardState).not.toBe("pending");
  if (state.cardState !== "pending") {
    expect(state.assigned).toBe("none");
    expect(state.waitingOld).toBe(false);
    expect(state.waitingNew).toBe(false);
  }
  if (state.denialDetected) expect(["outcome", "error_prefix"]).toContain(state.resultInput);
}

function approvalDenialItem(input: ApprovalResultInput): Item | undefined {
  const base = { id: "result-1", seq: 1, role: "assistant" as const, kind: "tool_result" as const };
  switch (input) {
    case "none":
      return undefined;
    case "outcome":
      return { ...base, outcome: { status: "denied" } };
    case "error_prefix":
      return { ...base, is_error: true, text: `${DENIAL_PREFIX}\nFeedback note` };
    case "error_no_prefix":
      return { ...base, is_error: true, text: "rm: Permission denied" };
    case "success_prefix":
      return { ...base, is_error: false, text: DENIAL_PREFIX };
    case "plain_error":
      return { ...base, is_error: true, text: "boom" };
  }
}

type ApprovalApply = (state: ApprovalState) => ApprovalState;
interface ApprovalStep {
  action: string;
  apply: ApprovalApply;
}

const approvalAssign: ApprovalStep = {
  action: "Assign",
  apply: (state) => {
    const prod = productionApprovalAssignment(state);
    expect(prod).toEqual(modelApprovalAssignment(state));
    return { ...state, ...prod };
  },
};

const approvalRecompute: ApprovalStep = {
  action: "Recompute",
  apply: (state) => {
    const prod = productionApprovalAssignment(state);
    expect(prod).toEqual(modelApprovalAssignment(state));
    return { ...state, ...prod };
  },
};

const approvalReconnect: ApprovalStep = {
  action: "Reconnect",
  apply: (state) => {
    const prod = productionApprovalAssignment(state);
    expect(prod).toEqual(modelApprovalAssignment(state));
    return { ...state, ...prod };
  },
};

function approvalSetScope(scope: ApprovalScope): ApprovalStep {
  return {
    action: "SetScope",
    apply: (state) => ({ ...state, scope, assigned: "none", waitingOld: false, waitingNew: false }),
  };
}

function approvalSetCardKind(cardKind: ApprovalCardKind): ApprovalStep {
  return {
    action: "SetCardKind",
    apply: (state) => ({ ...state, cardKind, assigned: "none", waitingOld: false, waitingNew: false }),
  };
}

const approvalFinishOld: ApprovalStep = {
  action: "FinishOld",
  apply: (state) => {
    expect(state.assigned).toBe("old");
    expect(state.oldFinished).toBe(false);
    const next = { ...state, oldFinished: true, waitingOld: false };
    expect(productionApprovalAssignment(next)).toEqual(modelApprovalAssignment(next));
    return next;
  },
};

const approvalFinishNew: ApprovalStep = {
  action: "FinishNew",
  apply: (state) => {
    expect(state.assigned).toBe("new");
    expect(state.newFinished).toBe(false);
    const next = { ...state, newFinished: true, waitingNew: false };
    expect(productionApprovalAssignment(next)).toEqual(modelApprovalAssignment(next));
    return next;
  },
};

function approvalSettle(cardState: ApprovalCardState): ApprovalStep {
  return {
    action: "Settle",
    apply: (state) => {
      const next = {
        ...state,
        cardState,
        everSettled: true,
        assigned: "none" as const,
        waitingOld: false,
        waitingNew: false,
      };
      expect(productionApprovalAssignment(next)).toEqual(modelApprovalAssignment(next));
      return next;
    },
  };
}

function approvalClassify(input: ApprovalResultInput): ApprovalStep {
  return {
    action: "ClassifyResult",
    apply: (state) => {
      const detected = resultIsApprovalDenied(approvalDenialItem(input));
      const expected = input === "outcome" || input === "error_prefix";
      expect(detected).toBe(expected);
      return { ...state, resultInput: input, denialDetected: detected };
    },
  };
}

const approvalReset: ApprovalStep = {
  action: "Reset",
  apply: (_state) => ({ ...APPROVAL_INIT }),
};

function approvalChoices(state: ApprovalState, rng: () => number): ApprovalStep[] {
  const choices: ApprovalStep[] = [approvalAssign, approvalRecompute, approvalReconnect];
  for (const scope of APPROVAL_SCOPES) choices.push(approvalSetScope(scope));
  for (const kind of APPROVAL_CARD_KINDS) choices.push(approvalSetCardKind(kind));
  if (state.assigned === "old" && !state.oldFinished) choices.push(approvalFinishOld);
  if (state.assigned === "new" && !state.newFinished) choices.push(approvalFinishNew);
  for (const settled of APPROVAL_SETTLED) choices.push(approvalSettle(settled));
  for (const input of APPROVAL_INPUTS) choices.push(approvalClassify(input));
  if (rng() < 0.1) choices.push(approvalReset);
  return choices;
}

function randomApprovalSteps(seed: number, count: number): ApprovalStep[] {
  const rng = mulberry32(seed);
  let state = { ...APPROVAL_INIT };
  const steps: ApprovalStep[] = [];
  for (let index = 0; index < count; index += 1) {
    const choices = approvalChoices(state, rng);
    const step = choices[Math.floor(rng() * choices.length)]!;
    steps.push(step);
    state = step.apply(state);
    assertApprovalSafe(state);
  }
  return steps;
}

function runApprovalScenario(name: string, steps: ApprovalStep[]): TraceRow[] {
  let state = { ...APPROVAL_INIT };
  const rows: TraceRow[] = [
    { scenario: name, seq: 0, actions: [], state: { ...state } as unknown as Record<string, unknown> },
  ];
  steps.forEach((step, index) => {
    state = step.apply(state);
    assertApprovalSafe(state);
    rows.push({
      scenario: name,
      seq: index + 1,
      actions: [step.action],
      state: { ...state } as unknown as Record<string, unknown>,
    });
  });
  emitTrace("approval-wait", name, rows);
  return rows;
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

describe("D4 UX formal traces: ChatScrollU4", () => {
  it("emits targeted scroll-mode, anchor, layout-pin and track-press traces", () => {
    const env = makeChatScrollEnv();
    const reading = runChatScrollScenario(
      "chat_scroll_reading_override",
      [
        chatScrollUserScrollUp,
        chatScrollContentArrives,
        chatScrollAutoLoadEarlier,
        chatScrollLandTarget,
        chatScrollReleaseLanding,
        chatScrollAnchorDisclosure,
        chatScrollClearDisclosureAnchor,
        chatScrollRepinNearEnd,
        chatScrollStartJumpToEnd,
        chatScrollFinishJump,
      ],
      env,
    );
    expect(reading).toHaveLength(11);
    expect(reading[1]!.state).toMatchObject({ mode: "reading", atEnd: false, readerLeftEnd: true });
    expect(reading[2]!.state).toMatchObject({ mode: "reading", scrollTop: CHAT_TOP });
    expect(reading[3]!.state).toMatchObject({ lastAutoLoadMode: "reading" });
    expect(reading[10]!.state).toMatchObject({ mode: "following", atEnd: true, scrollTop: CHAT_END });

    const track = runChatScrollScenario(
      "chat_scroll_layout_and_track_press",
      [
        chatScrollContentArrives,
        chatScrollLayoutPin,
        chatScrollPointerDown(true, true),
        chatScrollTrackDragLeavesEnd,
        chatScrollPointerDown(false, true),
        chatScrollPointerDown(true, false),
        chatScrollPointerDown(true, true),
        chatScrollReset,
      ],
      env,
    );
    expect(track).toHaveLength(9);
    expect(track[2]!.state).toMatchObject({ lastPinMode: "following", scrollTop: CHAT_END });
    expect(track[3]!.state).toMatchObject({ trackPressed: true, dragging: true });
    expect(track[4]!.state).toMatchObject({ mode: "reading", readerLeftEnd: true, dragging: false });
    expect(track[5]!.state).toMatchObject({ trackPressed: false, dragging: false });
    expect(track[6]!.state).toMatchObject({ trackPressed: false, dragging: false });
    expect(track[7]!.state).toMatchObject({ trackPressed: true, dragging: true });
    expect(track[8]!.state).toEqual(CHAT_SCROLL_INIT);
  });

  it("emits seeded randomized scroll traces with every state inside the invariant set", () => {
    const env = makeChatScrollEnv();
    const seeds = [40625, 40626, 40627, 40628, 40629, 40630];
    let total = 0;
    for (const seed of seeds) {
      const rows = runChatScrollScenario(`chat_scroll_seed_${seed}`, randomChatScrollSteps(seed, 12), env);
      expect(rows).toHaveLength(13);
      total += rows.length;
    }
    expect(total).toBeGreaterThan(60);
  });

  it("checks the production guard helpers directly", () => {
    expect(canPinEndInLayout("following")).toBe(true);
    for (const mode of ["reading", "jumping_to_end", "landing_target", "disclosure_anchored"] as const) {
      expect(canPinEndInLayout(mode)).toBe(false);
    }
    const base = {
      mode: "reading" as const,
      detached: false,
      scrollTop: 0,
      hasMore: true,
      loadingEarlier: false,
      loading: false,
      replacing: false,
      first: false,
      suppressAutoEarlier: false,
      hasPendingEarlierRead: false,
    };
    expect(canAutoLoadEarlier(base)).toBe(true);
    expect(canAutoLoadEarlier({ ...base, mode: "jumping_to_end" })).toBe(false);
    expect(canAutoLoadEarlier({ ...base, mode: "disclosure_anchored" })).toBe(false);
    expect(canAutoLoadEarlier({ ...base, scrollTop: 600 })).toBe(false);
    expect(decideToEndStrategy({ distance: 400, clientHeight: 800, hasDeferredBetween: false, reducedMotion: false })).toBe("glide");
    expect(decideToEndStrategy({ distance: 400, clientHeight: 800, hasDeferredBetween: true, reducedMotion: false })).toBe("short_hop_glide");
    expect(decideToEndStrategy({ distance: 400, clientHeight: 800, hasDeferredBetween: false, reducedMotion: true })).toBe("instant");
    expect(isScrollbarTrackPress({ targetIsView: true, clientX: 1432, rectLeft: 0, rectRight: 1440, clientWidth: 1440, offsetWidth: 1440 })).toBe(true);
    expect(isScrollbarTrackPress({ targetIsView: true, clientX: 500, rectLeft: 0, rectRight: 1440, clientWidth: 1440, offsetWidth: 1440 })).toBe(false);
    const writer = createScrollWriterState(0);
    const env = makeChatScrollEnv();
    expect(writeScrollTop(env.el, 99, writer, 5)).toBe(CHAT_END);
    expect(writer.lastTop).toBe(CHAT_END);
    expect(writer.programmaticWrites).toBe(1);
    expect(writer.lastWriteAt).toBe(5);
  });
});

describe("D4 UX formal traces: ApprovalWaitU2", () => {
  it("emits targeted scope, settlement, reconnect and denial-classification traces", () => {
    const scope = runApprovalScenario("approval_wait_scope_and_settle", [
      approvalAssign,
      approvalFinishNew,
      approvalRecompute,
      approvalSetScope("other_session"),
      approvalAssign,
      approvalRecompute,
      approvalSetScope("other_machine"),
      approvalRecompute,
      approvalSetScope("in_scope"),
      approvalSetCardKind("id_old"),
      approvalAssign,
      approvalFinishOld,
      approvalRecompute,
      approvalSettle("approved"),
      approvalReconnect,
      approvalClassify("outcome"),
      approvalClassify("error_prefix"),
      approvalClassify("error_no_prefix"),
      approvalClassify("success_prefix"),
      approvalClassify("plain_error"),
      approvalReset,
    ]);
    expect(scope).toHaveLength(22);
    expect(scope[1]!.state).toMatchObject({ assigned: "new", waitingNew: true, waitingOld: false });
    expect(scope[2]!.state).toMatchObject({ newFinished: true, assigned: "new", waitingNew: false });
    expect(scope[4]!.state).toMatchObject({ scope: "other_session", assigned: "none", waitingNew: false });
    expect(scope[11]!.state).toMatchObject({ cardKind: "id_old", assigned: "old", waitingOld: true });
    expect(scope[12]!.state).toMatchObject({ oldFinished: true, assigned: "old", waitingOld: false });
    expect(scope[14]!.state).toMatchObject({ cardState: "approved", everSettled: true, assigned: "none" });
    expect(scope[16]!.state).toMatchObject({ resultInput: "outcome", denialDetected: true });
    expect(scope[17]!.state).toMatchObject({ resultInput: "error_prefix", denialDetected: true });
    expect(scope[18]!.state).toMatchObject({ resultInput: "error_no_prefix", denialDetected: false });
    expect(scope[19]!.state).toMatchObject({ resultInput: "success_prefix", denialDetected: false });
    expect(scope[20]!.state).toMatchObject({ resultInput: "plain_error", denialDetected: false });
    expect(scope[21]!.state).toEqual(APPROVAL_INIT);

    const settled = runApprovalScenario("approval_wait_id_new_and_settlement", [
      approvalSetCardKind("id_new"),
      approvalAssign,
      approvalFinishNew,
      approvalRecompute,
      approvalSettle("approved"),
      approvalReconnect,
      approvalSettle("denied"),
      approvalSettle("expired"),
      approvalSettle("superseded"),
      approvalClassify("none"),
      approvalReset,
    ]);
    expect(settled).toHaveLength(12);
    expect(settled[2]!.state).toMatchObject({ cardKind: "id_new", assigned: "new", waitingNew: true });
    expect(settled[3]!.state).toMatchObject({ newFinished: true, waitingNew: false });
    expect(settled[5]!.state).toMatchObject({ cardState: "approved", everSettled: true, assigned: "none" });
    expect(settled[9]!.state).toMatchObject({ cardState: "superseded", everSettled: true, denialDetected: false });
  });

  it("emits seeded randomized approval traces with every state inside the invariant set", () => {
    const seeds = [40625, 40626, 40627, 40628, 40629];
    let total = 0;
    for (const seed of seeds) {
      const rows = runApprovalScenario(`approval_wait_seed_${seed}`, randomApprovalSteps(seed, 12));
      expect(rows).toHaveLength(13);
      total += rows.length;
    }
    expect(total).toBeGreaterThan(60);
  });

  it("checks the production matching and denial helpers directly", () => {
    expect(commandFromToolInput({ command: "rm x" })).toBe("rm x");
    expect(commandFromToolInput({ cmd: ["rm", "x"] })).toBe("rm x");
    const card = approvalCard({ ...APPROVAL_INIT, cardKind: "id_old" });
    expect(interactionAwaitsCall(card, { machineId: "m1", sessionId: "s1", toolUseId: "u_old", hasResult: false })).toBe(true);
    expect(interactionAwaitsCall(card, { machineId: "m1", sessionId: "s1", toolUseId: "u_old", hasResult: true })).toBe(false);
    const candidates = candidatesFromToolSteps(approvalToolSteps(APPROVAL_INIT));
    const chosen = resolveAwaitingCall(approvalCard(APPROVAL_INIT), candidates, { includeFinished: true });
    expect(chosen?.key).toBe("new");
    expect([...assignAwaitingSteps([approvalCard(APPROVAL_INIT)], candidates, { mid: "m1", sid: "s1" })]).toEqual(["new"]);
    expect([...assignAwaitingSteps([approvalCard({ ...APPROVAL_INIT, scope: "other_session" })], candidates, { mid: "m1", sid: "s1" })]).toEqual([]);
    expect(resultIsApprovalDenied(undefined)).toBe(false);
    expect(resultIsApprovalDenied(approvalDenialItem("outcome"))).toBe(true);
    expect(resultIsApprovalDenied(approvalDenialItem("error_prefix"))).toBe(true);
    expect(resultIsApprovalDenied(approvalDenialItem("success_prefix"))).toBe(false);
  });
});
