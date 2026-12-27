// Pure projection for `core/message.footer` (#28869 Phase 3-a2).
// Aligns strictly with server/internal/assistant/uiplacements/uiplacementshttp/recommendation.go.
// Falls back to legacy behavior when no snapshot is available or the region has not been adopted yet.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import { releasedMessageFooterSpec, releasedMessageMoreSpec, type MessageMoreMount } from "../../lib/ui-placements-released";
import { resolveRegionPlacements } from "../../lib/ui-placements-resolve";
import type { MessageActionID, MessageActionRegion } from "../shell/chat/message-action-model";
import { uIPlacementRegionID, type UIPlacementVisibility } from "../../lib/ui-placements-wire";

export type TurnUsageVariant = "summary" | "compact";

export function normalizeTurnUsageVariant(variant?: string): TurnUsageVariant {
  return variant === "compact" ? "compact" : "summary";
}

export const MESSAGE_FOOTER_REGION = uIPlacementRegionID("core/message.footer" satisfies MessageActionRegion);
export const MESSAGE_TURN_USAGE: MessageFooterEntryID = "core/message.turn-usage";

export type MessageFooterEntryID = MessageActionID<"core/message.footer">;

// Declaration order is the shipped order for entries the hub has not adopted.
export const MESSAGE_FOOTER_DEFAULTS: Readonly<Record<MessageFooterEntryID, UIPlacementVisibility>> = {
  "core/message.copy": "pinned",
  "core/message.fork": "pinned",
  "core/message.quote": "pinned",
  "core/message.translate": "pinned",
  "core/message.turn-usage": "pinned",
  "core/message.pin": "more",
  "core/message.forward": "more",
  "core/message.share-image": "more",
  "core/message.star": "more",
  "core/message.save-as-prompt": "more",
  "core/message.edit": "pinned",
  "core/message.select-text": "more",
  "core/message.scroll-to-top": "pinned",
  "core/message.use-as-context": "more",
  "core/message.rewind-conversation": "more",
  "core/message.rewind-code": "more",
  "core/message.rewind-fork": "hidden",
  "core/message.add-to-outline": "hidden",
  "core/message.react": "hidden",
  "core/message.delete": "more",
};

export const MESSAGE_FOOTER_ENTRY_IDS = Object.keys(MESSAGE_FOOTER_DEFAULTS) as readonly MessageFooterEntryID[];

export const messageFooterPlacementBinding = {
  region: "core/message.footer" satisfies MessageActionRegion,
  entries: MESSAGE_FOOTER_DEFAULTS,
} as const;

// The recommendation is opt-in. Before adoption, these five released actions keep
// their existing menu and inline locations independently of footer adoption.
export const messageMorePlacementBinding = {
  region: "core/message.more" satisfies MessageActionRegion,
  entries: {
    "core/message.read-side-threads": "hidden",
    "core/message.send-to-parent": "hidden",
    "core/message.promote-side-question": "hidden",
    "core/message.publish-review": "hidden",
    "core/message.pick-for-forward": "hidden",
  } satisfies Record<MessageActionID<"core/message.more">, UIPlacementVisibility>,
} as const;

type MessageMoreID = keyof typeof messageMorePlacementBinding.entries;

// A user choice applies on every menu surface. Without a choice, only show
// the released locations (including the desktop side-chat shortcuts).
export function messageMoreVisibility(
  placements: ResolvedMessageFooterPlacements | undefined,
  id: MessageMoreID,
  surface: MessageMoreMount,
): UIPlacementVisibility {
  const mounted = placements?.overflowByMount?.[surface]?.get(id);
  if (mounted) return mounted;
  const choice = placements?.overflow.get(id);
  if (choice) return choice;
  switch (id) {
    case "core/message.send-to-parent": return surface === "desktop" ? "pinned" : "more";
    case "core/message.promote-side-question": return surface === "desktop" ? "pinned" : "hidden";
    case "core/message.pick-for-forward": return surface === "context" ? "more" : "hidden";
    case "core/message.read-side-threads":
    case "core/message.publish-review": return "more";
    default: return "hidden";
  }
}

export interface ResolvedMessageFooterPlacements {
  /** True when `core/message.footer` has live adopted Web placements; false preserves legacy defaults 1:1. */
  live: boolean;
  overflow: ReadonlyMap<MessageMoreID, UIPlacementVisibility>;
  /** Mount-resolved visibilities for `core/message.more` (populated from shared resolver). */
  overflowByMount?: Readonly<Record<MessageMoreMount, ReadonlyMap<MessageMoreID, UIPlacementVisibility>>>;
  /** Entry IDs explicitly adopted in the projected Web bucket (absent entries keep bundled pre-Phase-4 defaults). */
  adopted: ReadonlySet<MessageFooterEntryID>;
  visibility: Readonly<Record<MessageFooterEntryID, UIPlacementVisibility>>;
  order: readonly MessageFooterEntryID[];
  pinned: readonly MessageFooterEntryID[];
  more: readonly MessageFooterEntryID[];
  turnUsageVariant: TurnUsageVariant;
}

