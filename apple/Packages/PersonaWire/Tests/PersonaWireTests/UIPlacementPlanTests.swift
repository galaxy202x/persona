import Foundation
import PersonaWire
import Testing

@MainActor struct UIPlacementPlanTests {
    private let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example-hub",
                                           managerId: UIPlacementManagerID("layout"))
    private let header = UIPlacementRegionID("core/conversation.header")
    private let process = UIPlacementRegionID("core/message.process-blocks")
    private let files = UIPlacementID("core/conversation.files")
    private let newChat = UIPlacementID("core/conversation.new-chat")
    private let background = UIPlacementID("core/message.background-activity")

    private var planHello: UIPlacementHello {
        UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.entryPresentationFeature, UIPlacementHello.planFeature],
                         owner: owner)
    }

    private var legacyHello: UIPlacementHello {
        UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.entryPresentationFeature], owner: owner)
    }

    private func makeReader(scope: AppleUIPlacementScope = .iPhone) -> UIPlacementReader {
        UIPlacementReader(scope: scope, region: UIPlacementRegion(id: header, entries: [files, newChat]),
                          additionalRegions: [UIPlacementRegion(id: process, entries: [background])])
    }

    private struct State: Encodable {
        let layout: UIPlacementLayout
        let recommendation: UIPlacementRecommendation
        var protectedUndo: UIPlacementProtectedUndo? = nil

        enum CodingKeys: String, CodingKey {
            case layout, recommendation
            case protectedUndo = "protected_undo"
        }
    }

    @Test func sharedPlanFixtureDecodesAllLeavesStatesAndBatchExclusiveApplyPlan() throws {
        struct Fixture: Decodable {
            let name: String
            let input: Input
            let expected: Expected
            struct Input: Decodable { let patch: UIPlacementPatch }
            struct Expected: Decodable { let plan: UIPlacementPlan }
        }
        let cases = try placementFixtures("plan", as: Fixture.self)
        #expect(cases.count >= 2)
        let recCase = try #require(cases.first { $0.expected.plan.source.kind == .recommendation })
        let plan = recCase.expected.plan
        #expect(!plan.planDigest.isEmpty)
        #expect(plan.changes.contains { $0.state == .new && $0.defaultSelected })
        #expect(plan.changes.contains { $0.state == .update && $0.defaultSelected })
        #expect(plan.changes.contains { $0.state == .overrides && !$0.defaultSelected })
        #expect(plan.changes.contains { $0.state == .dormant && !$0.defaultSelected })
        let entryVariantChange = try #require(plan.changes.first { $0.leaf == .entryVariant })
        #expect(entryVariantChange.current?.entryVariant == UIPlacementEntryVariantID("compact"))
        #expect(entryVariantChange.target.entryVariant == UIPlacementEntryVariantID("full"))
        let regionVariantChange = try #require(plan.changes.first { $0.leaf == .variant })
        #expect(regionVariantChange.current?.variant == UIPlacementVariantID("standard"))
        #expect(regionVariantChange.target.variant == UIPlacementVariantID("dense"))
        #expect(recCase.input.patch.operations.count == 1)
        #expect(recCase.input.patch.operations.first?.op == "apply_plan")

        // Preset fixture verifies split `timeline_changes` array and combined `apply_plan.selected` keys.
        let presetCase = try #require(cases.first { $0.expected.plan.source.kind == .preset })
        let presetPlan = presetCase.expected.plan
        #expect(presetPlan.timelineChangesList.count == 2)
        #expect(presetPlan.timelineChangesList[0].classId == .modeChange)
        #expect(presetPlan.timelineChangesList[0].current == .outside)
        #expect(presetPlan.timelineChangesList[0].target == .inside)
        #expect(presetPlan.timelineChangesList[1].classId == .patrolFollowup)
        #expect(presetPlan.timelineChangesList[1].current == nil)
        #expect(presetPlan.timelineChangesList[1].target == .inside)
        #expect(presetPlan.defaultSelection == Set([
            "core/agents.history-actions::limit",
            "timeline:mode_change:position",
            "timeline:patrol_followup:position",
        ]))
        #expect(presetPlan.selectedKeys(from: presetPlan.defaultSelection) == [
            "core/agents.history-actions::limit",
            "timeline:mode_change:position",
            "timeline:patrol_followup:position",
        ])
        if case .applyPlan(let op) = presetCase.input.patch.operations.first {
            #expect(op.selected == [
                "core/agents.history-actions::limit",
                "timeline:mode_change:position",
                "timeline:patrol_followup:position",
            ])
        } else {
            Issue.record("expected apply_plan in preset fixture")
        }
    }

    @Test func recommendationPlanUsesServerEndpointOpaqueKeysAndProtectedUndo() async throws {
        let scope = AppleUIPlacementScope.iPhone
        let clientScope = UIPlacementScope(scope.rawValue)
        let binding = UIPlacementBinding(hosts: ["ios", "macos"])
        let initial = UIPlacementLayout(
            owner: owner, revision: UIPlacementRevision("rev-1"),
            baseline: [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: header,
                                         entries: [UIPlacementEntry(id: files, binding: binding, visibility: .pinned)])]
        )
        let recommendation = UIPlacementRecommendation(
            digest: "digest-1",
            baseline: initial.baseline
        )
        var applied = initial
        applied.revision = UIPlacementRevision("rev-2")
        applied.overrides = [UIPlacementBucket(scope: clientScope, regionId: header,
                                               entries: [UIPlacementEntry(id: files, visibility: .more)])]
        var restored = initial
        restored.revision = UIPlacementRevision("rev-3")
        let undo = UIPlacementProtectedUndo(revision: applied.revision, scopes: [clientScope], presetId: .compactFocus)

        let recPlan = UIPlacementPlan(
            owner: owner, revision: initial.revision, scope: clientScope,
            source: UIPlacementPlanSource(kind: .recommendation), planDigest: "plan-rec-1",
            changes: [
                UIPlacementPlanChange(key: "opaque/new/key", regionId: header, id: newChat, leaf: .binding,
                                      writeScope: clientScope, target: .init(visibility: .more), state: .new),
                UIPlacementPlanChange(key: "opaque/override/key", regionId: header, id: files, leaf: .visibility,
                                      writeScope: clientScope, current: .init(visibility: .pinned),
                                      target: .init(visibility: .more), state: .overrides),
                UIPlacementPlanChange(key: "opaque/dormant/key", regionId: process, id: background, leaf: .visibility,
                                      writeScope: UIPlacementScope("global"), target: .init(visibility: .hidden), state: .dormant),
            ],
            timelineChanges: [
                UIPlacementTimelinePlanChange(key: "opaque/timeline/patrol", classId: .patrolFollowup,
                                              writeScope: UIPlacementScope("global"), current: .outside,
                                              target: .inside, state: .update),
            ]
        )

        var currentLayout = initial
        var currentUndo: UIPlacementProtectedUndo?
        var patches: [UIPlacementPatch] = []
        let reader = makeReader(scope: scope)
        await reader.hello(planHello, write: { patch in
            patches.append(patch)
            if patch.operations.first?.op == "undo_grouped_adoption" {
                currentLayout = restored
                currentUndo = nil
                return try JSON.encoder.encode(UIPlacementReceipt(layout: restored))
            }
            currentLayout = applied
            currentUndo = undo
            return try JSON.encoder.encode(UIPlacementReceipt(layout: applied, protectedUndo: undo))
        }, readPlan: { _, source in
            if currentLayout.revision == applied.revision {
                let empty = UIPlacementPlan(owner: owner, revision: applied.revision, scope: clientScope,
                                            source: source, planDigest: "empty-digest", changes: [])
                return try JSON.encoder.encode(empty)
            }
            return try JSON.encoder.encode(recPlan)
        }) {
            try JSON.encoder.encode(State(layout: currentLayout, recommendation: recommendation, protectedUndo: currentUndo))
        }?.value

        #expect(reader.planSupported)
        let loadedPlan = try #require(await reader.refreshRecommendationPlan())
        #expect(reader.recommendationPlanStatus == .loaded)
        #expect(loadedPlan.defaultSelection == Set(["opaque/new/key", "opaque/timeline/patrol"]))
        #expect(loadedPlan.safeCount == 2 && loadedPlan.overrideCount == 1 && loadedPlan.dormantCount == 1)
        #expect(loadedPlan.globalChangeCount == 2)
        #expect(loadedPlan.totalChangeCount == 4)
        #expect(loadedPlan.containsKey("opaque/timeline/patrol"))

        // Apply recommendation with explicit opaque keys combining placement and timeline changes.
        let recOutcome = await reader.applyRecommendationUpdate(selecting: ["opaque/override/key", "opaque/new/key", "opaque/timeline/patrol"])
        #expect(recOutcome == .applied)
        let firstPatch = try #require(patches.first)
        #expect(firstPatch.presetId == nil)
        #expect(firstPatch.operations == [.applyPlan(UIPlacementApplyPlan(
            revision: initial.revision, planDigest: "plan-rec-1", scope: clientScope,
            source: UIPlacementPlanSource(kind: .recommendation),
            selected: ["opaque/new/key", "opaque/override/key", "opaque/timeline/patrol"]
        ))])
        #expect(reader.protectedUndo == undo)

        // Undo restores pre-image (including a previously applied compact_focus preset marker) and clears protected undo.
        #expect(await reader.undoProtectedChange() == .restored)
        #expect(reader.protectedUndo == nil)
    }

    @Test func planConflictRereadsOnceWithoutReplaying() async throws {
        let clientScope = UIPlacementScope("ios:compact")
        let initial = UIPlacementLayout(owner: owner, revision: UIPlacementRevision("rev-1"))
        let latest = UIPlacementLayout(owner: owner, revision: UIPlacementRevision("rev-2"))
        let recommendation = UIPlacementRecommendation(digest: "digest-1")
        let plan = UIPlacementPlan(
            owner: owner, revision: initial.revision, scope: clientScope,
            source: UIPlacementPlanSource(kind: .recommendation), planDigest: "stale-digest",
            changes: [UIPlacementPlanChange(key: "k1", regionId: header, id: files, leaf: .visibility,
                                            writeScope: clientScope, target: .init(visibility: .more), state: .new)]
        )
        var reads = 0
        var writes = 0
        let reader = makeReader()
        await reader.hello(planHello, write: { _ in
            writes += 1
            throw UIPlacementReader.HTTPFailure(status: 409, code: UIPlacementRejectCode.planConflict.rawValue)
        }, readPlan: { _, _ in
            try JSON.encoder.encode(plan)
        }) {
            reads += 1
            return try JSON.encoder.encode(State(layout: reads == 1 ? initial : latest, recommendation: recommendation))
        }?.value
        _ = await reader.refreshRecommendationPlan()
        #expect(await reader.applyRecommendationUpdate(selecting: ["k1"]) == .conflict)
        #expect(writes == 1)
        #expect(reads == 2)
        #expect(reader.editor(for: files).feedback == .conflict)
    }

    @Test func olderHubWithoutPlanCapabilityHidesRecommendationsAndPresetsWhileKeepingSingleItemEdits() async throws {
        let binding = UIPlacementBinding(hosts: ["ios", "macos"])
        let initial = UIPlacementLayout(
            owner: owner, revision: UIPlacementRevision("rev-1"),
            baseline: [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: header,
                                         entries: [UIPlacementEntry(id: files, binding: binding, visibility: .pinned)])]
        )
        var edited = initial
        edited.revision = UIPlacementRevision("rev-2")
        edited.overrides = [UIPlacementBucket(scope: UIPlacementScope("ios:compact"), regionId: header,
                                              entries: [UIPlacementEntry(id: files, visibility: .hidden)])]
        let recommendation = UIPlacementRecommendation(
            digest: "digest-1", baseline: initial.baseline,
            presets: [UIPlacementPreset(id: .compactFocus, overrides: [])]
        )
        var current = initial
        var patches: [UIPlacementPatch] = []
        let reader = makeReader()
        await reader.hello(legacyHello, write: { patch in
            patches.append(patch)
            current = edited
            return try JSON.encoder.encode(UIPlacementReceipt(layout: edited))
        }, readPlan: { _, _ in
            Issue.record("Older Hub without ui_placements_plan_v1 must never be queried for plans")
            return Data()
        }) {
            try JSON.encoder.encode(State(layout: current, recommendation: recommendation))
        }?.value

        // One-click recommendation adoption is hidden/unavailable on older Hubs.
        #expect(!reader.planSupported)
        #expect(reader.recommendationPlan == nil)
        #expect(reader.recommendationPlanStatus == .idle)
        #expect(await reader.applyRecommendationUpdate(selecting: ["any"]) == .unavailable)
        #expect(patches.isEmpty)

        // Single-item editing stays completely available!
        await reader.edit(.setVisibility(.hidden), entry: files, in: header)
        #expect(patches.count == 1)
        #expect(reader.projection(in: header)?.visibility(of: files) == .hidden)
    }

    @Test func planQueryFormatsScopeSourcePresetAndView() throws {
        let recQuery = UIPlacementHello.planQuery(
            scope: .iPhone, source: UIPlacementPlanSource(kind: .recommendation), hello: planHello
        )
        #expect(recQuery == [
            "scope": "ios:compact",
            "source": "recommendation",
            "view": UIPlacementHello.entryPresentationFeature,
        ])
        let presetQuery = UIPlacementHello.planQuery(
            scope: .mac, source: UIPlacementPlanSource(kind: .preset, presetId: .compactFocus), hello: planHello
        )
        #expect(presetQuery == [
            "scope": "macos:regular",
            "source": "preset",
            "preset": "compact_focus",
            "view": UIPlacementHello.entryPresentationFeature,
        ])
    }

    @Test func planQueryIncludesTimeline1OnlyWhenTimelineV1AdvertisedAndNeverResolved() throws {
        let fullHello = UIPlacementHello(features: [
            UIPlacementHello.feature,
            UIPlacementHello.entryPresentationFeature,
            UIPlacementHello.resolvedFeature,
            UIPlacementHello.planFeature,
            UIPlacementHello.timelineV1Feature,
            UIPlacementHello.timelineV2Feature,
        ], owner: owner)
        let query = UIPlacementHello.planQuery(
            scope: .iPhone, source: UIPlacementPlanSource(kind: .recommendation), hello: fullHello
        )
        #expect(query["timeline"] == "1")
        #expect(query["resolved"] == nil)
        #expect(query["view"] == UIPlacementHello.entryPresentationFeature)

        // GET /placements includes resolved + timeline=1; PATCH /placements includes timeline=1 and NEVER resolved=.
        let getQuery = UIPlacementHello.publicQuery(hello: fullHello, resolvedHost: .ios, isPatch: false)
        #expect(getQuery == [
            "view": UIPlacementHello.entryPresentationFeature,
            "resolved": "ios",
            "timeline": "1",
        ])
        let patchQuery = UIPlacementHello.publicQuery(hello: fullHello, resolvedHost: .ios, isPatch: true)
        #expect(patchQuery == [
            "view": UIPlacementHello.entryPresentationFeature,
            "timeline": "1",
        ])
        #expect(patchQuery["resolved"] == nil)

        // Hub UIPlacementQueriesSupported gates ?timeline=1 on ui_placements_timeline_v1 specifically.
        let v2OnlyHello = UIPlacementHello(features: [
            UIPlacementHello.feature,
            UIPlacementHello.entryPresentationFeature,
            UIPlacementHello.planFeature,
            UIPlacementHello.timelineV2Feature,
        ], owner: owner)
        let v2Query = UIPlacementHello.planQuery(
            scope: .iPhone, source: UIPlacementPlanSource(kind: .recommendation), hello: v2OnlyHello
        )
        #expect(v2Query["timeline"] == nil)
        #expect(UIPlacementHello.publicQuery(hello: v2OnlyHello, resolvedHost: .ios, isPatch: true)["timeline"] == nil)
    }

    @Test func planRevisionMismatchTriggersSingleRereadWithoutReplaying() async throws {
        let clientScope = UIPlacementScope("ios:compact")
        let rev1 = UIPlacementLayout(owner: owner, revision: UIPlacementRevision("rev-1"))
        let rev2 = UIPlacementLayout(owner: owner, revision: UIPlacementRevision("rev-2"))
        let recommendation = UIPlacementRecommendation(digest: "digest-1")
        let rev2Plan = UIPlacementPlan(
            owner: owner, revision: rev2.revision, scope: clientScope,
            source: UIPlacementPlanSource(kind: .recommendation), planDigest: "digest-rev-2",
            changes: [UIPlacementPlanChange(key: "k1", regionId: header, id: files, leaf: .visibility,
                                            writeScope: clientScope, target: .init(visibility: .more), state: .new)]
        )

        var reads = 0
        var writes = 0
        let reader = makeReader()
        await reader.hello(planHello, write: { _ in
            writes += 1
            return Data()
        }, readPlan: { _, _ in
            // First plan arrives with rev-2 while reader still holds rev-1.
            try JSON.encoder.encode(rev2Plan)
        }) {
            reads += 1
            return try JSON.encoder.encode(State(layout: reads == 1 ? rev1 : rev2, recommendation: recommendation))
        }?.value

        // Explicit refresh while still on rev-1 sees rev-2 plan -> clears stale plan and completes a single reread.
        let fetched = await reader.refreshRecommendationPlan()
        #expect(fetched == nil || fetched?.revision == rev2.revision)
        #expect(reads == 2)
        #expect(writes == 0)
        #expect(reader.editor().status == .ready)
    }

    @Test func noOpApplyPlanReceiptWithUnchangedRevisionSucceedsAndMatchesOuterRevision() async throws {
        let clientScope = UIPlacementScope("ios:compact")
        let initial = UIPlacementLayout(owner: owner, revision: UIPlacementRevision("rev-1"))
        let recommendation = UIPlacementRecommendation(digest: "digest-1")
        let plan = UIPlacementPlan(
            owner: owner, revision: initial.revision, scope: clientScope,
            source: UIPlacementPlanSource(kind: .recommendation), planDigest: "noop-digest",
            changes: [UIPlacementPlanChange(key: "k-noop", regionId: header, id: files, leaf: .visibility,
                                            writeScope: clientScope, target: .init(visibility: .more), state: .new)]
        )
        var capturedPatch: UIPlacementPatch?
        var reads = 0
        let reader = makeReader()
        await reader.hello(planHello, write: { patch in
            capturedPatch = patch
            // Server returns HTTP 200 with unchanged revision for no-op apply_plan.
            return try JSON.encoder.encode(UIPlacementReceipt(layout: initial))
        }, readPlan: { _, _ in
            try JSON.encoder.encode(plan)
        }) {
            reads += 1
            return try JSON.encoder.encode(State(layout: initial, recommendation: recommendation))
        }?.value
        _ = await reader.refreshRecommendationPlan()

        let outcome = await reader.applyRecommendationUpdate(selecting: ["k-noop"])
        #expect(outcome == .applied)
        let patch = try #require(capturedPatch)
        #expect(patch.revision == plan.revision)
        if case .applyPlan(let op) = patch.operations.first {
            #expect(op.revision == plan.revision)
        } else {
            Issue.record("expected apply_plan operation")
        }
        #expect(reader.editor().status == .ready)
        #expect(reader.editor().feedback == nil)
        #expect(reads >= 2)
    }

    @Test func http413AndTooLargeCodeDoNotFallBackToGenericSaveFailed() async throws {
        let clientScope = UIPlacementScope("ios:compact")
        let initial = UIPlacementLayout(owner: owner, revision: UIPlacementRevision("rev-1"))
        let recommendation = UIPlacementRecommendation(digest: "digest-1")
        let plan = UIPlacementPlan(
            owner: owner, revision: initial.revision, scope: clientScope,
            source: UIPlacementPlanSource(kind: .recommendation), planDigest: "big-digest",
            changes: [UIPlacementPlanChange(key: "k-big", regionId: header, id: files, leaf: .visibility,
                                            writeScope: clientScope, target: .init(visibility: .more), state: .new)]
        )
        for failure in [
            UIPlacementReader.HTTPFailure(status: 413, code: "too_large"),
            UIPlacementReader.HTTPFailure(status: 413, code: nil),
            UIPlacementReader.HTTPFailure(status: 400, code: "too_large"),
        ] {
            var reads = 0
            let reader = makeReader()
            await reader.hello(planHello, write: { _ in
                throw failure
            }, readPlan: { _, _ in
                try JSON.encoder.encode(plan)
            }) {
                reads += 1
                return try JSON.encoder.encode(State(layout: initial, recommendation: recommendation))
            }?.value
            _ = await reader.refreshRecommendationPlan()
            let readsBefore = reads
            #expect(await reader.applyRecommendationUpdate(selecting: ["k-big"]) == .failed)
            #expect(reads == readsBefore)
            #expect(reader.editor().status == .ready)
            #expect(reader.editor().feedback == .tooLarge)
            #expect(reader.editor().feedback != .saveFailed)
        }
    }

    @Test func decodePlanRejectsMismatchedScopeSourceAndUnexpectedRecommendationPresetId() async throws {
        let clientScope = UIPlacementScope("ios:compact")
        let initial = UIPlacementLayout(owner: owner, revision: UIPlacementRevision("rev-1"))
        let recommendation = UIPlacementRecommendation(digest: "digest-1")
        let badPlans: [UIPlacementPlan] = [
            // Wrong scope (ios:regular returned for ios:compact)
            UIPlacementPlan(
                owner: owner, revision: initial.revision, scope: UIPlacementScope("ios:regular"),
                source: UIPlacementPlanSource(kind: .recommendation), planDigest: "d1", changes: []
            ),
            // Wrong source kind (preset returned for recommendation)
            UIPlacementPlan(
                owner: owner, revision: initial.revision, scope: clientScope,
                source: UIPlacementPlanSource(kind: .preset, presetId: .compactFocus), planDigest: "d2", changes: []
            ),
            // Recommendation response carrying unexpected preset_id
            UIPlacementPlan(
                owner: owner, revision: initial.revision, scope: clientScope,
                source: UIPlacementPlanSource(kind: .recommendation, presetId: .compactFocus), planDigest: "d3", changes: []
            ),
        ]
        for returned in badPlans {
            var reads = 0
            let reader = makeReader()
            await reader.hello(planHello, write: { _ in Data() }, readPlan: { _, _ in
                try JSON.encoder.encode(returned)
            }) {
                reads += 1
                return try JSON.encoder.encode(State(layout: initial, recommendation: recommendation))
            }?.value
            let result = await reader.refreshRecommendationPlan()
            #expect(result == nil)
            #expect(reader.recommendationPlanStatus == .failed)
            #expect(reads == 1)
        }
    }

    @Test func transientRecommendationPlanFailureExposesFailedStatusAndRecoversOnRetry() async throws {
        let clientScope = UIPlacementScope("ios:compact")
        let initial = UIPlacementLayout(owner: owner, revision: UIPlacementRevision("rev-1"))
        let recommendation = UIPlacementRecommendation(digest: "digest-1")
        let goodPlan = UIPlacementPlan(
            owner: owner, revision: initial.revision, scope: clientScope,
            source: UIPlacementPlanSource(kind: .recommendation), planDigest: "plan-after-retry",
            changes: [
                UIPlacementPlanChange(key: "k-retry", regionId: header, id: files, leaf: .visibility,
                                      writeScope: clientScope, current: .init(visibility: .pinned),
                                      target: .init(visibility: .more), state: .update),
            ]
        )

        @MainActor final class Control {
            var shouldFailPlan = true
            var planReads = 0
        }
        let control = Control()
        let reader = makeReader()
        await reader.hello(planHello, write: { _ in Data() }, readPlan: { _, _ in
            control.planReads += 1
            if control.shouldFailPlan {
                throw UIPlacementReader.HTTPFailure(status: 503, code: "unavailable")
            }
            return try JSON.encoder.encode(goodPlan)
        }) {
            try JSON.encoder.encode(State(layout: initial, recommendation: recommendation))
        }?.value

        // Explicit refresh sees the transient failure while layout editor stays .ready (editor.canRetry == false).
        let failedResult = await reader.refreshRecommendationPlan()
        #expect(failedResult == nil)
        #expect(reader.editor().status == .ready)
        #expect(!reader.editor().canRetry)
        #expect(reader.recommendationPlan == nil)
        #expect(reader.recommendationPlanStatus == .failed)

        // Manual retry via retryRecommendationPlan() recovers without requiring a full layout reread.
        control.shouldFailPlan = false
        let retryTask = try #require(reader.retryRecommendationPlan())
        let recovered = try #require(await retryTask.value)
        #expect(recovered == goodPlan)
        #expect(reader.recommendationPlan == goodPlan)
        #expect(reader.recommendationPlanStatus == .loaded)
        #expect(control.planReads >= 2)
    }

    @Test func conflictRereadFollowedByTransientPlanFailureRecoversOnRetry() async throws {
        let clientScope = UIPlacementScope("ios:compact")
        let rev1 = UIPlacementLayout(owner: owner, revision: UIPlacementRevision("rev-1"))
        let rev2 = UIPlacementLayout(owner: owner, revision: UIPlacementRevision("rev-2"))
        let recommendation = UIPlacementRecommendation(digest: "digest-1")
        let rev1Plan = UIPlacementPlan(
            owner: owner, revision: rev1.revision, scope: clientScope,
            source: UIPlacementPlanSource(kind: .recommendation), planDigest: "plan-rev-1",
            changes: [
                UIPlacementPlanChange(key: "k1", regionId: header, id: files, leaf: .visibility,
                                      writeScope: clientScope, target: .init(visibility: .more), state: .new),
            ]
        )
        let rev2Plan = UIPlacementPlan(
            owner: owner, revision: rev2.revision, scope: clientScope,
            source: UIPlacementPlanSource(kind: .recommendation), planDigest: "plan-rev-2",
            changes: [
                UIPlacementPlanChange(key: "k2", regionId: header, id: newChat, leaf: .visibility,
                                      writeScope: clientScope, target: .init(visibility: .more), state: .new),
            ]
        )

        @MainActor final class Control {
            var currentLayout: UIPlacementLayout
            var failRev2Plan = true
            init(layout: UIPlacementLayout) { self.currentLayout = layout }
        }
        let control = Control(layout: rev1)
        let reader = makeReader()
        await reader.hello(planHello, write: { _ in
            control.currentLayout = rev2
            throw UIPlacementReader.HTTPFailure(status: 409, code: UIPlacementRejectCode.planConflict.rawValue)
        }, readPlan: { _, _ in
            if control.currentLayout.revision == rev1.revision {
                return try JSON.encoder.encode(rev1Plan)
            }
            if control.failRev2Plan {
                throw UIPlacementReader.HTTPFailure(status: 500)
            }
            return try JSON.encoder.encode(rev2Plan)
        }) {
            try JSON.encoder.encode(State(layout: control.currentLayout, recommendation: recommendation))
        }?.value

        #expect(await reader.refreshRecommendationPlan() == rev1Plan)
        #expect(await reader.applyRecommendationUpdate(selecting: ["k1"]) == .conflict)
        // Wait for the background plan refresh triggered by conflict reread to settle into .failed.
        _ = await reader.refreshRecommendationPlan()
        #expect(reader.editor().status == .ready)
        #expect(!reader.editor().canRetry)
        #expect(reader.recommendationPlan == nil)
        #expect(reader.recommendationPlanStatus == .failed)

        // Sheet retry recovers the rev-2 plan cleanly.
        control.failRev2Plan = false
        let retryTask = try #require(reader.retryRecommendationPlan())
        #expect(await retryTask.value == rev2Plan)
        #expect(reader.recommendationPlan == rev2Plan)
        #expect(reader.recommendationPlanStatus == .loaded)
    }

    @Test func displayableFilterDropsUnknownItemsAndKeepsAllRealApplePlanChangesIntact() async throws {
        let clientScope = UIPlacementScope("ios:compact")
        let initial = UIPlacementLayout(owner: owner, revision: UIPlacementRevision("rev-1"))
        let recommendation = UIPlacementRecommendation(
            digest: "rec-digest-v1",
            presets: [UIPlacementPreset(id: .compactFocus, overrides: [])]
        )
        let mixedPlan = UIPlacementPlan(
            owner: owner, revision: initial.revision, scope: clientScope,
            source: UIPlacementPlanSource(kind: .recommendation), planDigest: "mixed-plan-digest",
            changes: [
                UIPlacementPlanChange(key: "known/vis", regionId: header, id: files, leaf: .visibility,
                                      writeScope: clientScope, target: .init(visibility: .more), state: .new),
                UIPlacementPlanChange(key: "unknown/region", regionId: UIPlacementRegionID("core/future.region"),
                                      id: UIPlacementID("core/future.entry"), leaf: .binding,
                                      writeScope: clientScope, target: .init(visibility: .pinned), state: .new),
                UIPlacementPlanChange(key: "unknown/entry", regionId: header,
                                      id: UIPlacementID("core/conversation.future-button"), leaf: .binding,
                                      writeScope: clientScope, target: .init(visibility: .pinned), state: .new),
                UIPlacementPlanChange(key: "known/order", regionId: header, leaf: .order,
                                      writeScope: clientScope,
                                      current: .init(order: [files, UIPlacementID("core/conversation.future-button"), newChat]),
                                      target: .init(order: [newChat, UIPlacementID("core/conversation.future-button"), files]),
                                      state: .update),
            ],
            timelineChanges: [
                UIPlacementTimelinePlanChange(key: "known/tl", classId: .supervision,
                                              writeScope: UIPlacementScope("global"), current: .outside,
                                              target: .inside, state: .update),
                UIPlacementTimelinePlanChange(key: "unknown/tl", classId: .unknown("future_timeline_class"),
                                              writeScope: UIPlacementScope("global"), current: .outside,
                                              target: .inside, state: .new),
            ]
        )
        var capturedPatch: UIPlacementPatch?
        let reader = makeReader()
        await reader.hello(planHello, write: { patch in
            capturedPatch = patch
            return try JSON.encoder.encode(UIPlacementReceipt(layout: initial))
        }, readPlan: { _, _ in
            try JSON.encoder.encode(mixedPlan)
        }) {
            try JSON.encoder.encode(State(layout: initial, recommendation: recommendation))
        }?.value

        let plan = try #require(await reader.refreshRecommendationPlan())
        // Unknown region, unknown entry, and unknown timeline class MUST NOT appear, be counted, or be checked.
        #expect(plan.changes.map(\.key) == ["known/vis", "known/order"])
        #expect(plan.timelineChangesList.map(\.key) == ["known/tl"])
        #expect(plan.totalChangeCount == 3)
        #expect(plan.defaultSelection == Set(["known/vis", "known/order", "known/tl"]))
        // Order diff strips unknown entry IDs while preserving revision, planDigest, scope, source, and opaque keys.
        let orderChange = try #require(plan.changes.first { $0.key == "known/order" })
        #expect(orderChange.current?.order == [files, newChat])
        #expect(orderChange.target.order == [newChat, files])
        #expect(plan.revision == initial.revision)
        #expect(plan.planDigest == "mixed-plan-digest")

        // Submitting defaultSelection never submits unknown keys, and preserves exact planDigest/scope/source.
        #expect(await reader.applyRecommendationUpdate(selecting: plan.defaultSelection) == .applied)
        if case .applyPlan(let op) = capturedPatch?.operations.first {
            #expect(op.planDigest == "mixed-plan-digest")
            #expect(op.revision == initial.revision)
            #expect(op.selected == ["known/vis", "known/order", "known/tl"])
        } else {
            Issue.record("expected apply_plan")
        }

        // Preset plans share the exact same displayable filter on both fetch and supplied-plan apply.
        let presetPlan = UIPlacementPlan(
            owner: owner, revision: initial.revision, scope: clientScope,
            source: UIPlacementPlanSource(kind: .preset, presetId: .compactFocus), planDigest: "preset-mixed-digest",
            changes: [
                UIPlacementPlanChange(key: "preset/known", regionId: header, id: files, leaf: .visibility,
                                      writeScope: clientScope, current: .init(visibility: .pinned),
                                      target: .init(visibility: .more), state: .update),
                UIPlacementPlanChange(key: "preset/unknown-entry", regionId: header,
                                      id: UIPlacementID("core/conversation.future-only"), leaf: .visibility,
                                      writeScope: clientScope, current: nil,
                                      target: .init(visibility: .pinned), state: .new),
            ],
            timelineChanges: [
                UIPlacementTimelinePlanChange(key: "preset/unknown-tl",
                                              classId: .unknown("future_preset_class"),
                                              writeScope: UIPlacementScope("global"), current: nil,
                                              target: .inside, state: .new),
            ]
        )
        let filteredPreset = presetPlan.filteringDisplayable(regions: [
            UIPlacementRegion(id: header, entries: [files, newChat]),
        ])
        #expect(filteredPreset.changes.map(\.key) == ["preset/known"])
        #expect(filteredPreset.timelineChangesList.isEmpty)
        #expect(filteredPreset.planDigest == "preset-mixed-digest")
        #expect(filteredPreset.revision == initial.revision)
    }

    @Test func recommendationDigestRemainsStableAcrossSingleItemEditWhilePlanDigestChanges() async throws {
        let globalScope = UIPlacementScope("global")
        let clientScope = UIPlacementScope("ios:compact")
        let initial = UIPlacementLayout(
            owner: owner, revision: UIPlacementRevision("rev-1"),
            baseline: [UIPlacementBucket(scope: globalScope, regionId: header, entries: [
                UIPlacementEntry(id: files, binding: UIPlacementBinding(hosts: ["ios"]), visibility: .more),
                UIPlacementEntry(id: newChat, binding: UIPlacementBinding(hosts: ["ios"]), visibility: .pinned),
            ])]
        )
        var afterSingleEdit = initial
        afterSingleEdit.revision = UIPlacementRevision("rev-2")
        afterSingleEdit.overrides = [UIPlacementBucket(scope: clientScope, regionId: header, entries: [
            UIPlacementEntry(id: newChat, visibility: .more),
        ])]

        @MainActor final class Box {
            var layout: UIPlacementLayout
            var recommendation: UIPlacementRecommendation
            init(layout: UIPlacementLayout, recommendation: UIPlacementRecommendation) {
                self.layout = layout
                self.recommendation = recommendation
            }
        }
        let box = Box(layout: initial, recommendation: UIPlacementRecommendation(digest: "rec-digest-v1", baseline: [
            UIPlacementBucket(scope: globalScope, regionId: header, entries: [
                UIPlacementEntry(id: files, binding: UIPlacementBinding(hosts: ["ios"]), visibility: .pinned),
                UIPlacementEntry(id: newChat, binding: UIPlacementBinding(hosts: ["ios"]), visibility: .pinned),
            ]),
        ]))

        let reader = UIPlacementReader(scope: .iPhone, region: UIPlacementRegion(id: header, entries: [files, newChat]))
        let hello = UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.entryPresentationFeature, UIPlacementHello.planFeature],
                                     owner: owner)
        await reader.hello(hello, write: { _ in
            box.layout = afterSingleEdit
            return try JSON.encoder.encode(UIPlacementReceipt(layout: afterSingleEdit))
        }, readPlan: { _, _ in
            let digest = box.layout.revision.rawValue == "rev-1" ? "plan-digest-rev1" : "plan-digest-rev2"
            let plan = UIPlacementPlan(
                owner: owner, revision: box.layout.revision, scope: clientScope,
                source: UIPlacementPlanSource(kind: .recommendation), planDigest: digest,
                changes: [
                    UIPlacementPlanChange(key: "rec/files", regionId: header, id: files, leaf: .visibility,
                                          writeScope: clientScope, current: .init(visibility: .more),
                                          target: .init(visibility: .pinned), state: .update),
                ]
            )
            return try JSON.encoder.encode(plan)
        }) {
            try JSON.encoder.encode(State(layout: box.layout, recommendation: box.recommendation))
        }?.value

        let initialPlan = try #require(await reader.refreshRecommendationPlan())
        let ignoredDigest = reader.recommendationDigest
        #expect(ignoredDigest == "rec-digest-v1")
        #expect(initialPlan.planDigest == "plan-digest-rev1")

        // User edits an unrelated control: layout.revision and plan.planDigest change, but recommendation.digest stays identical.
        await reader.edit(.setVisibility(.more), entry: newChat)
        let planAfterEdit = try #require(await reader.refreshRecommendationPlan())
        #expect(planAfterEdit.revision == UIPlacementRevision("rev-2"))
        #expect(planAfterEdit.planDigest == "plan-digest-rev2")
        #expect(planAfterEdit.planDigest != initialPlan.planDigest)
        #expect(reader.recommendationDigest == ignoredDigest)

        // When the server ships a new recommendation digest, the ignore key no longer matches.
        box.recommendation = UIPlacementRecommendation(digest: "rec-digest-v2", baseline: box.recommendation.baseline)
        reader.recommendationChanged()
        try await Task.sleep(for: .milliseconds(30))
        #expect(reader.recommendationDigest == "rec-digest-v2")
        #expect(reader.recommendationDigest != ignoredDigest)
    }

    /// Real trimmed server plan snapshots for ios:compact (21 rec / 3 preset), ios:regular (19 rec / 2 preset),
    /// and macos:regular (2 rec / 2 preset). Every change survives displayable filtering with zero drops while
    /// unknown future regions, entries, and timeline classes are excluded.
    @Test func realApplePlanSnippetsKeepExactCountsAfterDisplayableFilter() throws {
        let iosRegions: [UIPlacementRegion] = [
            UIPlacementRegion(id: UIPlacementRegionID("core/conversation.header"), entries: [
                UIPlacementID("core/conversation.new-chat"),
                UIPlacementID("core/conversation.files"),
                UIPlacementID("core/conversation.terminal"),
            ]),
            UIPlacementRegion(id: UIPlacementRegionID("core/model.agy-accounts"), entries: [
                UIPlacementID("core/model.agy-manage-accounts"),
            ]),
            UIPlacementRegion(id: UIPlacementRegionID("core/message.footer"), entries: [
                UIPlacementID("core/message.select-messages"),
            ]),
            UIPlacementRegion(id: UIPlacementRegionID("core/composer.actions"), entries: [
                UIPlacementID("core/composer.reference-knowledge"),
                UIPlacementID("core/composer.reference-todo"),
                UIPlacementID("core/composer.reference-inbox"),
                UIPlacementID("core/composer.camera"),
                UIPlacementID("core/composer.scan-document"),
                UIPlacementID("module/glasses/photo"),
                UIPlacementID("core/composer.extension-prompts"),
                UIPlacementID("module/voice/call"),
                UIPlacementID("core/composer.pin-conversation-model"),
            ]),
            UIPlacementRegion(id: UIPlacementRegionID("core/files.preview-toolbar"), entries: [
                UIPlacementID("core/files.archive-entry-download"),
            ]),
            UIPlacementRegion(id: UIPlacementRegionID("core/navigation.sidebar-conversations"), entries: [
                UIPlacementID("core/navigation.conversation-row-direction-badge"),
            ]),
            UIPlacementRegion(id: UIPlacementRegionID("core/navigation.mobile-tab-bar"), entries: [
                UIPlacementID("core/navigation.tab-messages"),
            ]),
            UIPlacementRegion(id: UIPlacementRegionID("core/inbox.list-toolbar"), entries: [
                UIPlacementID("core/inbox.selection-actions"),
            ]),
            UIPlacementRegion(id: UIPlacementRegionID("core/agents.directory-actions"), entries: [
                UIPlacementID("core/agents.directory-search"),
            ]),
            UIPlacementRegion(id: UIPlacementRegionID("core/agents.row-menu"), entries: [
                UIPlacementID("core/agents.row-seen"),
                UIPlacementID("core/agents.row-pin"),
                UIPlacementID("core/agents.row-rename"),
                UIPlacementID("core/agents.row-close"),
            ]),
        ]
        let macRegions: [UIPlacementRegion] = [
            UIPlacementRegion(id: UIPlacementRegionID("core/conversation.header"), entries: [
                UIPlacementID("core/conversation.terminal"),
            ]),
            UIPlacementRegion(id: UIPlacementRegionID("core/navigation.sidebar-conversations"), entries: [
                UIPlacementID("core/navigation.conversation-row-direction-badge"),
            ]),
        ]

        let fixtures: [(json: String, regions: [UIPlacementRegion], expectedCount: Int)] = [
            (Self.realIOSCompactRecJSON, iosRegions, 21),
            (Self.realIOSCompactPresetJSON, iosRegions, 3),
            (Self.realIOSRegularRecJSON, iosRegions, 19),
            (Self.realIOSRegularPresetJSON, iosRegions, 2),
            (Self.realMacOSRegularRecJSON, macRegions, 2),
            (Self.realMacOSRegularPresetJSON, macRegions, 2),
        ]

        for fixture in fixtures {
            let raw = try JSON.decoder.decode(UIPlacementPlan.self, from: Data(fixture.json.utf8))
            #expect(raw.changes.count == fixture.expectedCount)
            let filtered = raw.filteringDisplayable(regions: fixture.regions)
            #expect(filtered.changes == raw.changes)
            #expect(filtered.planDigest == raw.planDigest)
            #expect(filtered.revision == raw.revision)
            #expect(filtered.scope == raw.scope)
            #expect(filtered.source == raw.source)
        }
    }

    private static let realIOSCompactRecJSON = #"""
    {"changes":[{"key":"core/conversation.header::limit","leaf":"limit","region_id":"core/conversation.header","state":"update","target":{"limit":4},"write_scope":"ios:compact"},{"current":{"visibility":"pinned"},"id":"core/model.agy-manage-accounts","key":"core/model.agy-accounts:core/model.agy-manage-accounts:binding","leaf":"binding","region_id":"core/model.agy-accounts","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"more"},"id":"core/message.select-messages","key":"core/message.footer:core/message.select-messages:binding","leaf":"binding","region_id":"core/message.footer","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"more"},"id":"core/composer.reference-knowledge","key":"core/composer.actions:core/composer.reference-knowledge:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"more"},"id":"core/composer.reference-todo","key":"core/composer.actions:core/composer.reference-todo:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"more"},"id":"core/composer.reference-inbox","key":"core/composer.actions:core/composer.reference-inbox:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"more"},"id":"core/composer.camera","key":"core/composer.actions:core/composer.camera:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"more"},"id":"core/composer.scan-document","key":"core/composer.actions:core/composer.scan-document:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"more"},"id":"module/glasses/photo","key":"core/composer.actions:module/glasses/photo:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"more"},"id":"core/composer.extension-prompts","key":"core/composer.actions:core/composer.extension-prompts:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"pinned"},"id":"module/voice/call","key":"core/composer.actions:module/voice/call:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"pinned"},"id":"core/composer.pin-conversation-model","key":"core/composer.actions:core/composer.pin-conversation-model:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"pinned"},"id":"core/files.archive-entry-download","key":"core/files.preview-toolbar:core/files.archive-entry-download:binding","leaf":"binding","region_id":"core/files.preview-toolbar","state":"new","target":{"visibility":"more"},"write_scope":"ios:compact"},{"key":"core/navigation.sidebar-conversations::limit","leaf":"limit","region_id":"core/navigation.sidebar-conversations","state":"update","target":{"limit":5},"write_scope":"ios:compact"},{"key":"core/navigation.mobile-tab-bar::limit","leaf":"limit","region_id":"core/navigation.mobile-tab-bar","state":"update","target":{"limit":4},"write_scope":"ios:compact"},{"current":{"visibility":"more"},"id":"core/inbox.selection-actions","key":"core/inbox.list-toolbar:core/inbox.selection-actions:binding","leaf":"binding","region_id":"core/inbox.list-toolbar","state":"new","target":{"visibility":"pinned"},"write_scope":"ios:compact"},{"current":{"visibility":"pinned"},"id":"core/agents.directory-search","key":"core/agents.directory-actions:core/agents.directory-search:binding","leaf":"binding","region_id":"core/agents.directory-actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"pinned"},"id":"core/agents.row-seen","key":"core/agents.row-menu:core/agents.row-seen:binding","leaf":"binding","region_id":"core/agents.row-menu","state":"new","target":{"visibility":"more"},"write_scope":"ios:compact"},{"current":{"visibility":"pinned"},"id":"core/agents.row-pin","key":"core/agents.row-menu:core/agents.row-pin:binding","leaf":"binding","region_id":"core/agents.row-menu","state":"new","target":{"visibility":"more"},"write_scope":"ios:compact"},{"current":{"visibility":"pinned"},"id":"core/agents.row-rename","key":"core/agents.row-menu:core/agents.row-rename:binding","leaf":"binding","region_id":"core/agents.row-menu","state":"new","target":{"visibility":"more"},"write_scope":"ios:compact"},{"current":{"visibility":"pinned"},"id":"core/agents.row-close","key":"core/agents.row-menu:core/agents.row-close:binding","leaf":"binding","region_id":"core/agents.row-menu","state":"new","target":{"visibility":"more"},"write_scope":"ios:compact"}],"owner":{"hub_scope":"home-hub","kind":"hub_public","manager_id":"carrier"},"plan_digest":"751eb44dfe99ab42b7acb2bc4f728040f49c972d6454728846798bcf8571e8b7","revision":"r-empty","scope":"ios:compact","source":{"kind":"recommendation"}}
    """#

    private static let realIOSCompactPresetJSON = #"""
    {"changes":[{"key":"core/conversation.header::limit","leaf":"limit","region_id":"core/conversation.header","state":"update","target":{"limit":2},"write_scope":"ios:compact"},{"current":{"visibility":"pinned"},"id":"core/conversation.new-chat","key":"core/conversation.header:core/conversation.new-chat:visibility","leaf":"visibility","region_id":"core/conversation.header","state":"new","target":{"visibility":"more"},"write_scope":"ios:compact"},{"key":"core/navigation.sidebar-conversations::limit","leaf":"limit","region_id":"core/navigation.sidebar-conversations","state":"update","target":{"limit":3},"write_scope":"ios:compact"}],"owner":{"hub_scope":"home-hub","kind":"hub_public","manager_id":"carrier"},"plan_digest":"92dc7d5cd714ff34b7a4f1dee805ea5d1dd45868e6e10dac1eea60889939c9a4","revision":"r-empty","scope":"ios:compact","source":{"kind":"preset","preset_id":"compact_focus"}}
    """#

    private static let realIOSRegularRecJSON = #"""
    {"changes":[{"key":"core/conversation.header::limit","leaf":"limit","region_id":"core/conversation.header","state":"update","target":{"limit":4},"write_scope":"ios:regular"},{"current":{"visibility":"pinned"},"id":"core/model.agy-manage-accounts","key":"core/model.agy-accounts:core/model.agy-manage-accounts:binding","leaf":"binding","region_id":"core/model.agy-accounts","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"more"},"id":"core/message.select-messages","key":"core/message.footer:core/message.select-messages:binding","leaf":"binding","region_id":"core/message.footer","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"more"},"id":"core/composer.reference-knowledge","key":"core/composer.actions:core/composer.reference-knowledge:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"more"},"id":"core/composer.reference-todo","key":"core/composer.actions:core/composer.reference-todo:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"more"},"id":"core/composer.reference-inbox","key":"core/composer.actions:core/composer.reference-inbox:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"more"},"id":"core/composer.camera","key":"core/composer.actions:core/composer.camera:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"more"},"id":"core/composer.scan-document","key":"core/composer.actions:core/composer.scan-document:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"more"},"id":"module/glasses/photo","key":"core/composer.actions:module/glasses/photo:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"more"},"id":"core/composer.extension-prompts","key":"core/composer.actions:core/composer.extension-prompts:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"pinned"},"id":"module/voice/call","key":"core/composer.actions:module/voice/call:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"pinned"},"id":"core/composer.pin-conversation-model","key":"core/composer.actions:core/composer.pin-conversation-model:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"pinned"},"id":"core/files.archive-entry-download","key":"core/files.preview-toolbar:core/files.archive-entry-download:binding","leaf":"binding","region_id":"core/files.preview-toolbar","state":"new","target":{"visibility":"more"},"write_scope":"ios:regular"},{"key":"core/navigation.sidebar-conversations::limit","leaf":"limit","region_id":"core/navigation.sidebar-conversations","state":"update","target":{"limit":5},"write_scope":"ios:regular"},{"current":{"visibility":"pinned"},"id":"core/agents.directory-search","key":"core/agents.directory-actions:core/agents.directory-search:binding","leaf":"binding","region_id":"core/agents.directory-actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"pinned"},"id":"core/agents.row-seen","key":"core/agents.row-menu:core/agents.row-seen:binding","leaf":"binding","region_id":"core/agents.row-menu","state":"new","target":{"visibility":"more"},"write_scope":"ios:regular"},{"current":{"visibility":"pinned"},"id":"core/agents.row-pin","key":"core/agents.row-menu:core/agents.row-pin:binding","leaf":"binding","region_id":"core/agents.row-menu","state":"new","target":{"visibility":"more"},"write_scope":"ios:regular"},{"current":{"visibility":"pinned"},"id":"core/agents.row-rename","key":"core/agents.row-menu:core/agents.row-rename:binding","leaf":"binding","region_id":"core/agents.row-menu","state":"new","target":{"visibility":"more"},"write_scope":"ios:regular"},{"current":{"visibility":"pinned"},"id":"core/agents.row-close","key":"core/agents.row-menu:core/agents.row-close:binding","leaf":"binding","region_id":"core/agents.row-menu","state":"new","target":{"visibility":"more"},"write_scope":"ios:regular"}],"owner":{"hub_scope":"home-hub","kind":"hub_public","manager_id":"carrier"},"plan_digest":"7b6320d73861f29706751858689697bed51b14d67a5edec283e0df7b204bfc45","revision":"r-empty","scope":"ios:regular","source":{"kind":"recommendation"}}
    """#

    private static let realIOSRegularPresetJSON = #"""
    {"changes":[{"key":"core/conversation.header::limit","leaf":"limit","region_id":"core/conversation.header","state":"update","target":{"limit":2},"write_scope":"ios:regular"},{"key":"core/navigation.sidebar-conversations::limit","leaf":"limit","region_id":"core/navigation.sidebar-conversations","state":"update","target":{"limit":3},"write_scope":"ios:regular"}],"owner":{"hub_scope":"home-hub","kind":"hub_public","manager_id":"carrier"},"plan_digest":"c3f9dc686757223fc5d5c2930a320785126cced362495f1062b68b9a41ebe89d","revision":"r-empty","scope":"ios:regular","source":{"kind":"preset","preset_id":"compact_focus"}}
    """#

    private static let realMacOSRegularRecJSON = #"""
    {"changes":[{"key":"core/conversation.header::limit","leaf":"limit","region_id":"core/conversation.header","state":"update","target":{"limit":4},"write_scope":"macos:regular"},{"key":"core/navigation.sidebar-conversations::limit","leaf":"limit","region_id":"core/navigation.sidebar-conversations","state":"update","target":{"limit":5},"write_scope":"macos:regular"}],"owner":{"hub_scope":"home-hub","kind":"hub_public","manager_id":"carrier"},"plan_digest":"f9882d8516e21242e81802c0b6e3c3eea539b5ca9d5d97b739eb4e778ddadaae","revision":"r-empty","scope":"macos:regular","source":{"kind":"recommendation"}}
    """#

    private static let realMacOSRegularPresetJSON = #"""
    {"changes":[{"key":"core/conversation.header::limit","leaf":"limit","region_id":"core/conversation.header","state":"update","target":{"limit":2},"write_scope":"macos:regular"},{"key":"core/navigation.sidebar-conversations::limit","leaf":"limit","region_id":"core/navigation.sidebar-conversations","state":"update","target":{"limit":3},"write_scope":"macos:regular"}],"owner":{"hub_scope":"home-hub","kind":"hub_public","manager_id":"carrier"},"plan_digest":"e12264f72685a330b13bb0739cda13fa2a4ffbe68cd8a90d4ac6ad8badf0bea1","revision":"r-empty","scope":"macos:regular","source":{"kind":"preset","preset_id":"compact_focus"}}
    """#
}
