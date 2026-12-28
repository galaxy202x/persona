#if os(iOS)
import PersonaModuleAPI
import PersonaWire
import SwiftUI
import TasksKernel

/// Navigation route value for opening a Core Task directly by `(manager, id)`.
nonisolated struct CoreTaskDetailRoute: Hashable, Identifiable, Sendable {
    let address: TaskAddress

    var id: String { "\(address.manager.rawValue)::\(address.id.rawValue)" }
}

/// Independent cold-read Core Task detail view addressed by `TaskAddress(manager:id:)`.
/// Supports edit (with manager `/tasks/revision` snapshot), delete, mark seen, quiet toggle, and timeline cold read.
struct CoreTaskDetailView: View {
    let address: TaskAddress
    let session: TasksKernelSession

    @Environment(\.dismiss) private var dismiss
    @Environment(AppModel.self) private var model
    @Environment(\.inDuoSplitDetail) private var inSplitDetail
    @Environment(\.dismissDuoSplitDetail) private var dismissSplitDetail
    @Environment(\.horizontalSizeClass) private var horizontalSizeClass
    /// Its decisions, the to-dos page's own (`TodoDecisionsSection`): a task and its to-do share the ledger and the id.
    @State private var decisions = TodoDecisionsModel()
    @State private var showEdit = false
    @State private var showDeleteConfirm = false
    @State private var actionError: String? = nil
    @State private var editSeed: CoreTaskEditSeed? = nil
    @State private var preparingEdit = false
    /// 「交给 Agent」: the to-dos page's sheet (`TodoHandoffSheet`), on the to-do with the task's id (#24893).
    @State private var showHandOff = false
    /// A task this one waits for or blocks, opened from Blocked by / Blocks (#26743); a pull request's link; Add Blocker.
    @State private var openedTask: CoreTaskDetailRoute? = nil
    @State private var openedLink: LinkTarget? = nil
    @State private var showAddBlocker = false
    @State private var showLinkAgent = false
    @State private var renamingTitle = false
    @State private var renameDraft = ""
    @State private var unlinkingAgent: CoreTaskDetail.Agent? = nil
    /// The page as it was when another task was opened from it: shown again while it is read anew on the way back (the
    /// store holds one task's page, the other one's while it is open).
    @State private var leftWith: CoreTaskDetail? = nil

    private var canWrite: Bool {
        session.canWriteCoreTask(at: address)
    }

    private var layout: SecondaryLayout<TaskDetailPlacement> { SecondaryLayout(model.hub) }

    private var detailState: TaskLoadState<CoreTaskDetail> {
        guard let store = session.coreStore, store.selectedTask == address else {
            return .loading(previous: leftWith)
        }
        return store.detail
    }

    var body: some View {
        let titleText = detailState.value?.task.summary.title.rawValue ?? String(localized: "Task [Tasks Kernel]")
        content
            .themedGroupedPage()
            .safeAreaPadding(.top, inSplitDetail ? Theme.Size.tapTarget + Theme.Space.s : 0)
            .overlay(alignment: .top) {
                if inSplitDetail {
                    DuoSplitFloatingActions(surfaceColor: Theme.groupedPage) {
                        splitDetailHeaderActions
                    }
                }
            }
            .duoDetailTitle(titleText, suppressed: inSplitDetail)
            .toolbar {
                if !inSplitDetail {
                    toolbarContent
                }
            }
            .task(id: address) {
                await loadAll()
                #if DEBUG
                // `-showTodoHandoff YES`: the hand-over sheet starts open, as on the to-dos page (screenshots).
                if UserDefaults.standard.bool(forKey: "showTodoHandoff"), detailState.value != nil { showHandOff = true }
                #endif
            }
            .task(id: "\(address.manager.rawValue)|\(address.id.rawValue)") {
                decisions.select(address.id.rawValue, manager: model.itemManager(address.manager.rawValue))
                await decisions.load()
            }
            .sheet(item: $editSeed) { seed in
                CoreTaskEditSheet(address: address, seed: seed, session: session)
            }
            .navigationDestination(item: $openedTask) { route in
                CoreTaskDetailView(address: route.address, session: session)
            }
            .sheet(item: $openedLink) { target in
                LinkSheet(target: target)
            }
            .sheet(isPresented: $showAddBlocker) {
                CoreTaskAddBlockerSheet(address: address, session: session, excluded: blockerExclusions)
            }
            .sheet(isPresented: $showLinkAgent) {
                let existing = Set((detailState.value?.task.agents ?? []).map(\.sessionID.rawValue))
                CoreTaskLinkAgentSheet(address: address, existingSessionIDs: existing) {
                    Task { await loadAll() }
                }
            }
            .alert(String(localized: "Rename Task"), isPresented: $renamingTitle) {
                TextField(String(localized: "Title"), text: $renameDraft)
                Button(String(localized: "Save")) {
                    let next = renameDraft.trimmingCharacters(in: .whitespacesAndNewlines)
                    if !next.isEmpty, let detail = detailState.value {
                        Task { await quickRename(detail: detail, title: next) }
                    }
                }
                Button(String(localized: "Cancel"), role: .cancel) {}
            }
            .accessibleConfirmationDialog(
                String(localized: "Unlink Agent?"),
                isPresented: Binding(get: { unlinkingAgent != nil }, set: { if !$0 { unlinkingAgent = nil } }),
                titleVisibility: .visible,
                hasCancel: true
            ) {
                if let agent = unlinkingAgent {
                    Button(String(localized: "Unlink"), role: .destructive) {
                        Task { await unlinkAgent(agent) }
                    }
                }
                Button(String(localized: "Cancel"), role: .cancel) {}
            } message: {
                Text(String(localized: "Unlinking removes this Agent from the task without deleting the conversation."))
            }
            .onAppear {
                // back from a task opened here: the store holds that one's page, so read this one's again
                guard leftWith != nil, session.coreStore?.selectedTask != address else { return }
                Task {
                    await loadAll()
                    leftWith = nil
                }
            }
            // Read again when it closes: the Agent it was handed to shows under Linked Agents.
            .sheet(isPresented: $showHandOff, onDismiss: { Task { await loadAll() } }) {
                if let row = detailState.value?.task {
                    TodoHandoffSheet(todo: TodoItem(id: address.id.rawValue, title: row.summary.title.rawValue, notes: row.notes),
                                     kind: .task)
                }
            }
            .accessibleConfirmationDialog(
                String(localized: "Delete Task [Tasks Kernel]"),
                isPresented: $showDeleteConfirm,
                titleVisibility: .visible,
                hasCancel: true
            ) {
                Button(String(localized: "Delete [Tasks Kernel]"), role: .destructive) {
                    Task { await deleteTask() }
                }
                .accessibilityIdentifier("tasksKernel.core.detail.delete.confirm")
                Button(String(localized: "Cancel [Tasks Kernel]"), role: .cancel) {}
            } message: {
                Text("Delete this task? Linked agent conversations won't be removed. [Tasks Kernel]")
            }
            .accessibilityIdentifier("tasksKernel.core.detail")
    }

