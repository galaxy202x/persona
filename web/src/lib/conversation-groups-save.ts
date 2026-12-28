// All three sidebar group writes compare the action's exact list. Previews are for display only; the
// profile returned here is the fresh body that confirmed the result, never an optimistic copy or a receipt.
import { t } from "../i18n";
import { toast } from "../ui/atoms";
import { ApiError, enc, errorText } from "./api";
import { isConversationPinned } from "./assistant-conversation-pins";
import { setConversationPinned } from "./assistant-conversation-pin-actions";
import { isBackgroundSupervisor } from "./background-supervisor";
import { availableConversation } from "./conversation-deleted";
import { conversationGroups, groupPreview, groupsSupported, nextGroupColor, previewGroupWrite, sameGroups, sameTags, type GroupTagChange } from "./conversation-groups";
import { movedTags, parseDropTarget, type SidebarDropTarget } from "./conversation-group-actions";
import { groupHoldText } from "./conversation-group-hold";
import { captureGroupWrite, groupHold, groupWriteCurrent, sameGroupChat, scopeCurrent, structuralGroupHold, type GroupHold, type GroupWriteContext, type GroupWriteScope, type SidebarGroupHoldOptions } from "./conversation-groups-scope";
import { autoOrigin, isAside, isContinuation } from "./conversation-origin-reads";
import { MANAGER_HEADER, sameManager } from "./manager-choice";
import { isNetworkFailure } from "./network-failure";
import { apiOp } from "./ops";
import { liveAssistantProfile, refreshAssistant } from "./store";
import type { AssistantInfo, ConversationGroup, ConversationGroupColor, Session } from "./types";

const submitted = new WeakSet<GroupWriteContext>();
type Mutation = {
  path: string;
  method: "PUT" | "POST";
  body: Record<string, unknown>;
  groups: readonly ConversationGroup[];
  /** A replacement, creation or rename must materialize the saved list, not just its filter projection. */
  savesList?: boolean;
  rows?: GroupTagChange[];
  unpinnedIds?: string[];
  matches?: (profile: AssistantInfo) => boolean;
};

/** Delivery and retryability are different: a manager can answer that delivery is unknown without inviting a retry. */
function unknownDelivery(error: unknown): boolean {
  if (error instanceof ApiError) return error.status !== 409 && error.body.delivered === "unknown";
  return isNetworkFailure(error);
}

/** A change that is not sent says why: a drop or a menu choice that does nothing reads as broken. */
export function sayGroupHold(hold: GroupHold) {
  toast(groupHoldText(hold), "info");
}

