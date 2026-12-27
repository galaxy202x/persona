import Foundation

/// History query parameters derived from either an active adopted timeline policy or the legacy background-fold switch.
public struct UIPlacementTimelineHistoryQuery: Equatable, Hashable, Sendable {
    /// Requests `timeline_entries` display metadata (`timeline_meta=1`) when timeline folding is active.
    public var timelineMeta: Bool
    /// Non-nil when timeline folding governs the request: a sorted CSV of movable classes with `position == .inside`,
    /// or `""` when every class is configured outside (in which case neither `fold_classes` nor `fold_background` is sent).
    /// Nil falls back to the legacy `fold_background=1` query path.
    public var foldClasses: String?
    /// Legacy `fold_background=1` flag. Always false when `foldClasses != nil`.
    public var foldBackground: Bool

    public init(timelineMeta: Bool = false, foldClasses: String? = nil, foldBackground: Bool = false) {
        self.timelineMeta = timelineMeta
        self.foldClasses = foldClasses
        self.foldBackground = foldClasses == nil ? foldBackground : false
    }

    public func applying(to query: inout [String: String]) {
        if timelineMeta { query["timeline_meta"] = "1" }
        if let foldClasses {
            if !foldClasses.isEmpty { query["fold_classes"] = foldClasses }
        } else if foldBackground {
            query["fold_background"] = "1"
        }
    }
}

/// Fail-closed reason explaining why a timeline entry stays visible outside a background group.
public enum UIPlacementTimelineSafetyReason: String, Equatable, Hashable, Sendable {
    case boundary
    case missingMetadata = "missing_metadata"
    case incompleteMetadata = "incomplete_metadata"
    case unknownClass = "unknown_class"
    case protectedClass = "protected_class"
    case unknownEligibility = "unknown_eligibility"
    case lockedOutside = "locked_outside"
    case inconsistentLock = "inconsistent_lock"
    case noPolicy = "no_policy"
    case invalidPolicy = "invalid_policy"
    case positionOutside = "position_outside"
    case movable
}

/// Disposition of one timeline entry under an active read-only timeline policy.
public enum UIPlacementTimelineDisposition: Equatable, Hashable, Sendable {
    case inside(TimelineEntryClass)
    case outside(UIPlacementTimelineSafetyReason)

    public var isInside: Bool {
        if case .inside = self { return true }
        return false
    }

    public var classId: TimelineEntryClass? {
        if case .inside(let value) = self { return value }
        return nil
    }

    public var reason: UIPlacementTimelineSafetyReason {
        switch self {
        case .inside: .movable
        case .outside(let reason): reason
        }
    }
}

/// One ordered input row evaluated by `UIPlacementTimelinePolicy.project(_:)`.
public struct UIPlacementTimelineInput<Value>: Sendable where Value: Sendable {
    public let key: String
    public let meta: TimelineEntryMeta?
    /// A real history, day, or window boundary: stays outside and splits adjacent groups.
    public let boundary: Bool
    public let value: Value

    public init(key: String, meta: TimelineEntryMeta?, boundary: Bool = false, value: Value) {
        self.key = key
        self.meta = meta
        self.boundary = boundary
        self.value = value
    }
}

/// One projected entry with its assessed disposition and original order index.
public struct UIPlacementTimelineProjectedEntry<Value>: Sendable where Value: Sendable {
    public let key: String
    public let index: Int
    public let disposition: UIPlacementTimelineDisposition
    public let meta: TimelineEntryMeta?
    public let value: Value
}

/// One grouped run of movable timeline entries that share the active policy's disclosure, grouping and style.
public struct UIPlacementTimelineGroup<Value>: Sendable where Value: Sendable {
    public let key: String
    public let entries: [UIPlacementTimelineProjectedEntry<Value>]
    public let classId: TimelineEntryClass?
    public let disclosure: UIPlacementTimelineDisclosure
    public let grouping: UIPlacementTimelineGrouping
}

/// One output row of `UIPlacementTimelinePolicy.project(_:)`: either a visible outside entry or a collapsible group.
public enum UIPlacementTimelineProjectedRow<Value>: Sendable where Value: Sendable {
    case outside(UIPlacementTimelineProjectedEntry<Value>)
    case group(UIPlacementTimelineGroup<Value>)
}

/// Server-resolved read-only timeline policy for one Apple host scope.
/// Never repeats baseline/override inheritance locally: consumes the server's `effective_timeline` bucket directly
/// and fails closed on unknown or incomplete metadata, locked/protected entries, or unsupported policy leaves.
public struct UIPlacementTimelinePolicy: Equatable, Hashable, Sendable {
    public let scope: UIPlacementScope
    public let positions: [TimelineEntryClass: UIPlacementTimelinePosition]
    public let initialDisclosure: UIPlacementTimelineDisclosure
    public let grouping: UIPlacementTimelineGrouping
    /// Sorted comma-separated raw values of movable classes configured `inside`.
    public let foldClassesQuery: String
    /// Stable fingerprint for memoizing derived chat projections when the policy changes.
    public let fingerprint: String

