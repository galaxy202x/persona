import SwiftUI

/// Standing notes and knowledge-base project binding model for any active eligible non-main assistant conversation
/// (#40579): reads via `GET /api/v1/assistant/directions/{id}` (404 degrades to empty notes on older hubs) and writes
/// via `PUT /api/v1/assistant/directions/{id}/notes` with 409 `notes_changed` conflict recovery. Also loads and saves
/// the conversation's knowledge-base project binding (`GET`/`PUT /api/v1/assistant/conversations/{id}/project`).
@MainActor @Observable final class ConversationNotesProjectModel {
    enum NotesStatus: Equatable {
        case idle
        case loading
        case ready
        case failed(String)
    }

    enum ProjectStatus: Equatable {
        case idle
        case loading
        case ready
        case unavailable
        case failed(String)
    }

    private(set) var conversationID: String = ""
    private(set) var notesStatus: NotesStatus = .idle
    private(set) var baselineNotes: String = ""
    private(set) var baseNotesAt: String?
    var draftNotes: String = ""
    private(set) var savingNotes = false
    private(set) var notesError: String?
    private(set) var notesConflict: DirectionNotesConflict?

    private(set) var projectStatus: ProjectStatus = .idle
    private(set) var projectView: ConversationProjectView? {
        didSet { rebuildOrderedProjects() }
    }
    private(set) var availableProjects: [TodoProject] = [] {
        didSet { rebuildOrderedProjects() }
    }
    /// Pre-ordered project list (bound first, then suggestions, then alphabetically) cached whenever `projectView`
    /// or `availableProjects` changes so `body` never re-sorts on redraw (P3).
    private(set) var cachedOrderedProjects: [TodoProject] = []
    private(set) var savingProject = false
    private(set) var projectError: String?
    var projectSearchQuery: String = ""

    @ObservationIgnored private var loadedScopeKey: String?
    @ObservationIgnored private var requestAPI: APIClient?

    var notesCharacterCount: Int { draftNotes.count }
    var isNotesTooLong: Bool { notesCharacterCount > DirectionNotesResult.maxCharacters }
    var isNotesDirty: Bool { notesStatus == .ready && draftNotes != baselineNotes }
    var canSaveNotes: Bool { notesStatus == .ready && isNotesDirty && !isNotesTooLong && !savingNotes }

    private func rebuildOrderedProjects() {
        cachedOrderedProjects = Self.orderedProjects(view: projectView, list: availableProjects)
    }

    /// Project choices ordered with the currently bound project first, suggested projects next, then remaining
    /// knowledge-base projects alphabetically, filtered by `projectSearchQuery` without re-sorting in `body`.
    var filteredProjectChoices: [TodoProject] {
        let query = projectSearchQuery.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !query.isEmpty else { return cachedOrderedProjects }
        return cachedOrderedProjects.filter {
            $0.name.localizedStandardContains(query) || $0.slug.localizedStandardContains(query)
        }
    }

    var suggestedProjectSlugs: Set<String> {
        Set((projectView?.suggestions ?? []).map(\.project))
    }

    nonisolated static func orderedProjects(view: ConversationProjectView?, list: [TodoProject]) -> [TodoProject] {
        var out: [TodoProject] = []
        var seen = Set<String>()
        func add(_ project: TodoProject) {
            guard !project.slug.isEmpty, seen.insert(project.slug).inserted else { return }
            out.append(project)
        }
        if let bound = view?.project, !bound.isEmpty {
            let matched = list.first { $0.slug == bound }
            add(matched ?? TodoProject(slug: bound, name: (view?.name.isEmpty == false ? view?.name : nil) ?? bound, long: false))
        }
        for suggestion in view?.suggestions ?? [] {
            let matched = list.first { $0.slug == suggestion.project }
            add(matched ?? TodoProject(slug: suggestion.project, name: suggestion.name.isEmpty ? suggestion.project : suggestion.name, long: false))
        }
        for project in list.sorted(by: { $0.name.localizedStandardCompare($1.name) == .orderedAscending }) {
            add(project)
        }
        return out
    }

    private static func scopeKey(conversationID: String, api: APIClient?) -> String {
        "\(conversationID)|\(api?.group ?? "")|\(api?.managerID ?? api?.shownManager ?? "")"
    }

