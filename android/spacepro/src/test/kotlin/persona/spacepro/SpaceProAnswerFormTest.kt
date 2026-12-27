package persona.spacepro

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.DialogOption
import persona.core.contracts.HubScope
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.ItemsResponse
import persona.core.contracts.Machine
import persona.core.contracts.Question
import persona.core.contracts.QuestionOption
import persona.core.contracts.Resolution
import persona.core.contracts.ScreenDialog
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.ResolveOutcome
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerBuilder
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.tasks.SessionReviewPresentation
import persona.spacepro.state.SpatialAnswerForm
import persona.spacepro.state.SpatialApprovalAndReviewCoordinator
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.canUseSpatialForm
import persona.spacepro.ui.SpatialAnswerDrafts

@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProAnswerFormTest {
    private val question = Interaction(
        id = "form", machineId = "computer", sessionId = "session", kind = "question",
        createdAt = "2026-12-25T10:00:00Z",
        questions = listOf(
            Question("Which days?", multiSelect = true, options = List(7) { QuestionOption("Day ${it + 1}") }),
            Question("Which city?", options = listOf(QuestionOption("Paris (Recommended)"))),
            Question("What time?"),
        ),
    )
    private val dialog = ScreenDialog(
        question = "Check the items", multi = true, rev = "v1",
        options = List(6) { DialogOption("key$it", "Option $it", checked = it == 1) } + listOf(
            DialogOption("type", "Other", kind = "type_something"),
            DialogOption("chat", "Discuss", kind = "chat"),
            DialogOption("unknown", "Unsupported", kind = "future"),
        ),
    )
    private val screen = question.copy(kind = "screen", questions = null, dialog = dialog)

    @Test
    fun allQuestionsAndLaterOptionsAreRequiredAndTheExactLabelsAreSentInSourceOrder() {
        val form = SpatialAnswerForm(question)
        val sixth = form.pick(form.initial, 0, 5)
        val two = form.pick(sixth, 0, 1)
        val incomplete = form.pick(two, 1, 0)
        assertNull(form.submitAction(incomplete))
        val complete = form.type(incomplete, 2, "  Noon ")
        assertEquals(AnswerAction.Submit, form.submitAction(complete))
        val answer = AnswerBuilder.build(question, AnswerAction.Submit, complete).resolution
        assertEquals(
            mapOf("Which days?" to "Day 2, Day 6", "Which city?" to "Paris (Recommended)", "What time?" to "Noon"),
            answer?.answers,
        )
        assertEquals(setOf("Day 2"), form.pick(complete, 0, 5).picks["Which days?"])
    }

    @Test
    fun editingOtherReplacesPicksAndPickingAgainClearsTheTypedOverride() {
        val form = SpatialAnswerForm(question)
        val typed = form.type(form.pick(form.initial, 0, 6), 0, "Alternate")
        assertTrue(typed.picks["Which days?"].isNullOrEmpty())
        val picked = form.pick(typed, 0, 4)
        assertNull(picked.other["Which days?"])
        assertEquals(setOf("Day 5"), picked.picks["Which days?"])
        assertNull(form.submitAction(form.type(picked, 2, "   ")))
    }

    @Test
    fun checkedOptionsCanBeUntickedAndLaterOptionsAreSentTogetherWithTypedText() {
        val form = SpatialAnswerForm(screen)
        val options = requireNotNull(form.screen).options
        assertEquals(setOf("key1"), form.initial.selected)
        val cleared = form.choose(form.initial, options[1])
        assertNull(form.submitAction(cleared))
        val selected = form.choose(cleared, options[5]).copy(text = "  Additional notes  ")
        assertEquals(AnswerAction.ScreenSubmit, form.submitAction(selected))
        val answer = AnswerBuilder.build(screen, AnswerAction.ScreenSubmit, selected).resolution
        assertEquals(listOf("key5"), answer?.options)
        assertEquals("Additional notes", answer?.text)
        val chat = form.choose(selected, options[7])
        assertEquals(AnswerAction.ScreenOption, form.submitAction(chat))
        assertEquals(Resolution(option = "chat"), AnswerBuilder.build(screen, AnswerAction.ScreenOption, chat).resolution)
        assertEquals(selected, form.choose(chat, options[7]))
        assertEquals(selected, form.choose(selected, options.last()))
    }

    @Test
    fun singleChoiceTextIsRequiredAndLegacyScreensUseTheExistingCoreParser() {
        val single = screen.copy(dialog = dialog.copy(multi = false))
        val form = SpatialAnswerForm(single)
        val options = requireNotNull(form.screen).options
        val typing = form.choose(form.initial, options[6])
        assertNull(form.submitAction(typing))
        assertEquals(AnswerAction.ScreenOption, form.submitAction(typing.copy(text = "Own answer")))
        assertNull(form.submitAction(typing.copy(option = "unknown")))
        val legacy = screen.copy(dialog = null, screen = "Pick one\n1. Blue\n2. Green")
        val parsed = SpatialAnswerForm(legacy)
        val green = parsed.choose(parsed.initial, requireNotNull(parsed.screen).options.last())
        assertEquals(AnswerAction.ScreenOption, parsed.submitAction(green))
        assertEquals(listOf("2"), AnswerBuilder.build(legacy, AnswerAction.ScreenOption, green).resolution?.keys)
    }

    @Test
    fun draftsSurviveScrollingButNeverFollowAReplacementQuestionOrScreenRevision() {
        val form = SpatialAnswerForm(screen)
        val drafts = SpatialAnswerDrafts()
        val edited = form.initial.copy(text = "Local note")
        drafts.save(form, edited)
        drafts.retain(listOf(screen))
        assertEquals(edited, drafts.read(SpatialAnswerForm(screen.copy(sessionTitle = "Updated"))))
        val replacement = screen.copy(dialog = dialog.copy(rev = "v2"))
        assertEquals(form.initial, drafts.read(SpatialAnswerForm(replacement)))
        assertEquals(form.initial, drafts.read(SpatialAnswerForm(screen.copy(createdAt = "2026-12-26T10:00:00Z"))))
        assertEquals(form.initial, SpatialAnswerDrafts().read(form))
        drafts.retain(listOf(replacement))
        assertEquals(form.initial, drafts.read(form))
        drafts.save(form, edited)
        drafts.retain(emptyList())
        assertEquals(form.initial, drafts.read(form))
    }

    @Test
    fun readOnlyAndSecretCardsCannotExposeAnActiveReplyPath() {
        val readOnly = Session("computer", "session", sourceKind = "codex_history")
        assertFalse(question.canUseSpatialForm(readOnly))
        assertTrue(question.canUseSpatialForm(Session("computer", "session")))
        assertTrue(question.copy(delegating = true).canUseSpatialForm(null))
        assertNull(SpatialAnswerForm(screen.copy(secret = true)).screen)
        listOf(
            screen.copy(terminalOnly = true), screen.copy(mirrorOf = "original"),
            screen.copy(answerDelivery = "queued"), screen.copy(answerDelivery = "unconfirmed"),
            screen.copy(secret = true), screen.copy(delegating = true),
        ).forEach {
            assertFalse(it.canUseSpatialForm(null))
            assertNull(SpatialAnswerForm(it).submitAction(AnswerDraft(selected = setOf("key1"))))
        }
    }

    @Test
    fun staleDuplicateAndQueuedSubmissionsCannotResolveTheNextOccurrence() = runTest {
        val transport = object : ChatTransport {
            var attempts = 0
            val result = CompletableDeferred<ResolveOutcome>()
            override suspend fun machines(): List<Machine> = emptyList()
            override suspend fun sessions(): List<Session> = emptyList()
            override suspend fun interactions(): List<Interaction> = emptyList()
            override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse = ItemsResponse()
            override suspend fun fullItem(session: SessionKey, itemId: String): Item = error("unused")
            override suspend fun image(session: SessionKey, itemId: String): ByteArray = error("unused")
            override suspend fun resolve(id: String, resolution: Resolution) = error("must use occurrence")
            override suspend fun resolveOccurrence(
                interaction: Interaction,
                resolution: Resolution,
                handoffCard: Boolean,
            ): ResolveOutcome {
                attempts++
                return result.await()
            }
        }
        val ui = MutableStateFlow(SpatialUiState(pendingInteractions = listOf(screen)))
        val hub = HubScope("hub", "generation")
        var resolved = 0
        val coordinator = SpatialApprovalAndReviewCoordinator(
            hubStorageLock = Any(), state = ui, defaultScope = this,
            currentGenLocked = { 2L }, activeScopeLocked = { this }, activeHubScopeLocked = { hub },
            activeChatTransportLocked = { transport }, activeReviewApiLocked = { null },
            onInteractionResolved = { _, _, _, _, _, _ -> resolved++ },
        )
        fun send(request: Interaction, gen: Long = 2L) {
            coordinator.resolveInteraction(request, AnswerAction.ScreenSubmit, SpatialAnswerForm(request).initial, gen)
        }
        val newer = screen.copy(dialog = dialog.copy(rev = "v2"))
        send(screen, 1L)
        send(newer)
        assertTrue(ui.value.resolvingInteractionIds.isEmpty())
        send(screen)
        send(screen)
        assertEquals(setOf(SessionReviewPresentation.occurrenceKey(screen)), ui.value.resolvingInteractionIds)
        runCurrent()
        assertEquals(1, transport.attempts)
        ui.value = ui.value.copy(pendingInteractions = listOf(newer))
        assertTrue(transport.result.complete(ResolveOutcome(status = "queued")))
        runCurrent()
        assertEquals(newer, ui.value.pendingInteractions.single())
        assertTrue(ui.value.resolvingInteractionIds.isEmpty())
        send(newer)
        runCurrent()
        assertTrue(ui.value.pendingInteractions.single().answerLocked)
        send(newer)
        runCurrent()
        assertEquals(2, transport.attempts)
        assertEquals(0, resolved)
    }
}