    /// Contract §2.3 client gate: timeline folding activates only when the public layout owner advertises
    /// `ui_placements_timeline_v2`, `layout.timeline.adopted == true`, and the target conversation's history
    /// manager supports `fold_classes` (`assistant_timeline_v1`). Otherwise returns nil so callers keep legacy behavior.
    public static func active(hasTimelineV2: Bool, timelineAdopted: Bool, historySupportsFoldClasses: Bool,
                              effective: [UIPlacementTimelineBucket],
                              scope: AppleUIPlacementScope) -> UIPlacementTimelinePolicy? {
        guard hasTimelineV2, timelineAdopted, historySupportsFoldClasses else { return nil }
        return resolve(effective: effective, scope: scope)
    }

    /// Picks the server-resolved effective bucket for `scope` (`<host:form>`, `<form>`, `"global"`).
    /// Returns nil when no matching bucket exists or when any scene leaf carries an unknown future value.
    public static func resolve(effective: [UIPlacementTimelineBucket],
                               scope: AppleUIPlacementScope) -> UIPlacementTimelinePolicy? {
        let formFactor = scope == .iPhone ? "compact" : "regular"
        let lookup = [UIPlacementScope(scope.rawValue), UIPlacementScope(formFactor), UIPlacementScope("global")]
        guard let bucket = lookup.lazy.compactMap({ target in effective.first { $0.scope == target } }).first else {
            return nil
        }
        return resolve(bucket: bucket)
    }

    /// Validates one already-effective server bucket without performing client-side inheritance.
    public static func resolve(bucket: UIPlacementTimelineBucket) -> UIPlacementTimelinePolicy? {
        guard !bucket.scope.rawValue.isEmpty else { return nil }
        let disclosure: UIPlacementTimelineDisclosure
        switch bucket.initialDisclosure {
        case .none: disclosure = .collapsed
        case .some(.collapsed): disclosure = .collapsed
        case .some(.expanded): disclosure = .expanded
        case .some(.unknown): return nil
        }
        let grouping: UIPlacementTimelineGrouping
        switch bucket.grouping {
        case .none: grouping = .single
        case .some(.adjacent): grouping = .adjacent
        case .some(.sameClass): grouping = .sameClass
        case .some(.single): grouping = .single
        case .some(.unknown): return nil
        }

        var positions: [TimelineEntryClass: UIPlacementTimelinePosition] = [:]
        for entry in bucket.entries ?? [] {
            guard let classId = Self.configurableClass(from: entry.classId) else { continue }
            switch entry.position {
            case .some(.inside): positions[classId] = .inside
            case .some(.outside): positions[classId] = .outside
            case .some(.unknown), .none: positions[classId] = nil
            }
        }
        let foldClasses = positions
            .compactMap { classId, position in position == .inside ? classId.rawValue : nil }
            .sorted()
            .joined(separator: ",")
        let positionStamp = positions
            .map { "\($0.key.rawValue)=\($0.value.rawValue)" }
            .sorted()
            .joined(separator: ";")
        let fingerprint = "\(bucket.scope.rawValue)|\(disclosure.rawValue)|\(grouping.rawValue)|\(positionStamp)"
        return UIPlacementTimelinePolicy(scope: bucket.scope, positions: positions,
                                         initialDisclosure: disclosure, grouping: grouping,
                                         foldClassesQuery: foldClasses, fingerprint: fingerprint)
    }

    /// Builds the history list/pagination query for this policy, or falls back to the legacy switch when nil.
    public static func historyQuery(policy: UIPlacementTimelinePolicy?, legacyFoldBackground: Bool,
                                    includeMeta: Bool = true) -> UIPlacementTimelineHistoryQuery {
        guard let policy else {
            return UIPlacementTimelineHistoryQuery(timelineMeta: false, foldClasses: nil,
                                                   foldBackground: legacyFoldBackground)
        }
        return policy.historyQuery(includeMeta: includeMeta)
    }

    public func historyQuery(includeMeta: Bool = true) -> UIPlacementTimelineHistoryQuery {
        UIPlacementTimelineHistoryQuery(timelineMeta: includeMeta, foldClasses: foldClassesQuery, foldBackground: false)
    }

    /// Whether a known, configurable timeline class is allowed inside a background group under this policy.
    /// Hard-locked/protected/unknown classes always return false.
    public func allowsMovableClass(_ classId: TimelineEntryClass) -> Bool {
        guard Self.isConfigurable(classId) else { return false }
        return positions[classId] == .inside
    }

