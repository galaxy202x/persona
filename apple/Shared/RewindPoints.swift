import Foundation

// Rewinding a Persona conversation to any point (docs/protocol/protocol.md "Rewinding to any point", web/src/lib/rewind-points.ts):
// which points can be chosen (spec/fixtures/rewind-edit/rewind_points.json), the turns of the list, and what a preview answers.
// Editing keeps its own rule (`RewindEditEligibility`).

nonisolated enum RewindPointBlock: String, Codable, Hashable, Sendable {
    case archived, guest, unsupported, switching, offline, working, queued
    case readOnly = "read_only"
    case notYours = "not_yours"
    case retiredSegment = "retired_segment"
    case beforeCompact = "before_compact"
    case needsYou = "needs_you"

    var text: String {
        switch self {
        case .beforeCompact: String(localized: "Before a summary: can't rewind")
        case .retiredSegment: String(localized: "From before this chat changed model or computer: can't rewind. Start a new chat instead.")
        case .notYours: String(localized: "Only your own messages can be rewound in this chat. Pick one before this.")
        case .switching: String(localized: "Can't rewind right now: \(RewindEditBlockReason.switching.localizedLabel)")
        case .offline: String(localized: "Can't rewind right now: \(StateName.notRunning.text)")
        case .needsYou: String(localized: "Can't rewind right now: \(StateName.needsYou.text)")
        case .working: String(localized: "Can't rewind right now: \(StateName.working.text)")
        case .queued: String(localized: "Can't rewind right now: \(RewindEditBlockReason.queued.localizedLabel)")
        case .archived, .readOnly, .guest, .unsupported: String(localized: "This chat can't be rewound")
        }
    }
}