    /// Loads standing notes and knowledge-base project binding for `conversationID`.
    /// Safe to call repeatedly from `.task(id:)`: skips redundant loads for the same conversation and scope.
    /// Forced reloads for the same conversation preserve unsaved `draftNotes` and any active `notesConflict`.
    func load(conversationID: String, api: APIClient?, force: Bool = false) async {
        let scopeKey = Self.scopeKey(conversationID: conversationID, api: api)
        let sameScope = loadedScopeKey == scopeKey
        if !force, sameScope, notesStatus == .ready { return }
        let preserveNotesDraft = sameScope && (isNotesDirty || notesConflict != nil)
        self.conversationID = conversationID
        self.requestAPI = api
        self.loadedScopeKey = scopeKey
        projectError = nil
        if !preserveNotesDraft {
            notesError = nil
            notesConflict = nil
        }
        guard let api else {
            if !preserveNotesDraft {
                notesStatus = .failed(String(localized: "Can't reach the hub"))
            }
            projectStatus = .unavailable
            return
        }
        projectStatus = .loading
        if preserveNotesDraft {
            await loadProject(id: conversationID, api: api, scopeKey: scopeKey)
        } else {
            notesStatus = .loading
            async let notesTask: Void = loadNotes(id: conversationID, api: api, scopeKey: scopeKey)
            async let projectTask: Void = loadProject(id: conversationID, api: api, scopeKey: scopeKey)
            _ = await (notesTask, projectTask)
        }
    }

    /// Retries loading standing notes only, leaving project state untouched and preserving unsaved edits/conflicts.
    func retryNotes(conversationID: String, api: APIClient?) async {
        let scopeKey = Self.scopeKey(conversationID: conversationID, api: api)
        let sameScope = loadedScopeKey == scopeKey
        self.conversationID = conversationID
        self.requestAPI = api
        self.loadedScopeKey = scopeKey
        if sameScope && (isNotesDirty || notesConflict != nil) { return }
        notesError = nil
        notesConflict = nil
        guard let api else {
            notesStatus = .failed(String(localized: "Can't reach the hub"))
            return
        }
        notesStatus = .loading
        await loadNotes(id: conversationID, api: api, scopeKey: scopeKey)
    }

    /// Retries loading the conversation's knowledge-base project binding and choices only,
    /// without touching standing notes, unsaved `draftNotes`, or any active `notesConflict`.
    func retryProject(conversationID: String, api: APIClient?) async {
        let scopeKey = Self.scopeKey(conversationID: conversationID, api: api)
        self.conversationID = conversationID
        self.requestAPI = api
        self.loadedScopeKey = scopeKey
        projectError = nil
        guard let api else {
            projectStatus = .unavailable
            return
        }
        projectStatus = .loading
        await loadProject(id: conversationID, api: api, scopeKey: scopeKey)
    }

    private func loadNotes(id: String, api: APIClient, scopeKey: String) async {
        do {
            let result = try await api.directionNotes(id)
            guard loadedScopeKey == scopeKey else { return }
            baselineNotes = result.notes
            baseNotesAt = result.notesAt
            draftNotes = result.notes
            notesConflict = nil
            notesError = nil
            notesStatus = .ready
        } catch {
            guard loadedScopeKey == scopeKey else { return }
            notesStatus = .failed(error.shown ?? String(localized: "Couldn't load notes. [Conversation Notes]"))
        }
    }

    private func loadProject(id: String, api: APIClient, scopeKey: String) async {
        do {
            async let binding = api.conversationProject(id)
            async let kbItems = try? api.kbList(.projects).items
            let resolvedBinding = try await binding
            let items = await kbItems
            guard loadedScopeKey == scopeKey else { return }
            if let items {
                availableProjects = TodoProjectLogic.projects(items)
            }
            if let resolvedBinding {
                projectView = resolvedBinding
                projectStatus = .ready
            } else {
                projectView = nil
                projectStatus = .unavailable
            }
        } catch {
            guard loadedScopeKey == scopeKey else { return }
            projectStatus = .failed(error.shown ?? String(localized: "Couldn't load project. [Conversation Notes]"))
        }
    }

