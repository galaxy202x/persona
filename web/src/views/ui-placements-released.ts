// Centralized released-default specs for Web runtime placement resolution (#28869).
// Temporarily references each region's existing constants until catalog task C lands generated constants.
// Only regions the first screen draws: a region file that imports this one shares its chunk with every region named here,
// used or not. On-demand regions (selection toolbar, Agents history, phone tab bar, sidebar conversation menu,
// sidebar hover card) each keep their own spec.
import type { UIPlacementFormFactor } from "../lib/ui-placements-projection";
import {
  releasedSpecFromDefaults,
  type ReleasedEntrySpec,
  type ReleasedRegionSpec,
} from "../lib/ui-placements-resolve";
import type { UIPlacementVisibility } from "../lib/ui-placements-wire";
import {
  COMPOSER_ACTIONS_DEFAULTS,
  COMPOSER_ACTIONS_ENTRY_IDS,
  COMPOSER_ACTIONS_REGION,
  type ComposerActionEntryID,
} from "./chat/composer-actions-placements";
import {
  COMPOSER_DRAFT_PREVIEW,
  COMPOSER_DRAFT_TOOLS,
} from "./chat/composer-draft-placements";
import {
  COMPOSER_SAVED_PROMPTS_REGION,
} from "./chat/composer-saved-prompt-placements";
import {
  COMPOSER_STATUS_BAR_REGION,
  COMPOSER_STATUS_QUOTA,
  COMPOSER_STATUS_SOURCE,
  COMPOSER_STATUS_WORKSPACE,
  type ComposerStatusBarEntryID,
} from "./chat/composer-status-bar-placements";
import {
  CONVERSATION_CHROME_REGION,
  conversationChromePlacementBinding,
  type ConversationChromeEntryID,
} from "./chat/conversation-chrome-placements";
import {
  CONVERSATION_HEADER_REGION,
  type PlacementID as ConversationHeaderEntryID,
} from "./chat/conversation-header-placements";
import {
  MESSAGE_FOOTER_DEFAULTS,
  MESSAGE_FOOTER_ENTRY_IDS,
  MESSAGE_FOOTER_REGION,
  messageMorePlacementBinding,
  type MessageFooterEntryID,
} from "./chat/message-footer-placements";
import {
  MESSAGE_BACKGROUND_ACTIVITY,
  MESSAGE_PROCESS_BLOCKS_REGION,
  RELEASED_PROCESS_BLOCK_ORDER,
  messageProcessBlocksPlacementBinding,
  type MessageProcessBlockID,
} from "./chat/message-process-blocks-placements";
import {
  CONVERSATION_ACTION_IDS,
  CONVERSATION_SECTION_IDS,
  NAV_FULLSCREEN,
  NAV_OPEN_SPLIT,
  NAV_SEARCH_CHATS,
  NAV_SIDEBAR_AGENTS_PINNED_CHIP,
  NAV_SIDEBAR_HISTORY,
  NAV_SIDEBAR_SPACES,
  NAV_SIDEBAR_USAGE,
  NAV_THEME,
  SIDEBAR_AGENTS_REGION,
  SIDEBAR_CONVERSATIONS_REGION,
  SIDEBAR_FOOTER_REGION,
  SIDEBAR_HEADER_REGION,
  sidebarAgentsPlacementBinding,
  sidebarConversationsPlacementBinding,
  sidebarHeaderPlacementBinding,
  type SidebarAgentsEntryID,
  type SidebarConversationsEntryID,
  type SidebarFooterEntryID,
  type SidebarHeaderEntryID,
} from "./sidebar-placements";

export type MessageMoreEntryID = keyof typeof messageMorePlacementBinding.entries;
export type MessageMoreMount = "desktop" | "context" | "side";

export function releasedConversationHeaderSpec(
  order: readonly ConversationHeaderEntryID[],
  visibilityOf: (id: ConversationHeaderEntryID, formFactor: UIPlacementFormFactor) => UIPlacementVisibility,
  formFactor: UIPlacementFormFactor,
): ReleasedRegionSpec<ConversationHeaderEntryID> {
  return {
    regionId: CONVERSATION_HEADER_REGION,
    countRule: "overflow",
    entries: order.map((id) => ({ id, visibility: visibilityOf(id, formFactor) })),
  };
}

