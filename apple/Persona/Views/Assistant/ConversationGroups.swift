import Foundation
import SwiftUI

/// The sidebar's groups of Persona chats (#25940, #25987), by the rules the web and the hub use
/// (`web/src/lib/conversation-groups.ts`, `assistant/convtags`): a group is a tag, so a chat is in "planning" when it
/// carries the tag "planning", and one that carries several groups' tags is in the first of them in the list's order.
/// The list, its order and its colors are the hub's; rows carry no group of their own. The web and the iPhone replay
/// `spec/fixtures/sidebar-chats`.
nonisolated enum ConversationGroups {
    /// The most groups the hub keeps (`convtags.GroupsMax`).
    static let limit = 20
    /// The most runes a group tag keeps after trimming (`convtags.TagMaxRunes`).
    static let nameLimit = 32
    /// The most tags one conversation can carry (`convtags.TagsMax`).
    static let tagsLimit = 10
    /// The hub's colors, in the order the clients show them (`assistantwire.ConversationGroupColors`).
    static let colors = ["gray", "blue", "green", "amber", "orange", "pink", "purple", "teal"]

    /// One group with its chats, in the order the chats came.
    struct Section: Equatable, Identifiable {
        var group: ConversationGroup
        var sessions: [Session]
        var id: ExactText { ExactText(group.tag) }
    }

    /// The groups to draw. A saved list wins, an empty one too: no groups. While none was ever saved, All chats' filter
    /// entries stand in, in their order: exactly the hub's first `limit` when it takes group edits (`conditional`), so
    /// what is shown is what an edit is checked against; from an older hub trimmed, each once, and only drawn.
    static func groups(saved: [ConversationGroup]?, filters: [String]?, conditional: Bool) -> [ConversationGroup] {
        if let saved { return saved }
        var out: [ConversationGroup] = []
        for raw in filters ?? [] {
            let tag = conditional ? raw : raw.trimmingCharacters(in: .whitespacesAndNewlines)
            if !conditional && (tag.isEmpty || out.contains { ExactText($0.tag) == ExactText(tag) }) { continue }
            out.append(ConversationGroup(tag: tag, color: nextColor(out)))
            if conditional && out.count == limit { break }
        }
        return out
    }

    /// The color a new group takes: the first one no group has, from blue on and gray last (the hub's `nextColor`).
    static func nextColor(_ groups: [ConversationGroup]) -> String {
        let taken = Set(groups.map(\.color))
        for i in colors.indices {
            let color = colors[(i + 1) % colors.count]
            if !taken.contains(color) { return color }
        }
        return colors[(groups.count + 1) % colors.count]
    }

    /// The first group in `groups` whose tag `tags` carries (byte-for-byte, matching `convtags.GroupOf`), or nil.
    static func groupOf(_ tags: [String]?, in groups: [ConversationGroup]) -> String? {
        guard let tags, !tags.isEmpty, !groups.isEmpty else { return nil }
        let carried = Set(tags.map(ExactText.init))
        return groups.first { carried.contains(ExactText($0.tag)) }?.tag
    }

    /// `tags` after moving a conversation into `group` (empty string removes every group tag, keeping non-group tags
    /// in order; mirrors `convtags.Moved` and Web `movedTags`).
    static func movedTags(_ tags: [String]?, groups: [ConversationGroup], to group: String) -> [String] {
        let groupTags = Set(groups.map { ExactText($0.tag) })
        let target = ExactText(group)
        var out = (tags ?? []).filter { tag in
            let exact = ExactText(tag)
            return (!group.isEmpty && exact == target) || !groupTags.contains(exact)
        }
        if !group.isEmpty && !out.contains(where: { ExactText($0) == target }) {
            out.append(group)
        }
        return out
    }

    /// Validates a new group name before sending `PUT /api/v1/assistant/conversations/{id}/group` (`convtags.NormalizeGroups`).
    enum ValidationError: Equatable, LocalizedError {
        case empty
        case tooLong
        case tooMany
        case duplicate
        case tooManyTags

        var errorDescription: String? {
            switch self {
            case .empty:
                return String(localized: "Enter a group name. [Conversation Groups]")
            case .tooLong:
                return String(localized: "A group name can be at most \(ConversationGroups.nameLimit) characters. [Conversation Groups]")
            case .tooMany:
                return String(localized: "You can keep at most \(ConversationGroups.limit) groups. [Conversation Groups]")
            case .duplicate:
                return String(localized: "There is already a group with that name. [Conversation Groups]")
            case .tooManyTags:
                return String(localized: "A conversation can carry at most \(ConversationGroups.tagsLimit) tags. [Conversation Groups]")
            }
        }
    }

    static func validateNewGroup(
        name raw: String,
        existing: [ConversationGroup],
        chatTags: [String]? = nil
    ) -> Result<String, ValidationError> {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return .failure(.empty) }
        guard trimmed.unicodeScalars.count <= nameLimit else { return .failure(.tooLong) }
        if existing.contains(where: { ExactText($0.tag) == ExactText(trimmed) }) { return .failure(.duplicate) }
        guard existing.count < limit else { return .failure(.tooMany) }
        if movedTags(chatTags, groups: existing, to: trimmed).count > tagsLimit { return .failure(.tooManyTags) }
        return .success(trimmed)
    }

    /// Whether `session` belongs to a custom sidebar group in `groups` (unarchived, non-deleted, carrying a group tag).
    /// Loose non-group filter tags do not grant group membership or delete protection (#45539).
    static func isGrouped(_ session: Session, in groups: [ConversationGroup]) -> Bool {
        session.archived != true && session.deleted != true && groupOf(session.tags, in: groups) != nil
    }

    /// `sessions` parted into the groups, every group in its place even with no chat, and the chats in none of them.
    /// Both keep the order the chats came in: the owner's, or the newest first.
    static func split(_ sessions: [Session], into groups: [ConversationGroup]) -> (sections: [Section], ungrouped: [Session]) {
        guard !groups.isEmpty else { return ([], sessions) }
        var place: [ExactText: Int] = [:]
        for (i, group) in groups.enumerated() where place[ExactText(group.tag)] == nil { place[ExactText(group.tag)] = i }
        var sections = groups.map { Section(group: $0, sessions: []) }
        var ungrouped: [Session] = []
        for session in sessions {
            if let first = session.tags?.compactMap({ place[ExactText($0)] }).min() {
                sections[first].sessions.append(session)
            } else {
                ungrouped.append(session)
            }
        }
        return (sections, ungrouped)
    }
}

