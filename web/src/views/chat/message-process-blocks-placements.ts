// Pure runtime projection for `core/message.process-blocks` (#28869 Phase 8-2).
// Projects vertical top-to-bottom rendering order across the 5 turn blocks and visibility for the
// 4 non-protected blocks. `core/message.answer-body` is HOST-PROTECTED / NON-HIDEABLE (reorderable only).
import type { ShellContribution } from "../../core/ui-contracts";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { scopeLayers, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import {
  releasedBackgroundActivitySpec,
  releasedMessageProcessBlocksSpec,
} from "../ui-placements-released";
import { resolveRegionPlacements } from "../../lib/ui-placements-resolve";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

type ProcessBlock = Extract<ShellContribution, { role: "display-mode"; region: "core/message.process-blocks" }>;

export const MESSAGE_PROCESS_BLOCKS_REGION = "core/message.process-blocks" satisfies ProcessBlock["region"];

// The background-activity leaf is the unified non-user fold switch (#36137), not one of the vertical process blocks
// rendered by this projection. It is registered in the same region for governance/parity and defaults hidden; the
// Interface Layout canvas binds it in Phase 2. Keeping it out of DEFAULT_PROCESS_BLOCK_ORDER avoids rendering it as a
// turn block here.
export const MESSAGE_BACKGROUND_ACTIVITY = "core/message.background-activity" satisfies ProcessBlock["id"];
export const MESSAGE_TURN_MEMORY = "core/message.turn-memory" satisfies ProcessBlock["id"];
export const MESSAGE_THINKING_BLOCK = "core/message.thinking-block" satisfies ProcessBlock["id"];
export const MESSAGE_WORK_STEPS = "core/message.work-steps" satisfies ProcessBlock["id"];
export const MESSAGE_ANSWER_BODY = "core/message.answer-body" satisfies ProcessBlock["id"];
export const MESSAGE_TURN_SOURCES = "core/message.turn-sources" satisfies ProcessBlock["id"];
export const MESSAGE_TURN_CHANGES = "core/message.turn-changes" satisfies ProcessBlock["id"];

export const messageProcessBlocksPlacementBinding = {
  region: MESSAGE_PROCESS_BLOCKS_REGION,
  entries: {
    [MESSAGE_BACKGROUND_ACTIVITY]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [MESSAGE_TURN_MEMORY]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [MESSAGE_THINKING_BLOCK]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [MESSAGE_WORK_STEPS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [MESSAGE_ANSWER_BODY]: { defaultVisibility: "pinned" as UIPlacementVisibility, nonHideable: true },
    [MESSAGE_TURN_SOURCES]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [MESSAGE_TURN_CHANGES]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export type MessageProcessBlockID = keyof typeof messageProcessBlocksPlacementBinding.entries;

export const DEFAULT_PROCESS_BLOCK_ORDER: readonly MessageProcessBlockID[] = [
  MESSAGE_THINKING_BLOCK,
  MESSAGE_WORK_STEPS,
  MESSAGE_ANSWER_BODY,
  MESSAGE_TURN_SOURCES,
  MESSAGE_TURN_CHANGES,
];

export const RELEASED_PROCESS_BLOCK_ORDER: readonly MessageProcessBlockID[] = [
  MESSAGE_TURN_MEMORY,
  ...DEFAULT_PROCESS_BLOCK_ORDER,
];

export type TurnMemoryPlacementState = "unset" | "pinned" | "hidden";

export interface ProjectedMessageProcessBlocks {
  /** Visible blocks in vertical top-to-bottom order. `core/message.answer-body` is ALWAYS present. */
  order: readonly MessageProcessBlockID[];
  /**
   * Full resolved block order including `core/message.turn-memory` even when `turnMemoryPlacement === "unset"`.
   * Preserves order-only layout overrides chosen while the pill was hidden so turning on `assistant.memory_turn_display`
   * renders the capsule at the user's saved position instead of a hardcoded slot.
   */
  renderOrder: readonly MessageProcessBlockID[];
  showTurnMemory: boolean;
  /**
   * Explicit Interface Layout preference for `core/message.turn-memory`:
   * - `"unset"`: no explicit layout override (released/default hidden) — defer to `assistant.memory_turn_display`.
   * - `"pinned"`: user explicitly pinned the block in Interface Layout (rendered inside `order` when `memory_turn_display` is on).
   * - `"hidden"`: user explicitly hid the block via layout override (suppresses the capsule even when `memory_turn_display` is on).
   */
  turnMemoryPlacement: TurnMemoryPlacementState;
  showThinkingBlock: boolean;
  showWorkSteps: boolean;
  /** Host-protected: always true even if a stale or crafted placement marks answer-body hidden. */
  showAnswerBody: true;
  showTurnSources: boolean;
  showTurnChanges: boolean;
  /** True when thinking-block immediately precedes work-steps (both visible) so they can share one unified WorkGroup. */
  combineThinkingAndWork: boolean;
  /** True when the visible order matches the default top-to-bottom relative order. */
  isDefaultOrder: boolean;
}

function describeBlocks(
  order: readonly MessageProcessBlockID[],
  turnMemoryPlacement: TurnMemoryPlacementState = "unset",
  renderOrder: readonly MessageProcessBlockID[] = turnMemoryPlacement === "unset"
    ? [MESSAGE_TURN_MEMORY, ...order]
    : order,
): ProjectedMessageProcessBlocks {
  const thinkIdx = order.indexOf(MESSAGE_THINKING_BLOCK);
  const workIdx = order.indexOf(MESSAGE_WORK_STEPS);
  return {
    order,
    renderOrder,
    showTurnMemory: order.includes(MESSAGE_TURN_MEMORY),
    turnMemoryPlacement,
    showThinkingBlock: thinkIdx >= 0,
    showWorkSteps: workIdx >= 0,
    showAnswerBody: true,
    showTurnSources: order.includes(MESSAGE_TURN_SOURCES),
    showTurnChanges: order.includes(MESSAGE_TURN_CHANGES),
    combineThinkingAndWork: thinkIdx >= 0 && workIdx === thinkIdx + 1,
    isDefaultOrder: order === DEFAULT_PROCESS_BLOCK_ORDER,
  };
}

export const DEFAULT_MESSAGE_PROCESS_BLOCKS = describeBlocks(DEFAULT_PROCESS_BLOCK_ORDER);

const PROTECTED_PROCESS_BLOCKS: ReadonlySet<MessageProcessBlockID> = new Set([MESSAGE_ANSWER_BODY]);

function hasExplicitTurnMemoryVisibilityOverride(
  placements: PublicPlacements,
  formFactor: UIPlacementFormFactor,
): UIPlacementVisibility | undefined {
  const overrides = placements.layout?.overrides;
  if (!overrides?.length) return undefined;
  const layers = scopeLayers(webUIPlacementScope(formFactor));
  let matched: UIPlacementVisibility | undefined;
  for (const layer of layers) {
    for (const bucket of overrides) {
      if (bucket.region_id !== MESSAGE_PROCESS_BLOCKS_REGION || bucket.scope !== layer) continue;
      for (const entry of bucket.entries ?? []) {
        if (entry.id === MESSAGE_TURN_MEMORY && entry.visibility !== undefined) {
          matched = entry.visibility;
        }
      }
    }
  }
  return matched;
}

export function projectMessageProcessBlocks(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedMessageProcessBlocks {
  if (!placements) return DEFAULT_MESSAGE_PROCESS_BLOCKS;
  const resolved = resolveRegionPlacements(placements, formFactor, releasedMessageProcessBlocksSpec(), {
    protectedIds: PROTECTED_PROCESS_BLOCKS,
  });
  const explicitOverride = hasExplicitTurnMemoryVisibilityOverride(placements, formFactor);
  if (!resolved.live) {
    return explicitOverride === "hidden"
      ? describeBlocks(DEFAULT_PROCESS_BLOCK_ORDER, "hidden", DEFAULT_PROCESS_BLOCK_ORDER)
      : DEFAULT_MESSAGE_PROCESS_BLOCKS;
  }

  const turnMemoryEntry = resolved.byId.get(MESSAGE_TURN_MEMORY);
  let turnMemoryPlacement: TurnMemoryPlacementState = "unset";
  if (turnMemoryEntry && resolved.visibility[MESSAGE_TURN_MEMORY] !== "hidden") {
    turnMemoryPlacement = "pinned";
  } else if (
    (turnMemoryEntry?.source === "override" && resolved.visibility[MESSAGE_TURN_MEMORY] === "hidden")
    || explicitOverride === "hidden"
  ) {
    turnMemoryPlacement = "hidden";
  }

  const fullOrder = resolved.order;
  const order = fullOrder.filter((id) => {
    // Host-protected guard: answer-body can NEVER be hidden.
    if (id === MESSAGE_ANSWER_BODY) return true;
    return resolved.visibility[id] !== "hidden";
  });
  const renderOrder = fullOrder.filter((id) => {
    if (id === MESSAGE_ANSWER_BODY) return true;
    if (id === MESSAGE_TURN_MEMORY) return turnMemoryPlacement !== "hidden";
    return resolved.visibility[id] !== "hidden";
  });

  const isDefaultRender =
    renderOrder.length === RELEASED_PROCESS_BLOCK_ORDER.length
    && RELEASED_PROCESS_BLOCK_ORDER.every((id, index) => id === renderOrder[index]);

  return turnMemoryPlacement === "unset"
    && isDefaultRender
    && DEFAULT_PROCESS_BLOCK_ORDER.every((id, index) => id === order[index])
    && order.length === DEFAULT_PROCESS_BLOCK_ORDER.length
    ? DEFAULT_MESSAGE_PROCESS_BLOCKS
    : describeBlocks(order, turnMemoryPlacement, renderOrder);
}

/**
 * Projects the governed `core/message.background-activity` fold switch (#36137):
 * - `"hidden"` → `true` (default folded)
 * - `"pinned"` → `false` (expanded in full)
 * - absent / unsupported / older Hub → `undefined` (callers fall back to `assistant.main_background_folded`).
 */
export function projectBackgroundActivityFolded(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor = "regular",
): boolean | undefined {
  if (!placements) return undefined;
  const resolved = resolveRegionPlacements(placements, formFactor, releasedBackgroundActivitySpec());
  const entry = resolved.byId.get(MESSAGE_BACKGROUND_ACTIVITY);
  if (!entry || entry.source === "released") return undefined;
  if (entry.visibility === "hidden") return true;
  if (entry.visibility === "pinned") return false;
  return undefined;
}