    @ViewBuilder
    private var splitDetailHeaderActions: some View {
        if canWrite, let detail = detailState.value {
            if preparingEdit || session.coreWriteBusy {
                RowProgress()
                    .scaledFrame(width: Theme.Size.wellXL, height: Theme.Size.wellXL)
                    .surface(in: .circle)
            } else {
                if layout.shows(.quiet, native: .more) { quietGlassButton(detail) }
                if layout.shows(.delete, native: .more) { deleteGlassButton }
                detailActionsMenu(detail, glass: true)
            }
        }
    }

    private func quietGlassButton(_ detail: CoreTaskDetail) -> some View {
        let isQuiet = detail.task.quiet
        return DuoGlassCircleButton(
            symbol: isQuiet ? Theme.Icon.unmute : Theme.Icon.mute,
            label: isQuiet ? String(localized: "Unmute Notifications [Tasks Kernel]")
                           : String(localized: "Mute Notifications [Tasks Kernel]")
        ) {
            Task { await toggleQuiet(!isQuiet) }
        }
    }

    private var deleteGlassButton: some View {
        DuoGlassCircleButton(
            symbol: Theme.Icon.delete,
            label: String(localized: "Delete Task [Tasks Kernel]"),
            id: "tasksKernel.core.detail.menu.delete",
            tint: Theme.danger
        ) {
            showDeleteConfirm = true
        }
    }

    private func detailActionsMenu(_ detail: CoreTaskDetail, glass: Bool = false) -> some View {
        Menu {
            Button {
                Task { await beginEdit(detail) }
            } label: {
                Label(String(localized: "Edit [Tasks Kernel]"), systemImage: Theme.Icon.edit)
            }
            .accessibilityIdentifier("tasksKernel.core.detail.menu.edit")

            if horizontalSizeClass == .regular {
                Button {
                    renameDraft = detail.task.summary.title.rawValue
                    renamingTitle = true
                } label: {
                    Label(String(localized: "Rename Title…"), systemImage: Theme.Icon.compose)
                }
                .accessibilityIdentifier("tasksKernel.core.detail.menu.rename")

                Button {
                    showLinkAgent = true
                } label: {
                    Label(String(localized: "Link Existing Agent…"), systemImage: Theme.Icon.link)
                }
                .accessibilityIdentifier("tasksKernel.core.detail.menu.linkAgent")
            }

            let isSeen = detail.task.seenAt != nil
            Button {
                Task { await toggleSeen(!isSeen) }
            } label: {
                Label(
                    isSeen
                        ? String(localized: "Mark Unseen [Tasks Kernel]")
                        : String(localized: "Mark Seen [Tasks Kernel]"),
                    systemImage: Theme.Icon.seen
                )
            }
            .accessibilityIdentifier("tasksKernel.core.detail.menu.seen")

            if !TasksKernelFormat.isTerminal(detail.task.summary.phase) {
                Button {
                    showAddBlocker = true
                } label: {
                    Label(String(localized: "Add Blocker [Task Blockers]"), systemImage: Theme.Icon.add)
                }
                .accessibilityIdentifier("tasksKernel.core.detail.menu.addBlocker")
            }

            if layout.shows(.quiet, at: .more, native: .more) { quietButton(detail) }
            if layout.choice(.handoff) == .more, offersHandOff(detail) {
                Button { showHandOff = true } label: {
                    Label("Hand to Agent [To-do Page Button]", systemImage: Theme.Icon.handToAI)
                }
            }
            if layout.shows(.delete, at: .more, native: .more) {
                Divider()
                deleteButton
            }
        } label: {
            if glass {
                DuoGlassCircleLabel(symbol: Theme.Icon.more)
            } else {
                ThemedIcon(Theme.Icon.moreMenu)
            }
        }
        .accessibilityLabel(String(localized: "Task Actions [Tasks Kernel]"))
        .accessibilityIdentifier("tasksKernel.core.detail.menu")
    }

