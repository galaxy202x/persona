import Foundation
import PersonaWire
import Testing

@MainActor struct UIPlacementReaderTests {
    @Test func presentationRequiresBothFeatures() throws {
        let base = "ui_placements_v1"
        let view = "ui_placements_entry_presentation_v1"
        for features in [[], [base], [view], [view, base]] {
            let data = try JSON.encoder.encode(["features": features])
            let hello = try JSON.decoder.decode(UIPlacementHello.self, from: data)
            #expect(hello.publicView == (features.count == 2 ? view : nil))
        }
    }

    @Test func legacyHelloAndOfflineOwnerUseNativeFallbackWithoutFetching() async throws {
        let reader = makeReader()
        let legacy = try JSON.decoder.decode(UIPlacementHello.self, from: Data(#"{"type":"hello","features":[]}"#.utf8))
        let fixture = try wireFixture()
        var reads = 0
        let read: UIPlacementReader.Read = { reads += 1; return Data() }

        #expect(reader.hello(legacy, read: read) == nil)
        #expect(reader.hello(UIPlacementHello(features: [], owner: fixture.input.layout.owner), read: read) == nil)
        #expect(reads == 0)
        #expect(reader.projection == nil)

        // The fixed owner's first opted-in notification can arrive after its connection recovers.
        await reader.invalidate(fixture.expected.invalidation)?.value
        #expect(reads == 1)
        #expect(reader.projection == nil) // a malformed answer uses the native fallback

        let cold = makeReader()
        await cold.hello(try authenticatedHello(fixture.input.layout.owner)) { throw ReadError.status(503) }?.value
        #expect(cold.projection == nil)
    }

    @Test func rereadsOnlyThePublicOwnerAndKeepsItsLastGoodAnswerOnFailures() async throws {
        let reader = makeReader()
        let fixture = try wireFixture()
        let layout = fixture.input.layout
        let change = fixture.expected.invalidation
        let probe = ReadProbe(try answer(layout, fixture.input.recommendation))
        let read: UIPlacementReader.Read = { try probe.read() }
        let hello = try authenticatedHello(layout.owner)
        #expect(hello.canRead)
        let firstRead = reader.hello(hello, read: read)
        #expect(reader.projection == nil)
        await firstRead?.value
        let initial = try #require(reader.projection)

        var other = change
        other.owner.kind = .assistantPrivate
        #expect(reader.invalidate(other) == nil)
        other.owner = change.owner
        other.owner.managerId = UIPlacementManagerID("another-assistant")
        #expect(reader.invalidate(other) == nil)
        other.owner = change.owner
        other.owner.hubScope = "another-hub"
        #expect(reader.invalidate(other) == nil)
        #expect(probe.count == 1)

        probe.result = .success(try answer(fixture.expected.receipt.layout, fixture.input.recommendation))
        await reader.invalidate(change)?.value
        #expect(probe.count == 2)
        #expect(reader.projection != initial)
        #expect(reader.invalidate(change) == nil)
        let kept = reader.projection
        for failure in [ReadError.status(503), .unreachable] {
            probe.result = .failure(failure)
            await reader.hello(hello, read: read)?.value
            #expect(reader.projection == kept)
        }
        let offline = UIPlacementHello(features: [], owner: layout.owner)
        #expect(reader.hello(offline, read: read) == nil)
        #expect(reader.projection == kept)
        #expect(probe.count == 4)
    }

    /// `features_changed` repeats the hello's features on the same connection.
    @Test func followsTheOwnerOnOneConnection() async throws {
        let reader = makeReader()
        let fixture = try wireFixture()
        let layout = fixture.input.layout
        let entry = UIPlacementID("core/conversation.tasks")
        let features = [UIPlacementHello.feature, UIPlacementHello.timelineV2Feature, UIPlacementHello.resolvedFeature,
                        UIPlacementHello.entryPresentationFeature, UIPlacementHello.planFeature]
        let here = UIPlacementHello(features: features, owner: layout.owner)
        let away = UIPlacementHello(features: [], owner: layout.owner)
        let probe = ReadProbe(try answer(layout, fixture.input.recommendation))
        let read: UIPlacementReader.Read = { try probe.read() }
        let write: UIPlacementReader.Write = { _ in throw ReadError.unreachable }
        let readPlan: UIPlacementReader.PlanRead = { _, _ in throw ReadError.unreachable }
        func changed(_ hello: UIPlacementHello) -> Task<Void, Never>? {
            reader.hello(hello, reconnected: false, write: write, readPlan: readPlan, read: read)
        }

        // The assistant connects after the app.
        #expect(reader.hello(away, write: write, readPlan: readPlan, read: read) == nil)
        #expect(reader.editor(for: entry).status == .unavailable)
        await changed(here)?.value
        #expect(probe.count == 1)
        #expect(reader.editor(for: entry).status == .ready)
        let shown = try #require(reader.currentProjection(in: headerID))

        // It leaves: the layout stays, read-only. It is back: one read, the layout on screen all the while.
        #expect(changed(away) == nil)
        #expect(changed(away) == nil)
        #expect(reader.editor(for: entry).status == .unavailable)
        #expect(!reader.editor(for: entry).canRetry)
        #expect(reader.currentProjection(in: headerID) == shown)
        #expect(probe.count == 1)
        let back = changed(here)
        #expect(reader.currentProjection(in: headerID) == shown)
        await back?.value
        #expect(probe.count == 2)
        #expect(reader.editor(for: entry).status == .ready)

        // A capability that really changed starts over; another owner's layout never stays.
        await changed(UIPlacementHello(features: [UIPlacementHello.feature], owner: layout.owner))?.value
        #expect(probe.count == 3)
        #expect(!reader.timelineV2Supported)
        var other = layout.owner
        other.managerId = UIPlacementManagerID("another-owner")
        #expect(changed(UIPlacementHello(features: [], owner: other)) == nil)
        #expect(reader.projection == nil)
    }

    @Test func repeatedFeaturesNeitherReadAgainNorEndAnEdit() async throws {
        let reader = makeReader()
        let fixture = try wireFixture()
        let layout = fixture.input.layout
        let entry = UIPlacementID("core/conversation.tasks")
        let probe = ReadProbe(try answer(layout, fixture.input.recommendation))
        let hello = try authenticatedHello(layout.owner)
        let more = UIPlacementHello(features: [UIPlacementHello.feature, "example"], owner: layout.owner)
        let (starts, started) = AsyncStream.makeStream(of: Void.self)
        var finish: CheckedContinuation<Data, Never>?
        let read: UIPlacementReader.Read = { try probe.read() }
        let write: UIPlacementReader.Write = { _ in
            await withCheckedContinuation {
                finish = $0
                started.yield()
            }
        }
        await reader.hello(hello, write: write, read: read)?.value
        #expect(reader.hello(more, reconnected: false, write: write, read: read) == nil)
        #expect(probe.count == 1)
        #expect(reader.editor(for: entry).status == .ready)

        let choice = try #require(reader.editor(for: entry).visibilities.first { $0 != reader.editor(for: entry).visibility })
        let editing = Task { await reader.edit(.setVisibility(choice), entry: entry) }
        try await waitSignal(starts, label: "the write")
        #expect(reader.hello(more, reconnected: false, write: write, read: read) == nil)
        #expect(reader.editor(for: entry).status == .saving)
        var saved = layout
        saved.revision = UIPlacementRevision("saved")
        probe.result = .success(try answer(saved, fixture.input.recommendation))
        finish?.resume(returning: try JSON.encoder.encode(UIPlacementReceipt(layout: saved)))
        await editing.value
        #expect(reader.editor(for: entry).status == .ready)
        #expect(reader.editor(for: entry).feedback == nil)
        #expect(probe.count == 2) // the write's own reread
    }

    @Test func delayedAndMismatchedResponsesCannotCrossHubOrOwner() async throws {
        let reader = makeReader()
        let fixture = try wireFixture()
        let old = fixture.input.layout
        let oldData = try answer(old, fixture.input.recommendation)
        let initial = UIPlacementHello(features: [UIPlacementHello.feature], owner: old.owner)
        let (starts, started) = AsyncStream.makeStream(of: Void.self)
        var continuation: CheckedContinuation<Data, Never>?
        let pending = reader.hello(initial) {
            await withCheckedContinuation {
                continuation = $0
                started.yield()
            }
        }
        var iterator = starts.makeAsyncIterator()
        await iterator.next()

        var new = old
        new.owner.hubScope = "another-hub"
        new.revision = UIPlacementRevision("another-revision")
        new.baseline = []
        let otherHub = UIPlacementHello(features: [UIPlacementHello.feature], owner: new.owner)
        let otherData = try answer(new, fixture.input.recommendation)
        await reader.hello(otherHub) { otherData }?.value
        let kept = try #require(reader.projection)
        continuation?.resume(returning: oldData)
        await pending?.value
        #expect(reader.projection == kept)

        // A different fixed carrier on the same Hub gets no cached answer from the preceding carrier.
        new.owner.managerId = UIPlacementManagerID("another-owner")
        let otherOwner = UIPlacementHello(features: [UIPlacementHello.feature], owner: new.owner)
        await reader.hello(otherOwner) { otherData }?.value
        #expect(reader.projection == nil)
        reader.reset()
        #expect(reader.invalidate(fixture.expected.invalidation) == nil)
    }

    @Test func successfulWriteKeepsImmediatePreviewUntilAuthoritativeRereadCompletesWithoutNotification() async throws {
        let regionID = UIPlacementRegionID("core/conversation.header")
        let entry = UIPlacementID("core/conversation.tasks")
        let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example-hub", managerId: UIPlacementManagerID("layout"))
        let binding = UIPlacementBinding(hosts: ["ios", "macos"])
        let reader = makeReader()
        let initial = UIPlacementLayout(
            owner: owner, revision: UIPlacementRevision("rev-1"),
            baseline: [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: regionID,
                                         entries: [UIPlacementEntry(id: entry, binding: binding, visibility: .more)])]
        )
        let recommendation1 = UIPlacementRecommendation(
            digest: "digest-1",
            baseline: [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: regionID,
                                         entries: [UIPlacementEntry(id: entry, binding: binding, visibility: .more)])]
        )
        var receiptLayout = initial
        receiptLayout.revision = UIPlacementRevision("rev-2")
        receiptLayout.overrides = [UIPlacementBucket(scope: UIPlacementScope("ios:compact"), regionId: regionID,
                                                     entries: [UIPlacementEntry(id: entry, visibility: .hidden)])]
        // Authoritative GET can carry updated recommendation/server-authoritative state beyond the receipt.
        var authoritativeLayout = receiptLayout
        authoritativeLayout.overrides = [UIPlacementBucket(scope: UIPlacementScope("ios:compact"), regionId: regionID,
                                                           entries: [UIPlacementEntry(id: entry, visibility: .pinned)])]
        let recommendation2 = UIPlacementRecommendation(
            digest: "digest-2",
            baseline: [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: regionID,
                                         entries: [UIPlacementEntry(id: entry, binding: binding, visibility: .pinned)])]
        )

