import { isConversationPinned } from "./assistant-conversation-pins";
import { conversationGroups } from "./conversation-groups";
import { getSession, useStore } from "./store";
import type { Session } from "./types";

export const CONVERSATION_DELETE_FEATURE = "assistant_conversation_delete";
export const CONVERSATION_DELETE_PREVIEW_FEATURE = "assistant_conversation_delete_preview";
export function conversationDeleteAllowed(
  s: Session,
  options: { supported: boolean; main?: boolean; builtIn?: boolean; pending?: boolean; pinned?: boolean; leader?: boolean; grouped?: boolean },
): boolean {
  const activeGrouped = Boolean(options.grouped) && !s.archived;
  return options.supported && !!s.assistant && !options.main && !options.builtIn && !options.pending && !options.pinned && !options.leader && !activeGrouped && !s.deleted
    && !s.starting && !s.waiting && !s.pending_interactions && !s.queued?.length && s.compaction?.state !== "running" && !s.background_working && !s.background_waiting
    && s.status !== "working" && s.status !== "blocked" && s.state !== "working" && s.state !== "needs_you";
}

export function useCanDeleteConversation(s: Session, main?: boolean, builtIn?: boolean) {
  return useStore((state) => {
    const live = getSession(s.machine_id, s.session_id) ?? s;
    const listed = state.assistant?.conversations.find((c) => c.session_id === s.session_id);
    const tags = listed?.tags ?? live.tags;
    const groups = conversationGroups(state.assistant);
    const grouped = !live.archived && Boolean(tags?.length && groups.some((g) => tags.includes(g.tag)));
    return conversationDeleteAllowed(live, {
      supported: !!state.assistant && state.features.includes(CONVERSATION_DELETE_FEATURE), main, builtIn,
      pending: state.interactions.some((ix) => ix.machine_id === s.machine_id && ix.session_id === s.session_id),
      pinned: isConversationPinned(state.assistant, s.session_id),
      leader: Boolean(state.assistant?.leaders?.includes(s.session_id)),
      grouped,
    });
  });
}