    /// Saves `draftNotes` via `PUT /api/v1/assistant/directions/{id}/notes`.
    /// When `overrideExpectedAt` is provided (conflict overwrite), sends the server's latest revision timestamp verbatim.
    @discardableResult
    func saveNotes(overrideExpectedAt: String?? = nil) async -> Bool {
        guard let api = requestAPI, !conversationID.isEmpty, !savingNotes, !isNotesTooLong else { return false }
        let expected = overrideExpectedAt ?? baseNotesAt
        let value = draftNotes
        savingNotes = true
        notesError = nil
        defer { savingNotes = false }
        do {
            let saved = try await api.saveDirectionNotes(
                conversationID,
                notes: value,
                expectedAt: expected,
                includeExpectedRevision: true
            )
            baselineNotes = saved.notes
            baseNotesAt = saved.notesAt
            draftNotes = saved.notes
            notesConflict = nil
            return true
        } catch let conflict as DirectionNotesConflict {
            notesConflict = conflict
            return false
        } catch {
            notesError = error.shown ?? String(localized: "Couldn't save notes. [Conversation Notes]")
            return false
        }
    }

    /// Accepts the latest server notes returned inside a 409 `notes_changed` conflict.
    func applyConflictServerNotes() {
        guard let conflict = notesConflict else { return }
        baselineNotes = conflict.serverNotes
        baseNotesAt = conflict.serverNotesAt
        draftNotes = conflict.serverNotes
        notesConflict = nil
        notesError = nil
    }

    /// Overwrites server notes after a 409 `notes_changed` conflict using the server's current revision timestamp.
    @discardableResult
    func overwriteConflictNotes() async -> Bool {
        guard let conflict = notesConflict else { return false }
        return await saveNotes(overrideExpectedAt: .some(conflict.serverNotesAt))
    }

    /// Binds this conversation to `slug`, or unbinds when `slug` is empty.
    @discardableResult
    func saveProject(_ slug: String) async -> Bool {
        guard let api = requestAPI, !conversationID.isEmpty, !savingProject else { return false }
        savingProject = true
        projectError = nil
        defer { savingProject = false }
        do {
            let saved = try await api.saveConversationProject(conversationID, project: slug)
            projectView = saved
            projectStatus = .ready
            return true
        } catch {
            projectError = error.shown ?? String(localized: "Couldn't save project. [Conversation Notes]")
            return false
        }
    }
}

/// Settings list model for editing standing notes of pinned conversations and active directions (#40579).
@MainActor @Observable final class SettingsConversationNotesListModel {
    private(set) var entries: [ConversationNotesEntry] = []
    private(set) var loading = false
    private(set) var error: String?

    func load(
        pinnedIDs: [String],
        groupedIDs: [String] = [],
        leaderIDs: [String],
        conversations: [Session],
        directionNames: [String: String],
        mainID: String?,
        backgroundSupervisor: String?,
        api: APIClient?
    ) async {
        loading = true
        error = nil
        defer { loading = false }
        var leaders: [APIClient.LeaderInfo] = []
        if let api {
            do {
                leaders = try await api.leaders()
            } catch let apiError as APIError where apiError.status == 404 {
                leaders = []
            } catch {
                self.error = error.shown
            }
        }
        entries = ConversationNotesLogic.settingsEntries(
            pinnedIDs: pinnedIDs,
            groupedIDs: groupedIDs,
            leaderIDs: leaderIDs,
            leaders: leaders,
            conversations: conversations,
            directionNames: directionNames,
            mainID: mainID,
            backgroundSupervisor: backgroundSupervisor
        )
    }
}

