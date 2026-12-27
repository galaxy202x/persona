import Foundation
import Observation

/// The optional placement capability and full-access public owner advertised by the Hub.
public struct UIPlacementHello: Decodable, Equatable, Sendable {
    public static let feature = "ui_placements_v1"
    public static let entryPresentationFeature = "ui_placements_entry_presentation_v1"
    public static let resolvedFeature = "ui_placements_resolved_v1"
    public static let planFeature = "ui_placements_plan_v1"
    public static let timelineV1Feature = "ui_placements_timeline_v1"
    public static let timelineV2Feature = "ui_placements_timeline_v2"
    public static let assistantTimelineFeature = "assistant_timeline_v1"
    public static let invalidationType = "ui_placements_changed"
    /// The event, and the client feature that asks for it, that replaces a hello's features and placements owner on the
    /// same connection (docs/protocol/protocol.md).
    public static let featuresChangedType = "features_changed"
    public static let path = "/api/v1/navigation/placements"
    public static let planPath = "/api/v1/navigation/placements/plan"

    public static func publicQuery(hello: UIPlacementHello?, resolvedHost: UIPlacementHost? = nil,
                                   isPatch: Bool = false) -> [String: String] {
        var query: [String: String] = [:]
        if let view = hello?.publicView {
            query["view"] = view
        }
        if !isPatch, hello?.advertisesResolved == true, let resolvedHost {
            query["resolved"] = resolvedHost.rawValue
        }
        if hello?.advertisesTimelineV1 == true {
            query["timeline"] = "1"
        }
        return query
    }

    public static func planQuery(scope: AppleUIPlacementScope, source: UIPlacementPlanSource,
                                 hello: UIPlacementHello?) -> [String: String] {
        var query = [
            "scope": scope.rawValue,
            "source": source.kind.rawValue,
        ]
        if source.kind == .preset, let presetId = source.presetId, !presetId.rawValue.isEmpty {
            query["preset"] = presetId.rawValue
        }
        if let view = hello?.publicView {
            query["view"] = view
        }
        if hello?.advertisesTimelineV1 == true {
            query["timeline"] = "1"
        }
        return query
    }

    public static func privatePath(_ manager: UIPlacementManagerID) throws -> String {
        let id = manager.rawValue
        let unreserved = CharacterSet(charactersIn: "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~")
        guard !id.isEmpty, id != ".", id != "..", let segment = id.addingPercentEncoding(withAllowedCharacters: unreserved) else {
            throw CocoaError(.coderInvalidValue)
        }
        return "/api/v1/managers/\(segment)/navigation/placements"
    }

    public let owner: UIPlacementOwnerRef?
    public let advertisesPlacements: Bool
    public let publicView: String?
    /// True only when both `ui_placements_entry_presentation_v1` and `ui_placements_resolved_v1` are advertised
    /// (`?resolved=<host>` may only be sent alongside `?view=ui_placements_entry_presentation_v1`).
    public let advertisesResolved: Bool
    public let advertisesPlan: Bool
    public let advertisesTimelineV1: Bool
    public let advertisesTimeline: Bool
    public let advertisesTimelineV2: Bool
    public var canRead: Bool { owner != nil && advertisesPlacements }

    public init(features: [String], owner: UIPlacementOwnerRef?) {
        self.owner = owner.flatMap { owner in
            owner.kind == .hubPublic && !owner.hubScope.isEmpty && !owner.managerId.rawValue.isEmpty ? owner : nil
        }
        advertisesPlacements = features.contains(Self.feature)
        publicView = advertisesPlacements && features.contains(Self.entryPresentationFeature) ? Self.entryPresentationFeature : nil
        advertisesResolved = publicView != nil && features.contains(Self.resolvedFeature)
        advertisesPlan = advertisesPlacements && features.contains(Self.planFeature)
        advertisesTimelineV1 = advertisesPlacements && features.contains(Self.timelineV1Feature)
        advertisesTimelineV2 = advertisesPlacements && features.contains(Self.timelineV2Feature)
        advertisesTimeline = advertisesPlacements && (advertisesTimelineV2 || advertisesTimelineV1)
    }

    private enum CodingKeys: String, CodingKey {
        case features
        case owner = "ui_placements_owner"
    }

    public init(from decoder: Decoder) throws {
        let fields = try decoder.container(keyedBy: CodingKeys.self)
        self.init(features: (try? fields.decode([String].self, forKey: .features)) ?? [],
                  owner: try? fields.decode(UIPlacementOwnerRef.self, forKey: .owner))
    }
}

/// Per-pairing placement state for the regions owned by one layout. The last good projection stays usable for the same
/// owner while it is offline. Editing requires both a current snapshot and a writer for that pairing.
@MainActor @Observable
public final class UIPlacementReader {
    public typealias Read = @MainActor () async throws -> Data
    public typealias Write = @MainActor (UIPlacementPatch) async throws -> Data
    public typealias PlanRead = @MainActor (AppleUIPlacementScope, UIPlacementPlanSource) async throws -> Data

    public enum Status: String, Sendable {
        case loading, ready, saving, legacyHub, unavailable, readOnly
    }

    public enum Feedback: String, Sendable {
        case conflict, saveFailed, tooLarge
    }

    public enum Edit: Sendable {
        case setVisibility(UIPlacementVisibility)
        case restoreDefault
        case setEntryVariant(UIPlacementEntryVariantID)
        case restoreEntryVariant
    }

    public struct Editor: Equatable, Sendable {
        public let status: Status
        public let visibility: UIPlacementVisibility?
        public let hasOverride: Bool
        public let visibilities: [UIPlacementVisibility]
        public let variants: [UIPlacementEntryVariantID]
        public let hasVariantOverride: Bool
        public let canRetry: Bool
        public let feedback: Feedback?

        public init(status: Status, visibility: UIPlacementVisibility?, hasOverride: Bool,
                    visibilities: [UIPlacementVisibility], variants: [UIPlacementEntryVariantID],
                    hasVariantOverride: Bool, canRetry: Bool = false, feedback: Feedback? = nil) {
            self.status = status
            self.visibility = visibility
            self.hasOverride = hasOverride
            self.visibilities = visibilities
            self.variants = variants
            self.hasVariantOverride = hasVariantOverride
            self.canRetry = canRetry
            self.feedback = feedback
        }
    }

    /// Loading state of `recommendationPlan` (`GET /api/v1/navigation/placements/plan?source=recommendation`).
    public enum RecommendationPlanStatus: String, Equatable, Sendable {
        /// Plan loading is not active (older Hub without `ui_placements_plan_v1`, or before the first snapshot).
        case idle
        /// Fetching the recommendation diff plan.
        case loading
        /// A validated recommendation diff plan is loaded.
        case loaded
        /// The latest recommendation plan request failed transiently and can be retried.
        case failed
    }

    /// The outcome of `applyRecommendationUpdate(selecting:)`.
    public enum RecommendationUpdateOutcome: Equatable, Sendable {
        /// The single atomic adoption batch committed and the receipt was installed.
        case applied
        /// The current layout already matches the recommendation; no PATCH was sent.
        case noChange
        /// No ready snapshot, the plan is unavailable, or the selection cannot form a valid batch.
        case unavailable
        /// The layout cannot be written on this pairing.
        case readOnly
        /// A 409 or revision/recommendation conflict refreshed the snapshot; nothing was replayed.
        case conflict
        /// The write failed without a conflict.
        case failed
    }

