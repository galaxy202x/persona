import SwiftUI

/// Fullscreen HTML payload hosted above a chat's lazy list (`HTMLFullscreenPresenter`) so streaming rebuilds
/// (`listBuild += 1`) and lazy row eviction cannot tear down an open reply page or assistant HTML card cover.
struct HTMLFullscreenItem: Identifiable {
    struct ReplyPage: Equatable { var title: String; var html: String }

    struct AssistantCard {
        struct LiveState: Equatable {
            var title: String?
            var html: String
            var version: Int64
            var answered: Bool
            var replyConsumed: Bool
            var bridgeEnabled: Bool
            var isStreaming: Bool
        }

        var title: String?
        var html: String
        var version: Int64
        var answered: Bool
        var bridgeEnabled: Bool
        var isStreaming: Bool
        var onReply: (String) async -> Bool
        var onOpen: (URL) -> Void
        var onConfirmedRequest: ((HTMLCardRequest, Int64) async -> Bool)?
        var onCompleted: ((HTMLCardRequest, Bool) -> Void)? = nil
        var replyConsumed: Bool = false
        var liveState: (() -> LiveState?)? = nil

        var state: LiveState {
            .init(title: title, html: html, version: version, answered: answered,
                  replyConsumed: replyConsumed, bridgeEnabled: bridgeEnabled, isStreaming: isStreaming)
        }

        mutating func apply(_ live: LiveState) {
            title = live.title; html = live.html; version = live.version
            answered = live.answered; replyConsumed = live.replyConsumed
            bridgeEnabled = live.bridgeEnabled; isStreaming = live.isStreaming
        }

        func hasSameContent(as other: Self) -> Bool { state == other.state }

        func perform(_ request: HTMLCardRequest, version: Int64) async -> Bool {
            if let onConfirmedRequest { return await onConfirmedRequest(request, version) }
            switch request {
            case .open(let url): onOpen(url); return true
            case .reply(let text): return await onReply(text)
            }
        }
    }

    enum Kind { case replyPage(ReplyPage); case assistantCard(AssistantCard) }

    let id: String
    var kind: Kind

    static func replyPage(id: String, title: String, html: String) -> Self { Self(id: id, kind: .replyPage(.init(title: title, html: html))) }
    static func assistantCard(id: String, payload: AssistantCard) -> Self { Self(id: id, kind: .assistantCard(payload)) }

    func hasSameContent(as other: Self) -> Bool {
        guard id == other.id else { return false }
        switch (kind, other.kind) {
        case (.replyPage(let a), .replyPage(let b)): return a == b
        case (.assistantCard(let a), .assistantCard(let b)): return a.hasSameContent(as: b)
        default: return false
        }
    }
}

/// Pure per-cover state: in-place WebKit process recovery (`onUnavailable` -> Retry) and bridge confirmation gating.
nonisolated struct HTMLFullscreenSessionState: Equatable, Sendable {
    private(set) var unavailable = false
    private(set) var reloadAttempt = 0
    private(set) var actions = HTMLCardActions()
    private(set) var pendingVersion: Int64?

    mutating func markUnavailable() { unavailable = true; actions.dismiss(); pendingVersion = nil }
    mutating func retry() { unavailable = false; actions.restart(); reloadAttempt += 1 }
    mutating func complete(_ request: HTMLCardRequest, success: Bool) { actions.complete(request, success: success) }
    mutating func decline() { actions.decline(); pendingVersion = nil }
    mutating func dismissPending() { actions.dismiss(); pendingVersion = nil }

    mutating func receive(_ request: HTMLCardRequest, bridgeEnabled: Bool, answered: Bool, version: Int64) {
        guard !unavailable, bridgeEnabled else { return }
        actions.receive(request, answered: answered)
        if actions.pending == request, pendingVersion == nil { pendingVersion = version }
    }

    mutating func claimApproval(for request: HTMLCardRequest, currentVersion: Int64, answered: Bool) -> Int64? {
        guard let expectedVersion = pendingVersion, expectedVersion == currentVersion,
              actions.approve(request, answered: answered) else { return nil }
        pendingVersion = nil
        return expectedVersion
    }
}

/// Holds the active fullscreen HTML page or card at the `ChatView` page level (same pattern as `CardTerminalPresenter`,
/// #38698). Stored as a single reference so `ChatView`'s value stack frame stays lean (`MainPagesStackTests`).
@MainActor @Observable final class HTMLFullscreenPresenter {
    /// Currently presented fullscreen page or card; nil when closed.
    var shown: HTMLFullscreenItem? {
        didSet {
            let nextID = shown?.id
            if oldValue?.id != nextID { session = HTMLFullscreenSessionState(); sessionGeneration &+= 1 }
            if activeID != nextID { activeID = nextID }
        }
    }

    /// Only the active item's ID, so live payload updates (`updateIfShowing`) do not re-evaluate inline rows
    /// observing `isShowing(_:)`.
    private(set) var activeID: String?
    /// Active cover recovery & confirmation state, driven directly by `HTMLFullscreenCover` callbacks.
    private(set) var session = HTMLFullscreenSessionState()
    /// Card IDs whose `.reply` already succeeded, preserved across close/reopen and row rebuilds.
    private(set) var consumedIDs: Set<String> = []
    /// Monotonic counter bumped on `reset()` to fence in-flight replies across conversation switches.
    private(set) var resetGeneration: UInt64 = 0
    private var sessionGeneration: UInt64 = 0