nonisolated extension APIClient.AssistantState {
    /// The groups the sidebar draws for this assistant (`ConversationGroups.groups`).
    var sidebarGroups: [ConversationGroup] {
        ConversationGroups.groups(saved: conversationGroups, filters: conversationTagFilters,
                                  conditional: conversationGroupsConditional)
    }
}

/// A phone history command must still refer to the same editable conversation after a menu
/// or the name prompt has closed. The ordinary sidebar and All Chats keep their original target.
@MainActor struct ConversationGroupRequest {
    let current: @MainActor () -> Session?

    func move(to group: String, in model: AppModel) {
        Task { @MainActor in
            guard let session = current() else { return }
            _ = await model.moveConversationToGroup(session, group: group)
        }
    }
}

/// Sidebar conversation group context-menu actions (`New group…`, `Move to group ›`, `Remove from group`) (#45539).
/// Supports direct transitions from Pinned, another custom group, or Recent without requiring an intermediate unpin.
struct ConversationGroupMenuItems: View {
    @Environment(AppModel.self) private var model
    let session: Session
    var tasks: AssistantTaskChats = .none
    var historyRequest: ConversationGroupRequest? = nil
    var onNewGroup: (ConversationGroupRequest) -> Void

    nonisolated struct MenuState: Equatable, Sendable {
        var canCreate: Bool
        var groups: [ConversationGroup]
        var currentGroup: String?

        var showsMoveToGroup: Bool { !groups.isEmpty }
        var showsRemoveFromGroup: Bool { currentGroup != nil }
        var isEmpty: Bool { !canCreate && !showsMoveToGroup && !showsRemoveFromGroup }
    }