    @ToolbarContentBuilder
    private var toolbarContent: some ToolbarContent {
        if canWrite, let detail = detailState.value {
            if !preparingEdit && !session.coreWriteBusy {
                ToolbarItemGroup(placement: .primaryAction) {
                    if layout.shows(.quiet, native: .more) { quietButton(detail) }
                    if layout.shows(.delete, native: .more) { deleteButton }
                }
            }
            ToolbarItem(placement: .primaryAction) {
                if preparingEdit || session.coreWriteBusy {
                    RowProgress()
                } else {
                    detailActionsMenu(detail)
                }
            }
        }
    }

    private func quietButton(_ detail: CoreTaskDetail) -> some View {
        let isQuiet = detail.task.quiet
        return Button {
            Task { await toggleQuiet(!isQuiet) }
        } label: {
            Label(isQuiet ? String(localized: "Unmute Notifications [Tasks Kernel]")
                  : String(localized: "Mute Notifications [Tasks Kernel]"),
                  systemImage: isQuiet ? Theme.Icon.unmute : Theme.Icon.mute)
        }
        .accessibilityIdentifier("tasksKernel.core.detail.menu.quiet")
    }

    private var deleteButton: some View {
        Button(role: .destructive) { showDeleteConfirm = true } label: {
            Label("Delete Task [Tasks Kernel]", systemImage: Theme.Icon.delete)
        }
        .accessibilityIdentifier("tasksKernel.core.detail.menu.delete")
    }

    @ViewBuilder
    private var content: some View {
        switch detailState {
        case .idle, .loading(nil):
            VStack(spacing: Theme.Space.m) {
                RowProgress()
                Text("Loading task… [Tasks Kernel]")
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
        case .loading(let previous?):
            detailList(previous, loadError: nil)
        case .loaded(let detail):
            detailList(detail, loadError: nil)
        case .failed(let error, let previous):
            if let previous {
                detailList(previous, loadError: error)
            } else if (error as? TaskRequestError)?.isTaskNotFound == true {
                EmptyStateView(
                    symbol: Theme.Icon.missingFile,
                    title: String(localized: "Task Not Found [Tasks Kernel]"),
                    message: String(localized: "This task may have been deleted. [Tasks Kernel]"),
                    action: (title: String(localized: "Go Back [Tasks Kernel]"), run: { dismiss() }),
                    tint: Theme.caution
                )
                .padding(Theme.Space.xl)
                .accessibilityIdentifier("tasksKernel.core.detail.notFound")
            } else {
                EmptyStateView(
                    symbol: Theme.Icon.error,
                    title: String(localized: "Couldn't Load Task [Tasks Kernel]"),
                    message: TasksKernelFormat.errorMessage(error),
                    action: (title: String(localized: "Retry [Tasks Kernel]"), run: {
                        Task { await loadAll() }
                    }),
                    tint: Theme.caution
                )
                .padding(Theme.Space.xl)
                .accessibilityIdentifier("tasksKernel.core.detail.error")
            }
        }
    }

    private func detailList(_ detail: CoreTaskDetail, loadError: (any Error)?) -> some View {
        let row = detail.task
        let tone = TasksKernelFormat.phaseTone(row.summary.phase)
        return List {
            if let actionError {
                Section {
                    NoticeBanner(text: actionError, tone: .danger, symbol: Theme.Icon.error, dismiss: {
                        self.actionError = nil
                    })
                    .listRowInsets(EdgeInsets())
                    .listRowBackground(Color.clear)
                }
            }

            if let loadError {
                Section {
                    NoticeBanner(text: TasksKernelFormat.errorMessage(loadError), tone: .caution, symbol: Theme.Icon.error) {
                        Button(String(localized: "Retry [Tasks Kernel]")) {
                            Task { await loadAll() }
                        }
                    }
                    .listRowInsets(EdgeInsets())
                    .listRowBackground(Color.clear)
                }
            }

            Section {
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    Text(row.summary.title.rawValue)
                        .font(Theme.Font.title)
                        .foregroundStyle(.primary)
                        .padding(.trailing, inSplitDetail ? Theme.Size.tapTarget : 0)

                    HStack(spacing: Theme.Space.sm) {
                        Chip(
                            text: TasksKernelFormat.statusTitle(row.summary),
                            symbol: TasksKernelFormat.phaseSymbol(row.summary.phase),
                            look: .tone(tone)
                        )
                        if row.quiet {
                            Chip(
                                text: String(localized: "Muted [Tasks Kernel]"),
                                symbol: Theme.Icon.muted,
                                look: .neutral
                            )
                        }
                        if row.seenAt != nil {
                            Chip(
                                text: String(localized: "Seen [Tasks Kernel]"),
                                symbol: Theme.Icon.seen,
                                look: .neutral
                            )
                        }
                    }

                    if session.managerNames.count > 1 {
                        Label(session.displayName(for: row.summary.manager), systemImage: Theme.Icon.person)
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                    }

                    // a wait on other tasks is the Blocked by section's below, by title (#26743)
                    if !(row.summary.wait?.kind == .dependency && !detail.activeGates.isEmpty),
                       let waitText = TasksKernelFormat.waitSummary(row.summary.wait) {
                        Label(waitText, systemImage: Theme.Icon.time)
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                    }

                    if let stageRaw = row.stage, let stage = TodoStage(rawValue: stageRaw) {
                        TodoStageBar(stage: stage, done: TasksKernelFormat.isTerminal(row.summary.phase))
                            .padding(.top, Theme.Space.xs)
                    }

                    if canWrite {
                        quickActionsBar(detail)
                    }
                }
                .padding(.vertical, Theme.Space.xs)
                .themedRow()
            }

            if let recap = detail.recap, !recap.counts.isEmpty {
                let totalUpdates = recap.counts.values.reduce(0, +)
                Section(String(localized: "Since You Last Looked")) {
                    HStack(spacing: Theme.Space.s) {
                        ThemedIcon(Theme.Icon.info).foregroundStyle(Theme.accent)
                        Text(String(localized: "\(totalUpdates) new updates since your last visit"))
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                    }
                    .themedRow()
                }
            }

            // What it waits on you for (D1, #24893): the hub's own ask on the to-do with the task's id, answered with the
            // to-dos page's card (`AskCard`, `AskCardModel`: the same route and receipt as a task's answer)
            if let asks = TodoStore.shared.views[address.id.rawValue]?.asks, !asks.isEmpty,
               let todo = TodoStore.shared.todo(id: address.id.rawValue) {
                Section(String(localized: "Waiting on You [Tasks Kernel]")) {
                    ForEach(asks, id: \.id) { ask in
                        AskCard(ask: ask, todo: todo, model: .shared,
                                review: TodoDetailView.askRunSessionKey(ask, group: model.hub?.group ?? "").map { key in
                                    {
                                        Haptics.tap()
                                        model.open(key)
                                    }
                                },
                                identifierScope: AskCard.identifierScope(todoID: todo.id, askID: ask.id,
                                                                         isPrimary: ask.id == asks.first?.id))
                            .themedRow()
                            .accessibilityIdentifier(ask.id == asks.first?.id
                                                     ? "tasksKernel.core.detail.ask"
                                                     : "tasksKernel.core.detail.ask.\(ask.id)")
                    }
                }
            }

            dependencySections(detail)

            if !row.notes.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                Section(String(localized: "Notes [Tasks Kernel]")) {
                    Text(row.notes)
                        .font(Theme.Font.body)
                        .foregroundStyle(.primary)
                        .textSelection(.enabled)
                        .themedRow()
                }
            }

            if let externalRun = row.externalRun {
                Section(String(localized: "External Run [Tasks Kernel]")) {
                    VStack(alignment: .leading, spacing: Theme.Space.xs) {
                        HStack {
                            Text(externalRun.source.rawValue)
                                .font(Theme.Font.secondaryStrong)
                            Spacer()
                            Chip(text: externalRun.status.rawValue, look: .neutral, compact: true)
                        }
                        if let summary = externalRun.summary?.rawValue, !summary.isEmpty {
                            Text(summary)
                                .font(Theme.Font.secondary)
                                .foregroundStyle(.secondary)
                        }
                    }
                    .themedRow()
                }
            }

            if !detail.criteria.isEmpty {
                Section(String(localized: "Acceptance Criteria [Tasks Kernel]")) {
                    ForEach(Array(detail.criteria.enumerated()), id: \.offset) { _, item in
                        HStack(alignment: .top, spacing: Theme.Space.s) {
                            ThemedIcon(TasksKernelFormat.criterionSymbol(item.state))
                                .font(Theme.Font.secondary)
                                .foregroundStyle(criterionColor(item.state))
                                .padding(.top, Theme.Space.xxs)
                            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                Text(item.criterion)
                                    .font(Theme.Font.body)
                                if let evidence = item.evidence, !evidence.isEmpty {
                                    Text(evidence)
                                        .font(Theme.Font.caption)
                                        .foregroundStyle(.secondary)
                                }
                            }
                        }
                        .themedRow()
                    }
                }
            }

