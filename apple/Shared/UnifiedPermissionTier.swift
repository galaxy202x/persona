import Foundation

/// Single authoritative four-tier global permission policy helpers for Apple clients,
/// matching `server/internal/assistant/dispatchcap/tier_policy.go` and
/// `web/src/views/settings/UnifiedPermissionTierControl.tsx` (#41305, #41534, #41588).
nonisolated enum UnifiedPermissionTier: String, CaseIterable, Identifiable, Hashable, Sendable {
    case `default` = "default"
    case acceptEdits = "acceptEdits"
    case auto = "auto"
    case bypassPermissions = "bypassPermissions"

    static let canonicalOrder: [UnifiedPermissionTier] = [.default, .acceptEdits, .auto, .bypassPermissions]
    static let legacyThreeTiers: [UnifiedPermissionTier] = [.default, .auto, .bypassPermissions]

    var id: String { rawValue }

    /// Whether escalating to this tier requires explicit owner confirmation (`confirm_autonomous: true`).
    var requiresOwnerConfirmation: Bool { self == .bypassPermissions }

    /// Normalizes any current or legacy permission mode / orchestration policy string into one of the
    /// four canonical global tiers, failing closed to `.default` on empty or unknown input.
    static func normalize(_ raw: String?) -> UnifiedPermissionTier {
        switch (raw ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased() {
        case "acceptedits":
            return .acceptEdits
        case "auto":
            return .auto
        case "bypasspermissions", "bypass", "danger", "full", "autonomous":
            return .bypassPermissions
        default:
            return .default
        }
    }

    /// Filters selectable tiers to those the answering manager supports:
    /// - Current managers advertise `permission_tiers` explicitly.
    /// - Intermediate 4-tier managers emit `permission_tier_explicit` without `permission_tiers`.
    /// - Older 3-tier managers emit neither, so they show the 3 tiers they accept unless the current tier
    ///   is already `acceptEdits`.
    static func selectable(
        advertised: [String]?,
        currentTier: UnifiedPermissionTier? = nil,
        hasExplicitField: Bool = false
    ) -> [UnifiedPermissionTier] {
        if let advertised, !advertised.isEmpty {
            let set = Set(advertised)
            let filtered = canonicalOrder.filter { set.contains($0.rawValue) }
            if !filtered.isEmpty { return filtered }
        }
        if hasExplicitField || currentTier == .acceptEdits {
            return canonicalOrder
        }
        return legacyThreeTiers
    }

    /// Resolves whether unified `permission_tier` is authoritative for Cursor's default permission mode,
    /// matching `web/src/views/settings/ModelProviders.tsx`:
    /// - When `permission_tier_explicit == true`, returns `permission_tier`.
    /// - Otherwise uses `/model-config`'s persisted `permission_tier` when present (distinguishing older
    ///   3-tier configured managers that omit `permission_tier_explicit` from unpersisted fresh installs).
    /// - On unpersisted fresh installs (neither `permission_tier_explicit == true` nor `/model-config`
    ///   `permission_tier`), returns `nil` so legacy Cursor default stays visible.
    static func effectiveCursorTier(
        assistantTier: String?,
        assistantTierExplicit: Bool?,
        persistedModelConfigTier: String?
    ) -> String? {
        if assistantTierExplicit == true,
           let raw = assistantTier?.trimmingCharacters(in: .whitespacesAndNewlines), !raw.isEmpty {
            return raw
        }
        if let persisted = persistedModelConfigTier?.trimmingCharacters(in: .whitespacesAndNewlines), !persisted.isEmpty {
            return persisted
        }
        return nil
    }

    /// Whether Cursor launcher detail should probe `/model-config` to distinguish an older configured
    /// 3-tier manager (which omits `permission_tier_explicit`) from an unpersisted fresh install.
    static func shouldProbeModelConfigForCursor(
        assistantTier: String?,
        assistantTierExplicit: Bool?
    ) -> Bool {
        guard assistantTierExplicit != true else { return false }
        return !(assistantTier?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ?? true)
    }
}
