import SwiftUI

/// Fullscreen HTML payload hosted above a chat's lazy list (`HTMLFullscreenPresenter`) so streaming rebuilds
/// (`listBuild += 1`) and lazy row eviction cannot tear down an open reply page or assistant HTML card cover.
struct HTMLFullscreenItem: Identifiable {
    struct ReplyPage: Equatable {
        var title: String
        var html: String
    }

    struct AssistantCard {
        var title: String?
        var html: String
        var version: Int64
        var answered: Bool
        var bridgeEnabled: Bool
        var isStreaming: Bool
        var onReply: (String) async -> Bool
        var onOpen: (URL) -> Void
        var onConfirmedRequest: ((HTMLCardRequest, Int64) async -> Bool)?

        func hasSameContent(as other: Self) -> Bool {
            title == other.title
                && html == other.html
                && version == other.version
                && answered == other.answered
                && bridgeEnabled == other.bridgeEnabled
                && isStreaming == other.isStreaming
        }

        func perform(_ request: HTMLCardRequest, version: Int64) async -> Bool {
            if let onConfirmedRequest { return await onConfirmedRequest(request, version) }
            switch request {
            case .open(let url):
                onOpen(url)
                return true
            case .reply(let text):
                return await onReply(text)
            }
        }
    }

    enum Kind {
        case replyPage(ReplyPage)
        case assistantCard(AssistantCard)
    }

    let id: String
    var kind: Kind

    static func replyPage(id: String, title: String, html: String) -> Self {
        Self(id: id, kind: .replyPage(ReplyPage(title: title, html: html)))
    }

    static func assistantCard(id: String, payload: AssistantCard) -> Self {
        Self(id: id, kind: .assistantCard(payload))
    }

    func hasSameContent(as other: Self) -> Bool {
        guard id == other.id else { return false }
        switch (kind, other.kind) {
        case (.replyPage(let a), .replyPage(let b)): return a == b
        case (.assistantCard(let a), .assistantCard(let b)): return a.hasSameContent(as: b)
        default: return false
        }
    }
}

/// Pure state for an open fullscreen HTML cover: in-place WebKit process recovery (`onUnavailable` -> Retry) and
/// bridge confirmation gating (`receive` -> `claimApproval` / `decline`).
nonisolated struct HTMLFullscreenSessionState: Equatable, Sendable {
    private(set) var unavailable = false
    private(set) var reloadAttempt = 0
    private(set) var actions = HTMLCardActions()
    private(set) var pendingVersion: Int64?

    mutating func markUnavailable() {
        unavailable = true
        actions.dismiss()
        pendingVersion = nil
    }

    mutating func retry() {
        unavailable = false
        actions.restart()
        reloadAttempt += 1
    }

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

    mutating func complete(_ request: HTMLCardRequest, success: Bool) {
        actions.complete(request, success: success)
    }

    mutating func decline() {
        actions.decline()
        pendingVersion = nil
    }

    mutating func dismissPending() {
        actions.dismiss()
        pendingVersion = nil
    }
}

/// Holds the active fullscreen HTML page or card at the `ChatView` page level (same pattern as `CardTerminalPresenter`,
/// #38698). Stored as a single reference so `ChatView`'s value stack frame stays lean (`MainPagesStackTests`).
@MainActor @Observable final class HTMLFullscreenPresenter {
    /// Currently presented fullscreen page or card; nil when closed.
    var shown: HTMLFullscreenItem? {
        didSet {
            let nextID = shown?.id
            if activeID != nextID { activeID = nextID }
        }
    }

    /// Only the active item's ID, so live payload updates (`updateIfShowing`) do not re-evaluate inline rows
    /// observing `isShowing(_:)`.
    private(set) var activeID: String?

    func open(_ item: HTMLFullscreenItem) { shown = item }

    /// Updates an already-open card's live payload (e.g., streaming HTML or answered state) in place without dismissing.
    func updateIfShowing(_ item: HTMLFullscreenItem) {
        guard let current = shown, current.id == item.id, !current.hasSameContent(as: item) else { return }
        shown = item
    }

    func close() { shown = nil }

    func close(id: String) {
        guard shown?.id == id else { return }
        shown = nil
    }

    func isShowing(_ id: String) -> Bool { activeID == id }
}

extension EnvironmentValues {
    /// Page-level host for fullscreen HTML pages (`ReplyPageCard`) and cards (`AssistantHTMLCard`).
    /// Nil outside hosted chat pages: cards fall back to a local `.fullScreenCover(item:)`.
    @Entry var htmlFullscreenPresenter: HTMLFullscreenPresenter? = nil
}

extension View {
    /// Hosts fullscreen covers for `ReplyPageCard` and `AssistantHTMLCard` above lazy list rebuilds.
    func htmlFullscreenHost(_ presenter: HTMLFullscreenPresenter) -> some View {
        modifier(HTMLFullscreenHost(presenter: presenter))
    }
}

private struct HTMLFullscreenHost: ViewModifier {
    @Bindable var presenter: HTMLFullscreenPresenter

