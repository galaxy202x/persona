package persona.core.domain.lines

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.CompactBoundary
import persona.core.contracts.Item
import persona.core.contracts.ModelRefusal
import persona.core.contracts.Session
import persona.core.contracts.SessionCompaction
import persona.core.contracts.TaskNote as WireTaskNote
import persona.core.contracts.TurnDuration
import persona.core.contracts.generated.AgentPhase
import persona.core.contracts.generated.AgentView
import persona.core.contracts.generated.ReasonBackground
import persona.core.contracts.generated.ReasonTurn

class ForegroundTurnStateTest {
    private fun user(seq: Int, id: String = "u$seq#0", text: String = "Run task", queued: Boolean? = null, withdrawn: Boolean = false) =
        Item(id = id, seq = seq, role = "user", kind = "text", text = text, queued = queued, withdrawn = withdrawn)

    private fun toolUse(seq: Int, callId: String, name: String = "Bash") =
        Item(id = "tu$seq#0", seq = seq, role = "assistant", kind = "tool_use", toolUseId = callId, toolName = name)

    private fun toolResult(seq: Int, callId: String, text: String = "ok", task: WireTaskNote? = null) =
        Item(id = "tr$seq#0", seq = seq, role = "user", kind = "tool_result", toolUseId = callId, text = text, task = task)

    private fun reply(seq: Int, id: String = "a$seq#0", text: String = "Done") =
        Item(id = id, seq = seq, role = "assistant", kind = "text", text = text)

    private fun session(
        status: String = "done",
        state: String? = "working",
        backgroundWorking: Boolean? = null,
        backgroundWaiting: Boolean = false,
        view: AgentView? = null,
        compaction: SessionCompaction? = null,
    ) = Session(
        machineId = "m1",
        sessionId = "s1",
        status = status,
        state = state,
        backgroundWorking = backgroundWorking,
        backgroundWaiting = backgroundWaiting,
        view = view,
        compaction = compaction,
    )

    @Test fun backgroundOnlySessionsSettleFinishedTurnAndClearLiveTurnId() {
        val items = listOf(
            user(1),
            toolUse(2, "call-1"),
            toolResult(3, "call-1"),
            reply(4),
        )
        val fg = foregroundTurnState(items)
        assertFalse(fg.hasPendingForegroundTool)
        assertFalse(fg.lastTurnClosed)

        val backgroundCases = listOf(
            "backgroundWorking" to session(status = "done", state = "working", backgroundWorking = true),
            "backgroundWaiting" to session(status = "done", state = "working", backgroundWaiting = true),
            "viewReasonBackground" to session(
                status = "done",
                state = "working",
                view = AgentView(phase = AgentPhase.Working, reason = ReasonBackground(), rank = 31),
            ),
            "workingStatusWithBackgroundWorking" to session(status = "working", state = "working", backgroundWorking = true),
        )
        for ((label, s) in backgroundCases) {
            val live = isForegroundTurnLive(session = s, withdrawnTail = false, awaiting = false, foregroundState = fg)
            assertFalse(label, live)
            val snapshot = chatLines(items.map(::LineItem), LineOptions(live = live))
            assertNull(label, snapshot.liveTurnId)
            val work = snapshot.lines.filterIsInstance<ChatLine.Work>().single()
            assertFalse(label, work.live)
        }
    }

    @Test fun pendingForegroundToolKeepsTurnLiveEvenWhenBackgroundWorkingIsTrue() {
        val items = listOf(
            user(1),
            toolUse(2, "call-pending"),
        )
        val fg = foregroundTurnState(items)
        assertTrue(fg.hasPendingForegroundTool)
        assertFalse(fg.lastTurnClosed)

        val bgWorking = session(status = "done", state = "working", backgroundWorking = true)
        val bgWaiting = session(status = "done", state = "working", backgroundWaiting = true)
        val bgView = session(
            status = "done",
            state = "working",
            view = AgentView(phase = AgentPhase.Working, reason = ReasonBackground(), rank = 31),
        )
        for (s in listOf(bgWorking, bgWaiting, bgView)) {
            val live = isForegroundTurnLive(session = s, withdrawnTail = false, awaiting = false, foregroundState = fg)
            assertTrue(live)
            val snapshot = chatLines(items.map(::LineItem), LineOptions(live = live))
            assertEquals("u1#0", snapshot.liveTurnId)
            assertTrue(snapshot.lines.filterIsInstance<ChatLine.Work>().single().live)
        }
    }