    /// Fail-closed assessment of one entry's server display metadata. Failures, pending approvals, unconfirmed items,
    /// incomplete metadata, unknown classes, protected entries, and invalid anchors always stay outside.
    public func assess(_ meta: TimelineEntryMeta?) -> UIPlacementTimelineDisposition {
        guard let meta else { return .outside(.missingMetadata) }
        guard !meta.id.rawValue.isEmpty else { return .outside(.incompleteMetadata) }
        switch meta.classId {
        case .protected: return .outside(.protectedClass)
        case .unknownValue, .unknown: return .outside(.unknownClass)
        default: break
        }
        switch meta.eligibility {
        case .lockedOutside: return .outside(.lockedOutside)
        case .unknown: return .outside(.unknownEligibility)
        case .movable: break
        }
        guard meta.lockReason == nil else { return .outside(.inconsistentLock) }
        guard Self.hasValidAnchor(meta.anchor) else { return .outside(.incompleteMetadata) }
        guard let position = positions[meta.classId] else { return .outside(.noPolicy) }
        switch position {
        case .inside: return .inside(meta.classId)
        case .outside: return .outside(.positionOutside)
        case .unknown: return .outside(.invalidPolicy)
        }
    }

    /// Deterministically groups movable entries according to `grouping` while keeping boundaries and every protected,
    /// failed, pending, incomplete, unknown, or outside entry independently visible.
    public func project<Value: Sendable>(
        _ inputs: [UIPlacementTimelineInput<Value>]
    ) -> [UIPlacementTimelineProjectedRow<Value>] {
        var rows: [UIPlacementTimelineProjectedRow<Value>] = []
        var activeEntries: [UIPlacementTimelineProjectedEntry<Value>] = []
        var activeKey: String?
        var activeClass: TimelineEntryClass?

        func flush() {
            guard !activeEntries.isEmpty, let key = activeKey else { return }
            rows.append(.group(UIPlacementTimelineGroup(
                key: key, entries: activeEntries, classId: activeClass,
                disclosure: initialDisclosure, grouping: grouping
            )))
            activeEntries = []
            activeKey = nil
            activeClass = nil
        }

        for (index, input) in inputs.enumerated() {
            let disposition: UIPlacementTimelineDisposition = input.boundary
                ? .outside(.boundary)
                : assess(input.meta)
            let projected = UIPlacementTimelineProjectedEntry(
                key: input.key, index: index, disposition: disposition, meta: input.meta, value: input.value
            )
            guard case .inside(let classId) = disposition else {
                flush()
                rows.append(.outside(projected))
                continue
            }
            let joins: Bool
            if activeEntries.isEmpty {
                joins = false
            } else {
                switch grouping {
                case .adjacent: joins = true
                case .sameClass: joins = activeClass == classId
                case .single, .unknown: joins = false
                }
            }
            if !joins {
                flush()
                activeKey = "timeline-group-\(index)-\(input.key)"
                activeClass = classId
            } else if grouping == .adjacent, activeClass != classId {
                activeClass = nil
            }
            activeEntries.append(projected)
            if grouping == .single { flush() }
        }
        flush()
        return rows
    }

    public static func isConfigurable(_ classId: TimelineEntryClass) -> Bool {
        switch classId {
        case .protected, .unknownValue, .unknown: false
        default: true
        }
    }

    /// Stable reload trigger derived solely from the hub's timeline policy.
    /// Deliberately ignores `viewingBranchHistory` so opening or closing an edited message's historical branch never
    /// triggers a transcript reload or discards previously loaded older pages.
    public static func reloadFingerprint(policy: UIPlacementTimelinePolicy?,
                                         viewingBranchHistory: Bool = false) -> String {
        _ = viewingBranchHistory
        return policy?.fingerprint ?? ""
    }

    /// Effective timeline policy applied during transcript rendering.
    /// Viewing a read-only historical edit branch suppresses timeline folding at the rendering layer only while
    /// keeping the hub policy reload fingerprint unchanged.
    public static func renderedPolicy(policy: UIPlacementTimelinePolicy?,
                                      viewingBranchHistory: Bool) -> UIPlacementTimelinePolicy? {
        viewingBranchHistory ? nil : policy
    }

    private static func configurableClass(from wireClass: UIPlacementTimelineClassID) -> TimelineEntryClass? {
        if case .unknown = wireClass { return nil }
        let mapped = TimelineEntryClass(rawValue: wireClass.rawValue)
        return isConfigurable(mapped) ? mapped : nil
    }

    private static func hasValidAnchor(_ anchor: TimelineAnchor) -> Bool {
        if case .unknown = anchor.sourceKind { return false }
        if anchor.seq != nil || anchor.throughSeq != nil || anchor.boundaryOrdinal != nil { return true }
        if let itemId = anchor.itemId, !itemId.rawValue.isEmpty { return true }
        if let eventId = anchor.eventId, !eventId.rawValue.isEmpty { return true }
        return false
    }
}
