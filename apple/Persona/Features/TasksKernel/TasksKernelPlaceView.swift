#if os(iOS)
import PersonaWire
import PersonalTodos
import SwiftUI
import TasksKernel

/// Top-level entry surface for Tasks and Personal To-dos on iOS (`tasks-kernel` GA, #31885).
/// Negotiates Core Tasks (`tasks_contracts_v1` / `tasks_write_routes_v1`) and Personal To-dos (`module.personal-todos`)
/// via `TasksDiscovery`:
/// - Uses Core Tasks directly on any selected Manager advertising `tasks_contracts_v1`.
/// - Exposes Personal To-dos when `module.personal-todos` is enabled on the selected Manager, collapsing single-home
///   to Core Tasks when off (except explicit calendar setup requests).
/// - Shows read-only upgrade guidance on older Hubs lacking `tasks_contracts_v1` and strictly forbids blind writes
///   while capabilities are unknown (no fallback to the retired legacy writable To-dos shell).
/// - Rebuilds transport and stores when Hub, credentials, or manager scope changes, and releases them on leave.
/// - Opens with the personal list this phone kept (`PersonalTodosKept`), to look at only until the assistant confirms the
///   module, for exactly the Hub, credentials and assistant shown.
struct TasksKernelPlaceView: View {
    var body: some View {
        TasksKernelScopeReader { TasksKernelPlacePage(snapshot: $0) }
    }
}

struct TasksKernelPlacePage: View {
    /// Whose page this is, worked out in the pass that draws it: the list and the calendar drawn are this one's in the very
    /// frame it changes.
    let snapshot: HostScopeSnapshot?
    @State var session = TasksKernelSession()
    @State private var showCreateCore = false
    @State private var showCreatePersonal = false
    @State private var pushedCoreTask: CoreTaskDetailRoute? = nil
    @State private var pushedPersonalTodo: PersonalTodoDetailRoute? = nil
    @State private var visitToken = 0
    @State private var visited = false
    /// Which split side navigation or a deep link asked for (`TodosSplit`).
    @State private var requested = TodosSurfaceRequest.shared

    private var personal: PersonalTodosStore? { snapshot.flatMap { session.personal(for: $0.scopeKey) } }
    /// What the session found out is about the scope shown.
    private var settled: Bool { snapshot != nil && session.scopeKey == snapshot?.scopeKey && session.discoveryLoaded }
    private var writable: Bool { snapshot.map { session.canWritePersonal(in: $0.scopeKey) } ?? false }
    /// The assistant is known and has Tasks, or there is a personal list to look at until it is.
    private var showsWorkspace: Bool {
        settled && session.state == .active || effectiveSurface == .personal && personal?.list.value != nil
    }

    private var effectiveSurface: TasksKernelSurface {
        guard settled else { return requested.surface == .personal && personal != nil ? .personal : .core }
        return TasksKernelRouting.resolveSurface(
            requested: requested.surface,
            allowsPersonalSetup: requested.allowsPersonalSetup,
            coreAccess: session.coreAccess,
            hasPersonalStore: personal != nil && (writable || requested.surface == .personal)
        )
    }

    private var navigationTitleText: String {
        effectiveSurface == .personal
            ? String(localized: "Personal To-dos [Tasks Kernel]")
            : String(localized: "Tasks [Tasks Kernel]")
    }

