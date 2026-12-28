import SwiftUI
import MarkdownUI

/// A relay or automated update in the existing single conversation. Only the first row of a source run names it;
/// no avatars, participant lists, or group-chat chrome. iOS and macOS use exactly the same provenance component.
struct SourceMessage: View, Equatable {
    var item: Item
    var source: MessageSource
    var showsSource = true
    /// A scheduled task's or a follow-up's prompt stays hidden: only its one-line notice shows (`ChatLines.hidesPrompt`).
    var hidesPrompt = false
    /// A visible background source on the main timeline starts as its heading, with its contents on demand.
    var compactLabel: String? = nil
    /// The lifted copy: open, with all of its words there to select.
    var whole = false
    /// That copy's text of a message the page cut, when the row has read it.
    private var known: String?
    @State private var open = false
    @State private var loadedText: (key: String, text: String)?
    private var renderKey: String { RowMemo.renderKey(memoScope, item) }
    private var fullText: String? { known ?? liftWhole ?? (loadedText?.key == renderKey ? loadedText?.text : nil) }
    @State private var loadError: String?
    @Environment(\.loadFullText) private var loadFullText
    @Environment(\.liftWhole) private var liftWhole
    @Environment(\.rowMemoScope) private var memoScope
    @Environment(\.chatPin) private var pin
    @Environment(MessageMenu.self) private var menu: MessageMenu?

    init(item: Item, source: MessageSource, showsSource: Bool = true, hidesPrompt: Bool = false, compactLabel: String? = nil) {
        self.item = item
        self.source = source
        self.showsSource = showsSource
        self.hidesPrompt = hidesPrompt
        self.compactLabel = compactLabel
    }

    nonisolated static func == (a: Self, b: Self) -> Bool {
        a.item == b.item && a.source == b.source && a.showsSource == b.showsSource && a.hidesPrompt == b.hidesPrompt &&
            a.compactLabel == b.compactLabel && a.whole == b.whole && a.known == b.known
    }

    private var pinKey: String { "source-" + item.id }
    private var omitsPrompt: Bool { hidesPrompt && compactLabel == nil }
    private var rawText: String {
        if omitsPrompt { return Injected.of(item)?.line ?? "" }
        return fullText.map { Self.body(item, full: $0) } ?? MessageSource.body(item)
    }

    /// The message's words, when `full` is its whole text.
    private static func body(_ item: Item, full: String) -> String {
        var whole = item
        whole.text = full
        whole.fullSize = nil
        whole.injected = nil
        return MessageSource.body(whole)
    }

    /// The page cut its text and the rest is not read yet.
    private var cut: Bool { item.fullSize != nil && !omitsPrompt && fullText == nil }

    /// What its menu's actions wait for then.
    private var rest: MessageRest? {
        guard cut else { return nil }
        return MessageRest(read: { try await readWhole() },
                           words: { [item] in ContextRef.parse(Self.body(item, full: $0)).rest })
    }

    /// Also for its menu's actions, the row closed: then nothing opens, and the chat goes on following, or stays where it
    /// is read. Under the open row the rest comes in place, once however many asked for it.
    private func readWhole() async throws -> String {
        // The chat's handlers answer with nothing once its page has gone.
        guard let text = try await loadFullText?(item.id), !text.isEmpty else { throw URLError(.resourceUnavailable) }
        guard loadedText?.key != renderKey || loadedText?.text != text else { return text }
        func keep() { loadedText = (renderKey, text); loadError = nil }
        if open { toggleInPlace(pin, pinKey, animation: Theme.Motion.state, keep) } else { keep() }
        return text
    }
    private var text: String { ContextRef.parse(rawText).rest }
    private var folds: Bool {
        guard !omitsPrompt, !whole else { return false }
        return item.fullSize != nil || text.count > Theme.MessageSource.foldCharacters || text.split(separator: "\n").count > Theme.MessageSource.previewLines
    }

    var body: some View {
        if whole { content } else { row }
    }