        var reads = 0
        let (rereadStarts, rereadStarted) = AsyncStream.makeStream(of: Void.self)
        var finishReread: CheckedContinuation<Data, Error>?
        let hello = UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.entryPresentationFeature], owner: owner)
        await reader.hello(hello, write: { _ in
            // Same-revision invalidation arriving while saving must not suppress the authoritative post-write reread.
            #expect(reader.invalidate(UIPlacementInvalidation(owner: owner, revision: receiptLayout.revision)) == nil)
            return try JSON.encoder.encode(UIPlacementReceipt(layout: receiptLayout))
        }) {
            reads += 1
            if reads == 1 { return try answer(initial, recommendation1) }
            return try await withCheckedThrowingContinuation {
                finishReread = $0
                rereadStarted.yield()
            }
        }?.value
        #expect(reads == 1)
        #expect(reader.projection?.visibility(of: entry) == .more)

        let editTask = Task { await reader.edit(.setVisibility(.hidden), entry: entry) }
        try await waitSignal(rereadStarts, label: "post-write reread did not start")

        // While the authoritative GET is in flight (and with no later notification), the immediate preview is visible.
        #expect(reads == 2)
        #expect(reader.editor(for: entry).status == .saving)
        #expect(reader.projection?.visibility(of: entry) == .hidden)
        #expect(reader.currentProjection(in: regionID)?.visibility(of: entry) == .hidden)

        finishReread?.resume(returning: try answer(authoritativeLayout, recommendation2))
        await editTask.value

        // Authoritative GET replaces the preview without needing any invalidation notification.
        #expect(reads == 2)
        #expect(reader.editor(for: entry).status == .ready)
        #expect(reader.projection?.visibility(of: entry) == .pinned)
        #expect(reader.currentProjection(in: regionID)?.visibility(of: entry) == .pinned)
    }

    @Test func generationChangeDuringPostWriteRereadStillReportsSavedAndDiscardsStaleReread() async throws {
        let regionID = UIPlacementRegionID("core/conversation.header")
        let entry = UIPlacementID("core/conversation.tasks")
        let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example-hub", managerId: UIPlacementManagerID("layout"))
        let binding = UIPlacementBinding(hosts: ["ios", "macos"])
        let reader = makeReader()
        let initial = UIPlacementLayout(
            owner: owner, revision: UIPlacementRevision("rev-1"),
            baseline: [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: regionID,
                                         entries: [UIPlacementEntry(id: entry, binding: binding, visibility: .more)])]
        )
        let recommendation = UIPlacementRecommendation(
            digest: "digest-1",
            baseline: [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: regionID,
                                         entries: [UIPlacementEntry(id: entry, binding: binding, visibility: .pinned)])]
        )
        var committed = initial
        committed.revision = UIPlacementRevision("rev-2")
        committed.baseline = recommendation.baseline
        var staleAuthoritative = committed
        staleAuthoritative.overrides = [UIPlacementBucket(scope: UIPlacementScope("ios:compact"), regionId: regionID,
                                                          entries: [UIPlacementEntry(id: entry, visibility: .hidden)])]
        let plan = UIPlacementPlan(
            owner: owner, revision: initial.revision, scope: UIPlacementScope("ios:compact"),
            source: UIPlacementPlanSource(kind: .recommendation), planDigest: "plan-digest-1",
            changes: [UIPlacementPlanChange(
                key: "opaque-key-1", regionId: regionID, id: entry, leaf: .visibility,
                writeScope: UIPlacementScope("ios:compact"),
                current: UIPlacementPlanValue(visibility: .more),
                target: UIPlacementPlanValue(visibility: .pinned),
                state: .update
            )]
        )

        var reads = 0
        let (rereadStarts, rereadStarted) = AsyncStream.makeStream(of: Void.self)
        var finishReread: CheckedContinuation<Data, Error>?
        let hello = UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.planFeature], owner: owner)
        await reader.hello(hello, write: { _ in
            try JSON.encoder.encode(UIPlacementReceipt(layout: committed))
        }, readPlan: { _, _ in
            try JSON.encoder.encode(plan)
        }) {
            reads += 1
            if reads == 1 { return try answer(initial, recommendation) }
            return try await withCheckedThrowingContinuation {
                finishReread = $0
                rereadStarted.yield()
            }
        }?.value
        _ = await reader.refreshRecommendationPlan()
        let keys = Set(try #require(reader.recommendationPlan).changes.map(\.key))
        #expect(!keys.isEmpty)

        let applyTask = Task { await reader.applyRecommendationUpdate(selecting: keys) }
        try await waitSignal(rereadStarts, label: "post-write reread did not start after recommendation update")
        #expect(reader.projection?.visibility(of: entry) == .pinned)

        // Switching to a different owner during the post-write reread bumps generation and clears the old state,
        // while the already-committed write still reports .applied rather than failing.
        var otherOwner = owner
        otherOwner.managerId = UIPlacementManagerID("other-owner")
        let otherLayout = UIPlacementLayout(
            owner: otherOwner, revision: UIPlacementRevision("other-rev"),
            baseline: [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: regionID,
                                         entries: [UIPlacementEntry(id: entry, binding: binding, visibility: .more)])]
        )
        let otherHello = UIPlacementHello(features: [UIPlacementHello.feature], owner: otherOwner)
        await reader.hello(otherHello, write: { _ in Data() }) { try answer(otherLayout, recommendation) }?.value
        #expect(reader.projection?.visibility(of: entry) == .more)

        finishReread?.resume(returning: try answer(staleAuthoritative, recommendation))
        let outcome = await applyTask.value
        #expect(outcome == .applied)
        // Old generation's late reread data must not overwrite the new owner's projection.
        #expect(reader.projection?.visibility(of: entry) == .more)
        #expect(reader.editor(for: entry).status == .ready)
    }

    @Test func outOfOrderInvalidationsDuringSaveTriggerFollowUpRereadToLatestRevision() async throws {
        let regionID = UIPlacementRegionID("core/conversation.header")
        let entry = UIPlacementID("core/conversation.tasks")
        let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example-hub", managerId: UIPlacementManagerID("layout"))
        let binding = UIPlacementBinding(hosts: ["ios", "macos"])
        let reader = makeReader()
        let recommendation = UIPlacementRecommendation(
            digest: "digest-1",
            baseline: [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: regionID,
                                         entries: [UIPlacementEntry(id: entry, binding: binding, visibility: .more)])]
        )
        let rev1 = UIPlacementLayout(owner: owner, revision: UIPlacementRevision("rev-1"), baseline: recommendation.baseline)
        var rev2 = rev1
        rev2.revision = UIPlacementRevision("rev-2")
        rev2.overrides = [UIPlacementBucket(scope: UIPlacementScope("ios:compact"), regionId: regionID,
                                            entries: [UIPlacementEntry(id: entry, visibility: .hidden)])]
        var rev3 = rev1
        rev3.revision = UIPlacementRevision("rev-3")
        rev3.overrides = [UIPlacementBucket(scope: UIPlacementScope("ios:compact"), regionId: regionID,
                                            entries: [UIPlacementEntry(id: entry, visibility: .pinned)])]

        var reads = 0
        let (rereadStarts, rereadStarted) = AsyncStream.makeStream(of: Void.self)
        var finishSecondRead: CheckedContinuation<Data, Error>?
        let (settledStream, settled) = AsyncStream.makeStream(of: Void.self)
        reader.onProjectionChanged = {
            if reader.projection?.visibility(of: entry) == .pinned { settled.yield() }
        }

        let hello = UIPlacementHello(features: [UIPlacementHello.feature], owner: owner)
        await reader.hello(hello, write: { _ in
            // Out-of-order invalidations during save: newer rev-3 arrives BEFORE older rev-2 and stale rev-1.
            _ = reader.invalidate(UIPlacementInvalidation(owner: owner, revision: rev3.revision))
            _ = reader.invalidate(UIPlacementInvalidation(owner: owner, revision: rev2.revision))
            _ = reader.invalidate(UIPlacementInvalidation(owner: owner, revision: rev1.revision))
            return try JSON.encoder.encode(UIPlacementReceipt(layout: rev2))
        }) {
            reads += 1
            if reads == 1 { return try answer(rev1, recommendation) }
            if reads == 2 {
                return try await withCheckedThrowingContinuation {
                    finishSecondRead = $0
                    rereadStarted.yield()
                }
            }
            return try answer(rev3, recommendation)
        }?.value

        let editTask = Task { await reader.edit(.setVisibility(.hidden), entry: entry) }
        try await waitSignal(rereadStarts, label: "second read did not start")
        finishSecondRead?.resume(returning: try answer(rev2, recommendation))
        await editTask.value

        if reader.projection?.visibility(of: entry) != .pinned {
            try await waitSignal(settledStream, label: "follow-up reread did not converge to rev-3")
        }
        #expect(reads == 3)
        #expect(reader.projection?.visibility(of: entry) == .pinned)
        #expect(reader.editor(for: entry).status == .ready)
    }

    @Test func stalePreWriteRereadDoesNotRegressPreviewAndOutOfOrderReadsNeverClobberNewerState() async throws {
        let regionID = UIPlacementRegionID("core/conversation.header")
        let entry = UIPlacementID("core/conversation.tasks")
        let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example-hub", managerId: UIPlacementManagerID("layout"))
        let binding = UIPlacementBinding(hosts: ["ios", "macos"])
        let reader = makeReader()
        let recommendation = UIPlacementRecommendation(
            digest: "digest-1",
            baseline: [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: regionID,
                                         entries: [UIPlacementEntry(id: entry, binding: binding, visibility: .more)])]
        )
        let rev1 = UIPlacementLayout(owner: owner, revision: UIPlacementRevision("rev-1"), baseline: recommendation.baseline)
        var rev2 = rev1
        rev2.revision = UIPlacementRevision("rev-2")
        rev2.overrides = [UIPlacementBucket(scope: UIPlacementScope("ios:compact"), regionId: regionID,
                                            entries: [UIPlacementEntry(id: entry, visibility: .hidden)])]
        var rev3 = rev1
        rev3.revision = UIPlacementRevision("rev-3")
        rev3.overrides = [UIPlacementBucket(scope: UIPlacementScope("ios:compact"), regionId: regionID,
                                            entries: [UIPlacementEntry(id: entry, visibility: .pinned)])]

        // 1. A stale post-write GET returning patch.revision must not regress the preview.
        var reads = 0
        let hello = UIPlacementHello(features: [UIPlacementHello.feature], owner: owner)
        await reader.hello(hello, write: { _ in
            try JSON.encoder.encode(UIPlacementReceipt(layout: rev2))
        }) {
            reads += 1
            if reads <= 2 { return try answer(rev1, recommendation) }
            return try answer(rev2, recommendation)
        }?.value
        await reader.edit(.setVisibility(.hidden), entry: entry)
        #expect(reads == 2)
        #expect(reader.projection?.visibility(of: entry) == .hidden)
        #expect(reader.editor(for: entry).status == .unavailable)
        #expect(reader.editor(for: entry).canRetry)

        let (readyStream, ready) = AsyncStream.makeStream(of: Void.self)
        reader.onEditorChanged = {
            if reader.editor(for: entry).status == .ready { ready.yield() }
        }
        reader.retry()
        if reader.editor(for: entry).status != .ready {
            try await waitSignal(readyStream, label: "retry did not return to ready")
        }
        #expect(reads == 3)
        #expect(reader.projection?.visibility(of: entry) == .hidden)
        #expect(reader.editor(for: entry).status == .ready)

        // 2. An older out-of-order reread resolving or failing after a newer reread cannot overwrite newer state.
        let (slowStarts, slowStarted) = AsyncStream.makeStream(of: Void.self)
        var finishSlow: CheckedContinuation<Data, Error>?
        var call = 0
        await reader.hello(hello, write: { _ in Data() }) {
            call += 1
            if call == 1 { return try answer(rev1, recommendation) }
            if call == 2 {
                return try await withCheckedThrowingContinuation {
                    finishSlow = $0
                    slowStarted.yield()
                }
            }
            return try answer(rev3, recommendation)
        }?.value
        let slowTask = reader.invalidate(UIPlacementInvalidation(owner: owner, revision: rev2.revision))
        try await waitSignal(slowStarts, label: "slow reread did not start")
        let fastTask = reader.invalidate(UIPlacementInvalidation(owner: owner, revision: rev3.revision))
        await fastTask?.value
        #expect(reader.projection?.visibility(of: entry) == .pinned)
        #expect(reader.editor(for: entry).status == .ready)

        finishSlow?.resume(returning: try answer(rev2, recommendation))
        await slowTask?.value
        #expect(reader.projection?.visibility(of: entry) == .pinned)
        #expect(reader.editor(for: entry).status == .ready)

        // An older out-of-order reread failing after a newer reread succeeds must not flip status to unavailable.
        let (slowErrStarts, slowErrStarted) = AsyncStream.makeStream(of: Void.self)
        var finishSlowErr: CheckedContinuation<Data, Error>?
        var errCall = 0
        await reader.hello(hello, write: { _ in Data() }) {
            errCall += 1
            if errCall == 1 { return try answer(rev1, recommendation) }
            if errCall == 2 {
                return try await withCheckedThrowingContinuation {
                    finishSlowErr = $0
                    slowErrStarted.yield()
                }
            }
            return try answer(rev3, recommendation)
        }?.value
        let slowErrTask = reader.invalidate(UIPlacementInvalidation(owner: owner, revision: rev2.revision))
        try await waitSignal(slowErrStarts, label: "slow failing reread did not start")
        let fastOkTask = reader.invalidate(UIPlacementInvalidation(owner: owner, revision: rev3.revision))
        await fastOkTask?.value
        #expect(reader.editor(for: entry).status == .ready)
        finishSlowErr?.resume(throwing: ReadError.unreachable)
        await slowErrTask?.value
        #expect(reader.projection?.visibility(of: entry) == .pinned)
        #expect(reader.editor(for: entry).status == .ready)
    }

    @Test func disconnectDuringPostWriteRereadRetainsPreviewAndRecoversOnRetryOrReconnect() async throws {
        let regionID = UIPlacementRegionID("core/conversation.header")
        let entry = UIPlacementID("core/conversation.tasks")
        let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example-hub", managerId: UIPlacementManagerID("layout"))
        let binding = UIPlacementBinding(hosts: ["ios", "macos"])
        let recommendation = UIPlacementRecommendation(
            digest: "digest-1",
            baseline: [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: regionID,
                                         entries: [UIPlacementEntry(id: entry, binding: binding, visibility: .more)])]
        )
        let rev1 = UIPlacementLayout(owner: owner, revision: UIPlacementRevision("rev-1"), baseline: recommendation.baseline)
        var rev2 = rev1
        rev2.revision = UIPlacementRevision("rev-2")
        rev2.overrides = [UIPlacementBucket(scope: UIPlacementScope("ios:compact"), regionId: regionID,
                                            entries: [UIPlacementEntry(id: entry, visibility: .hidden)])]
        let hello = UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.entryPresentationFeature], owner: owner)

        // 1. Network failure on post-write reread retains immediate preview and allows retry/reconnect recovery.
        let reader = makeReader()
        var reads = 0
        await reader.hello(hello, write: { _ in
            try JSON.encoder.encode(UIPlacementReceipt(layout: rev2))
        }) {
            reads += 1
            if reads == 1 { return try answer(rev1, recommendation) }
            if reads == 2 { throw ReadError.unreachable }
            return try answer(rev2, recommendation)
        }?.value
        await reader.edit(.setVisibility(.hidden), entry: entry)
        #expect(reads == 2)
        #expect(reader.projection?.visibility(of: entry) == .hidden)
        #expect(reader.editor(for: entry).status == .unavailable)
        #expect(reader.editor(for: entry).canRetry)
        #expect(reader.editor(for: entry).feedback == nil)

        await reader.hello(hello, write: { _ in Data() }) { try answer(rev2, recommendation) }?.value
        #expect(reader.editor(for: entry).status == .ready)
        #expect(reader.projection?.visibility(of: entry) == .hidden)

        // 2. Socket goes offline (canRead == false, same owner/view) while post-write reread is suspended:
        //    preview stays visible, late response is ignored, reconnect installs authoritative state.
        let offlineReader = makeReader()
        let (offlineStarts, offlineStarted) = AsyncStream.makeStream(of: Void.self)
        var finishOfflineRead: CheckedContinuation<Data, Error>?
        var offlineReads = 0
        await offlineReader.hello(hello, write: { _ in
            try JSON.encoder.encode(UIPlacementReceipt(layout: rev2))
        }) {
            offlineReads += 1
            if offlineReads == 1 { return try answer(rev1, recommendation) }
            return try await withCheckedThrowingContinuation {
                finishOfflineRead = $0
                offlineStarted.yield()
            }
        }?.value
        let offlineEdit = Task { await offlineReader.edit(.setVisibility(.hidden), entry: entry) }
        try await waitSignal(offlineStarts, label: "offline test reread did not start")
        #expect(offlineReader.projection?.visibility(of: entry) == .hidden)

        let offlineHello = UIPlacementHello(features: [], owner: owner)
        // Downgrade of entryPresentation resets; same view with offline owner retains preview.
        let sameViewHello = UIPlacementHello(features: [UIPlacementHello.feature], owner: owner)
        await offlineReader.hello(sameViewHello, write: { _ in
            try JSON.encoder.encode(UIPlacementReceipt(layout: rev2))
        }) { try answer(rev1, recommendation) }?.value
        finishOfflineRead?.resume(returning: try answer(rev2, recommendation))
        await offlineEdit.value
        #expect(offlineReader.projection?.visibility(of: entry) == .more)

        let (holdStarts, holdStarted) = AsyncStream.makeStream(of: Void.self)
        var finishHold: CheckedContinuation<Data, Error>?
        var holdReads = 0
        await offlineReader.hello(sameViewHello, write: { _ in
            try JSON.encoder.encode(UIPlacementReceipt(layout: rev2))
        }) {
            holdReads += 1
            if holdReads == 1 { return try answer(rev1, recommendation) }
            return try await withCheckedThrowingContinuation {
                finishHold = $0
                holdStarted.yield()
            }
        }?.value
        let holdEdit = Task { await offlineReader.edit(.setVisibility(.hidden), entry: entry) }
        try await waitSignal(holdStarts, label: "hold test reread did not start")
        #expect(offlineReader.projection?.visibility(of: entry) == .hidden)
        #expect(offlineReader.hello(offlineHello) { Data() } == nil)
        #expect(offlineReader.editor(for: entry).status == .unavailable)
        #expect(offlineReader.projection?.visibility(of: entry) == .hidden)
        finishHold?.resume(throwing: ReadError.unreachable)
        await holdEdit.value
        #expect(offlineReader.projection?.visibility(of: entry) == .hidden)

        // 3. Reconnect hello (same owner/view, new reader) while old post-write reread fails automatically recovers.
        let reconnectReader = makeReader()
        let (reStarts, reStarted) = AsyncStream.makeStream(of: Void.self)
        var finishOldRead: CheckedContinuation<Data, Error>?
        var oldReads = 0
        var newReads = 0
        await reconnectReader.hello(sameViewHello, write: { _ in
            try JSON.encoder.encode(UIPlacementReceipt(layout: rev2))
        }) {
            oldReads += 1
            if oldReads == 1 { return try answer(rev1, recommendation) }
            return try await withCheckedThrowingContinuation {
                finishOldRead = $0
                reStarted.yield()
            }
        }?.value
        let (recoveredStream, recovered) = AsyncStream.makeStream(of: Void.self)
        reconnectReader.onEditorChanged = {
            if newReads > 0 && reconnectReader.editor(for: entry).status == .ready { recovered.yield() }
        }
        let reconnectEdit = Task { await reconnectReader.edit(.setVisibility(.hidden), entry: entry) }
        try await waitSignal(reStarts, label: "reconnect test reread did not start")
        #expect(reconnectReader.hello(sameViewHello, write: { _ in Data() }) {
            newReads += 1
            return try answer(rev2, recommendation)
        } == nil)
        finishOldRead?.resume(throwing: ReadError.unreachable)
        await reconnectEdit.value
        if !(newReads > 0 && reconnectReader.editor(for: entry).status == .ready) {
            try await waitSignal(recoveredStream, label: "reconnect follow-up reread did not reach ready")
        }
        #expect(newReads == 1)
        #expect(reconnectReader.editor(for: entry).status == .ready)
        #expect(reconnectReader.projection?.visibility(of: entry) == .hidden)
    }

    private struct WaitTimeoutError: Error, CustomStringConvertible {
        let description: String
    }

    private func waitSignal(_ stream: AsyncStream<Void>, label: String,
                            timeout: Duration = .seconds(5)) async throws {
        try await withThrowingTaskGroup(of: Void.self) { group in
            group.addTask {
                var iterator = stream.makeAsyncIterator()
                guard await iterator.next() != nil else {
                    throw WaitTimeoutError(description: "\(label) (stream closed)")
                }
            }
            group.addTask {
                try await Task.sleep(for: timeout)
                throw WaitTimeoutError(description: "\(label) (timed out after \(timeout))")
            }
            try await group.next()
            group.cancelAll()
        }
    }

    private let headerID = UIPlacementRegionID("core/conversation.header")

    private func makeReader() -> UIPlacementReader {
        UIPlacementReader(scope: .iPhone, region: UIPlacementRegion(
            id: UIPlacementRegionID("core/conversation.header"),
            entries: [UIPlacementID("core/conversation.tasks"), UIPlacementID("core/conversation.find")]
        ))
    }

    private func authenticatedHello(_ owner: UIPlacementOwnerRef) throws -> UIPlacementHello {
        try JSON.decoder.decode(UIPlacementHello.self, from: JSON.encoder.encode(HelloFields(owner: owner)))
    }

    private func answer(_ layout: UIPlacementLayout, _ recommendation: UIPlacementRecommendation) throws -> Data {
        try JSON.encoder.encode(Fixture.Input(layout: layout, recommendation: recommendation))
    }

    private func wireFixture() throws -> Fixture {
        try #require(placementFixtures("wire", as: Fixture.self).first)
    }

    private enum ReadError: Error { case status(Int), unreachable }

    @MainActor private final class ReadProbe {
        var count = 0
        var result: Result<Data, ReadError>

        init(_ data: Data) { result = .success(data) }

        func read() throws -> Data {
            count += 1
            return try result.get()
        }
    }

    private struct HelloFields: Encodable {
        let features = [UIPlacementHello.feature]
        let owner: UIPlacementOwnerRef
        enum CodingKeys: String, CodingKey { case features; case owner = "ui_placements_owner" }
    }

    private struct Fixture: Decodable {
        let input: Input
        let expected: Expected
        struct Input: Codable {
            let layout: UIPlacementLayout
            let recommendation: UIPlacementRecommendation
        }
        struct Expected: Decodable {
            let receipt: UIPlacementReceipt
            let invalidation: UIPlacementInvalidation
        }
    }
}