    var body: some View {
        Group {
            if showsWorkspace {
                kernelWorkspace
            } else if !settled {
                discoveringView
            } else {
                switch session.state {
                case .active:
                    EmptyView() // `showsWorkspace`
                case .assistantOffline:
                    offlineView
                case .upgradeRequired:
                    upgradeRequiredView
                case .capabilityUnknown:
                    capabilityUnknownView
                }
            }
        }
        .task(id: "\(snapshot?.reloadToken ?? "none")|\(visitToken)") {
            guard snapshot != nil else { return }
            await activate()
            #if DEBUG
            applyDebugLaunchTarget()
            #endif
        }
        .onChange(of: effectiveSurface) { _, side in Task { await session.shows(side) } }
        .onChange(of: requested.surface) { _, side in Task { await session.shows(side) } } // also while neither can be drawn
        .onTabVisibility(
            appear: {
                session.kept?.warm()
                if visited, !session.discoveryLoaded { visitToken &+= 1 } // the first visit's task starts by itself
                visited = true
            },
            disappear: {
                // Keep stores alive while a detail view is pushed on top of this stack;
                // release the stores when truly leaving the page (P9, P11). The next visit opens with the bounded copy
                // `PersonalTodosKept` holds.
                guard pushedCoreTask == nil && pushedPersonalTodo == nil else { return }
                Task { await session.teardown() }
            }
        )
    }