async function write(action: GroupWriteContext, mutation: Mutation): Promise<AssistantInfo | undefined> {
  if (submitted.has(action)) return;
  if (!groupWriteCurrent(action) || groupPreview(action.profile).profile) {
    sayGroupHold(groupHold(liveAssistantProfile(action.scope.owner)) ?? "changed");
    return;
  }
  submitted.add(action);
  const { scope, expected } = action;
  const { path, method, body, groups, rows = [] } = mutation;
  const listChanged = !sameGroups(expected, groups);
  const unpinnedIds = mutation.unpinnedIds ?? [];
  const changeExpected = listChanged || (mutation.savesList && !Array.isArray(action.profile.conversation_groups))
    || unpinnedIds.length > 0
    || rows.some(({ id, tags }) => !sameTags(action.profile.conversations.find(c => c.session_id === id)?.tags, tags));
  const clear = previewGroupWrite(action.profile, listChanged ? groups.map(g => ({ ...g })) : undefined, rows, unpinnedIds);
  try {
    if (!groupWriteCurrent(action)) return;
    let mayHaveCommitted = false;
    let failure: unknown;
    try {
      const answer = await apiOp<{ ok?: boolean; changed?: boolean; state?: string; delivered?: string }>(path, {
        opId: action.opId, method, json: { ...body, expected_conversation_groups: expected },
        token: scope.token, tokenOwner: scope.owner, headers: { [MANAGER_HEADER]: scope.manager },
        isAuthContextCurrent: () => groupWriteCurrent(action),
      });
      // A 202 receipt is inconclusive. Only the fresh, matching profile below can confirm it.
      mayHaveCommitted = answer?.state === "pending" || answer?.state === "unknown" || answer?.delivered === "unknown"
        || (answer?.ok === true && typeof answer.changed === "boolean" && (!changeExpected || answer.changed));
    } catch (error) {
      failure = error;
      mayHaveCommitted = unknownDelivery(error);
    }
    if (!scopeCurrent(scope)) return;
    // Even a refusal refreshes the display. Only an acknowledged write or an uncertain delivery can be confirmed.
    let confirmed: AssistantInfo | undefined;
    try {
      await refreshAssistant({ reconcile: {
        manager: scope.manager, current: () => scopeCurrent(scope),
        accept(profile) { confirmed = profile; },
      } });
    } catch { /* An unavailable read cannot authorize success or Undo. */ }
    if (!scopeCurrent(scope)) return;
    let profile = confirmed;
    const matchesCore = (p: AssistantInfo | undefined): p is AssistantInfo =>
      !!p && liveAssistantProfile(scope.owner) === p && groupsSupported(p)
      && (!mutation.savesList || Array.isArray(p.conversation_groups)) && sameGroups(conversationGroups(p), groups)
      && rows.every(({ id, tags }) => {
        const row = p.conversations.find(c => c.session_id === id);
        return !!row && sameTags(row.tags, tags);
      }) && (!mutation.matches || mutation.matches(p));
    const pinsRemoved = (p: AssistantInfo) => unpinnedIds.every(id => !isConversationPinned(p, id));
    if (mayHaveCommitted && matchesCore(profile)) {
      if (unpinnedIds.length === 0 || pinsRemoved(profile)) return profile;
      // Rolling upgrade: an older hub can advertise conversation_groups_conditional before atomic unpin-on-move.
      // Re-read once in case the first refresh returned a stale pin projection; if still pinned on a pin-capable
      // hub, issue a follow-up unpin so the chat converges into the target group rather than snapping back to Pinned.
      let rechecked: AssistantInfo | undefined;
      try {
        await refreshAssistant({ reconcile: {
          manager: scope.manager, current: () => scopeCurrent(scope),
          accept(next) { rechecked = next; },
        } });
      } catch { /* Handled below. */ }
      if (!scopeCurrent(scope)) return;
      if (matchesCore(rechecked) && pinsRemoved(rechecked)) return rechecked;
      profile = rechecked ?? profile;
      if (matchesCore(profile) && profile.conversation_pins_supported) {
        let allUnpinned = true;
        for (const id of unpinnedIds) {
          if (!isConversationPinned(profile, id)) continue;
          const row = profile.conversations.find(c => c.session_id === id);
          if (!row) { allUnpinned = false; break; }
          try {
            await setConversationPinned(row, false);
          } catch {
            allUnpinned = false;
            break;
          }
        }
        if (!scopeCurrent(scope)) return;
        let finalProfile: AssistantInfo | undefined;
        try {
          await refreshAssistant({ reconcile: {
            manager: scope.manager, current: () => scopeCurrent(scope),
            accept(next) { finalProfile = next; },
          } });
        } catch { /* Handled below. */ }
        if (!scopeCurrent(scope)) return;
        if (allUnpinned && matchesCore(finalProfile) && pinsRemoved(finalProfile)) return finalProfile;
      }
    }
    toast(failure && !mayHaveCommitted
      ? t(path.endsWith("/group") ? "conversation-groups.move_failed" : "conversation-groups.save_failed", { error: errorText(failure) })
      : t("conversation-groups.unconfirmed"), "error");
  } finally {
    clear();
  }
}

export function moveToGroup(action: GroupWriteContext, chat: Pick<Session, "session_id" | "tags">, group: string, color?: ConversationGroupColor) {
  const groups = action.expected;
  const created = !!group && !groups.some(g => g.tag === group);
  const chosen = color ?? nextGroupColor(groups);
  const wasPinned = !!group && isConversationPinned(action.profile, chat.session_id);
  return write(action, {
    path: `/assistant/conversations/${enc(chat.session_id)}/group`, method: "PUT", body: created ? { group, color: chosen } : { group },
    savesList: created, groups: created ? [...groups, { tag: group, color: chosen }] : groups,
    rows: [{ id: chat.session_id, tags: movedTags(chat.tags, groups, group) }],
    unpinnedIds: wasPinned ? [chat.session_id] : undefined,
  });
}