nonisolated struct RewindPoint: Codable, Hashable, Sendable {
    enum Alternative: String, Codable, Sendable { case branch }

    var canRewind = false
    /// A turn is running: the rewind stops it first.
    var needsStop = false
    var blockReason: RewindPointBlock? = nil
    /// What a row offers instead of a rewind that cannot be done.
    var alternative: Alternative? = nil
    /// The message is the owner's: its words go back into the composer.
    var restoresText = false

    enum CodingKeys: String, CodingKey {
        case alternative
        case canRewind = "can_rewind", needsStop = "needs_stop", blockReason = "block_reason", restoresText = "restores_text"
    }

    /// Whether an item can be rewound to. With `rewind_any_point` nobody's turn is refused for who started it, and neither a
    /// running turn nor waiting messages are a reason; without it only what `RewindEditEligibility` allows is.
    static func evaluate(_ input: RewindEditEligibilityInput, canFork: Bool) -> Self {
        let session = input.session, item = input.item, caps = session.capabilities
        let own = RewindEditEligibility.evaluate(input)
        let mine = own.blockReason != .nonUserItem
        let branch: Alternative? = canFork ? .branch : nil
        guard caps?.rewindAnyPoint == true else {
            if own.canRewind { return Self(canRewind: true, restoresText: item.imageOnly != true) }
            guard mine else { return Self(blockReason: .notYours) }
            let reason = own.blockReason.flatMap { RewindPointBlock(rawValue: $0.rawValue) } ?? .unsupported
            return Self(blockReason: reason, alternative: reason == .beforeCompact ? branch : nil)
        }
        if session.archived == true { return Self(blockReason: .archived) }
        if input.viewerRole != "full" || session.readOnly == true || caps?.send == false { return Self(blockReason: .readOnly) }
        if session.guest == true { return Self(blockReason: .guest) }
        if session.isSubagent == true || session.sessionID.contains("@") || caps?.rewind != true { return Self(blockReason: .unsupported) }
        if item.retiredSegment == true { return Self(blockReason: .retiredSegment) }
        if item.beforeCompact == true { return Self(blockReason: .beforeCompact, alternative: branch) }
        if session.switching == true { return Self(blockReason: .switching) }
        let running = session.state == "working" || session.state == "needs_you" || (session.pendingInteractions ?? 0) > 0
            || session.starting == true
        let words = !(item.text ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        return Self(canRewind: true, needsStop: running, restoresText: mine && item.kind == "text" && words)
    }

    /// The rule for an item of a live chat; `entry`: the items of its transcript line.
    static func evaluate(session: Session, item: Item, entry: [Item]) -> Self {
        evaluate(RewindEditEligibility.input(session: session, item: item, items: entry), canFork: session.canFork == true)
    }
}

/// `POST …/rewind` with `restore: "preview"`: what a rewind to an item would do. It changes nothing.
nonisolated struct RewindPreview: Decodable, Equatable, Sendable {
    /// The first item that goes.
    var targetItemID: String
    /// The cut starts earlier than the point asked for.
    var moved: Bool?
    /// The turn the cut is in keeps its beginning.
    var midTurn: Bool?
    var turns: Int
    var firstMessage: Bool?
    var supervision: Int?
    var relayed: Int?
    var working: Bool?
    var waiting: Int?
    /// Tasks that still need attention are brought up once more, and senders see that their message was rewound.
    var toldAgain: Bool?
    /// The last line that goes: sent back with the rewind, which is refused once more has come.
    var boundary: String?

    enum CodingKeys: String, CodingKey {
        case moved, turns, supervision, relayed, working, waiting, boundary
        case targetItemID = "target_item_id", midTurn = "mid_turn", firstMessage = "first_message", toldAgain = "told_again"
    }
}

/// A turn of the conversation, whoever started it.
nonisolated struct RewindTurn: Identifiable, Equatable, Sendable {
    enum Source: String, Sendable {
        case you, supervision, conversation, scheduled, background, other

        var label: String {
            switch self {
            case .you: String(localized: "You [Rewind List]")
            case .supervision: String(localized: "Task supervision [Rewind List]")
            case .conversation: String(localized: "Another conversation [Rewind List]")
            case .scheduled: String(localized: "Scheduled [Rewind List]")
            case .background: String(localized: "Background work [Rewind List]")
            case .other: String(localized: "Automatic message [Rewind List]")
            }
        }
    }

    /// The first item of the turn: what the rewind names.
    var item: Item
    var source: Source
    /// One line; "" for a picture or a file alone.
    var preview: String
    /// The items of the message that started it.
    var entry: [Item]
    /// The last reply before the turn: where "Branch to new chat from here" branches.
    var replyBefore: String?
    var id: String { item.id }

    static func line(of id: String) -> Substring { id.prefix { $0 != "#" } }
    static func oneLine(_ text: String) -> String {
        String(text.split(whereSeparator: \.isWhitespace).joined(separator: " ").prefix(200))
    }

    /// A message or a picture that went in as input, or a background task's notice that woke Persona. One taken in midway
    /// (`queued`) or taken back starts none.
    static func starts(_ item: Item) -> Bool {
        let input = item.role == "user" && (item.kind == .text || (item.kind == .image && item.toolUseID == nil))
        return (input || item.wake == true) && item.queued != true && !item.isWithdrawn
    }

    /// The turns of the loaded items, oldest first. `words`: the owner's words in a message, without its tags.
    static func list(_ items: [Item], words: (String) -> String) -> [Self] {
        var out: [Self] = []
        var at: [Substring: Int] = [:]
        var reply: String?
        for item in items {
            if item.role == "assistant", item.kind == .text, item.id.contains("#"), !item.id.hasPrefix("line") { reply = item.id }
            guard starts(item) else { continue }
            let source = source(of: item)
            let preview = preview(of: item, source, words: words)
            if let seen = at[line(of: item.id)] { // the blocks of one message: a picture before its words
                out[seen].entry.append(item)
                if out[seen].preview.isEmpty { out[seen].preview = preview }
                if out[seen].source == .you { out[seen].source = source }
                continue
            }
            at[line(of: item.id)] = out.count
            out.append(Self(item: item, source: source, preview: preview, entry: [item], replyBefore: reply))
        }
        return out
    }

    /// The turn an item belongs to: the one it starts, else the last that began before it.
    static func containing(_ id: String, seq: Int?, in turns: [Self]) -> Self? {
        turns.first { line(of: $0.id) == line(of: id) } ?? seq.flatMap { seq in turns.last { $0.item.seq <= seq } }
    }

    private static func source(of item: Item) -> Source {
        if item.wake == true { return .background }
        if item.from?.isEmpty == false { return .conversation }
        switch MessageSource.of(item)?.kind {
        case "supervision"?: return .supervision
        case "conversation"?, "side_conversation"?: return .conversation
        case "patrol"?, "followup"?, "scheduled_task"?: return .scheduled
        case .some: return .other
        case nil: return Injected.of(item) == nil ? .you : .other
        }
    }

    private static func preview(of item: Item, _ source: Source, words: (String) -> String) -> String {
        let text = item.kind == .text ? words(item.text ?? "") : ""
        if source == .you { return oneLine(text) }
        let injected = Injected.of(item)
        let body = item.role == "user" && item.kind == .text ? words(MessageSource.body(item)) : ""
        let named: [String?] = source == .conversation ? [body] : [injected?.title, injected?.line, MessageSource.of(item)?.title, body]
        return oneLine((named + [text, item.text]).lazy.compactMap(\.self).first { !$0.isEmpty } ?? "")
    }

    /// The item that started the last turn, when that turn was refused, failed or was interrupted: what "Rewind to before
    /// this turn" names. `failed`: the session says its last turn ended in an error.
    static func stuck(_ items: [Item], failed: Bool, isError: (String) -> Bool) -> Item? {
        var stuck = failed
        var decided = failed
        for (index, item) in items.enumerated().reversed() {
            if starts(item) {
                guard stuck else { return nil }
                let entry = items[...index].reversed().prefix { line(of: $0.id) == line(of: item.id) }
                return entry.last { starts($0) }
            }
            guard !decided else { continue }
            if let refusal = item.modelRefusal { (stuck, decided) = (!refusal.isFallback, true) }
            else if isTurnInterrupt(item) { (stuck, decided) = (true, true) }
            else if item.role == "assistant", item.kind == .text { (stuck, decided) = (isError(item.text ?? ""), true) }
        }
        return nil
    }
}