    private var discoveringView: some View {
        VStack(spacing: Theme.Space.m) {
            RowProgress()
            Text("Checking task capabilities… [Tasks Kernel]")
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .themedGroupedPage()
        .detailTitle(String(localized: "Tasks [Tasks Kernel]"))
        .navigationBarTitleDisplayMode(.inline)
    }

    private var kernelWorkspace: some View {
        VStack(spacing: Theme.Space.flush) {
            if effectiveSurface == .personal, let personalStore = personal {
                PersonalTodosView(
                    store: personalStore,
                    session: session,
                    writable: writable,
                    openDetail: { itemID in
                        pushedPersonalTodo = PersonalTodoDetailRoute(itemID: itemID)
                    },
                    showCoreTask: { address in
                        openDelegatedCoreTask(address)
                    },
                    showCreate: $showCreatePersonal
                )
            } else if effectiveSurface == .personal, requested.allowsPersonalSetup, session.coreAccess.canRead {
                // Explicit calendar link while Personal To-dos is off: offer module setup (#24893).
                PersonalTodosStartingView(moduleSwitch: session.personalModuleSwitch(), onUp: { visitToken &+= 1 })
            } else if let coreStore = session.coreStore {
                CoreTasksListView(
                    store: coreStore,
                    session: session,
                    openDetail: { address in
                        pushedCoreTask = CoreTaskDetailRoute(address: address)
                    },
                    showCreate: $showCreateCore
                )
            } else {
                upgradeRequiredContent
            }
        }
        .themedGroupedPage()
        .detailTitle(navigationTitleText)
        .navigationBarTitleDisplayMode(.inline)
        .pageToolbar {
            if effectiveSurface == .personal, personal != nil {
                ToolbarItem(placement: .primaryAction) {
                    Button {
                        Haptics.tap()
                        showCreatePersonal = true
                    } label: {
                        ThemedIcon(Theme.Icon.add)
                    }
                    .disabled(!writable)
                    .accessibilityLabel(String(localized: "New Personal To-Do [Tasks Kernel]"))
                    .accessibilityIdentifier("tasksKernel.personal.toolbar.add")
                }
            } else if effectiveSurface == .core, session.canWriteCore {
                ToolbarItem(placement: .primaryAction) {
                    Button {
                        Haptics.tap()
                        showCreateCore = true
                    } label: {
                        ThemedIcon(Theme.Icon.add)
                    }
                    .accessibilityLabel(String(localized: "New Task [Tasks Kernel]"))
                    .accessibilityIdentifier("tasksKernel.core.toolbar.add")
                }
            }
        }
        .navigationDestination(item: $pushedCoreTask) { route in
            CoreTaskDetailView(address: route.address, session: session)
        }
        .navigationDestination(item: $pushedPersonalTodo) { route in
            if let personalStore = personal {
                PersonalTodoDetailView(itemID: route.itemID, store: personalStore, session: session, mayWrite: { [scope = snapshot?.scopeKey] in
                    scope.map { session.canWritePersonal(in: $0) } ?? false
                })
                .id(ObjectIdentifier(personalStore)) // another store has to read it again: the server's other address, another account
            }
        }
        // Push any requested to-do detail once discovery settles and its owning surface is ready.
        .task(id: detailReadiness) { pushRequestedDetail() }
        .accessibilityIdentifier("tasksKernel.workspace")
    }

    private var offlineView: some View {
        ScrollView {
            EmptyStateView(
                symbol: Theme.Icon.offline,
                title: String(localized: "Assistant Offline [Tasks Kernel]"),
                message: String(localized: "Reconnect this assistant to view and update tasks. [Tasks Kernel]"),
                action: (title: String(localized: "Retry [Tasks Kernel]"), run: retryActivation),
                tint: Theme.caution
            )
            .padding(Theme.Space.xl)
        }
        .themedGroupedPage()
        .detailTitle(String(localized: "Tasks [Tasks Kernel]"))
        .navigationBarTitleDisplayMode(.inline)
        .accessibilityIdentifier("tasksKernel.core.offline")
    }

    private var upgradeRequiredView: some View {
        upgradeRequiredContent
            .detailTitle(String(localized: "Tasks [Tasks Kernel]"))
            .navigationBarTitleDisplayMode(.inline)
    }

    private var upgradeRequiredContent: some View {
        ScrollView {
            EmptyStateView(
                symbol: Theme.Icon.info,
                title: String(localized: "Update Needed for Tasks [Tasks Kernel]"),
                message: String(localized: "This assistant runs an older version that doesn't support Tasks yet. Update the assistant to view and manage tasks here. [Tasks Kernel]"),
                action: (title: String(localized: "Retry [Tasks Kernel]"), run: retryActivation)
            )
            .padding(Theme.Space.xl)
        }
        .themedGroupedPage()
        .accessibilityIdentifier("tasksKernel.core.upgradeRequired")
    }

    private var capabilityUnknownView: some View {
        ScrollView {
            EmptyStateView(
                symbol: Theme.Icon.info,
                title: String(localized: "Checking Assistant Capabilities [Tasks Kernel]"),
                message: String(localized: "Task capabilities for this assistant couldn't be confirmed yet. Editing stays disabled until the assistant responds. [Tasks Kernel]"),
                action: (title: String(localized: "Retry [Tasks Kernel]"), run: retryActivation)
            )
            .padding(Theme.Space.xl)
        }
        .themedGroupedPage()
        .detailTitle(String(localized: "Tasks [Tasks Kernel]"))
        .navigationBarTitleDisplayMode(.inline)
        .accessibilityIdentifier("tasksKernel.core.capabilityUnknown")
    }

    private func retryActivation() {
        guard snapshot != nil else {
            visitToken &+= 1
            return
        }
        Task { await activate() }
    }

    private func activate() async {
        guard let snapshot else { return }
        configureLiveSession()
        await session.activate(
            scopeKey: snapshot.scopeKey,
            helloFeatures: snapshot.helloFeatures,
            managerDisplayNames: snapshot.managerNames,
            fallbackManagerID: snapshot.fallbackManagerID,
            first: requested.surface
        )
    }

    private var detailReadiness: TasksKernelRouting.DetailRoute? {
        guard settled, session.state == .active else { return nil }
        return TasksKernelRouting.detailRoute(
            for: requested, manager: session.resolvedManager,
            hasCoreStore: session.coreStore != nil, hasPersonalStore: session.personalStore != nil
        )
    }

    /// A to-do a link, the widget or Overview asked for (`TodosSurfaceRequest.detail`): pushed on its side from the
    /// workspace itself (its destinations are there), once the side can show it — Tasks once the place knows its
    /// assistant, Personal To-dos once its module is up. Taken only once pushed.
    private func pushRequestedDetail() {
        guard let route = detailReadiness else { return }
        switch route {
        case .core(let task): pushedCoreTask = task
        case .personal(let todo): pushedPersonalTodo = todo
        }
        requested.detail = nil
    }

    private func openDelegatedCoreTask(_ address: TaskAddress) {
        pushedCoreTask = CoreTaskDetailRoute(address: address)
    }

    private func configureLiveSession() {
        guard !session.isConfigured else { return }
        session.configure(.init(
            makeTransport: { _ in
                guard let api = AppModel.shared.api else { return nil }
                return TasksKernelTransportAdapter.make(api: api)
            },
            toast: { AppModel.shared.toast = $0 }
        ))
    }

    #if DEBUG
    private func applyDebugLaunchTarget() {
        let defaults = UserDefaults.standard
        if defaults.bool(forKey: "openPersonalTodos") {
            requested.surface = .personal
            requested.allowsPersonalSetup = defaults.bool(forKey: "openPersonalTodosSetup")
        }
        if let raw = defaults.string(forKey: "openCoreTask"), !raw.isEmpty {
            let parts = raw.split(separator: ":", maxSplits: 1).map(String.init)
            if parts.count == 2 {
                pushedCoreTask = CoreTaskDetailRoute(address: TaskAddress(manager: TaskManagerID(parts[0]), id: TaskID(parts[1])))
            } else if let manager = session.resolvedManager {
                pushedCoreTask = CoreTaskDetailRoute(address: TaskAddress(manager: manager, id: TaskID(raw)))
            }
        }
    }
    #endif
}

/// Narrow value snapshot of host connection, manager scope, hello features, and settings revision.
nonisolated struct HostScopeSnapshot: Equatable, Sendable {
    let scopeKey: TasksKernelScopeKey
    let helloFeatures: Set<String>
    let managerNames: [TaskManagerID: String]
    let fallbackManagerID: TaskManagerID?
    let todosSplit: Bool
    let hasPersonalTodos: Bool
    let settingsRevision: Int
    let rosterSignature: String

    var reloadToken: String {
        "\(scopeKey.group)|\(scopeKey.hubURL)|\(scopeKey.tokenFingerprint)|\(scopeKey.scope)|\(helloFeatures.sorted().joined(separator: ","))|\(settingsRevision)|\(rosterSignature)|\(todosSplit)|\(hasPersonalTodos)"
    }
}

/// Reads the few `AppModel` properties that say whose page this is, so that the page observes none of them (P5).
private struct TasksKernelScopeReader<Page: View>: View {
    @Environment(AppModel.self) private var app
    @ViewBuilder let page: (HostScopeSnapshot?) -> Page

