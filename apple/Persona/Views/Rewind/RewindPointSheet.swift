import PersonaKit
import SwiftUI

/// Where a Persona conversation goes back to (`capabilities.rewind_any_point`; the web's `RewindPicker`): the confirmation
/// that says what a rewind removes, and the list of turns, newest first, behind its "Choose another turn".
@Observable
@MainActor
final class RewindPointModel {
    /// The chat behind the sheet, read when asked.
    struct Chat {
        var session: Session?
        var history: String?
        var items: [Item]
    }

    /// What the sheet asks of the hub, apart from it for the tests.
    struct Hub {
        var chat: () -> Chat
        var page: (Int?) async throws -> APIClient.ItemsResponse
        var item: (String) async throws -> Item
        var preview: (String) async throws -> RewindPreview
        var rewind: (APIClient.RewindPointBody) async throws -> Rewind.Result
        /// The owner's words go back into the composer.
        var compose: (String) -> Void
    }

    /// What the confirmation shows of the point it cuts at.
    struct Cut: Equatable {
        var source: RewindTurn.Source?
        var reply = false
        var words = ""
        var at: Date?
        /// The turn a reply is in: "Rewind the whole turn".
        var turn: RewindTurn?
    }

    struct Check: Equatable {
        var point: String
        var mark: String
        var attempt: Int
    }

    struct Row: Identifiable {
        var turn: RewindTurn
        var point: RewindPoint
        var id: String { turn.id }
        /// Where Branch to new chat branches; nil where the row offers none.
        var branch: String? { point.alternative == .branch ? turn.replyBefore : nil }
        var blocked: String? {
            guard let reason = point.blockReason else { return nil }
            return reason == .beforeCompact && branch == nil
                ? String(localized: "Before a summary: can't rewind. Start a new chat instead.") : reason.text
        }
    }

    private let hub: Hub
    /// The item asked for; nil: the list.
    private(set) var point: String?
    private(set) var preview: RewindPreview?
    private(set) var cut: Cut?
    private(set) var checkError: String?
    private(set) var failure: String?
    private(set) var running = false
    /// It is done and the sheet leaves: the chat it moved is not checked again.
    private(set) var done = false
    private(set) var attempt = 0
    /// The chat when the point was chosen, and what the preview in hand was asked for with.
    private var chosenMark = ""
    private var checked: Check?
    private var history: String?
    private var heldMark = ""

    private(set) var rows: [Row] = []
    private(set) var more = true
    /// The first page is on its way from the start: the end of the list asks for older ones only after it.
    private(set) var loading = true
    /// Pages read so far: a page may bring no new turn, and the next one is asked for all the same.
    private(set) var pages = 0
    private(set) var listError: String?
    private var items: [Item] = []
    private var before: Int?
    private var listHistory: String?
    private var reads = 0

    init(start: String, hub: Hub) {
        self.hub = hub
        point = start
        chosenMark = mark
    }

    /// What a confirmation is checked against: the transcript's token, whether a turn runs, what waits, and where the chat
    /// ends. The token stays when a turn is only added, so the end counts too; while a turn runs its own steps keep coming
    /// and go with it, so only a turn after it does. Its own rewind moves the chat as well: what was confirmed stands then.
    var mark: String { running || done ? heldMark : Self.mark(hub.chat()) }

    static func mark(_ chat: Chat) -> String {
        let s = chat.session
        let running = s?.state == .working || s?.state == .needsYou || s?.starting == true
        let end = running ? chat.items.last(where: RewindTurn.starts) : chat.items.last
        return [chat.history ?? "", running ? "running" : "", String(s?.queued?.count ?? 0), end?.id ?? ""].joined(separator: "|")
    }

    var check: Check? { point.map { Check(point: $0, mark: mark, attempt: attempt) } }
    var ready: Bool { preview != nil && checked == check }
    var changed: Bool { mark != chosenMark }
    var stops: Bool { preview?.working == true }
    var error: String? { failure ?? (checked == check ? checkError : nil) }

    /// A turn picked again is asked about again: what the hub said before may be what it has just refused.
    func choose(_ id: String?) {
        failure = nil
        attempt += 1
        point = id
        chosenMark = mark
    }

    func checkAgain() {
        failure = nil
        attempt += 1
    }

    /// Asks what the rewind would do, for the chat as it is now.
    func runCheck() async {
        guard let check, !running, !done, checked != check else { return }
        let chat = hub.chat()
        do {
            let answer = try await hub.preview(check.point)
            let shown = await cut(answer, chat)
            guard !Task.isCancelled, check == self.check else { return }
            (preview, cut, checkError, history) = (answer, shown, nil, chat.history)
        } catch {
            guard !Task.isCancelled, check == self.check else { return }
            (preview, cut, checkError) = (nil, nil, Rewind.pointFailure(error))
        }
        checked = check
    }