            // Decisions made (D1, #24893): the to-dos page's section, on the to-do with the task's id
            TodoDecisionsSection(
                todo: TodoStore.shared.todo(id: address.id.rawValue) ?? TodoItem(id: address.id.rawValue, title: row.summary.title.rawValue),
                lookup: TodosLogic.makeSessionLookup(model.sessionsNow),
                decisions: decisions
            )

            AgentCommunicationGrantsSection(
                filter: .task(todoID: address.id.rawValue),
                manager: address.manager.rawValue,
                api: model.api
            )

            if let results = detail.results, !results.isEmpty {
                Section(String(localized: "Deliverables")) {
                    ForEach(results, id: \.id) { result in
                        VStack(alignment: .leading, spacing: Theme.Space.xs) {
                            HStack(spacing: Theme.Space.s) {
                                Text(result.kind.capitalized)
                                    .font(Theme.Font.captionStrong)
                                    .foregroundStyle(Theme.accent)
                                if let state = result.state, !state.isEmpty {
                                    Chip(text: state, look: .neutral, compact: true)
                                }
                                Spacer()
                            }
                            if let text = result.text, !text.isEmpty {
                                Text(text)
                                    .font(Theme.Font.secondary)
                                    .foregroundStyle(.primary)
                                    .fixedSize(horizontal: false, vertical: true)
                            }
                            if let raw = result.url, let url = URL(string: raw) {
                                Button {
                                    openedLink = LinkTarget(url: url, manager: address.manager.rawValue)
                                } label: {
                                    Label(url.host ?? raw, systemImage: Theme.Icon.link)
                                        .font(Theme.Font.caption)
                                        .foregroundStyle(Theme.accent)
                                        .lineLimit(1)
                                }
                                .buttonStyle(.plain)
                            }
                        }
                        .themedRow()
                    }
                }
            }

