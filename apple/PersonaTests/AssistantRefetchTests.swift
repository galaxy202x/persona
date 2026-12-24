import Foundation
import Testing
@testable import Persona
import PersonaWire

/// The test's own clock for `TodoStore.Pushes.sleep`: a wait ends only when the test moves time on, either all at once
/// (`advance`) or by the clock's own time (`tick`).
/// A cancelled wait ends at once, as `Task.sleep`'s does.
@MainActor
private final class PushClock {
    private var waiting: [(id: Int, until: Duration, wake: CheckedContinuation<Void, Never>)] = []
    private var cancelled: Set<Int> = []
    private var waits = 0
    private(set) var naps: [Duration] = []
    /// The time since the test began.
    private(set) var now: Duration = .zero
    var sleeping: Int { waiting.count }

    func sleep(_ d: Duration) async throws {
        naps.append(d)
        let until = now + d
        waits += 1
        let id = waits
        await withTaskCancellationHandler {
            await withCheckedContinuation { wake in
                if cancelled.remove(id) != nil { wake.resume() } else { waiting.append((id, until, wake)) }
            }
        } onCancel: {
            Task { @MainActor in self.cancel(id) }
        }
        try Task.checkCancellation()
    }

    private func cancel(_ id: Int) {
        guard let index = waiting.firstIndex(where: { $0.id == id }) else { cancelled.insert(id); return }
        waiting.remove(at: index).wake.resume()
    }

    /// The waits so far are over, however long they were.
    func advance() {
        let woken = waiting
        waiting = []
        for w in woken { w.wake.resume() }
    }

    /// Time moves on by `d`: the waits that end by then are over.
    func tick(_ d: Duration) {
        now += d
        let due = waiting.filter { $0.until <= now }
        waiting.removeAll { $0.until <= now }
        for w in due { w.wake.resume() }
    }
}

@MainActor
private final class Front { var shown = false }

/// A hub whose to-do list moves with `version`, counting the list and revision reads the store makes.
@MainActor
private final class PushedHub {
    var version = 0
    var listReads = 0
    var revisionReads = 0
    /// Whether the list answers carry the revision header (a hub listing `todo_revision`).
    var tagged = false

    var list: [TodoItem] { [TodoItem(id: "v\(version)", title: "Version \(version)")] }
    var tag: String { "r\(version)" }

    /// The next read is held open until `release()` (a read in flight from before a push).
    var holdNext = false
    /// The next read fails, as offline or with a 5xx.
    var failNext = false
    private var held: CheckedContinuation<Void, Never>?

    func release() {
        held?.resume()
        held = nil
    }

    /// The list as it was when the read began.
    func read(_: APIClient, _: String?) async throws -> TodosPage {
        listReads += 1
        let v = version
        if failNext {
            failNext = false
            await Task.yield()
            throw APIError(status: 503, message: "The hub is not answering")
        }
        if holdNext {
            holdNext = false
            await withCheckedContinuation { held = $0 }
        } else {
            await Task.yield() // a read takes a moment
        }
        return TodosPage(list: [TodoItem(id: "v\(v)", title: "Version \(v)")], etag: "e\(v)", revision: tagged ? "r\(v)" : nil)
    }

    func revision(_: APIClient, _ known: String) async throws -> TodoRevisionAnswer {
        revisionReads += 1
        return known == tag ? .unchanged : .changed(tag)
    }
}