    private func cut(_ answer: RewindPreview, _ chat: Chat) async -> Cut? {
        let id = answer.targetItemID
        var item = (items + chat.items).first { $0.id == id }
        if item == nil { item = try? await hub.item(id) } // a step folded in its page, or a turn not loaded yet
        guard let item else { return nil }
        let turn = RewindTurn.containing(id, seq: item.seq, in: Self.turns(items.isEmpty ? chat.items : items))
            ?? RewindTurn.containing(id, seq: nil, in: Self.turns([item]))
        if item.role != "user", item.wake != true {
            return Cut(reply: true, words: RewindTurn.oneLine(item.text?.isEmpty == false ? item.text! : item.toolName ?? ""), at: item.ts, turn: turn)
        }
        return Cut(source: turn?.source ?? .other, words: turn?.preview ?? "", at: item.ts)
    }

    /// Rewinds to the point shown. True when it is done.
    func confirm() async -> Bool {
        guard ready, !running, !done, let preview, let point else { return false }
        let chat = hub.chat()
        // Its words go back only when it is the owner's own message, and the very one that was asked for.
        let entry = (items + chat.items).filter { RewindTurn.line(of: $0.id) == RewindTurn.line(of: point) }
        let restores = preview.moved != true && chat.session.map { s in
            entry.contains { RewindPoint.evaluate(session: s, item: $0, entry: entry).restoresText }
        } == true
        heldMark = mark
        running = true
        failure = nil
        defer { running = false }
        do {
            let result = try await hub.rewind(.init(targetItemID: preview.targetItemID, stop: stops ? true : nil,
                                                    expectedHistory: history, expectedBoundary: preview.boundary))
            let words = UserRowText(result.prompt ?? "").shown.trimmingCharacters(in: .whitespacesAndNewlines)
            if restores, !words.isEmpty { hub.compose(words) }
            done = true
            return true
        } catch {
            failure = Rewind.pointFailure(error)
            Haptics.error()
            return false
        }
    }

    // MARK: The list

    /// Reads the newest page (again, whenever the chat moves on). The older ones stay while they still belong to it.
    func refresh() async { await read(older: false) }

    func loadOlder() async {
        guard more, !loading else { return }
        await read(older: before != nil)
    }

    private func read(older: Bool) async {
        reads += 1
        let mine = reads
        (loading, listError) = (true, nil)
        do {
            let page = try await hub.page(older ? before : nil)
            guard mine == reads else { return }
            let first = page.items.first?.seq
            if older {
                let known = Set(items.map(\.id))
                let moved = first.map { $0 < before ?? .max } ?? false // a page that goes nowhere ends the list
                items = page.items.filter { !known.contains($0.id) } + items
                before = moved ? first : before
                more = page.hasMore && moved
            } else {
                let meets = first.map { first in page.history == listHistory && (items.last?.seq ?? -1) >= first } ?? false
                items = meets ? items.filter { $0.seq < first! } + page.items : page.items
                if !meets { (before, more) = (first, page.hasMore && first != nil) }
                listHistory = page.history
            }
            loading = false
            pages += 1
            guard let session = hub.chat().session else { return }
            rows = Self.turns(items).reversed().map {
                Row(turn: $0, point: RewindPoint.evaluate(session: session, item: $0.item, entry: $0.entry))
            }
        } catch {
            guard mine == reads else { return }
            (loading, listError) = (false, Task.isCancelled ? nil : error.shown ?? error.localizedDescription)
        }
    }

    private static func turns(_ items: [Item]) -> [RewindTurn] {
        RewindTurn.list(items) { UserRowText($0).words }
    }
}

struct RewindPointSheet: View {
    @Environment(AppModel.self) private var app
    @Environment(\.dismiss) private var dismiss
    let key: SessionKey
    let start: String
    let menu: MessageMenu
    @State private var model: RewindPointModel?

    var body: some View {
        NavigationStack {
            Group {
                if let model { page(model) }
            }
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { SheetClose(disabled: model?.running == true) { dismiss() } }
        }
        .presentationDetents([.fraction(0.75), .large]) // what goes is read before the button that removes it
        .presentationDragIndicator(.visible)
        .presentationBackground(Theme.pageBackground)
        .interactiveDismissDisabled(model?.running == true)
        .onAppear { if model == nil { model = RewindPointModel(start: start, hub: Self.hub(app, key)) } }
    }

    @ViewBuilder private func page(_ model: RewindPointModel) -> some View {
        if model.point == nil {
            RewindTurnList(model: model, branch: branch)
        } else {
            RewindConfirmation(model: model, name: name, done: done)
        }
    }

    private var name: String {
        app.assistantShownName(in: key)
    }