const EMPTY_ADOPTED: ReadonlySet<MessageFooterEntryID> = new Set();

const BUNDLED_FALLBACK: ResolvedMessageFooterPlacements = {
  live: false,
  overflow: new Map(),
  adopted: EMPTY_ADOPTED,
  visibility: MESSAGE_FOOTER_DEFAULTS,
  order: MESSAGE_FOOTER_ENTRY_IDS,
  pinned: MESSAGE_FOOTER_ENTRY_IDS.filter((id) => MESSAGE_FOOTER_DEFAULTS[id] === "pinned"),
  more: MESSAGE_FOOTER_ENTRY_IDS.filter((id) => MESSAGE_FOOTER_DEFAULTS[id] === "more"),
  turnUsageVariant: "summary",
};

const MESSAGE_MORE_MOUNTS: readonly MessageMoreMount[] = ["desktop", "context", "side"];

/** Resolve `core/message.footer` for the active Web form factor (`web:regular` / `web:compact`). */
export function resolveMessageFooterPlacements(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ResolvedMessageFooterPlacements {
  if (!placements) return BUNDLED_FALLBACK;

  const overflow = new Map<MessageMoreID, UIPlacementVisibility>();
  const overflowByMount = {} as Record<MessageMoreMount, Map<MessageMoreID, UIPlacementVisibility>>;
  for (const mount of MESSAGE_MORE_MOUNTS) {
    const resolvedMore = resolveRegionPlacements(placements, formFactor, releasedMessageMoreSpec(mount));
    const mountMap = new Map<MessageMoreID, UIPlacementVisibility>();
    for (const entry of resolvedMore.entries) {
      mountMap.set(entry.id, resolvedMore.visibility[entry.id]);
      if (entry.source !== "released" && !overflow.has(entry.id)) {
        overflow.set(entry.id, resolvedMore.visibility[entry.id]);
      }
    }
    overflowByMount[mount] = mountMap;
  }

  const resolved = resolveRegionPlacements(placements, formFactor, releasedMessageFooterSpec());
  if (!resolved.live) {
    return overflow.size || resolved.fromServerResolved
      ? { ...BUNDLED_FALLBACK, overflow, overflowByMount }
      : { ...BUNDLED_FALLBACK, overflowByMount };
  }

  const limit = resolved.limit !== undefined && resolved.limit >= 0 ? resolved.limit : undefined;
  let visibility: Readonly<Record<MessageFooterEntryID, UIPlacementVisibility>> = resolved.visibility;
  let pinned: readonly MessageFooterEntryID[] = resolved.pinned;
  let more: readonly MessageFooterEntryID[] = resolved.more;

  if (limit !== undefined && resolved.countRule === "overflow") {
    // ReplyBar renders TurnUsage as a readout only when pinned (never in More),
    // so it neither spills to more nor spends a numeric limit slot.
    const nextVisibility = {} as Record<MessageFooterEntryID, UIPlacementVisibility>;
    const nextPinned: MessageFooterEntryID[] = [];
    const spilled: MessageFooterEntryID[] = [];
    const explicitMore: MessageFooterEntryID[] = [];
    let kept = 0;
    for (const entry of resolved.entries) {
      const vis = entry.visibility;
      if (entry.id === MESSAGE_TURN_USAGE) {
        nextVisibility[entry.id] = vis;
        if (vis === "pinned") nextPinned.push(entry.id);
        else if (vis === "more") explicitMore.push(entry.id);
        continue;
      }
      if (vis === "pinned") {
        if (kept < limit) {
          nextVisibility[entry.id] = "pinned";
          nextPinned.push(entry.id);
          kept++;
        } else {
          nextVisibility[entry.id] = "more";
          spilled.push(entry.id);
        }
      } else if (vis === "more") {
        nextVisibility[entry.id] = "more";
        explicitMore.push(entry.id);
      } else {
        nextVisibility[entry.id] = "hidden";
      }
    }
    visibility = nextVisibility;
    pinned = nextPinned;
    more = [...spilled, ...explicitMore];
  }

  return {
    live: true,
    overflow,
    overflowByMount,
    adopted: resolved.adopted,
    visibility,
    order: resolved.order,
    pinned,
    more,
    turnUsageVariant: normalizeTurnUsageVariant(resolved.byId.get(MESSAGE_TURN_USAGE)?.variant),
  };
}