/// The Persona page's refetch storm (iOS battery audit): each `todos` push and each task / report feed item read the
/// whole to-do list again (megabytes on a busy hub, up to 17 times a minute), and each direction tree push read the
/// assistant settings and the directions again while one direction's conversation stayed unlisted.
@Suite(.serialized)
@MainActor
struct AssistantRefetchTests {
    private func store(_ hub: PushedHub, clock: PushClock? = nil, revision: Bool = false,
                       shown: @escaping @MainActor () -> Bool = { true }) -> TodoStore {
        var pushes = TodoStore.Pushes(cooldown: .seconds(10), ownerFloor: .seconds(2), hiddenWait: .seconds(30), revisionListed: { revision },
                                      shown: shown, revision: { try await hub.revision($0, $1) })
        if let clock {
            let start = ContinuousClock.now
            pushes.sleep = { try await clock.sleep($0) }
            pushes.now = { start + clock.now }
        }
        return TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {}, read: { try await hub.read($0, $1) },
                         pushes: pushes)
    }

    /// Waits until the pushed reads' loop waits out its cooldown, or is done.
    private func cooling(_ clock: PushClock, _ store: TodoStore) async throws {
        try await waitForRefreshTest { !store.loading && (clock.sleeping == 1 || !store.pushing) }
    }

    /// 51 pushes in six bursts, each changing the list, as a busy Agent's reports do: the first reads at once, each later
    /// burst is one read once the cooldown since the last read is over, and the last list lands once they stop.
    @Test func aBurstOfPushesReadsTheListOncePerCooldownAndLandsTheLast() async throws {
        let hub = PushedHub(), clock = PushClock()
        let store = store(hub, clock: clock)
        defer { store.forget() }
        let api = FakeHub().client
        hub.version = 1
        store.pushed(api: api)
        try await cooling(clock, store)
        #expect(hub.listReads == 1, "the first push reads at once")
        for _ in 0..<5 {
            for _ in 0..<10 {
                hub.version += 1
                store.pushed(api: api)
                await Task.yield()
            }
            try await cooling(clock, store)
            #expect(clock.sleeping == 1, "pushes within the cooldown wait for it")
            clock.tick(.seconds(10))
            try await cooling(clock, store)
        }
        await store.pushesSettled()
        #expect(hub.version == 51)
        #expect(hub.listReads == 6, "51 pushes: one read, then one per burst (was one per push)")
        #expect(store.todos.map(\.id) == ["v51"], "the state once the pushes stop is the latest")
        #expect(clock.naps == Array(repeating: Duration.seconds(10), count: 5))
    }

    /// A minute of pushes, one a second, each changing the list (an Agent reporting steadily): the reads come at 0, 10,
    /// 20, 30, 40 and 50 s and once more after the last push, 7 instead of 60, and that last one has the last list.
    @Test func aMinuteOfPushesReadsOncePerCooldownAndLandsTheLast() async throws {
        let hub = PushedHub(), clock = PushClock()
        let store = store(hub, clock: clock)
        defer { store.forget() }
        let api = FakeHub().client
        var readAt: [Duration] = []
        var seen = 0
        func note() {
            if hub.listReads > seen { readAt.append(clock.now); seen = hub.listReads }
        }
        for _ in 0..<60 {
            hub.version += 1
            store.pushed(api: api)
            try await cooling(clock, store)
            note()
            clock.tick(.seconds(1))
            try await cooling(clock, store)
            note()
        }
        while store.pushing {
            clock.tick(.seconds(1))
            try await cooling(clock, store)
            note()
        }
        #expect(hub.listReads == 7, "60 pushes in a minute read the list \(hub.listReads) times")
        #expect(readAt == [0, 10, 20, 30, 40, 50, 60].map { Duration.seconds($0) })
        #expect(store.todos.map(\.id) == ["v60"], "the state once the pushes stop is the last")
    }

    /// Pushes 4 to 6 s apart, as the phone saw on 12-23 (build 1755 read the whole list for each): the old rule read each
    /// one at once, because a wait of 2 s with no push ended its loop and the next push started over; now one in two waits.
    /// A push more than the cooldown after the last read still reads at once.
    @Test func aPushAfterTheCooldownReadsAtOnceAndOneSoonerWaitsForIt() async throws {
        let hub = PushedHub(), clock = PushClock()
        let store = store(hub, clock: clock)
        defer { store.forget() }
        let api = FakeHub().client
        var readAt: [Duration] = []
        var seen = 0
        func note() {
            if hub.listReads > seen { readAt.append(clock.now); seen = hub.listReads }
        }
        for gap in [0, 5, 4, 6, 5, 4, 6] {
            for _ in 0..<gap {
                clock.tick(.seconds(1))
                try await cooling(clock, store)
                note()
            }
            hub.version += 1
            store.pushed(api: api)
            try await cooling(clock, store)
            note()
        }
        while store.pushing {
            clock.tick(.seconds(1))
            try await cooling(clock, store)
            note()
        }
        // pushes at 0, 5, 9, 15, 20, 24, 30: reads at 0, 10 (for 5 and 9), 20 (15), 30 (20, 24), 40 (30)
        #expect(readAt == [0, 10, 20, 30, 40].map { Duration.seconds($0) }, "\(readAt)")
        #expect(store.todos.map(\.id) == ["v7"])

        // 11 s without a push: the next one reads at once, with no wait.
        for _ in 0..<11 {
            clock.tick(.seconds(1))
            try await cooling(clock, store)
        }
        let naps = clock.naps.count
        hub.version += 1
        store.pushed(api: api)
        try await cooling(clock, store)
        #expect(hub.listReads == 6)
        #expect(clock.naps.count == naps, "nothing waited")
        #expect(store.todos.map(\.id) == ["v8"])
    }

    /// A push that cannot wait (a plan waiting for the owner's Start) reads at once, cooldown or not, and the pushes
    /// waiting for the cooldown are read with it.
    @Test func aPushThatCannotWaitReadsAtOnce() async throws {
        let hub = PushedHub(), clock = PushClock()
        let store = store(hub, clock: clock)
        defer { store.forget() }
        let api = FakeHub().client
        hub.version = 1
        store.pushed(api: api)
        try await cooling(clock, store)
        hub.version = 2
        store.pushed(api: api)
        try await cooling(clock, store)
        #expect(clock.sleeping == 1, "an ordinary push waits for the cooldown")
        hub.version = 3
        store.pushed(api: api, now: true)
        try await waitForRefreshTest { hub.listReads == 2 && !store.loading }
        await store.pushesSettled()
        #expect(hub.listReads == 2, "one read for both")
        #expect(store.todos.map(\.id) == ["v3"])
    }

    /// A task named by a push but missing from the list is read for twice at most (the second after the grace), not
    /// again each time a push names it: the pushes' own reads bring it if it comes.
    @Test func aTaskConfirmedMissingIsNotReadForAgainOnEveryPush() async throws {
        let hub = PushedHub()
        let store = store(hub)
        defer { store.forget() }
        let api = FakeHub().client
        hub.version = 1
        await store.refresh(api: api)
        let before = hub.listReads
        store.ensureTodo("gone", api: api)
        await store.missingSettled() // its two reads, the second after the grace
        let afterFirst = hub.listReads
        #expect(afterFirst == before + 2)
        #expect(store.legacyRefetchDone.contains("gone"))
        for _ in 0..<5 {
            store.ensureTodo("gone", api: api)
            for _ in 0..<20 { await Task.yield() }
        }
        #expect(hub.listReads == afterFirst, "an id confirmed missing is not read for again")
    }

    /// Within 10 s of the owner's own read (a write's confirmation, a pull, a page coming up), pushed reads are kept only
    /// 2 s apart instead of the cooldown: the hub's echo of the owner's write reads at once, an Agent starting on it a
    /// second later within 2 s, and a busy hub's pushes meanwhile at most once per 2 s. After the window, the cooldown.
    @Test func afterTheOwnersReadPushesAreOnlyTwoSecondsApart() async throws {
        let hub = PushedHub(), clock = PushClock()
        let store = store(hub, clock: clock)
        defer { store.forget() }
        let api = FakeHub().client
        var readAt: [Duration] = []
        var seen = 0
        func note() {
            if hub.listReads > seen { readAt.append(clock.now); seen = hub.listReads }
        }
        // a busy hub: a pushed read at 0, so a push before 10 would wait
        hub.version = 1
        store.pushed(api: api)
        try await cooling(clock, store)
        note()
        clock.tick(.seconds(2))
        // the owner acts at 2 (its own read), and the hub echoes the write at once: read at once, 2 s after the last
        hub.version = 2
        await store.refresh(api: api)
        note()
        hub.version = 3
        store.pushed(api: api)
        try await cooling(clock, store)
        note()
        // the Agent starts on it at 3: read at 4, 2 s after the echo's read; a push at 5 is read at 6
        for (at, version) in [(3, 4), (5, 5)] {
            while clock.now < .seconds(at) {
                clock.tick(.seconds(1))
                try await cooling(clock, store)
                note()
            }
            hub.version = version
            store.pushed(api: api)
            try await cooling(clock, store)
            note()
        }
        while store.pushing {
            clock.tick(.seconds(1))
            try await cooling(clock, store)
            note()
        }
        #expect(readAt == [0, 2, 2, 4, 6].map { Duration.seconds($0) }, "\(readAt)")
        #expect(store.todos.map(\.id) == ["v5"])
        // at 13 the window (to 12) is over: a push waits for the cooldown since the pushed read at 6, to 16
        while clock.now < .seconds(13) {
            clock.tick(.seconds(1))
            try await cooling(clock, store)
        }
        hub.version = 6
        store.pushed(api: api)
        try await cooling(clock, store)
        #expect(clock.sleeping == 1 && clock.naps.last == .seconds(3), "after the window a push waits for the cooldown")
        clock.tick(.seconds(3))
        await store.pushesSettled()
        #expect(store.todos.map(\.id) == ["v6"])
    }

    /// The owner reading while a push waits out the cooldown: their read starts after the push and covers it, so the
    /// push reads nothing more and stops waiting.
    @Test func theOwnersReadCoversAPushWaitingForTheCooldown() async throws {
        let hub = PushedHub(), clock = PushClock()
        let store = store(hub, clock: clock)
        defer { store.forget() }
        let api = FakeHub().client
        hub.version = 1
        store.pushed(api: api)
        try await cooling(clock, store)
        clock.tick(.seconds(1))
        hub.version = 2
        store.pushed(api: api)
        try await cooling(clock, store)
        #expect(clock.sleeping == 1, "the push waits for the cooldown")
        await store.refresh(api: api) // the owner
        try await waitForRefreshTest { !store.pushing && !store.loading } // fails here if the push still waited
        #expect(hub.listReads == 2, "the first push's read and the owner's; the waiting push read nothing more")
        #expect(clock.sleeping == 0)
        #expect(store.todos.map(\.id) == ["v2"])
    }

    /// The owner pulling while a push waits out the cooldown and an older read is still in flight: the pull reads anew
    /// after that read, so the pushed change lands; joining the older read would have dropped it.
    @Test func thePullThatCoversAWaitingPushReadsAfterAnOlderReadInFlight() async throws {
        let hub = PushedHub(), clock = PushClock()
        let store = store(hub, clock: clock)
        defer { store.forget() }
        let api = FakeHub().client
        hub.version = 1
        store.pushed(api: api)
        try await cooling(clock, store)
        clock.tick(.seconds(1))
        // an automatic read (a reconnect) begins and is held, then the hub pushes a change
        hub.holdNext = true
        let older = store.reloadAutomatically(api: api)
        try await waitForRefreshTest { store.loading }
        hub.version = 2
        store.pushed(api: api)
        try await waitForRefreshTest { clock.sleeping == 1 }
        // the owner pulls: it must not stand on the read that began before the push
        let pull = Task { await store.refresh(api: api) }
        for _ in 0..<20 { await Task.yield() }
        hub.release()
        await older.value
        await pull.value
        try await waitForRefreshTest { !store.pushing && !store.loading }
        #expect(store.todos.map(\.id) == ["v2"], "the pushed change landed")
    }

    /// The owner's read that took over a push waiting for the cooldown fails (offline, a 5xx): the push is put back and
    /// read again, so its change lands without waiting for another push.
    @Test func aFailedOwnerReadPutsTheTakenOverPushBack() async throws {
        let hub = PushedHub(), clock = PushClock()
        let store = store(hub, clock: clock)
        defer { store.forget() }
        let api = FakeHub().client
        hub.version = 1
        store.pushed(api: api)
        try await cooling(clock, store)
        clock.tick(.seconds(1))
        hub.version = 2
        store.pushed(api: api)
        try await cooling(clock, store)
        #expect(clock.sleeping == 1, "the push waits for the cooldown")
        hub.failNext = true
        await store.refresh(api: api) // the owner, at 1: the read fails
        #expect(store.todos.map(\.id) == ["v1"], "the failed read changed nothing")
        #expect(store.pushing, "the push it took over is back")
        try await cooling(clock, store)
        clock.tick(.seconds(2)) // within the owner's window: 2 s after the pushed read at 0
        try await waitForRefreshTest { !store.pushing && !store.loading }
        #expect(store.todos.map(\.id) == ["v2"], "the pushed change landed after all")
    }

    /// A read begun before the takeover settles nothing: here it ends well, the owner's own read then fails, and the push
    /// it took over is read again.
    @Test func aReadBegunBeforeTheTakeoverDoesNotSettleThePush() async throws {
        let hub = PushedHub(), clock = PushClock()
        let store = store(hub, clock: clock)
        defer { store.forget() }
        let api = FakeHub().client
        hub.version = 1
        store.pushed(api: api)
        try await cooling(clock, store)
        clock.tick(.seconds(1))
        // an automatic read (a reconnect) begins and is held; then the hub pushes a change, which waits for the cooldown
        hub.holdNext = true
        let older = store.reloadAutomatically(api: api)
        try await waitForRefreshTest { store.loading }
        hub.version = 2
        store.pushed(api: api)
        try await waitForRefreshTest { clock.sleeping == 1 }
        // the owner pulls: a read after the held one, which fails
        hub.failNext = true
        let pull = Task { await store.refresh(api: api) }
        for _ in 0..<20 { await Task.yield() }
        hub.release() // the older read ends well, with the list from before the push
        await older.value
        await pull.value
        #expect(store.todos.map(\.id) == ["v1"], "the older read had the list from before the push")
        #expect(store.pushing, "the push it took over is back")
        try await cooling(clock, store)
        clock.tick(.seconds(2)) // within the owner's window: 2 s after the pushed read at 0
        try await waitForRefreshTest { !store.pushing && !store.loading } // the push, put back, read it
        #expect(store.todos.map(\.id) == ["v2"], "the pushed change landed after all")
    }

    /// The owner's read that took a push over is thrown away (the owner changed something meanwhile, here a to-do ticked
    /// while it was out): the push is read again, as after a failure.
    @Test func anOwnerReadThrownAwayPutsTheTakenOverPushBack() async throws {
        let hub = PushedHub(), clock = PushClock()
        let store = store(hub, clock: clock)
        defer { store.forget() }
        let api = FakeHub().client
        hub.version = 1
        store.pushed(api: api)
        try await cooling(clock, store)
        clock.tick(.seconds(1))
        hub.version = 2
        store.pushed(api: api)
        try await cooling(clock, store)
        #expect(clock.sleeping == 1, "the push waits for the cooldown")
        // the owner pulls (held), and ticks a to-do before it answers: its answer is thrown away
        hub.holdNext = true
        let pull = Task { await store.refresh(api: api) }
        try await waitForRefreshTest { store.loading }
        let row = try #require(store.todos.first)
        _ = store.toggleDone(row, done: true, api: api, onFailure: { _ in })
        hub.release()
        await pull.value
        #expect(store.pushing, "the push it took over is back")
        try await cooling(clock, store)
        clock.tick(.seconds(2))
        try await waitForRefreshTest { !store.pushing && !store.loading } // the push, put back, read it
        #expect(store.todos.map(\.id) == ["v2"], "the pushed change landed after all")
    }

    /// When the owner's read that took the push over succeeds, nothing more is read for it.
    @Test func aSucceededOwnerReadSettlesTheTakenOverPush() async throws {
        let hub = PushedHub(), clock = PushClock()
        let store = store(hub, clock: clock)
        defer { store.forget() }
        let api = FakeHub().client
        hub.version = 1
        store.pushed(api: api)
        try await cooling(clock, store)
        clock.tick(.seconds(1))
        hub.version = 2
        store.pushed(api: api)
        try await cooling(clock, store)
        await store.refresh(api: api)
        try await waitForRefreshTest { !store.pushing && !store.loading }
        #expect(hub.listReads == 2 && store.todos.map(\.id) == ["v2"])
        hub.failNext = true
        await store.refresh(api: api) // a later failed read owes nothing any more
        for _ in 0..<20 { await Task.yield() }
        #expect(!store.pushing, "no push was put back")
    }

    /// The app's own reads (a reconnect, the due list's day boundary) are not the owner's: the next push still waits.
    @Test func theAppsOwnReadsDoNotLetAPushSkipTheCooldown() async throws {
        let hub = PushedHub(), clock = PushClock()
        let store = store(hub, clock: clock)
        defer { store.forget() }
        let api = FakeHub().client
        hub.version = 1
        store.pushed(api: api)
        try await cooling(clock, store)
        clock.tick(.seconds(2))
        await store.reloadAutomatically(api: api).value
        await store.refreshAutomatically(api: api)
        clock.tick(.seconds(1))
        hub.version = 2
        store.pushed(api: api)
        try await cooling(clock, store)
        #expect(clock.sleeping == 1, "the push waits for the cooldown since the pushed read at 0")
        #expect(clock.naps.last == .seconds(7))
        clock.tick(.seconds(7))
        await store.pushesSettled()
        #expect(store.todos.map(\.id) == ["v2"])
    }

    /// Agents' approval, question and plan-approval cards come as `interaction` pushes: each is on the model as its push
    /// is handled, and none starts a read of the to-do list or waits for one, so the list's cooldown never holds them.
    @Test func aCardsPushStartsNoListReadAndIsShownAtOnce() {
        let model = AppModel()
        let store = TodoStore.shared
        let readsBefore = store.readsBegun, pushingBefore = store.pushing
        for (id, kind) in [("approve", InteractionKind.permission), ("ask", .question), ("plan", .plan)] {
            let card = Interaction(id: "cooldown-" + id, machineID: "m", sessionID: "s", kind: kind)
            model.handle(.interaction(card), group: "")
            #expect(model.interactions[card.uid] != nil, "\(kind) is on the model at once")
        }
        #expect(store.readsBegun == readsBefore, "no read of the list began")
        #expect(store.pushing == pushingBefore, "no pushed read was asked for")
    }

    /// The Persona page coming back reads what waited at once, even within the cooldown; one that went behind during
    /// the cooldown holds the read until it is back (or the hidden wait ends).
    @Test func thePagesComingBackReadWhatWaitedAtOnce() async throws {
        let hub = PushedHub(), clock = PushClock(), front = Front()
        front.shown = true
        let store = store(hub, clock: clock, shown: { front.shown })
        defer { store.forget() }
        let api = FakeHub().client
        hub.version = 1
        store.pushed(api: api)
        try await cooling(clock, store)
        #expect(hub.listReads == 1)
        // read at 0; the page goes behind at 2; a push at 3; the page is back at 6: read then, not at 10
        clock.tick(.seconds(2))
        front.shown = false
        clock.tick(.seconds(1))
        hub.version = 2
        store.pushed(api: api)
        try await cooling(clock, store)
        clock.tick(.seconds(3))
        try await cooling(clock, store)
        #expect(hub.listReads == 1, "behind: nothing read yet")
        front.shown = true
        store.shownChanged()
        try await waitForRefreshTest { hub.listReads == 2 && !store.loading }
        #expect(clock.now == .seconds(6), "read as the page came back")
        #expect(store.todos.map(\.id) == ["v2"])

        // a push during the cooldown, the page goes behind before it is over: the read waits for the page
        hub.version = 3
        store.pushed(api: api)
        try await cooling(clock, store)
        front.shown = false
        clock.tick(.seconds(10))
        try await cooling(clock, store)
        #expect(hub.listReads == 2, "the cooldown is over, but the page is behind")
        front.shown = true
        store.shownChanged()
        try await waitForRefreshTest { hub.listReads == 3 && !store.loading }
        await store.pushesSettled()
        #expect(store.todos.map(\.id) == ["v3"])
    }

    /// With `todo_revision`, a push whose revision did not move reads nothing; one that moved reads the list once.
    @Test func anUnchangedRevisionReadsNoList() async throws {
        let hub = PushedHub(), clock = PushClock()
        hub.tagged = true
        let store = store(hub, clock: clock, revision: true)
        defer { store.forget() }
        let api = FakeHub().client
        hub.version = 1
        await store.refresh(api: api) // the page's own read: the rows and their revision
        #expect(store.revision == "r1")
        for _ in 0..<20 {
            store.pushed(api: api)
            try await cooling(clock, store)
            clock.advance()
            await store.pushesSettled()
        }
        #expect(hub.listReads == 1, "nothing changed: no push read the list")
        #expect(hub.revisionReads == 20)

        hub.version = 2
        store.pushed(api: api)
        try await cooling(clock, store)
        clock.advance()
        await store.pushesSettled()
        #expect(hub.listReads == 2)
        #expect(store.todos.map(\.id) == ["v2"])
        #expect(store.revision == "r2")
    }

    /// The revision asked before the list stands for the list when the list's answer names none (a write raced it).
    @Test func theAskedRevisionStandsInForAnUntaggedList() async throws {
        let hub = PushedHub(), clock = PushClock()
        let store = store(hub, clock: clock, revision: true)
        defer { store.forget() }
        let api = FakeHub().client
        hub.version = 1
        hub.tagged = true
        await store.refresh(api: api)
        hub.tagged = false
        hub.version = 2
        store.pushed(api: api)
        try await cooling(clock, store)
        clock.advance()
        await store.pushesSettled()
        #expect(store.revision == "r2")
        #expect(store.todos.map(\.id) == ["v2"])
    }

    /// While the Persona tab is not in front, pushes wait for it; as it comes back the latest list is read once.
    @Test func pushesWhileThePagesAreHiddenAreReadOnceTheyComeBack() async throws {
        let hub = PushedHub(), front = Front()
        let store = store(hub, shown: { front.shown })
        defer { store.forget() }
        let api = FakeHub().client
        for _ in 0..<20 {
            hub.version += 1
            store.pushed(api: api)
            await Task.yield()
        }
        for _ in 0..<50 { await Task.yield() }
        #expect(hub.listReads == 0, "hidden: nothing read yet")
        front.shown = true
        store.shownChanged()
        try await waitForRefreshTest { hub.listReads == 1 && !store.loading }
        #expect(store.todos.map(\.id) == ["v20"])
        store.forget()
    }

    /// The owner's own reads never wait for the pushes' cooldown.
    @Test func aManualReadDoesNotWaitForTheCooldown() async throws {
        let hub = PushedHub(), clock = PushClock()
        let store = store(hub, clock: clock)
        defer { store.forget() }
        let api = FakeHub().client
        hub.version = 1
        store.pushed(api: api)
        try await cooling(clock, store)
        hub.version = 2
        await store.refresh(api: api)
        #expect(hub.listReads == 2)
        #expect(store.todos.map(\.id) == ["v2"])
        clock.advance()
        await store.pushesSettled()
    }
}

