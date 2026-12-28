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
        case (.replyPage(let a), .replyPage(let b)):
            return a == b
        case (.assistantCard(let a), .assistantCard(let b)):
            return a.hasSameContent(as: b)
        default:
            return false
        }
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

    func open(_ item: HTMLFullscreenItem) {
        shown = item
    }

    /// Updates an already-open card's live payload (e.g., streaming HTML or answered state) in place without dismissing.
    func updateIfShowing(_ item: HTMLFullscreenItem) {
        guard let current = shown, current.id == item.id, !current.hasSameContent(as: item) else { return }
        shown = item
    }

    func close() {
        shown = nil
    }

    func close(id: String) {
        guard shown?.id == id else { return }
        shown = nil
    }

    func isShowing(_ id: String) -> Bool {
        activeID == id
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
            ReplyPageFullscreenView(title: page.title, html: page.html, onClose: onClose)
                .id(item.id)
        case .assistantCard(let card):
            AssistantCardFullscreenView(card: card, onClose: onClose)
                .id(item.id)
        }
    }
}

private struct ReplyPageFullscreenView: View {
    let title: String
    let html: String
    var onClose: () -> Void

    @Environment(\.colorScheme) private var scheme
    @State private var unavailable = false
    @State private var reloadAttempt = 0

    private struct WebViewIdentity: Hashable {
        var scheme: ColorScheme
        var attempt: Int
    }

    var body: some View {
        NavigationStack {
            Group {
                if unavailable {
                    VStack(spacing: Theme.Space.m) {
                        Text(String(localized: "This page couldn't be loaded."))
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                            .multilineTextAlignment(.center)
                        Button {
                            unavailable = false
                            reloadAttempt += 1
                        } label: {
                            Label("Retry [Components b8784c]", systemImage: Theme.Icon.retry).lineLimit(1)
                        }
                        .themedButton()
                        .accessibilityIdentifier("reply-page-retry")
                    }
                    .padding(Theme.Space.l)
                } else {
                    SandboxedHTMLView(
                        html: html,
                        themeTokens: HTMLThemeTokens.current(for: scheme),
                        displayMode: .fullscreen,
                        standards: true,
                        onRequest: { _ in },
                        onUnavailable: { unavailable = true }
                    )
                    .id(WebViewIdentity(scheme: scheme, attempt: reloadAttempt))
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
    @State private var actions = HTMLCardActions()
    @State private var pendingVersion: Int64?
    @State private var unavailable = false
    @State private var reloadAttempt = 0

    private struct WebViewIdentity: Hashable {
        var version: Int64
        var attempt: Int
    }

    private var alertTitle: String {
        switch actions.pending {
        case .open: String(localized: "The Card Wants to Open a Link")
        default: String(localized: "The Card Wants to Reply for You")
        }
    }

    private func confirmTitle(_ r: HTMLCardRequest) -> String {
        if case .open = r { return String(localized: "Open") }
        return String(localized: "Send")
    }

    private func accept(_ r: HTMLCardRequest, version: Int64) async {
        if let onConfirmedRequest = card.onConfirmedRequest {
            actions.complete(r, success: await onConfirmedRequest(r, version))
            return
        }
        switch r {
        case .open(let url):
            card.onOpen(url)
            actions.complete(r, success: true)
        case .reply(let text):
            actions.complete(r, success: await card.onReply(text))
        }
    }

    var body: some View {
        NavigationStack {
            Group {
                if unavailable {
                    VStack(spacing: Theme.Space.m) {
                        Text(String(localized: "This page couldn't be loaded."))
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                            .multilineTextAlignment(.center)
                        Button {
                            unavailable = false
                            actions.restart()
                            reloadAttempt += 1
                        } label: {
                            Label("Retry [Components b8784c]", systemImage: Theme.Icon.retry).lineLimit(1)
                        }
                        .themedButton()
                        .accessibilityIdentifier("html-card-retry")
                    }
                    .padding(Theme.Space.l)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                } else {
                    SandboxedHTMLView(
                        html: card.html,
                        themeTokens: HTMLThemeTokens.current(for: scheme),
                        displayMode: .fullscreen,
                        isStreaming: card.isStreaming,
                        onRequest: { request in
                            guard card.bridgeEnabled else { return }
                            actions.receive(request, answered: card.answered)
                            if actions.pending == request, pendingVersion == nil { pendingVersion = card.version }
                        },
                        onDisplayMode: { requested in
                            if requested.iosPresentationMode != .fullscreen { onClose() }
                        },
                        onUnavailable: {
                            unavailable = true
                            actions.dismiss()
                            pendingVersion = nil
                        }
                    )
                    .id(WebViewIdentity(version: card.version, attempt: reloadAttempt))
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                    .ignoresSafeArea(edges: .bottom)
                }
            }
            .navigationTitle(card.title ?? "")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose(id: "html-card-fullscreen-close") { onClose() }
            }
        }
        .accessibilityIdentifier("html-card-fullscreen")
        .onChange(of: card.answered) { _, answered in if answered { actions.dismiss() } }
        .onChange(of: card.html) { _, _ in actions.dismiss(); pendingVersion = nil }
        .onChange(of: card.version) { _, _ in actions.dismiss(); pendingVersion = nil }
        .alert(alertTitle, isPresented: Binding(get: { actions.pending != nil }, set: { if !$0 { actions.decline() } }), presenting: actions.pending) { request in
            Button(confirmTitle(request)) {
                guard let expectedVersion = pendingVersion, expectedVersion == card.version,
                      actions.approve(request, answered: card.answered) else { return }
                pendingVersion = nil
                Task { await accept(request, version: expectedVersion) }
            }
            Button("Cancel", role: .cancel) { actions.decline() }
        } message: { request in
            switch request {
            case .reply(let text): Text(text)
            case .open(let url): Text(url.absoluteString)
            }
        }
    }
}
