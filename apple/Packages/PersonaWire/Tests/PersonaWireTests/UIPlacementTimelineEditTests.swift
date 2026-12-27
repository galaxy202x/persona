import Foundation
import PersonaWire
import Testing

@MainActor struct UIPlacementTimelineEditTests {
    private let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example-hub",
                                           managerId: UIPlacementManagerID("layout-manager"))
    private let regionID = UIPlacementRegionID("core/conversation.header")
    private let tasks = UIPlacementID("core/conversation.tasks")

    private struct StatePayload: Encodable {
        let layout: UIPlacementLayout
        let recommendation: UIPlacementRecommendation
        let effectiveTimeline: [UIPlacementTimelineBucket]

        enum CodingKeys: String, CodingKey {
            case layout, recommendation
            case effectiveTimeline = "effective_timeline"
        }
    }

    private func timelineRecommendation() -> UIPlacementTimelineRecommendation {
        UIPlacementTimelineRecommendation(
            catalog: [
                .init(classId: .supervision, hosts: ["ios", "macos", "web"], defaultPosition: .inside),
                .init(classId: .patrolFollowup, hosts: ["ios", "macos", "web"], defaultPosition: .inside),
                .init(classId: .modeChange, hosts: ["ios", "macos"], defaultPosition: .outside),
                .init(classId: .deviceHandoff, hosts: ["web"], defaultPosition: .outside),
            ],
            baseline: [],
            disclosures: [.collapsed, .expanded],
            groupings: [.adjacent, .sameClass, .single],
            styles: [.compact, .card]
        )
    }

    private func stateData(revision: String, adopted: Bool,
                           overrides: [UIPlacementTimelineBucket] = [],
                           effective: [UIPlacementTimelineBucket] = [
                               UIPlacementTimelineBucket(
                                   scope: UIPlacementScope("ios:compact"),
                                   entries: [
                                       .init(classId: .supervision, position: .inside),
                                       .init(classId: .patrolFollowup, position: .inside),
                                       .init(classId: .modeChange, position: .outside),
                                   ],
                                   initialDisclosure: .collapsed, grouping: .adjacent, style: .compact
                               ),
                           ],
                           includeTimelineRecommendation: Bool = true) throws -> Data {
        let layout = UIPlacementLayout(
            owner: owner,
            revision: UIPlacementRevision(revision),
            timeline: UIPlacementTimelineSection(adopted: adopted, baseline: [], overrides: overrides)
        )
        let recommendation = UIPlacementRecommendation(
            digest: "timeline-recommendation-v2",
            timeline: includeTimelineRecommendation ? timelineRecommendation() : nil
        )
        return try JSON.encoder.encode(StatePayload(
            layout: layout, recommendation: recommendation, effectiveTimeline: effective
        ))
    }

    @Test func firstTimelineEditPrependsTakeOverTimelineWithKeepInactiveChoiceAndRereads() async throws {
        let inactive = [
            UIPlacementTimelineBucket(
                scope: UIPlacementScope("ios:compact"),
                entries: [.init(classId: .modeChange, position: .inside)]
            ),
        ]
        let reader = UIPlacementReader(scope: .iPhone, region: UIPlacementRegion(id: regionID, entries: [tasks]))
        let hello = UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.timelineV2Feature], owner: owner)

        var patches: [UIPlacementPatch] = []
        var adoptedOnServer = false
        var revision = "r1"
        var effective = [
            UIPlacementTimelineBucket(
                scope: UIPlacementScope("ios:compact"),
                entries: [
                    .init(classId: .supervision, position: .inside),
                    .init(classId: .patrolFollowup, position: .inside),
                    .init(classId: .modeChange, position: .outside),
                ],
                initialDisclosure: .collapsed, grouping: .adjacent, style: .compact
            ),
        ]

        await reader.hello(hello, write: { patch in
            patches.append(patch)
            adoptedOnServer = true
            revision = "r2"
            effective = [
                UIPlacementTimelineBucket(
                    scope: UIPlacementScope("ios:compact"),
                    entries: [
                        .init(classId: .supervision, position: .outside),
                        .init(classId: .patrolFollowup, position: .inside),
                        .init(classId: .modeChange, position: .inside),
                    ],
                    initialDisclosure: .expanded, grouping: .sameClass, style: .card
                ),
            ]
            let layout = UIPlacementLayout(
                owner: owner, revision: UIPlacementRevision(revision),
                timeline: UIPlacementTimelineSection(adopted: true, baseline: [], overrides: inactive)
            )
            return try JSON.encoder.encode(UIPlacementReceipt(layout: layout))
        }, read: {
            try stateData(revision: revision, adopted: adoptedOnServer,
                          overrides: adoptedOnServer ? inactive : inactive,
                          effective: effective)
        })?.value

        // Host filtering excludes web-only device_handoff; inactive choices are exposed prior to adoption.
        #expect(reader.timelineEditor.available)
        #expect(!reader.timelineEditor.adopted)
        #expect(reader.timelineEditor.canEdit)
        #expect(reader.timelineEditor.entries.map(\.classId) == [.supervision, .patrolFollowup, .modeChange])
        #expect(reader.timelineEditor.hasInactiveChoices)
        #expect(reader.timelineEditor.inactiveChoices.count == 1)
        #expect(reader.timelineEditor.inactiveChoices.first?.kind == .position(.modeChange, .inside))

        // First edit prepends take_over_timeline as operations[0], followed by the requested edits in one batch.
        let outcome = await reader.editTimeline([
            .setPosition(.supervision, .outside, scope: UIPlacementScope("global")),
            .setScene(initialDisclosure: .expanded, grouping: .sameClass),
        ], keepInactiveChoices: true)

        #expect(outcome == .saved)
        #expect(patches.count == 1)
        let firstPatch = try #require(patches.first)
        #expect(firstPatch.operations.count == 3)
        #expect(firstPatch.operations[0] == .takeOverTimeline(UIPlacementTakeOverTimeline(
            revision: UIPlacementRevision("r1"),
            recommendationDigest: "timeline-recommendation-v2",
            keepInactiveChoices: true
        )))
        #expect(firstPatch.operations[1] == .setTimelinePosition(UIPlacementSetTimelinePosition(
            scope: UIPlacementScope("global"), classId: .supervision, position: .outside
        )))
        #expect(firstPatch.operations[2] == .setTimelineScene(UIPlacementSetTimelineScene(
            scope: UIPlacementScope("ios:compact"),
            initialDisclosure: .expanded, grouping: .sameClass
        )))

        // Post-write reread installed adopted state and cleared inactive choices list.
        #expect(reader.timelineAdopted)
        #expect(reader.timelineEditor.adopted)
        #expect(!reader.timelineEditor.hasInactiveChoices)
        #expect(reader.timelineEditor.entries.first(where: { $0.classId == .supervision })?.position == .outside)
        #expect(reader.timelineEditor.disclosure == .expanded)
        #expect(reader.timelineEditor.grouping == .sameClass)

        // Subsequent edit after adoption NEVER prepends take_over_timeline.
        let secondOutcome = await reader.editTimeline([
            .setPosition(.patrolFollowup, .outside),
        ])
        #expect(secondOutcome == .saved)
        #expect(patches.count == 2)
        #expect(patches[1].operations == [
            .setTimelinePosition(UIPlacementSetTimelinePosition(
                scope: UIPlacementScope("ios:compact"), classId: .patrolFollowup, position: .outside
            )),
        ])
    }

    @Test func alreadyAdoptedConflictRefreshesOnceWithoutReplaying() async throws {
        let reader = UIPlacementReader(scope: .iPhone, region: UIPlacementRegion(id: regionID, entries: [tasks]))
        let hello = UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.timelineV2Feature], owner: owner)

        var patchCount = 0
        var readCount = 0
        await reader.hello(hello, write: { _ in
            patchCount += 1
            throw UIPlacementReader.HTTPFailure(status: 409, code: UIPlacementRejectCode.revisionConflict.rawValue)
        }, read: {
            readCount += 1
            // Server already adopted by another device before our write arrived.
            return try stateData(revision: readCount == 1 ? "r1" : "r2", adopted: readCount > 1)
        })?.value

        #expect(!reader.timelineAdopted)
        let outcome = await reader.editTimeline([.setPosition(.supervision, .outside)], keepInactiveChoices: false)
        #expect(outcome == .conflict)
        #expect(patchCount == 1)
        #expect(readCount == 2)
        #expect(reader.timelineAdopted)
        #expect(reader.timelineEditor.feedback == .conflict)
    }

    @Test func olderHubWithoutTimelineV2AndReadOnlyPairingRefuseTimelineEdits() async throws {
        let reader = UIPlacementReader(scope: .iPhone, region: UIPlacementRegion(id: regionID, entries: [tasks]))
        var wrote = false

        // v1 only (no ui_placements_timeline_v2) -> editor unavailable and editTimeline refuses to write.
        let v1Hello = UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.timelineV1Feature], owner: owner)
        await reader.hello(v1Hello, write: { _ in
            wrote = true
            return Data()
        }, read: {
            try stateData(revision: "r1", adopted: false)
        })?.value

        #expect(!reader.timelineEditor.available)
        #expect(!reader.timelineEditor.canEdit)
        let v1Outcome = await reader.editTimeline([.setPosition(.supervision, .outside)])
        #expect(v1Outcome == .unavailable)
        #expect(!wrote)

        // v2 advertised, read-only pairing (write == nil) -> editor reports readOnly and refuses to write.
        let v2Hello = UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.timelineV2Feature], owner: owner)
        await reader.hello(v2Hello, write: nil, read: {
            try stateData(revision: "r1", adopted: false)
        })?.value

        #expect(reader.timelineEditor.available)
        #expect(reader.timelineEditor.status == .readOnly)
        #expect(!reader.timelineEditor.canEdit)
        let roOutcome = await reader.editTimeline([.setPosition(.supervision, .outside)])
        #expect(roOutcome == .readOnly)
    }

    @Test func sharedTimelineCompatFixtureMatchesWireEncoding() throws {
        let fixtureURL = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // PersonaWireTests
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // PersonaWire
            .deletingLastPathComponent() // Packages
            .deletingLastPathComponent() // apple
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("spec/fixtures/ui-placements/timeline-compat.json")
        let data = try Data(contentsOf: fixtureURL)
        struct Fixture: Decodable {
            struct Case: Decodable {
                struct Input: Decodable {
                    let layout: UIPlacementLayout
                    let patch: UIPlacementPatch
                }
                let name: String
                let input: Input
            }
            let cases: [Case]
        }
        let decoded = try JSON.decoder.decode(Fixture.self, from: data)
        #expect(decoded.cases.count == 2)

        let keepCase = try #require(decoded.cases.first { $0.name == "take_over_timeline_keep_inactive_and_edit" })
        #expect(keepCase.input.layout.timeline?.adopted != true)
        #expect(keepCase.input.layout.timeline?.overrides.count == 1)
        if case .takeOverTimeline(let op) = keepCase.input.patch.operations.first {
            #expect(op.keepInactiveChoices == true)
            #expect(op.recommendationDigest == "timeline-recommendation-v2")
        } else {
            Issue.record("expected take_over_timeline first in fixture")
        }

        let discardCase = try #require(decoded.cases.first { $0.name == "take_over_timeline_discard_inactive" })
        #expect(discardCase.input.patch.operations.count == 1)
        if case .takeOverTimeline(let op) = discardCase.input.patch.operations.first {
            #expect(op.keepInactiveChoices == nil)
        } else {
            Issue.record("expected take_over_timeline in discard fixture")
        }
    }

    @Test func takeoverSessionBindsOpeningScopePreservesEditsOnRetryableFailureAndMapsNoticesAccurately() async throws {
        let reader = UIPlacementReader(scope: .iPhone, region: UIPlacementRegion(id: regionID, entries: [tasks]))
        let hello = UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.timelineV2Feature], owner: owner)

        final class WriteState: @unchecked Sendable {
            var failNextWrite = true
            var writeCount = 0
            var lastPatch: UIPlacementPatch?
            var currentRevision = "r1"
            var currentAdopted = false
        }
        let state = WriteState()
        let multiScopeOverrides = [
            UIPlacementTimelineBucket(scope: UIPlacementScope("global"),
                                      entries: [UIPlacementTimelineEntry(classId: .patrolFollowup, position: .outside)]),
            UIPlacementTimelineBucket(scope: UIPlacementScope("ios:regular"),
                                      entries: [UIPlacementTimelineEntry(classId: .supervision, position: .outside)]),
        ]

        await reader.hello(hello, write: { patch in
            state.writeCount += 1
            state.lastPatch = patch
            if state.failNextWrite {
                throw URLError(.networkConnectionLost)
            }
            state.currentRevision = "r2"
            state.currentAdopted = true
            let nextLayout = UIPlacementLayout(
                owner: owner,
                revision: UIPlacementRevision(state.currentRevision),
                baseline: [],
                overrides: [],
                timeline: UIPlacementTimelineSection(adopted: true)
            )
            return try JSON.encoder.encode(UIPlacementReceipt(layout: nextLayout))
        }, read: {
            try stateData(revision: state.currentRevision, adopted: state.currentAdopted,
                          overrides: state.currentAdopted ? [] : multiScopeOverrides)
        })?.value

        // 1. Inactive choices keep each entry's scope so the UI can show localized scope per row.
        let initial = reader.timelineEditor
        #expect(initial.scope == UIPlacementScope("ios:compact"))
        #expect(initial.revision == UIPlacementRevision("r1"))
        #expect(initial.recommendationDigest == "timeline-recommendation-v2")
        #expect(initial.inactiveChoices.map(\.scope) == [UIPlacementScope("global"), UIPlacementScope("ios:regular")])

        // 2. Session captures opening reader scope/revision/digest and binds edits to that scope.
        let session = try #require(UIPlacementReader.TimelineTakeoverSession.open(
            from: initial,
            edits: [.setPosition(.supervision, .outside)]
        ))
        #expect(session.edits == [.setPosition(.supervision, .outside, scope: UIPlacementScope("ios:compact"))])
        #expect(session.isStillCurrent(state: initial))

        // 3. Scope change or revision/digest/adoption drift marks the session stale -> caller closes & clears.
        let iPadReader = UIPlacementReader(scope: .iPad, region: UIPlacementRegion(id: regionID, entries: [tasks]))
        await iPadReader.hello(hello, write: { _ in Data() }, read: {
            try stateData(revision: state.currentRevision, adopted: state.currentAdopted, overrides: multiScopeOverrides)
        })?.value
        let differentScopeState = iPadReader.timelineEditor
        #expect(differentScopeState.scope == UIPlacementScope("ios:regular"))
        #expect(!session.isStillCurrent(state: differentScopeState))

        // 4. Write failure with unchanged scope/revision/digest stays open (preserving edits & toggle) with .saveFailed,
        //    and a subsequent manual retry succeeds and closes.
        let firstOutcome = await reader.editTimeline(session.edits, keepInactiveChoices: false)
        #expect(firstOutcome == .failed)
        #expect(state.writeCount == 1)
        let afterFail = session.resolveOutcome(firstOutcome, latestState: reader.timelineEditor)
        #expect(afterFail == .keepOpen(.saveFailed))

        // Mid-flight scope change on failure closes once the write returns instead of retrying against the new scope.
        let midFlightFail = session.resolveOutcome(firstOutcome, latestState: differentScopeState)
        #expect(midFlightFail == .close)

        // Manual retry while still on opening scope succeeds and closes.
        state.failNextWrite = false
        let retryOutcome = await reader.editTimeline(session.edits, keepInactiveChoices: false)
        #expect(retryOutcome == .saved)
        #expect(state.writeCount == 2)
        let afterRetry = session.resolveOutcome(retryOutcome, latestState: reader.timelineEditor)
        #expect(afterRetry == .close)
        if case .takeOverTimeline(let op) = state.lastPatch?.operations.first {
            #expect(op.keepInactiveChoices == false)
        } else {
            Issue.record("expected take_over_timeline on manual retry")
        }

        // 5. Status-to-notice mapping NEVER fabricates .saveFailed unless an actual write returned .failed.
        typealias Session = UIPlacementReader.TimelineTakeoverSession
        #expect(Session.notice(for: .loading, outcome: nil) == .loading)
        #expect(Session.notice(for: .saving, outcome: nil) == .saving)
        #expect(Session.notice(for: .legacyHub, outcome: nil) == .legacyHub)
        #expect(Session.notice(for: .unavailable, outcome: nil) == .unavailable)
        #expect(Session.notice(for: .readOnly, outcome: nil) == .readOnly)
        #expect(Session.notice(for: .ready, feedback: .conflict, outcome: nil) == .conflict)
        #expect(Session.notice(for: .ready, feedback: nil, outcome: nil) == nil)
        #expect(Session.notice(for: .ready, outcome: .readOnly) == .readOnly)
        #expect(Session.notice(for: .unavailable, outcome: .unavailable) == .unavailable)
        #expect(Session.notice(for: .ready, outcome: .conflict) == .conflict)
        #expect(Session.notice(for: .ready, outcome: .failed) == .saveFailed)
    }

    @Test func inactiveChoicesIncludeSceneStyleAndUnknownOverridesWithoutSilentLoss() async throws {
        let reader = UIPlacementReader(scope: .iPhone, region: UIPlacementRegion(id: regionID, entries: [tasks]))
        let hello = UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.timelineV2Feature], owner: owner)

        // 1. Only initial_disclosure override -> MUST surface hasInactiveChoices == true (no silent drop).
        let disclosureOnly = [
            UIPlacementTimelineBucket(scope: UIPlacementScope("ios:compact"), initialDisclosure: .expanded),
        ]
        await reader.hello(hello, write: { _ in Data() }, read: {
            try stateData(revision: "r1", adopted: false, overrides: disclosureOnly)
        })?.value
        #expect(reader.timelineEditor.hasInactiveChoices)
        #expect(reader.timelineEditor.inactiveChoices.count == 1)
        #expect(reader.timelineEditor.inactiveChoices.first?.kind == .initialDisclosure(.expanded))

        // 2. Only grouping override -> MUST surface hasInactiveChoices == true.
        let groupingOnly = [
            UIPlacementTimelineBucket(scope: UIPlacementScope("global"), grouping: .adjacent),
        ]
        await reader.hello(hello, write: { _ in Data() }, read: {
            try stateData(revision: "r2", adopted: false, overrides: groupingOnly)
        })?.value
        #expect(reader.timelineEditor.hasInactiveChoices)
        #expect(reader.timelineEditor.inactiveChoices.count == 1)
        #expect(reader.timelineEditor.inactiveChoices.first?.kind == .grouping(.adjacent))

        // 3. Only style override -> MUST surface hasInactiveChoices == true (display-only, never silently dropped).
        let styleOnly = [
            UIPlacementTimelineBucket(scope: UIPlacementScope("global"), style: .card),
        ]
        await reader.hello(hello, write: { _ in Data() }, read: {
            try stateData(revision: "r3", adopted: false, overrides: styleOnly)
        })?.value
        #expect(reader.timelineEditor.hasInactiveChoices)
        #expect(reader.timelineEditor.inactiveChoices.count == 1)
        #expect(reader.timelineEditor.inactiveChoices.first?.kind == .style(.card))

        // 4. Only unknown class / unknown enum values -> MUST surface hasInactiveChoices == true without leaking raw IDs.
        let unknownOnly = [
            UIPlacementTimelineBucket(
                scope: UIPlacementScope("global"),
                entries: [
                    UIPlacementTimelineEntry(classId: .unknown("future_class"), position: .inside),
                    UIPlacementTimelineEntry(classId: .supervision, position: .unknown("future_pos")),
                ],
                initialDisclosure: .unknown("future_disc"),
                grouping: .unknown("future_group"),
                style: .unknown("future_style")
            ),
        ]
        await reader.hello(hello, write: { _ in Data() }, read: {
            try stateData(revision: "r4", adopted: false, overrides: unknownOnly)
        })?.value
        #expect(reader.timelineEditor.hasInactiveChoices)
        #expect(reader.timelineEditor.inactiveChoices.isEmpty)
        #expect(reader.timelineEditor.unknownInactiveChoiceCount == 5)
        #expect(UIPlacementReader.TimelineTakeoverSession.defaultKeepInactiveChoices == false)
    }

    @Test func firstTimelineEditUsesReaderScopeForIPadAndIPhone() async throws {
        @MainActor
        func verifyFirstEdit(deviceScope: AppleUIPlacementScope, expectedWireScope: String) async throws {
            let reader = UIPlacementReader(scope: deviceScope, region: UIPlacementRegion(id: regionID, entries: [tasks]))
            let hello = UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.timelineV2Feature], owner: owner)

            final class Box: @unchecked Sendable {
                var currentRevision = "r1"
                var adopted = false
                var capturedPatch: UIPlacementPatch?
            }
            let box = Box()

            await reader.hello(hello, write: { patch in
                box.capturedPatch = patch
                box.currentRevision = "r2"
                box.adopted = true
                let nextLayout = UIPlacementLayout(
                    owner: owner,
                    revision: UIPlacementRevision("r2"),
                    baseline: [],
                    overrides: [],
                    timeline: UIPlacementTimelineSection(adopted: true)
                )
                return try JSON.encoder.encode(UIPlacementReceipt(layout: nextLayout))
            }, read: {
                try stateData(revision: box.currentRevision, adopted: box.adopted)
            })?.value

            let before = reader.timelineEditor
            #expect(before.scope == UIPlacementScope(expectedWireScope))
            let session = try #require(UIPlacementReader.TimelineTakeoverSession.open(
                from: before,
                edits: [.setPosition(.supervision, .outside)]
            ))
            #expect(session.scope == UIPlacementScope(expectedWireScope))

            let outcome = await reader.editTimeline(session.edits, keepInactiveChoices: false)
            #expect(outcome == .saved)
            let patch = try #require(box.capturedPatch)
            #expect(patch.operations.count == 2)
            guard case .takeOverTimeline = patch.operations[0] else {
                Issue.record("expected take_over_timeline as first operation")
                return
            }
            guard case .setTimelinePosition(let op) = patch.operations[1] else {
                Issue.record("expected set_timeline_position as second operation")
                return
            }
            #expect(op.scope == UIPlacementScope(expectedWireScope))
            #expect(op.classId == .supervision)
            #expect(op.position == .outside)
        }

        try await verifyFirstEdit(deviceScope: .iPad, expectedWireScope: "ios:regular")
        try await verifyFirstEdit(deviceScope: .iPhone, expectedWireScope: "ios:compact")
    }
}