    func open(_ item: HTMLFullscreenItem) {
        var resolved = item
        if case .assistantCard(var card) = resolved.kind {
            if let live = card.liveState?() { card.apply(live) }
            if card.replyConsumed { consumedIDs.insert(resolved.id) }
            resolved.kind = .assistantCard(card)
        }
        shown = resolved
    }

    /// Updates an already-open card's live payload (e.g., streaming HTML or answered state) in place without dismissing.
    func updateIfShowing(_ item: HTMLFullscreenItem, refreshCallbacks: Bool = false) {
        guard let current = shown, current.id == item.id else { return }
        let sameContent = current.hasSameContent(as: item)
        guard !sameContent || refreshCallbacks else { return }
        if case (.assistantCard(let old), .assistantCard(let new)) = (current.kind, item.kind) {
            if new.replyConsumed { consumedIDs.insert(item.id) }
            if !sameContent, old.html != new.html || old.version != new.version
                || (new.answered && !old.answered) || (new.replyConsumed && !old.replyConsumed) {
                session.dismissPending()
            }
        }
        shown = item
    }

    func syncLiveStateIfShowing() {
        guard let current = shown, case .assistantCard(var card) = current.kind,
              let live = card.liveState?(), live != card.state else { return }
        card.apply(live)
        updateIfShowing(.assistantCard(id: current.id, payload: card))
    }

    func close() { shown = nil }
    func close(id: String) { if shown?.id == id { shown = nil } }
    /// Clears both the active cover and consumed-reply tracking when switching to another conversation in place.
    func reset() { resetGeneration &+= 1; shown = nil; consumedIDs.removeAll() }
    func isShowing(_ id: String) -> Bool { activeID == id }
    func hasConsumedReply(_ id: String) -> Bool { consumedIDs.contains(id) }
    func markReplyConsumed(_ id: String, generation: UInt64? = nil) {
        guard generation == nil || generation == resetGeneration else { return }
        consumedIDs.insert(id)
    }
    func handleUnavailable() { if shown != nil { session.markUnavailable() } }
    func retryUnavailable() { if shown != nil { session.retry() } }
    func declinePendingRequest() { session.decline() }
    func dismissPendingRequest() { session.dismissPending() }

    func receiveRequest(_ request: HTMLCardRequest) {
        syncLiveStateIfShowing()
        guard let current = shown, case .assistantCard(let card) = current.kind else { return }
        session.receive(request, bridgeEnabled: card.bridgeEnabled,
                        answered: card.answered || card.replyConsumed || consumedIDs.contains(current.id), version: card.version)
    }

    @discardableResult
    func confirmPendingRequest(_ request: HTMLCardRequest) async -> Bool {
        syncLiveStateIfShowing()
        guard let current = shown, case .assistantCard(let card) = current.kind else { return false }
        let alreadyAnswered = card.answered || card.replyConsumed || consumedIDs.contains(current.id)
        guard let expectedVersion = session.claimApproval(for: request, currentVersion: card.version, answered: alreadyAnswered) else {
            return false
        }
        let generation = resetGeneration
        let startedSession = sessionGeneration
        let ok = await card.perform(request, version: expectedVersion)
        guard resetGeneration == generation else { return ok }
        if case .reply = request, ok { consumedIDs.insert(current.id) }
        if case .assistantCard(let latest)? = shown?.kind, shown?.id == current.id {
            if sessionGeneration == startedSession { session.complete(request, success: ok) }
            latest.onCompleted?(request, ok)
        } else {
            card.onCompleted?(request, ok)
        }
        syncLiveStateIfShowing()
        return ok
    }
}

extension EnvironmentValues {
    /// Page-level host for fullscreen HTML pages (`ReplyPageCard`) and cards (`AssistantHTMLCard`).
    /// Nil outside hosted chat pages: cards fall back to a local `.fullScreenCover(item:)`.
    @Entry var htmlFullscreenPresenter: HTMLFullscreenPresenter? = nil
}

extension View {
    /// Hosts fullscreen covers for `ReplyPageCard` and `AssistantHTMLCard` above lazy list rebuilds.
    func htmlFullscreenHost(_ presenter: HTMLFullscreenPresenter) -> some View {
        environment(\.htmlFullscreenPresenter, presenter).modifier(HTMLFullscreenHost(presenter: presenter))
    }

    /// Local `.fullScreenCover(item:)` fallback for cards rendered outside a hosted chat page.
    func htmlFullscreenFallback(_ presenter: HTMLFullscreenPresenter) -> some View {
        modifier(HTMLFullscreenHost(presenter: presenter))
    }
}

private struct HTMLFullscreenHost: ViewModifier {
    @Bindable var presenter: HTMLFullscreenPresenter