export interface MenuGroupState {
  profile: AssistantInfo | null;
  groups: readonly ConversationGroup[];
  chats: readonly Session[];
  /** Optional render-snapshot structural-hold hook; never evaluated on live-profile rebind (`liveProfile !== profile`). */
  inNoGroup?: (s: Session) => GroupHold | undefined;
  /** Layout-scoped options used to re-evaluate structural holds directly against `liveProfile` on rebind. */
  holdOptions?: SidebarGroupHoldOptions;
}

/** Resolves a sidebar row-menu group choice right before dispatch (after a lazy import or background revision bump):
 *  reuses `action` while still current, or safely rebinds within the same press-bound scope to the latest live profile
 *  and group list — rejecting stale scopes, offline/saving holds, live structural holds, removed/ungroupable chats, and
 *  deleted or renamed target groups. */
export function resolveMenuGroupAction(
  action: GroupWriteContext,
  chat: Session,
  read: () => MenuGroupState,
  requiredTag?: string,
): { context: GroupWriteContext; chat: Session } | { hold: GroupHold } {
  const { scope } = action;
  if (!scopeCurrent(scope)) return { hold: "changed" };
  const now = read();
  const liveProfile = liveAssistantProfile(scope.owner);
  const profile = liveProfile ?? now.profile;
  const hold = groupHold(profile);
  if (hold) return { hold };
  if (!profile) return { hold: "loading" };

  const storeAhead = liveProfile !== null && liveProfile !== now.profile;
  let liveChat = now.chats.find((c) => sameGroupChat(c, chat, now.profile));
  let target: Session = liveChat ?? chat;
  if (storeAhead) {
    const freshRow = liveProfile.conversations.find((c) => sameGroupChat(c, chat, liveProfile));
    const listedBefore = Boolean(now.profile?.conversations.some((c) => sameGroupChat(c, chat, now.profile)));
    const candidate = freshRow ?? (!listedBefore && liveProfile.conversations === now.profile?.conversations ? liveChat : undefined);
    const isLeader = Boolean(liveProfile.leaders?.includes(candidate?.session_id ?? ""));
    const derivedNonMine = Boolean(
      now.holdOptions?.derived
      && candidate
      && ((!isLeader && autoOrigin(candidate, liveProfile.background_supervisor, now.holdOptions.taskChats) !== undefined)
        || isContinuation(candidate)),
    );
    if (
      !candidate
      || !availableConversation(candidate)
      || candidate.assistant === false
      || candidate.archived
      || candidate.listed_in_agents
      || candidate.unlisted
      || candidate.space
      || candidate.agent_introduced
      || candidate.is_subagent
      || (candidate.manager && liveProfile.manager && !sameManager(candidate.manager, liveProfile.manager))
      || isAside(candidate)
      || candidate.session_id === liveProfile.main
      || isBackgroundSupervisor(liveProfile, candidate.session_id)
      || (!liveProfile.conversation_pins_orthogonal && isLeader)
      || derivedNonMine
    ) {
      return { hold: "changed" };
    }
    target = candidate;
    liveChat = liveChat ? candidate : undefined;
  }

  // On live-profile rebind (`storeAhead`), never evaluate stale `now.inNoGroup` or stale `displayedPins` closures
  // captured at menu render; re-evaluate structural holds (`task` / `pinned`) directly against `liveProfile`.
  const liveHoldOptions = {
    taskChats: now.holdOptions?.taskChats,
    showPinnedSection: now.holdOptions?.showPinnedSection,
    checkTaskHold: !now.holdOptions?.derived,
    ...(storeAhead ? {} : { displayedPins: now.holdOptions?.displayedPins }),
  };
  const structuralHold = storeAhead
    ? structuralGroupHold(target, profile, liveHoldOptions)
    : (now.inNoGroup?.(target) ?? structuralGroupHold(target, profile, liveHoldOptions));
  if (structuralHold) return { hold: structuralHold };
  if (!liveChat) return { hold: "changed" };

  const currentGroups = storeAhead ? conversationGroups(profile) : now.groups;
  const currentContext = groupWriteCurrent(action)
    ? action
    : captureGroupWrite(profile, currentGroups, scope);
  if (!currentContext) return { hold: groupHold(profile) ?? "changed" };
  if (requiredTag && !currentContext.expected.some((g) => g.tag === requiredTag)) return { hold: "changed" };
  return { context: currentContext, chat: liveChat };
}