export function releasedConversationChromeSpec(): ReleasedRegionSpec<ConversationChromeEntryID> {
  const entries = (Object.entries(conversationChromePlacementBinding.entries) as [
    ConversationChromeEntryID,
    { readonly defaultVisibility: UIPlacementVisibility },
  ][]).map(([id, spec]): ReleasedEntrySpec<ConversationChromeEntryID> => ({
    id,
    visibility: spec.defaultVisibility,
  }));
  return {
    regionId: CONVERSATION_CHROME_REGION,
    countRule: "none",
    entries,
  };
}

export function releasedComposerActionsSpec(): ReleasedRegionSpec<ComposerActionEntryID> {
  const looks: Partial<Record<ComposerActionEntryID, Pick<ReleasedEntrySpec, "slot" | "variant">>> = {
    "core/composer.open-attachments": { slot: "in-composer-left" },
    "core/composer.permission-mode": { slot: "in-composer-left", variant: "label" },
    "core/composer.model": { variant: "model" },
    "core/composer.context-meter": { variant: "ring" },
  };
  return {
    regionId: COMPOSER_ACTIONS_REGION,
    countRule: "overflow",
    entries: COMPOSER_ACTIONS_ENTRY_IDS.map((id) => ({
      id, visibility: COMPOSER_ACTIONS_DEFAULTS[id], slot: "in-composer-right", ...looks[id],
    })),
  };
}

export function releasedComposerStatusBarSpec(): ReleasedRegionSpec<ComposerStatusBarEntryID> {
  return {
    regionId: COMPOSER_STATUS_BAR_REGION,
    countRule: "overflow",
    entries: [
      { id: COMPOSER_STATUS_SOURCE, visibility: "hidden", slot: "bottom-bar", variant: "label" },
      { id: COMPOSER_STATUS_WORKSPACE, visibility: "pinned", slot: "in-composer-left", variant: "branch" },
      { id: COMPOSER_STATUS_QUOTA, visibility: "hidden", slot: "bottom-bar", variant: "summary" },
    ],
  };
}

export function releasedComposerDraftToolsSpec(): ReleasedRegionSpec<typeof COMPOSER_DRAFT_PREVIEW> {
  return {
    regionId: COMPOSER_DRAFT_TOOLS,
    countRule: "none",
    entries: [{ id: COMPOSER_DRAFT_PREVIEW, visibility: "hidden" }],
  };
}

export function releasedComposerTrailingSpec(): ReleasedRegionSpec<"module/voice/call"> {
  return {
    regionId: "core/composer.trailing-actions",
    countRule: "overflow",
    entries: [{ id: "module/voice/call", visibility: "pinned" }],
  };
}

export function releasedComposerSavedPromptsSpec(): ReleasedRegionSpec<string> {
  return {
    regionId: COMPOSER_SAVED_PROMPTS_REGION,
    countRule: "truncate",
    entries: [],
    allowDynamicIds: true,
  };
}

export function releasedMessageFooterSpec(): ReleasedRegionSpec<MessageFooterEntryID> {
  return releasedSpecFromDefaults(
    MESSAGE_FOOTER_REGION,
    "overflow",
    MESSAGE_FOOTER_ENTRY_IDS,
    MESSAGE_FOOTER_DEFAULTS,
  );
}

function messageMoreReleasedVisibility(id: MessageMoreEntryID, mount: MessageMoreMount): UIPlacementVisibility {
  switch (id) {
    case "core/message.send-to-parent": return mount === "desktop" ? "pinned" : "more";
    case "core/message.promote-side-question": return mount === "desktop" ? "pinned" : "hidden";
    case "core/message.pick-for-forward": return mount === "context" ? "more" : "hidden";
    case "core/message.read-side-threads":
    case "core/message.publish-review": return "more";
  }
}

