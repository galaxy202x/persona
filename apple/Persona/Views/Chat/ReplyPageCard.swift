import PersonaWire
import SwiftUI

// An HTML page a reply shows (#41217, docs/protocol/protocol.md "Pages in a reply (`visualizations`)"): a chart, a diagram or
// a table an agent wrote as a page of its own. Its card stands where the reply has it, reads the page once its row is made
// (near the screen) and runs it in the sandbox of the assistant's HTML cards (`SandboxedHTMLView`). Nothing in it answers: of
// all a page may ask the app for, only the height it reports is taken, as on the web (`VisualizationCard`) and Android
// (`ReplyPageCard`).

/// The pages read so far and how tall each drew itself: a row the lazy list dropped comes back whole, so scrolling reads
/// nothing again and moves nothing below it. Bounded (docs/apple/performance.md, P11).
final class ReplyPages {
    static let shared = ReplyPages()
    static let heightsKept = 256

    private let pages: NSCache<NSString, NSString> = {
        let cache = NSCache<NSString, NSString>()
        cache.totalCostLimit = 8 << 20
        return cache
    }()
    private var heights: [String: CGFloat] = [:]
    private var reads: [String: Task<String, any Error>] = [:]

    func page(_ ref: String) -> String? { pages.object(forKey: ref as NSString).map { $0 as String } }

    func height(_ ref: String) -> CGFloat? { heights[ref] }

    func keep(_ height: CGFloat, for ref: String) {
        if heights[ref] == nil, heights.count >= Self.heightsKept { heights.removeAll(keepingCapacity: true) }
        heights[ref] = height
    }

    /// The page at `ref`: one read however many rows ask for it, and it goes on when the row that asked is gone.
    func read(_ ref: String, _ load: @escaping @Sendable () async throws -> String) async throws -> String {
        if let known = page(ref) { return known }
        let read: Task<String, any Error>
        if let going = reads[ref] { read = going } else {
            read = Task { try await load() }
            reads[ref] = read
        }
        defer { reads[ref] = nil }
        let html = try await read.value
        pages.setObject(html as NSString, forKey: ref as NSString, cost: html.utf8.count)
        return html
    }
}

extension AppModel {
    /// The HTML page at `ref` (`ReplyPage.ref`), from the hub of its own chat's group.
    func replyPage(_ ref: String) async throws -> String {
        let (group, place) = ImageRef.split(ref)
        guard let client = api(group) else { throw URLError(.userAuthenticationRequired) }
        return try await ReplyPages.shared.read(ref) { try await client.replyPage(ref: place) }
    }
}

struct ReplyPageCard: View, Equatable {
    let item: Item
    /// False when this page belongs to a visible text reply that carries the reply's shortcuts (#41874).
    var showsShortcuts = true
    nonisolated static func == (a: Self, b: Self) -> Bool {
        a.item.id == b.item.id && a.item.visualization == b.item.visualization && a.showsShortcuts == b.showsShortcuts
    }

    /// Why there is no page to draw. `remedy`: what the reader can do about it, in the hub's words; nil when there is nothing
    /// to say but that it failed.
    struct Failure: Equatable { var remedy: String? }

    /// On screen this long its web view is made: one that only passes while the reader scrolls never is, since making one
    /// holds the main thread (docs/lessons/ios.md).
    private static let dwell: Duration = .milliseconds(250)
    /// Off screen this long the page is torn down; back on screen it starts again from the beginning (the web's grace).
    private static let grace: Duration = .seconds(1)
    /// Once it runs this long, the page has the height it says it has, or the most when it never says. Counted from when it
    /// is in its web view: that view's process can take seconds to start, and the card would be a tall empty box meanwhile.
    private static let settling: Duration = .seconds(1)
    /// A page that is not in its web view by then may never be: what the view has is shown.
    private static let patience: Duration = .seconds(20)

    @Environment(AppModel.self) private var model
    @Environment(\.scenePhase) private var phase
    @Environment(\.tabIsActive) private var tabActive
    @Environment(\.colorScheme) private var scheme
    /// Drawn for Full Page (#1609) the card is its title: a web view draws nothing off screen.
    @Environment(\.fullPageExport) private var exporting
    @Environment(\.htmlFullscreenPresenter) private var fullscreenPresenter
    @State private var html: String?
    @State private var failure: Failure?
    @State private var height: CGFloat?
    /// The height the page last reported, and whether it is past settling: until then it may grow the card, not shrink it.
    @State private var reported: CGFloat?
    @State private var settled = false
    /// The page that runs, counted (the theme starts a new one); 0 while none is in the web view yet.
    @State private var started = 0
    @State private var attempt = 0
    @State private var onScreen = false
    /// On screen for `dwell`, and since then not off it for `grace`.
    @State private var near = false
    @State private var gone = false
    @State private var localFullscreen: HTMLFullscreenItem?
    @State private var owner = UUID()