export function moveChatFromMenu(
  action: GroupWriteContext,
  chat: Session,
  tag: string,
  read?: () => MenuGroupState,
): Promise<AssistantInfo | undefined> {
  if (!read) return moveToGroup(action, chat, tag);
  const resolved = resolveMenuGroupAction(action, chat, read, tag || undefined);
  if ("hold" in resolved) {
    sayGroupHold(resolved.hold);
    return Promise.resolve(undefined);
  }
  return moveToGroup(resolved.context, resolved.chat, tag);
}

/** A chat dropped on a structured sidebar target (`pinned`, `recent`, or a custom `group` tag).
 *  As a menu's choice does, it writes against the groups the page holds at that moment: a profile read again during
 *  the drag is no reason to refuse. `scope` is the press's, so a change of login or assistant on the way ends it, and
 *  `write` compares once more before sending. */
export function dropChat(
  read: () => { profile: AssistantInfo | null; groups: readonly ConversationGroup[]; chats: readonly Session[] },
  scope: GroupWriteScope, id: string, rawTarget: string | SidebarDropTarget,
) {
  const target = typeof rawTarget === "string" ? parseDropTarget(rawTarget) : rawTarget;
  const { profile, groups, chats } = read();
  const chat = chats.find(c => c.session_id === id);
  if (target.kind === "pinned") {
    if (!chat || !profile || !scopeCurrent(scope)) return sayGroupHold(scopeCurrent(scope) && groupHold(profile) || "changed");
    if (isConversationPinned(profile, chat.session_id)) return;
    return setConversationPinned(chat, true).catch((error) => {
      toast(t("conversation-groups.move_failed", { error: errorText(error) }), "error");
    });
  }
  if (target.kind === "recent" && chat && profile && scopeCurrent(scope) && isConversationPinned(profile, chat.session_id)) {
    return setConversationPinned(chat, false).catch((error) => {
      toast(t("conversation-groups.move_failed", { error: errorText(error) }), "error");
    });
  }
  const tag = target.kind === "group" ? target.tag : "";
  const action = chat && scopeCurrent(scope) ? captureGroupWrite(profile, groups, scope) : undefined;
  if (!chat || !action) return sayGroupHold(scopeCurrent(scope) && groupHold(profile) || "changed");
  if (tag && !action.expected.some(g => g.tag === tag)) return sayGroupHold("changed");
  return moveToGroup(action, chat, tag);
}

export function saveGroups(action: GroupWriteContext, next: readonly ConversationGroup[]) {
  const groups = next.map(({ tag, color }) => ({ tag, color }));
  return write(action, { path: "/assistant/conversation-groups", method: "PUT", body: { conversation_groups: groups }, groups, savesList: true });
}

/** Undo restores exactly the pre-write list, conditional on the confirmed post-write profile and list. */
export async function ungroup(action: GroupWriteContext, tag: string) {
  const next = action.expected.filter(g => g.tag !== tag);
  if (next.length === action.expected.length) return;
  const confirmed = await saveGroups(action, next);
  const undo = confirmed && captureGroupWrite(confirmed, next, action.scope);
  if (undo) toast(t("conversation-groups.ungrouped", { name: tag }), "info", {
    label: t("conversation-groups.undo"), run: () => { void saveGroups(undo, action.expected); },
  });
}

/** The manager renames on all chats, in the group list and in the All chats filter entries in one operation. */
export function renameGroup(action: GroupWriteContext, from: string, to: string) {
  const renamed = (tags: readonly string[]) => [...new Set(tags.map(tag => tag === from ? to : tag))];
  const filters = action.profile.conversation_tag_filters;
  const nextFilters = filters?.includes(from) ? renamed(filters) : filters;
  return write(action, {
    path: "/assistant/conversation-groups/rename", method: "POST", body: { from, to },
    savesList: true, groups: action.expected.map(g => g.tag === from ? { ...g, tag: to } : g),
    rows: action.profile.conversations.flatMap(c => c.tags?.includes(from) ? [{ id: c.session_id, tags: renamed(c.tags) }] : []),
    matches: profile => (nextFilters == null ? profile.conversation_tag_filters == null
      : Array.isArray(profile.conversation_tag_filters) && sameTags(profile.conversation_tag_filters, nextFilters))
      && !profile.conversations.some(c => c.tags?.includes(from)),
  });
}