    @Test fun terminalTaskNoteClearsPendingForegroundToolWhileNonTerminalKeepsItOpen() {
        val base = listOf(
            user(1),
            toolUse(2, "call-agent", name = "Agent"),
        )
        val runningNotice = Item(
            id = "n3#0",
            seq = 3,
            role = "system",
            kind = "notice",
            text = "running",
            task = WireTaskNote(kind = "agent", status = "running", title = "Audit", toolUseId = "call-agent", taskId = "task-42"),
        )
        val stillRunning = foregroundTurnState(base + runningNotice)
        assertTrue(stillRunning.hasPendingForegroundTool)
        val bgSession = session(status = "done", state = "working", backgroundWorking = true)
        assertTrue(isForegroundTurnLive(session = bgSession, withdrawnTail = false, awaiting = false, foregroundState = stillRunning))

        // Terminal notice resolved through taskId linked by the earlier notice clears the open call.
        for (terminalStatus in listOf("completed", "failed", "killed", "stopped", "ended")) {
            val terminalNotice = Item(
                id = "n4#0",
                seq = 4,
                role = "system",
                kind = "notice",
                text = terminalStatus,
                task = WireTaskNote(kind = "agent", status = terminalStatus, title = "Audit", taskId = "task-42"),
            )
            val settled = foregroundTurnState(base + runningNotice + terminalNotice)
            assertFalse(terminalStatus, settled.hasPendingForegroundTool)
            assertFalse(terminalStatus, isForegroundTurnLive(session = bgSession, withdrawnTail = false, awaiting = false, foregroundState = settled))
        }
    }

    @Test fun staleWorkingStatusSettlesWhenMatchingTurnDurationClosedNewestTurn() {
        val workingSession = session(
            status = "working",
            state = "working",
            backgroundWorking = false,
            view = AgentView(phase = AgentPhase.Working, reason = ReasonTurn(), rank = 30),
        )

        // Codex user_item_id binding.
        val codexItems = listOf(
            user(1, id = "u1#0"),
            toolUse(2, "call-1"),
            toolResult(3, "call-1"),
            reply(4, id = "a4#0"),
            Item(
                id = "d5#0",
                seq = 5,
                role = "system",
                kind = "turn_duration",
                turnDuration = TurnDuration(durationMs = 4200, source = "codex_task_complete", turnId = "t1", userItemId = "u1#0"),
            ),
        )
        val codexState = foregroundTurnState(codexItems)
        assertTrue(codexState.lastTurnClosed)
        assertFalse(codexState.hasPendingForegroundTool)
        assertFalse(isForegroundTurnLive(session = workingSession, withdrawnTail = false, awaiting = false, foregroundState = codexState))

        // Claude parent_uuid binding.
        val claudeItems = listOf(
            user(1, id = "u1#0"),
            reply(2, id = "reply1#0"),
            Item(
                id = "d3#0",
                seq = 3,
                role = "system",
                kind = "turn_duration",
                turnDuration = TurnDuration(durationMs = 3100, source = "claude_turn_duration", parentUuid = "reply1"),
            ),
        )
        val claudeState = foregroundTurnState(claudeItems)
        assertTrue(claudeState.lastTurnClosed)
        assertFalse(isForegroundTurnLive(session = workingSession, withdrawnTail = false, awaiting = false, foregroundState = claudeState))

        // Delayed turn_duration from an earlier turn must not close a newer turn.
        val delayedCodex = codexItems.dropLast(1) + listOf(
            user(5, id = "u2#0", text = "Follow-up"),
            Item(
                id = "d6#0",
                seq = 6,
                role = "system",
                kind = "turn_duration",
                turnDuration = TurnDuration(durationMs = 4200, source = "codex_task_complete", turnId = "t1", userItemId = "u1#0"),
            ),
        )
        assertFalse(foregroundTurnState(delayedCodex).lastTurnClosed)
        assertTrue(isForegroundTurnLive(session = workingSession, withdrawnTail = false, awaiting = false, foregroundState = foregroundTurnState(delayedCodex)))

        val delayedClaude = listOf(
            user(1, id = "u1#0"),
            reply(2, id = "reply1#0"),
            user(3, id = "u2#0", text = "Next turn"),
            Item(
                id = "d4#0",
                seq = 4,
                role = "system",
                kind = "turn_duration",
                turnDuration = TurnDuration(durationMs = 3100, source = "claude_turn_duration", parentUuid = "reply1"),
            ),
        )
        assertFalse(foregroundTurnState(delayedClaude).lastTurnClosed)
        assertTrue(isForegroundTurnLive(session = workingSession, withdrawnTail = false, awaiting = false, foregroundState = foregroundTurnState(delayedClaude)))
    }

