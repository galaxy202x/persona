package persona.core.hub

import java.net.InetAddress
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.cancel
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonObject
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.CompactFocusPresetId
import persona.core.contracts.Endpoint
import persona.core.contracts.Hello
import persona.core.contracts.JsonCodec
import persona.core.contracts.SavedPromptsEvent
import persona.core.contracts.ServerEvent
import persona.core.contracts.ServerEventSerializer
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementApplyPlanEdit
import persona.core.contracts.UIPlacementBatchEdit
import persona.core.contracts.UIPlacementEditResult
import persona.core.contracts.UIPlacementEntryPresentationFeature
import persona.core.contracts.UIPlacementGroupedUndoEdit
import persona.core.contracts.UIPlacementPlanFeature
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.UIPlacementVisibilityEdit
import persona.core.contracts.UIPlacementsChangedEvent
import persona.core.contracts.UIPlacementsFeature
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.SocketHello
import persona.core.contracts.generated.UIPlacementAdoptRecommendation
import persona.core.contracts.generated.UIPlacementApplyPlan
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementClearOverride
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementEntryVariantID
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementInvalidation
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementLeaf
import persona.core.contracts.generated.UIPlacementPlan
import persona.core.contracts.generated.UIPlacementPlanChange
import persona.core.contracts.generated.UIPlacementPlanChangeState
import persona.core.contracts.generated.UIPlacementPlanSource
import persona.core.contracts.generated.UIPlacementPlanSourceKind
import persona.core.contracts.generated.UIPlacementPlanValue
import persona.core.contracts.generated.UIPlacementTimelineClassID
import persona.core.contracts.generated.UIPlacementTimelinePlanChange
import persona.core.contracts.generated.UIPlacementTimelinePosition
import persona.core.contracts.generated.UIPlacementManagerID
import persona.core.contracts.generated.UIPlacementOwnerKind
import persona.core.contracts.generated.UIPlacementOwnerRef
import persona.core.contracts.generated.UIPlacementPatch
import persona.core.contracts.generated.UIPlacementPreset
import persona.core.contracts.generated.UIPlacementPresetID
import persona.core.contracts.generated.UIPlacementProtectedUndo
import persona.core.contracts.generated.UIPlacementReceipt
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementSetEntryVariant
import persona.core.contracts.generated.UIPlacementSetVisibility
import persona.core.contracts.generated.UIPlacementTarget
import persona.core.contracts.generated.UIPlacementUndoGroupedAdoption
import persona.core.contracts.generated.UIPlacementVisibility

@OptIn(ExperimentalCoroutinesApi::class)
class UIPlacementsReaderTest {
    private val owner = UIPlacementOwnerRef(UIPlacementOwnerKind.HubPublic, "test-hub", UIPlacementManagerID("layout-owner"))

    @Test fun historicalAndOfflineHubsUseOnlyTheConfirmedOwnersSnapshot() = runTest {
        val connection = TestConnection()
        val reads = mutableListOf<SocketHello>()
        var response: UIPlacementSnapshot? = null
        val reader = UIPlacementsReader(backgroundScope, connection, null, { _, _, _ -> error("Unexpected PATCH") }) { socket, _ ->
            reads.add(socket)
            response
        }
        assertNull(reader.state.value.snapshot)
        connection.announce(1, null, capable = false)
        runCurrent()
        assertTrue(reads.isEmpty())
        assertEquals(UIPlacementAccess.Unsupported, reader.state.value.access)

        response = layout(owner, "accepted")
        connection.announce(2, owner)
        runCurrent()
        assertEquals(response, reader.state.value.snapshot)

        response = null
        connection.announce(3, owner, capable = false)
        runCurrent()
        assertEquals(layout(owner, "accepted"), reader.state.value.snapshot)
        assertEquals(listOf(2L), reads.map { it.generation })
        assertEquals(UIPlacementAccess.Unavailable, reader.state.value.access)
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(requireNotNull(reader.state.value.snapshot), visibilityEdit()))

        response = layout(owner, "wrong-owner")
        connection.announce(4, owner.copy(managerId = UIPlacementManagerID("another-owner")))
        runCurrent()
        assertNull(reader.state.value.snapshot)
        connection.announce(5, owner.copy(hubScope = "another-hub"))
        runCurrent()
        assertNull(reader.state.value.snapshot)

