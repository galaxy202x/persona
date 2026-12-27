import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import {
  U7_DEFAULT_ANCHOR_WINDOW_LIMIT,
  applyU7Event,
  createU7State,
  heldU7Cards,
  renderU7Timeline,
  u7CheckInvariants,
  u7ClearFloorInclusive,
  u7RewindVerdict,
  type U7Event,
  type U7HubInfo,
  type U7InitialState,
  type U7RewindContext,
} from "./chat-timeline-u7";

interface ContractCase {
  name: string;
  description: string;
  hub: U7HubInfo;
  anchor_window_limit?: number;
  initial: U7InitialState;
  events: (U7Event & { checkpoint?: string })[];
  expected: {
    final_order: string[];
    forbidden_before: [string, string][];
    [key: string]: string[] | [string, string][];
  };
}

const CASES_URL = new URL("../../../spec/fixtures/chat-timeline/cases.json", import.meta.url);
const casesDocument = JSON.parse(readFileSync(fileURLToPath(CASES_URL), "utf8")) as {
  version: number;
  cases: ContractCase[];
};

const REQUIRED_CASES = [
  "feed_before_delayed_user_echo",
  "hub_behind_node_clock_skew",
  "node_behind_hub_clock_skew",
  "ws_out_of_order_and_duplicate",
  "reconnect_non_resume_catchup",
  "optimistic_send_then_echo",
  "untimed_user_and_feed_item_no_epoch",
  "history_prepend_with_after_item_id",
  "clear_floor_drops_older_cards",
  "branch_rewind_atomic_replacement",
  "settled_error_fallback_liveness",
  "same_ms_tiebreak_id_and_ns_precision",
  "legacy_hub_no_causal_fields_and_dock_separation",
] as const;

const ADDITIONAL_REQUIRED_CASES = [
  "branch_rewind_unknown_anchor_older_card_promotes",
  "branch_rewind_retracted_tail_card_stays_hidden",
  "branch_rewind_scope_change_reconciles_loaded_snapshot",
  "branch_rewind_leave_before_clear_reconciles_deferred",
  "branch_rewind_leading_slice_trim_bounded_anchor_window",
  "branch_rewind_truncated_retraction_turns_fail_closed",
  "branch_rewind_chained_stale_surviving_proof_fails_closed",
] as const;

const ALL_REQUIRED_CASES = [...REQUIRED_CASES, ...ADDITIONAL_REQUIRED_CASES] as const;

const HELD_PREFIX = "held_after_";
const WINDOW_PREFIX = "window_after_";
const DEFERRED_PREFIX = "deferred_after_";

function replayContractCase(testCase: ContractCase): {
  finalOrder: string[];
  checkpoints: Record<string, string[]>;
  windows: Record<string, string[]>;
  deferred: Record<string, string[]>;
  defects: string[];
  invariantErrors: string[];
} {
  const state = createU7State({
    hub: testCase.hub,
    initial: testCase.initial,
    where: testCase.name,
    anchorWindowLimit: testCase.anchor_window_limit,
  });
  const defects: string[] = [...state.defects];
  const invariantErrors: string[] = [];
  const checkpoints: Record<string, string[]> = {};
  const windows: Record<string, string[]> = {};
  const deferred: Record<string, string[]> = {};
  const placedAfter = new Set<[string, string]>();
  for (const [index, event] of testCase.events.entries()) {
    applyU7Event(state, event, `${testCase.name} event ${index} (${event.type})`);
    if (state.defects.length) defects.push(...state.defects.splice(0));
    const rendered = renderU7Timeline(state);
    invariantErrors.push(...u7CheckInvariants(state, rendered, placedAfter));
    if (event.checkpoint !== undefined) {
      checkpoints[event.checkpoint] = heldU7Cards(state);
      windows[event.checkpoint] = state.rewind ? [...state.rewind.visibleItemIds].sort() : [];
      deferred[event.checkpoint] = [...state.deferred.keys()].sort();
    }
  }
  return { finalOrder: renderU7Timeline(state), checkpoints, windows, deferred, defects, invariantErrors };
}