            if let rawLinks = detail.links, !rawLinks.isEmpty {
                let parsedLinks = Self.extractLinks(rawLinks)
                if !parsedLinks.isEmpty {
                    Section(String(localized: "Links")) {
                        ForEach(parsedLinks) { link in
                            Button {
                                openedLink = LinkTarget(url: link.url, manager: address.manager.rawValue)
                            } label: {
                                HStack(spacing: Theme.Space.s) {
                                    ThemedIcon(Theme.Icon.link).foregroundStyle(Theme.accent)
                                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                        Text(link.title).font(Theme.Font.body).foregroundStyle(.primary).lineLimit(1)
                                        Text(link.url.absoluteString).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                                    }
                                    Spacer()
                                    ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.label).foregroundStyle(.tertiary)
                                }
                            }
                            .buttonStyle(.plain)
                            .themedRow()
                        }
                    }
                }
            }

            if let startError = row.context.startError, !startError.isEmpty {
                CoreTaskStartErrorSection(errorText: startError, canRetry: canWrite) {
                    Haptics.tap()
                    Task { await retryStart() }
                }
            }

            if let images = row.images, !images.isEmpty {
                CoreTaskImagesSection(address: address, images: images)
            }

            if let rawHandoffs = detail.handoffs, !rawHandoffs.isEmpty {
                CoreTaskHandoffsSection(items: CoreTaskHandoffItem.parse(rawHandoffs))
            }

            if !detail.rounds.isEmpty {
                CoreTaskRoundsSection(rounds: detail.rounds)
            }

            if !row.agents.isEmpty || canWrite {
                Section(String(localized: "Linked Agents [Tasks Kernel]")) {
                    ForEach(row.agents, id: \.sessionID) { agent in
                        let agentKey = SessionKey(group: model.hub?.group ?? "",
                                                  machineID: agent.machineID.rawValue,
                                                  sessionID: agent.sessionID.rawValue)
                        let live = model.sessionsNow.first { $0.key == agentKey }
                        Button {
                            Haptics.tap()
                            model.open(agentKey)
                        } label: {
                            HStack(spacing: Theme.Space.s) {
                                Circle()
                                    .fill(live?.countedState.tone.dot ?? (agent.releasedAt == nil ? Theme.accent : Theme.Hue.gray))
                                    .frame(width: Theme.Size.dot, height: Theme.Size.dot)
                                ThemedIcon(Theme.Icon.agents)
                                    .foregroundStyle(.secondary)
                                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                    Text(agent.title.isEmpty ? agent.sessionID.rawValue : agent.title)
                                        .font(Theme.Font.body)
                                        .foregroundStyle(.primary)
                                        .lineLimit(1)
                                    Text(live.map { "\($0.countedState.label) · \(TasksKernelFormat.shortDateTime(agent.linkedAt))" }
                                         ?? TasksKernelFormat.shortDateTime(agent.linkedAt))
                                        .font(Theme.Font.caption)
                                        .foregroundStyle(.secondary)
                                }
                                Spacer()
                                if agent.releasedAt != nil {
                                    Chip(text: String(localized: "Released [Tasks Kernel]"), look: .neutral, compact: true)
                                }
                                ThemedIcon(Theme.Icon.disclosure)
                                    .font(Theme.Font.label)
                                    .foregroundStyle(.tertiary)
                            }
                            .contentShape(.rect)
                        }
                        .buttonStyle(.plain)
                        .themedRow()
                        .swipeActions(edge: .trailing) {
                            if canWrite {
                                Button(role: .destructive) {
                                    unlinkingAgent = agent
                                } label: {
                                    Label(String(localized: "Unlink"), systemImage: Theme.Icon.clear)
                                }
                            }
                        }
                        .contextMenu {
                            if canWrite {
                                Button(role: .destructive) {
                                    unlinkingAgent = agent
                                } label: {
                                    Label(String(localized: "Unlink Agent"), systemImage: Theme.Icon.clear)
                                }
                            }
                        }
                        .accessibilityIdentifier("tasksKernel.core.detail.agent.\(agent.sessionID.rawValue)")
                    }
                    if canWrite {
                        Button {
                            Haptics.tap()
                            showLinkAgent = true
                        } label: {
                            Label(String(localized: "Link Existing Agent…"), systemImage: Theme.Icon.link)
                                .font(Theme.Font.secondaryStrong)
                                .foregroundStyle(Theme.accent)
                        }
                        .buttonStyle(.plain)
                        .themedRow()
                        .accessibilityIdentifier("tasksKernel.core.detail.linkAgent")
                    }
                }
            }

            timelineSection

            Section(String(localized: "Details [Tasks Kernel]")) {
                LabeledContent(String(localized: "Created [Tasks Kernel]"), value: TasksKernelFormat.shortDateTime(row.createdAt))
                    .themedRow()
                if let doneAt = row.doneAt {
                    LabeledContent(String(localized: "Completed [Tasks Kernel]"), value: TasksKernelFormat.shortDateTime(doneAt))
                        .themedRow()
                }
                if let seenAt = row.seenAt {
                    LabeledContent(String(localized: "Seen [Tasks Kernel]"), value: TasksKernelFormat.shortDateTime(seenAt))
                        .themedRow()
                }
                if let stage = row.stage, !stage.isEmpty {
                    LabeledContent(String(localized: "Stage [Tasks Kernel]"), value: stage)
                        .themedRow()
                }
            }
        }
        .themedPage()
        .refreshable { await loadAll() }
    }

    /// What the task waits for and what waits for it (#26743): drawn only when there is something to show.
    @ViewBuilder
    private func dependencySections(_ detail: CoreTaskDetail) -> some View {
        let gates: [CoreTaskDetail.Gate] = detail.activeGates
        if !gates.isEmpty {
            CoreTaskBlockedBySection(
                gates: gates,
                canWrite: canWrite,
                terminal: TasksKernelFormat.isTerminal(detail.task.summary.phase),
                busy: session.coreWriteBusy,
                onOpenTask: { open($0, leaving: detail) },
                openLink: { openedLink = LinkTarget(url: $0, manager: address.manager.rawValue) },
                markDone: { gate in Task { await finishBlocker(gate, done: true) } },
                remove: { gate in Task { await finishBlocker(gate, done: false) } },
                add: { showAddBlocker = true }
            )
        }
        if let blocks = detail.blocks, !blocks.isEmpty {
            CoreTaskBlocksSection(blocks: blocks, onOpenTask: { open($0, leaving: detail) })
        }
    }

    /// 「交给 Agent」 is offered on a task still open with no Agent working on it, the web's rule (`TaskDetailView`) and the
    /// to-dos page's: a done or cancelled one can't be handed over (the hub refuses, #1856), and a working Agent is
    /// already under Linked Agents. Where it shows, it is the main action and 「完成」 steps back.
    nonisolated static func offersHandOff(phase: CoreTaskPhase, done: Bool, hasActiveAgent: Bool) -> Bool {
        !done && phase != .done && phase != .cancelled && !hasActiveAgent
    }

    private func offersHandOff(_ detail: CoreTaskDetail) -> Bool {
        Self.offersHandOff(phase: detail.task.summary.phase, done: detail.task.doneAt != nil,
                           hasActiveAgent: detail.task.agents.contains { $0.releasedAt == nil })
    }

    private struct ParsedTaskLink: Identifiable {
        let id: String
        let title: String
        let url: URL
    }

    private static func extractLinks(_ raw: [JSONValue]) -> [ParsedTaskLink] {
        var out: [ParsedTaskLink] = []
        var seen: Set<String> = []
        for entry in raw {
            guard case .object(let dict) = entry else { continue }
            let rawURL: String? = {
                if case .string(let s) = dict["url"] { return s }
                if case .string(let s) = dict["href"] { return s }
                return nil
            }()
            guard let rawURL, let url = URL(string: rawURL), seen.insert(rawURL).inserted else { continue }
            let title: String = {
                if case .string(let s) = dict["title"], !s.isEmpty { return s }
                if case .string(let s) = dict["label"], !s.isEmpty { return s }
                return url.host ?? rawURL
            }()
            out.append(ParsedTaskLink(id: rawURL, title: title, url: url))
        }
        return out
    }

    @ViewBuilder
    private func quickActionsBar(_ detail: CoreTaskDetail) -> some View {
        let isDone = detail.task.doneAt != nil
        let handOff = layout.shows(.handoff) && offersHandOff(detail)
        let completeProminent = !isDone && !handOff
        // One row while the labels fit whole; otherwise the main action takes its own row, then each its own (long
        // languages, large text). The labels keep their full width, so a row that would cut one off doesn't fit.
        ViewThatFits(in: .horizontal) {
            HStack(spacing: Theme.Space.s) {
                if handOff { handOffButton }
                toggleDoneButton(detail, isDone: isDone, prominent: completeProminent)
                editButton(detail)
            }
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                if handOff { handOffButton }
                HStack(spacing: Theme.Space.s) {
                    toggleDoneButton(detail, isDone: isDone, prominent: completeProminent)
                    editButton(detail)
                }
            }
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                if handOff { handOffButton }
                toggleDoneButton(detail, isDone: isDone, prominent: completeProminent)
                editButton(detail)
            }
        }
        .padding(.top, Theme.Space.xs)
    }

    /// A quick action's label: the icon beside its title, as the hand-over sheet's button draws it. In this list a
    /// `Label`'s icon took the tint, invisible on the filled button.
    private func actionLabel(_ title: String, icon: String) -> some View {
        HStack(spacing: Theme.Space.xs) {
            ThemedIcon(icon).accessibilityHidden(true)
            Text(title)
        }
        .lineLimit(1)
        .fixedSize()
    }

    private var handOffButton: some View {
        Button {
            showHandOff = true
        } label: {
            actionLabel(String(localized: "Hand to Agent [To-do Page Button]"), icon: Theme.Icon.handToAI)
        }
        .themedButton(prominent: true)
        .disabled(session.coreWriteBusy)
        .accessibilityIdentifier("tasksKernel.core.detail.handToAgent")
    }

    private func toggleDoneButton(_ detail: CoreTaskDetail, isDone: Bool, prominent: Bool) -> some View {
        Button {
            Task { await toggleDone(detail, done: !isDone) }
        } label: {
            actionLabel(isDone ? String(localized: "Reopen [Tasks Kernel]") : String(localized: "Complete [Tasks Kernel]"),
                        icon: isDone ? Theme.Icon.restoreShelved : Theme.Icon.done)
        }
        .themedButton(prominent: prominent)
        .disabled(session.coreWriteBusy)
        .accessibilityIdentifier("tasksKernel.core.detail.toggleDone")
    }

    private func editButton(_ detail: CoreTaskDetail) -> some View {
        Button {
            Task { await beginEdit(detail) }
        } label: {
            actionLabel(String(localized: "Edit [Tasks Kernel]"), icon: Theme.Icon.edit)
        }
        .themedButton()
        .disabled(session.coreWriteBusy || preparingEdit)
        .accessibilityIdentifier("tasksKernel.core.detail.edit")
    }

    @ViewBuilder
    private var timelineSection: some View {
        switch session.coreTimeline {
        case .loaded(let timeline) where !timeline.events.isEmpty && timeline.id == address.id:
            Section(String(localized: "Timeline [Tasks Kernel]")) {
                ForEach(Array(timeline.events.enumerated()), id: \.offset) { _, event in
                    HStack(spacing: Theme.Space.s) {
                        ThemedIcon(TasksKernelFormat.timelineSymbol(event.kind))
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                        Text(TasksKernelFormat.timelineTitle(event.kind))
                            .font(Theme.Font.secondary)
                        Spacer()
                        Text(TasksKernelFormat.shortDateTime(event.at))
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                    }
                    .themedRow()
                }
            }
        case .loading(nil):
            Section(String(localized: "Timeline [Tasks Kernel]")) {
                HStack(spacing: Theme.Space.s) {
                    RowProgress()
                    Text("Loading timeline… [Tasks Kernel]")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
                .themedRow()
            }
        default:
            EmptyView()
        }
    }

    private func criterionColor(_ state: String) -> Color {
        switch state {
        case "met": Theme.positive
        case "not_met": Theme.danger
        default: .secondary
        }
    }

    private func loadAll() async {
        await session.openCoreDetail(address)
        await session.loadCoreTimeline(for: address)
    }

    /// This task and the ones already blocking it: Add Blocker does not offer them.
    private var blockerExclusions: Set<TaskID> {
        var ids: Set<TaskID> = [address.id]
        for gate in detailState.value?.activeGates ?? [] where gate.kind == .todoDone { ids.insert(TaskID(gate.target)) }
        return ids
    }

    /// Opens another task of this assistant's on top of this page, keeping this page's last read to come back to.
    private func open(_ id: TaskID, leaving detail: CoreTaskDetail) {
        guard id != address.id else { return }
        Haptics.tap()
        leftWith = detail
        openedTask = CoreTaskDetailRoute(address: TaskAddress(manager: address.manager, id: id))
    }

    private func finishBlocker(_ gate: CoreTaskDetail.Gate, done: Bool) async {
        actionError = nil
        do {
            try await session.finishCoreTaskBlocker(gate.id, done: done, at: address)
            Haptics.tap()
            session.showToast(Toast(
                done ? String(localized: "Marked as done [Task Blockers]") : String(localized: "Blocker removed [Task Blockers]"),
                style: .success
            ))
        } catch {
            actionError = TasksKernelFormat.errorMessage(error)
        }
    }

    private func beginEdit(_ detail: CoreTaskDetail) async {
        preparingEdit = true
        actionError = nil
        defer { preparingEdit = false }
        do {
            let revision = try await session.captureManagerRevision(for: address.manager)
            editSeed = CoreTaskEditSeed(
                title: detail.task.summary.title.rawValue,
                notes: detail.task.notes,
                done: detail.task.doneAt != nil,
                revision: revision
            )
        } catch {
            actionError = TasksKernelFormat.errorMessage(error)
        }
    }

    private func toggleDone(_ detail: CoreTaskDetail, done: Bool) async {
        actionError = nil
        do {
            let revision = try await session.captureManagerRevision(for: address.manager)
            _ = try await session.editCoreTask(CoreTaskEdit(done: done), at: address, expectedRevision: revision)
            Haptics.tap()
            session.showToast(Toast(
                done ? String(localized: "Task completed [Tasks Kernel]") : String(localized: "Task reopened [Tasks Kernel]"),
                style: .success
            ))
        } catch {
            actionError = TasksKernelFormat.errorMessage(error)
        }
    }

    private func toggleSeen(_ seen: Bool) async {
        actionError = nil
        do {
            _ = try await session.markCoreTaskSeen(seen, at: address)
            Haptics.tap()
            session.showToast(Toast(
                seen ? String(localized: "Marked seen [Tasks Kernel]") : String(localized: "Marked unseen [Tasks Kernel]"),
                style: .info
            ))
        } catch {
            actionError = TasksKernelFormat.errorMessage(error)
        }
    }

    private func toggleQuiet(_ quiet: Bool) async {
        actionError = nil
        do {
            _ = try await session.setCoreTaskQuiet(quiet, at: address)
            Haptics.tap()
            session.showToast(Toast(
                quiet ? String(localized: "Notifications muted [Tasks Kernel]") : String(localized: "Notifications unmuted [Tasks Kernel]"),
                style: .info
            ))
        } catch {
            actionError = TasksKernelFormat.errorMessage(error)
        }
    }

    private func deleteTask() async {
        actionError = nil
        do {
            let revision = try await session.captureManagerRevision(for: address.manager)
            try await session.deleteCoreTask(address, expectedRevision: revision)
            Haptics.tap()
            session.showToast(Toast(String(localized: "Task deleted [Tasks Kernel]"), style: .info))
            if inSplitDetail {
                dismissSplitDetail?()
            } else {
                dismiss()
            }
        } catch {
            actionError = TasksKernelFormat.errorMessage(error)
        }
    }

    private func retryStart() async {
        actionError = nil
        guard let api = model.api?.manager(address.manager.rawValue) else {
            showHandOff = true
            return
        }
        do {
            _ = try await api.retryTodo(address.id.rawValue, launcher: nil)
            Haptics.success()
            session.showToast(Toast(String(localized: "Retried starting task"), style: .success))
            await loadAll()
        } catch {
            Haptics.error()
            actionError = error.shown ?? error.localizedDescription
        }
    }

    private func quickRename(detail: CoreTaskDetail, title: String) async {
        actionError = nil
        do {
            let revision = try await session.captureManagerRevision(for: address.manager)
            _ = try await session.editCoreTask(CoreTaskEdit(title: title), at: address, expectedRevision: revision)
            Haptics.success()
            session.showToast(Toast(String(localized: "Task renamed"), style: .success))
            await loadAll()
        } catch {
            Haptics.error()
            actionError = TasksKernelFormat.errorMessage(error)
        }
    }

    private func unlinkAgent(_ agent: CoreTaskDetail.Agent) async {
        unlinkingAgent = nil
        guard let api = model.api?.manager(address.manager.rawValue) else { return }
        do {
            try await api.unlinkTodoAgent(todoID: address.id.rawValue,
                                          machineID: agent.machineID.rawValue,
                                          sessionID: agent.sessionID.rawValue)
            Haptics.success()
            session.showToast(Toast(String(localized: "Agent unlinked"), style: .success))
            await loadAll()
        } catch {
            Haptics.error()
            actionError = error.shown ?? error.localizedDescription
        }
    }
}