    /// The outcome of `undoProtectedChange()`.
    public enum ProtectedUndoOutcome: Equatable, Sendable {
        /// The single-slot protected undo restored the pre-image and was consumed.
        case restored
        /// No protected undo is bound to the current revision or the state is not editable.
        case unavailable
        /// The layout cannot be written on this pairing.
        case readOnly
        /// A conflict rejected the undo and refreshed the snapshot; nothing was replayed.
        case conflict
        /// The write failed without a conflict.
        case failed
    }

    /// One configurable timeline class row exposed to native timeline settings.
    public struct TimelineEntryState: Equatable, Hashable, Identifiable, Sendable {
        public var id: String { classId.rawValue }
        public let classId: UIPlacementTimelineClassID
        public let position: UIPlacementTimelinePosition
        public let defaultPosition: UIPlacementTimelinePosition
        public let hasOverride: Bool
    }

    /// One previously written but inactive timeline override present before first takeover (`!adopted`).
    public struct TimelineInactiveChoice: Equatable, Hashable, Identifiable, Sendable {
        public enum Kind: Equatable, Hashable, Sendable {
            case position(UIPlacementTimelineClassID, UIPlacementTimelinePosition)
            case initialDisclosure(UIPlacementTimelineDisclosure)
            case grouping(UIPlacementTimelineGrouping)
            case style(UIPlacementTimelineStyle)
        }

        public var id: String {
            switch kind {
            case .position(let classId, _): "\(scope.rawValue):position:\(classId.rawValue)"
            case .initialDisclosure: "\(scope.rawValue):initial_disclosure"
            case .grouping: "\(scope.rawValue):grouping"
            case .style: "\(scope.rawValue):style"
            }
        }
        public let scope: UIPlacementScope
        public let kind: Kind

        public init(scope: UIPlacementScope, kind: Kind) {
            self.scope = scope
            self.kind = kind
        }
    }

    /// Native timeline editing state derived from `ui_placements_timeline_v2`, `layout.timeline`,
    /// `recommendation.timeline`, and `effective_timeline`.
    public struct TimelineEditorState: Equatable, Sendable {
        public let available: Bool
        public let adopted: Bool
        public let scope: UIPlacementScope
        public let revision: UIPlacementRevision?
        public let recommendationDigest: String?
        public let status: Status
        public let feedback: Feedback?
        public let canEdit: Bool
        public let canRetry: Bool
        public let entries: [TimelineEntryState]
        public let disclosure: UIPlacementTimelineDisclosure
        public let grouping: UIPlacementTimelineGrouping
        public let disclosures: [UIPlacementTimelineDisclosure]
        public let groupings: [UIPlacementTimelineGrouping]
        public let hasAnyOverride: Bool
        public let inactiveChoices: [TimelineInactiveChoice]
        public let unknownInactiveChoiceCount: Int
        public var hasInactiveChoices: Bool { !inactiveChoices.isEmpty || unknownInactiveChoiceCount > 0 }

        public static let unavailable = TimelineEditorState(
            available: false, adopted: false, scope: UIPlacementScope("global"),
            revision: nil, recommendationDigest: nil,
            status: .loading, feedback: nil,
            canEdit: false, canRetry: false, entries: [],
            disclosure: .collapsed, grouping: .single,
            disclosures: [], groupings: [],
            hasAnyOverride: false, inactiveChoices: [], unknownInactiveChoiceCount: 0
        )
    }

    /// Pending first-edit timeline takeover confirmation bound to the scope, revision, and recommendation digest
    /// captured when the confirmation opened.
    public struct TimelineTakeoverSession: Equatable, Sendable {
        /// Default choice for keeping historical inactive overrides on takeover (matches Web, Android, and Harmony).
        public static let defaultKeepInactiveChoices = false

        public enum Notice: String, Equatable, Sendable {
            case loading
            case saving
            case legacyHub
            case unavailable
            case readOnly
            case conflict
            case saveFailed
            case tooLarge
        }

        public enum Resolution: Equatable, Sendable {
            case close
            case keepOpen(Notice?)
        }

        public let scope: UIPlacementScope
        public let revision: UIPlacementRevision
        public let recommendationDigest: String
        public let edits: [TimelineEdit]

        public init(scope: UIPlacementScope, revision: UIPlacementRevision,
                    recommendationDigest: String, edits: [TimelineEdit]) {
            self.scope = scope
            self.revision = revision
            self.recommendationDigest = recommendationDigest
            self.edits = edits.map { edit in
                switch edit {
                case .setPosition(let classId, let position, let customScope):
                    return .setPosition(classId, position, scope: customScope ?? scope)
                case .setScene(let disclosure, let grouping, let customScope):
                    return .setScene(initialDisclosure: disclosure, grouping: grouping, scope: customScope ?? scope)
                case .clearOverride(let leaf, let classId, let customScope):
                    return .clearOverride(leaf: leaf, classId: classId, scope: customScope ?? scope)
                }
            }
        }

        /// Captures a new takeover session from `state` when `!state.adopted` and revision/digest are known.
        /// Scope always comes from `state.scope` (the reader's device scope), never a sheet's size class.
        public static func open(from state: TimelineEditorState, edits: [TimelineEdit]) -> TimelineTakeoverSession? {
            guard state.available, !state.adopted,
                  let revision = state.revision,
                  let digest = state.recommendationDigest else { return nil }
            return TimelineTakeoverSession(
                scope: state.scope,
                revision: revision,
                recommendationDigest: digest,
                edits: edits
            )
        }

        /// True only while the editor still needs takeover and matches the captured scope, revision, and digest.
        public func isStillCurrent(state: TimelineEditorState) -> Bool {
            state.available
                && !state.adopted
                && state.scope == scope
                && state.revision == revision
                && state.recommendationDigest == recommendationDigest
        }

        /// Maps editor status + optional write outcome to an inline notice.
        /// Reports `.saveFailed` ONLY when a write was actually sent and failed (`outcome == .failed`), never when
        /// submission was skipped or blocked by read-only/offline/legacy/loading state.
        public static func notice(for status: Status, feedback: Feedback? = nil,
                                  outcome: TimelineEditOutcome? = nil) -> Notice? {
            if let outcome {
                switch outcome {
                case .saved: return nil
                case .failed: return .saveFailed
                case .conflict: return .conflict
                case .readOnly: return .readOnly
                case .unavailable:
                    switch status {
                    case .loading: return .loading
                    case .saving: return .saving
                    case .legacyHub: return .legacyHub
                    case .readOnly: return .readOnly
                    case .unavailable, .ready: return .unavailable
                    }
                }
            }
            switch status {
            case .loading: return .loading
            case .saving: return .saving
            case .legacyHub: return .legacyHub
            case .unavailable: return .unavailable
            case .readOnly: return .readOnly
            case .ready:
                switch feedback {
                case .conflict: return .conflict
                case .saveFailed: return .saveFailed
                case .tooLarge: return .tooLarge
                case nil: return nil
                }
            }
        }

        /// Decides whether the takeover confirmation should close or stay open with pending edits preserved for
        /// manual retry after `editTimeline(_:keepInactiveChoices:)` returns.
        public func resolveOutcome(_ outcome: TimelineEditOutcome, latestState: TimelineEditorState) -> Resolution {
            if outcome == .saved { return .close }
            if isStillCurrent(state: latestState) {
                return .keepOpen(Self.notice(for: latestState.status, feedback: latestState.feedback, outcome: outcome))
            }
            return .close
        }
    }

    /// One atomic timeline layout edit submitted through `editTimeline(_:keepInactiveChoices:)`.
    public enum TimelineEdit: Equatable, Sendable {
        case setPosition(UIPlacementTimelineClassID, UIPlacementTimelinePosition, scope: UIPlacementScope? = nil)
        case setScene(initialDisclosure: UIPlacementTimelineDisclosure? = nil,
                      grouping: UIPlacementTimelineGrouping? = nil,
                      scope: UIPlacementScope? = nil)
        case clearOverride(leaf: UIPlacementTimelineLeaf, classId: UIPlacementTimelineClassID? = nil,
                           scope: UIPlacementScope? = nil)
    }