function collectContractMismatches(testCase: ContractCase): string[] {
  const mismatches: string[] = [];
  const replay = replayContractCase(testCase);
  mismatches.push(...replay.defects, ...replay.invariantErrors);
  const expected = testCase.expected;
  for (const [key, value] of Object.entries(expected)) {
    if (key.startsWith(HELD_PREFIX)) {
      const checkpoint = key.slice(HELD_PREFIX.length);
      const actual = replay.checkpoints[checkpoint];
      if (actual === undefined) mismatches.push(`${testCase.name}: missing checkpoint ${checkpoint}`);
      else if (JSON.stringify([...value as string[]].sort()) !== JSON.stringify([...actual].sort())) {
        mismatches.push(`${testCase.name}: ${key} expected ${JSON.stringify(value)} got ${JSON.stringify(actual)}`);
      }
    } else if (key.startsWith(WINDOW_PREFIX)) {
      const checkpoint = key.slice(WINDOW_PREFIX.length);
      const actual = replay.windows[checkpoint];
      if (actual === undefined) mismatches.push(`${testCase.name}: missing window checkpoint ${checkpoint}`);
      else if (JSON.stringify([...value as string[]].sort()) !== JSON.stringify([...actual].sort())) {
        mismatches.push(`${testCase.name}: ${key} expected ${JSON.stringify(value)} got ${JSON.stringify(actual)}`);
      }
    } else if (key.startsWith(DEFERRED_PREFIX)) {
      const checkpoint = key.slice(DEFERRED_PREFIX.length);
      const actual = replay.deferred[checkpoint];
      if (actual === undefined) mismatches.push(`${testCase.name}: missing deferred checkpoint ${checkpoint}`);
      else if (JSON.stringify([...value as string[]].sort()) !== JSON.stringify([...actual].sort())) {
        mismatches.push(`${testCase.name}: ${key} expected ${JSON.stringify(value)} got ${JSON.stringify(actual)}`);
      }
    }
  }
  if (JSON.stringify(replay.finalOrder) !== JSON.stringify(expected.final_order)) {
    mismatches.push(`final_order expected ${JSON.stringify(expected.final_order)} got ${JSON.stringify(replay.finalOrder)}`);
  }
  if (new Set(replay.finalOrder).size !== replay.finalOrder.length) {
    mismatches.push(`duplicate inline ids ${JSON.stringify(replay.finalOrder)}`);
  }
  for (const [first, second] of expected.forbidden_before) {
    const firstIndex = replay.finalOrder.indexOf(first);
    const secondIndex = replay.finalOrder.indexOf(second);
    if (firstIndex < 0) mismatches.push(`forbidden_before [${first}, ${second}] first missing`);
    else if (secondIndex < 0) mismatches.push(`forbidden_before [${first}, ${second}] second missing`);
    else if (firstIndex <= secondIndex) {
      mismatches.push(`forbidden_before [${first}, ${second}] violated in ${JSON.stringify(replay.finalOrder)}`);
    }
  }
  return mismatches;
}