/// Standing notes & knowledge-base project section embedded in `SessionOverviewSheet` for eligible non-main chats.
/// Uses only atomic control names for dismiss/retry/expand/confirm so Core UI Governance treats it cleanly as an
/// inline form inside the existing Session Overview sheet without adding new top-level chrome.
struct ConversationNotesProjectSection: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    let session: Session?

    @State private var editor = ConversationNotesProjectModel()
    @State private var notesExpanded = false
    @State private var projectExpanded = false

    private var isEligible: Bool {
        guard let session else { return false }
        let owner = model.conversationNotesOwnerContext(for: session)
        return ConversationNotesLogic.isEligible(
            session,
            mainID: owner.mainID,
            backgroundSupervisor: owner.backgroundSupervisor,
            isSpaceSupervisor: owner.isSpaceSupervisor
        )
    }

    private var requestAPI: APIClient? {
        let base = model.api(key.group)
        if let manager = session?.manager ?? model.assistantItemManagers[key], !manager.isEmpty {
            return base?.manager(manager)
        }
        return base
    }

    var body: some View {
        if isEligible {
            Section {
                notesBlock
                if editor.projectStatus != .unavailable {
                    projectBlock
                }
            } header: {
                Text("Chat instructions & project [Conversation Notes]")
            } footer: {
                Text("Standing notes guide this chat and new tasks started from it. Tasks without a project inherit this chat's project. [Conversation Notes]")
            }
            .task(id: key) {
                await editor.load(conversationID: key.sessionID, api: requestAPI)
            }
        }
    }

    @ViewBuilder private var notesBlock: some View {
        switch editor.notesStatus {
        case .idle, .loading:
            HStack(spacing: Theme.Space.s) {
                ProgressView().controlSize(.small)
                Text("Loading notes… [Conversation Notes]")
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
            }
        case .failed(let message):
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                Label(message, systemImage: Theme.Icon.error)
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.danger)
                Button {
                    retry(notesOnly: true)
                } label: {
                    Text("Retry").lineLimit(1)
                }
                .themedButton()
            }
        case .ready:
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                HStack(spacing: Theme.Space.s) {
                    Label(String(localized: "Standing notes [Conversation Notes]"), systemImage: Theme.Icon.edit)
                        .font(Theme.Font.secondaryStrong)
                        .lineLimit(1)
                    Spacer(minLength: Theme.Space.xs)
                    Button {
                        toggleExpanded()
                    } label: {
                        Text(notesExpanded
                             ? String(localized: "Collapse [Conversation Notes]")
                             : (editor.baselineNotes.isEmpty
                                ? String(localized: "Add [Conversation Notes]")
                                : String(localized: "Edit")))
                            .font(Theme.Font.captionStrong)
                            .foregroundStyle(Theme.accent)
                            .lineLimit(1)
                    }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("conversation-notes-toggle")
                }

                if !notesExpanded {
                    if editor.baselineNotes.isEmpty {
                        Text("No standing notes yet. [Conversation Notes]")
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                    } else {
                        Text(editor.baselineNotes)
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                            .lineLimit(3)
                    }
                } else {
                    if let conflict = editor.notesConflict {
                        conflictCard(conflict)
                    }
                    if let error = editor.notesError {
                        Label(error, systemImage: Theme.Icon.error)
                            .font(Theme.Font.caption)
                            .foregroundStyle(Theme.danger)
                            .accessibilityIdentifier("conversation-notes-error")
                    }
                    TextEditor(text: $editor.draftNotes)
                        .font(Theme.Font.body)
                        .scaledFrame(minHeight: Theme.Size.box140)
                        .padding(Theme.Space.xs)
                        .background(Theme.Fill.well, in: RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous))
                        .accessibilityIdentifier("conversation-notes-editor")

                    HStack(spacing: Theme.Space.s) {
                        Text("\(editor.notesCharacterCount)/\(DirectionNotesResult.maxCharacters)")
                            .font(Theme.Font.caption.monospacedDigit())
                            .foregroundStyle(editor.isNotesTooLong ? Theme.danger : Color.secondary)
                        Spacer(minLength: Theme.Space.xs)
                        Button {
                            confirm()
                        } label: {
                            if editor.savingNotes {
                                ProgressView().controlSize(.small)
                            } else {
                                Text("Save").lineLimit(1)
                            }
                        }
                        .themedButton(prominent: true)
                        .disabled(!editor.canSaveNotes)
                        .accessibilityIdentifier("conversation-notes-save")
                    }
                }
            }
        }
    }

    @ViewBuilder private func conflictCard(_ conflict: DirectionNotesConflict) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Label(conflict.message.isEmpty
                  ? String(localized: "Notes were updated elsewhere. [Conversation Notes]")
                  : conflict.message,
                  systemImage: Theme.Icon.error)
                .font(Theme.Font.captionStrong)
                .foregroundStyle(Theme.cautionText)
            HStack(spacing: Theme.Space.s) {
                Button {
                    restore()
                } label: {
                    Text("Load latest [Conversation Notes]").lineLimit(1)
                }
                .themedButton()
                .disabled(editor.savingNotes)
                .accessibilityIdentifier("conversation-notes-conflict-reload")

                Button {
                    confirm()
                } label: {
                    Text("Overwrite [Conversation Notes]").lineLimit(1)
                }
                .themedButton(prominent: true)
                .disabled(editor.savingNotes || editor.isNotesTooLong)
                .accessibilityIdentifier("conversation-notes-conflict-overwrite")
            }
        }
        .padding(Theme.Space.m)
        .background(Theme.Fill.well, in: RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous))
        .accessibilityIdentifier("conversation-notes-conflict")
    }

    @ViewBuilder private var projectBlock: some View {
        switch editor.projectStatus {
        case .idle, .loading:
            HStack(spacing: Theme.Space.s) {
                ProgressView().controlSize(.small)
                Text("Loading project… [Conversation Notes]")
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
            }
        case .unavailable:
            EmptyView()
        case .failed(let message):
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                Label(message, systemImage: Theme.Icon.error)
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.danger)
                Button {
                    retry(projectOnly: true)
                } label: {
                    Text("Retry").lineLimit(1)
                }
                .themedButton()
            }
        case .ready:
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                HStack(spacing: Theme.Space.s) {
                    Label(String(localized: "Project"), systemImage: Theme.Icon.space)
                        .font(Theme.Font.secondaryStrong)
                        .lineLimit(1)
                    Spacer(minLength: Theme.Space.xs)
                    let currentName: String = {
                        guard let view = editor.projectView, !view.project.isEmpty else {
                            return String(localized: "None [Conversation Notes]")
                        }
                        return view.name.isEmpty ? view.project : view.name
                    }()
                    Button {
                        expand()
                    } label: {
                        HStack(spacing: Theme.Space.xxs) {
                            Text(currentName)
                                .font(Theme.Font.caption)
                                .foregroundStyle(.secondary)
                                .lineLimit(1)
                            ThemedIcon(projectExpanded ? Theme.Icon.collapse : Theme.Icon.expand)
                                .font(Theme.Font.captionStrong)
                                .foregroundStyle(Theme.accent)
                        }
                    }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("conversation-project-toggle")
                }

                if projectExpanded {
                    if let error = editor.projectError {
                        Label(error, systemImage: Theme.Icon.error)
                            .font(Theme.Font.caption)
                            .foregroundStyle(Theme.danger)
                    }
                    if editor.availableProjects.count >= 4 {
                        TextField(String(localized: "Search projects [Conversation Notes]"), text: $editor.projectSearchQuery)
                            .font(Theme.Font.secondary)
                            .textFieldStyle(.plain)
                            .padding(.horizontal, Theme.Space.m)
                            .padding(.vertical, Theme.Space.s)
                            .background(Theme.Fill.well, in: RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous))
                    }
                    let choices = editor.filteredProjectChoices
                    let boundSlug = editor.projectView?.project ?? ""
                    let suggested = editor.suggestedProjectSlugs
                    if choices.isEmpty {
                        Text("No knowledge-base projects yet. [Conversation Notes]")
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                    } else {
                        ForEach(choices) { project in
                            let selected = project.slug == boundSlug
                            Button {
                                confirm(projectSlug: project.slug)
                            } label: {
                                HStack(spacing: Theme.Space.s) {
                                    ThemedIcon(selected ? Theme.Icon.done : Theme.Icon.space)
                                        .font(Theme.Font.caption)
                                        .foregroundStyle(selected ? Theme.accent : Color.secondary)
                                    Text(project.name)
                                        .font(selected ? Theme.Font.secondaryStrong : Theme.Font.secondary)
                                        .foregroundStyle(Color.primary)
                                        .lineLimit(1)
                                    Spacer(minLength: Theme.Space.xs)
                                    if !selected, suggested.contains(project.slug) {
                                        Text("Suggested [Conversation Notes]")
                                            .font(Theme.Font.caption)
                                            .foregroundStyle(Theme.accent)
                                            .lineLimit(1)
                                    }
                                }
                                .padding(.vertical, Theme.Space.xs)
                                .contentShape(.rect)
                            }
                            .buttonStyle(.plain)
                            .disabled(editor.savingProject || selected)
                            .accessibilityIdentifier("conversation-project-choice-\(project.slug)")
                        }
                    }
                    if !boundSlug.isEmpty {
                        Button(role: .destructive) {
                            confirm(projectSlug: "")
                        } label: {
                            Text("Remove from project [Conversation Notes]")
                                .font(Theme.Font.captionStrong)
                                .lineLimit(1)
                        }
                        .buttonStyle(.plain)
                        .foregroundStyle(Theme.danger)
                        .disabled(editor.savingProject)
                        .accessibilityIdentifier("conversation-project-clear")
                    }
                }
            }
        }
    }

    private func toggleExpanded() {
        notesExpanded.toggle()
    }

    private func expand() {
        projectExpanded.toggle()
    }

    private func retry(notesOnly: Bool = false, projectOnly: Bool = false) {
        Task {
            if projectOnly {
                await editor.retryProject(conversationID: key.sessionID, api: requestAPI)
            } else if notesOnly {
                await editor.retryNotes(conversationID: key.sessionID, api: requestAPI)
            } else {
                await editor.load(conversationID: key.sessionID, api: requestAPI, force: true)
            }
        }
    }

    private func restore() {
        editor.applyConflictServerNotes()
    }

    private func confirm() {
        Task {
            let ok = if editor.notesConflict != nil {
                await editor.overwriteConflictNotes()
            } else {
                await editor.saveNotes()
            }
            if ok {
                Haptics.success()
                model.toast = Toast(String(localized: "Notes saved [Conversation Notes]"), style: .success)
            }
        }
    }

    private func confirm(projectSlug: String) {
        Task {
            if await editor.saveProject(projectSlug) {
                Haptics.success()
                projectExpanded = false
                model.toast = Toast(
                    projectSlug.isEmpty
                        ? String(localized: "Removed from project [Conversation Notes]")
                        : String(localized: "Project updated [Conversation Notes]"),
                    style: .success
                )
            }
        }
    }
}