export function releasedMessageMoreSpec(mount: MessageMoreMount): ReleasedRegionSpec<MessageMoreEntryID> {
  const ids = Object.keys(messageMorePlacementBinding.entries) as readonly MessageMoreEntryID[];
  return {
    regionId: messageMorePlacementBinding.region,
    mount,
    countRule: "none",
    entries: ids.map((id) => ({ id, visibility: messageMoreReleasedVisibility(id, mount) })),
  };
}

export function releasedMessageProcessBlocksSpec(): ReleasedRegionSpec<MessageProcessBlockID> {
  return {
    regionId: MESSAGE_PROCESS_BLOCKS_REGION,
    countRule: "none",
    entries: RELEASED_PROCESS_BLOCK_ORDER.map((id) => ({
      id,
      visibility: messageProcessBlocksPlacementBinding.entries[id].defaultVisibility,
    })),
  };
}

export function releasedBackgroundActivitySpec(): ReleasedRegionSpec<typeof MESSAGE_BACKGROUND_ACTIVITY> {
  return {
    regionId: MESSAGE_PROCESS_BLOCKS_REGION,
    countRule: "none",
    entries: [{
      id: MESSAGE_BACKGROUND_ACTIVITY,
      visibility: messageProcessBlocksPlacementBinding.entries[MESSAGE_BACKGROUND_ACTIVITY].defaultVisibility,
    }],
  };
}
export function releasedSidebarHeaderSpec(): ReleasedRegionSpec<SidebarHeaderEntryID> {
  return {
    regionId: SIDEBAR_HEADER_REGION,
    countRule: "overflow",
    entries: [
      { id: NAV_SEARCH_CHATS, visibility: sidebarHeaderPlacementBinding.entries[NAV_SEARCH_CHATS].defaultVisibility, variant: "icon" },
      { id: NAV_OPEN_SPLIT, visibility: sidebarHeaderPlacementBinding.entries[NAV_OPEN_SPLIT].defaultVisibility, variant: "icon" },
      { id: NAV_THEME, visibility: sidebarHeaderPlacementBinding.entries[NAV_THEME].defaultVisibility, variant: "icon" },
      { id: NAV_FULLSCREEN, visibility: sidebarHeaderPlacementBinding.entries[NAV_FULLSCREEN].defaultVisibility, variant: "icon" },
    ],
  };
}

export function releasedSidebarConversationsSpec(): ReleasedRegionSpec<SidebarConversationsEntryID> {
  const entries = (Object.entries(sidebarConversationsPlacementBinding.entries) as [
    SidebarConversationsEntryID,
    { readonly defaultVisibility: UIPlacementVisibility },
  ][]).map(([id, spec]): ReleasedEntrySpec<SidebarConversationsEntryID> => ({
    id,
    visibility: spec.defaultVisibility,
  }));
  return {
    regionId: SIDEBAR_CONVERSATIONS_REGION,
    countRule: "content",
    entries,
    orderGroups: [CONVERSATION_ACTION_IDS, CONVERSATION_SECTION_IDS],
  };
}

export function releasedSidebarAgentsSpec(): ReleasedRegionSpec<SidebarAgentsEntryID> {
  // Web shows archives and mark-all-seen without anyone accepting them, unlike the recommendation. The pinned chip, the
  // history (#44011) and the snoozed Agents (#44352) start hidden.
  const ids = Object.keys(sidebarAgentsPlacementBinding.entries) as readonly SidebarAgentsEntryID[];
  const hidden = new Set<SidebarAgentsEntryID>([NAV_SIDEBAR_AGENTS_PINNED_CHIP, NAV_SIDEBAR_HISTORY, "core/navigation.sidebar-agents-snoozed"]);
  return {
    regionId: SIDEBAR_AGENTS_REGION,
    countRule: "none",
    entries: ids.map((id) => ({ id, visibility: hidden.has(id) ? "hidden" : "pinned" })),
  };
}

export function releasedSidebarFooterSpec(): ReleasedRegionSpec<SidebarFooterEntryID> {
  return {
    regionId: SIDEBAR_FOOTER_REGION,
    countRule: "none",
    entries: [
      { id: NAV_SIDEBAR_SPACES, visibility: "pinned", variant: "icon-label" },
      { id: NAV_SIDEBAR_USAGE, visibility: "pinned", variant: "summary" },
    ],
  };
}