/// The direction tree's pushes: a direction whose conversation the settings never list reads them again once, not on
/// every push.
@Suite(.serialized)
@MainActor
struct DirectionTreeRereadTests {
    private func model(_ hub: FakeHub) throws -> AppModel {
        let transport = try #require(hub.client.transport)
        let folder = FileManager.default.temporaryDirectory.appending(path: "direction-reread-" + UUID().uuidString)
        let model = AppModel(stateFolder: folder)
        model.linkHooksForTests = (transport: transport, socket: { SyncSocket() })
        model.connectOnly(.demo)
        return model
    }

    @Test func anUnlistedDirectionReadsTheSettingsOnce() async throws {
        let chosen = UserDefaults.standard.object(forKey: "assistant.current")
        defer { UserDefaults.standard.set(chosen, forKey: "assistant.current") }
        let zone = TimeZone.current.identifier
        let hub = FakeHub()
        // "archived" leads a direction, but its conversation is not among the page's (archived, or on another computer).
        hub.on("GET", "/api/v1/assistant", json: #"""
        {"machine_id":"box","launcher":"claude","cwd":"/a","conversations":[],"main":"main",
         "timezone":"\#(zone)","leaders":["archived"]}
        """#)
        hub.on("GET", "/api/v1/assistant/leaders", json: #"{"leaders":[{"id":"archived","name":"Archived"}]}"#)
        hub.on("GET", "/api/v1/assistant/directions/tree", json: #"""
        {"directions":[{"id":"archived","name":"Archived","counts":{},"tasks":[]}]}
        """#)
        let model = try model(hub)
        await model.refreshAssistant()
        let settled = hub.sent("GET", "/api/v1/assistant").count
        let leaders = hub.sent("GET", "/api/v1/assistant/leaders").count
        for _ in 0..<20 { await model.refreshDirectionTree() }
        #expect(hub.sent("GET", "/api/v1/assistant/directions/tree").count >= 20)
        #expect(hub.sent("GET", "/api/v1/assistant").count == settled + 1,
                "20 tree pushes: one settings read for the unlisted direction (was one per push)")
        #expect(hub.sent("GET", "/api/v1/assistant/leaders").count == leaders + 1)

        hub.on("GET", "/api/v1/assistant/directions/tree", json: #"""
        {"directions":[{"id":"archived","name":"Archived","counts":{},"tasks":[]},
                       {"id":"fresh","name":"Fresh","counts":{},"tasks":[]}]}
        """#)
        await model.refreshDirectionTree()
        await model.refreshDirectionTree()
        #expect(hub.sent("GET", "/api/v1/assistant").count == settled + 2, "a new direction is read for, once")
    }
}
