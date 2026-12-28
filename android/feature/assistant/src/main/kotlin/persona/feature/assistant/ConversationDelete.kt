package persona.feature.assistant

import androidx.compose.runtime.Composable
import androidx.compose.ui.res.stringResource
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantSnapshot
import persona.core.designsystem.InlineTone
import persona.core.designsystem.JDialog
import persona.core.designsystem.JInlineStatus
import persona.core.domain.conversationGroupOf
import persona.core.domain.effectiveConversationGroups

/** Hub feature advertising `DELETE /api/v1/assistant/conversations/{id}` (docs/protocol/protocol.md). */
internal const val ConversationDeleteFeature = "assistant_conversation_delete"

/**
 * Matches web `conversationDeleteAllowed` busy guards (`web/src/lib/conversation-delete.ts`) and server
 * `conversation_busy` checks (`server/internal/assistant/conversation_delete.go`).
 */
internal fun conversationBusyForDelete(session: Session): Boolean =
    session.starting ||
        session.waiting == true ||
        session.pendingInteractions > 0 ||
        !session.queued.isNullOrEmpty() ||
        (session.queuedRelayed ?: 0) > 0 ||
        session.compaction?.state == "running" ||
        session.backgroundWorking == true ||
        session.backgroundWaiting ||
        session.status == "working" ||
        session.status == "blocked" ||
        session.state == "working" ||
        session.state == "needs_you"

/**
 * Whether permanent deletion may be offered and executed for [session]:
 * - Hub advertises `assistant_conversation_delete` ([supported]).
 * - Never the current main conversation ([main]) or built-in background supervisor ([builtIn]).
 * - Never a pinned conversation ([pinned]), active direction ([leader]), or sidebar-grouped resident chat ([grouped]);
 *   unpinning or removing from its sidebar group restores delete eligibility.
 * - Never an already-deleted tombstone or external placeholder without a session key.
 * - Never while actively working, waiting, compacting, queued, or holding pending interactions.
 */
internal fun conversationDeleteAllowed(
    session: Session,
    supported: Boolean,
    main: SessionKey?,
    builtIn: String? = null,
    pinned: Boolean = false,
    leader: Boolean = false,
    grouped: Boolean = false,
): Boolean {
    if (!supported) return false
    if (session.machineId.isBlank() || session.sessionId.isBlank()) return false
    if (session.unlisted || session.deleted) return false
    if (main != null && (session.key == main || session.sessionId == main.sessionId)) return false
    if (!builtIn.isNullOrBlank() && session.sessionId == builtIn) return false
    if (pinned || leader || grouped) return false
    if (conversationBusyForDelete(session)) return false
    return true
}

/** True when [session] is currently pinned in [snapshot] (respecting orthogonal vs legacy pin filtering). */
internal fun isConversationPinnedForDelete(
    session: Session,
    snapshot: AssistantSnapshot,
): Boolean {
    val background = snapshot.backgroundSupervisor?.takeIf(String::isNotBlank)
    if (session.sessionId == background) return false
    val mainId = snapshot.mainSession?.sessionId
    if (mainId != null && session.sessionId == mainId) return false
    val legacyLeaders = if (snapshot.conversationPinsOrthogonal) emptySet() else snapshot.leaders.toSet()
    return snapshot.conversationPins.any { rawPin ->
        val pin = rawPin.normalized() ?: return@any false
        pin.conversationId == session.sessionId &&
            pin.conversationId !in legacyLeaders &&
            (pin.machineId.isEmpty() || session.machineId.isBlank() || pin.machineId == session.machineId)
    }
}

/** True when [session] is an active direction leader in [snapshot]. */
internal fun isConversationLeaderForDelete(
    session: Session,
    snapshot: AssistantSnapshot,
): Boolean = session.sessionId.isNotBlank() && session.sessionId in snapshot.leaders

/**
 * True when [session] currently belongs to a custom sidebar conversation group in [snapshot] (#45539).
 * Loose non-group filter tags do not protect a conversation from deletion, and archived chats are not in sidebar groups.
 */
internal fun isConversationGroupedForDelete(
    session: Session,
    snapshot: AssistantSnapshot,
): Boolean {
    if (session.archived || session.deleted || session.unlisted) return false
    val background = snapshot.backgroundSupervisor?.takeIf(String::isNotBlank)
    if (session.sessionId == background) return false
    val mainId = snapshot.mainSession?.sessionId
    if (mainId != null && session.sessionId == mainId) return false
    val groups = effectiveConversationGroups(
        setting = snapshot.conversationGroups,
        tagFilters = snapshot.conversationTagFilters,
        conditional = snapshot.conversationGroupsConditional,
    )
    return conversationGroupOf(session.tags, groups) != null
}

/**
 * Shared irreversible confirmation dialog for permanently deleting a non-main assistant conversation across Glass,
 * Brief, and Board (DESIGN_SYSTEM.md §4.4, matching web `DeleteConversationDialog.tsx`).
 */
@Composable
internal fun DeleteConversationDialog(
    title: String,
    busy: Boolean,
    error: String?,
    onConfirm: () -> Unit,
    onDismiss: () -> Unit,
) {
    JDialog(
        onDismiss = { if (!busy) onDismiss() },
        title = stringResource(R.string.assistant_delete_title, title),
        text = stringResource(R.string.assistant_delete_body),
        destructive = true,
        confirm = stringResource(R.string.assistant_delete_confirm) to onConfirm,
        dismiss = stringResource(R.string.assistant_cancel) to { if (!busy) onDismiss() },
        confirmEnabled = !busy,
        confirmLoading = busy,
        dismissEnabled = !busy,
        content = error?.let { message ->
            {
                JInlineStatus(message, tone = InlineTone.Failed)
            }
        },
    )
}
