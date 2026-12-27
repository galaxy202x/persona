import Foundation
import PersonaWire
import Testing

@MainActor struct UIPlacementTimelineTests {
    private let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example-hub",
                                           managerId: UIPlacementManagerID("layout"))
    private let regionID = UIPlacementRegionID("core/conversation.header")
    private let tasks = UIPlacementID("core/conversation.tasks")

    private func bucket(scope: String = "global",
                        entries: [UIPlacementTimelineEntry] = [
                            .init(classId: .supervision, position: .inside),
                            .init(classId: .patrolFollowup, position: .inside),
                            .init(classId: .scheduledTask, position: .outside),
                        ],
                        disclosure: UIPlacementTimelineDisclosure? = .collapsed,
                        grouping: UIPlacementTimelineGrouping? = .adjacent,
                        style: UIPlacementTimelineStyle? = .compact) -> UIPlacementTimelineBucket {
        UIPlacementTimelineBucket(scope: UIPlacementScope(scope), entries: entries,
                                  initialDisclosure: disclosure, grouping: grouping, style: style)
    }

    private func meta(id: String = "e1", classId: TimelineEntryClass = .supervision,
                      eligibility: TimelineEligibility = .movable,
                      lockReason: TimelineLockReason? = nil,
                      sourceKind: TimelineSourceKind = .transcript,
                      seq: Int64? = 10, itemId: TimelineItemID? = nil) -> TimelineEntryMeta {
        TimelineEntryMeta(id: TimelineEntryID(id), classId: classId, eligibility: eligibility, lockReason: lockReason,
                          anchor: TimelineAnchor(sourceKind: sourceKind, seq: seq, itemId: itemId))
    }

    @Test func contract23ThreeWayClientGateRequiresV2AdoptedAndHistoryFoldClasses() throws {
        let effective = [bucket()]
        let matrix: [(v2: Bool, adopted: Bool, history: Bool, expected: Bool)] = [
            (true, true, true, true),
            (false, true, true, false),
            (true, false, true, false),
            (true, true, false, false),
            (false, false, false, false),
        ]
        for row in matrix {
            let policy = UIPlacementTimelinePolicy.active(
                hasTimelineV2: row.v2, timelineAdopted: row.adopted,
                historySupportsFoldClasses: row.history, effective: effective, scope: .iPhone
            )
            #expect((policy != nil) == row.expected,
                    "gate (v2=\(row.v2), adopted=\(row.adopted), history=\(row.history))")
        }
    }

    @Test func scopeSelectionUsesExactScopeThenFormFactorThenGlobalWithoutClientInheritance() throws {
        let global = bucket(scope: "global", entries: [.init(classId: .supervision, position: .inside)], grouping: .single)
        let compact = bucket(scope: "compact", entries: [.init(classId: .patrolFollowup, position: .inside)], grouping: .sameClass)
        let iPhone = bucket(scope: "ios:compact", entries: [.init(classId: .scheduledTask, position: .inside)], grouping: .adjacent)
        let regular = bucket(scope: "regular", entries: [.init(classId: .conversationRelay, position: .inside)], grouping: .sameClass)
        let mac = bucket(scope: "macos:regular", entries: [.init(classId: .extensionInfo, position: .inside)], grouping: .adjacent)

        let phonePolicy = try #require(UIPlacementTimelinePolicy.resolve(effective: [global, compact, iPhone], scope: .iPhone))
        #expect(phonePolicy.scope == UIPlacementScope("ios:compact"))
        #expect(phonePolicy.foldClassesQuery == "scheduled_task")
        #expect(phonePolicy.grouping == .adjacent)

        let padPolicy = try #require(UIPlacementTimelinePolicy.resolve(effective: [global, regular, mac], scope: .iPad))
        #expect(padPolicy.scope == UIPlacementScope("regular"))
        #expect(padPolicy.foldClassesQuery == "conversation_relay")
        #expect(padPolicy.grouping == .sameClass)

        let macPolicy = try #require(UIPlacementTimelinePolicy.resolve(effective: [global, regular, mac], scope: .mac))
        #expect(macPolicy.scope == UIPlacementScope("macos:regular"))
        #expect(macPolicy.foldClassesQuery == "extension_info")

        let fallbackGlobal = try #require(UIPlacementTimelinePolicy.resolve(effective: [global], scope: .iPad))
        #expect(fallbackGlobal.scope == UIPlacementScope("global"))
        #expect(fallbackGlobal.foldClassesQuery == "supervision")

        // Unknown scene leaves supported by Apple fail closed (entire policy rejected).
        let badDisclosure = bucket(scope: "global", disclosure: .unknown("peek"))
        #expect(UIPlacementTimelinePolicy.resolve(bucket: badDisclosure) == nil)
        let badGrouping = bucket(scope: "global", grouping: .unknown("thread"))
        #expect(UIPlacementTimelinePolicy.resolve(bucket: badGrouping) == nil)
    }

    @Test func historyQuerySwitchesCleanlyBetweenTimelineFoldClassesAndLegacyFoldBackground() throws {
        let policy = try #require(UIPlacementTimelinePolicy.resolve(bucket: bucket()))
        let adopted = UIPlacementTimelinePolicy.historyQuery(policy: policy, legacyFoldBackground: true)
        #expect(adopted.timelineMeta == true)
        #expect(adopted.foldClasses == "patrol_followup,supervision")
        #expect(adopted.foldBackground == false)
        var adoptedParams: [String: String] = [:]
        adopted.applying(to: &adoptedParams)
        #expect(adoptedParams == ["timeline_meta": "1", "fold_classes": "patrol_followup,supervision"])

        // Adopted policy with every class outside sends timeline_meta=1 and neither fold_classes nor fold_background.
        let allOutside = try #require(UIPlacementTimelinePolicy.resolve(bucket: bucket(entries: [
            .init(classId: .supervision, position: .outside),
        ])))
        let outsideQuery = UIPlacementTimelinePolicy.historyQuery(policy: allOutside, legacyFoldBackground: true)
        #expect(outsideQuery.timelineMeta == true)
        #expect(outsideQuery.foldClasses == "")
        #expect(outsideQuery.foldBackground == false)
        var outsideParams: [String: String] = [:]
        outsideQuery.applying(to: &outsideParams)
        #expect(outsideParams == ["timeline_meta": "1"])

        // When gate is closed (policy == nil), legacy fold_background behavior is preserved untouched.
        let legacyOn = UIPlacementTimelinePolicy.historyQuery(policy: nil, legacyFoldBackground: true)
        var legacyOnParams: [String: String] = [:]
        legacyOn.applying(to: &legacyOnParams)
        #expect(legacyOnParams == ["fold_background": "1"])

        let legacyOff = UIPlacementTimelinePolicy.historyQuery(policy: nil, legacyFoldBackground: false)
        var legacyOffParams: [String: String] = [:]
        legacyOff.applying(to: &legacyOffParams)
        #expect(legacyOffParams.isEmpty)
    }

    @Test func assessFailsClosedForFailuresPendingUnconfirmedIncompleteProtectedAndUnknownEntries() throws {
        let policy = try #require(UIPlacementTimelinePolicy.resolve(bucket: bucket()))

        #expect(policy.assess(meta(classId: .supervision, eligibility: .movable)) == .inside(.supervision))
        #expect(policy.assess(meta(classId: .scheduledTask, eligibility: .movable)) == .outside(.positionOutside))
        #expect(policy.assess(meta(classId: .modeChange, eligibility: .movable)) == .outside(.noPolicy))
        #expect(policy.assess(nil) == .outside(.missingMetadata))
        #expect(policy.assess(meta(id: "")) == .outside(.incompleteMetadata))
        #expect(policy.assess(meta(classId: .protected)) == .outside(.protectedClass))
        #expect(policy.assess(meta(classId: .unknownValue)) == .outside(.unknownClass))
        #expect(policy.assess(meta(classId: .unknown("future_class"))) == .outside(.unknownClass))
        #expect(policy.assess(meta(eligibility: .lockedOutside, lockReason: .failureOrAlert)) == .outside(.lockedOutside))
        #expect(policy.assess(meta(eligibility: .lockedOutside, lockReason: .pending)) == .outside(.lockedOutside))
        #expect(policy.assess(meta(eligibility: .lockedOutside, lockReason: .unconfirmed)) == .outside(.lockedOutside))
        #expect(policy.assess(meta(eligibility: .lockedOutside, lockReason: .ownerContent)) == .outside(.lockedOutside))
        #expect(policy.assess(meta(eligibility: .unknown("future"))) == .outside(.unknownEligibility))
        #expect(policy.assess(meta(eligibility: .movable, lockReason: .pending)) == .outside(.inconsistentLock))
        #expect(policy.assess(meta(sourceKind: .unknown("future"))) == .outside(.incompleteMetadata))
        #expect(policy.assess(meta(seq: nil, itemId: nil)) == .outside(.incompleteMetadata))
        #expect(policy.assess(meta(seq: nil, itemId: TimelineItemID("feed-1"))) == .inside(.supervision))
    }

    @Test func projectionRespectsGroupingModesBoundariesAndProtectedRows() throws {
        let inputs = [
            UIPlacementTimelineInput(key: "r1", meta: meta(id: "m1", classId: .supervision, seq: 1), value: "r1"),
            UIPlacementTimelineInput(key: "r2", meta: meta(id: "m2", classId: .patrolFollowup, seq: 2), value: "r2"),
            UIPlacementTimelineInput(key: "err", meta: meta(id: "m3", classId: .supervision, eligibility: .lockedOutside, lockReason: .failureOrAlert, seq: 3), value: "err"),
            UIPlacementTimelineInput(key: "r3", meta: meta(id: "m4", classId: .supervision, seq: 4), value: "r3"),
            UIPlacementTimelineInput(key: "day", meta: nil, boundary: true, value: "day"),
            UIPlacementTimelineInput(key: "r4", meta: meta(id: "m5", classId: .supervision, seq: 5), value: "r4"),
        ]

        let adjacent = try #require(UIPlacementTimelinePolicy.resolve(bucket: bucket(grouping: .adjacent)))
        let adjRows = adjacent.project(inputs)
        #expect(adjRows.count == 5) // [group(r1,r2), outside(err), group(r3), outside(day), group(r4)]
        if case .group(let first) = adjRows[0] {
            #expect(first.entries.map(\.key) == ["r1", "r2"])
            #expect(first.classId == nil)
        } else { Issue.record("expected adjacent group") }
        if case .outside(let err) = adjRows[1] {
            #expect(err.key == "err" && err.disposition == .outside(.lockedOutside))
        } else { Issue.record("expected locked error outside") }

        let sameClass = try #require(UIPlacementTimelinePolicy.resolve(bucket: bucket(grouping: .sameClass)))
        let sameRows = sameClass.project(inputs)
        #expect(sameRows.count == 6) // r1 and r2 split because different classes
        if case .group(let first) = sameRows[0], case .group(let second) = sameRows[1] {
            #expect(first.classId == .supervision && second.classId == .patrolFollowup)
        } else { Issue.record("expected two same_class groups") }

        let single = try #require(UIPlacementTimelinePolicy.resolve(bucket: bucket(grouping: .single)))
        let singleRows = single.project(inputs)
        #expect(singleRows.count == 6)
    }

    @Test func readerGatesActiveTimelinePolicyOnV2AdoptionAndResetsOnDowngrade() async throws {
        let reader = UIPlacementReader(scope: .iPhone, region: UIPlacementRegion(id: regionID, entries: [tasks]))
        let recommendation = UIPlacementRecommendation(digest: "digest-t1")

        func stateJSON(adopted: Bool) throws -> Data {
            struct State: Encodable {
                let layout: UIPlacementLayout
                let recommendation: UIPlacementRecommendation
                let effectiveTimeline: [UIPlacementTimelineBucket]
                enum CodingKeys: String, CodingKey {
                    case layout, recommendation
                    case effectiveTimeline = "effective_timeline"
                }
            }
            let layout = UIPlacementLayout(
                owner: owner, revision: UIPlacementRevision(adopted ? "r2" : "r1"),
                timeline: UIPlacementTimelineSection(adopted: adopted)
            )
            return try JSON.encoder.encode(State(layout: layout, recommendation: recommendation, effectiveTimeline: [bucket()]))
        }

        // v1 only (no v2) -> even when adopted, activeTimelinePolicy stays nil.
        let v1Hello = UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.timelineV1Feature], owner: owner)
        #expect(v1Hello.advertisesTimeline && !v1Hello.advertisesTimelineV2)
        await reader.hello(v1Hello) { try stateJSON(adopted: true) }?.value
        #expect(reader.timelineAdopted == true)
        #expect(!reader.timelineV2Supported)
        #expect(reader.activeTimelinePolicy(historySupportsFoldClasses: true) == nil)

        // v2 advertised, not adopted -> nil.
        let v2Hello = UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.timelineV2Feature], owner: owner)
        #expect(v2Hello.advertisesTimeline && v2Hello.advertisesTimelineV2)
        await reader.hello(v2Hello) { try stateJSON(adopted: false) }?.value
        #expect(reader.timelineV2Supported && !reader.timelineAdopted)
        #expect(reader.activeTimelinePolicy(historySupportsFoldClasses: true) == nil)

        // v2 advertised + adopted + history supports fold_classes -> active policy!
        await reader.hello(v2Hello) { try stateJSON(adopted: true) }?.value
        #expect(reader.activeTimelinePolicy(historySupportsFoldClasses: false) == nil)
        let active = try #require(reader.activeTimelinePolicy(historySupportsFoldClasses: true))
        #expect(active.foldClassesQuery == "patrol_followup,supervision")

        // Downgrade from v2 to v1 resets timelineV2Supported and disables timeline folding.
        await reader.hello(v1Hello) { try stateJSON(adopted: true) }?.value
        #expect(!reader.timelineV2Supported)
        #expect(reader.activeTimelinePolicy(historySupportsFoldClasses: true) == nil)
    }

    @Test func patchPreviewPreservesEffectiveTimelineUntilAuthoritativeRereadCompletes() async throws {
        struct State: Encodable {
            let layout: UIPlacementLayout
            let recommendation: UIPlacementRecommendation
            let effectiveTimeline: [UIPlacementTimelineBucket]
            enum CodingKeys: String, CodingKey {
                case layout, recommendation
                case effectiveTimeline = "effective_timeline"
            }
        }
        let region = UIPlacementRegion(id: regionID, entries: [tasks])
        let reader = UIPlacementReader(scope: .iPhone, region: region)
        let entry = UIPlacementEntry(id: tasks, binding: UIPlacementBinding(hosts: ["ios"]), visibility: .pinned)
        let regionBucket = UIPlacementBucket(scope: UIPlacementScope("global"), regionId: regionID, entries: [entry])
        let recommendation = UIPlacementRecommendation(digest: "digest-t1", baseline: [regionBucket])
        let initialTimeline = [bucket(entries: [.init(classId: .supervision, position: .inside)])]
        let updatedTimeline = [bucket(entries: [.init(classId: .patrolFollowup, position: .inside)])]

        func layout(revision: String, visibility: UIPlacementVisibility) -> UIPlacementLayout {
            let overrideEntry = UIPlacementEntry(id: tasks, visibility: visibility)
            let overrideBucket = UIPlacementBucket(scope: UIPlacementScope("ios:compact"), regionId: regionID, entries: [overrideEntry])
            return UIPlacementLayout(
                owner: owner, revision: UIPlacementRevision(revision),
                baseline: [regionBucket], overrides: visibility == .pinned ? [] : [overrideBucket],
                timeline: UIPlacementTimelineSection(adopted: true)
            )
        }

        let hello = UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.timelineV2Feature], owner: owner)
        var readCount = 0
        var resumeReread: CheckedContinuation<Data, Error>?

        let write: UIPlacementReader.Write = { _ in
            let receipt = UIPlacementReceipt(layout: layout(revision: "r2", visibility: .hidden))
            return try JSON.encoder.encode(receipt)
        }
        let read: UIPlacementReader.Read = {
            readCount += 1
            if readCount == 1 {
                return try JSON.encoder.encode(State(layout: layout(revision: "r1", visibility: .pinned),
                                                     recommendation: recommendation,
                                                     effectiveTimeline: initialTimeline))
            }
            return try await withCheckedThrowingContinuation { continuation in
                resumeReread = continuation
            }
        }

        await reader.hello(hello, write: write, read: read)?.value
        #expect(reader.editor(for: tasks, in: regionID).status == .ready)
        #expect(reader.activeTimelinePolicy(historySupportsFoldClasses: true)?.foldClassesQuery == "supervision")

        let editTask = Task {
            await reader.edit(.setVisibility(.hidden), entry: tasks, in: regionID)
        }
        for _ in 0..<200 where resumeReread == nil {
            try await Task.sleep(for: .milliseconds(10))
        }
        let continuation = try #require(resumeReread)
        resumeReread = nil

        // During the PATCH preview window (before the authoritative GET finishes), effective_timeline must not be cleared.
        #expect(reader.activeTimelinePolicy(historySupportsFoldClasses: true)?.foldClassesQuery == "supervision")

        let authoritative = try JSON.encoder.encode(State(layout: layout(revision: "r2", visibility: .hidden),
                                                          recommendation: recommendation,
                                                          effectiveTimeline: updatedTimeline))
        continuation.resume(returning: authoritative)
        await editTask.value

        #expect(reader.activeTimelinePolicy(historySupportsFoldClasses: true)?.foldClassesQuery == "patrol_followup")
    }

    @Test func branchHistoryDisablesRenderingWithoutChangingReloadFingerprint() throws {
        let initial = try #require(UIPlacementTimelinePolicy.resolve(bucket: bucket(
            entries: [.init(classId: .patrolFollowup, position: .inside)]
        )))
        let updated = try #require(UIPlacementTimelinePolicy.resolve(bucket: bucket(
            entries: [.init(classId: .patrolFollowup, position: .outside)]
        )))

        // Opening and closing branch history suppresses folding at render time only; reloadFingerprint never changes.
        let beforeBranch = UIPlacementTimelinePolicy.reloadFingerprint(policy: initial, viewingBranchHistory: false)
        #expect(!beforeBranch.isEmpty)
        #expect(UIPlacementTimelinePolicy.renderedPolicy(policy: initial, viewingBranchHistory: false) == initial)
        #expect(UIPlacementTimelinePolicy.renderedPolicy(policy: initial, viewingBranchHistory: true) == nil)
        #expect(UIPlacementTimelinePolicy.reloadFingerprint(policy: initial, viewingBranchHistory: true) == beforeBranch)
        #expect(UIPlacementTimelinePolicy.reloadFingerprint(policy: initial, viewingBranchHistory: false) == beforeBranch)

        // A real server policy change changes reloadFingerprint and triggers reload.
        let afterPolicyChange = UIPlacementTimelinePolicy.reloadFingerprint(policy: updated, viewingBranchHistory: false)
        #expect(afterPolicyChange != beforeBranch)
        #expect(UIPlacementTimelinePolicy.reloadFingerprint(policy: nil, viewingBranchHistory: false).isEmpty)
    }
}