    /// The outcome of `editTimeline(_:keepInactiveChoices:)` or `restoreTimelineDefaults()`.
    public enum TimelineEditOutcome: Equatable, Sendable {
        case saved, conflict, readOnly, unavailable, failed
    }

    private enum CommitOutcome: Sendable {
        case saved, conflict, readOnly, unavailable, failed
    }

    public struct HTTPFailure: Error, Sendable {
        let status: Int
        let code: UIPlacementRejectCode

        public init(status: Int, code: String? = nil) {
            self.status = status
            self.code = UIPlacementRejectCode(rawValue: code ?? "")
        }

        var requiresReread: Bool {
            status == 409 || [.revisionConflict, .recommendationConflict, .anchorUnavailable, .planConflict].contains(code)
        }

        var isTooLarge: Bool {
            status == 413 || code == .unknown("too_large")
        }
    }

    public var projection: UIPlacementProjection? { projection(in: defaultRegion) }
    /// Whether the Hub advertises server-computed diff plans (`ui_placements_plan_v1`) and a plan reader is wired.
    /// Older Hubs without this capability hide one-click recommendation adoption while keeping single edits.
    public private(set) var planSupported = false
    /// The server-protected single-step undo bound to the current layout revision; nil when absent or stale.
    public private(set) var protectedUndo: UIPlacementProtectedUndo?
    /// The server-computed recommendation diff plan (`GET /api/v1/navigation/placements/plan?source=recommendation`);
    /// nil on older Hubs without `ui_placements_plan_v1` or before the plan finishes loading.
    public private(set) var recommendationPlan: UIPlacementPlan?
    /// Loading/failure state of `recommendationPlan`, exposed separately from layout `status` so transient plan
    /// failures surface a retryable notice even while the underlying layout snapshot stays `.ready`.
    public private(set) var recommendationPlanStatus: RecommendationPlanStatus = .idle
    /// The current snapshot's `recommendation.digest`, used to key "Ignore This Version" independently of
    /// `layout.revision` and `plan.planDigest`.
    public private(set) var recommendationDigest: String = ""
    /// Server-resolved layout buckets for this host, present when negotiated via `?resolved=<host>`.
    public private(set) var resolvedBuckets: [UIPlacementResolvedBucket] = []
    /// Whether the public layout owner advertised `ui_placements_timeline_v2` on the active connection.
    public private(set) var timelineV2Supported = false
    /// Whether the public layout's timeline section has been adopted (`layout.timeline.adopted == true`).
    public private(set) var timelineAdopted = false
    /// Server-computed effective timeline buckets (`effective_timeline`), present after `?timeline=1`.
    public private(set) var effectiveTimeline: [UIPlacementTimelineBucket] = []
    /// Current native timeline editing state (unavailable when `ui_placements_timeline_v2` is absent).
    public private(set) var timelineEditor: TimelineEditorState = .unavailable
    private var projections: [UIPlacementRegionID: UIPlacementProjection] = [:]
    @ObservationIgnored public var onProjectionChanged: (() -> Void)?
    @ObservationIgnored public var onEditorChanged: (() -> Void)?
    private var hasCurrentProjection = false
    private var status: Status = .loading {
        didSet {
            switch status {
            case .unavailable where !canRead:
                break // Its owner is away: the layout stays on screen, read-only.
            case .legacyHub, .unavailable, .readOnly:
                if hasCurrentProjection { hasCurrentProjection = false }
            case .ready:
                if !hasCurrentProjection { hasCurrentProjection = true }
            case .loading, .saving:
                break
            }
            if oldValue != status {
                refreshTimelineEditorState()
                onEditorChanged?()
            }
        }
    }
    private var feedback: Feedback? {
        didSet {
            if oldValue != feedback {
                refreshTimelineEditorState()
                onEditorChanged?()
            }
        }
    }
    private var entries: [UIPlacementRegionID: [UIPlacementID: UIPlacementProjection.EditEntry]] = [:]
    @ObservationIgnored private var owner: UIPlacementOwnerRef?
    @ObservationIgnored private var lastHello: UIPlacementHello?
    private var document: Document?
    @ObservationIgnored private var read: Read?
    @ObservationIgnored private var write: Write?
    @ObservationIgnored private var readPlan: PlanRead?
    @ObservationIgnored private var canRead = false
    @ObservationIgnored private var entryPresentation = false
    @ObservationIgnored private var resolvedNegotiated = false
    @ObservationIgnored private var timelineNegotiated = false
    @ObservationIgnored private var refresh: Task<Void, Never>?
    @ObservationIgnored private var planRefresh: Task<UIPlacementPlan?, Never>?
    @ObservationIgnored private var planRevisionRereadFrom: UIPlacementRevision?
    @ObservationIgnored private var save: Task<CommitOutcome, Never>?
    @ObservationIgnored private var generation = 0
    @ObservationIgnored private var readSequence = 0
    @ObservationIgnored private var appliedReadSequence = 0
    @ObservationIgnored private var pendingRevisions: Set<UIPlacementRevision> = []
    @ObservationIgnored private var readAfterSave = false
    private let scope: AppleUIPlacementScope
    private let defaultRegion: UIPlacementRegionID
    private let regions: [UIPlacementRegion]

    public convenience init(scope: AppleUIPlacementScope, region: UIPlacementRegion) {
        self.init(scope: scope, region: region, additionalRegions: [])
    }

    public init(scope: AppleUIPlacementScope, region: UIPlacementRegion, additionalRegions: [UIPlacementRegion]) {
        self.scope = scope
        defaultRegion = region.id
        regions = [region] + additionalRegions
    }

    public func projection(in region: UIPlacementRegionID) -> UIPlacementProjection? {
        projections[region]
    }

    /// A surface that falls back to native placement when editing is unavailable can use the current projection.
    public func currentProjection(in region: UIPlacementRegionID) -> UIPlacementProjection? {
        hasCurrentProjection ? projection(in: region) : nil
    }

    /// Returns the server-resolved bucket for `region` (and optional `mount`) in this reader's scope when available.
    public func resolvedBucket(in region: UIPlacementRegionID,
                               mount: UIPlacementMountID? = nil) -> UIPlacementResolvedBucket? {
        resolvedBuckets.first {
            $0.scope.rawValue == scope.rawValue && $0.regionId == region && $0.mount == mount
        }
    }

    /// Active read-only timeline policy for this client's scope under contract §2.3: requires `ui_placements_timeline_v2`,
    /// `layout.timeline.adopted == true`, and history-side `fold_classes` support (`assistant_timeline_v1`).
    public func activeTimelinePolicy(historySupportsFoldClasses: Bool) -> UIPlacementTimelinePolicy? {
        guard hasCurrentProjection else { return nil }
        return UIPlacementTimelinePolicy.active(
            hasTimelineV2: timelineV2Supported,
            timelineAdopted: timelineAdopted,
            historySupportsFoldClasses: historySupportsFoldClasses,
            effective: effectiveTimeline,
            scope: scope
        )
    }