    nonisolated static func menuState(
        canEdit: Bool,
        groups: [ConversationGroup],
        currentGroup: String?
    ) -> MenuState {
        guard canEdit else { return MenuState(canCreate: false, groups: [], currentGroup: nil) }
        return MenuState(
            canCreate: groups.count < ConversationGroups.limit,
            groups: groups,
            currentGroup: currentGroup
        )
    }

    private var request: ConversationGroupRequest {
        if let historyRequest { return historyRequest }
        return ConversationGroupRequest { [session] in session }
    }

    private func confirm(_ group: String) {
        request.move(to: group, in: model)
    }

    private func expand() {
        let action = request
        guard action.current() != nil else { return }
        onNewGroup(action)
    }

    var body: some View {
        let canEdit = model.canEditConversationGroup(session, tasks: tasks)
        let groups = model.sidebarConversationGroups
        let currentGroup = model.sidebarGroupTag(for: session)
        let state = Self.menuState(canEdit: canEdit, groups: groups, currentGroup: currentGroup)
        let disabled = model.isConversationGroupWritePending || model.isConversationPinPending(session.sessionID)
        if !state.isEmpty {
            if state.canCreate {
                Button {
                    expand()
                } label: {
                    Label("New Group… [Conversation Groups]", systemImage: Theme.Icon.newGroup)
                }
                .disabled(disabled)
                .accessibilityIdentifier("conversation-menu-new-group")
            }
            if state.showsMoveToGroup {
                Menu {
                    ForEach(state.groups, id: \.tag) { group in
                        let inGroup = state.currentGroup.map { ExactText($0) == ExactText(group.tag) } ?? false
                        Button {
                            guard !inGroup else { return }
                            confirm(group.tag)
                        } label: {
                            if inGroup {
                                Label(group.tag, systemImage: Theme.Icon.done)
                            } else {
                                Text(group.tag)
                            }
                        }
                        .disabled(disabled || inGroup)
                        .accessibilityIdentifier("conversation-menu-move-group-\(group.tag)")
                    }
                } label: {
                    Label("Move to Group", systemImage: Theme.Icon.folder)
                }
                .disabled(disabled)
                .accessibilityIdentifier("conversation-menu-move-to-group")
            }
            if state.showsRemoveFromGroup {
                Button {
                    confirm("")
                } label: {
                    Label("Remove from Group", systemImage: Theme.Icon.deleteGroup)
                }
                .disabled(disabled)
                .accessibilityIdentifier("conversation-menu-remove-from-group")
            }
        }
    }
}

/// Alert prompting for a new sidebar conversation group name and moving `target` into it atomically (#45539).
struct NewConversationGroupAlert: ViewModifier {
    @Environment(AppModel.self) private var model
    @Binding var target: ConversationGroupRequest?
    @State private var name = ""

    private var presented: Binding<Bool> {
        Binding(
            get: { target != nil },
            set: { if !$0 { dismiss() } }
        )
    }

    private func dismiss() {
        target = nil
        name = ""
    }

    private func confirm() {
        guard let request = target else { return }
        let chosen = name
        dismiss()
        request.move(to: chosen, in: model)
    }

    func body(content: Content) -> some View {
        content.alert(String(localized: "New Group"), isPresented: presented) {
            TextField(String(localized: "Group name"), text: $name)
            Button(String(localized: "Cancel"), role: .cancel) {
                dismiss()
            }
            Button(String(localized: "Create")) {
                confirm()
            }
            .disabled(name.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
        }
    }
}

extension View {
    func newConversationGroupAlert(_ target: Binding<ConversationGroupRequest?>) -> some View {
        modifier(NewConversationGroupAlert(target: target))
    }
}
