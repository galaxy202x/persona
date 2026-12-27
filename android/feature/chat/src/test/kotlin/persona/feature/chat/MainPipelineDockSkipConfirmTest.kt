package persona.feature.chat

import android.content.Context
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.ServerEvent
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.generated.CollaborationRoleSlug
import persona.core.contracts.generated.RolePipelineAttentionState
import persona.core.contracts.generated.RolePipelineEffectiveState
import persona.core.contracts.generated.RolePipelineRecoveryKind
import persona.core.contracts.generated.RolePipelineStageID
import persona.core.contracts.generated.RolePipelineStageKind
import persona.core.contracts.generated.RolePipelineState
import persona.core.contracts.generated.RolePipelineSummary
import persona.core.contracts.generated.RolePipelineSummaryStage
import persona.core.designsystem.PersonaTheme
import persona.core.domain.tasks.TasksStore

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
class MainPipelineDockSkipConfirmTest {
    @get:Rule val rule = createComposeRule()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
    @After fun close() { scope.cancel() }

    private data class RecoveryCall(
        val todoId: String,
        val manager: String?,
        val action: RolePipelineRecoveryKind,
        val expectedRevision: Int?,
        val idempotencyKey: String?,
        val note: String?,
    )

    private class Api : TasksApi {
        val recoveries = mutableListOf<RecoveryCall>()
        override suspend fun todos(): List<Todo> = emptyList()
        override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse()
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
        override suspend fun recoverRolePipeline(
            todoId: String,
            manager: String?,
            action: RolePipelineRecoveryKind,
            expectedRevision: Int?,
            idempotencyKey: String?,
            note: String?,
        ) {
            recoveries += RecoveryCall(todoId, manager, action, expectedRevision, idempotencyKey, note)
        }
    }

    private class Connection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject): Boolean = true
    }

    private fun summary() = RolePipelineSummary(
        state = RolePipelineState.Running,
        effectiveState = RolePipelineEffectiveState.Blocked,
        revision = 7,
        current = 0,
        total = 1,
        reworkRounds = 0,
        maxReworkRounds = 2,
        stages = listOf(
            RolePipelineSummaryStage(
                RolePipelineStageID("s1"),
                RolePipelineStageKind.Implement,
                CollaborationRoleSlug("dev"),
                current = true,
            )
        ),
        updatedAt = "2026-12-26T10:00:00Z",
        visibleInDock = true,
        attentionState = RolePipelineAttentionState.OwnerActionRequired,
        ownerActionRequired = true,
        humanReason = "Blocked; skip the review to finish.",
        suggestedActions = listOf(RolePipelineRecoveryKind.SkipReview),
        technicalDetail = "state=blocked stage=1/1",
    )

    private fun todo() = Todo(id = "t-skip", title = "Skip review task", manager = "assistant", rolePipeline = summary())

    private fun render(api: Api, errors: MutableList<Throwable>): Todo {
        val store = TasksStore(api, Connection(), scope)
        val todo = todo()
        rule.setContent {
            PersonaTheme {
                MainPipelineDockCard(
                    items = listOf(RolePipelineDockItem(todo, summary())),
                    selectedId = null,
                    onSelect = {},
                    onOpenTask = {},
                    onSwapRole = { _, _ -> },
                    onCollapse = {},
                    onRecover = { target, action ->
                        store.recoverRolePipeline(
                            todo = target,
                            action = action,
                            expectedRevision = target.rolePipeline?.revision,
                            idempotencyKey = "skip-key",
                            onError = { errors += it },
                        )
                    },
                )
            }
        }
        return todo
    }

    @Test fun skipReviewSendsNothingBeforeConfirmationAndRecoversAfterConfirm() {
        val api = Api()
        val errors = mutableListOf<Throwable>()
        render(api, errors)
        val context = ApplicationProvider.getApplicationContext<Context>()

        rule.onNodeWithTag("pipeline-recover-skip_review").performClick()
        rule.waitForIdle()
        assertTrue("recover ran before confirmation: ${api.recoveries}", api.recoveries.isEmpty())
        rule.onNodeWithText(context.getString(R.string.chat_pipeline_recovery_skip_confirm)).assertIsDisplayed()

        rule.onNodeWithText(context.getString(R.string.chat_pipeline_recovery_skip_confirm)).performClick()
        rule.waitUntil(timeoutMillis = 3_000) { api.recoveries.isNotEmpty() }
        rule.waitForIdle()
        val call = api.recoveries.single()
        assertEquals("t-skip", call.todoId)
        assertEquals("assistant", call.manager)
        assertEquals(RolePipelineRecoveryKind.SkipReview, call.action)
        assertEquals(7, call.expectedRevision)
        assertEquals("skip-key", call.idempotencyKey)
        assertTrue("unexpected error: $errors", errors.isEmpty())
    }

    @Test fun skipReviewCancelSendsNothing() {
        val api = Api()
        val errors = mutableListOf<Throwable>()
        render(api, errors)

        rule.onNodeWithTag("pipeline-recover-skip_review").performClick()
        rule.waitForIdle()
        rule.onNode(hasText("Cancel") and hasAnyAncestor(isDialog())).performClick()
        rule.waitForIdle()
        assertTrue("Cancel still sent recover: ${api.recoveries}", api.recoveries.isEmpty())
        assertTrue(errors.isEmpty())
    }
}
