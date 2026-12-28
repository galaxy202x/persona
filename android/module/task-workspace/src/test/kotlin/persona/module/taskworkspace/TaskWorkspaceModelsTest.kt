package persona.module.taskworkspace

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.generated.ConversationID
import persona.core.contracts.generated.CoreTaskPhase
import persona.core.contracts.generated.TaskID
import persona.core.contracts.generated.TaskList
import persona.core.contracts.generated.TaskListCounts
import persona.core.contracts.generated.TaskManagerID
import persona.core.contracts.generated.TaskSummary
import persona.core.contracts.generated.TaskTitle
import persona.core.contracts.generated.TodoBoardCounts
import persona.core.contracts.generated.TodoBoardDirectionCounts
import persona.core.contracts.generated.TodoBoardDirectionGroup
import persona.core.contracts.generated.TodoBoardEntry
import persona.core.contracts.generated.TodoBoardProjectCounts
import persona.core.contracts.generated.TodoBoardProjectGroup
import persona.core.contracts.generated.TodoBoardProjection
import persona.core.contracts.generated.TodoBoardRepository
import persona.core.contracts.generated.TodoBoardSectionKey
import persona.core.contracts.generated.TodoBoardStatusGroup
import persona.core.contracts.generated.TodoChildSummary
import persona.core.contracts.generated.TodoDecisionAsk
import persona.core.contracts.generated.TodoDecisionCauseKind
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.generated.TodoID
import persona.core.contracts.generated.TodoRepositoryID
import persona.core.hub.HubError
import persona.core.hub.HubFailure

class TaskWorkspaceModelsTest {
    private fun summary(id: String, title: String, phase: CoreTaskPhase = CoreTaskPhase.Working) = TaskSummary(
        id = TaskID(id),
        manager = TaskManagerID("assistant"),
        title = TaskTitle(title),
        phase = phase,
        updatedAt = "2026-12-15T08:00:00Z",
    )

    private fun sampleBoard(): TodoBoardProjection = TodoBoardProjection(
        statusGroups = listOf(
            TodoBoardStatusGroup(
                key = TodoBoardSectionKey.NeedsYou,
                totalCount = 1,
                visibleCount = 1,
                entries = listOf(
                    TodoBoardEntry(
                        todoId = TodoID("t_child"),
                        partOf = TodoID("t_parent"),
                        parentTitle = "Build workspace",
                    ),
                ),
            ),
            TodoBoardStatusGroup(
                key = TodoBoardSectionKey.InProgress,
                totalCount = 2,
                visibleCount = 2,
                entries = listOf(
                    TodoBoardEntry(
                        todoId = TodoID("t_parent"),
                        childSummary = TodoChildSummary(total = 3, open = 1, needsYou = 1, working = 0, done = 2),
                    ),
                    TodoBoardEntry(todoId = TodoID("t_loose")),
                ),
            ),
            TodoBoardStatusGroup(
                key = TodoBoardSectionKey.Done,
                totalCount = 1,
                visibleCount = 1,
                entries = listOf(TodoBoardEntry(todoId = TodoID("t_done"))),
            ),
        ),
        directionGroups = listOf(
            TodoBoardDirectionGroup(
                directionId = ConversationID("dir_android"),
                label = "Android Client",
                counts = TodoBoardDirectionCounts(needsYou = 1, inProgress = 1, done = 1, total = 3),
                todoIds = listOf(TodoID("t_parent"), TodoID("t_child"), TodoID("t_done")),
            ),
            TodoBoardDirectionGroup(
                directionId = ConversationID("dir_empty_pinned"),
                label = "Pinned chat without tasks",
                counts = TodoBoardDirectionCounts(total = 0),
                todoIds = emptyList(),
            ),
            TodoBoardDirectionGroup(
                directionId = ConversationID(""),
                label = "",
                counts = TodoBoardDirectionCounts(inProgress = 1, total = 1),
                todoIds = listOf(TodoID("t_loose")),
            ),
        ),
        projectGroups = listOf(
            TodoBoardProjectGroup(
                key = "proj_persona",
                directionId = ConversationID("dir_android"),
                project = "persona",
                label = "Persona App",
                repositories = listOf(TodoBoardRepository(TodoRepositoryID("repo_1"), "nwverse/persona")),
                todoIds = listOf(TodoID("t_parent"), TodoID("t_child")),
                counts = TodoBoardProjectCounts(total = 2, open = 2, needsYou = 1),
            ),
        ),
        counts = TodoBoardCounts(needsYou = 1, inProgress = 2, done = 1, openTotal = 3),
    )