    private var ref: String { item.visualization?.ref ?? "" }
    private var fullscreenID: String { Self.fullscreenID(itemID: item.id, ref: ref) }
    private var isExpanded: Bool {
        if let fullscreenPresenter { return fullscreenPresenter.isShowing(fullscreenID) }
        return localFullscreen != nil
    }
    private var page: String? { html ?? ReplyPages.shared.page(ref) }
    private var shownHeight: CGFloat? { height ?? ReplyPages.shared.height(ref) }
    private var name: String { item.pageDisplayName }
    /// The page is there to run: one place of the few pages may take is asked for (`HTMLExecutionBudget`).
    private var wanted: Bool {
        Self.shouldRunInline(
            hasPage: page != nil,
            hasFailure: failure != nil,
            near: near,
            gone: gone,
            expanded: isExpanded,
            tabActive: tabActive,
            inBackground: phase == .background,
            executionVerified: AssistantHTMLSafety.executionVerified,
            exporting: exporting
        )
    }
    private var running: Bool { wanted && HTMLExecutionBudget.shared.owners.contains(owner) }

    nonisolated static func fullscreenID(itemID: String, ref: String) -> String {
        "reply-page:\(ref.isEmpty ? itemID : ref)"
    }

    nonisolated static func shouldRunInline(
        hasPage: Bool,
        hasFailure: Bool,
        near: Bool,
        gone: Bool,
        expanded: Bool,
        tabActive: Bool,
        inBackground: Bool,
        executionVerified: Bool,
        exporting: Bool
    ) -> Bool {
        hasPage && !hasFailure && near && !gone && !expanded && tabActive && !inBackground && executionVerified && !exporting
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("ReplyPageCard")
        #endif
        card
            .contentShape(.rect)
            .messageLongPress(id: item.id) { liftPreview }
            .messageActionBar(id: item.id, text: item.pageLabel, isUser: false, date: item.ts,
                              starItem: item, showsStar: false, showsShortcuts: showsShortcuts)
            .fullScreenCover(item: $localFullscreen) { item in
                HTMLFullscreenCover(item: item) { localFullscreen = nil }
            }
    }

    private var card: some View {
        VStack(alignment: .leading, spacing: Theme.Space.flush) {
            title
            if !exporting { underTitle }
        }
        .padding(.horizontal, Theme.Space.m)
        .frame(maxWidth: .infinity, alignment: .leading)
        .editorialCard(padding: Theme.Space.flush) // the surface its page is told of as its own (`--p-surface`), so no box shows in the box
        .frame(maxWidth: item.visualization?.wide == true ? Theme.Size.replyPageWide : Theme.Size.replyPage, alignment: .leading)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("reply-page")
        .task(id: attempt) { await read() }
        .onScrollVisibilityChange(threshold: Theme.Visibility.richCardThreshold) { onScreen = $0 }
        .task(id: onScreen) {
            try? await Task.sleep(for: onScreen ? Self.dwell : Self.grace)
            if !Task.isCancelled { near = onScreen }
        }
        .onAppear { gone = false }
        .onDisappear { gone = true; HTMLExecutionBudget.shared.release(owner) }
        .onChange(of: wanted, initial: true) { _, wanted in
            if wanted { _ = HTMLExecutionBudget.shared.acquire(owner) } else { HTMLExecutionBudget.shared.release(owner) }
        }
        .onChange(of: HTMLExecutionBudget.shared.owners) { _, _ in if wanted { _ = HTMLExecutionBudget.shared.acquire(owner) } }
        .onChange(of: running) { _, running in if !running { started = 0 } }
        .task(id: running ? started : -1) {
            guard running else { return }
            try? await Task.sleep(for: started == 0 ? Self.patience : Self.settling)
            guard !Task.isCancelled else { return }
            settled = true
            take(reported ?? shownHeight ?? CGFloat(AssistantHTMLCard.maxHeight))
        }
    }

    /// Static card preview for long-press lift: avoids starting a second WebView or taking another execution slot.
    private var liftPreview: some View {
        HStack(spacing: Theme.Space.s) {
            ThemedIcon(Theme.Icon.replyPage).accessibilityHidden(true)
            Text(name)
                .lineLimit(1)
                .selectableInLift(name, as: .plain(.secondary))
            Spacer(minLength: Theme.Space.s)
        }
        .font(Theme.Font.captionStrong)
        .foregroundStyle(.secondary)
        .frame(minHeight: Theme.Size.tapTarget)
        .padding(.horizontal, Theme.Space.m)
        .frame(maxWidth: .infinity, alignment: .leading)
        .editorialCard(padding: Theme.Space.flush)
        .frame(maxWidth: item.visualization?.wide == true ? Theme.Size.replyPageWide : Theme.Size.replyPage, alignment: .leading)
    }

