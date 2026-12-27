#if os(iOS)
import Foundation
import Observation
import PersonalTodos
import PersonaWire
import TasksKernel
import UIKit

/// The personal to-dos as this phone last read them, shown at once when their page opens, before the hub has answered
/// (docs/apple/performance.md P11: one copy, of the hub, account and assistant read last, `items` rows and `bytes` at
/// most). On disk with the other caches (`StateCache`), read off the main actor before the page can open (`warm`).
@MainActor @Observable
final class PersonalTodosKept {
    static let shared = PersonalTodosKept()
    nonisolated static let items = 200
    nonisolated static let bytes = 256 * 1024
    private nonisolated static let name = "personal-todos-page"

    /// Whose list a copy is. All of it has to be known and the same, or there is no copy: with all assistants shown and the default one not
    /// known yet, none is shown. The server and the account on it are the group and the credential, which that server gave to this phone.
    /// Not the address: the same server has several, and the app moves between them.
    private nonisolated struct Owner: Codable, Equatable, Sendable {
        var group: String
        var token: String
        var manager: String

        init(_ key: TasksKernelScopeKey, _ manager: TaskManagerID) {
            group = key.group
            token = key.tokenFingerprint
            self.manager = manager.rawValue
        }
    }

    private nonisolated struct Saved: Codable, Sendable {
        var owner: Owner
        var readAt: Date
        var answer: Data
    }

    /// What the file holds: nothing in it when it does not say whose it is.
    private nonisolated struct File: Decodable, Sendable {
        var saved: Saved?
        var page: PersonalTodoPage?

        init(from decoder: any Decoder) throws {
            saved = try? Saved(from: decoder)
            page = saved.flatMap { try? PersonalTodoPage(answer: $0.answer) }
        }
    }

    struct Page {
        var manager: TaskManagerID
        var readAt: Date
        var page: PersonalTodoPage
    }

    /// The page opened last. Whatever comes for another one is not taken: its copy, a read of the disk that ends now, a late answer.
    private struct Visit {
        let id: Int
        let key: TasksKernelScopeKey
        /// Known from the scope, else once the hub said who the default assistant is.
        var manager: TaskManagerID?
        /// Handed out with `manager`; another one, or the module going off, makes it void.
        var ticket: Int
        var isOff = false

        func owns(_ owner: Owner) -> Bool {
            !isOff && owner == Owner(key, manager ?? TaskManagerID(owner.manager))
        }
    }

    private var held: (saved: Saved, page: PersonalTodoPage)?
    @ObservationIgnored private var visit: Visit?
    @ObservationIgnored private var lastID = 0
    @ObservationIgnored private var reading: Task<Void, Never>?
    /// Bumped by whatever makes a read or a cut under way out of date.
    @ObservationIgnored private var generation = 0
    @ObservationIgnored private var memoryWarnings: (any NSObjectProtocol)?
    private let folder: URL?

    init(folder: URL? = nil) { self.folder = folder }

    /// The copy kept for `key`; nil when it is another hub's, account's or assistant's, or there is none in memory.
    func page(for key: TasksKernelScopeKey) -> Page? {
        guard case .manager(let manager) = key.scope, let held, held.saved.owner == Owner(key, manager) else { return nil }
        return Page(manager: manager, readAt: held.saved.readAt, page: held.page)
    }

    /// Reads the copy off the main actor when none is in memory: as the app starts, and as the page opens.
    func warm() {
        if memoryWarnings == nil {
            memoryWarnings = NotificationCenter.default.addObserver(
                forName: UIApplication.didReceiveMemoryWarningNotification, object: nil, queue: .main
            ) { [weak self] _ in MainActor.assumeIsolated { self?.release() } }
        }
        guard held == nil, reading == nil else { return }
        let folder = folder, asked = generation
        reading = Task { [weak self] in
            let file = await Self.read(in: folder)
            guard let self else { return }
            reading = nil
            guard generation == asked, held == nil, let file else { return }
            // Whose page is open may have changed since.
            if let saved = file.saved, let page = file.page, visit?.owns(saved.owner) != false { held = (saved, page) } else { drop() }
        }
    }