    /// `reconnected` is false for a `features_changed`, which says the features again on the same connection: the same
    /// placements then neither end an edit nor cause another read.
    @discardableResult
    public func hello(_ hello: UIPlacementHello, privateManager: UIPlacementManagerID? = nil,
                      reconnected: Bool = true, write: Write? = nil, readPlan: PlanRead? = nil,
                      read: @escaping Read) -> Task<Void, Never>? {
        let target = hello.owner.map { publicOwner in
            privateManager.map {
                UIPlacementOwnerRef(kind: .assistantPrivate, hubScope: publicOwner.hubScope, managerId: $0)
            } ?? publicOwner
        }
        // A full-access hello identifies the Hub even if its public owner is offline. The private route
        // negotiates support with the addressed assistant independently.
        let supported = privateManager == nil ? hello.canRead : target != nil
        if !reconnected, hello == lastHello, owner == target, status != .unavailable { return nil }
        refresh?.cancel()
        planRefresh?.cancel()
        // An answer or pending save for a different view cannot be reused after a downgrade.
        let presentation = privateManager == nil && hello.publicView != nil
        let resolved = privateManager == nil && hello.advertisesResolved
        let planCapable = privateManager == nil && hello.advertisesPlan && readPlan != nil
        let timeline = privateManager == nil && hello.advertisesTimeline
        let timelineV2 = privateManager == nil && hello.advertisesTimelineV2
        // An owner that left names no capabilities: keep what it last said until it is back.
        if supported || owner != target || target == nil {
            if owner != target || presentation != entryPresentation || resolved != resolvedNegotiated
                || planCapable != planSupported || timeline != timelineNegotiated || timelineV2 != timelineV2Supported {
                reset()
            }
            entryPresentation = presentation
            resolvedNegotiated = resolved
            if planSupported != planCapable { planSupported = planCapable }
            timelineNegotiated = timeline
            if timelineV2Supported != timelineV2 { timelineV2Supported = timelineV2 }
        }
        lastHello = hello
        owner = target
        self.read = owner == nil ? nil : read
        self.write = owner == nil ? nil : write
        self.readPlan = (owner == nil || !planCapable) ? nil : readPlan
        canRead = supported
        refreshTimelineEditorState()
        if status == .saving, canRead {
            readAfterSave = true
            return nil
        }
        save?.cancel()
        generation += 1
        pendingRevisions.removeAll()
        readAfterSave = false
        planRevisionRereadFrom = nil
        feedback = nil
        if canRead { return reread() }
        status = owner != nil ? .unavailable : hello.advertisesPlacements ? .readOnly : .legacyHub
        return nil
    }

    @discardableResult
    public func invalidate(_ event: UIPlacementInvalidation) -> Task<Void, Never>? {
        // The opted-in event is also a capability signal when the fixed owner was offline at hello.
        guard event.owner == owner, !event.revision.rawValue.isEmpty else { return nil }
        if status == .saving {
            pendingRevisions.insert(event.revision)
            return nil
        }
        guard event.revision != document?.layout.revision || status == .unavailable else { return nil }
        canRead = true
        return reread()
    }

    public func reset() {
        refresh?.cancel()
        planRefresh?.cancel()
        save?.cancel()
        refresh = nil
        planRefresh = nil
        save = nil
        generation += 1
        readSequence = 0
        appliedReadSequence = 0
        owner = nil
        lastHello = nil
        read = nil
        write = nil
        readPlan = nil
        canRead = false
        entryPresentation = false
        resolvedNegotiated = false
        if planSupported { planSupported = false }
        timelineNegotiated = false
        if timelineV2Supported { timelineV2Supported = false }
        pendingRevisions.removeAll()
        readAfterSave = false
        planRevisionRereadFrom = nil
        feedback = nil
        install(nil)
        if hasCurrentProjection { hasCurrentProjection = false }
        status = .loading
    }

    public func editor(for id: UIPlacementID? = nil, in region: UIPlacementRegionID? = nil) -> Editor {
        let region = region ?? defaultRegion
        let editable = entries[region]
        let entry = id.flatMap { editable?[$0] }
        let isOrdered = regions.contains { $0.id == region && !$0.defaultOrder.isEmpty }
        let unavailable = id != nil ? entry == nil : isOrdered && editable?.isEmpty != false
        return Editor(status: status == .ready && (write == nil || unavailable) ? .readOnly : status,
                      visibility: id.flatMap { projection(in: region)?.visibility(of: $0) },
                      hasOverride: id == nil ? editable?.values.contains { $0.hasOverride || $0.hasOrderOverride || $0.hasVariantOverride } == true
                          : entry?.hasOverride == true,
                      visibilities: entry?.visibilities ?? [], variants: entry?.variants ?? [], hasVariantOverride: entry?.hasVariantOverride == true,
                      canRetry: status == .unavailable && canRead,
                      feedback: feedback)
    }

    public func retry() {
        guard status == .unavailable, canRead else { return }
        feedback = nil
        reread()
    }

    /// A library change can change the recommendation without changing the layout revision.
    public func recommendationChanged() {
        guard canRead else { return }
        if status == .saving { readAfterSave = true } else { reread() }
    }

    public func edit(_ edit: Edit, entry id: UIPlacementID, in region: UIPlacementRegionID? = nil) async {
        guard status == .ready, let document,
              let region = regions.first(where: { $0.id == region ?? defaultRegion }),
              let entry = entries[region.id]?[id] else { return }
        let target = target(id, in: region.id)
        let operations: [UIPlacementOp]
        switch edit {
        case .setVisibility(let visibility):
            guard !region.protectedEntries.contains(id), entry.visibilities.contains(visibility) else { return }
            operations = adoption(in: region, editing: id, document: document)
                + [.setVisibility(UIPlacementSetVisibility(target: target, visibility: visibility))]
        case .restoreDefault:
            guard entry.hasOverride else { return }
            operations = [.clearOverride(UIPlacementClearOverride(target: target, leaf: .visibility))]
        case .setEntryVariant(let variant):
            guard entry.variants.contains(variant) else { return }
            operations = adoption(in: region, editing: id, document: document)
                + [.setEntryVariant(.init(target: target, variant: variant))]
        case .restoreEntryVariant:
            guard entry.hasVariantOverride else { return }
            operations = [.clearOverride(.init(target: target, leaf: .entryVariant))]
        }

        await apply(operations)
    }

    public func moveBefore(_ id: UIPlacementID, before anchor: UIPlacementID, in region: UIPlacementRegionID) async {
        guard status == .ready, let document, id != anchor,
              let registration = regions.first(where: { $0.id == region }), !registration.defaultOrder.isEmpty,
              entries[region]?[id] != nil, entries[region]?[anchor] != nil else { return }
        await apply(adoption(in: registration, editing: id, document: document)
            + [.moveBefore(UIPlacementMoveBefore(target: target(id, in: region), beforeId: anchor))])
    }