private struct CoreTaskEditSeed: Identifiable {
    let id = UUID()
    let title: String
    let notes: String
    let done: Bool
    let revision: TaskRevision
}

/// Edit Core Task sheet carrying the owning manager's captured `TaskRevision`.
/// On conflict or error, preserves the user's draft and offers reloading the latest revision snapshot.
private struct CoreTaskEditSheet: View {
    let address: TaskAddress
    let seed: CoreTaskEditSeed
    let session: TasksKernelSession

    @Environment(\.dismiss) private var dismiss
    @State private var title: String
    @State private var notes: String
    @State private var done: Bool
    @State private var expectedRevision: TaskRevision
    @State private var saving = false
    @State private var conflict = false
    @State private var errorMessage: String? = nil

    init(address: TaskAddress, seed: CoreTaskEditSeed, session: TasksKernelSession) {
        self.address = address
        self.seed = seed
        self.session = session
        _title = State(initialValue: seed.title)
        _notes = State(initialValue: seed.notes)
        _done = State(initialValue: seed.done)
        _expectedRevision = State(initialValue: seed.revision)
    }

    private var trimmedTitle: String {
        title.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    var body: some View {
        NavigationStack {
            Form {
                if let errorMessage {
                    Section {
                        NoticeBanner(text: errorMessage, tone: conflict ? .caution : .danger, symbol: Theme.Icon.error) {
                            if conflict {
                                Button(String(localized: "Reload Latest [Tasks Kernel]")) {
                                    Task { await refreshSnapshot() }
                                }
                                .accessibilityIdentifier("tasksKernel.core.edit.reloadSnapshot")
                            }
                        }
                        .listRowInsets(EdgeInsets())
                        .listRowBackground(Color.clear)
                        .accessibilityIdentifier("tasksKernel.core.edit.error")
                    }
                }

                Section(String(localized: "Task [Tasks Kernel]")) {
                    TextField(String(localized: "Title [Tasks Kernel]"), text: $title)
                        .font(Theme.Font.body)
                        .accessibilityIdentifier("tasksKernel.core.edit.title")
                    TextField(String(localized: "Notes [Tasks Kernel]"), text: $notes, axis: .vertical)
                        .font(Theme.Font.body)
                        .lineLimit(3...10)
                        .accessibilityIdentifier("tasksKernel.core.edit.notes")
                    Toggle(String(localized: "Completed [Tasks Kernel]"), isOn: $done)
                        .accessibilityIdentifier("tasksKernel.core.edit.done")
                }
            }
            .themedPage()
            .navigationTitle(String(localized: "Edit Task [Tasks Kernel]"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose(disabled: saving) { dismiss() }
                ToolbarItem(placement: .confirmationAction) {
                    if saving {
                        RowProgress()
                    } else {
                        Button(String(localized: "Save [Tasks Kernel]")) {
                            Task { await save() }
                        }
                        .disabled(trimmedTitle.isEmpty)
                        .accessibilityIdentifier("tasksKernel.core.edit.save")
                    }
                }
            }
        }
    }

    private func save() async {
        guard !trimmedTitle.isEmpty, !saving else { return }
        saving = true
        errorMessage = nil
        conflict = false
        do {
            let edit = CoreTaskEdit(title: trimmedTitle, notes: notes, done: done)
            _ = try await session.editCoreTask(edit, at: address, expectedRevision: expectedRevision)
            Haptics.tap()
            session.showToast(Toast(String(localized: "Task saved [Tasks Kernel]"), style: .success))
            dismiss()
        } catch {
            saving = false
            if case .revisionConflict = error as? TaskRequestError {
                conflict = true
            }
            errorMessage = TasksKernelFormat.errorMessage(error)
        }
    }

    private func refreshSnapshot() async {
        saving = true
        defer { saving = false }
        do {
            expectedRevision = try await session.captureManagerRevision(for: address.manager)
            await session.openCoreDetail(address)
            conflict = false
            errorMessage = nil
            session.showToast(Toast(String(localized: "Refreshed latest version. Tap Save to apply your changes. [Tasks Kernel]"), style: .info))
        } catch {
            errorMessage = TasksKernelFormat.errorMessage(error)
        }
    }
}
#endif