    @Test
    fun directionStatusAndProjectGroupingRespectHierarchySearchAndUncategorizedPinning() {
        val board = sampleBoard()
        val summaries = mapOf(
            "t_parent" to summary("t_parent", "Build workspace", CoreTaskPhase.Working),
            "t_child" to summary("t_child", "Wire batch decisions", CoreTaskPhase.NeedsYou),
            "t_loose" to summary("t_loose", "Triage loose task", CoreTaskPhase.Working),
        )
        val cards = TaskWorkspaceProjection.buildOpenTaskCards(board, summaries)
        assertEquals(setOf("t_parent", "t_child", "t_loose"), cards.keys)

        // Direction grouping pins Uncategorized first and nests t_child under t_parent.
        val dirSections = TaskWorkspaceProjection.buildDirectionSections(
            board = board,
            openCardsById = cards,
            directions = emptyList(),
            uncategorizedLabel = "Uncategorized",
        )
        assertEquals(2, dirSections.size)
        assertTrue(dirSections[0].uncategorized)
        assertEquals("Uncategorized", dirSections[0].title)
        assertEquals("dir_android", dirSections[1].id)
        assertEquals(1, dirSections[1].roots.size)
        assertEquals("t_parent", dirSections[1].roots[0].task.id)
        assertEquals(listOf("t_child"), dirSections[1].roots[0].children.map { it.task.id })
        assertTrue(dirSections[1].roots[0].children.single().nested)

        // Search matching a child preserves its parent context in the tree.
        val searchedDirs = TaskWorkspaceProjection.buildDirectionSections(
            board = board,
            openCardsById = cards,
            directions = emptyList(),
            uncategorizedLabel = "Uncategorized",
            searchQuery = "batch decisions",
        )
        assertEquals(1, searchedDirs.size)
        assertEquals("t_parent", searchedDirs[0].roots.single().task.id)
        assertEquals("t_child", searchedDirs[0].roots.single().children.single().task.id)

        // Status grouping separates open buckets and omits Done.
        val statusSections = TaskWorkspaceProjection.buildStatusSections(
            board = board,
            openCardsById = cards,
            sectionTitle = { it.raw },
        )
        assertEquals(listOf("needs_you", "in_progress"), statusSections.map { it.title })

        // Project grouping places unassigned tasks in trailing Uncategorized bucket.
        val projectSections = TaskWorkspaceProjection.buildProjectSections(
            board = board,
            openCardsById = cards,
            uncategorizedLabel = "Uncategorized",
        )
        assertEquals(listOf("Persona App", "Uncategorized"), projectSections.map { it.title })
        assertEquals(2, projectSections[0].openCount)
        assertEquals(1, projectSections[1].openCount)
    }

    @Test
    fun treeBuilderGuardsAgainstCycles() {
        val a = WorkspaceTaskCard("a", "Task A", true, TodoBoardSectionKey.Todo, partOf = "b")
        val b = WorkspaceTaskCard("b", "Task B", true, TodoBoardSectionKey.Todo, partOf = "a")
        val roots = TaskWorkspaceProjection.buildSectionTaskTree(listOf(a, b))
        assertEquals(setOf("a", "b"), TaskWorkspaceProjection.collectTreeTaskIds(roots))
    }

    @Test
    fun batchDecisionsSharedOptionsAndDirectionScopedGovernanceFiltering() {
        val item1 = WorkspacePendingDecision(
            taskId = "t_parent",
            askId = "ask_1",
            askedAt = "2026-12-15T07:00:00Z",
            ask = TodoDecisionAsk(
                verdict = "proceed",
                options = listOf(TodoDecisionOption(label = "Approve"), TodoDecisionOption(label = "Defer")),
            ),
        )
        val item2 = WorkspacePendingDecision(
            taskId = "t_child",
            askId = "ask_2",
            askedAt = "2026-12-15T07:05:00Z",
            ask = TodoDecisionAsk(
                verdict = "proceed",
                options = listOf(TodoDecisionOption(label = "Approve"), TodoDecisionOption(label = "Reject")),
            ),
        )
        val itemLoose = WorkspacePendingDecision(
            taskId = "t_loose",
            askId = "ask_3",
            askedAt = "2026-12-15T07:10:00Z",
            ask = TodoDecisionAsk(verdict = "check"),
        )
        assertEquals(listOf("Approve"), TaskWorkspaceProjection.sharedDecisionOptions(listOf(item1, item2)))
        val answers = TaskWorkspaceProjection.buildDecisionBatchAnswers(listOf(item1, item2), "Approve", "Ship it")
        assertEquals(2, answers.size)
        assertEquals("ask_1", answers[0].expectedAskId)
        assertEquals("Ship it", answers[0].reply)

        val scopedIds = TaskWorkspaceProjection.collectDirectionScopedTaskIds("dir_android", sampleBoard())
        assertEquals(setOf("t_parent", "t_child", "t_done"), scopedIds)

        val groups = WorkspaceDecisionGroups(
            groups = listOf(
                WorkspaceDecisionGroup("g1", TodoDecisionCauseKind.SharedParent, "Android", items = listOf(item1, itemLoose), count = 2),
            ),
            totalPending = 2,
        )
        val filteredGroups = TaskWorkspaceProjection.filterDecisionGroupsByTasks(groups, scopedIds)
        assertEquals(1, filteredGroups.totalPending)
        assertEquals(listOf("t_parent"), filteredGroups.groups.single().items.map { it.taskId })

        val conflicts = listOf(
            WorkspaceWriteConflict("t_parent", "t_other", "org/repo", "static", "serialize"),
            WorkspaceWriteConflict("t_loose", "t_other", "org/repo", "runtime", "warn_overridden"),
        )
        assertEquals(1, TaskWorkspaceProjection.filterWriteConflictsByTasks(conflicts, scopedIds).size)

        val train = WorkspaceMergeTrainSnapshot(
            repos = listOf(
                WorkspaceMergeTrainRepoQueue(
                    repoKey = "org/repo",
                    head = WorkspaceMergeTrainItem(todoId = "t_parent", rawState = "active", position = 1),
                    queue = listOf(WorkspaceMergeTrainItem(todoId = "t_loose", rawState = "queued", position = 2)),
                ),
            ),
            byTodo = mapOf(
                "t_parent" to WorkspaceMergeTrainTodoBadge("org/repo", 1, rawState = "active"),
                "t_loose" to WorkspaceMergeTrainTodoBadge("org/repo", 2, rawState = "queued"),
            ),
        )
        val filteredTrain = TaskWorkspaceProjection.filterMergeTrainByTasks(train, scopedIds)
        assertEquals(1, TaskWorkspaceProjection.mergeTrainItemCount(filteredTrain))
        assertEquals(setOf("t_parent"), filteredTrain.byTodo.keys)
    }

