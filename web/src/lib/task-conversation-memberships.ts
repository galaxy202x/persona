import { credentialOwner, onCredentialChange } from "./api";

/**
 * Conversation memberships proved by an authoritative `related_conversation_id` read, indexed per conversation.
 * This never rewrites `Todo.conversation_id`: a task can belong to several conversations at once, and a global
 * `/tasks` refresh replaces the wire row. The relation panels union these IDs with the row's own fields.
 */
export const taskIdsByConversation = new Map<string, ReadonlySet<string>>();
export const membershipListeners = new Set<() => void>();
let membershipOwner = credentialOwner();

export function publishMemberships() {
  for (const listener of membershipListeners) listener();
}

/** Clear lazily too: another tab can change the stored credential before this tab's listener runs. */
export function syncMembershipOwner(): void {
  const current = credentialOwner();
  if (current === membershipOwner) return;
  membershipOwner = current;
  taskIdsByConversation.clear();
}

onCredentialChange((owner) => {
  membershipOwner = owner;
  if (!taskIdsByConversation.size) return;
  taskIdsByConversation.clear();
  publishMemberships();
});

/**
 * Forget one task's proved memberships. With `conversationIds`, only those stale conversation keys are cleared;
 * this is used when a row update removes one direct relation but leaves other conversations untouched.
 */
export function forgetScopedTaskMembership(taskId: string, conversationIds?: Iterable<string>): void {
  if (!taskId) return;
  const only = conversationIds ? new Set([...conversationIds].filter(Boolean)) : undefined;
  removeFromConversations(taskId, only, false);
}

export function removeFromConversations(taskId: string, ids: ReadonlySet<string> | undefined, keep: boolean): void {
  syncMembershipOwner();
  let changed = false;
  for (const [conversationId, previous] of taskIdsByConversation) {
    if (!previous.has(taskId)) continue;
    if (ids && (keep ? ids.has(conversationId) : !ids.has(conversationId))) continue;
    const next = new Set(previous);
    next.delete(taskId);
    if (next.size) taskIdsByConversation.set(conversationId, next);
    else taskIdsByConversation.delete(conversationId);
    changed = true;
  }
  if (changed) publishMemberships();
}

/** Test isolation: forget every proved membership without touching the credential. */
export function resetScopedConversationMemberships(): void {
  if (!taskIdsByConversation.size) return;
  taskIdsByConversation.clear();
  publishMemberships();
}