    func body(content: Content) -> some View {
        content.fullScreenCover(item: $presenter.shown) { item in
            HTMLFullscreenCover(presenter: presenter, item: presenter.shown ?? item) { presenter.close() }
        }
    }
}

struct HTMLFullscreenCover: View {
    let presenter: HTMLFullscreenPresenter
    let item: HTMLFullscreenItem
    var onClose: () -> Void

    var body: some View {
        switch item.kind {
        case .replyPage(let page):
            ReplyPageFullscreenView(presenter: presenter, title: page.title, html: page.html, onClose: onClose).id(item.id)
        case .assistantCard(let card):
            AssistantCardFullscreenView(presenter: presenter, card: card, onClose: onClose).id(item.id)
        }
    }
}

private struct FullscreenUnavailableView: View {
    let retryID: String
    var onRetry: () -> Void

    var body: some View {
        VStack(spacing: Theme.Space.m) {
            Text(String(localized: "This page couldn't be loaded."))
                .font(Theme.Font.secondary).foregroundStyle(.secondary).multilineTextAlignment(.center)
            Button(action: onRetry) { Label("Retry [Components b8784c]", systemImage: Theme.Icon.retry).lineLimit(1) }
                .themedButton().accessibilityIdentifier(retryID)
        }
        .padding(Theme.Space.l).frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}

private struct ReplyPageFullscreenView: View {
    let presenter: HTMLFullscreenPresenter
    let title: String
    let html: String
    var onClose: () -> Void

    @Environment(\.colorScheme) private var scheme

    private struct WebViewIdentity: Hashable { var scheme: ColorScheme; var attempt: Int }

    var body: some View {
        NavigationStack {
            Group {
                if presenter.session.unavailable {
                    FullscreenUnavailableView(retryID: "reply-page-retry") { presenter.retryUnavailable() }
                } else {
                    SandboxedHTMLView(
                        html: html, themeTokens: HTMLThemeTokens.current(for: scheme),
                        displayMode: .fullscreen, standards: true,
                        onRequest: { _ in }, onUnavailable: { presenter.handleUnavailable() }
                    )
                    .id(WebViewIdentity(scheme: scheme, attempt: presenter.session.reloadAttempt))
                    .padding(.horizontal, Theme.Space.l)
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .background(EditorialV35.card) // the page's own surface, to the edges
            .ignoresSafeArea(edges: .bottom)
            .navigationTitle(title).navigationBarTitleDisplayMode(.inline)
            .toolbar { SheetClose(id: "reply-page-close") { onClose() } }
        }
    }
}

private struct AssistantCardFullscreenView: View {
    let presenter: HTMLFullscreenPresenter
    let card: HTMLFullscreenItem.AssistantCard
    var onClose: () -> Void

    @Environment(\.colorScheme) private var scheme

    private struct WebViewIdentity: Hashable { var version: Int64; var attempt: Int }

    private var alertTitle: String {
        if case .open = presenter.session.actions.pending { return String(localized: "The Card Wants to Open a Link") }
        return String(localized: "The Card Wants to Reply for You")
    }

    private func confirmTitle(_ r: HTMLCardRequest) -> String {
        if case .open = r { return String(localized: "Open") }
        return String(localized: "Send")
    }

    var body: some View {
        let live = card.liveState?()
        let active = live ?? card.state
        NavigationStack {
            Group {
                if presenter.session.unavailable {
                    FullscreenUnavailableView(retryID: "html-card-retry") { presenter.retryUnavailable() }
                } else {
                    SandboxedHTMLView(
                        html: active.html, themeTokens: HTMLThemeTokens.current(for: scheme),
                        displayMode: .fullscreen, isStreaming: active.isStreaming,
                        onRequest: { presenter.receiveRequest($0) },
                        onDisplayMode: { if $0.iosPresentationMode != .fullscreen { onClose() } },
                        onUnavailable: { presenter.handleUnavailable() }
                    )
                    .id(WebViewIdentity(version: active.version, attempt: presenter.session.reloadAttempt))
                    .frame(maxWidth: .infinity, maxHeight: .infinity).ignoresSafeArea(edges: .bottom)
                }
            }
            .navigationTitle(active.title ?? "").navigationBarTitleDisplayMode(.inline)
            .toolbar { SheetClose(id: "html-card-fullscreen-close") { onClose() } }
        }
        .accessibilityIdentifier("html-card-fullscreen")
        .onChange(of: live, initial: true) { _, next in if next != nil { presenter.syncLiveStateIfShowing() } }
        .onDisappear { presenter.dismissPendingRequest() }
        // Alert dismissal writes its binding before running the selected action. Consent/cancellation
        // is owned by the explicit buttons (and cover lifecycle), never by that presentation write.
        .alert(alertTitle, isPresented: Binding(get: { presenter.session.actions.pending != nil }, set: { _ in }), presenting: presenter.session.actions.pending) { request in
            Button(confirmTitle(request)) { Task { _ = await presenter.confirmPendingRequest(request) } }
            Button("Cancel", role: .cancel) { presenter.declinePendingRequest() }
        } message: { request in
            switch request {
            case .reply(let text): Text(text)
            case .open(let url): Text(url.absoluteString)
            }
        }
    }
}