        response = null
        connection.announce(6, owner)
        runCurrent()
        assertEquals(layout(owner, "accepted"), reader.state.value.snapshot)
        connection.announce(7, owner, readOnly = true)
        runCurrent()
        assertNull(reader.state.value.snapshot)
        assertEquals(listOf(2L, 4L, 5L, 6L), reads.map { it.generation })
    }

    @Test fun invalidationDuringAReadQueuesAnotherAndOldSocketsCannotPopulateTheCache() = runTest {
        val connection = TestConnection()
        val reads = mutableListOf<Long>()
        val firstRead = CompletableDeferred<UIPlacementSnapshot>()
        val oldRead = CompletableDeferred<UIPlacementSnapshot>()
        val reader = UIPlacementsReader(backgroundScope, connection, null, { _, _, _ -> error("Unexpected PATCH") }) { socket, _ ->
            reads.add(socket.generation)
            when {
                reads.size == 1 -> firstRead.await()
                socket.generation == 1L -> layout(owner, "fresh")
                socket.generation == 2L -> withContext(NonCancellable) { oldRead.await() }
                else -> null
            }
        }
        connection.announce(1, owner)
        runCurrent()
        val differentOwner = owner.copy(managerId = UIPlacementManagerID("shown-assistant"))
        connection.events.emit(change(differentOwner, "another"))
        connection.events.emit(change(owner, "fresh"))
        firstRead.complete(layout(owner, "stale"))
        runCurrent()
        assertEquals(listOf(1L, 1L), reads)
        assertEquals(layout(owner, "fresh"), reader.state.value.snapshot)
        connection.events.emit(change(owner, "fresh"))
        runCurrent()
        assertEquals(listOf(1L, 1L), reads)

        connection.announce(2, owner)
        runCurrent()
        connection.announce(3, differentOwner)
        oldRead.complete(layout(owner, "late"))
        runCurrent()
        assertNull(reader.state.value.snapshot)
        connection.announce(4, owner, capable = false)
        runCurrent()
        assertEquals(layout(owner, "fresh"), reader.state.value.snapshot)
    }

    @Test fun closingSettingsKeepsTheWriteButSwitchingOwnersDiscardsItsLateReceipt() = runTest {
        val connection = TestConnection()
        val receipts = Channel<UIPlacementReceipt>(Channel.UNLIMITED)
        val writes = mutableListOf<UIPlacementPatch>()
        val latest = mutableMapOf<UIPlacementOwnerRef, UIPlacementSnapshot>()
        val secondOwner = owner.copy(managerId = UIPlacementManagerID("second-owner"))
        val reader = UIPlacementsReader(backgroundScope, connection, null, { _, target, patch ->
            writes.add(patch)
            withContext(NonCancellable) {
                receipts.receive().also { receipt ->
                    latest[target] = UIPlacementSnapshot(receipt.layout, UIPlacementRecommendation(digest = "recommended"), receipt.protectedUndo)
                }
            }
        }) { _, target -> latest[target] ?: layout(target, "fresh") }

        connection.announce(1, owner)
        runCurrent()
        val closed = async { reader.edit(requireNotNull(reader.state.value.snapshot), visibilityEdit()) }
        runCurrent()
        closed.cancel()
        receipts.send(UIPlacementReceipt(layout(owner, "committed-after-close").layout))
        runCurrent()
        val oldPreview = requireNotNull(reader.state.value.snapshot)
        assertEquals(UIPlacementRevision("committed-after-close"), oldPreview.layout.revision)

        val switched = async { reader.edit(oldPreview, visibilityEdit()) }
        runCurrent()
        assertEquals(UIPlacementAccess.Saving, reader.state.value.access)
        connection.announce(2, secondOwner)
        runCurrent()
        receipts.send(UIPlacementReceipt(layout(owner, "late").layout))
        runCurrent()
        // The write got a valid receipt, so the caller learns it Saved while the retired owner's snapshot is discarded.
        assertEquals(UIPlacementEditResult.Saved, switched.await())
        assertEquals(layout(secondOwner, "fresh"), reader.state.value.snapshot)
        assertEquals(UIPlacementEditResult.Conflict, reader.edit(oldPreview, visibilityEdit()))
        assertEquals(listOf(owner, owner), writes.map { it.owner })
    }

    @Test fun readsAndRefreshesTheFixedOwnerOverTheProductionHttpAndSocket() = withHub {
        request("GET")
        assertEquals(layout(owner, "initial"), ready())

        getReply.set(MockResponse().setResponseCode(503).setBody("""{"code":"assistant_offline"}"""))
        invalidate("offline")
        request("GET")
        val offline = reader.state.first { it.access == UIPlacementAccess.Unavailable }
        assertEquals(layout(owner, "initial"), offline.snapshot)
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(requireNotNull(offline.snapshot), visibilityEdit()))
        assertNoRequests()

        getReply.set(MockResponse().setBody("""{"layout":[],"recommendation":{}}"""))
        invalidate("malformed")
        request("GET")
        assertEquals(layout(owner, "initial"), reader.state.first { it.access == UIPlacementAccess.Unavailable }.snapshot)

        getReply.set(MockResponse().setBody(body(owner, "updated")))
        invalidate("updated")
        request("GET")
        assertEquals(layout(owner, "updated"), ready())
    }

    @Test fun publicPresentationUsesTheSameViewForReadsAndWrites() = withHub(presentation = true) {
        val view = "?view=ui_placements_entry_presentation_v1"
        request("GET", view)
        val preview = ready()
        assertTrue(preview.entryPresentation)
        val operation = UIPlacementSetEntryVariant(target = model, variant = UIPlacementEntryVariantID("compact"))
        patchReply.set(receipt("saved"))
        getReply.set(MockResponse().setBody(body(owner, "saved")))
        assertEquals(UIPlacementEditResult.Saved, reader.edit(preview, UIPlacementBatchEdit(listOf(operation))))
        val patch = JsonCodec.decodeFromString<UIPlacementPatch>(request("PATCH", view).body.readUtf8())
        assertEquals(operation, patch.operations.single())
        request("GET", view)
        assertTrue(ready().entryPresentation)
        assertEquals(UIPlacementRevision("saved"), ready().layout.revision)
        assertNoRequests()
    }

    @Test fun oldPublicViewRejectsPresentationBatchesBeforeSending() = withHub {
        request("GET")
        val preview = ready()
        val reset = UIPlacementClearOverride(target = model, leaf = UIPlacementLeaf.EntryVariant)
        val batch = UIPlacementBatchEdit(visibilityEdit().patch(preview).operations + reset)
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(preview, batch))
        assertEquals(preview, ready())
        assertNoRequests()
    }

    @Test fun privateRequestsStayOnV1EvenWhenThePublicOwnerSupportsPresentation() =
        withHub(privateManager = "work", presentation = true) {
            request("GET")
            val preview = ready()
            assertEquals(false, preview.entryPresentation)
            patchReply.set(MockResponse().setResponseCode(503))
            assertEquals(UIPlacementEditResult.Unavailable, reader.edit(preview, promptEdit()))
            request("PATCH")
            assertNoRequests()
        }

    @Test fun aLateAssistantUnlocksThePublicLayoutWithoutAReconnect() = withHub(capable = false, announceOwner = true) {
        assertEquals(UIPlacementAccess.Unavailable, reader.state.first { it.access != UIPlacementAccess.Loading }.access)
        assertNoRequests()

        featuresChanged(UIPlacementsFeature, "example")
        request("GET")
        assertEquals(UIPlacementRevision("initial"), ready().layout.revision)
        assertEquals(setOf(UIPlacementsFeature, "example"), features())
        assertNoRequests()
    }

    @Test fun aLeavingAssistantKeepsTheLayoutReadOnlyUntilItIsBack() = withHub(presentation = true) {
        val view = "?view=$UIPlacementEntryPresentationFeature"
        request("GET", view)
        val shown = ready()

        featuresChanged()
        val away = reader.state.first { it.access == UIPlacementAccess.Unavailable }
        assertEquals(shown, away.snapshot)
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(shown, visibilityEdit()))
        assertNoRequests()

        getReply.set(MockResponse().setBody(body(owner, "back")))
        featuresChanged(UIPlacementsFeature, UIPlacementEntryPresentationFeature)
        request("GET", view)
        assertEquals(UIPlacementRevision("back"), reader.state.first {
            assertNotNull(it.snapshot)
            it.access == UIPlacementAccess.Ready
        }.snapshot?.layout?.revision)
        assertNoRequests()
    }

    @Test fun otherFeaturesNeitherReadTheLayoutAgainNorEndAnEdit() = withHub {
        request("GET")
        val preview = ready()
        patchReply.set(receipt("saved").setHeadersDelay(500, TimeUnit.MILLISECONDS))
        getReply.set(MockResponse().setBody(body(owner, "saved")))
        coroutineScope {
            val saving = async { reader.edit(preview, visibilityEdit()) }
            request("PATCH")
            featuresChanged(UIPlacementsFeature, "example")
            assertTrue("example" in features("example"))
            assertEquals(UIPlacementEditResult.Saved, saving.await())
        }
        request("GET") // the write's own reread
        assertEquals(UIPlacementRevision("saved"), ready().layout.revision)
        featuresChanged(UIPlacementsFeature)
        assertEquals(setOf(UIPlacementsFeature), connection.serverFeatures.first { "example" !in it })
        assertEquals(UIPlacementAccess.Ready, reader.state.value.access)
        assertNoRequests()
    }

    @Test fun theSocketsIdentityDoesNotChangeWithItsFeatures() = withHub(capable = false, announceOwner = true) {
        val socket = connection.currentHello.first { it != null }
        featuresChanged(UIPlacementsFeature)
        ready()
        assertSame(socket, connection.currentHello.value)
        assertEquals(listOf(UIPlacementsFeature), connection.offeredHello.value?.hello?.features)
    }

    @Test fun presentationAloneCannotEnablePublicPlacements() = runTest {
        val connection = TestConnection()
        val reader = UIPlacementsReader(backgroundScope, connection, null, { _, _, _ -> error("Unexpected PATCH") }) { _, _ ->
            error("Unexpected GET")
        }
        connection.currentHello.value = SocketHello(1, Hello(hubId = owner.hubScope, uiPlacementsOwner = owner,
            features = listOf("ui_placements_entry_presentation_v1")))
        runCurrent()
        assertEquals(UIPlacementAccess.Unavailable, reader.state.value.access)
    }

    @Test fun writesThePreviewedOwnerAndRevisionThenRereadsAuthoritativeSnapshot() = withHub {
        request("GET")
        val preview = ready()
        patchReply.set(receipt("saved"))
        getReply.set(MockResponse().setBody(
            JsonCodec.encodeToString(
                UIPlacementSnapshot.serializer(),
                layout(owner, "saved").copy(recommendation = UIPlacementRecommendation(digest = "authoritative-digest")),
            ),
        ))
        val edit = visibilityEdit(adoptBinding = true)
        assertEquals(UIPlacementEditResult.Saved, reader.edit(preview, edit))

        val body = request("PATCH").body.readUtf8()
        val patch = JsonCodec.decodeFromString<UIPlacementPatch>(body)
        assertEquals(preview.layout.owner, patch.owner)
        assertEquals(preview.layout.revision, patch.revision)
        val adoption = patch.operations[0] as UIPlacementAdoptRecommendation
        assertEquals(preview.layout.revision, adoption.revision)
        assertEquals(preview.recommendation.digest, adoption.recommendationDigest)
        assertEquals(edit.target, adoption.confirmed.single().target)
        val visibility = patch.operations[1] as UIPlacementSetVisibility
        assertEquals(edit.target, visibility.target)
        assertEquals(UIPlacementVisibility.Pinned, visibility.visibility)
        request("GET")
        val authoritative = ready()
        assertEquals(UIPlacementRevision("saved"), authoritative.layout.revision)
        assertEquals("authoritative-digest", authoritative.recommendation.digest)
        assertNoRequests()
    }

    @Test fun bothCodedConflictsAndAnUncoded409ReadOnceWithoutReplaying() = withHub {
        request("GET")
        val rejections = listOf(
            MockResponse().setResponseCode(409),
            MockResponse().setResponseCode(400).setBody("""{"code":"revision_conflict","reread":true}"""),
            MockResponse().setResponseCode(400).setBody("""{"code":"recommendation_conflict","reread":true}"""),
        )
        rejections.forEachIndexed { index, reply ->
            val preview = ready()
            val revision = "current-$index"
            patchReply.set(reply)
            getReply.set(MockResponse().setBody(body(owner, revision)))
            assertEquals(UIPlacementEditResult.Conflict, reader.edit(preview, visibilityEdit(adoptBinding = true)))
            request("PATCH")
            request("GET")
            assertEquals(UIPlacementRevision(revision), ready().layout.revision)
            assertEquals(UIPlacementEditResult.Conflict, reader.edit(preview, visibilityEdit()))
            assertNoRequests()
        }
        patchReply.set(receipt("new-choice"))
        getReply.set(MockResponse().setBody(body(owner, "new-choice")))
        assertEquals(UIPlacementEditResult.Saved, reader.edit(ready(), visibilityEdit()))
        request("PATCH")
        request("GET")
        assertEquals(UIPlacementRevision("new-choice"), ready().layout.revision)
        assertNoRequests()
    }

    @Test fun groupedAdoptionReadbackAlignsTheProtectedUndoMarkerWithTheCommitRevision() = withHub {
        getReply.set(MockResponse().setBody(body(owner, "base")))
        request("GET")
        val preview = ready()
        patchReply.set(MockResponse().setBody(JsonCodec.encodeToString(UIPlacementReceipt.serializer(),
            UIPlacementReceipt(
                layout(owner, "adopted").layout,
                UIPlacementProtectedUndo(
                    revision = UIPlacementRevision("adopted"),
                    scopes = listOf(UIPlacementScope("global")),
                ),
            ))))
        getReply.set(MockResponse().setBody(bodyWithUndo(owner, "adopted", "adopted")))
        assertEquals(UIPlacementEditResult.Saved, reader.edit(preview, visibilityEdit(adoptBinding = true)))

        val patch = JsonCodec.decodeFromString<UIPlacementPatch>(request("PATCH").body.readUtf8())
        assertTrue(patch.operations.any { it is UIPlacementAdoptRecommendation })
        request("GET")
        val after = ready()
        assertEquals(UIPlacementRevision("adopted"), after.layout.revision)
        assertEquals(UIPlacementRevision("adopted"), after.protectedUndo?.revision)
        assertEquals(listOf(UIPlacementScope("global")), after.protectedUndo?.scopes)
        // The marker must be bound to the exact revision the projection and subsequent undo use.
        assertEquals(after.layout.revision, after.protectedUndo?.revision)
        assertNoRequests()
    }

    @Test fun serverRecommendationPlanFetchesNegotiatedViewAndAppliesOpaqueKeys() = withHub(
        presentation = true,
        plan = true,
    ) {
        val client = UIPlacementScope("android:compact")
        val previewSnapshot = UIPlacementSnapshot(
            layout = UIPlacementLayout(owner = owner, revision = UIPlacementRevision("base")),
            recommendation = UIPlacementRecommendation(digest = "digest-overall"),
        )
        getReply.set(MockResponse().setBody(JsonCodec.encodeToString(UIPlacementSnapshot.serializer(), previewSnapshot)))
        request("GET", "?view=ui_placements_entry_presentation_v1")
        val preview = ready()
        assertTrue(preview.planSupported)

        val serverPlan = UIPlacementPlan(
            owner = owner,
            revision = UIPlacementRevision("base"),
            scope = client,
            source = UIPlacementPlanSource(kind = UIPlacementPlanSourceKind.Recommendation),
            planDigest = "plan-digest-rec-1",
            changes = listOf(
                UIPlacementPlanChange(
                    key = "opaque/change#1",
                    regionId = UIPlacementRegionID("core/conversation.header"),
                    id = UIPlacementID("core/conversation.files"),
                    leaf = UIPlacementLeaf.Visibility,
                    writeScope = client,
                    current = UIPlacementPlanValue(visibility = UIPlacementVisibility.Pinned),
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.More),
                    state = UIPlacementPlanChangeState.Update,
                ),
            ),
            timelineChanges = listOf(
                UIPlacementTimelinePlanChange(
                    key = "opaque/timeline#2",
                    classId = UIPlacementTimelineClassID.ModeChange,
                    writeScope = UIPlacementScope("global"),
                    current = UIPlacementTimelinePosition.Outside,
                    target = UIPlacementTimelinePosition.Inside,
                    state = UIPlacementPlanChangeState.New,
                ),
            ),
        )
        planReply.set(MockResponse().setBody(JsonCodec.encodeToString(UIPlacementPlan.serializer(), serverPlan)))
        val fetched = requireNotNull(
            reader.fetchPlan(client, UIPlacementPlanSource(kind = UIPlacementPlanSourceKind.Recommendation)),
        )
        assertEquals(serverPlan, fetched)
        val planReq = planRequest()
        assertEquals("GET", planReq.method)
        assertEquals(
            "/api/v1/navigation/placements/plan?scope=android%3Acompact&source=recommendation&view=ui_placements_entry_presentation_v1",
            planReq.path,
        )

        patchReply.set(MockResponse().setBody(JsonCodec.encodeToString(UIPlacementReceipt.serializer(),
            UIPlacementReceipt(
                layout(owner, "overall").layout,
                UIPlacementProtectedUndo(revision = UIPlacementRevision("overall")),
            ))))
        getReply.set(MockResponse().setBody(JsonCodec.encodeToString(UIPlacementSnapshot.serializer(),
            layout(owner, "overall").copy(protectedUndo = UIPlacementProtectedUndo(revision = UIPlacementRevision("overall"))))))
        val selected = listOf("opaque/change#1", "opaque/timeline#2")
        assertEquals(
            UIPlacementEditResult.Saved,
            reader.edit(preview, UIPlacementApplyPlanEdit(fetched, selected)),
        )

        val patch = JsonCodec.decodeFromString<UIPlacementPatch>(
            request("PATCH", "?view=ui_placements_entry_presentation_v1").body.readUtf8(),
        )
        assertNull(patch.presetId)
        assertEquals(UIPlacementRevision("base"), patch.revision)
        val applyOp = patch.operations.single() as UIPlacementApplyPlan
        assertEquals("plan-digest-rec-1", applyOp.planDigest)
        assertEquals(UIPlacementPlanSourceKind.Recommendation, applyOp.source.kind)
        assertEquals(selected, applyOp.selected)

        request("GET", "?view=ui_placements_entry_presentation_v1")
        val after = ready()
        assertEquals(UIPlacementRevision("overall"), after.layout.revision)
        assertEquals(UIPlacementRevision("overall"), after.protectedUndo?.revision)
        assertTrue(after.planSupported)
        assertNoRequests()
    }

    @Test fun presetPlanQueriesNamedPresetAndAppliesServerPlanWithProtectedUndo() = withHub(plan = true) {
        val presetId = CompactFocusPresetId
        val client = UIPlacementScope("android:compact")
        val presetSnapshot = UIPlacementSnapshot(
            layout = UIPlacementLayout(owner, UIPlacementRevision("base")),
            recommendation = UIPlacementRecommendation(
                digest = "digest-1",
                presets = listOf(UIPlacementPreset(id = presetId)),
            ),
        )
        getReply.set(MockResponse().setBody(JsonCodec.encodeToString(UIPlacementSnapshot.serializer(), presetSnapshot)))
        request("GET")
        val preview = ready()
        assertTrue(preview.planSupported)

        val serverPlan = UIPlacementPlan(
            owner = owner,
            revision = UIPlacementRevision("base"),
            scope = client,
            source = UIPlacementPlanSource(kind = UIPlacementPlanSourceKind.Preset, presetId = presetId),
            planDigest = "plan-digest-preset-1",
            changes = listOf(
                UIPlacementPlanChange(
                    key = "core/conversation.header::limit",
                    regionId = UIPlacementRegionID("core/conversation.header"),
                    leaf = UIPlacementLeaf.Limit,
                    writeScope = client,
                    current = UIPlacementPlanValue(limit = 4),
                    target = UIPlacementPlanValue(limit = 2),
                    state = UIPlacementPlanChangeState.Update,
                ),
            ),
            timelineChanges = listOf(
                UIPlacementTimelinePlanChange(
                    key = "timeline:patrol_followup:position",
                    classId = UIPlacementTimelineClassID.PatrolFollowup,
                    writeScope = UIPlacementScope("global"),
                    target = UIPlacementTimelinePosition.Inside,
                    state = UIPlacementPlanChangeState.New,
                ),
            ),
        )
        planReply.set(MockResponse().setBody(JsonCodec.encodeToString(UIPlacementPlan.serializer(), serverPlan)))
        val fetched = requireNotNull(
            reader.fetchPlan(client, UIPlacementPlanSource(UIPlacementPlanSourceKind.Preset, presetId)),
        )
        val planReq = planRequest()
        assertEquals(
            "/api/v1/navigation/placements/plan?scope=android%3Acompact&source=preset&preset=compact_focus",
            planReq.path,
        )

        val presetReceipt = MockResponse().setBody(
            JsonCodec.encodeToString(
                UIPlacementReceipt.serializer(),
                UIPlacementReceipt(
                    layout(owner, "applied").layout,
                    UIPlacementProtectedUndo(
                        revision = UIPlacementRevision("applied"),
                        presetId = presetId,
                    ),
                ),
            ),
        )
        patchReply.set(presetReceipt)
        getReply.set(MockResponse().setBody(JsonCodec.encodeToString(
            UIPlacementSnapshot.serializer(),
            presetSnapshot.copy(
                layout = layout(owner, "applied").layout,
                protectedUndo = UIPlacementProtectedUndo(
                    revision = UIPlacementRevision("applied"),
                    presetId = presetId,
                ),
            ),
        )))
        val selected = listOf("core/conversation.header::limit", "timeline:patrol_followup:position")
        assertEquals(UIPlacementEditResult.Saved, reader.edit(preview, UIPlacementApplyPlanEdit(fetched, selected)))

        val rawPatch = request("PATCH").body.readUtf8()
        val patch = JsonCodec.decodeFromString<UIPlacementPatch>(rawPatch)
        assertNull(patch.presetId)
        assertEquals(UIPlacementRevision("base"), patch.revision)
        val applyOp = patch.operations.single() as UIPlacementApplyPlan
        assertEquals(UIPlacementPlanSourceKind.Preset, applyOp.source.kind)
        assertEquals(presetId, applyOp.source.presetId)
        assertEquals(selected, applyOp.selected)

        request("GET")
        val after = ready()
        assertEquals(presetId, after.protectedUndo?.presetId)
        assertNoRequests()
    }

    @Test fun planConflictRereadsOnceWithoutReplaying() = withHub(plan = true) {
        request("GET")
        val preview = ready()
        val stalePlan = UIPlacementPlan(
            owner = owner,
            revision = preview.layout.revision,
            scope = UIPlacementScope("android:compact"),
            source = UIPlacementPlanSource(UIPlacementPlanSourceKind.Recommendation),
            planDigest = "stale-digest",
        )
        patchReply.set(MockResponse().setResponseCode(409)
            .setBody("""{"code":"plan_conflict","reread":true}"""))
        getReply.set(MockResponse().setBody(body(owner, "reconciled")))

        assertEquals(
            UIPlacementEditResult.Conflict,
            reader.edit(preview, UIPlacementApplyPlanEdit(stalePlan, listOf("opaque-key"))),
        )
        request("PATCH")
        request("GET")
        assertEquals(UIPlacementRevision("reconciled"), ready().layout.revision)
        assertNoRequests()
    }

    @Test fun applyPlanRevisionConflictTooLargeAndUnknownOutcomesMatchServerContract() = withHub(plan = true) {
        request("GET")
        val initial = ready()
        val samplePlan = UIPlacementPlan(
            owner = owner,
            revision = initial.layout.revision,
            scope = UIPlacementScope("android:compact"),
            source = UIPlacementPlanSource(UIPlacementPlanSourceKind.Recommendation),
            planDigest = "plan-digest-1",
        )

        // 1. Expired plan (409 revision_conflict with reread=true) -> Conflict + single reread, no replay.
        patchReply.set(MockResponse().setResponseCode(409)
            .setBody("""{"code":"revision_conflict","reread":true}"""))
        getReply.set(MockResponse().setBody(body(owner, "rev-after-conflict")))
        assertEquals(
            UIPlacementEditResult.Conflict,
            reader.edit(initial, UIPlacementApplyPlanEdit(samplePlan, listOf("k1"))),
        )
        request("PATCH")
        request("GET")
        val afterConflict = ready()
        assertEquals(UIPlacementRevision("rev-after-conflict"), afterConflict.layout.revision)

        // 2. Over-limit (413 too_large) -> TooLarge + single reread, stays Ready without replay.
        patchReply.set(MockResponse().setResponseCode(413)
            .setBody("""{"code":"too_large","error":"Request Entity Too Large"}"""))
        getReply.set(MockResponse().setBody(body(owner, "rev-after-conflict")))
        val tooLargePlan = samplePlan.copy(revision = afterConflict.layout.revision)
        assertEquals(
            UIPlacementEditResult.TooLarge,
            reader.edit(afterConflict, UIPlacementApplyPlanEdit(tooLargePlan, listOf("k1"))),
        )
        request("PATCH")
        request("GET")
        val afterTooLarge = ready()
        assertEquals(UIPlacementRevision("rev-after-conflict"), afterTooLarge.layout.revision)

        // 3. Unknown outcome (500 after server already committed) -> Failed + single reread converges without replay.
        patchReply.set(MockResponse().setResponseCode(500).setBody("""{"error":"upstream timeout"}"""))
        getReply.set(MockResponse().setBody(body(owner, "rev-committed-despite-500")))
        assertEquals(
            UIPlacementEditResult.Failed,
            reader.edit(afterTooLarge, UIPlacementApplyPlanEdit(tooLargePlan, listOf("k1"))),
        )
        request("PATCH")
        request("GET")
        assertEquals(UIPlacementRevision("rev-committed-despite-500"), ready().layout.revision)
        assertNoRequests()
    }

    @Test fun fetchPlanNegotiatesTimelineWithoutResolvedAndRejectsMismatchedScopeOrSource() = withHub(
        presentation = true,
        plan = true,
        extraFeatures = listOf("ui_placements_resolved_v1", "ui_placements_timeline_v1"),
    ) {
        request("GET", "?view=ui_placements_entry_presentation_v1&resolved=android&timeline=1")
        val preview = ready()
        val scope = UIPlacementScope("android:compact")
        val source = UIPlacementPlanSource(UIPlacementPlanSourceKind.Recommendation)

        // Mismatched scope is rejected as null.
        val wrongScopePlan = UIPlacementPlan(
            owner = owner,
            revision = preview.layout.revision,
            scope = UIPlacementScope("android:regular"),
            source = source,
            planDigest = "digest-mismatch",
        )
        planReply.set(MockResponse().setBody(JsonCodec.encodeToString(UIPlacementPlan.serializer(), wrongScopePlan)))
        assertNull(reader.fetchPlan(scope, source))
        val planReq1 = planRequest()
        assertEquals(
            "/api/v1/navigation/placements/plan?scope=android%3Acompact&source=recommendation&view=ui_placements_entry_presentation_v1&timeline=1",
            planReq1.path,
        )

        // Mismatched source is rejected as null.
        val wrongSourcePlan = wrongScopePlan.copy(
            scope = scope,
            source = UIPlacementPlanSource(UIPlacementPlanSourceKind.Preset, UIPlacementPresetID("compact_focus")),
        )
        planReply.set(MockResponse().setBody(JsonCodec.encodeToString(UIPlacementPlan.serializer(), wrongSourcePlan)))
        assertNull(reader.fetchPlan(scope, source))
        planRequest()
        assertNoRequests()
    }

    @Test fun oldHubWithoutPlanFeatureReturnsNullPlanAndKeepsSingleItemEditsWorking() = withHub(plan = false) {
        request("GET")
        val preview = ready()
        assertFalse(preview.planSupported)

        // Never probes /plan when ui_placements_plan_v1 is not negotiated.
        assertNull(
            reader.fetchPlan(
                UIPlacementScope("android:compact"),
                UIPlacementPlanSource(UIPlacementPlanSourceKind.Recommendation),
            ),
        )
        val dummyPlan = UIPlacementPlan(
            owner = owner,
            revision = preview.layout.revision,
            scope = UIPlacementScope("android:compact"),
            source = UIPlacementPlanSource(UIPlacementPlanSourceKind.Recommendation),
            planDigest = "d",
        )
        assertEquals(
            UIPlacementEditResult.Unavailable,
            reader.edit(preview, UIPlacementApplyPlanEdit(dummyPlan, listOf("k"))),
        )
        assertNoRequests()

        // Single-item editing remains fully operational on old Hubs.
        patchReply.set(receipt("single-item-saved"))
        getReply.set(MockResponse().setBody(body(owner, "single-item-saved")))
        assertEquals(UIPlacementEditResult.Saved, reader.edit(preview, visibilityEdit()))
        request("PATCH")
        request("GET")
        assertEquals(UIPlacementRevision("single-item-saved"), ready().layout.revision)
        assertNoRequests()
    }

    @Test fun sameManagerAdoptThenUndoRereadsAuthoritativeStateAfterEachWrite() = withHub {
        getReply.set(MockResponse().setBody(body(owner, "base")))
        request("GET")
        val base = ready()

        // Grouped adoption commits at "adopted" and returns the bound marker.
        patchReply.set(MockResponse().setBody(JsonCodec.encodeToString(UIPlacementReceipt.serializer(),
            UIPlacementReceipt(layout(owner, "adopted").layout,
                UIPlacementProtectedUndo(UIPlacementRevision("adopted"))))))
        getReply.set(MockResponse().setBody(JsonCodec.encodeToString(UIPlacementSnapshot.serializer(),
            layout(owner, "adopted").copy(protectedUndo = UIPlacementProtectedUndo(UIPlacementRevision("adopted"))))))
        assertEquals(UIPlacementEditResult.Saved, reader.edit(base, visibilityEdit(adoptBinding = true)))
        val adoptPatch = JsonCodec.decodeFromString<UIPlacementPatch>(request("PATCH").body.readUtf8())
        assertTrue(adoptPatch.operations.any { it is UIPlacementAdoptRecommendation })
        request("GET")
        val adopted = ready()
        assertEquals(UIPlacementRevision("adopted"), adopted.layout.revision)
        assertEquals(UIPlacementRevision("adopted"), adopted.protectedUndo?.revision)

        // Undo from that same reader state restores the pre-image at "restored" with no marker.
        patchReply.set(receipt("restored"))
        getReply.set(MockResponse().setBody(body(owner, "restored")))
        assertEquals(UIPlacementEditResult.Saved,
            reader.edit(adopted, UIPlacementGroupedUndoEdit(requireNotNull(adopted.protectedUndo).revision)))
        val undoPatch = JsonCodec.decodeFromString<UIPlacementPatch>(request("PATCH").body.readUtf8())
        assertEquals(UIPlacementRevision("adopted"), undoPatch.revision)
        assertEquals(UIPlacementUndoGroupedAdoption(revision = UIPlacementRevision("adopted")),
            undoPatch.operations.single())
        request("GET")
        val restored = ready()
        assertEquals(UIPlacementRevision("restored"), restored.layout.revision)
        assertNull(restored.protectedUndo)
        assertNoRequests()
    }

    @Test fun protectedUndoRestoresThePreAdoptionSnapshotAndClearsTheMarker() = withHub {
        getReply.set(MockResponse().setBody(bodyWithUndo(owner, "adopted", "adopted")))
        request("GET")
        val preview = ready()
        assertEquals(UIPlacementRevision("adopted"), preview.protectedUndo?.revision)

        // The undo receipt carries the exact pre-adoption image under a fresh revision and no marker.
        patchReply.set(receipt("restored"))
        getReply.set(MockResponse().setBody(body(owner, "restored")))
        val outcome = reader.edit(preview, UIPlacementGroupedUndoEdit(requireNotNull(preview.protectedUndo).revision))
        assertEquals(UIPlacementEditResult.Saved, outcome)

        val patch = JsonCodec.decodeFromString<UIPlacementPatch>(request("PATCH").body.readUtf8())
        assertEquals(UIPlacementRevision("adopted"), patch.revision)
        assertEquals(
            UIPlacementUndoGroupedAdoption(revision = UIPlacementRevision("adopted")),
            patch.operations.single(),
        )
        request("GET")
        val restored = ready()
        assertEquals(UIPlacementRevision("restored"), restored.layout.revision)
        assertNull(restored.protectedUndo)
        assertNoRequests()
    }

    @Test fun staleProtectedUndoConflictRereadsTheNewestSnapshotWithoutReplaying() = withHub {
        getReply.set(MockResponse().setBody(bodyWithUndo(owner, "adopted", "adopted")))
        request("GET")
        val stale = ready()

        patchReply.set(MockResponse().setResponseCode(409)
            .setBody("""{"code":"revision_conflict","reread":true}"""))
        // A concurrent edit advanced the revision; its read no longer carries the stale marker.
        getReply.set(MockResponse().setBody(body(owner, "concurrent")))
        assertEquals(UIPlacementEditResult.Conflict,
            reader.edit(stale, UIPlacementGroupedUndoEdit(UIPlacementRevision("adopted"))))

        val patch = JsonCodec.decodeFromString<UIPlacementPatch>(request("PATCH").body.readUtf8())
        assertEquals(UIPlacementRevision("adopted"), patch.revision)
        assertEquals(UIPlacementUndoGroupedAdoption(revision = UIPlacementRevision("adopted")), patch.operations.single())
        request("GET")
        val newest = ready()
        assertEquals(UIPlacementRevision("concurrent"), newest.layout.revision)
        assertNull(newest.protectedUndo)

        // The stale preview is no longer the shown snapshot, so it cannot overwrite the newer edit.
        assertEquals(UIPlacementEditResult.Conflict,
            reader.edit(stale, UIPlacementGroupedUndoEdit(UIPlacementRevision("adopted"))))
        assertNoRequests()
    }

    @Test fun oldHubReadStateOmittingProtectedUndoLoadsReadyWithNoMarker() = withHub {
        // The GET shape predates protected_undo but still carries the canonical layout and recommendation.
        getReply.set(MockResponse().setBody("""
            {"layout":{"owner":${ownerJson(owner)},"revision":"legacy","baseline":[],"overrides":[]},
             "recommendation":{"digest":"legacy-digest","baseline":[]},"effective":[]}
        """.trimIndent()))
        request("GET")
        val snapshot = ready()
        assertEquals(UIPlacementRevision("legacy"), snapshot.layout.revision)
        assertEquals("legacy-digest", snapshot.recommendation.digest)
        assertNull(snapshot.protectedUndo)
        // An old Hub receipt without the marker must not leave a marker from a previous read.
        patchReply.set(receipt("legacy-next"))
        getReply.set(MockResponse().setBody("""
            {"layout":{"owner":${ownerJson(owner)},"revision":"legacy-next","baseline":[],"overrides":[]},
             "recommendation":{"digest":"legacy-digest","baseline":[]},"effective":[]}
        """.trimIndent()))
        assertEquals(UIPlacementEditResult.Saved, reader.edit(snapshot, visibilityEdit()))
        request("PATCH")
        request("GET")
        assertNull(ready().protectedUndo)
        assertNoRequests()
    }

    @Test fun postWriteRereadRetainsImmediatePreviewUntilAuthoritativeGetCompletesWithoutNotification() = runTest {
        val connection = TestConnection()
        val postWriteRead = CompletableDeferred<UIPlacementSnapshot>()
        val reads = mutableListOf<UIPlacementOwnerRef>()
        val reader = UIPlacementsReader(
            backgroundScope,
            connection,
            null,
            { _, target, _ ->
                UIPlacementReceipt(
                    layout(target, "r2").layout,
                    UIPlacementProtectedUndo(revision = UIPlacementRevision("r2")),
                )
            },
        ) { _, target ->
            reads.add(target)
            if (reads.size == 1) layout(target, "r1") else postWriteRead.await()
        }

        connection.announce(1, owner)
        runCurrent()
        val initial = requireNotNull(reader.state.value.snapshot)
        assertEquals(UIPlacementRevision("r1"), initial.layout.revision)

        // No WebSocket invalidation ever arrives; the write must still trigger an authoritative GET for the same owner.
        val editing = async { reader.edit(initial, visibilityEdit()) }
        runCurrent()
        assertEquals(2, reads.size)
        assertEquals(owner, reads.last())
        // While the follow-up GET is still in flight, the immediate preview stays visible.
        val previewDuringReread = requireNotNull(reader.state.value.snapshot)
        assertEquals(UIPlacementRevision("r2"), previewDuringReread.layout.revision)
        assertEquals(UIPlacementRevision("r2"), previewDuringReread.protectedUndo?.revision)
        assertEquals("recommended", previewDuringReread.recommendation.digest)
        assertEquals(UIPlacementAccess.Saving, reader.state.value.access)

        val authoritative = layout(owner, "r2").copy(
            recommendation = UIPlacementRecommendation(digest = "authoritative-after-write"),
            protectedUndo = UIPlacementProtectedUndo(revision = UIPlacementRevision("r2")),
        )
        postWriteRead.complete(authoritative)
        runCurrent()
        assertEquals(UIPlacementEditResult.Saved, editing.await())
        assertEquals(UIPlacementAccess.Ready, reader.state.value.access)
        assertEquals(authoritative, reader.state.value.snapshot)
    }

    @Test fun sameRevisionInvalidationNeverBlocksPostWriteRereadOrRecoveryAfterFailedReread() = runTest {
        val connection = TestConnection()
        val patchGate = CompletableDeferred<Unit>()
        val reads = mutableListOf<Int>()
        var failSecondRead = true
        val reader = UIPlacementsReader(
            backgroundScope,
            connection,
            null,
            { _, target, _ ->
                patchGate.await()
                UIPlacementReceipt(layout(target, "r2").layout)
            },
        ) { _, target ->
            reads.add(reads.size + 1)
            when (reads.size) {
                1 -> layout(target, "r1")
                2 -> if (failSecondRead) null else layout(target, "r2")
                else -> layout(target, "r2").copy(
                    recommendation = UIPlacementRecommendation(digest = "recovered-r2"),
                )
            }
        }

        connection.announce(1, owner)
        runCurrent()
        val initial = requireNotNull(reader.state.value.snapshot)

        val editing = async { reader.edit(initial, visibilityEdit()) }
        runCurrent()
        // Same-revision notification arrives before PATCH finishes.
        connection.events.emit(change(owner, "r2"))
        patchGate.complete(Unit)
        runCurrent()
        // The post-write GET ran (read #2) and failed, then the queued same-revision notification was NOT skipped
        // because the preview was not authoritative yet, so read #3 ran and recovered the authoritative snapshot.
        assertEquals(UIPlacementEditResult.Saved, editing.await())
        assertEquals(listOf(1, 2, 3), reads)
        assertEquals(UIPlacementAccess.Ready, reader.state.value.access)
        assertEquals("recovered-r2", reader.state.value.snapshot?.recommendation?.digest)

        // Once authoritative r2 is in place, a duplicate same-revision notification is skipped.
        connection.events.emit(change(owner, "r2"))
        runCurrent()
        assertEquals(listOf(1, 2, 3), reads)
    }

    @Test fun sameRevisionNotificationAfterFailedPostWriteRereadStillTriggersAuthoritativeRead() = runTest {
        val connection = TestConnection()
        var readCount = 0
        val reader = UIPlacementsReader(
            backgroundScope,
            connection,
            null,
            { _, target, _ -> UIPlacementReceipt(layout(target, "r2").layout) },
        ) { _, target ->
            readCount++
            when (readCount) {
                1 -> layout(target, "r1")
                2 -> null // Simulate transient failure on post-write reread.
                else -> layout(target, "r2").copy(
                    recommendation = UIPlacementRecommendation(digest = "authoritative-r2"),
                )
            }
        }

        connection.announce(1, owner)
        runCurrent()
        val initial = requireNotNull(reader.state.value.snapshot)
        assertEquals(UIPlacementEditResult.Saved, reader.edit(initial, visibilityEdit()))
        // Immediate preview survives failed reread while access becomes Unavailable.
        assertEquals(UIPlacementAccess.Unavailable, reader.state.value.access)
        assertEquals(UIPlacementRevision("r2"), reader.state.value.snapshot?.layout?.revision)

        // A later same-revision invalidation must NOT be skipped against the receipt-only preview.
        connection.events.emit(change(owner, "r2"))
        runCurrent()
        assertEquals(3, readCount)
        assertEquals(UIPlacementAccess.Ready, reader.state.value.access)
        assertEquals("authoritative-r2", reader.state.value.snapshot?.recommendation?.digest)
    }

    @Test fun outOfOrderInvalidationsDuringWriteStillRereadNewestRevision() = runTest {
        val connection = TestConnection()
        val postWriteRead = CompletableDeferred<UIPlacementSnapshot>()
        val reads = mutableListOf<Int>()
        val reader = UIPlacementsReader(
            backgroundScope,
            connection,
            null,
            { _, target, _ -> UIPlacementReceipt(layout(target, "r2").layout) },
        ) { _, target ->
            reads.add(reads.size + 1)
            when (reads.size) {
                1 -> layout(target, "r1")
                2 -> postWriteRead.await()
                3 -> layout(target, "r3").copy(recommendation = UIPlacementRecommendation(digest = "newest-r3"))
                else -> layout(target, "r3").copy(recommendation = UIPlacementRecommendation(digest = "newest-r3"))
            }
        }

        connection.announce(1, owner)
        runCurrent()
        val initial = requireNotNull(reader.state.value.snapshot)
        val editing = async { reader.edit(initial, visibilityEdit()) }
        runCurrent()

        // While the post-write GET is in flight, notifications arrive out of order: r3 then r2 (after an earlier
        // event is already waiting on the request mutex, r3 and r2 coalesce inside pendingRefresh). Even though the
        // last arrived hint equals r2, the reader must not downgrade to skipping r2.
        connection.events.emit(change(owner, "r3"))
        connection.events.emit(change(owner, "r2"))
        postWriteRead.complete(layout(owner, "r2"))
        runCurrent()
        assertEquals(UIPlacementEditResult.Saved, editing.await())
        assertTrue(reads.size >= 3)
        assertEquals(UIPlacementRevision("r3"), reader.state.value.snapshot?.layout?.revision)
        assertEquals("newest-r3", reader.state.value.snapshot?.recommendation?.digest)

        // A stale r1 notification arriving late triggers a read that keeps authoritative r3.
        val beforeStale = reads.size
        connection.events.emit(change(owner, "r1"))
        runCurrent()
        assertEquals(beforeStale + 1, reads.size)
        assertEquals(UIPlacementRevision("r3"), reader.state.value.snapshot?.layout?.revision)
    }

    @Test fun coalescedOutOfOrderRevisionsWhileBusyUpgradeToForcedReread() = runTest {
        val connection = TestConnection()
        val firstRead = CompletableDeferred<UIPlacementSnapshot>()
        var readCount = 0
        val reader = UIPlacementsReader(
            backgroundScope,
            connection,
            null,
            { _, _, _ -> error("Unexpected PATCH") },
        ) { _, target ->
            readCount++
            if (readCount == 1) firstRead.await()
            else layout(target, "r3").copy(recommendation = UIPlacementRecommendation(digest = "r3-authoritative"))
        }

        connection.announce(1, owner)
        runCurrent()
        // While read #1 is still in flight, two distinct revisions (r3 then r2) coalesce inside pendingRefresh and
        // must upgrade to Force so r2 matching read #1's reply cannot skip fetching r3.
        connection.events.emit(change(owner, "r3"))
        connection.events.emit(change(owner, "r2"))
        firstRead.complete(layout(owner, "r2"))
        runCurrent()
        assertEquals(2, readCount)
        assertEquals(UIPlacementRevision("r3"), reader.state.value.snapshot?.layout?.revision)
        assertEquals("r3-authoritative", reader.state.value.snapshot?.recommendation?.digest)
    }

    @Test fun explicitRefreshIsNotDowngradedBySameRevisionInvalidation() = runTest {
        val connection = TestConnection()
        val firstRead = CompletableDeferred<UIPlacementSnapshot>()
        var readCount = 0
        val reader = UIPlacementsReader(
            backgroundScope,
            connection,
            null,
            { _, _, _ -> error("Unexpected PATCH") },
        ) { _, target ->
            readCount++
            if (readCount == 1) firstRead.await()
            else layout(target, "r1").copy(recommendation = UIPlacementRecommendation(digest = "forced-refresh"))
        }

        connection.announce(1, owner)
        runCurrent()
        // Explicit refresh queued during an in-flight read, then a same-revision invalidation arrives before loadNext.
        reader.refresh()
        connection.events.emit(change(owner, "r1"))
        firstRead.complete(layout(owner, "r1"))
        runCurrent()
        assertEquals(2, readCount)
        assertEquals("forced-refresh", reader.state.value.snapshot?.recommendation?.digest)
    }

    @Test fun disconnectDuringPostWriteRereadPreservesPreviewAndRecoversOnReconnect() = runTest {
        val connection = TestConnection()
        val oldSocketRead = CompletableDeferred<UIPlacementSnapshot>()
        val reconnectRead = CompletableDeferred<UIPlacementSnapshot>()
        val reads = mutableListOf<Long>()
        val reader = UIPlacementsReader(
            backgroundScope,
            connection,
            null,
            { _, target, _ -> UIPlacementReceipt(layout(target, "r2").layout) },
        ) { socket, target ->
            reads.add(socket.generation)
            when {
                reads.size == 1 -> layout(target, "r1")
                socket.generation == 1L -> withContext(NonCancellable) { oldSocketRead.await() }
                else -> reconnectRead.await()
            }
        }

        connection.announce(1, owner)
        runCurrent()
        val initial = requireNotNull(reader.state.value.snapshot)
        val editing = async { reader.edit(initial, visibilityEdit()) }
        runCurrent()
        // Immediate preview r2 is visible while socket 1's post-write GET is still suspended.
        assertEquals(UIPlacementRevision("r2"), reader.state.value.snapshot?.layout?.revision)

        // Disconnect mid-reread; once socket 1's late non-cancellable response finishes, it is discarded, while the
        // already-committed write still reports Saved.
        connection.currentHello.value = null
        oldSocketRead.complete(layout(owner, "stale-old-socket"))
        runCurrent()
        assertEquals(UIPlacementAccess.Unavailable, reader.state.value.access)
        assertEquals(UIPlacementEditResult.Saved, editing.await())

        // Reconnect on socket 2: cached preview r2 stays visible while socket 2's authoritative GET is in flight.
        connection.announce(2, owner)
        runCurrent()
        assertEquals(UIPlacementAccess.Loading, reader.state.value.access)
        assertEquals(UIPlacementRevision("r2"), reader.state.value.snapshot?.layout?.revision)

        reconnectRead.complete(
            layout(owner, "r2").copy(
                recommendation = UIPlacementRecommendation(digest = "reconnected-authoritative"),
            ),
        )
        runCurrent()
        assertEquals(listOf(1L, 1L, 2L), reads)
        assertEquals(UIPlacementAccess.Ready, reader.state.value.access)
        assertEquals(UIPlacementRevision("r2"), reader.state.value.snapshot?.layout?.revision)
        assertEquals("reconnected-authoritative", reader.state.value.snapshot?.recommendation?.digest)
    }

    @Test fun validReceiptAfterConnectionSwitchReportsSavedWithoutInstallingOrCachingOldData() = runTest {
        val connection = TestConnection()
        val receiptGate = CompletableDeferred<UIPlacementReceipt>()
        val reads = mutableListOf<Long>()
        val reader = UIPlacementsReader(
            backgroundScope,
            connection,
            null,
            { _, _, _ -> withContext(NonCancellable) { receiptGate.await() } },
        ) { socket, target ->
            reads.add(socket.generation)
            if (socket.generation == 1L) layout(target, "r1")
            else layout(target, "r2-socket2").copy(
                recommendation = UIPlacementRecommendation(digest = "socket2-authoritative"),
            )
        }

        connection.announce(1, owner)
        runCurrent()
        val initial = requireNotNull(reader.state.value.snapshot)
        val editing = async { reader.edit(initial, visibilityEdit()) }
        runCurrent()
        assertEquals(UIPlacementAccess.Saving, reader.state.value.access)

        // Connection switches to socket 2 before socket 1's PATCH receipt returns.
        connection.announce(2, owner)
        receiptGate.complete(UIPlacementReceipt(layout(owner, "r2-old-socket").layout))
        runCurrent()
        // Valid receipt reports Saved, never installs or caches old socket's data, and socket 2's GET owns state.
        assertEquals(UIPlacementEditResult.Saved, editing.await())
        assertEquals(listOf(1L, 2L), reads)
        assertEquals(UIPlacementAccess.Ready, reader.state.value.access)
        assertEquals(UIPlacementRevision("r2-socket2"), reader.state.value.snapshot?.layout?.revision)
        assertEquals("socket2-authoritative", reader.state.value.snapshot?.recommendation?.digest)

        // Going offline on socket 3 proves the cache holds socket 2's authoritative snapshot, not socket 1's receipt.
        connection.announce(3, owner, capable = false)
        runCurrent()
        assertEquals(UIPlacementAccess.Unavailable, reader.state.value.access)
        assertEquals(UIPlacementRevision("r2-socket2"), reader.state.value.snapshot?.layout?.revision)
    }

    @Test fun privateWriteRereadsSamePrivateOwnerWithoutCrossingIntoPublicView() =
        withHub(privateManager = "work", presentation = true) {
            request("GET")
            val preview = ready()
            assertEquals(false, preview.entryPresentation)
            val savedPrivate = layout(responseOwner, "private-saved")
            patchReply.set(MockResponse().setBody(JsonCodec.encodeToString(
                UIPlacementReceipt.serializer(),
                UIPlacementReceipt(savedPrivate.layout),
            )))
            getReply.set(MockResponse().setBody(JsonCodec.encodeToString(
                UIPlacementSnapshot.serializer(),
                savedPrivate.copy(recommendation = UIPlacementRecommendation(digest = "private-authoritative")),
            )))
            assertEquals(UIPlacementEditResult.Saved, reader.edit(preview, promptEdit()))
            request("PATCH")
            request("GET")
            val after = ready()
            assertEquals(responseOwner, after.layout.owner)
            assertEquals(UIPlacementRevision("private-saved"), after.layout.revision)
            assertEquals("private-authoritative", after.recommendation.digest)
            assertEquals(false, after.entryPresentation)
            assertNoRequests()
        }

    @Test fun a503DuringSaveKeepsTheLastLayoutAndBlocksWritesUntilAReadSucceeds() = withHub {
        request("GET")
        val preview = ready()
        patchReply.set(MockResponse().setResponseCode(503))
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(preview, visibilityEdit()))
        request("PATCH")
        assertEquals(UIPlacementAccess.Unavailable, reader.state.value.access)
        assertEquals(preview, reader.state.value.snapshot)
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(preview, visibilityEdit()))
        assertNoRequests()

        getReply.set(MockResponse().setBody(body(owner, "back-online")))
        reader.refresh()
        request("GET")
        assertEquals(UIPlacementRevision("back-online"), ready().layout.revision)
    }

    @Test fun a404OnThePublicRouteDropsTheCachedPreviewAndBlocksEdits() = withHub {
        request("GET")
        val previous = ready()
        getReply.set(MockResponse().setResponseCode(404))
        reader.refresh()
        request("GET")
        assertNull(reader.state.first { it.access == UIPlacementAccess.Unsupported }.snapshot)
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(previous, visibilityEdit()))
        assertNoRequests()
    }

    @Test fun historicalHubDoesNotReceivePlacementRequests() = withHub(capable = false) {
        val state = reader.state.first { it.access == UIPlacementAccess.Unsupported }
        assertNull(state.snapshot)
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(layout(owner, "cached"), visibilityEdit()))
        assertNoRequests()
    }

    @Test fun privateReadsRetireAcrossASwitchAndSwitchBackEvenIfBothPicksConflate() = runTest {
        val connection = TestConnection()
        val selected = AssistantManagerChoice
        selected.choose("test-hub", "first", "default")
        try {
            val late = CompletableDeferred<UIPlacementSnapshot>()
            val reads = mutableListOf<UIPlacementOwnerRef>()
            val cancelled = mutableListOf<UIPlacementOwnerRef>()
            val reader = UIPlacementsReader(backgroundScope, connection, selected.current, { _, _, _ -> error("Unexpected PATCH") }) { _, target ->
                reads += target
                when {
                    reads.size == 1 -> withContext(NonCancellable) { late.await() }
                    reads.size == 3 -> try {
                        CompletableDeferred<UIPlacementSnapshot>().await()
                    } finally {
                        cancelled += target
                    }
                    else -> layout(target, "fresh-${reads.size}")
                }
            }
            connection.announce(1, owner)
            runCurrent()
            val first = privateOwner("first")
            val second = privateOwner("second")
            assertEquals(listOf(first), reads)
            val initial = selected.current.value.generation
            selected.pick("second")
            selected.pick("first")
            assertTrue(selected.current.value.generation > initial)
            late.complete(layout(first, "stale"))
            runCurrent()
            assertEquals(listOf(first, first), reads)
            assertEquals(layout(first, "fresh-2"), reader.state.value.snapshot)
            assertEquals(selected.current.value, reader.state.value.assistant)

            connection.events.emit(SavedPromptsEvent("second"))
            connection.events.emit(change(owner, "public"))
            runCurrent()
            assertEquals(2, reads.size)
            connection.events.emit(SavedPromptsEvent("first"))
            runCurrent()
            assertEquals(listOf(first, first, first), reads)

            selected.pick("second")
            runCurrent()
            assertEquals(listOf(first), cancelled)
            assertEquals(layout(second, "fresh-4"), reader.state.value.snapshot)
        } finally {
            selected.reset()
        }
    }

    @Test fun switchingAssistantCancelsTheEditAndLeavesTheNewAssistantUntouched() = runTest {
        val connection = TestConnection()
        val selection = MutableStateFlow(AssistantManagerChoice.Choice("test-hub", "first"))
        val receipt = CompletableDeferred<UIPlacementReceipt>()
        val sent = mutableListOf<UIPlacementOwnerRef>()
        val reader = UIPlacementsReader(backgroundScope, connection, selection, { _, owner, patch ->
            assertEquals(owner, patch.owner)
            sent += owner
            withContext(NonCancellable) { receipt.await() }
        }) { _, owner -> layout(owner, "current") }
        connection.announce(1, owner)
        runCurrent()
        val stale = requireNotNull(reader.state.value.snapshot)
        val saving = async { reader.edit(stale, promptEdit()) }
        runCurrent()
        assertEquals(UIPlacementAccess.Saving, reader.state.value.access)
        selection.value = selection.value.copy(manager = "second", generation = 1)
        receipt.complete(UIPlacementReceipt(layout(privateOwner("first"), "late").layout))
        runCurrent()
        // Valid receipt reports Saved while discarding the retired assistant's data.
        assertEquals(UIPlacementEditResult.Saved, saving.await())
        assertEquals(layout(privateOwner("second"), "current"), reader.state.value.snapshot)
        assertEquals(UIPlacementEditResult.Conflict, reader.edit(stale, promptEdit()))
        assertEquals(listOf(privateOwner("first")), sent)
    }

    @Test fun privateRouteCanWriteWithoutThePublicManagerAndRereadsOnceOnConflict() =
        withHub(capable = false, privateManager = "work", announceOwner = true) {
            request("GET")
            val preview = ready()
            val edit = promptEdit()
            patchReply.set(MockResponse().setResponseCode(409))
            getReply.set(MockResponse().setBody(body(responseOwner, "current")))
            assertEquals(UIPlacementEditResult.Conflict, reader.edit(preview, edit))
            val patch = JsonCodec.decodeFromString<UIPlacementPatch>(request("PATCH").body.readUtf8())
            assertEquals(responseOwner, patch.owner)
            assertEquals(preview.layout.revision, patch.revision)
            val adopt = patch.operations[0] as UIPlacementAdoptRecommendation
            assertEquals(preview.recommendation.digest, adopt.recommendationDigest)
            assertEquals(edit.target, adopt.confirmed.single().target)
            val set = patch.operations[1] as UIPlacementSetVisibility
            assertEquals("android:compact", set.target.scope.raw)
            assertEquals("saved-prompt/fill_draft/one", set.target.id?.raw)
            request("GET")
            assertEquals(layout(responseOwner, "current"), ready())
            assertNoRequests()

            patchReply.set(MockResponse().setResponseCode(503))
            assertEquals(UIPlacementEditResult.Unavailable, reader.edit(ready(), edit))
            request("PATCH")
            assertEquals(UIPlacementAccess.Unavailable, reader.state.value.access)
            assertEquals(UIPlacementEditResult.Unavailable, reader.edit(requireNotNull(reader.state.value.snapshot), edit))
            assertNoRequests()
        }

    @Test fun privateLayoutOnAnOldHubIsReadOnlyAndDoesNotProbeTheRoute() = withHub(capable = false, privateManager = "work") {
        assertNull(reader.state.first { it.access == UIPlacementAccess.Unsupported }.snapshot)
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(layout(responseOwner, "unused"), promptEdit()))
        assertNoRequests()
    }

    @Test fun resolvedQueryIsNegotiatedOnlyOnPublicGetWithEntryPresentation() = withHub(
        presentation = true,
        extraFeatures = listOf("ui_placements_resolved_v1"),
    ) {
        val getQuery = "?view=ui_placements_entry_presentation_v1&resolved=android"
        val patchQuery = "?view=ui_placements_entry_presentation_v1"
        request("GET", getQuery)
        val initial = ready()
        assertTrue(initial.resolvedSupported)

        patchReply.set(receipt("saved"))
        getReply.set(MockResponse().setBody(body(owner, "saved")))
        assertEquals(UIPlacementEditResult.Saved, reader.edit(initial, visibilityEdit()))
        request("PATCH", patchQuery)
        request("GET", getQuery)
        assertTrue(ready().resolvedSupported)
        assertNoRequests()
    }

    @Test fun resolvedFeatureWithoutEntryPresentationDoesNotSendResolvedParam() = withHub(
        presentation = false,
        extraFeatures = listOf("ui_placements_resolved_v1"),
    ) {
        request("GET")
        assertEquals(false, ready().resolvedSupported)
        assertNoRequests()
    }

    @Test fun publicTimelineV2NegotiatesTimelineQueryAndMarksSnapshot() = withHub(
        presentation = true,
        extraFeatures = listOf("ui_placements_timeline_v2"),
    ) {
        val query = "?view=ui_placements_entry_presentation_v1&timeline=1"
        request("GET", query)
        val snap = ready()
        assertTrue(snap.entryPresentation)
        assertTrue(snap.timelineV2)
        assertNoRequests()
    }

    @Test fun publicTimelineV1WithoutV2RequestsTimelineButDoesNotSetTimelineV2() = withHub(
        extraFeatures = listOf("ui_placements_timeline_v1"),
    ) {
        request("GET", "?timeline=1")
        val snap = ready()
        assertEquals(false, snap.timelineV2)
        assertNoRequests()
    }

    private fun withHub(
        capable: Boolean = true,
        privateManager: String? = null,
        announceOwner: Boolean = capable,
        presentation: Boolean = false,
        plan: Boolean = false,
        extraFeatures: List<String> = emptyList(),
        block: suspend LiveHub.() -> Unit,
    ) = runBlocking(RequestManager("shown-assistant")) {
        val requests = Channel<RecordedRequest>(Channel.UNLIMITED)
        val planRequests = Channel<RecordedRequest>(Channel.UNLIMITED)
        val sockets = Channel<WebSocket>(Channel.UNLIMITED)
        val responseOwner = privateManager?.let(::privateOwner) ?: owner
        val path = privateManager?.let { "/api/v1/managers/$it/navigation/placements" } ?: "/api/v1/navigation/placements"
        val planPath = "/api/v1/navigation/placements/plan"
        val getReply = AtomicReference(MockResponse().setBody(body(responseOwner, "initial")))
        val patchReply = AtomicReference(MockResponse().setResponseCode(500))
        val planReply = AtomicReference(MockResponse().setResponseCode(404))
        val features = JsonCodec.encodeToString(buildList {
            if (capable) add("ui_placements_v1")
            if (presentation) add("ui_placements_entry_presentation_v1")
            if (plan) add(UIPlacementPlanFeature)
            addAll(extraFeatures)
        })
        val ownerField = if (announceOwner) ""","ui_placements_owner":${ownerJson(owner)}""" else ""
        MockWebServer().use { server ->
            server.dispatcher = object : Dispatcher() {
                override fun dispatch(request: RecordedRequest): MockResponse = when (request.requestUrl?.encodedPath) {
                    "/api/v1/health" -> MockResponse().setBody("""{"ok":true,"hub_id":"test-hub"}""")
                    "/api/v1/ws" -> MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                        override fun onOpen(webSocket: WebSocket, response: Response) {
                            webSocket.send("""{"type":"hello","hub_id":"test-hub","features":$features$ownerField}""")
                            if (UIPlacementsFeature in request.requestUrl?.queryParameter("features").orEmpty().split(',')) {
                                val _ = sockets.trySend(webSocket)
                            }
                        }
                    })
                    path -> {
                        val _ = requests.trySend(request)
                        if (request.method == "PATCH") patchReply.get() else getReply.get()
                    }
                    planPath -> {
                        val _ = planRequests.trySend(request)
                        planReply.get()
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
            server.start(InetAddress.getLoopbackAddress(), 0)
            val origin = server.url("/").newBuilder().host(InetAddress.getLoopbackAddress().hostAddress).build().toString().trimEnd('/')
            OkHttpHubConnection(
                HubConnectionConfig("test-hub", null, "test-token", listOf(Endpoint(origin, "test")), "test"),
                HubNetwork("online"),
            ).use { connection ->
                val scope = CoroutineScope(coroutineContext + SupervisorJob())
                try {
                    val selection = privateManager?.let { MutableStateFlow(AssistantManagerChoice.Choice("test-hub", it)) }
                    val reader = UIPlacementsReader(scope, connection, selection)
                    withTimeout(10_000) {
                        LiveHub(connection, reader, sockets.receive(), requests, planRequests, getReply, patchReply, planReply, path, responseOwner).block()
                    }
                } finally {
                    scope.cancel()
                }
            }
        }
    }

    private inner class LiveHub(
        val connection: OkHttpHubConnection,
        val reader: UIPlacementsReader,
        private val socket: WebSocket,
        private val requests: Channel<RecordedRequest>,
        private val planRequests: Channel<RecordedRequest>,
        val getReply: AtomicReference<MockResponse>,
        val patchReply: AtomicReference<MockResponse>,
        val planReply: AtomicReference<MockResponse>,
        private val path: String,
        val responseOwner: UIPlacementOwnerRef,
    ) {
        suspend fun request(method: String, query: String = ""): RecordedRequest = requests.receive().also {
            assertEquals(method, it.method)
            assertEquals(path + query, it.path)
            assertNull(it.getHeader("X-Persona-Manager"))
        }

        suspend fun planRequest(): RecordedRequest = planRequests.receive().also {
            assertNull(it.getHeader("X-Persona-Manager"))
        }

        suspend fun ready() = requireNotNull(reader.state.first { it.access == UIPlacementAccess.Ready }.snapshot)

        fun featuresChanged(vararg features: String) {
            val list = features.joinToString(",") { "\"$it\"" }
            assertTrue(socket.send("""{"type":"features_changed","features":[$list],"ui_placements_owner":${ownerJson(owner)}}"""))
        }

        suspend fun features(wanted: String = UIPlacementsFeature) = connection.serverFeatures.first { wanted in it }

        fun invalidate(revision: String) {
            assertTrue(socket.send(JsonCodec.encodeToString(ServerEventSerializer, change(owner, revision))))
        }

        fun assertNoRequests() {
            assertTrue(requests.tryReceive().isFailure)
            assertTrue(planRequests.tryReceive().isFailure)
        }
    }

    private val model = UIPlacementTarget(UIPlacementScope("android:compact"), UIPlacementRegionID("core/composer.actions"), UIPlacementID("core/composer.model"))

    private fun visibilityEdit(adoptBinding: Boolean = false) = UIPlacementVisibilityEdit(
        UIPlacementTarget(UIPlacementScope("android:regular"), UIPlacementRegionID("core/conversation.header"), UIPlacementID("core/conversation.find")),
        UIPlacementVisibility.Pinned,
        adoptBinding,
    )

    private fun privateOwner(manager: String) =
        UIPlacementOwnerRef(UIPlacementOwnerKind.AssistantPrivate, owner.hubScope, UIPlacementManagerID(manager))

    private fun promptEdit() = UIPlacementVisibilityEdit(
        UIPlacementTarget(UIPlacementScope("android:compact"), UIPlacementRegionID("core/composer.saved-prompts"),
            UIPlacementID("saved-prompt/fill_draft/one")),
        UIPlacementVisibility.Pinned,
        adoptBinding = true,
    )

    private fun receipt(revision: String) = MockResponse().setBody(
        JsonCodec.encodeToString(UIPlacementReceipt.serializer(), UIPlacementReceipt(layout(owner, revision).layout)),
    )

    private fun layout(owner: UIPlacementOwnerRef, revision: String) =
        UIPlacementSnapshot(UIPlacementLayout(owner, UIPlacementRevision(revision)), UIPlacementRecommendation(digest = "recommended"))

    private fun ownerJson(owner: UIPlacementOwnerRef) = JsonCodec.encodeToString(UIPlacementOwnerRef.serializer(), owner)

    private fun body(owner: UIPlacementOwnerRef, revision: String): String {
        return JsonCodec.encodeToString(UIPlacementSnapshot.serializer(), layout(owner, revision))
    }

    private fun bodyWithUndo(owner: UIPlacementOwnerRef, revision: String, undoRevision: String): String {
        val snapshot = layout(owner, revision).copy(protectedUndo = UIPlacementProtectedUndo(
            revision = UIPlacementRevision(undoRevision),
            scopes = listOf(UIPlacementScope("global")),
        ))
        return JsonCodec.encodeToString(UIPlacementSnapshot.serializer(), snapshot)
    }

    private fun change(owner: UIPlacementOwnerRef, revision: String): ServerEvent = UIPlacementsChangedEvent(
        UIPlacementInvalidation(owner, UIPlacementRevision(revision), listOf(UIPlacementScope("global"))),
    )

    private class TestConnection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.Online)
        override val currentHello = MutableStateFlow<SocketHello?>(null)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = false

        fun announce(generation: Long, owner: UIPlacementOwnerRef?, capable: Boolean = true, readOnly: Boolean = false) {
            currentHello.value = SocketHello(generation, Hello(
                features = if (capable) listOf(UIPlacementsFeature) else emptyList(),
                hubId = owner?.hubScope ?: "legacy-hub",
                uiPlacementsOwner = owner,
                readOnly = readOnly,
            ))
        }
    }
}