    /// Its name; a spinner until the page is first drawn, and while it waits for its place; and a tap away the whole screen
    /// once there is a page.
    @ViewBuilder private var title: some View {
        let draws = failure == nil && AssistantHTMLSafety.executionVerified && !exporting
        let going = draws && (page == nil || onScreen && shownHeight == nil || wanted && !running)
        if draws, page != nil {
            Button(action: expand) { titleRow(going: going, opens: true) }
                .buttonStyle(.plain)
                .accessibilityHint(Text("Full Screen"))
                .accessibilityIdentifier("reply-page-title")
        } else {
            titleRow(going: going, opens: false)
        }
    }

    private func titleRow(going: Bool, opens: Bool) -> some View {
        HStack(spacing: Theme.Space.s) {
            ThemedIcon(Theme.Icon.replyPage).accessibilityHidden(true)
            Text(name).lineLimit(1)
            Spacer(minLength: Theme.Space.s)
            if going { ProgressView().controlSize(.mini) }
            if opens { ThemedIcon(Theme.Icon.expandMessage).accessibilityHidden(true) }
        }
        .font(Theme.Font.captionStrong)
        .foregroundStyle(.secondary)
        .frame(minHeight: Theme.Size.tapTarget)
        .contentShape(.rect)
    }

    /// The page, or why there is none; nothing while it is read, so the card is its title.
    @ViewBuilder private var underTitle: some View {
        if !AssistantHTMLSafety.executionVerified {
            words(String(localized: "This page can't run on this device.")).padding(.bottom, Theme.Space.m)
        } else if let failure {
            refusal(failure).padding(.bottom, Theme.Space.m)
        } else if running || shownHeight != nil {
            drawing
        }
    }

    private func words(_ text: String) -> some View {
        Text(text).font(Theme.Font.secondary).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
    }

    private func refusal(_ failure: Failure) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            words(failure.remedy ?? String(localized: "This page couldn't be loaded."))
            Button(action: retry) { Label("Retry [Components b8784c]", systemImage: Theme.Icon.retry).lineLimit(1) }
                .themedButton()
                .accessibilityIdentifier("reply-page-retry")
        }
    }

    /// The page in the room it took last, held while it is not running. One never drawn before is laid out in a window of the
    /// most it may get, as on the web, out of sight and taking no room until it says how tall it is.
    private var drawing: some View {
        ZStack(alignment: .top) {
            if let page, running {
                sandbox(page)
                    .frame(height: shownHeight ?? CGFloat(AssistantHTMLCard.maxHeight))
                    .opacity(shownHeight == nil ? 0 : 1)
            }
        }
        .frame(maxWidth: .infinity)
        .frame(height: shownHeight ?? .zero, alignment: .top)
        .clipShape(.rect(cornerRadius: Theme.Radius.control, style: .continuous))
        .padding(.bottom, shownHeight == nil ? Theme.Space.flush : Theme.Space.m)
    }

    private func sandbox(_ page: String) -> some View {
        SandboxedHTMLView(html: page, themeTokens: HTMLThemeTokens.current(for: scheme), displayMode: .inline, standards: true,
                          onRequest: { _ in }, // it may ask to answer or to open a link: a reply's page never does either
                          onResize: { drew($0) },
                          onUnavailable: { failure = Failure() },
                          onStart: { start() })
            .id(scheme) // its script may have drawn with the other theme's colors: it starts again
    }

    private func expand() {
        guard let page else { return }
        let target = HTMLFullscreenItem.replyPage(id: fullscreenID, title: name, html: page)
        if let fullscreenPresenter {
            fullscreenPresenter.open(target)
        } else {
            localFullscreen = target
        }
    }

    private func retry() {
        failure = nil
        attempt += 1
    }

    private func read() async {
        guard !exporting, AssistantHTMLSafety.executionVerified, failure == nil, page == nil else { return }
        do {
            guard !ref.isEmpty else { throw URLError(.badURL) }
            html = try await model.replyPage(ref)
        } catch {
            failure = Failure(remedy: Self.remedy(error))
        }
    }

    /// What the reader can do about a page that can't be read: Orca, which alone has an Orca chat's pages, is not running
    /// there, or the computer can't be reached.
    nonisolated static func remedy(_ error: any Error) -> String? {
        guard let error = error as? APIError, error.fields["reason"] == "orca_away_page" || error.code == "node_unreachable" else { return nil }
        return error.userMessage ?? error.message
    }

    private func start() {
        started += 1
        settled = false
        reported = nil
    }

    private func drew(_ drawn: CGFloat) {
        reported = drawn
        if settled || drawn > (shownHeight ?? 0) { take(drawn) }
    }

    /// Whole points, and only a change that shows, so what the page is laid out in never makes it report again (P7).
    private func take(_ drawn: CGFloat) {
        let next = drawn.rounded()
        if let shownHeight, abs(shownHeight - next) < 2 { return }
        height = next
        if !ref.isEmpty { ReplyPages.shared.keep(next, for: ref) }
    }
}