    /// The rewind is done. The chat may have moved on while it ran, and be asking about another one: that stays.
    private func done() {
        if menu.rewindPoint == RewindStart(key: key, id: start) { dismiss() }
    }

    private func branch(_ id: String) {
        let fork = menu.branching(from: key)
        dismiss()
        Task { // a chat opened while the sheet still leaves is dropped
            try? await Task.sleep(for: .milliseconds(400))
            fork?(id)
        }
    }

    /// Everything goes to `key`, whatever the chat shows by the time it is answered.
    static func hub(_ app: AppModel, _ key: SessionKey) -> RewindPointModel.Hub {
        let offline = APIError(status: 503, message: String(localized: "Can't reach the hub"))
        func api() throws -> APIClient {
            guard let api = app.api(key.group) else { throw offline }
            return api
        }
        let chat: () -> RewindPointModel.Chat = {
            let store = app.chat(key)
            return RewindPointModel.Chat(session: app.session(key), history: store.history, items: store.items)
        }
        return RewindPointModel.Hub(
            chat: chat,
            page: { try await api().rewindItems(key, beforeSeq: $0) },
            item: { try await api().fullItem(key, id: $0) },
            preview: { try await api().previewRewind(key, at: $0) },
            rewind: { try await app.rewind(key, to: $0) },
            compose: { app.putIntoComposer(key, $0) })
    }
}

private struct RewindConfirmation: View {
    let model: RewindPointModel
    /// Persona's name in this chat.
    let name: String
    let done: () -> Void

    var body: some View {
        List {
            if let error = model.error {
                Text(error).foregroundStyle(Theme.danger).accessibilityIdentifier("rewind-error")
            } else if model.running || model.done || model.ready, let preview = model.preview {
                Section {
                    if model.changed {
                        Label("The chat changed while this was open, so it was checked again.", systemImage: Theme.Icon.info)
                            .alignmentGuide(.listRowSeparatorLeading) { $0[.leading] }
                            .accessibilityIdentifier("rewind-changed")
                    }
                    Text(lead(preview))
                    if let cut = model.cut { point(cut) }
                    if let turn = model.cut?.turn {
                        Button { model.choose(turn.id) } label: {
                            Label("Rewind the whole turn (\(turn.source.label))", systemImage: Theme.Icon.rewindChat)
                        }
                        .disabled(model.running)
                        .accessibilityIdentifier("rewind-whole-turn")
                    }
                }
                Section {
                    ForEach(Self.facts(preview, name: name), id: \.self) { Text($0) }
                }
                .accessibilityIdentifier("rewind-facts")
            } else {
                HStack(spacing: Theme.Space.s) {
                    ProgressView()
                    Text("Checking what this removes…").foregroundStyle(.secondary)
                }
            }
        }
        .font(Theme.Font.secondary)
        .navigationTitle("Rewind to before this?")
        .safeAreaInset(edge: .bottom) { actions }
        .task(id: model.check) { await model.runCheck() }
    }

    private var actions: some View {
        StackingButtonRow {
            Button { model.choose(nil) } label: {
                Text("Choose another turn").buttonLabelLine().frame(maxWidth: .infinity)
            }
            .themedButton()
            .disabled(model.running)
            .accessibilityIdentifier("rewind-choose")
            if model.error != nil {
                Button { retry() } label: { Text("Check again").buttonLabelLine().frame(maxWidth: .infinity) }
                    .themedButton(prominent: true)
                    .accessibilityIdentifier("rewind-check-again")
            } else {
                Button(role: .destructive) { confirm() } label: {
                    HStack(spacing: Theme.Space.s) {
                        if model.running { ProgressView() }
                        Text(model.stops ? "Stop and rewind" : "Rewind").buttonLabelLine()
                    }
                    .frame(maxWidth: .infinity)
                }
                .themedButton(prominent: true)
                .tint(Theme.danger)
                .disabled(!model.ready || model.running)
                .accessibilityIdentifier("rewind-confirm")
            }
        }
        .padding(.horizontal, Theme.Space.page)
        .padding(.vertical, Theme.Space.m)
        .background(.bar)
    }

    private func retry() { model.checkAgain() }
    private func confirm() { Task { if await model.confirm() { done() } } }

    private func lead(_ preview: RewindPreview) -> LocalizedStringKey {
        if preview.moved == true { return "This exact point can't be cut, so the chat goes back a little further, to before this." }
        return model.cut?.reply == true ? "The chat goes back to before this reply." : "The chat goes back to before this message."
    }

    private func point(_ cut: RewindPointModel.Cut) -> some View {
        RewindLine(source: cut.reply ? name : cut.source?.label ?? "", at: cut.at, words: cut.words)
            .accessibilityIdentifier("rewind-cut")
    }