    @Test
    fun modelHandlesLoadConflictAndBatchSelection() = runTest {
        val fake = FakeTaskWorkspaceApi(board = sampleBoard())
        var persisted: WorkspaceGrouping? = null
        val model = TaskWorkspaceModel(
            api = fake,
            onPersistGrouping = { persisted = it },
        )
        model.loadAll(active = true)
        assertNotNull(model.state.value.effectiveBoard)
        assertEquals(WorkspaceGrouping.Direction, model.state.value.grouping)

        model.selectGrouping(WorkspaceGrouping.Project)
        assertEquals(WorkspaceGrouping.Project, persisted)

        // Simulate 409 conflict on reorganize.
        fake.reorganizeError = HubFailure(HubError.Server, message = "Revision mismatch", status = 409, code = "conflict")
        val moved = model.reorganizeTask("t_loose", "dir_android")
        assertFalse(moved)
        assertEquals("Revision mismatch", model.state.value.mutationConflict)

        // Clearing conflict and succeeding triggers refresh.
        fake.reorganizeError = null
        val movedOk = model.reorganizeTask("t_loose", "dir_android")
        assertTrue(movedOk)
        assertNull(model.state.value.mutationConflict)

        // Toggle group selection selects and deselects cleanly.
        model.toggleDecisionGroup(listOf("t_parent", "t_child"))
        assertEquals(setOf("t_parent", "t_child"), model.state.value.selectedDecisionTaskIds)
        model.toggleDecisionGroup(listOf("t_parent", "t_child"))
        assertTrue(model.state.value.selectedDecisionTaskIds.isEmpty())

        // Inactive module marks unavailable.
        model.loadAll(active = false)
        assertTrue(model.state.value.boardOutcome is TaskWorkspaceOutcome.Unavailable)
    }

    @Test
    fun modelPropagatesCancellationException() = runTest {
        val fake = FakeTaskWorkspaceApi(board = sampleBoard())
        fake.boardError = CancellationException("cancelled")
        val model = TaskWorkspaceModel(api = fake)
        var caught = false
        try {
            model.refreshBoardOnly()
        } catch (_: CancellationException) {
            caught = true
        }
        assertTrue(caught)
    }

    @Test
    fun moduleManifestMatchesServerIdFeatureAndPlaces() {
        assertEquals("task-workspace", TaskWorkspaceModule.id)
        assertEquals("module.task-workspace", TaskWorkspaceModule.feature)
        assertEquals(setOf(persona.core.navigation.TaskWorkspaceRoute::class), TaskWorkspaceModule.places)
        assertEquals(
            persona.core.navigation.TaskWorkspaceRoute(),
            TaskWorkspaceModule.debugPages()["task-workspace"],
        )
    }