    /// Waits for `warm` (tests).
    func warmed() async { await reading?.value }

    /// Waits for a read under way, no longer than `limit`: what a page shows for good should not be decided a moment too early.
    func warmed(within limit: Duration) async {
        let end = ContinuousClock.now + limit
        while reading != nil, ContinuousClock.now < end, !Task.isCancelled { try? await Task.sleep(for: .milliseconds(20)) }
    }

    @concurrent private nonisolated static func read(in folder: URL?) async -> File? { StateCache.load(name, as: File.self, in: folder) }

    @concurrent private nonisolated static func cut(_ answer: Data) async -> (answer: Data, page: PersonalTodoPage)? {
        guard let kept = PersonalTodoPage.kept(from: answer, items: items, bytes: bytes),
              let page = try? PersonalTodoPage(answer: kept) else { return nil }
        return (kept, page)
    }

    /// The page is on `key` now. A copy that is not its goes, from the disk too.
    func open(_ key: TasksKernelScopeKey) -> Int {
        var manager: TaskManagerID?
        if case .manager(let id) = key.scope { manager = id }
        let new = Visit(id: nextID(), key: key, manager: manager, ticket: nextID())
        visit = new
        dropIfNotOwned()
        if held == nil { warm() } // one on disk that is not its goes too, once it was read
        return new.id
    }

    /// `manager` is the assistant of the page `opened`, away or not: another one's copy goes. The ticket is what its answers are kept with.
    /// Nil for a page that is not open any more, or was signed out of.
    func confirm(_ manager: TaskManagerID, for opened: Int) -> Int? {
        guard var now = visit, now.id == opened else { return nil }
        if now.manager != manager || now.isOff { now.ticket = nextID() }
        now.manager = manager
        now.isOff = false
        visit = now
        dropIfNotOwned()
        return now.ticket
    }

    /// The module is off for the page `opened`: there is no copy to show again.
    func isOff(for opened: Int) {
        guard visit?.id == opened else { return }
        visit?.isOff = true
        visit?.ticket = nextID()
        drop()
    }

    /// Keeps what was just read, in place of what was kept before, unless it comes too late (`Visit`).
    func keep(_ answer: Data, with ticket: Int, readAt: Date = .now) {
        guard let visit, visit.ticket == ticket, let manager = visit.manager else { return }
        let owner = Owner(visit.key, manager)
        generation &+= 1
        let asked = generation
        Task {
            guard let kept = await Self.cut(answer), generation == asked, self.visit?.ticket == ticket else { return }
            let saved = Saved(owner: owner, readAt: readAt, answer: kept.answer)
            held = (saved, kept.page)
            StateCache.save(Self.name, saved, in: folder)
        }
    }

    /// The groups are gone (Disconnect), nil for all: nothing of theirs is shown or stays on disk, nor what still comes for a page of theirs.
    func forget(groups: Set<String>? = nil) {
        if let open = visit?.key.group, groups?.contains(open) != false { visit = nil }
        generation &+= 1 // also one of theirs that is being cut now
        if let held, let groups, !groups.contains(held.saved.owner.group) { return }
        drop()
    }

    private func dropIfNotOwned() { if let held, visit?.owns(held.saved.owner) == false { drop() } }

    /// Whose copy is on disk is only known once it was read: with none in memory that one goes too.
    private func drop() {
        generation &+= 1
        held = nil
        StateCache.remove(Self.name, in: folder)
    }

    private func nextID() -> Int {
        lastID += 1
        return lastID
    }

    /// Memory is short (P11): the file stays, and is read again when the page opens.
    private func release() { held = nil }
}
#endif
