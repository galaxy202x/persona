package persona.spacepro

import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.api.AgentOperationPreferences
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.UsageDay
import persona.core.domain.tasks.OverviewActiveItem
import persona.core.domain.tasks.OverviewUnreadItem
import persona.spacepro.state.HubParitySnapshot
import persona.spacepro.state.HubWebDestination
import persona.spacepro.state.InboxItemSummary
import persona.spacepro.state.OverviewGlance
import persona.spacepro.state.PrimaryDestination
import persona.spacepro.state.SpatialAgentLifecycleState
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialDictationShortcutPolicy
import persona.spacepro.state.SpatialOverview
import persona.spacepro.state.SpatialOverviewLink
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SubwindowMode
import persona.spacepro.state.SubwindowTab
import persona.spacepro.state.TokenUsageSummary
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.state.canOpenOverviewAgent
import persona.spacepro.state.currentOverviewLink
import persona.spacepro.state.dueOnOverviewDay
import persona.spacepro.state.overviewTitle
import persona.spacepro.state.showingOverview
import persona.spacepro.ui.workspaceBadgeMeta

class SpaceProOverviewPageTest {
    private val time = Instant.parse("2026-12-26T16:05:00Z")
    private val zone = ZoneId.of("Asia/Shanghai")
    private val machine = Machine(id = "desk", name = "Desktop", online = true)
    private val chat = Session("desk", "chat", title = "Trip", assistant = true)
    private val work = Session("desk", "work", title = "Working", state = "working")
    private val waiting = work.copy(sessionId = "waiting", title = "Waiting")
    private val unread = work.copy(sessionId = "unread", title = "Unread", state = "unread")
    private val first = Interaction(
        id = "one", machineId = "desk", sessionId = waiting.sessionId, kind = "permission",
        sessionTitle = waiting.title, createdAt = "2026-12-26T16:01:00Z",
    )
    private val second = first.copy(id = "two", kind = "question", createdAt = "2026-12-26T16:03:00Z")
    private val todo = Todo("t", title = "Book tickets", dueDate = "2026-12-27")
    private val original = SpatialUiState(
        workspaceMode = WorkspaceMode.Demo, sessions = listOf(chat, work, waiting, unread),
        machines = listOf(machine), selectedAssistantSessionKey = chat.key,
        pendingInteractions = listOf(second, first, first.copy(id = "held", delegating = true),
            first.copy(id = "copy", mirrorOf = first.id)),
        drafts = mapOf(chat.key to "Keep this"), hubParity = HubParitySnapshot(todos = listOf(todo)),
    )
    private val page = original.copy(activeWebDestination = HubWebDestination.Overview)

    @Test fun actionableRequestsHaveOneHomeAndTheRestUseTheSharedOverviewRules() {
        val muted = work.copy(sessionId = "muted")
        val ui = page.copy(
            sessions = page.sessions + listOf(muted, work.copy(sessionId = "gone", archived = true)),
            agentLifecycle = SpatialAgentLifecycleState(mutes = AgentOperationPreferences(sessions = listOf(muted.key.path))),
            machines = listOf(machine, machine.copy(online = false)),
        )
        val result = SpatialOverview.from(ui, time, zone)
        assertEquals(listOf(first, second), result.requests)
        assertEquals(ui.needsYouCount, result.requests.size)
        assertEquals(work.key, (result.active.single() as OverviewActiveItem.Agent).session.key)
        assertEquals(unread.key, (result.unread.single() as OverviewUnreadItem.Agent).session.key)
        assertEquals(1, result.computers.size)
        assertTrue(result.computers.single().online)
        assertFalse(ui.canOpenOverviewAgent(muted.key))
        assertFalse(ui.canOpenOverviewAgent(chat.key))
        assertFalse(ui.canOpenOverviewAgent(SessionKey("other", work.sessionId)))
    }