    @Test
    fun okrPresentationValidationEnforcesAtomicWholeViewDegradation() {
        val validTable = TaskWorkspaceJson.parseToJsonElement(
            """
            {
              "title": "Coverage",
              "fallback": "Coverage rows 1-2 of 2",
              "sections": [
                {
                  "key": "facts",
                  "title": "Coverage",
                  "items": [
                    {
                      "type": "table",
                      "columns": [{"title": "Package"}, {"title": "Score"}],
                      "rows": [["core", "92%"], ["ui", "88%"]]
                    }
                  ]
                }
              ]
            }
            """.trimIndent(),
        ) as JsonObject
        val validResult = TaskWorkspaceOkrProjection.validatePresentationView(validTable)
        assertNotNull(validResult.view)
        assertNull(validResult.degradeReason)
        assertEquals("Coverage rows 1-2 of 2", validResult.fallback)
        // Redundant section title matching root title is deduplicated.
        assertNull(validResult.view?.sections?.single()?.title)

        // Unsupported component alongside a valid component degrades the entire view atomically.
        val mixedUnsupported = TaskWorkspaceJson.parseToJsonElement(
            """
            {
              "title": "Mixed",
              "fallback": "Plain summary fallback",
              "sections": [
                {
                  "items": [
                    {"type": "text", "text": "Supported"},
                    {"type": "future_widget", "text": "Unsupported"}
                  ]
                }
              ]
            }
            """.trimIndent(),
        ) as JsonObject
        val mixedResult = TaskWorkspaceOkrProjection.validatePresentationView(mixedUnsupported)
        assertNull(mixedResult.view)
        assertEquals(OkrPresentationDegradeReason.UnsupportedComponent, mixedResult.degradeReason)
        assertEquals("Plain summary fallback", mixedResult.fallback)

        // Forbidden active keys ($expr / action) degrade atomically.
        val activePayload = TaskWorkspaceJson.parseToJsonElement(
            """
            {
              "title": "Active",
              "fallback": "Safe text fallback",
              "sections": [
                {
                  "items": [
                    {"type": "row", "title": "Row", "action": {"id": "mutate"}}
                  ]
                }
              ]
            }
            """.trimIndent(),
        ) as JsonObject
        val activeResult = TaskWorkspaceOkrProjection.validatePresentationView(activePayload)
        assertNull(activeResult.view)
        assertEquals("Safe text fallback", activeResult.fallback)

        // Fail-closed: malformed hidden section also triggers whole-view degradation.
        val malformedHidden = TaskWorkspaceJson.parseToJsonElement(
            """
            {
              "title": "Hidden malformed",
              "fallback": "Fallback for malformed hidden",
              "sections": [
                {"visible": false, "items": "not-an-array"},
                {"items": [{"type": "text", "text": "Visible"}]}
              ]
            }
            """.trimIndent(),
        ) as JsonObject
        val hiddenResult = TaskWorkspaceOkrProjection.validatePresentationView(malformedHidden)
        assertNull(hiddenResult.view)
        assertEquals("Fallback for malformed hidden", hiddenResult.fallback)

        // Null view payload degrades with MissingPayload.
        val missing = TaskWorkspaceOkrProjection.validatePresentationView(null)
        assertNull(missing.view)
        assertEquals(OkrPresentationDegradeReason.MissingPayload, missing.degradeReason)
    }