    /// What goes and what stays, a line each.
    static func facts(_ p: RewindPreview, name: String) -> [String] {
        var removes = switch (p.midTurn == true, p.turns) {
        case (true, 0): String(localized: "Removes the rest of this turn.")
        case (true, 1): String(localized: "Removes the rest of this turn and 1 later turn.")
        case (true, let n): String(localized: "Removes the rest of this turn and \(n) later turns.")
        case (false, 1): String(localized: "Removes 1 turn, this one included.")
        case (false, let n): String(localized: "Removes \(n) turns, this one included.")
        }
        if p.firstMessage == true { removes += " " + String(localized: "Nothing is left: the chat starts over.") }
        var out = [removes]
        var delivered: [String] = []
        if let n = p.supervision, n > 0 {
            delivered.append(n == 1 ? String(localized: "That includes 1 task supervision message.")
                : String(localized: "That includes \(n) task supervision messages."))
        }
        if let n = p.relayed, n > 0 {
            delivered.append(n == 1 ? String(localized: "That includes 1 message from another conversation.")
                : String(localized: "That includes \(n) messages from another conversation."))
        }
        if !delivered.isEmpty {
            out.append((delivered + [p.toldAgain == true
                ? String(localized: "Nothing is sent again as it was. Tasks that still need attention are brought up once more, in short, and other chats see that their message was rewound.")
                : String(localized: "Messages already delivered are not sent again.")]).joined(separator: " "))
        }
        out.append(String(localized: "What was already done is not undone: messages sent, task decisions and file changes stay."))
        if p.working == true { out.append(String(localized: "\(name) is working. It stops first.")) }
        if let n = p.waiting, n > 0 {
            out.append(n == 1 ? String(localized: "1 waiting message stays queued and is sent after.")
                : String(localized: "\(n) waiting messages stay queued and are sent after."))
        }
        return out
    }
}

/// Who, when and one line of words: a turn of the list, and the point a confirmation is about.
private struct RewindLine: View {
    let source: String
    let at: Date?
    let words: String
    var dimmed = false

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                Text(verbatim: source).font(Theme.Font.labelStrong).foregroundStyle(.secondary)
                Spacer(minLength: Theme.Space.s)
                if let at {
                    Text(at, format: .dateTime.month().day().hour().minute()).font(Theme.Font.label).foregroundStyle(.secondary)
                }
            }
            Text(words.isEmpty ? String(localized: "Picture or file") : words).font(Theme.Font.secondary)
                .foregroundStyle(dimmed ? .secondary : .primary).lineLimit(1)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .accessibilityElement(children: .combine)
    }
}

private struct RewindTurnList: View {
    let model: RewindPointModel
    let branch: (String) -> Void

    var body: some View {
        List {
            Section {
                ForEach(model.rows) { row in
                    if row.point.canRewind {
                        Button { model.choose(row.id) } label: { line(row).contentShape(.rect) }
                            .buttonStyle(.plain)
                            .accessibilityIdentifier("rewind-turn-" + row.id)
                    } else {
                        blocked(row)
                    }
                }
                end
            } header: {
                Text("Pick a turn to go back to before it.").textCase(nil)
            }
        }
        .navigationTitle("Rewind this chat")
        .task(id: model.mark) { await model.refresh() }
    }

    private func line(_ row: RewindPointModel.Row, dimmed: Bool = false) -> some View {
        RewindLine(source: row.turn.source.label, at: row.turn.item.ts, words: row.turn.preview, dimmed: dimmed)
    }

    private func blocked(_ row: RewindPointModel.Row) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            line(row, dimmed: true)
            if let reason = row.blocked { Text(reason).font(Theme.Font.label).foregroundStyle(.secondary) }
            if let at = row.branch {
                Button { branch(at) } label: {
                    Label("Branch to new chat from here", systemImage: Theme.Icon.forkChat).font(Theme.Font.label)
                }
                .themedButton()
                .accessibilityIdentifier("rewind-branch-" + row.id)
            }
        }
        .alignmentGuide(.listRowSeparatorLeading) { $0[.leading] }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("rewind-blocked-" + row.id)
    }

    private func retry() { Task { await model.loadOlder() } }

    @ViewBuilder private var end: some View {
        if let error = model.listError {
            Text("Couldn't load earlier turns: \(error)").foregroundStyle(Theme.danger)
            Button("Load earlier turns") { retry() }
        } else if model.more {
            HStack(spacing: Theme.Space.s) {
                ProgressView()
                Text("Loading turns…").foregroundStyle(.secondary)
            }
            // A new row for every page: it asks for the next one when it comes into sight.
            .id(model.pages)
            .task { await model.loadOlder() }
        } else if model.rows.isEmpty {
            Text("There is nothing to go back to yet.").foregroundStyle(.secondary)
        }
    }
}