    private var snapshot: HostScopeSnapshot? {
        guard let hub = app.hub else { return nil }
        let roster = app.managerRoster
        let scope: TaskScope
        if let roster, roster.isMulti {
            scope = .manager(TaskManagerID(roster.owner(app.assistantManagerID)))
        } else if let current = app.currentAssistant?.id, !current.isEmpty {
            scope = .manager(TaskManagerID(current))
        } else {
            scope = .all
        }

        var names: [TaskManagerID: String] = [:]
        var signatureParts: [String] = []
        if let roster {
            for m in roster.installed {
                names[TaskManagerID(m.id)] = m.name
                signatureParts.append("\(m.id):\(m.online ? 1 : 0):\(m.isDefault ? 1 : 0)")
            }
        }
        let fallbackManager = (app.currentAssistant?.id ?? roster?.defaultID).map { TaskManagerID($0) }
        let features = app.hubFeatures
        return HostScopeSnapshot(
            scopeKey: TasksKernelScopeKey(group: hub.group, config: hub.config, scope: scope),
            helloFeatures: features,
            managerNames: names,
            fallbackManagerID: fallbackManager,
            todosSplit: TodosSplit.isOn(in: app),
            hasPersonalTodos: TodosSplit.hasPersonalTodos(in: app),
            settingsRevision: app.assistantSettingsRevision,
            rosterSignature: signatureParts.joined(separator: ";")
        )
    }

    var body: some View { page(snapshot) }
}
#endif
