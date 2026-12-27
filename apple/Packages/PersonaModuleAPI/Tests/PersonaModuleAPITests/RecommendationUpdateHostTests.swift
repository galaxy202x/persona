import Foundation
import PersonaModuleAPI
import PersonaWire
import Testing

@MainActor struct RecommendationUpdateHostTests {
    private let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example-hub",
                                           managerId: UIPlacementManagerID("layout"))
    private let global = UIPlacementScope("global")

    @Test(arguments: AppleUIPlacementScope.allCases)
    func recommendationUpdateUsesServerPlanAndHidesOnLegacyHub(scope: AppleUIPlacementScope) async throws {
        let clientScope = UIPlacementScope(scope.rawValue)
        let header = ConversationHeaderPlacement.region.id
        let terminal = ConversationHeaderPlacement.terminal.id
        let layout = UIPlacementLayout(
            owner: owner, revision: UIPlacementRevision("rev-1"),
            baseline: [UIPlacementBucket(scope: global, regionId: header, entries: [
                UIPlacementEntry(id: terminal, binding: UIPlacementBinding(hosts: ["web", "ios", "macos"]), visibility: .more),
            ])]
        )
        var applied = layout
        applied.revision = UIPlacementRevision("rev-2")
        applied.baseline = [UIPlacementBucket(scope: global, regionId: header, entries: [
            UIPlacementEntry(id: terminal, binding: UIPlacementBinding(hosts: ["web", "ios", "macos"]), visibility: .pinned),
        ])]
        let undo = UIPlacementProtectedUndo(revision: applied.revision, scopes: [clientScope])
        let recommendation = UIPlacementRecommendation(digest: "digest-host", baseline: applied.baseline)
        let serverPlan = UIPlacementPlan(
            owner: owner, revision: layout.revision, scope: clientScope,
            source: UIPlacementPlanSource(kind: .recommendation), planDigest: "server-plan-1",
            changes: [
                UIPlacementPlanChange(key: "srv:terminal", regionId: header, id: terminal, leaf: .visibility,
                                      writeScope: clientScope, current: .init(visibility: .more),
                                      target: .init(visibility: .pinned), state: .update),
            ]
        )
        var currentLayout = layout
        var currentUndo: UIPlacementProtectedUndo?
        var patches: [UIPlacementPatch] = []
        let reader = AppleShellPlacements.makeReader(for: scope)
        let hello = UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.entryPresentationFeature, UIPlacementHello.planFeature],
                                     owner: owner)
        await reader.hello(hello, write: { patch in
            patches.append(patch)
            currentLayout = applied
            currentUndo = undo
            return try JSON.encoder.encode(UIPlacementReceipt(layout: applied, protectedUndo: undo))
        }, readPlan: { _, _ in
            try JSON.encoder.encode(serverPlan)
        }) {
            try JSON.encoder.encode(State(layout: currentLayout, recommendation: recommendation, protectedUndo: currentUndo))
        }?.value

        let plan = try #require(await reader.refreshRecommendationPlan())
        #expect(plan == serverPlan)
        #expect(await reader.applyRecommendationUpdate(selecting: plan.defaultSelection) == .applied)
        #expect(patches.count == 1)
        #expect(patches.first?.operations == [.applyPlan(UIPlacementApplyPlan(
            revision: layout.revision, planDigest: "server-plan-1", scope: clientScope,
            source: UIPlacementPlanSource(kind: .recommendation), selected: ["srv:terminal"]
        ))])
        #expect(reader.protectedUndo == undo)

        // Legacy Hub without ui_placements_plan_v1 hides recommendation plan cleanly.
        let legacyHello = UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.entryPresentationFeature], owner: owner)
        await reader.hello(legacyHello) {
            try JSON.encoder.encode(State(layout: layout, recommendation: recommendation))
        }?.value
        #expect(!reader.planSupported)
        #expect(reader.recommendationPlan == nil)
    }

    /// Embedded server plan snapshots captured from the real Go server for iOS compact (21 rec),
    /// iOS regular (19 rec), and macOS regular (2 rec). Every change uses registered Apple
    /// regions and entries, so displayable filtering preserves the exact change count across all three hosts while
    /// dropping injected unknown items.
    @Test func realAppleServerPlansPreserveAllChangesThroughHostDisplayableFilter() async throws {
        let planOwner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "home-hub",
                                            managerId: UIPlacementManagerID("carrier"))
        let layout = UIPlacementLayout(owner: planOwner, revision: UIPlacementRevision("r-empty"))
        let recommendation = UIPlacementRecommendation(digest: "rec-real-v1")
        let hello = UIPlacementHello(
            features: [UIPlacementHello.feature, UIPlacementHello.entryPresentationFeature, UIPlacementHello.planFeature],
            owner: planOwner
        )

        let cases: [(scope: AppleUIPlacementScope, expectedRecCount: Int, recJSON: String)] = [
            (.iPhone, 21, Self.realIOSCompactRecommendationJSON),
            (.iPad, 19, Self.realIOSRegularRecommendationJSON),
            (.mac, 2, Self.realMacOSRegularRecommendationJSON),
        ]

        for item in cases {
            let reader = AppleShellPlacements.makeReader(for: item.scope)
            await reader.hello(hello, readPlan: { _, _ in
                Data(item.recJSON.utf8)
            }) {
                try JSON.encoder.encode(State(layout: layout, recommendation: recommendation))
            }?.value

            let recPlan = try #require(await reader.refreshRecommendationPlan())
            #expect(recPlan.changes.count == item.expectedRecCount)
            #expect(recPlan.totalChangeCount == item.expectedRecCount)
            #expect(reader.recommendationDigest == "rec-real-v1")

            // Injecting unknown region, entry, and timeline class drops only those unknown items.
            var augmented = recPlan
            augmented.changes.append(UIPlacementPlanChange(
                key: "future/region", regionId: UIPlacementRegionID("core/future.region"),
                id: UIPlacementID("core/future.item"), leaf: .visibility,
                writeScope: UIPlacementScope(item.scope.rawValue), current: nil,
                target: .init(visibility: .pinned), state: .new
            ))
            augmented.changes.append(UIPlacementPlanChange(
                key: "future/entry", regionId: ConversationHeaderPlacement.region.id,
                id: UIPlacementID("core/conversation.future-only"), leaf: .visibility,
                writeScope: UIPlacementScope(item.scope.rawValue), current: nil,
                target: .init(visibility: .pinned), state: .new
            ))
            augmented.timelineChanges = [
                UIPlacementTimelinePlanChange(key: "future/tl", classId: .unknown("future_class"),
                                              writeScope: global, current: nil,
                                              target: .inside, state: .new),
            ]
            let readerWithUnknowns = AppleShellPlacements.makeReader(for: item.scope)
            await readerWithUnknowns.hello(hello, readPlan: { _, _ in
                try JSON.encoder.encode(augmented)
            }) {
                try JSON.encoder.encode(State(layout: layout, recommendation: recommendation))
            }?.value
            let filtered = try #require(await readerWithUnknowns.refreshRecommendationPlan())
            #expect(filtered.changes.count == item.expectedRecCount)
            #expect(filtered.timelineChangesList.isEmpty)
            #expect(filtered.planDigest == recPlan.planDigest)
            #expect(filtered.revision == recPlan.revision)
        }
    }

    private static let realIOSCompactRecommendationJSON = #"""
    {"changes":[{"key":"core/conversation.header::limit","leaf":"limit","region_id":"core/conversation.header","state":"update","target":{"limit":4},"write_scope":"ios:compact"},{"current":{"visibility":"pinned"},"id":"core/model.agy-manage-accounts","key":"core/model.agy-accounts:core/model.agy-manage-accounts:binding","leaf":"binding","region_id":"core/model.agy-accounts","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"more"},"id":"core/message.select-messages","key":"core/message.footer:core/message.select-messages:binding","leaf":"binding","region_id":"core/message.footer","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"more"},"id":"core/composer.reference-knowledge","key":"core/composer.actions:core/composer.reference-knowledge:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"more"},"id":"core/composer.reference-todo","key":"core/composer.actions:core/composer.reference-todo:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"more"},"id":"core/composer.reference-inbox","key":"core/composer.actions:core/composer.reference-inbox:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"more"},"id":"core/composer.camera","key":"core/composer.actions:core/composer.camera:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"more"},"id":"core/composer.scan-document","key":"core/composer.actions:core/composer.scan-document:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"more"},"id":"module/glasses/photo","key":"core/composer.actions:module/glasses/photo:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"more"},"id":"core/composer.extension-prompts","key":"core/composer.actions:core/composer.extension-prompts:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"pinned"},"id":"module/voice/call","key":"core/composer.actions:module/voice/call:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"pinned"},"id":"core/composer.pin-conversation-model","key":"core/composer.actions:core/composer.pin-conversation-model:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"pinned"},"id":"core/files.archive-entry-download","key":"core/files.preview-toolbar:core/files.archive-entry-download:binding","leaf":"binding","region_id":"core/files.preview-toolbar","state":"new","target":{"visibility":"more"},"write_scope":"ios:compact"},{"key":"core/navigation.sidebar-conversations::limit","leaf":"limit","region_id":"core/navigation.sidebar-conversations","state":"update","target":{"limit":5},"write_scope":"ios:compact"},{"key":"core/navigation.mobile-tab-bar::limit","leaf":"limit","region_id":"core/navigation.mobile-tab-bar","state":"update","target":{"limit":4},"write_scope":"ios:compact"},{"current":{"visibility":"more"},"id":"core/inbox.selection-actions","key":"core/inbox.list-toolbar:core/inbox.selection-actions:binding","leaf":"binding","region_id":"core/inbox.list-toolbar","state":"new","target":{"visibility":"pinned"},"write_scope":"ios:compact"},{"current":{"visibility":"pinned"},"id":"core/agents.directory-search","key":"core/agents.directory-actions:core/agents.directory-search:binding","leaf":"binding","region_id":"core/agents.directory-actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:compact"},{"current":{"visibility":"pinned"},"id":"core/agents.row-seen","key":"core/agents.row-menu:core/agents.row-seen:binding","leaf":"binding","region_id":"core/agents.row-menu","state":"new","target":{"visibility":"more"},"write_scope":"ios:compact"},{"current":{"visibility":"pinned"},"id":"core/agents.row-pin","key":"core/agents.row-menu:core/agents.row-pin:binding","leaf":"binding","region_id":"core/agents.row-menu","state":"new","target":{"visibility":"more"},"write_scope":"ios:compact"},{"current":{"visibility":"pinned"},"id":"core/agents.row-rename","key":"core/agents.row-menu:core/agents.row-rename:binding","leaf":"binding","region_id":"core/agents.row-menu","state":"new","target":{"visibility":"more"},"write_scope":"ios:compact"},{"current":{"visibility":"pinned"},"id":"core/agents.row-close","key":"core/agents.row-menu:core/agents.row-close:binding","leaf":"binding","region_id":"core/agents.row-menu","state":"new","target":{"visibility":"more"},"write_scope":"ios:compact"}],"owner":{"hub_scope":"home-hub","kind":"hub_public","manager_id":"carrier"},"plan_digest":"751eb44dfe99ab42b7acb2bc4f728040f49c972d6454728846798bcf8571e8b7","revision":"r-empty","scope":"ios:compact","source":{"kind":"recommendation"}}
    """#

    private static let realIOSRegularRecommendationJSON = #"""
    {"changes":[{"key":"core/conversation.header::limit","leaf":"limit","region_id":"core/conversation.header","state":"update","target":{"limit":4},"write_scope":"ios:regular"},{"current":{"visibility":"pinned"},"id":"core/model.agy-manage-accounts","key":"core/model.agy-accounts:core/model.agy-manage-accounts:binding","leaf":"binding","region_id":"core/model.agy-accounts","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"more"},"id":"core/message.select-messages","key":"core/message.footer:core/message.select-messages:binding","leaf":"binding","region_id":"core/message.footer","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"more"},"id":"core/composer.reference-knowledge","key":"core/composer.actions:core/composer.reference-knowledge:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"more"},"id":"core/composer.reference-todo","key":"core/composer.actions:core/composer.reference-todo:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"more"},"id":"core/composer.reference-inbox","key":"core/composer.actions:core/composer.reference-inbox:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"more"},"id":"core/composer.camera","key":"core/composer.actions:core/composer.camera:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"more"},"id":"core/composer.scan-document","key":"core/composer.actions:core/composer.scan-document:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"more"},"id":"module/glasses/photo","key":"core/composer.actions:module/glasses/photo:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"more"},"id":"core/composer.extension-prompts","key":"core/composer.actions:core/composer.extension-prompts:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"pinned"},"id":"module/voice/call","key":"core/composer.actions:module/voice/call:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"pinned"},"id":"core/composer.pin-conversation-model","key":"core/composer.actions:core/composer.pin-conversation-model:binding","leaf":"binding","region_id":"core/composer.actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"pinned"},"id":"core/files.archive-entry-download","key":"core/files.preview-toolbar:core/files.archive-entry-download:binding","leaf":"binding","region_id":"core/files.preview-toolbar","state":"new","target":{"visibility":"more"},"write_scope":"ios:regular"},{"key":"core/navigation.sidebar-conversations::limit","leaf":"limit","region_id":"core/navigation.sidebar-conversations","state":"update","target":{"limit":5},"write_scope":"ios:regular"},{"current":{"visibility":"pinned"},"id":"core/agents.directory-search","key":"core/agents.directory-actions:core/agents.directory-search:binding","leaf":"binding","region_id":"core/agents.directory-actions","state":"new","target":{"visibility":"hidden"},"write_scope":"ios:regular"},{"current":{"visibility":"pinned"},"id":"core/agents.row-seen","key":"core/agents.row-menu:core/agents.row-seen:binding","leaf":"binding","region_id":"core/agents.row-menu","state":"new","target":{"visibility":"more"},"write_scope":"ios:regular"},{"current":{"visibility":"pinned"},"id":"core/agents.row-pin","key":"core/agents.row-menu:core/agents.row-pin:binding","leaf":"binding","region_id":"core/agents.row-menu","state":"new","target":{"visibility":"more"},"write_scope":"ios:regular"},{"current":{"visibility":"pinned"},"id":"core/agents.row-rename","key":"core/agents.row-menu:core/agents.row-rename:binding","leaf":"binding","region_id":"core/agents.row-menu","state":"new","target":{"visibility":"more"},"write_scope":"ios:regular"},{"current":{"visibility":"pinned"},"id":"core/agents.row-close","key":"core/agents.row-menu:core/agents.row-close:binding","leaf":"binding","region_id":"core/agents.row-menu","state":"new","target":{"visibility":"more"},"write_scope":"ios:regular"}],"owner":{"hub_scope":"home-hub","kind":"hub_public","manager_id":"carrier"},"plan_digest":"7b6320d73861f29706751858689697bed51b14d67a5edec283e0df7b204bfc45","revision":"r-empty","scope":"ios:regular","source":{"kind":"recommendation"}}
    """#

    private static let realMacOSRegularRecommendationJSON = #"""
    {"changes":[{"key":"core/conversation.header::limit","leaf":"limit","region_id":"core/conversation.header","state":"update","target":{"limit":4},"write_scope":"macos:regular"},{"key":"core/navigation.sidebar-conversations::limit","leaf":"limit","region_id":"core/navigation.sidebar-conversations","state":"update","target":{"limit":5},"write_scope":"macos:regular"}],"owner":{"hub_scope":"home-hub","kind":"hub_public","manager_id":"carrier"},"plan_digest":"f9882d8516e21242e81802c0b6e3c3eea539b5ca9d5d97b739eb4e778ddadaae","revision":"r-empty","scope":"macos:regular","source":{"kind":"recommendation"}}
    """#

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
