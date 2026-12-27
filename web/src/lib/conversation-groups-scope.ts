// A menu, editor or drag belongs to the manager, login, profile and list that opened it.
import { credentialOwner, getToken, onCredentialChange } from "./api";
import { resolveSidebarPinnedConversations } from "./assistant-conversation-pins";
import { isBackgroundSupervisor } from "./background-supervisor";
import { clearGroupPreview, conversationGroups, groupPreview, groupsSupported, sameGroupProfile, sameGroups } from "./conversation-groups";
import { autoOrigin, type TaskChatFallback } from "./conversation-origin-reads";
import { uuid } from "./format";
import { onDefaultManager, onManagerChoice, shownManager } from "./manager-choice";
import { liveAssistantProfile } from "./store";
import type { AssistantInfo, ConversationGroup, Session } from "./types";

export interface GroupWriteScope {
  readonly manager: string;
  readonly owner: string;
  readonly token: string;
  readonly generation: number;
}
export interface GroupWriteContext {
  readonly scope: GroupWriteScope;
  readonly profile: AssistantInfo;
  readonly settingsRevision?: string;
  readonly expected: readonly ConversationGroup[];
  readonly opId: string;
}
let generation = 0;
function retire() {
  generation++;
  clearGroupPreview();
}
onCredentialChange(retire);
onManagerChoice(retire);
onDefaultManager(retire);

export function scopeCurrent(scope: GroupWriteScope): boolean {
  return scope.owner === credentialOwner() && scope.generation === generation
    && scope.token === getToken() && scope.manager === shownManager();
}

/** The displayed profile has to belong to this login and manager, not an offline copy or an unresolved default. */
export function groupProfileCurrent(profile: AssistantInfo | null | undefined): profile is AssistantInfo {
  return !!profile && groupsSupported(profile) && profile.manager === shownManager() && liveAssistantProfile(credentialOwner()) === profile;
}

/** Why the groups cannot be changed at this moment, for the menu and the drag to say:
 *  `saving` the last change is still on its way; `loading` this page has no profile of its own login and assistant yet (a
 *  saved copy, or the list of assistants not read); `changed` the groups or the login moved on since the gesture began;
 *  `task` a scheduled task's chat is in no group; `pinned` a pinned chat stays under Pinned until unpinned (#39427). */
export type GroupHold = "saving" | "loading" | "changed" | "task" | "pinned";

export function groupHold(profile: AssistantInfo | null | undefined): GroupHold | undefined {
  if (!groupProfileCurrent(profile)) return "loading";
  if (groupPreview(profile).profile) return "saving";
}

export const groupScope = (): GroupWriteScope => ({ manager: shownManager(), owner: credentialOwner(), token: getToken(), generation });

/** Check again immediately before dispatch (including a lazy import or a retry). Previews never enter this comparison. */
export function groupWriteCurrent({ scope, profile, settingsRevision, expected }: GroupWriteContext): boolean {
  const current = liveAssistantProfile(scope.owner);
  return scopeCurrent(scope) && groupProfileCurrent(current) && sameGroupProfile(profile, current)
    && settingsRevision === current.settings_revision && sameGroups(conversationGroups(current), expected);
}

export const sameGroupChat = (
  a: Pick<Session, "session_id" | "machine_id">,
  b: Pick<Session, "session_id" | "machine_id">,
  profile: Pick<AssistantInfo, "machine_id"> | null | undefined,
) => a.session_id === b.session_id
  && (a.machine_id?.trim() || profile?.machine_id?.trim() || "") === (b.machine_id?.trim() || profile?.machine_id?.trim() || "");

export interface SidebarGroupHoldOptions {
  /** Older-hub scheduled-task fallback when `Session.origin` is absent (#25038). */
  taskChats?: TaskChatFallback;
  /** Whether the sidebar Pinned section is currently displayed; hidden sections let pinned chats join groups. Defaults to true. */
  showPinnedSection?: boolean;
  /** Whether this sidebar uses the derived Mine/Tasks/Continuations split (directions stay in Mine; non-leaders must stay in Mine). */
  derived?: boolean;
  /** Pre-resolved displayed pinned rows for the exact rendered `profile` snapshot (never reused during live-profile rebind). */
  displayedPins?: readonly Pick<Session, "session_id" | "machine_id">[];
}

/** Single source of truth for why a chat stays outside every sidebar tag group (`task` or `pinned`).
 *  Scheduled task chats stay out of groups unless `profile.recent_task_chats` is on (DESIGN_SYSTEM.md),
 *  and task hold takes precedence over pinned hold when both apply. */
export function structuralGroupHold(
  chat: Session,
  profile: AssistantInfo | null | undefined,
  options?: Omit<SidebarGroupHoldOptions, "derived"> & { checkTaskHold?: boolean },
): GroupHold | undefined {
  if (
    options?.checkTaskHold !== false
    && !profile?.recent_task_chats
    && autoOrigin(chat, profile?.background_supervisor, options?.taskChats) === "task"
  ) {
    return "task";
  }
  if (options?.showPinnedSection !== false && profile) {
    const pins = options?.displayedPins ?? resolveSidebarPinnedConversations({
      pins: profile.pinned_conversations,
      main: profile.main,
      backgroundSupervisor: profile.background_supervisor,
      leaders: (profile.leaders ?? []).filter((id) => id !== profile.main && !isBackgroundSupervisor(profile, id)),
      conversations: profile.conversations.some((c) => sameGroupChat(c, chat, profile))
        ? profile.conversations
        : [...profile.conversations, chat],
      orthogonal: Boolean(profile.conversation_pins_orthogonal),
    });
    if (pins.some((p) => sameGroupChat(p, chat, profile))) return "pinned";
  }
  return undefined;
}

/** Only a confirmed post-write read may bind a successor (another editor change or Undo) to the original scope. */
export function captureGroupWrite(
  profile: AssistantInfo | null | undefined,
  expected: readonly ConversationGroup[],
  scope: GroupWriteScope = groupScope(),
): GroupWriteContext | undefined {
  if (!profile || groupPreview(profile).profile) return;
  const action = { scope, profile, expected: expected.map(({ tag, color }) => ({ tag, color })), settingsRevision: profile.settings_revision, opId: uuid() };
  if (groupWriteCurrent(action)) return action;
}