    @Test fun calendarAndUsageUseTheLocalDayAndNeverSubstituteThePreviousTotal() {
        val open = todo.copy(id = "local", dueDate = null, dueAt = "2026-12-26T16:01:00Z")
        val later = todo.copy(id = "later", dueDate = "2026-12-29")
        val parity = HubParitySnapshot(
            todos = listOf(later, open, todo.copy(id = "quiet", quiet = true),
                todo.copy(id = "cancelled", cancelledAt = "2026-12-26T12:00:00Z")),
            tokenUsage = TokenUsageSummary(todayTokens = 500, recentDays = listOf(
                UsageDay(date = "2026-12-24", input = 0), UsageDay(date = "2026-12-26", output = 500),
            )),
        )
        val ui = page.copy(hubParity = parity)
        val day = SpatialOverview.from(ui, time, zone)
        assertEquals(LocalDate.parse("2026-12-27"), day.today)
        assertEquals(listOf(open), day.dueToday)
        assertEquals(listOf(open.id, later.id), day.followUps.map { it.id })
        assertEquals(listOf(null, null, null, 0L, null, 500L, null), day.dailyTokens)
        assertEquals(500L, SpatialOverview.from(ui, time, ZoneId.of("UTC")).dailyTokens.last())
        val glance = OverviewGlance.from(ui, time, zone)
        assertNull(glance.tokensToday)
        assertEquals(500L, glance.tokensYesterday)
        assertEquals(0L, parity.tokenUsage.sampleOn(day.today.minusDays(3))?.total)
        assertNull(parity.tokenUsage.sampleOn(day.today))
        val previousDayOnly = parity.tokenUsage.copy(recentDays = listOf(
            UsageDay(date = LocalDate.now().minusDays(1).toString(), output = 500),
        ))
        assertNull(workspaceBadgeMeta(ui.copy(hubParity = parity.copy(tokenUsage = previousDayOnly)), HubWebDestination.TokenUsage))
        assertEquals(day.dueToday, parity.todos.filter { it.dueOnOverviewDay(day.today, zone) })
    }

    @Test fun yesterdayNeverPresentsFailedAgentLaunchesAsSuccess() {
        val yesterday = LocalDate.of(2026, 12, 26)
        val done = todo.copy(doneAt = "2026-12-26T11:00:00Z")
        val failed = done.copy(id = "first", startError = "failed", failedStartSuperseded = false)
        val superseded = failed.copy(id = "old", failedStartSuperseded = true)
        val followUp = failed.copy(id = "retry", failedStartSuperseded = null)
        val rows = OverviewGlance.doneYesterday(listOf(done, failed, superseded, followUp), yesterday.plusDays(1), zone)
        assertEquals(listOf(done.id), rows.map { it.id })
    }

    @Test fun mailReadOnAnotherClientRemainsOpenButDoesNotCountAsUnread() {
        val items = SpatialAppController.parseInboxItems(JsonCodec.parseToJsonElement(
            """{"items":[{"id":"seen","read":true},{"id":"new","read":false},{"id":"older"},
                {"id":"explicit","unread":false},{"id":"closed","done":true,"read":false}]}""",
        ).jsonObject)
        assertFalse(items.first { it.id == "seen" }.done)
        val ui = page.copy(hubParity = page.hubParity.copy(inboxItems = items))
        assertEquals(setOf("new", "older"), SpatialOverview.from(ui, time, zone).inbox.map { it.id }.toSet())
        val controller = SpatialAppController()
        controller.seedTestStateForTest(ui)
        controller.loadInboxThread("new", "feed", expectedHubGen = controller.currentLifecycleGenForTest() - 1)
        assertTrue(controller.state.value.inboxThreads.isEmpty())
    }

    @Test fun decisionsAndInboxUseTheirOwnIdentities() {
        val ask = todo.copy(ask = TodoAsk(outcome = "decide", verdict = "Choose seats", askedAt = "2026-12-26T16:03:00Z", question = "Choose seats"))
        val mail = InboxItemSummary("item", "Trip notes", "", "", unread = true)
        val ui = page.copy(hubParity = HubParitySnapshot(
            todos = listOf(ask), inboxItems = listOf(mail, mail, mail.copy(id = "seen", unread = false),
                mail.copy(id = "done", done = true)),
        ))
        val result = SpatialOverview.from(ui, time, zone)
        assertEquals(ask.id, result.decisions.single().todo.id)
        assertTrue(result.followUps.isEmpty())
        assertEquals(listOf(mail), result.inbox)
        assertNull(first.copy(secret = true).overviewTitle(waiting))
        assertNull(first.copy(sessionTitle = first.sessionId).overviewTitle(null))
    }

