import Foundation
import PersonaModuleAPI
import PersonaWire
import Testing

@MainActor struct CompactFocusPresetHostTests {
    private let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example-hub",
                                           managerId: UIPlacementManagerID("layout"))
    private let global = UIPlacementScope("global")
    private let header = UIPlacementRegionID("core/conversation.header")
    private let process = UIPlacementRegionID("core/message.process-blocks")
    private let files = UIPlacementID("core/conversation.files")
    private let background = UIPlacementID("core/message.background-activity")

    @Test(arguments: AppleUIPlacementScope.allCases)
    func previouslyAppliedCompactFocusPresetUndoesInOneStep(scope: AppleUIPlacementScope) async throws {
        let clientScope = UIPlacementScope(scope.rawValue)
        let allHosts = ["web", "ios", "macos"]
        let initial = UIPlacementLayout(
            owner: owner, revision: UIPlacementRevision("rev-1"),
            baseline: [
                UIPlacementBucket(scope: global, regionId: header, entries: [
                    UIPlacementEntry(id: files, binding: UIPlacementBinding(hosts: allHosts), visibility: .pinned),
                ]),
                UIPlacementBucket(scope: global, regionId: process, entries: [
                    UIPlacementEntry(id: background, binding: UIPlacementBinding(hosts: allHosts), visibility: .pinned),
                ]),
            ]
        )
        var applied = initial
        applied.revision = UIPlacementRevision("rev-2")
        applied.overrides = [
            UIPlacementBucket(scope: global, regionId: process, entries: [UIPlacementEntry(id: background, visibility: .hidden)]),
            UIPlacementBucket(scope: clientScope, regionId: header, entries: [UIPlacementEntry(id: files, visibility: .more)], limit: 2),
        ]
        var restored = initial
        restored.revision = UIPlacementRevision("rev-3")
        let undo = UIPlacementProtectedUndo(revision: applied.revision, scopes: [clientScope, global], presetId: .compactFocus)
        let recommendation = UIPlacementRecommendation(digest: "digest-p1", baseline: initial.baseline)

        var currentLayout = applied
        var currentUndo: UIPlacementProtectedUndo? = undo
        var patches: [UIPlacementPatch] = []
        let reader = AppleShellPlacements.makeReader(for: scope)
        let hello = UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.entryPresentationFeature],
                                     owner: owner)
        await reader.hello(hello, write: { patch in
            patches.append(patch)
            currentLayout = restored
            currentUndo = nil
            return try JSON.encoder.encode(UIPlacementReceipt(layout: restored))
        }) {
            try JSON.encoder.encode(State(layout: currentLayout, recommendation: recommendation, protectedUndo: currentUndo))
        }?.value

        #expect(reader.protectedUndo == undo)
        #expect(reader.protectedUndo?.presetId == .compactFocus)
        #expect(MessageProcessLayout(reader.projection(in: process), on: scope).foldsBackgroundActivity == true)

        #expect(await reader.undoProtectedChange() == .restored)
        #expect(patches.count == 1)
        #expect(patches.first?.operations == [.undoGroupedAdoption(UIPlacementUndoGroupedAdoption(revision: applied.revision))])
        #expect(reader.protectedUndo == nil)
        #expect(MessageProcessLayout(reader.projection(in: process), on: scope).foldsBackgroundActivity == false)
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
}