    /// Fetches the server-computed recommendation diff plan and publishes it to `recommendationPlan`.
    @discardableResult
    public func refreshRecommendationPlan() async -> UIPlacementPlan? {
        guard planSupported, let readPlan, let document else {
            let changed = recommendationPlan != nil || recommendationPlanStatus != .idle
            recommendationPlan = nil
            recommendationPlanStatus = .idle
            if changed { onEditorChanged?() }
            return nil
        }
        let generation = self.generation
        let expectedRevision = document.layout.revision
        let source = UIPlacementPlanSource(kind: .recommendation)
        if recommendationPlanStatus != .loading {
            recommendationPlanStatus = .loading
            onEditorChanged?()
        }
        do {
            let data = try await readPlan(scope, source)
            guard generation == self.generation, !Task.isCancelled else { return nil }
            let plan = try await Self.decodePlan(data, expectedOwner: document.layout.owner,
                                                 expectedRevision: expectedRevision,
                                                 expectedScope: scope, expectedSource: source,
                                                 regions: regions)
            guard generation == self.generation, !Task.isCancelled,
                  self.document?.layout.revision == expectedRevision else { return nil }
            let changed = recommendationPlan != plan || recommendationPlanStatus != .loaded
            recommendationPlan = plan
            recommendationPlanStatus = .loaded
            if changed { onEditorChanged?() }
            return plan
        } catch PlanDecodeError.revisionMismatch {
            guard generation == self.generation, !Task.isCancelled else { return nil }
            let cleared = recommendationPlan != nil
            recommendationPlan = nil
            if cleared { onEditorChanged?() }
            let rereadTask = rereadForPlanRevisionMismatch(from: expectedRevision)
            await rereadTask?.value
            guard generation == self.generation, !Task.isCancelled else { return nil }
            if self.document?.layout.revision == expectedRevision, status == .ready,
               recommendationPlan == nil, recommendationPlanStatus != .failed {
                recommendationPlanStatus = .failed
                onEditorChanged?()
            }
            return nil
        } catch {
            guard generation == self.generation, !Task.isCancelled else { return nil }
            let changed = recommendationPlan != nil || recommendationPlanStatus != .failed
            recommendationPlan = nil
            recommendationPlanStatus = .failed
            if changed { onEditorChanged?() }
            return nil
        }
    }

    /// Manually retries fetching the server-computed recommendation diff plan after a transient load failure.
    @discardableResult
    public func retryRecommendationPlan() -> Task<UIPlacementPlan?, Never>? {
        guard planSupported, status == .ready, document != nil else { return nil }
        planRefresh?.cancel()
        let task = Task { [weak self] () -> UIPlacementPlan? in
            await self?.refreshRecommendationPlan()
        }
        planRefresh = task
        return task
    }

    @discardableResult
    private func rereadForPlanRevisionMismatch(from currentRevision: UIPlacementRevision) -> Task<Void, Never>? {
        if planRevisionRereadFrom == currentRevision { return refresh }
        guard status != .saving else { return nil }
        planRevisionRereadFrom = currentRevision
        return reread()
    }

    /// Apply the selected opaque keys from the server-computed recommendation plan as one batch-exclusive `apply_plan`
    /// PATCH. Unavailable on older Hubs without `ui_placements_plan_v1`.
    @discardableResult
    public func applyRecommendationUpdate(selecting keys: Set<String>) async -> RecommendationUpdateOutcome {
        if status == .readOnly { return .readOnly }
        guard planSupported, let document, status == .ready else { return .unavailable }
        guard write != nil else { return .readOnly }
        guard let plan = recommendationPlan else { return .unavailable }
        if plan.revision != document.layout.revision {
            recommendationPlan = nil
            recommendationPlanStatus = .loading
            onEditorChanged?()
            let task = reread()
            await task?.value
            if status == .ready { feedback = .conflict }
            return .conflict
        }
        guard plan.hasAnyChanges else { return .noChange }
        let selected = plan.selectedKeys(from: keys)
        guard !selected.isEmpty else { return .unavailable }
        let op = UIPlacementOp.applyPlan(UIPlacementApplyPlan(
            revision: plan.revision, planDigest: plan.planDigest,
            scope: plan.scope, source: plan.source, selected: selected
        ))
        switch await apply([op]) {
        case .saved: return .applied
        case .conflict: return .conflict
        case .readOnly: return .readOnly
        case .unavailable: return .unavailable
        case .failed: return .failed
        }
    }

    /// Execute the single protected undo advertised for the current revision. The PATCH carries only
    /// `undo_grouped_adoption` and never a `preset_id`; a conflict refreshes the snapshot and is never replayed.
    @discardableResult
    public func undoProtectedChange() async -> ProtectedUndoOutcome {
        if status == .readOnly { return .readOnly }
        guard let document else { return .unavailable }
        guard status == .ready else { return .unavailable }
        guard write != nil else { return .readOnly }
        guard let undo = document.protectedUndo, undo.revision == document.layout.revision else { return .unavailable }
        switch await apply([.undoGroupedAdoption(UIPlacementUndoGroupedAdoption(revision: document.layout.revision))]) {
        case .saved: return .restored
        case .conflict: return .conflict
        case .readOnly: return .readOnly
        case .unavailable: return .unavailable
        case .failed: return .failed
        }
    }

    /// Submit one or more timeline layout edits in a single atomic PATCH. When the public timeline has not yet been
    /// adopted (`!timelineAdopted`), prepends `take_over_timeline` as the first operation in the batch so the server
    /// takes over from the public owner's current effective fold state and applies the edit atomically. Once adopted,
    /// `take_over_timeline` is never prepended.
    @discardableResult
    public func editTimeline(_ edits: [TimelineEdit], keepInactiveChoices: Bool? = nil) async -> TimelineEditOutcome {
        if status == .readOnly { return .readOnly }
        guard timelineV2Supported, status == .ready, let document, document.recommendation.timeline != nil else {
            return .unavailable
        }
        guard write != nil else { return .readOnly }
        let adopted = document.layout.timeline?.adopted == true
        guard !edits.isEmpty || !adopted else { return .unavailable }

        let defaultScope = UIPlacementScope(scope.rawValue)
        var operations: [UIPlacementOp] = []
        if !adopted {
            operations.append(.takeOverTimeline(UIPlacementTakeOverTimeline(
                revision: document.layout.revision,
                recommendationDigest: document.recommendation.digest,
                keepInactiveChoices: keepInactiveChoices
            )))
        }
        for edit in edits {
            switch edit {
            case .setPosition(let classId, let position, let customScope):
                operations.append(.setTimelinePosition(UIPlacementSetTimelinePosition(
                    scope: customScope ?? defaultScope, classId: classId, position: position
                )))
            case .setScene(let disclosure, let grouping, let customScope):
                operations.append(.setTimelineScene(UIPlacementSetTimelineScene(
                    scope: customScope ?? defaultScope,
                    initialDisclosure: disclosure, grouping: grouping
                )))
            case .clearOverride(let leaf, let classId, let customScope):
                operations.append(.clearTimelineOverride(UIPlacementClearTimelineOverride(
                    scope: customScope ?? defaultScope, leaf: leaf, classId: classId
                )))
            }
        }
        switch await apply(operations) {
        case .saved: return .saved
        case .conflict: return .conflict
        case .readOnly: return .readOnly
        case .unavailable: return .unavailable
        case .failed: return .failed
        }
    }

    /// Clears all timeline overrides in this device's scope while keeping adoption intact.
    @discardableResult
    public func restoreTimelineDefaults() async -> TimelineEditOutcome {
        if status == .readOnly { return .readOnly }
        guard timelineV2Supported, timelineAdopted, status == .ready, let document else { return .unavailable }
        guard write != nil else { return .readOnly }
        let targetScope = UIPlacementScope(scope.rawValue)
        guard let bucket = document.layout.timeline?.overrides.first(where: { $0.scope == targetScope }) else {
            return .saved
        }
        var edits: [TimelineEdit] = []
        for entry in (bucket.entries ?? []).sorted(by: { $0.classId.rawValue < $1.classId.rawValue }) {
            edits.append(.clearOverride(leaf: .position, classId: entry.classId, scope: targetScope))
        }
        if bucket.initialDisclosure != nil { edits.append(.clearOverride(leaf: .initialDisclosure, scope: targetScope)) }
        if bucket.grouping != nil { edits.append(.clearOverride(leaf: .grouping, scope: targetScope)) }
        guard !edits.isEmpty else { return .saved }
        return await editTimeline(edits)
    }