    @Test fun overviewIsASecondaryPageAndAChildPageReturnsToItWithoutTouchingTheDraft() {
        val controller = SpatialAppController()
        controller.seedTestStateForTest(original.copy(primaryDestination = PrimaryDestination.Agents))
        val gen = controller.currentLifecycleGenForTest()
        controller.openHubWebDestination(HubWebDestination.Overview, expectedHubGen = gen)
        assertTrue(controller.state.value.showingOverview)
        assertNull(SpatialDictationShortcutPolicy.resolveCockpitWritableComposerSession(controller.state.value))
        val link = SpatialOverviewLink(HubWebDestination.Todos, PrimaryDestination.Agents, gen, todo.id)
        controller.openHubWebDestination(link.destination, expectedHubGen = gen, overviewLink = link)
        assertEquals(link, controller.state.value.currentOverviewLink)
        for (web in listOf(true, false)) {
            controller.openHubWebDestination(link.destination, forceWeb = web, expectedHubGen = gen)
            assertEquals(link, controller.state.value.currentOverviewLink)
        }
        assertTrue(controller.handleBackNavigation())
        assertTrue(controller.state.value.showingOverview)
        assertEquals(PrimaryDestination.Agents, controller.state.value.primaryDestination)
        assertTrue(controller.handleBackNavigation())
        assertFalse(controller.state.value.showingOverview)
        assertEquals(original.drafts, controller.state.value.drafts)
        assertFalse(controller.handleBackNavigation())
    }

    @Test fun theTodayCardAndSpecificItemsCannotSelectEachOthersScope() {
        val controller = SpatialAppController()
        controller.seedTestStateForTest(page)
        val gen = controller.currentLifecycleGenForTest()
        val today = SpatialOverviewLink(HubWebDestination.Todos, page.primaryDestination, gen, todayOnly = true)
        assertFalse(today.copy(itemId = todo.id).accepts(page, today.destination, gen))
        assertFalse(today.copy(destination = HubWebDestination.Inbox).accepts(page, HubWebDestination.Inbox, gen))
        controller.openHubWebDestination(today.destination, expectedHubGen = gen, overviewLink = today)
        assertEquals(today, controller.state.value.currentOverviewLink)
        assertTrue(controller.handleBackNavigation())
        assertTrue(controller.state.value.showingOverview)
    }

    @Test fun closingAnAgentReturnsToOverviewAndThenTheOriginalHome() {
        for (origin in PrimaryDestination.entries) {
            val controller = SpatialAppController()
            controller.seedTestStateForTest(page.copy(primaryDestination = origin))
            controller.openOverviewAgent(work.key, controller.currentLifecycleGenForTest())
            assertEquals(PrimaryDestination.Agents, controller.state.value.primaryDestination)
            assertTrue(controller.handleBackNavigation())
            assertTrue(controller.state.value.showingOverview)
            assertEquals(origin, controller.state.value.primaryDestination)
            assertTrue(controller.handleBackNavigation())
            assertFalse(controller.state.value.showingOverview)
            assertEquals(origin, controller.state.value.primaryDestination)
        }
    }

    @Test fun manualRefreshRetriesTheLiveRosterOnlyOnTheCurrentServer() = runBlocking {
        val controller = SpatialAppController()
        val live = page.copy(workspaceMode = WorkspaceMode.Live("https://hub.example", "hub", ConnectionState.Online))
        controller.seedTestStateForTest(live)
        val gen = controller.currentLifecycleGenForTest()
        val calls = mutableListOf<Long>()
        controller.snapshotRefreshOverrideForTest = { expected, done ->
            calls += expected
            done?.invoke(true)
        }
        assertFalse(controller.refreshOverview(gen - 1))
        assertTrue(controller.refreshOverview(gen))
        controller.seedTestStateForTest(live.copy(activeWebDestination = null))
        assertFalse(controller.refreshOverview(gen))
        assertEquals(listOf(gen), calls)
    }