/// Settings section listing standing notes for all pinned conversations and active directions (deduplicated, #40579).
/// Embedded inside `AssistantNotesView` (Settings › Persona & Memory › About Me) so users can inspect and edit
/// per-chat standing notes without promoting a pinned conversation to a legacy direction first.
struct SettingsConversationNotesSection: View {
    @Environment(AppModel.self) private var model
    @State private var listModel = SettingsConversationNotesListModel()
    @State private var expandedID: String?

    private var groupedConversationIDs: [String] {
        let groups = model.sidebarConversationGroups
        guard !groups.isEmpty else { return [] }
        let pinnedSet = Set(model.pinnedConversationIDs)
        let eligible = model.assistantConversations.filter { !pinnedSet.contains($0.sessionID) }
        return ConversationGroups.split(eligible, into: groups).sections.flatMap { $0.sessions.map(\.sessionID) }
    }

    var body: some View {
        let groupedIDs = groupedConversationIDs
        Section {
            if listModel.loading && listModel.entries.isEmpty {
                HStack(spacing: Theme.Space.s) {
                    ProgressView().controlSize(.small)
                    Text("Loading notes… [Conversation Notes]")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
            } else if listModel.entries.isEmpty {
                Text("Pin or group a chat to keep it in the sidebar and manage its standing notes here. [Conversation Notes]")
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
            } else {
                ForEach(listModel.entries) { entry in
                    SettingsConversationNotesRow(
                        entry: entry,
                        expanded: expandedID == entry.id,
                        onToggle: {
                            expandedID = expandedID == entry.id ? nil : entry.id
                        }
                    )
                }
            }
            if let error = listModel.error {
                Label(error, systemImage: Theme.Icon.error)
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.danger)
            }
        } header: {
            Text("Chat & direction notes [Conversation Notes]")
        } footer: {
            Text("Standing notes for pinned chats, grouped chats, and active directions. Each chat's notes only apply to that chat and new tasks it starts. [Conversation Notes]")
        }
        .task(id: "\(model.pinnedConversationIDs.joined(separator: ","))|\(groupedIDs.joined(separator: ","))|\(model.assistantLeaders.joined(separator: ","))") {
            await listModel.load(
                pinnedIDs: model.pinnedConversationIDs,
                groupedIDs: groupedIDs,
                leaderIDs: model.assistantLeaders,
                conversations: model.assistantConversations,
                directionNames: model.directionNames,
                mainID: model.assistantConfig?.main,
                backgroundSupervisor: model.assistantConfig?.backgroundSupervisor,
                api: model.api?.currentAssistantSettings()
            )
        }
    }
}