    @Test
    fun okrPaginationRangeDriftDetectionAndServerScalarFormatting() {
        val page1 = OkrPresentationViewWire(
            status = OkrPresentationStatus.Active,
            layoutRevision = 2L,
            contractFingerprint = "fp_a",
            observationId = "obs_1",
            factDigest = "dig_1",
            kind = OkrPresentationKind.Table,
            page = 1,
            pageSize = 100,
            totalRows = 144,
            hasMore = true,
        )
        val range1 = TaskWorkspaceOkrProjection.computePageRange(page1)
        assertEquals(1, range1.startRow)
        assertEquals(100, range1.endRow)
        assertEquals(2, range1.totalPages)
        assertFalse(range1.isCompleteScope)
        assertFalse(range1.hasPrev)
        assertTrue(range1.hasNext)

        val anchor = requireNotNull(TaskWorkspaceOkrProjection.extractAnchor(page1))
        assertNull(TaskWorkspaceOkrProjection.detectDrift(anchor, page1.copy(page = 2, hasMore = false)))
        assertEquals(
            OkrPresentationDriftKind.SnapshotChanged,
            TaskWorkspaceOkrProjection.detectDrift(anchor, page1.copy(observationId = "obs_2")),
        )
        assertEquals(
            OkrPresentationDriftKind.SnapshotChanged,
            TaskWorkspaceOkrProjection.detectDrift(anchor, page1.copy(factDigest = "dig_2")),
        )
        assertEquals(
            OkrPresentationDriftKind.LayoutChanged,
            TaskWorkspaceOkrProjection.detectDrift(anchor, page1.copy(layoutRevision = 3L)),
        )
        assertEquals(
            OkrPresentationDriftKind.LayoutChanged,
            TaskWorkspaceOkrProjection.detectDrift(anchor, page1.copy(status = OkrPresentationStatus.ContractChanged)),
        )

        // Server progress ratio is formatted as provided; missing ratio never fabricates a number.
        assertEquals("80%", TaskWorkspaceOkrProjection.formatServerProgressPercent(0.8))
        assertNull(TaskWorkspaceOkrProjection.formatServerProgressPercent(null))
        assertNull(TaskWorkspaceOkrProjection.formatServerProgressPercent(Double.NaN))

        // Missing measurement with configured baseline must hide current/delta fallback while keeping baseline.
        val configuredMetric = OkrMetricSpecWire(
            id = "m_p95",
            title = "Cold start P95",
            unit = "ms",
            baseline = 640.0,
            target = 400.0,
        )
        val missingWithBaseline = OkrSeriesStateWire(
            series = OkrMetricSeriesWire(id = "s_1", rawRole = "primary"),
            baseline = 640.0,
            current = 640.0,
            netChange = 0.0,
            rawMeasurementTrust = "missing",
            rawTargetStatus = "no_measurement",
            rawFreshnessState = "missing",
        )
        assertFalse(TaskWorkspaceOkrProjection.hasCurrentMeasurement(missingWithBaseline))
        assertTrue(TaskWorkspaceOkrProjection.hasBaselineValue(configuredMetric, missingWithBaseline))
        assertEquals("—", TaskWorkspaceOkrProjection.formatCurrentValue(missingWithBaseline, "ms", java.util.Locale.US))
        assertEquals("640 ms", TaskWorkspaceOkrProjection.formatBaselineValue(configuredMetric, missingWithBaseline, "ms", java.util.Locale.US))
        assertEquals("—", TaskWorkspaceOkrProjection.formatNetChange(configuredMetric, missingWithBaseline, "ms", java.util.Locale.US))

        // Missing measurement without configured baseline must hide zero fallback for baseline as well.
        val unconfiguredMetric = OkrMetricSpecWire(id = "m_raw", title = "Errors", unit = null, baseline = null, target = 0.0)
        val missingNoBaseline = OkrSeriesStateWire(
            series = OkrMetricSeriesWire(id = "s_2", rawRole = "primary"),
            baseline = 0.0,
            current = 0.0,
            netChange = 0.0,
            rawMeasurementTrust = "missing",
            rawTargetStatus = "no_baseline",
            rawFreshnessState = "missing",
        )
        assertFalse(TaskWorkspaceOkrProjection.hasCurrentMeasurement(missingNoBaseline))
        assertFalse(TaskWorkspaceOkrProjection.hasBaselineValue(unconfiguredMetric, missingNoBaseline))
        assertEquals("—", TaskWorkspaceOkrProjection.formatCurrentValue(missingNoBaseline, null, java.util.Locale.US))
        assertEquals("—", TaskWorkspaceOkrProjection.formatBaselineValue(unconfiguredMetric, missingNoBaseline, null, java.util.Locale.US))
        assertEquals("—", TaskWorkspaceOkrProjection.formatNetChange(unconfiguredMetric, missingNoBaseline, null, java.util.Locale.US))

        // Untrusted series with no valid current observation hides fallback; untrusted after a valid observation keeps last valid reading.
        val untrustedNoObs = OkrSeriesStateWire(
            series = OkrMetricSeriesWire(id = "s_3", rawRole = "primary"),
            baseline = 640.0,
            current = 640.0,
            netChange = 0.0,
            rawMeasurementTrust = "untrusted",
            rawTargetStatus = "not_configured",
            rawFreshnessState = "missing",
        )
        assertFalse(TaskWorkspaceOkrProjection.hasCurrentMeasurement(untrustedNoObs))
        assertEquals("—", TaskWorkspaceOkrProjection.formatCurrentValue(untrustedNoObs, "ms", java.util.Locale.US))

        val untrustedAfterValid = OkrSeriesStateWire(
            series = OkrMetricSeriesWire(id = "s_4", rawRole = "primary"),
            baseline = 640.0,
            current = 510.0,
            netChange = -130.0,
            rawMeasurementTrust = "untrusted",
            rawTargetStatus = "not_achieved",
            currentObservationId = "obs_prev_valid",
            lastMeasuredAt = "2026-12-20T00:00:00Z",
            rawFreshnessState = "stale",
        )
        assertTrue(TaskWorkspaceOkrProjection.hasCurrentMeasurement(untrustedAfterValid))
        assertEquals("510 ms", TaskWorkspaceOkrProjection.formatCurrentValue(untrustedAfterValid, "ms", java.util.Locale.US))

        // Server-omitted current and net_change decode to null and show no-data placeholders while keeping baseline.
        val omittedWire = TaskWorkspaceJson.decodeFromString(
            OkrSeriesStateWire.serializer(),
            """
            {
              "series": { "id": "s_omitted", "role": "primary" },
              "baseline": 640.0,
              "measurement_trust": "missing",
              "target_status": "no_measurement",
              "freshness_state": "missing"
            }
            """.trimIndent(),
        )
        assertNull(omittedWire.current)
        assertNull(omittedWire.netChange)
        assertFalse(TaskWorkspaceOkrProjection.hasCurrentMeasurement(omittedWire))
        assertEquals("—", TaskWorkspaceOkrProjection.formatCurrentValue(omittedWire, "ms", java.util.Locale.US))
        assertEquals("640 ms", TaskWorkspaceOkrProjection.formatBaselineValue(configuredMetric, omittedWire, "ms", java.util.Locale.US))
        assertEquals("—", TaskWorkspaceOkrProjection.formatNetChange(configuredMetric, omittedWire, "ms", java.util.Locale.US))

        // Definition-migration fallback without a backing observation hides baseline/zero fallback even without a target.
        val migrationNoObs = OkrSeriesStateWire(
            series = OkrMetricSeriesWire(id = "s_mig_none", rawRole = "primary"),
            baseline = 640.0,
            current = 640.0,
            netChange = 0.0,
            rawMeasurementTrust = "definition_changed",
            rawTargetStatus = "not_configured",
            rawFreshnessState = "missing",
        )
        assertFalse(TaskWorkspaceOkrProjection.hasCurrentMeasurement(migrationNoObs))
        assertEquals("—", TaskWorkspaceOkrProjection.formatCurrentValue(migrationNoObs, "ms", java.util.Locale.US))
        assertEquals("—", TaskWorkspaceOkrProjection.formatNetChange(configuredMetric, migrationNoObs, "ms", java.util.Locale.US))

        // Definition-changed series with an earlier comparable current observation keeps that valid reading.
        val migrationWithObs = OkrSeriesStateWire(
            series = OkrMetricSeriesWire(id = "s_mig_prev", rawRole = "primary"),
            baseline = 640.0,
            current = 520.0,
            netChange = -120.0,
            rawMeasurementTrust = "definition_changed",
            rawTargetStatus = "incomparable",
            currentObservationId = "obs_prev_v1",
            rawFreshnessState = "fresh",
        )
        assertTrue(TaskWorkspaceOkrProjection.hasCurrentMeasurement(migrationWithObs))
        assertEquals("520 ms", TaskWorkspaceOkrProjection.formatCurrentValue(migrationWithObs, "ms", java.util.Locale.US))

        // Order-only ledger (trusted measurement without timestamps) still displays current value.
        val orderOnlyTrusted = OkrSeriesStateWire(
            series = OkrMetricSeriesWire(id = "s_5", rawRole = "primary"),
            baseline = 640.0,
            current = 480.0,
            netChange = -160.0,
            rawMeasurementTrust = "trusted",
            rawTargetStatus = "not_achieved",
            currentObservationId = "obs_order_1",
            rawFreshnessState = "missing",
        )
        assertTrue(TaskWorkspaceOkrProjection.hasCurrentMeasurement(orderOnlyTrusted))
        assertEquals("480 ms", TaskWorkspaceOkrProjection.formatCurrentValue(orderOnlyTrusted, "ms", java.util.Locale.US))
    }