    @Test fun attentionWithoutAnAnswerableCardIsSeparateFromTheReviewQueue() {
        val blocked = work.copy(sessionId = "blocked", state = "needs_you")
        val delegated = blocked.copy(sessionId = "delegated")
        val direct = first.copy(id = "delegated-card", sessionId = delegated.sessionId, delegating = true)
        val ui = page.copy(
            pendingInteractions = page.pendingInteractions + direct,
            sessions = page.sessions + listOf(blocked, delegated),
        )
        val data = SpatialOverview.from(ui, time, zone)
        assertEquals(listOf(blocked.key), data.needsAttention.map { it.key })
        assertEquals(ui.needsYouCount, data.requests.size)
        assertFalse(ui.copy(workspaceMode = WorkspaceMode.Unpaired).showingOverview)
    }

    @Test fun theBacklogIsVisibleAndCancelledWorkDoesNotAppearAsDone() {
        val old = todo.copy(id = "overdue", dueDate = "2026-10-01")
        val done = todo.copy(id = "completed", doneAt = "2026-12-26T10:00:00Z", itemType = "personal")
        val cancelled = done.copy(id = "cancelled", doneBy = "cancelled")
        val ui = page.copy(hubParity = HubParitySnapshot(todos = listOf(old, done, cancelled)))
        val data = SpatialOverview.from(ui, time, zone)
        assertEquals(1, data.overdueBacklog)
        assertTrue(data.followUps.isEmpty())
        assertTrue(data.dueToday.isEmpty())
        assertEquals(listOf("completed"), data.yesterday.map { it.id })
    }

    @Test fun aPinchReviewsTheChosenOccurrenceAndCannotAdvanceAReplacement() {
        val controller = SpatialAppController()
        controller.seedTestStateForTest(page)
        val gen = controller.currentLifecycleGenForTest()
        controller.openOverviewRequest(second, gen)
        assertEquals(SubwindowMode.NeedsYouReviewer(second.id), controller.state.value.subwindowMode)
        controller.closeNeedsYouReviewer(gen)
        assertTrue(controller.state.value.showingOverview)
        controller.openOverviewRequest(second.copy(createdAt = first.createdAt), gen)
        controller.openOverviewRequest(first, gen - 1)
        controller.openOverviewRequest(first.copy(id = "held", delegating = true), gen)
        assertEquals(SubwindowMode.None, controller.state.value.subwindowMode)
        assertEquals(page.pendingInteractions, controller.state.value.pendingInteractions)
    }

    @Test fun staleOrUntrustedTargetsCannotNavigateAndValidAgentsReturnHere() {
        val controller = SpatialAppController()
        controller.seedTestStateForTest(page)
        val gen = controller.currentLifecycleGenForTest()
        val invalid = SpatialOverviewLink(HubWebDestination.Todos, page.primaryDestination, gen, "removed")
        controller.openHubWebDestination(invalid.destination, expectedHubGen = gen, overviewLink = invalid)
        controller.openOverviewAgent(work.key, gen - 1)
        assertTrue(controller.state.value.showingOverview)
        controller.openOverviewAgent(work.key, gen)
        assertEquals(SubwindowMode.AgentInspector(work.key, SubwindowTab.Chat, HubWebDestination.Overview),
            controller.state.value.subwindowMode)
        controller.closeSubwindow()
        assertTrue(controller.state.value.showingOverview)
        controller.seedTestStateForTest(page.copy(workspaceMode = WorkspaceMode.Live(
            "https://hub.example", "hub", ConnectionState.Revoked,
        )))
        controller.openOverviewAgent(work.key, gen)
        controller.openOverviewRequest(first, gen)
        assertEquals(SubwindowMode.None, controller.state.value.subwindowMode)
        assertEquals(2, PrimaryDestination.entries.size)
    }
}
