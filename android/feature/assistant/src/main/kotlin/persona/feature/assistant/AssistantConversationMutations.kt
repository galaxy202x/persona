package persona.feature.assistant

import android.content.res.Resources
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantRepository
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.ConversationPin
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.FeedbackNotice
import persona.core.designsystem.FeedbackStyle
import persona.core.designsystem.Haptic
import persona.core.designsystem.JToastState
import persona.core.designsystem.operationFeedback
import persona.core.domain.conversationGroupOf
import persona.core.domain.effectiveConversationGroups
import persona.core.domain.movedConversationGroupTags

/** Existing hub conversation mutations, with the page's optimistic state and feedback callbacks. */
internal class AssistantConversationMutations(
    private val management: AssistantManagement?,
    private val repository: AssistantRepository,
    private val scope: CoroutineScope,
    private val haptics: (Haptic) -> Unit,
    private val feedback: AppFeedback?,
    private val toast: JToastState,
    private val resources: Resources,
    private val onFailure: ((Exception) -> Unit)? = null,
) {
    private fun failed(error: Exception) {
        onFailure?.invoke(error)
        if (feedback?.failure(error) != true) toast.show(FeedbackNotice(
            operationFeedback(error).text.resolve(resources), style = FeedbackStyle.Error))
    }

    // One archive/undo state machine for both the page root and the standalone sidebar (#33698).
    private val archiveCoordinator = ConversationArchiveCoordinator(
        scope = scope,
        repository = repository,
        management = management,
        haptics = haptics,
        feedback = feedback,
        toast = toast,
        presentError = { error -> failed(error) },
        // The page scope can be a multi-thread IO scope; all mask/navigation/toast callbacks must stay on the main
        // thread even though the write state machine runs on that scope (#33698 third-round P0).
        uiContext = Dispatchers.Main.immediate,
    )

    fun archive(
        session: Session,
        archivedWords: String,
        undoWords: String,
        interaction: ConversationArchiveCoordinator.Interaction,
    ) {
        // No hub management (demo / unavailable): keep the old silent no-op instead of showing an Undo notice.
        if (session.unlisted) return
        management ?: return
        archiveCoordinator.archive(session.key, archivedWords, undoWords, interaction)
    }

    private fun notifySuccess(message: String) {
        if (feedback?.notice(message, FeedbackStyle.Success) != true) {
            toast.show(FeedbackNotice(message, style = FeedbackStyle.Success))
        }
    }

    private var previewManagerId: String? by mutableStateOf(null)
    private var previewTagOverrides: Map<SessionKey, Pair<Long, List<String>>> by mutableStateOf(emptyMap())
    private var nextPreviewToken: Long = 0L

    /** Applies optimistic group-tag removal while pinning a grouped chat (#45539), scoped to its owning manager. */
    fun applyPreview(snapshot: AssistantSnapshot): AssistantSnapshot {
        val overrides = previewTagOverrides
        if (overrides.isEmpty() || previewManagerId != snapshot.managerId) return snapshot
        return snapshot.copy(
            conversations = snapshot.conversations.map { session ->
                overrides[session.key]?.let { (_, tags) -> session.copy(tags = tags) } ?: session
            },
        )
    }

    private fun stagePinGroupRemoval(managerId: String, key: SessionKey, tags: List<String>): Long {
        val token = ++nextPreviewToken
        if (previewManagerId != managerId) {
            previewTagOverrides = emptyMap()
            previewManagerId = managerId
        }
        previewTagOverrides = previewTagOverrides + (key to (token to tags))
        return token
    }

    private fun clearPinGroupRemoval(key: SessionKey, token: Long) {
        val existing = previewTagOverrides[key] ?: return
        if (existing.first != token) return
        val remaining = previewTagOverrides - key
        previewTagOverrides = remaining
        if (remaining.isEmpty()) previewManagerId = null
    }

    fun togglePin(session: Session, currentlyPinned: Boolean, currentPins: List<ConversationPin>) {
        if (session.unlisted) return
        val api = management ?: return
        val liveSnapshot = repository.assistant.value
        val originManagerId = liveSnapshot.managerId
        val nextPins = if (currentlyPinned) {
            currentPins.filterNot { it.conversationId == session.sessionId }
        } else {
            listOf(ConversationPin(session.sessionId, session.machineId)) +
                currentPins.filterNot { it.conversationId == session.sessionId }
        }
        // Pinning a chat that currently sits in a sidebar tag group atomically removes its group tag on the hub (#45539).
        // Mirror that single-slot transition optimistically so the row leaves its tag group immediately and rolls back cleanly on failure.
        val pinPreviewToken: Long? = if (!currentlyPinned) {
            val groups = effectiveConversationGroups(
                setting = liveSnapshot.conversationGroups,
                tagFilters = liveSnapshot.conversationTagFilters,
                conditional = liveSnapshot.conversationGroupsConditional,
            )
            val liveTags = liveSnapshot.conversations.firstOrNull { it.key == session.key }?.tags ?: session.tags
            if (conversationGroupOf(liveTags, groups) != null) {
                movedConversationGroupTags(liveTags, groups, "")?.let { clearedTags ->
                    stagePinGroupRemoval(originManagerId, session.key, clearedTags)
                }
            } else {
                null
            }
        } else {
            null
        }
        haptics(Haptic.Tap)
        scope.launch {
            var updatePins: suspend (List<ConversationPin>) -> Unit = {}
            try {
                updatePins = repository.conversationPinsUpdater()
                updatePins(nextPins)
                if (currentlyPinned) api.unpinConversation(session.key) else api.pinConversation(session.key)
                notifySuccess(resources.getString(
                    if (currentlyPinned) R.string.assistant_unpinned_notice else R.string.assistant_pinned_notice,
                ))
                assistantAttempt { repository.refresh() }
            } catch (cancelled: CancellationException) {
                withContext(NonCancellable) {
                    updatePins(currentPins)
                    if (pinPreviewToken != null) clearPinGroupRemoval(session.key, pinPreviewToken)
                }
                throw cancelled
            } catch (error: Exception) {
                updatePins(currentPins)
                if (pinPreviewToken != null) clearPinGroupRemoval(session.key, pinPreviewToken)
                assistantAttempt { repository.refresh() }
                failed(error)
            } finally {
                if (pinPreviewToken != null) clearPinGroupRemoval(session.key, pinPreviewToken)
            }
        }
    }
}
