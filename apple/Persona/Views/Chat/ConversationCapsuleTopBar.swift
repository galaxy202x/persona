import SwiftUI
import PersonaWire

/// Pure second-line metadata formatters shared by Persona (`AssistantTopBar`) and Agent (`ChatView`) floating
/// two-line Liquid Glass capsule top bars.
///
/// Design rules:
/// - Context percentage is rendered as a pure percentage (`89%`), never prefixed/suffixed with "left" / 「还剩」.
/// - Model name is omitted whenever the bottom composer already displays it (always omitted on Persona top bar;
///   only included on Agent top bar when the bottom composer does not display a model picker/title).
nonisolated enum ConversationTopBarSubtitle {
    /// Builds the second-line metadata string for a Persona conversation capsule
    /// (e.g. `Working… · Mac mini · 89%` or `Mac mini · 89%`), never duplicating the composer's model name.
    static func assistant(
        state: AgentState?,
        machineName: String?,
        contextPercent: String?
    ) -> String {
        var parts: [String] = []
        if state == .working {
            parts.append(String(localized: "Working… [Assistant Top Bar]"))
        } else if state == .needsYou {
            parts.append(AgentState.needsYou.label)
        }
        appendUnique(machineName, to: &parts)
        appendUnique(contextPercent, to: &parts)
        return parts.joined(separator: " · ")
    }

    /// Builds the second-line metadata string for an Agent conversation capsule
    /// (e.g. `Working 2 min · Mac mini · persona · main · 89%`).
    /// Quiet states (`idle`, `offline`, `unknown`) omit the status word when location/context parts exist.
    static func agent(
        stateWords: String?,
        quietState: Bool,
        locationParts: [String],
        contextPercent: String?,
        modelName: String? = nil
    ) -> String {
        var parts: [String] = []
        if !quietState {
            appendUnique(stateWords, to: &parts)
        }
        for part in locationParts {
            appendUnique(part, to: &parts)
        }
        appendUnique(modelName, to: &parts)
        appendUnique(contextPercent, to: &parts)
        if parts.isEmpty, quietState {
            appendUnique(stateWords, to: &parts)
        }
        return parts.joined(separator: " · ")
    }

    private static func appendUnique(_ raw: String?, to parts: inout [String]) {
        guard let raw else { return }
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, !parts.contains(trimmed) else { return }
        parts.append(trimmed)
    }
}

#if os(iOS)
/// Reusable full-width floating two-line Liquid Glass capsule top bar shared by Persona (`AssistantTopBar`)
/// and Agent (`ChatView` `devChrome` / `sideHeader`) conversations across both expanded regular screens and
/// compact outer single-screen displays.
struct ConversationCapsuleTopBar<Leading: View, Center: View, Trailing: View>: View {
    var compact = false
    @ViewBuilder var leading: () -> Leading
    @ViewBuilder var center: () -> Center
    @ViewBuilder var trailing: () -> Trailing

    var body: some View {
        HStack(spacing: compact ? Theme.Space.s : Theme.Space.m) {
            leading()
            center()
                .frame(maxWidth: .infinity, alignment: .leading)
                .layoutPriority(1)
            trailing()
        }
        .padding(.horizontal, compact ? Theme.Space.s : Theme.Space.m)
        .padding(.vertical, Theme.Space.sm)
        .scaledFrame(minHeight: Theme.Size.avatarXL)
        .surface(interactive: false, in: .capsule)
        .overlay(Capsule().strokeBorder(Color.primary.opacity(0.08), lineWidth: Theme.Size.hairline))
    }
}

/// Compact circular icon label nested inside `ConversationCapsuleTopBar` for buttons and `Menu` controls.
struct ConversationTopBarCircleLabel: View {
    let symbol: String
    var tint: Color = .primary
    var size: CGFloat = Theme.Size.well
    var font: Font = Theme.Font.secondaryMedium

    var body: some View {
        ThemedIcon(symbol)
            .font(font)
            .foregroundStyle(tint)
            .dynamicTypeSize(...DynamicTypeSize.xxLarge)
            .scaledFrame(width: size, height: size)
            .background(Theme.Fill.chip, in: .circle)
            .contentShape(.circle)
    }
}

/// Compact circular action button nested inside `ConversationCapsuleTopBar`.
struct ConversationTopBarCircleButton: View {
    let symbol: String
    let label: String
    var id: String = ""
    var tint: Color = .primary
    var size: CGFloat = Theme.Size.well
    var font: Font = Theme.Font.secondaryMedium
    var disabled = false
    let action: () -> Void

    var body: some View {
        Button(action: action) {
            ConversationTopBarCircleLabel(symbol: symbol, tint: tint, size: size, font: font)
        }
        .buttonStyle(.plain)
        .disabled(disabled)
        .opacity(disabled ? 0.4 : 1)
        .accessibilityLabel(label)
        .accessibilityIdentifier(id)
    }
}
#endif