    @Test fun interruptAndModelRefusalCloseTurnAndSubsequentActivityReopensIt() {
        val workingSession = session(status = "working", state = "working")

        val interrupted = listOf(
            user(1),
            toolUse(2, "call-1"),
            Item(id = "n3#0", seq = 3, role = "system", kind = "notice", text = "Interrupted"),
        )
        val interruptedState = foregroundTurnState(interrupted)
        assertTrue(interruptedState.lastTurnClosed)
        assertFalse(interruptedState.hasPendingForegroundTool)
        assertFalse(isForegroundTurnLive(session = workingSession, withdrawnTail = false, awaiting = false, foregroundState = interruptedState))

        val refused = listOf(
            user(1),
            Item(id = "n2#0", seq = 2, role = "system", kind = "notice", modelRefusal = ModelRefusal(subtype = "refusal")),
        )
        assertTrue(foregroundTurnState(refused).lastTurnClosed)
        assertFalse(isForegroundTurnLive(session = workingSession, withdrawnTail = false, awaiting = false, foregroundState = foregroundTurnState(refused)))

        // Compaction divider leaves closed state unchanged.
        val afterCompact = refused + Item(id = "c3#0", seq = 3, role = "system", kind = "notice", compact = CompactBoundary(trigger = "auto"))
        assertTrue(foregroundTurnState(afterCompact).lastTurnClosed)

        // A queued user follow-up or new assistant work reopens the turn.
        val reopenedByQueued = interrupted + user(4, id = "u4#0", text = "Try again", queued = true)
        assertFalse(foregroundTurnState(reopenedByQueued).lastTurnClosed)
        assertTrue(isForegroundTurnLive(session = workingSession, withdrawnTail = false, awaiting = false, foregroundState = foregroundTurnState(reopenedByQueued)))

        val reopenedByThinking = interrupted + Item(id = "th4#0", seq = 4, role = "assistant", kind = "thinking", text = "Planning")
        assertFalse(foregroundTurnState(reopenedByThinking).lastTurnClosed)
    }

    @Test fun compactingOnlySettlesUnlessStreamingOrPendingTool() {
        val compactingSession = session(
            status = "working",
            state = "working",
            compaction = SessionCompaction(state = "running"),
        )
        val settledTurn = foregroundTurnState(listOf(user(1), reply(2)))
        assertFalse(isForegroundTurnLive(session = compactingSession, withdrawnTail = false, awaiting = false, streaming = false, foregroundState = settledTurn))
        assertTrue(isForegroundTurnLive(session = compactingSession, withdrawnTail = false, awaiting = false, streaming = true, foregroundState = settledTurn))

        val pendingTool = foregroundTurnState(listOf(user(1), toolUse(2, "call-1")))
        assertTrue(isForegroundTurnLive(session = compactingSession, withdrawnTail = false, awaiting = false, streaming = false, foregroundState = pendingTool))
    }

    @Test fun awaitingStreamingNormalForegroundWithdrawnWaitingOnYouAndSubagentGuards() {
        val bgSession = session(status = "done", state = "working", backgroundWorking = true)
        val closedState = ForegroundTurnState(lastTurnClosed = true, hasPendingForegroundTool = false)

        // awaiting=true and streaming=true stay live even over background_working or a closed previous boundary.
        assertTrue(isForegroundTurnLive(session = bgSession, withdrawnTail = false, awaiting = true, streaming = false, foregroundState = closedState))
        assertTrue(isForegroundTurnLive(session = bgSession, withdrawnTail = false, awaiting = false, streaming = true, foregroundState = closedState))

        // Normal active foreground turn stays live.
        val activeForeground = session(status = "working", state = "working", backgroundWorking = false)
        assertTrue(isForegroundTurnLive(session = activeForeground, withdrawnTail = false, awaiting = false))

        // withdrawnTail always settles to false.
        assertFalse(isForegroundTurnLive(session = activeForeground, withdrawnTail = true, awaiting = true, streaming = true, foregroundState = ForegroundTurnState(hasPendingForegroundTool = true)))

        // Waiting on you (blocked / NeedsYou while active) stays live so the waiting work line stays anchored.
        val blockedWithBg = session(status = "blocked", state = "needs_you", backgroundWorking = true)
        assertTrue(isForegroundTurnLive(session = blockedWithBg, withdrawnTail = false, awaiting = false))
        val doneNeedsYou = session(status = "done", state = "needs_you", backgroundWorking = true)
        assertFalse(isForegroundTurnLive(session = doneNeedsYou, withdrawnTail = false, awaiting = false))

        // Subagent read-only view keeps running even when synthetic session inherits parent backgroundWorking/compaction.
        val inheritedParentBg = session(
            status = "working",
            state = "working",
            backgroundWorking = true,
            view = AgentView(phase = AgentPhase.Working, reason = ReasonBackground(), rank = 31),
            compaction = SessionCompaction(state = "running"),
        )
        assertTrue(isForegroundTurnLive(session = inheritedParentBg, withdrawnTail = false, awaiting = false, foregroundState = closedState, viewingSubagent = true))

        // Unsorted items and withdrawn user prompt are normalized accurately.
        val unsorted = listOf(
            Item(id = "d3#0", seq = 3, role = "system", kind = "turn_duration", turnDuration = TurnDuration(1000, "codex_task_complete", userItemId = "u1#0")),
            user(4, id = "u4#0", text = "Withdrawn", withdrawn = true),
            reply(2, id = "a2#0"),
            user(1, id = "u1#0"),
        )
        val unsortedState = foregroundTurnState(unsorted)
        assertTrue(unsortedState.lastTurnClosed)
        assertFalse(unsortedState.hasPendingForegroundTool)
    }
}