    func body(content: Content) -> some View {
        content
            .environment(\.htmlFullscreenPresenter, presenter)
            .fullScreenCover(item: $presenter.shown) { item in
                HTMLFullscreenCover(item: presenter.shown ?? item) { presenter.close() }
            }
    }
}

struct HTMLFullscreenCover: View {
    let item: HTMLFullscreenItem
    var onClose: () -> Void

    var body: some View {
        switch item.kind {
        case .replyPage(let page):
            ReplyPageFullscreenView(title: page.title, html: page.html, onClose: onClose).id(item.id)
        case .assistantCard(let card):
            AssistantCardFullscreenView(card: card, onClose: onClose).id(item.id)
        }
    }
}

private struct FullscreenUnavailableView: View {
    let retryID: String
    var onRetry: () -> Void

    var body: some View {
        VStack(spacing: Theme.Space.m) {
            Text(String(localized: "This page couldn't be loaded."))
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
            Button(action: onRetry) {
                Label("Retry [Components b8784c]", systemImage: Theme.Icon.retry).lineLimit(1)
            }
            .themedButton()
            .accessibilityIdentifier(retryID)
        }
        .padding(Theme.Space.l)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}

private struct ReplyPageFullscreenView: View {
    let title: String
    let html: String
    var onClose: () -> Void

    @Environment(\.colorScheme) private var scheme
    @State private var session = HTMLFullscreenSessionState()

    private struct WebViewIdentity: Hashable { var scheme: ColorScheme; var attempt: Int }

    var body: some View {
        NavigationStack {
            Group {
                if session.unavailable {
                    FullscreenUnavailableView(retryID: "reply-page-retry") { session.retry() }
                } else {
                    SandboxedHTMLView(
                        html: html,
                        themeTokens: HTMLThemeTokens.current(for: scheme),
                        displayMode: .fullscreen,
                        standards: true,
                        onRequest: { _ in },
                        onUnavailable: { session.markUnavailable() }
                    )
                    .id(WebViewIdentity(scheme: scheme, attempt: session.reloadAttempt))
                    .padding(.horizontal, Theme.Space.l)
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .background(EditorialV35.card) // the page's own surface, to the edges
            .ignoresSafeArea(edges: .bottom)
            .navigationTitle(title)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { SheetClose(id: "reply-page-close") { onClose() } }
        }
    }
}

private struct AssistantCardFullscreenView: View {
    let card: HTMLFullscreenItem.AssistantCard
    var onClose: () -> Void

    @Environment(\.colorScheme) private var scheme
    @State private var session = HTMLFullscreenSessionState()

    private struct WebViewIdentity: Hashable { var version: Int64; var attempt: Int }

    private var alertTitle: String {
        switch session.actions.pending {
        case .open: String(localized: "The Card Wants to Open a Link")
        default: String(localized: "The Card Wants to Reply for You")
        }
    }

    private func confirmTitle(_ r: HTMLCardRequest) -> String {
        if case .open = r { return String(localized: "Open") }
        return String(localized: "Send")
    }

    private func accept(_ r: HTMLCardRequest, version: Int64) async {
        let ok = await card.perform(r, version: version)
        session.complete(r, success: ok)
    }

    var body: some View {
        NavigationStack {
            Group {
                if session.unavailable {
                    FullscreenUnavailableView(retryID: "html-card-retry") { session.retry() }
                } else {
                    SandboxedHTMLView(
                        html: card.html,
                        themeTokens: HTMLThemeTokens.current(for: scheme),
                        displayMode: .fullscreen,
                        isStreaming: card.isStreaming,
                        onRequest: { request in
                            session.receive(request, bridgeEnabled: card.bridgeEnabled, answered: card.answered, version: card.version)
                        },
                        onDisplayMode: { requested in
                            if requested.iosPresentationMode != .fullscreen { onClose() }
                        },
                        onUnavailable: { session.markUnavailable() }
                    )
                    .id(WebViewIdentity(version: card.version, attempt: session.reloadAttempt))
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                    .ignoresSafeArea(edges: .bottom)
                }
            }
            .navigationTitle(card.title ?? "")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { SheetClose(id: "html-card-fullscreen-close") { onClose() } }
        }
        .accessibilityIdentifier("html-card-fullscreen")
        .onDisappear { session.dismissPending() }
        .onChange(of: card.answered) { _, answered in if answered { session.dismissPending() } }
        .onChange(of: card.html) { _, _ in session.dismissPending() }
        .onChange(of: card.version) { _, _ in session.dismissPending() }
        // Alert dismissal writes its binding before running the selected action. Consent/cancellation
        // is owned by the explicit buttons (and cover lifecycle), never by that presentation write.
        .alert(alertTitle, isPresented: Binding(get: { session.actions.pending != nil }, set: { _ in }), presenting: session.actions.pending) { request in
            Button(confirmTitle(request)) {
                guard let expectedVersion = session.claimApproval(for: request, currentVersion: card.version, answered: card.answered) else { return }
                Task { await accept(request, version: expectedVersion) }
            }
            Button("Cancel", role: .cancel) { session.decline() }
        } message: { request in
            switch request {
            case .reply(let text): Text(text)
            case .open(let url): Text(url.absoluteString)
            }
        }
    }
}