    @Test
    fun modelOkrOptInPagingDriftReloadAndDirectionAccountSwitchClearing() = runTest {
        val sampleViewJson = TaskWorkspaceJson.parseToJsonElement(
            """{"title":"Facts","fallback":"Facts page","sections":[{"items":[{"type":"text","text":"Row"}]}]}""",
        ) as JsonObject
        val okrCalls = mutableListOf<Triple<String, WorkspaceOkrBoardQuery, String?>>()
        var nextPage2ObservationId = "obs_1"

        val fake = FakeTaskWorkspaceApi(board = sampleBoard()).apply {
            okrHandler = { dirId, query, mgr ->
                okrCalls += Triple(dirId, query, mgr)
                val baseBoard = OkrBoardWire(
                    directionId = dirId,
                    tenureId = "ten_$dirId",
                    controls = OkrControlsWire(uiVisible = true),
                    metrics = listOf(
                        OkrMetricBoardWire(
                            metric = OkrMetricSpecWire(id = "m_$dirId", title = "Latency $dirId", unit = "ms"),
                            primarySeriesId = "s_$dirId",
                            series = listOf(
                                OkrSeriesStateWire(
                                    series = OkrMetricSeriesWire(id = "s_$dirId", rawRole = "primary"),
                                    current = 120.0,
                                    baseline = 200.0,
                                    netChange = -80.0,
                                    progressRatio = 0.8,
                                    rawFreshnessState = "fresh",
                                ),
                            ),
                        ),
                    ),
                )
                if (!query.presentation) {
                    baseBoard
                } else {
                    val page = query.page ?: 1
                    val obsId = if (page == 2) nextPage2ObservationId else "obs_1"
                    baseBoard.copy(
                        presentation = OkrPresentationViewWire(
                            status = OkrPresentationStatus.Active,
                            layoutRevision = 1L,
                            observationId = obsId,
                            factDigest = "dig_$obsId",
                            kind = OkrPresentationKind.Table,
                            page = page,
                            pageSize = 100,
                            totalRows = 144,
                            hasMore = page == 1,
                            view = sampleViewJson,
                        ),
                    )
                }
            }
        }

        val model = TaskWorkspaceModel(api = fake, accountScope = "acct_a", manager = "mgr_1")
        model.selectDirection("dir_android")

        // Default fetch must not request presentation=view, and detail remains collapsed.
        assertEquals(1, okrCalls.size)
        assertFalse(okrCalls[0].second.presentation)
        assertFalse(model.state.value.okr.presentationExpanded)
        assertEquals("dir_android", model.state.value.okr.directionId)
        assertEquals("m_dir_android", model.state.value.okr.activeMetricBoard?.metric?.id)

        // Explicit expand requests presentation=view&page=1 and captures anchor.
        model.toggleOkrPresentationExpanded()
        assertTrue(model.state.value.okr.presentationExpanded)
        assertEquals(2, okrCalls.size)
        assertTrue(okrCalls[1].second.presentation)
        assertEquals(1, okrCalls[1].second.page)
        assertNull(okrCalls[1].second.observationId)
        assertEquals("obs_1", model.state.value.okr.presentationAnchor?.observationId)

        // Paging to page 2 pins observation_id = obs_1.
        model.goToOkrPresentationPage(2)
        assertEquals(3, okrCalls.size)
        assertEquals(2, okrCalls[2].second.page)
        assertEquals("obs_1", okrCalls[2].second.observationId)
        assertEquals(2, model.state.value.okr.presentation?.page)
        assertNull(model.state.value.okr.presentationDrift)

        // Snapshot drift during paging triggers drift banner instead of mixing batches.
        nextPage2ObservationId = "obs_2"
        model.goToOkrPresentationPage(2)
        assertEquals(OkrPresentationDriftKind.SnapshotChanged, model.state.value.okr.presentationDrift)

        // One-click reload latest clears drift and fetches page=1 without pinned observation_id.
        model.reloadLatestOkrPresentation()
        assertNull(model.state.value.okr.presentationDrift)
        assertEquals(1, okrCalls.last().second.page)
        assertNull(okrCalls.last().second.observationId)

        // Switching direction synchronously clears old OKR presentation state before loading new direction.
        model.selectDirection("dir_other")
        assertEquals("dir_other", model.state.value.okr.directionId)
        assertFalse(model.state.value.okr.presentationExpanded)
        assertNull(model.state.value.okr.presentation)
        assertNull(model.state.value.okr.presentationAnchor)

        // Switching account/manager creates an isolated scopeKey with clean OKR state.
        val switchedAccountModel = TaskWorkspaceModel(api = fake, accountScope = "acct_b", manager = "mgr_2")
        assertTrue(switchedAccountModel.state.value.scopeKey != model.state.value.scopeKey)
        assertNull(switchedAccountModel.state.value.okr.effectiveBoard)
        assertFalse(switchedAccountModel.state.value.okr.presentationExpanded)
    }