    private func adoption(in region: UIPlacementRegion, editing id: UIPlacementID, document: Document) -> [UIPlacementOp] {
        let ids = region.defaultOrder.isEmpty ? [id] : region.defaultOrder
        let missing = ids.filter { entries[region.id]?[$0]?.requiresAdoption == true }
        guard !missing.isEmpty else { return [] }
        // Adopt the ordered region together. New IDs receive their recommended positions while existing IDs
        // keep the order already accepted by this device or inherited from a broader scope.
        let bindings = missing.map { UIPlacementConfirmation(target: target($0, in: region.id), leaf: .binding) }
        let order = region.defaultOrder.filter { entries[region.id]?[$0]?.requiresOrderAdoption == true }
            .map { UIPlacementConfirmation(target: target($0, in: region.id), leaf: .order) }
        return [.adoptRecommendation(UIPlacementAdoptRecommendation(
            revision: document.layout.revision, recommendationDigest: document.recommendation.digest, confirmed: bindings + order
        ))]
    }

    private func target(_ id: UIPlacementID, in region: UIPlacementRegionID) -> UIPlacementTarget {
        UIPlacementTarget(scope: UIPlacementScope(scope.rawValue), regionId: region, id: id)
    }

    /// Clears this device's choices while preserving the accepted bindings and the other scopes.
    public func restoreDefaults(in region: UIPlacementRegionID) async {
        guard status == .ready, let entries = entries[region] else { return }
        let generation = self.generation
        let operations: [UIPlacementOp] = entries.keys.sorted { $0.rawValue < $1.rawValue }.flatMap { id in
            let entry = entries[id]
            let target = target(id, in: region)
            var result: [UIPlacementOp] = []
            if entry?.hasOverride == true { result.append(.clearOverride(.init(target: target, leaf: .visibility))) }
            if entry?.hasVariantOverride == true { result.append(.clearOverride(.init(target: target, leaf: .entryVariant))) }
            if entry?.hasOrderOverride == true { result.append(.clearOverride(.init(target: target, leaf: .order))) }
            return result
        }
        // The protocol accepts 64 operations per PATCH. Saved prompt libraries may be larger.
        let limit = 64
        for start in stride(from: 0, to: operations.count, by: limit) {
            await apply(Array(operations[start..<min(start + limit, operations.count)]))
            guard self.generation == generation, status == .ready, feedback == nil else { return }
        }
    }

    @discardableResult
    private func apply(_ operations: [UIPlacementOp]) async -> CommitOutcome {
        guard !operations.isEmpty, status == .ready, let write, let read, let document else { return .unavailable }
        let generation = self.generation
        let patch = UIPlacementPatch(owner: document.layout.owner, revision: document.layout.revision,
                                     operations: operations, presetId: nil)
        refresh?.cancel()
        refresh = nil
        pendingRevisions.removeAll()
        readAfterSave = false
        planRevisionRereadFrom = nil
        feedback = nil
        status = .saving
        let task = Task { () -> CommitOutcome in
            let outcome = await commit(patch, recommendation: document.recommendation, generation: generation,
                                       read: read, write: write)
            if generation == self.generation { save = nil }
            return outcome
        }
        save = task
        return await task.value
    }

    private func commit(_ patch: UIPlacementPatch, recommendation: UIPlacementRecommendation, generation: Int,
                        read: Read, write: Write) async -> CommitOutcome {
        let outcome: CommitOutcome
        do {
            try Task.checkCancellation()
            let data = try await write(patch)
            let preview = try await snapshot(data, for: patch.owner, using: recommendation,
                                             preservingEffectiveTimeline: effectiveTimeline)
            guard generation == self.generation, !Task.isCancelled else { return .unavailable }
            readSequence += 1
            appliedReadSequence = readSequence
            // Install the receipt immediately as a local preview; keep it until the authoritative GET completes.
            install(preview)
            outcome = .saved

            readAfterSave = false
            readSequence += 1
            let rereadSequence = readSequence
            do {
                try Task.checkCancellation()
                let rereadData: Data
                if let latestRead = self.read {
                    rereadData = try await latestRead()
                } else {
                    rereadData = try await read()
                }
                guard generation == self.generation, !Task.isCancelled else { return .saved }
                let authoritative = try await snapshot(rereadData, for: patch.owner)
                guard generation == self.generation, !Task.isCancelled else { return .saved }
                let stalePreWrite = preview.document.layout.revision != patch.revision
                    && authoritative.document.layout.revision == patch.revision
                if rereadSequence >= appliedReadSequence {
                    appliedReadSequence = rereadSequence
                    if stalePreWrite {
                        status = .unavailable
                    } else {
                        install(authoritative)
                        status = .ready
                    }
                }
            } catch {
                guard generation == self.generation, !Task.isCancelled else { return .saved }
                if rereadSequence >= appliedReadSequence {
                    appliedReadSequence = rereadSequence
                    status = Self.readFailure(error)
                }
            }
        } catch {
            guard generation == self.generation, !Task.isCancelled else { return .unavailable }
            if let failure = error as? HTTPFailure, failure.requiresReread {
                // Write conflicts require a fresh GET, followed by another explicit choice from the user.
                pendingRevisions.removeAll()
                readAfterSave = false
                readSequence += 1
                let conflictSequence = readSequence
                do {
                    let data: Data
                    if let latestRead = self.read {
                        data = try await latestRead()
                    } else {
                        data = try await read()
                    }
                    guard generation == self.generation, !Task.isCancelled else { return .unavailable }
                    let answer = try await snapshot(data, for: patch.owner)
                    guard generation == self.generation, !Task.isCancelled else { return .unavailable }
                    if conflictSequence >= appliedReadSequence {
                        appliedReadSequence = conflictSequence
                        install(answer)
                        status = .ready
                        feedback = .conflict
                    }
                } catch {
                    guard generation == self.generation, !Task.isCancelled else { return .unavailable }
                    if conflictSequence >= appliedReadSequence {
                        appliedReadSequence = conflictSequence
                        status = Self.readFailure(error)
                    }
                }
                outcome = .conflict
            } else if let failure = error as? HTTPFailure, [403, 404, 405, 503].contains(failure.status) {
                status = Self.readFailure(failure)
                outcome = failure.status == 403 ? .readOnly : .unavailable
            } else if let failure = error as? HTTPFailure, failure.isTooLarge {
                status = .ready
                feedback = .tooLarge
                outcome = .failed
            } else {
                status = .ready
                feedback = .saveFailed
                outcome = .failed
            }
        }
        let currentRevision = self.document?.layout.revision
        let unseenRevision = pendingRevisions.contains { revision in
            if status == .unavailable { return true }
            if revision == currentRevision { return false }
            if revision == patch.revision && currentRevision != patch.revision { return false }
            return true
        }
        let needsRead = readAfterSave || unseenRevision
        pendingRevisions.removeAll()
        readAfterSave = false
        if needsRead {
            if unseenRevision { canRead = true }
            reread()
        }
        return outcome
    }

    @discardableResult
    private func reread() -> Task<Void, Never>? {
        guard let owner, let read else { return nil }
        refresh?.cancel()
        readSequence += 1
        let sequence = readSequence
        let generation = self.generation
        status = .loading
        let task = Task { [weak self] in
            do {
                try Task.checkCancellation()
                let data = try await read()
                guard let self, generation == self.generation, !Task.isCancelled else { return }
                let answer = try await self.snapshot(data, for: owner)
                guard generation == self.generation, sequence >= self.appliedReadSequence, !Task.isCancelled else { return }
                self.appliedReadSequence = sequence
                self.install(answer)
                self.status = .ready
            } catch {
                guard let self, generation == self.generation, sequence >= self.appliedReadSequence, !Task.isCancelled else { return }
                self.appliedReadSequence = sequence
                self.status = Self.readFailure(error)
            }
        }
        refresh = task
        return task
    }

