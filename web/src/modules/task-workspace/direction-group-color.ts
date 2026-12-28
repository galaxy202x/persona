// Maps Task Workspace directions (= conversation IDs) to their sidebar color group (`conversation_groups`)
// using the same precedence as `groupConversations` and server `convtags.GroupOf` (first matching group wins).
// Colors stay strictly on `--hue-*` theme tokens and `tagGroupCapsuleStyle` so light/dark contrast holds.
import type { CSSProperties } from "react";
import { conversationGroups, withPendingTags, type GroupPreview } from "../../lib/conversation-groups";
import { hue, tagGroupCapsuleStyle } from "../../lib/extension-ui-colors";
import { sameManager } from "../../lib/manager-choice";
import type { AssistantInfo, ConversationGroupColor } from "../../lib/types";

export interface DirectionGroupMeta {
  tag: string;
  color: ConversationGroupColor;
}

type AssistantGroupSource = Pick<
  AssistantInfo,
  "manager" | "conversation_groups" | "conversation_tag_filters" | "conversation_groups_conditional" | "conversations"
>;

const EMPTY_MAP: ReadonlyMap<string, DirectionGroupMeta> = new Map();

export function buildDirectionGroupMap(
  assistant: AssistantGroupSource | null | undefined,
  manager?: string,
  preview?: Pick<GroupPreview, "groups" | "tags">,
): ReadonlyMap<string, DirectionGroupMeta> {
  if (!assistant || !sameManager(assistant.manager, manager)) return EMPTY_MAP;
  const groups = preview?.groups ?? conversationGroups(assistant);
  if (groups.length === 0) return EMPTY_MAP;

  const baseConversations = assistant.conversations ?? [];
  const conversations =
    preview?.tags && preview.tags.size > 0
      ? withPendingTags(baseConversations, preview.tags)
      : baseConversations;

  const map = new Map<string, DirectionGroupMeta>();
  for (const conv of conversations) {
    const id = conv.session_id?.trim();
    const tags = conv.tags;
    if (!id || !tags?.length) continue;
    const matched = groups.find((group) => tags.includes(group.tag));
    if (matched) {
      map.set(id, { tag: matched.tag, color: matched.color });
    }
  }
  return map.size > 0 ? map : EMPTY_MAP;
}

/** Semantic color dot style backed by `--hue-<color>` theme tokens. */
export function directionGroupDotStyle(color: ConversationGroupColor): CSSProperties {
  return { background: hue(color) };
}

/** Semantic group capsule fill matching sidebar tag groups (18% `--hue-<color>` wash under `--ink` text). */
export function directionGroupCapsuleStyle(color: ConversationGroupColor): CSSProperties {
  return tagGroupCapsuleStyle(color);
}

/** Exposes `--tw-group-hue` CSS custom property for subtle tinted surfaces without hardcoded color literals. */
export function directionGroupHueVar(color: ConversationGroupColor): CSSProperties {
  return { "--tw-group-hue": hue(color) } as CSSProperties;
}