    @Test
    fun modelDropsStaleInFlightOkrResponseAfterDirectionSwitch() = runTest {
        val gateDirA = CompletableDeferred<OkrBoardWire>()
        val fake = FakeTaskWorkspaceApi(board = sampleBoard()).apply {
            okrHandler = { dirId, _, _ ->
                if (dirId == "dir_a") {
                    gateDirA.await()
                } else {
                    OkrBoardWire(
                        directionId = dirId,
                        metrics = listOf(OkrMetricBoardWire(metric = OkrMetricSpecWire(id = "m_b", title = "Metric B"))),
                    )
                }
            }
        }
        val model = TaskWorkspaceModel(api = fake)
        val firstJob = async { model.selectDirection("dir_a") }
        // Advance until dir_a is awaiting its OKR response, then switch to dir_b.
        testScheduler.runCurrent()
        model.selectDirection("dir_b")
        assertEquals("dir_b", model.state.value.okr.directionId)
        assertEquals("m_b", model.state.value.okr.activeMetricBoard?.metric?.id)

        // Completing dir_a late must NOT overwrite dir_b's state.
        gateDirA.complete(
            OkrBoardWire(
                directionId = "dir_a",
                metrics = listOf(OkrMetricBoardWire(metric = OkrMetricSpecWire(id = "m_a", title = "Stale Metric A"))),
            ),
        )
        firstJob.await()
        assertEquals("dir_b", model.state.value.okr.directionId)
        assertEquals("m_b", model.state.value.okr.activeMetricBoard?.metric?.id)
    }