    private var row: some View {
        content
            // Its menu holds Rewind, so it opens only where the conversation goes back to any turn.
            .messageLongPress(id: item.id, opens: { menu?.rewindsToPoint(item.id, item) == nil }) { lifted }
            .frame(maxWidth: .infinity, alignment: .leading)
            .chatPinned(pinKey)
            .messageActionBar(id: item.id, text: text, isUser: false, date: item.ts, from: source.displayLabel, starItem: item, rest: rest)
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("message-source-" + item.id)
            .task(id: open ? renderKey : nil) {
                guard open, cut, loadFullText != nil else { return }
                do {
                    _ = try await readWhole()
                } catch {
                    guard !Task.isCancelled, open else { return }
                    loadError = MessageRest.failure(error)
                }
            }
    }

    /// A new view, not a copy of this one: a copy keeps the environment this one was drawn in, and never gets `liftWhole`.
    private var lifted: Self {
        var view = Self(item: item, source: source, showsSource: showsSource, hidesPrompt: hidesPrompt, compactLabel: compactLabel)
        view.whole = true
        view.known = fullText
        return view
    }

    private var content: some View {
        Group {
            if let compactLabel {
                VStack(alignment: .leading, spacing: 0) {
                    // A closure, not `set: setOpen`: Xcode 26.0 crashes emitting that method reference's thunk (#34060).
                    DisclosureSection(isExpanded: Binding(get: { open || whole }, set: { setOpen($0) })) {
                        VStack(alignment: .leading, spacing: Theme.Space.s) { details }
                            .padding(.bottom, Theme.Space.m)
                    } label: {
                        Text(verbatim: compactLabel)
                            .font(Theme.Font.captionStrong)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                            .frame(minHeight: Theme.Size.tapTarget)
                    }
                    .inConversation()
                    .accessibilityIdentifier("message-source-toggle-" + item.id)
                }
                .padding(.horizontal, Theme.Space.m)
            } else {
                regularContent
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        // Taller than the row it was lifted from when that was folded: the chat behind does not show through its words.
        .background(whole ? Theme.pageBackground : .clear, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
    }

    private var regularContent: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            if showsSource {
                Text(verbatim: source.displayLabel)
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(source.isCollaborationRole ? Theme.accent : .secondary)
                    .lineLimit(1)
                    .truncationMode(.middle)
                    .accessibilityHint(source.origin ?? "")
                    .accessibilityIdentifier("message-source-label")
            }
            details
            if folds {
                DisclosureButton(kind: .full, open: open, identifier: "message-source-toggle-" + item.id) {
                    setOpen(!open)
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(Theme.Space.m)
    }

    @ViewBuilder private var details: some View {
        let refs = ContextRef.parse(rawText).refs
        if !refs.isEmpty { ContextGroup(refs: refs, key: pinKey, alignment: .leading) }
        if folds && !open {
            Text(text)
                .font(source.automated ? Theme.Font.secondary : Theme.Font.body)
                .foregroundStyle(.primary)
                .lineLimit(Theme.MessageSource.previewLines)
                .frame(maxWidth: .infinity, alignment: .leading)
                .accessibilityIdentifier("message-source-preview")
        } else if !omitsPrompt || !text.isEmpty {
            let words = text
            let key = RowMemo.key(memoScope, pinKey) + "\u{2}" + String(words.hashValue)
            let d = RowMemo.assistant(key) { _ in AssistantRowText(words) }
            Markdown(d.markdown)
                .markdownSoftBreakMode(.lineBreak)
                .markdownTheme(.persona)
                .readingContent()
                .selectableInLift(words, as: .reply(quiet: false))
                .frame(maxWidth: .infinity, alignment: .leading)
                .accessibilityIdentifier("message-source-body")
        }
        if open, cut {
            if let loadError {
                Text(loadError).font(Theme.Font.caption).foregroundStyle(Theme.danger)
            } else if loadFullText != nil {
                ProgressView().controlSize(.small)
            }
        }
    }

    private func setOpen(_ value: Bool) {
        toggleInPlace(pin, pinKey, animation: Theme.Motion.state, closing: !value) { open = value }
    }
}