    private static func readFailure(_ error: Error) -> Status {
        switch (error as? HTTPFailure)?.status {
        case 403: .readOnly
        case 404, 405: .legacyHub
        default: .unavailable
        }
    }

    private func install(_ answer: Snapshot?) {
        if answer?.document.layout.revision != document?.layout.revision {
            planRevisionRereadFrom = nil
        }
        document = answer?.document
        entries = answer?.entries ?? [:]
        let undoChanged = protectedUndo != answer?.document.protectedUndo
        if undoChanged { protectedUndo = answer?.document.protectedUndo }
        let nextResolved = answer?.document.resolved ?? []
        let resolvedChanged = resolvedBuckets != nextResolved
        if resolvedChanged { resolvedBuckets = nextResolved }
        let adopted = answer?.document.layout.timeline?.adopted == true
        let timelineAdoptedChanged = timelineAdopted != adopted
        if timelineAdoptedChanged { timelineAdopted = adopted }
        let nextTimeline = answer?.document.effectiveTimeline ?? []
        let effectiveTimelineChanged = effectiveTimeline != nextTimeline
        if effectiveTimelineChanged { effectiveTimeline = nextTimeline }
        let timelineEditorChanged = refreshTimelineEditorState()
        let nextRecommendationDigest = answer?.document.recommendation.digest ?? ""
        let recommendationDigestChanged = recommendationDigest != nextRecommendationDigest
        if recommendationDigestChanged { recommendationDigest = nextRecommendationDigest }
        var planChanged = false
        if !planSupported || answer == nil || recommendationPlan?.revision != answer?.document.layout.revision {
            if recommendationPlan != nil {
                recommendationPlan = nil
                planChanged = true
            }
        }
        let nextPlanStatus: RecommendationPlanStatus = (planSupported && answer != nil) ? .loading : .idle
        let planStatusChanged = recommendationPlanStatus != nextPlanStatus
        if planStatusChanged { recommendationPlanStatus = nextPlanStatus }
        let value = answer?.projections ?? [:]
        if value != projections || resolvedChanged || timelineAdoptedChanged || effectiveTimelineChanged {
            projections = value
            onProjectionChanged?()
        }
        if undoChanged || planChanged || planStatusChanged || recommendationDigestChanged || resolvedChanged
            || timelineAdoptedChanged || effectiveTimelineChanged || timelineEditorChanged {
            onEditorChanged?()
        }
        planRefresh?.cancel()
        if planSupported, answer != nil {
            planRefresh = Task { [weak self] () -> UIPlacementPlan? in
                await self?.refreshRecommendationPlan()
            }
        } else {
            planRefresh = nil
        }
    }

    private enum PlanDecodeError: Error, Sendable {
        case invalid
        case revisionMismatch
    }

    @concurrent private static func decodePlan(_ data: Data, expectedOwner: UIPlacementOwnerRef,
                                               expectedRevision: UIPlacementRevision,
                                               expectedScope: AppleUIPlacementScope,
                                               expectedSource: UIPlacementPlanSource,
                                               regions: [UIPlacementRegion]) async throws -> UIPlacementPlan {
        let plan = try JSON.decoder.decode(UIPlacementPlan.self, from: data)
        let sourceMatches: Bool
        switch expectedSource.kind {
        case .recommendation:
            sourceMatches = plan.source.kind == .recommendation
                && (plan.source.presetId == nil || plan.source.presetId?.rawValue.isEmpty == true)
        case .preset:
            sourceMatches = plan.source.kind == .preset && plan.source.presetId == expectedSource.presetId
        case .unknown:
            sourceMatches = false
        }
        guard plan.owner == expectedOwner,
              plan.scope.rawValue == expectedScope.rawValue,
              sourceMatches,
              !plan.planDigest.isEmpty else {
            throw PlanDecodeError.invalid
        }
        guard plan.revision == expectedRevision else {
            throw PlanDecodeError.revisionMismatch
        }
        return plan.filteringDisplayable(regions: regions)
    }

    @discardableResult
    private func refreshTimelineEditorState() -> Bool {
        let next = Self.makeTimelineEditorState(
            document: document,
            effectiveTimeline: effectiveTimeline,
            timelineV2Supported: timelineV2Supported,
            status: status,
            feedback: feedback,
            canRead: canRead,
            hasWriter: write != nil,
            scope: scope
        )
        let changed = timelineEditor != next
        if changed { timelineEditor = next }
        return changed
    }

    private static func makeTimelineEditorState(
        document: Document?,
        effectiveTimeline: [UIPlacementTimelineBucket],
        timelineV2Supported: Bool,
        status: Status,
        feedback: Feedback?,
        canRead: Bool,
        hasWriter: Bool,
        scope: AppleUIPlacementScope
    ) -> TimelineEditorState {
        let currentScope = UIPlacementScope(scope.rawValue)
        guard timelineV2Supported, let document, let recommendation = document.recommendation.timeline else {
            return TimelineEditorState(
                available: false, adopted: false, scope: currentScope,
                revision: document?.layout.revision, recommendationDigest: document?.recommendation.digest,
                status: status, feedback: feedback,
                canEdit: false, canRetry: status == .unavailable && canRead, entries: [],
                disclosure: .collapsed, grouping: .single,
                disclosures: [], groupings: [],
                hasAnyOverride: false, inactiveChoices: [], unknownInactiveChoiceCount: 0
            )
        }
        let host = scope.wireHost.rawValue
        let formFactor = scope == .iPhone ? "compact" : "regular"
        let lookup = [UIPlacementScope(scope.rawValue), UIPlacementScope(formFactor), UIPlacementScope("global")]
        let activeBucket = lookup.lazy.compactMap { target in
            effectiveTimeline.first { $0.scope == target }
        }.first
        let effectivePositions: [UIPlacementTimelineClassID: UIPlacementTimelinePosition] = Dictionary(
            (activeBucket?.entries ?? []).compactMap { entry in
                guard let position = entry.position else { return nil }
                return (entry.classId, position)
            },
            uniquingKeysWith: { _, latest in latest }
        )
        let scopeOverride = document.layout.timeline?.overrides.first { $0.scope.rawValue == scope.rawValue }
        let overriddenClasses = Set((scopeOverride?.entries ?? []).map(\.classId))

        var entries: [TimelineEntryState] = []
        for item in recommendation.catalog {
            if case .unknown = item.classId { continue }
            if !item.hosts.isEmpty && !item.hosts.contains(host) { continue }
            let position = effectivePositions[item.classId] ?? item.defaultPosition
            if case .unknown = position { continue }
            entries.append(TimelineEntryState(
                classId: item.classId,
                position: position,
                defaultPosition: item.defaultPosition,
                hasOverride: overriddenClasses.contains(item.classId)
            ))
        }
        let adopted = document.layout.timeline?.adopted == true
        var inactiveChoices: [TimelineInactiveChoice] = []
        var unknownInactiveChoiceCount = 0
        if !adopted {
            for bucket in document.layout.timeline?.overrides ?? [] {
                for entry in bucket.entries ?? [] {
                    guard let position = entry.position else { continue }
                    if case .unknown = entry.classId {
                        unknownInactiveChoiceCount += 1
                        continue
                    }
                    if case .unknown = position {
                        unknownInactiveChoiceCount += 1
                        continue
                    }
                    inactiveChoices.append(TimelineInactiveChoice(
                        scope: bucket.scope, kind: .position(entry.classId, position)
                    ))
                }
                if let disclosure = bucket.initialDisclosure {
                    if case .unknown = disclosure {
                        unknownInactiveChoiceCount += 1
                    } else {
                        inactiveChoices.append(TimelineInactiveChoice(
                            scope: bucket.scope, kind: .initialDisclosure(disclosure)
                        ))
                    }
                }
                if let grouping = bucket.grouping {
                    if case .unknown = grouping {
                        unknownInactiveChoiceCount += 1
                    } else {
                        inactiveChoices.append(TimelineInactiveChoice(
                            scope: bucket.scope, kind: .grouping(grouping)
                        ))
                    }
                }
                if let style = bucket.style {
                    if case .unknown = style {
                        unknownInactiveChoiceCount += 1
                    } else {
                        inactiveChoices.append(TimelineInactiveChoice(
                            scope: bucket.scope, kind: .style(style)
                        ))
                    }
                }
            }
        }
        let hasSceneOverride = scopeOverride?.initialDisclosure != nil
            || scopeOverride?.grouping != nil
        let disclosures = recommendation.disclosures.filter { if case .unknown = $0 { false } else { true } }
        let groupings = recommendation.groupings.filter { if case .unknown = $0 { false } else { true } }
        let available = !entries.isEmpty
        return TimelineEditorState(
            available: available,
            adopted: adopted,
            scope: currentScope,
            revision: document.layout.revision,
            recommendationDigest: document.recommendation.digest,
            status: status == .ready && !hasWriter ? .readOnly : status,
            feedback: feedback,
            canEdit: available && status == .ready && hasWriter,
            canRetry: status == .unavailable && canRead,
            entries: entries,
            disclosure: activeBucket?.initialDisclosure ?? disclosures.first ?? .collapsed,
            grouping: activeBucket?.grouping ?? groupings.first ?? .single,
            disclosures: disclosures,
            groupings: groupings,
            hasAnyOverride: !overriddenClasses.isEmpty || hasSceneOverride,
            inactiveChoices: inactiveChoices,
            unknownInactiveChoiceCount: unknownInactiveChoiceCount
        )
    }