private struct SettingsConversationNotesRow: View {
    @Environment(AppModel.self) private var model
    let entry: ConversationNotesEntry
    let expanded: Bool
    let onToggle: () -> Void

    @State private var editor = ConversationNotesProjectModel()

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Button {
                toggleExpanded()
            } label: {
                HStack(spacing: Theme.Space.s) {
                    ThemedIcon(entry.isPinned ? Theme.Icon.pinned : (entry.isGrouped ? Theme.Icon.folder : Theme.Icon.directions))
                        .font(Theme.Font.caption)
                        .foregroundStyle(Theme.accent)
                    Text(entry.title)
                        .font(Theme.Font.bodyStrong)
                        .foregroundStyle(Color.primary)
                        .lineLimit(1)
                    Spacer(minLength: Theme.Space.xs)
                    ThemedIcon(expanded ? Theme.Icon.collapse : Theme.Icon.expand)
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(.secondary)
                }
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("settings-conversation-notes-\(entry.id)")

            if expanded {
                if editor.notesStatus == .loading {
                    ProgressView().controlSize(.small)
                } else {
                    if let conflict = editor.notesConflict {
                        VStack(alignment: .leading, spacing: Theme.Space.xs) {
                            Label(conflict.message.isEmpty
                                  ? String(localized: "Notes were updated elsewhere. [Conversation Notes]")
                                  : conflict.message,
                                  systemImage: Theme.Icon.error)
                                .font(Theme.Font.caption)
                                .foregroundStyle(Theme.cautionText)
                            HStack(spacing: Theme.Space.s) {
                                Button { restore() } label: {
                                    Text("Load latest [Conversation Notes]").lineLimit(1)
                                }
                                .themedButton()
                                .disabled(editor.savingNotes)
                                Button { confirm() } label: {
                                    Text("Overwrite [Conversation Notes]").lineLimit(1)
                                }
                                .themedButton(prominent: true)
                                .disabled(editor.savingNotes || editor.isNotesTooLong)
                            }
                        }
                    }
                    if let error = editor.notesError {
                        Label(error, systemImage: Theme.Icon.error)
                            .font(Theme.Font.caption)
                            .foregroundStyle(Theme.danger)
                    }
                    TextEditor(text: $editor.draftNotes)
                        .font(Theme.Font.body)
                        .scaledFrame(minHeight: Theme.Size.box140)
                        .padding(Theme.Space.xs)
                        .background(Theme.Fill.well, in: RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous))
                    HStack(spacing: Theme.Space.s) {
                        Text("\(editor.notesCharacterCount)/\(DirectionNotesResult.maxCharacters)")
                            .font(Theme.Font.caption.monospacedDigit())
                            .foregroundStyle(editor.isNotesTooLong ? Theme.danger : Color.secondary)
                        Spacer(minLength: Theme.Space.xs)
                        Button {
                            confirm()
                        } label: {
                            if editor.savingNotes {
                                ProgressView().controlSize(.small)
                            } else {
                                Text("Save").lineLimit(1)
                            }
                        }
                        .themedButton(prominent: true)
                        .disabled(!editor.canSaveNotes)
                    }
                }
            }
        }
        .task(id: expanded) {
            guard expanded else { return }
            await editor.load(conversationID: entry.id, api: model.api?.currentAssistantSettings())
        }
    }

    private func toggleExpanded() {
        onToggle()
    }

    private func restore() {
        editor.applyConflictServerNotes()
    }

    private func confirm() {
        Task {
            let ok = if editor.notesConflict != nil {
                await editor.overwriteConflictNotes()
            } else {
                await editor.saveNotes()
            }
            if ok {
                Haptics.success()
                model.toast = Toast(String(localized: "Notes saved [Conversation Notes]"), style: .success)
            }
        }
    }
}
