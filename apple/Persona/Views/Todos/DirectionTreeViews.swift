import SwiftUI

// What the sidebar, the To-dos page and the Agents page draw of the hub's direction tree (#4352, `DirectionTree`): one
// state word per to-do in one tone, and what a direction has going (its activity mark, its "N need you"). The tree
// decides both; these only draw them.

extension DirectionTree.TaskState {
    /// The word's color: Needs You's for needs you, Working's for working, Caution's for stuck and to verify (the words
    /// say which), and the quiet idle grey for not started (#5860, the web's text-ink-3).
    var tone: Color {
        switch self {
        case .needsYou: StatusPalette.needsYou.text
        case .working: StatusPalette.working.text
        case .stuck, .review: Theme.cautionText
        case .planned: StatusPalette.idle.text
        }
    }
}

/// A to-do's state as a word in its tone (`DirectionTree.TaskState`).
struct DirectionTaskStateWord: View {
    var state: DirectionTree.TaskState
    var font: Font = Theme.Font.caption

    var body: some View {
        Text(state.text)
            .font(font)
            .foregroundStyle(state.tone)
            .lineLimit(1)
    }
}

/// Regular-width sidebar direction tree display helpers (aligned with Web `SidebarTree.tsx` & `DirectionStateText`).
enum DirectionTreeRegularPresentation {
    /// Text and tone for a direction task row in the regular-width sidebar tree:
    /// 「待验收」 (caution/amber), 「进行中」 (working orange/amber), 「等外部进展」 (muted secondary), etc.
    static func stateDisplay(for task: DirectionTree.TaskNode) -> (text: String, tone: Color) {
        if task.waitKind == "external" {
            return (String(localized: "Waiting externally [Direction Tree]", defaultValue: "Waiting externally"), StatusPalette.idle.text)
        }
        if task.isWaiting {
            return (StateName.taskWaiting.text, StatusPalette.idle.text)
        }
        if task.state == .working {
            return (String(localized: "In Progress [Direction Tree]", defaultValue: "In Progress"), StatusPalette.working.text)
        }
        return (task.state.text, task.state.tone)
    }

    /// Summary label shown on a pinned direction row or the `Persona Chats` header at regular width
    /// (e.g. `"「待验收」 4"` / `"4 to verify"`, `"2 need you"`).
    static func countsSummary(_ counts: DirectionTree.Counts) -> String? {
        var parts: [String] = []
        if let needs = DirectionCountsText.label(needsYou: counts.needsYou) {
            parts.append(needs)
        }
        let verifyCount = counts.userCheck > 0 ? counts.userCheck : counts.review
        if verifyCount > 0 {
            parts.append(String(localized: "To verify \(verifyCount) [Direction Tree]"))
        } else if counts.stuck > 0 {
            parts.append(String(localized: "sidebar.taskTree.stuck", defaultValue: "\(counts.stuck) stuck"))
        }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }

    /// Aggregates counts across all visible directions for the regular-width `Persona Chats` section header.
    static func aggregateSummary(for directions: [DirectionTree.Direction]) -> String? {
        var total = DirectionTree.Counts()
        for d in directions {
            total.working += d.counts.working
            total.needsYou += d.counts.needsYou
            total.stuck += d.counts.stuck
            total.review += d.counts.review
            total.userCheck += d.counts.userCheck
            total.planned += d.counts.planned
        }
        return countsSummary(total)
    }
}

nonisolated extension DirectionTree.Counts {
    /// "N need you" (`DirectionCountsText`, the sidebar's lead rows' words); nil while nothing waits on you.
    var label: String? { DirectionCountsText.label(needsYou: needsYou) }
}

/// What a direction has going in a To-dos or Agents section header, as its sidebar row shows it (#6626): the working
/// spinner while anything under it runs (`Direction.running`), then the sidebar's words (`DirectionTree.Counts.label`);
/// nothing while neither.
struct DirectionCountsLine: View {
    var direction: DirectionTree.Direction
    var font: Font = Theme.Font.caption

    var body: some View {
        HStack(spacing: Theme.Space.xs) {
            if direction.running { WorkingIndicator() }
            if let label = direction.counts.label {
                Text(label)
                    .font(font.monospacedDigit())
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            }
        }
    }
}

/// The To-dos page grouped by Pinned direction (#4352): the hub's tree decides which to-dos are open under which
/// direction; the page draws its own rows for them.
nonisolated enum DirectionTodoSections {
    nonisolated struct Section: Identifiable, Sendable {
        var direction: DirectionTree.Direction
        var todos: [TodoItem]
        var id: String { direction.id }
    }

    /// The tree's directions in its order (the secretary's last), each with its to-dos in the tree's order: those this
    /// device does not hold, cancelled to-dos (which have their own fold), or `keep` leaves out (a search) are dropped,
    /// and a direction left with none.
    static func build(_ tree: DirectionTree, todos: [String: TodoItem], keep: (TodoItem) -> Bool = { _ in true }) -> [Section] {
        tree.withTasks.compactMap { d in
            let rows = d.tasks.compactMap { todos[$0.id] }.filter { !$0.isCancelled }.filter(keep)
            return rows.isEmpty ? nil : Section(direction: d, todos: rows)
        }
    }
}
