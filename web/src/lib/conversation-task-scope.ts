// The tasks of one conversation as its closed history and a task's own changes keep them (task-conversation-memberships.ts has the
// rest): both load after the first screen.
import { syncMembershipOwner, taskIdsByConversation, publishMemberships, removeFromConversations, membershipListeners } from "./task-conversation-memberships";

/** The task IDs scoped history proved for this conversation, if any. */
export function scopedTaskIdsForConversation(conversationId: string): ReadonlySet<string> | undefined {
  if (!conversationId) return undefined;
  syncMembershipOwner();
  return taskIdsByConversation.get(conversationId);
}

function sameIds(previous: ReadonlySet<string>, next: ReadonlySet<string>): boolean {
  if (previous.size !== next.size) return false;
  for (const id of next) if (!previous.has(id)) return false;
  return true;
}

export function noteScopedConversationTasks(conversationId: string, taskIds: Iterable<string>): void {
  if (!conversationId) return;
  syncMembershipOwner();
  const ids = [...taskIds].filter(Boolean);
  if (!ids.length) return;
  const previous = taskIdsByConversation.get(conversationId);
  if (previous && ids.every((id) => previous.has(id))) return;
  const next = new Set(previous);
  for (const id of ids) next.add(id);
  // Replace the set so useSyncExternalStore observes a new snapshot.
  taskIdsByConversation.set(conversationId, next);
  publishMemberships();
}

/**
 * Replace one conversation's proved membership with the complete ID set from a finished authoritative read.
 * An empty set removes the conversation key so the snapshot changes back to `undefined`.
 */
export function reconcileScopedConversationTasks(conversationId: string, completeIds: Iterable<string>): void {
  if (!conversationId) return;
  syncMembershipOwner();
  const next = new Set([...completeIds].filter(Boolean));
  const previous = taskIdsByConversation.get(conversationId);
  if (previous ? sameIds(previous, next) : next.size === 0) return;
  if (next.size) taskIdsByConversation.set(conversationId, next);
  else taskIdsByConversation.delete(conversationId);
  publishMemberships();
}

/**
 * Drop one task from every proved conversation except `keepConversationIds`. Use after an explicit relation
 * update whose current direct conversations are known. Deletion should normally call `forgetScopedTaskMembership`.
 */
export function invalidateScopedTaskMembership(taskId: string, keepConversationIds?: Iterable<string>): void {
  if (!taskId) return;
  const keep = keepConversationIds ? new Set([...keepConversationIds].filter(Boolean)) : undefined;
  removeFromConversations(taskId, keep, true);
}

export function subscribeScopedConversationMemberships(listener: () => void): () => void {
  membershipListeners.add(listener);
  return () => { membershipListeners.delete(listener); };
}