    private struct Document: Decodable, Sendable {
        let layout: UIPlacementLayout
        let recommendation: UIPlacementRecommendation
        let effective: [UIPlacementBucket]?
        let resolved: [UIPlacementResolvedBucket]?
        let effectiveTimeline: [UIPlacementTimelineBucket]?
        let protectedUndo: UIPlacementProtectedUndo?

        init(layout: UIPlacementLayout, recommendation: UIPlacementRecommendation,
             effective: [UIPlacementBucket]? = nil,
             resolved: [UIPlacementResolvedBucket]? = nil,
             effectiveTimeline: [UIPlacementTimelineBucket]? = nil,
             protectedUndo: UIPlacementProtectedUndo? = nil) {
            self.layout = layout
            self.recommendation = recommendation
            self.effective = effective
            self.resolved = resolved
            self.effectiveTimeline = effectiveTimeline
            // A stale marker never binds to a different revision.
            self.protectedUndo = protectedUndo.flatMap { $0.revision == layout.revision ? $0 : nil }
        }

        enum CodingKeys: String, CodingKey {
            case layout
            case recommendation
            case effective
            case resolved
            case effectiveTimeline = "effective_timeline"
            case protectedUndo = "protected_undo"
        }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            let layout = try c.decode(UIPlacementLayout.self, forKey: .layout)
            let recommendation = try c.decode(UIPlacementRecommendation.self, forKey: .recommendation)
            let effective: [UIPlacementBucket]? = try? c.decodeIfPresent([UIPlacementBucket].self, forKey: .effective)
            let resolved: [UIPlacementResolvedBucket]? = try? c.decodeIfPresent([UIPlacementResolvedBucket].self, forKey: .resolved)
            let effectiveTimeline: [UIPlacementTimelineBucket]? = try? c.decodeIfPresent([UIPlacementTimelineBucket].self, forKey: .effectiveTimeline)
            let protectedUndo: UIPlacementProtectedUndo? = try? c.decodeIfPresent(UIPlacementProtectedUndo.self, forKey: .protectedUndo)
            self.init(layout: layout, recommendation: recommendation, effective: effective, resolved: resolved,
                      effectiveTimeline: effectiveTimeline, protectedUndo: protectedUndo)
        }
    }

    private struct Snapshot: Sendable {
        let document: Document
        let projections: [UIPlacementRegionID: UIPlacementProjection]
        let entries: [UIPlacementRegionID: [UIPlacementID: UIPlacementProjection.EditEntry]]
    }

    private func snapshot(_ data: Data, for owner: UIPlacementOwnerRef,
                          using recommendation: UIPlacementRecommendation? = nil,
                          preservingEffectiveTimeline: [UIPlacementTimelineBucket]? = nil) async throws -> Snapshot {
        try await Self.decode(data, for: owner, using: recommendation,
                              preservingEffectiveTimeline: preservingEffectiveTimeline,
                              scope: scope, regions: regions, entryPresentation: entryPresentation)
    }

    @concurrent private static func decode(_ data: Data, for owner: UIPlacementOwnerRef,
                                           using recommendation: UIPlacementRecommendation?,
                                           preservingEffectiveTimeline: [UIPlacementTimelineBucket]?,
                                           scope: AppleUIPlacementScope,
                                           regions: [UIPlacementRegion], entryPresentation: Bool) async throws -> Snapshot {
        let document: Document
        if let recommendation {
            let receipt = try JSON.decoder.decode(UIPlacementReceipt.self, from: data)
            document = Document(layout: receipt.layout, recommendation: recommendation,
                                effectiveTimeline: preservingEffectiveTimeline,
                                protectedUndo: receipt.protectedUndo)
        } else {
            document = try JSON.decoder.decode(Document.self, from: data)
        }
        guard document.layout.owner == owner, !document.layout.revision.rawValue.isEmpty else {
            throw CocoaError(.coderInvalidValue)
        }
        var projections: [UIPlacementRegionID: UIPlacementProjection] = [:]
        var entries: [UIPlacementRegionID: [UIPlacementID: UIPlacementProjection.EditEntry]] = [:]
        for region in regions {
            let projection: UIPlacementProjection
            if let resolved = document.resolved?.first(where: {
                $0.scope.rawValue == scope.rawValue && $0.regionId == region.id && $0.mount == nil
            }) ?? document.resolved?.first(where: {
                $0.scope.rawValue == scope.rawValue && $0.regionId == region.id
            }) {
                projection = UIPlacementProjection(resolved: resolved, layout: document.layout,
                                                   recommendation: document.recommendation,
                                                   scope: scope, region: region, entryPresentation: entryPresentation)
            } else if !region.released.isEmpty {
                let effectiveBucket = document.effective?.first {
                    $0.scope.rawValue == scope.rawValue && $0.regionId == region.id
                } ?? UIPlacementProjection.effectiveBucket(from: document.layout, scope: scope, region: region)
                let merged = UIPlacementProjection.mergeReleasedWithEffective(
                    released: region.released, effective: effectiveBucket,
                    overrides: document.layout.overrides.filter { $0.regionId == region.id },
                    scope: scope, region: region, entryPresentation: entryPresentation
                )
                projection = UIPlacementProjection(resolved: merged, layout: document.layout,
                                                   recommendation: document.recommendation,
                                                   scope: scope, region: region, entryPresentation: entryPresentation)
            } else {
                projection = UIPlacementProjection(layout: document.layout, recommendation: document.recommendation,
                                                   scope: scope, region: region, entryPresentation: entryPresentation)
            }
            projections[region.id] = projection
            entries[region.id] = projection.editEntries(layout: document.layout, recommendation: document.recommendation,
                                                        scope: scope, region: region)
        }
        return Snapshot(document: document, projections: projections, entries: entries)
    }
}