describe("U7 chat timeline contract vectors", () => {
  it("loads exactly the 20 required scenarios from the shared contract document", () => {
    expect(casesDocument.version).toBe(1);
    expect(casesDocument.cases).toHaveLength(ALL_REQUIRED_CASES.length);
    const names = casesDocument.cases.map((entry) => entry.name);
    for (const required of REQUIRED_CASES) expect(names.filter((name) => name === required)).toHaveLength(1);
    expect([...names].sort()).toEqual([...ALL_REQUIRED_CASES].sort());
    expect(new Set(names).size).toBe(names.length);
  });

  it("maps exclusive wire clear_floor_seq to the inclusive contract clear floor", () => {
    expect(u7ClearFloorInclusive(undefined)).toBe(0);
    expect(u7ClearFloorInclusive(null)).toBe(0);
    for (const testCase of casesDocument.cases) {
      for (const event of testCase.events) {
        if (event.type !== "clear_floor") continue;
        expect(u7ClearFloorInclusive(event.seq - 1)).toBe(event.seq);
      }
    }
  });

  for (const caseName of ALL_REQUIRED_CASES) {
    it(`replays ${caseName}`, () => {
      const testCase = casesDocument.cases.find((entry) => entry.name === caseName);
      expect(testCase).toBeDefined();
      const replay = replayContractCase(testCase!);
      expect(replay.defects).toEqual([]);
      expect(replay.invariantErrors).toEqual([]);
      const expected = testCase!.expected;
      const heldKeys = Object.keys(expected).filter((key) => key.startsWith(HELD_PREFIX));
      expect(heldKeys.length).toBeGreaterThan(0);
      const eventCheckpoints = testCase!.events.filter((event) => event.checkpoint !== undefined).map((event) => event.checkpoint!);
      expect(new Set(heldKeys)).toEqual(new Set(eventCheckpoints.map((checkpoint) => HELD_PREFIX + checkpoint)));
      for (const key of heldKeys) {
        const checkpoint = key.slice(HELD_PREFIX.length);
        expect(replay.checkpoints[checkpoint]).toBeDefined();
        expect([...replay.checkpoints[checkpoint]!].sort()).toEqual([...(expected[key] as string[])].sort());
      }
      for (const key of Object.keys(expected).filter((entry) => entry.startsWith(WINDOW_PREFIX))) {
        const checkpoint = key.slice(WINDOW_PREFIX.length);
        expect(eventCheckpoints).toContain(checkpoint);
        expect(replay.windows[checkpoint]).toBeDefined();
        expect([...replay.windows[checkpoint]!].sort()).toEqual([...(expected[key] as string[])].sort());
      }
      for (const key of Object.keys(expected).filter((entry) => entry.startsWith(DEFERRED_PREFIX))) {
        const checkpoint = key.slice(DEFERRED_PREFIX.length);
        expect(eventCheckpoints).toContain(checkpoint);
        expect(replay.deferred[checkpoint]).toBeDefined();
        expect([...replay.deferred[checkpoint]!].sort()).toEqual([...(expected[key] as string[])].sort());
      }
      expect(collectContractMismatches(testCase!)).toEqual([]);
    });
  }

  it("rejects tampered expectations and cross-coordinate rewind verdicts", () => {
    const rewindCase = casesDocument.cases.find((entry) => entry.name === "branch_rewind_unknown_anchor_older_card_promotes")!;
    const tamperedOrder = JSON.parse(JSON.stringify(rewindCase)) as ContractCase;
    tamperedOrder.expected.final_order = tamperedOrder.expected.final_order.filter((entry) => !entry.startsWith("c"));
    expect(collectContractMismatches(tamperedOrder).length).toBeGreaterThan(0);
    const tamperedHeld = JSON.parse(JSON.stringify(rewindCase)) as ContractCase;
    const nonEmptyHeld = Object.entries(tamperedHeld.expected)
      .find(([key, value]) => key.startsWith(HELD_PREFIX) && Array.isArray(value) && value.length > 0);
    expect(nonEmptyHeld).toBeDefined();
    tamperedHeld.expected[nonEmptyHeld![0]] = [];
    expect(collectContractMismatches(tamperedHeld).length).toBeGreaterThan(0);
    const trimCase = casesDocument.cases.find((entry) => entry.name === "branch_rewind_leading_slice_trim_bounded_anchor_window")!;
    const tamperedWindow = JSON.parse(JSON.stringify(trimCase)) as ContractCase;
    const windowKey = Object.keys(tamperedWindow.expected).find((key) => key.startsWith(WINDOW_PREFIX))!;
    tamperedWindow.expected[windowKey] = ["u-bogus"];
    expect(collectContractMismatches(tamperedWindow).length).toBeGreaterThan(0);
    const truncatedCase = casesDocument.cases.find((entry) => entry.name === "branch_rewind_truncated_retraction_turns_fail_closed")!;
    const tamperedDeferred = JSON.parse(JSON.stringify(truncatedCase)) as ContractCase;
    const deferredKey = Object.keys(tamperedDeferred.expected).find((key) => key.startsWith(DEFERRED_PREFIX))!;
    tamperedDeferred.expected[deferredKey] = ["c-unknown"];
    expect(collectContractMismatches(tamperedDeferred).length).toBeGreaterThan(0);
    const tamperedTruncatedHeld = JSON.parse(JSON.stringify(truncatedCase)) as ContractCase;
    tamperedTruncatedHeld.expected.held_after_after_stale_pending = ["c-alive"];
    expect(collectContractMismatches(tamperedTruncatedHeld).length).toBeGreaterThan(0);
    const chainedCase = casesDocument.cases.find((entry) => entry.name === "branch_rewind_chained_stale_surviving_proof_fails_closed")!;
    const tamperedChainedDeferred = JSON.parse(JSON.stringify(chainedCase)) as ContractCase;
    tamperedChainedDeferred.expected.deferred_after_after_stale_pending = [];
    expect(collectContractMismatches(tamperedChainedDeferred).length).toBeGreaterThan(0);
    const tamperedChainedHeld = JSON.parse(JSON.stringify(chainedCase)) as ContractCase;
    tamperedChainedHeld.expected.held_after_after_older_page = ["c-older", "c-stale-turn", "c-survivor"];
    expect(collectContractMismatches(tamperedChainedHeld).length).toBeGreaterThan(0);

    const rewind: U7RewindContext = {
      toTurn: 1,
      anchorCausalSeqs: new Map([["u2", 2]]),
      visibleItemIds: ["u2"],
      removedItemIds: new Set(["u2"]),
      removedTurnIds: new Set(["u2"]),
      retiredCardIds: new Set(),
      earlierHistoryPending: true,
      replacementCards: [],
    };
    expect(u7RewindVerdict({ id: "c-high", kind: "card", causal_seq: 999, after_item_id: "u1" }, rewind)).toBe("defer");
    expect(u7RewindVerdict({ id: "c-retracted", kind: "card", causal_seq: 1, after_item_id: "u2" }, rewind)).toBe("retire");

    const state = createU7State({ hub: { causal_fields: true }, anchorWindowLimit: 1 });
    state.rewind = {
      ...rewind,
      visibleItemIds: ["u1", "u2"],
    };
    const errors = u7CheckInvariants(state, []);
    expect(errors.some((error) => error.includes("exceeds bound"))).toBe(true);
    expect(U7_DEFAULT_ANCHOR_WINDOW_LIMIT).toBe(512);
  });
});