    @Test
    fun okrBoardDecodesUnknownKeyResultsAndEmptyMetrics() {
        // PR 甲 adds optional key_results and allows cycles without metrics. kotlinx is configured
        // with ignoreUnknownKeys/coerceInputValues, so older clients ignore the new field and an
        // empty metrics array decodes to an empty list.
        val body = """
            {
              "direction_id": "dir-1",
              "tenure_id": "ten-1",
              "controls": { "ui_visible": true },
              "controls_revision": 1,
              "metrics": [],
              "cycle": {
                "cycle": {
                  "id": "cycle-1",
                  "direction_id": "dir-1",
                  "tenure_id": "ten-1",
                  "title": "Objective",
                  "phase": "tracking",
                  "period_start": "2026-12-20T00:00:00Z",
                  "period_end": "2027-01-05T00:00:00Z",
                  "status": "active",
                  "revision": 1
                },
                "key_results": [
                  {
                    "id": "kr-1",
                    "title": "Result",
                    "status": "partial",
                    "acceptance": "Accepted by a second agent",
                    "reason": "Measured on the isolated hub"
                  }
                ],
                "metrics": [],
                "revision": 1,
                "updated_at": "2026-12-28T10:00:00Z"
              }
            }
        """.trimIndent()

        val board = decodeOkrBoard(body)
        assertEquals("cycle-1", board.cycle?.cycle?.id)
        assertTrue(board.metrics.isEmpty())
    }
}

internal class FakeTaskWorkspaceApi(
    var board: TodoBoardProjection = TodoBoardProjection(),
    var boardError: Throwable? = null,
    var reorganizeError: Throwable? = null,
    var okrHandler: (suspend (String, WorkspaceOkrBoardQuery, String?) -> OkrBoardWire)? = null,
) : TaskWorkspaceApi {
    override suspend fun getBoard(query: WorkspaceBoardQuery, manager: String?): TodoBoardProjection {
        boardError?.let { throw it }
        return board
    }

    override suspend fun getHistory(query: WorkspaceHistoryQuery, manager: String?): WorkspaceHistoryPage =
        WorkspaceHistoryPage()

    override suspend fun getDirections(manager: String?): WorkspaceDirectionsResponse =
        WorkspaceDirectionsResponse()

    override suspend fun getWorkspaceProfile(manager: String?): WorkspaceProfileResponse =
        WorkspaceProfileResponse()

    override suspend fun getRepositories(manager: String?): WorkspaceRepositoriesResponse =
        WorkspaceRepositoriesResponse()

    override suspend fun getOpenTasks(limit: Int, manager: String?): TaskList =
        TaskList(tasks = emptyList(), counts = TaskListCounts(open = 0, closed = 0, needsYou = 0))

    override suspend fun reorganize(request: WorkspaceReorganizeRequest, manager: String?): WorkspaceReorganizeResult {
        reorganizeError?.let { throw it }
        return WorkspaceReorganizeResult(updated = request.ids.map { WorkspaceReorganizedTask(id = it) })
    }

    override suspend fun getHierarchy(taskId: String, manager: String?): WorkspaceHierarchy =
        WorkspaceHierarchy(taskId = taskId)

    override suspend fun setParent(taskId: String, partOf: String, manager: String?): WorkspaceHierarchyLink =
        WorkspaceHierarchyLink(taskId = taskId, partOf = partOf)

    override suspend fun detachParent(taskId: String, manager: String?): WorkspaceHierarchyLink =
        WorkspaceHierarchyLink(taskId = taskId, partOf = "")

    override suspend fun splitTask(taskId: String, request: WorkspaceSplitRequest, manager: String?): WorkspaceSplitResult =
        WorkspaceSplitResult(sourceId = taskId)

    override suspend fun mergeTasks(targetId: String, request: WorkspaceMergeRequest, manager: String?): WorkspaceMergeResult =
        WorkspaceMergeResult(targetId = targetId, sourceId = request.sourceId)

    override suspend fun getDecisionGroups(manager: String?): WorkspaceDecisionGroups =
        WorkspaceDecisionGroups()

    override suspend fun submitDecisionBatch(batch: WorkspaceDecisionBatch, manager: String?): WorkspaceDecisionReceipt =
        WorkspaceDecisionReceipt(succeeded = batch.items.size)

    override suspend fun getWriteConflicts(taskId: String?, manager: String?): WorkspaceWriteConflicts =
        WorkspaceWriteConflicts()

    override suspend fun getMergeTrain(manager: String?): WorkspaceMergeTrainSnapshot =
        WorkspaceMergeTrainSnapshot()

    override suspend fun getDirectionOkrBoard(
        directionId: String,
        query: WorkspaceOkrBoardQuery,
        manager: String?,
    ): OkrBoardWire = okrHandler?.invoke(directionId, query, manager) ?: OkrBoardWire(directionId = directionId)
}
