#if os(iOS)
import Foundation
import HealthKit
import os
import PersonaWire

/// Where the watched types' snapshots live (#13740). One actor writes them, so a background wake and a foreground
/// catch-up never write the same file at once. Files are protected `untilFirstUserAuthentication`, like the summary
/// snapshot (`HealthSnapshotStore`): readable after the first unlock, including while the phone is locked again, and
/// excluded from backups.
nonisolated protocol HealthSampleStoring: Sendable {
    func load(_ name: String) async -> HealthSampleSnapshot?
    func loadForRefresh(_ name: String) async throws -> HealthSampleSnapshot?
    @discardableResult
    func save(_ snapshot: HealthSampleSnapshot) async -> Bool
    func remove(_ name: String) async
}

extension HealthSampleStoring {
    nonisolated func loadForRefresh(_ name: String) async throws -> HealthSampleSnapshot? { await load(name) }
}

actor HealthSampleStore: HealthSampleStoring {
    static let shared = HealthSampleStore()
    private static let log = Logger(subsystem: "persona", category: "health-snapshot")

    let directory: URL
    private let files = FileManager.default

    init(directory: URL = URL.applicationSupportDirectory.appending(path: "health-snapshot/samples", directoryHint: .isDirectory)) {
        self.directory = directory
    }

    /// Names come from `HealthCatalog` (lowercase letters, digits and `_`), never from the caller directly.
    private func file(_ name: String) -> URL { directory.appending(path: "\(name).json") }

    func load(_ name: String) async -> HealthSampleSnapshot? {
        do {
            return try await loadForRefresh(name)
        } catch {
            return nil // Already diagnosed. A locked read can only use a readable snapshot.
        }
    }

    func loadForRefresh(_ name: String) async throws -> HealthSampleSnapshot? {
        do {
            let data = try Data(contentsOf: file(name))
            let decoder = JSONDecoder()
            decoder.dateDecodingStrategy = .iso8601
            return try decoder.decode(HealthSampleSnapshot.self, from: data)
        } catch CocoaError.fileReadNoSuchFile {
            return nil // Not watched yet.
        } catch is DecodingError {
            Self.log.error("Could not decode the sample snapshot")
        } catch {
            Self.log.error("Could not read the sample snapshot")
            throw error // A transient read failure must not overwrite a good snapshot.
        }
        return nil
    }

    @discardableResult
    func save(_ snapshot: HealthSampleSnapshot) -> Bool {
        do {
            if !files.fileExists(atPath: directory.path) {
                try files.createDirectory(at: directory, withIntermediateDirectories: true,
                                          attributes: [.protectionKey: FileProtectionType.completeUntilFirstUserAuthentication])
            }
            var folder = directory
            var excluded = URLResourceValues()
            excluded.isExcludedFromBackup = true
            try folder.setResourceValues(excluded)
            let encoder = JSONEncoder()
            encoder.dateEncodingStrategy = .iso8601
            var url = file(snapshot.name)
            try encoder.encode(snapshot).write(to: url, options: [.atomic, .completeFileProtectionUntilFirstUserAuthentication])
            try url.setResourceValues(excluded)
            return true
        } catch {
            Self.log.error("Could not save the sample snapshot")
            return false
        }
    }

    func remove(_ name: String) {
        do {
            try files.removeItem(at: file(name))
        } catch CocoaError.fileNoSuchFile {
            return
        } catch {
            Self.log.error("Could not remove the sample snapshot")
        }
    }
}

/// A wake arriving after the current query started may describe newer changes. Run one trailing
/// pass for all callers waiting on that query, and let each caller await its own pass's result.
@MainActor
final class HealthSampleRefreshQueue {
    /// Each caller owns one wait. Cancelling the caller ends its stream, just like expiring its lease.
    @MainActor struct Waiter {
        fileprivate let stream: AsyncStream<Bool>
        fileprivate let withdraw: @MainActor () -> Void

        func cancel() { withdraw() }

        var value: Bool {
            get async {
                defer { withdraw() }
                guard !Task.isCancelled else { return false }
                for await result in stream { return !Task.isCancelled && result }
                return false
            }
        }
    }

    @MainActor private final class Pass {
        let work: @MainActor () async -> Bool
        var waiters: [UUID: AsyncStream<Bool>.Continuation] = [:]
        var task: Task<Void, Never>?

        init(work: @escaping @MainActor () async -> Bool) { self.work = work }

        func finish(_ result: Bool) {
            for waiter in waiters.values {
                waiter.yield(result)
                waiter.finish()
            }
            waiters.removeAll()
            task = nil
        }
    }

    private var active: [UInt64: Pass] = [:]
    private var queued: [UInt64: Pass] = [:]

    func enqueue(_ generation: UInt64, work: @escaping @MainActor () async -> Bool) -> Waiter {
        let pass = queued[generation] ?? Pass(work: work)
        let id = UUID()
        let pair = AsyncStream<Bool>.makeStream()
        pass.waiters[id] = pair.continuation
        if active[generation] == nil {
            start(pass, generation: generation)
        } else {
            // No task exists until promotion. Dropping the last waiter removes the queued pass immediately.
            queued[generation] = pass
        }
        return Waiter(stream: pair.stream) { [weak self, weak pass] in
            guard let self, let pass, let waiter = pass.waiters.removeValue(forKey: id) else { return }
            waiter.finish()
            guard pass.waiters.isEmpty else { return }
            if self.queued[generation] === pass { self.queued[generation] = nil }
            // Keep an active pass in place until its query stops, so a new wake cannot race its writes.
            pass.task?.cancel()
        }
    }

    private func start(_ pass: Pass, generation: UInt64) {
        active[generation] = pass
        pass.task = Task { @MainActor in
            var success = false
            if !Task.isCancelled { success = await pass.work() }
            guard self.active[generation] === pass else { return }
            self.active[generation] = nil
            pass.finish(success && !Task.isCancelled)
            if let next = self.queued.removeValue(forKey: generation) {
                self.start(next, generation: generation)
            }
        }
    }

    func cancel(_ generation: UInt64) {
        queued.removeValue(forKey: generation)?.finish(false)
        if let pass = active.removeValue(forKey: generation) {
            pass.task?.cancel()
            pass.finish(false)
        }
    }
}

/// Keeps the watched types' snapshots current (#13740): an `HKObserverQuery` per type, set up at launch where HealthKit
/// wants it for a background wake, and HealthKit background delivery in a build signed with it
/// (`WorkoutReports.deliversInBackground`, config.json `app.health_background_delivery`). A wake reads what is new since
/// the snapshot's anchor and merges it in. A locked iPhone cannot read HealthKit at all: a wake then reads nothing and
/// the samples saved in the meantime arrive with the next wake or foreground catch-up after an unlock.
@MainActor
final class HealthSampleWatcher {
    static let shared = HealthSampleWatcher(isLoaded: { HealthBackgroundEligibility.shared.isEligibleForActiveScope })
    private let isLoaded: () -> Bool
    /// Every watched type can wake the app; keep the number of observers reasonable.
    static let maximumTypes = 40
    /// Foreground catch-ups run at most this often.
    static let foregroundInterval: TimeInterval = 5 * 60
    private static let watchedKey = "health.watchedTypes"
    private nonisolated static let log = Logger(subsystem: "persona", category: "health-watch") // also from HealthKit's queue

    private let health = HKHealthStore()
    private let store: any HealthSampleStoring
    private let defaults: UserDefaults
    private let isHealthDataAvailable: () -> Bool
    private let isUnlocked: @MainActor () -> Bool
    typealias PageReader = @MainActor (HealthCatalog.Entry, Date, Data?, Int, HKHealthStore) async throws -> HealthRecords.Page
    private let readPage: PageReader
    private let deliveryCoordinator: HealthBackgroundDeliveryCoordinator
    private let pendingStore: HealthPendingRefreshStore
    private var observers: [String: HKObserverQuery] = [:]
    private(set) var activeTypes: Set<String> = []
    private var observerGenerations: [String: UInt64] = [:]
    private var nextGeneration: UInt64 = 0
    private var deliveryTask: Task<Void, Never>?
    private let refreshes = HealthSampleRefreshQueue()
    private var lastForeground: Date?
    /// HealthKit turned background delivery down for at least one type although the build has it.
    private(set) var backgroundRefused = false

    /// Off in tests: no HealthKit observer runs there.
    private let registersObservers: Bool

    var isObserving: Bool { !activeTypes.isEmpty }

    /// Awaits any in-flight serialized subscription mutations sent to `HealthBackgroundDeliveryCoordinator`.
    func flushDeliveryChanges() async {
        await deliveryTask?.value
    }

    init(
        store: any HealthSampleStoring = HealthSampleStore.shared,
        defaults: UserDefaults = .standard,
        registersObservers: Bool = true,
        isLoaded: @escaping () -> Bool = { true },
        isHealthDataAvailable: @escaping () -> Bool = { HKHealthStore.isHealthDataAvailable() },
        deliveryCoordinator: HealthBackgroundDeliveryCoordinator = .shared,
        pendingStore: HealthPendingRefreshStore = .shared,
        isUnlocked: @escaping @MainActor () -> Bool = { HealthDataLock.isProtectedDataAvailable() },
        readPage: @escaping PageReader = { entry, start, anchor, limit, health in
            try await HealthRecords.readPage(entry: entry, start: start, end: nil, anchor: anchor, limit: limit, store: health)
        }
    ) {
        self.isLoaded = isLoaded
        self.store = store
        self.defaults = defaults
        self.registersObservers = registersObservers
        self.isHealthDataAvailable = isHealthDataAvailable
        self.deliveryCoordinator = deliveryCoordinator
        self.pendingStore = pendingStore
        self.isUnlocked = isUnlocked
        self.readPage = readPage
    }

    nonisolated static func subscriberID(for name: String) -> String {
        "health-sample-watcher.\(name)"
    }

    /// The watched type names, in the order they were added. A small list that rarely changes, read synchronously at launch.
    var watched: [String] { defaults.stringArray(forKey: Self.watchedKey) ?? [] }

    /// Background delivery is on: the build has it and HealthKit did not refuse it.
    var deliversInBackground: Bool { WorkoutReports.deliversInBackground && !backgroundRefused }

    /// From `application(_:didFinishLaunchingWithOptions:)`: observers have to be registered again on every launch.
    func start() {
        guard isLoaded() else {
            // Suspend delivery without unwatching types or discarding their anchors.
            for name in Array(activeTypes) { stopObserving(name) }
            lastForeground = nil
            return
        }
        guard isHealthDataAvailable() else { return }
        for name in watched { observe(name) }
    }

    /// Adds (or with `stop`, removes) types; returns the watched list afterwards. Added types are read right away.
    @discardableResult
    func set(_ names: [String], stop: Bool) async -> [String] {
        guard isLoaded() else { return watched }
        var list = watched
        if stop {
            list.removeAll(where: names.contains)
            // Publish the stop before suspending so a concurrent cold catch-up cannot register the type again.
            defaults.set(list, forKey: Self.watchedKey)
            for name in names { stopObserving(name) }
            await pendingStore.clear(sampleTypes: names)
            for name in names where !watched.contains(name) { await store.remove(name) }
        } else {
            for name in names where !list.contains(name) && list.count < Self.maximumTypes { list.append(name) }
            defaults.set(list, forKey: Self.watchedKey)
            for name in names where watched.contains(name) {
                observe(name)
                await catchUp(name)
            }
        }
        return watched
    }

    /// When Persona comes to the front: catch every watched type up (throttled).
    func foreground(now: Date = Date()) async {
        guard isLoaded(), isUnlocked() else { return }
        if let lastForeground, now.timeIntervalSince(lastForeground) < Self.foregroundInterval { return }
        lastForeground = now
        var complete = true
        for name in watched {
            guard !Task.isCancelled, isLoaded(), isUnlocked() else {
                complete = false
                break
            }
            if !(await catchUp(name, now: now)) { complete = false }
        }
        if !complete, lastForeground == now { lastForeground = nil }
    }

    private func observe(_ name: String) {
        guard isLoaded(), !activeTypes.contains(name), let entry = HealthCatalog.entry(named: name),
              let type = HealthCatalog.objectType(entry) as? HKSampleType else { return }
        activeTypes.insert(name)
        nextGeneration &+= 1
        let generation = nextGeneration
        observerGenerations[name] = generation
        if registersObservers {
            // HealthKit retries a wake whose completion is never called, so it is called whatever the catch-up did.
            let query = HKObserverQuery(sampleType: type, predicate: nil) { @Sendable [weak self] _, completion, failure in
                let done = HealthWakeDone(completion)
                if failure != nil { Self.log.error("Health observer query failed") }
                Task { @MainActor in
                    defer { done.call() }
                    guard let self, self.observerGenerations[name] == generation else { return }
                    await self.handleObserverWake(name: name)
                }
            }
            observers[name] = query
            health.execute(query)
        }
        guard registersObservers || deliveryCoordinator !== HealthBackgroundDeliveryCoordinator.shared else { return }
        let coordinator = deliveryCoordinator
        let subscriber = Self.subscriberID(for: name)
        let previous = deliveryTask
        deliveryTask = Task { [weak self] in
            await previous?.value
            let ok = await coordinator.subscribe(subscriberID: subscriber, type: type, frequency: .immediate)
            guard let self, self.observerGenerations[name] == generation, self.activeTypes.contains(name) else { return }
            if !ok { self.backgroundRefused = true }
        }
    }

    func handleObserverWake(
        name: String,
        isDataAvailable: @escaping @Sendable () -> Bool = HealthDataLock.isProtectedDataAvailable,
        catchUpOverride: (@MainActor (String) async -> Bool)? = nil,
        refreshSummary: @MainActor () async -> Bool = {
            await HealthTool.refreshSnapshot(allowPrompt: false) != nil
        },
        syncOfflineCache: @MainActor () async -> Void = {
            await HealthOfflineCacheSync.syncCurrentSnapshot()
        },
        markLockedWake: (@MainActor (_ summary: Bool, _ sampleTypes: [String]) async -> Void)? = nil
    ) async {
        guard isLoaded() else { return }
        let recordLockedWake: @MainActor (_ summary: Bool, _ sampleTypes: [String]) async -> Void = { summary, sampleTypes in
            if let markLockedWake {
                await markLockedWake(summary, sampleTypes)
            } else {
                _ = await HealthBackgroundRefreshTask.markLockedWake(
                    summary: summary,
                    sampleTypes: sampleTypes,
                    store: self.pendingStore
                )
            }
        }
        guard isDataAvailable() else {
            await recordLockedWake(true, [name])
            return
        }
        let caughtUp = if let catchUpOverride {
            await catchUpOverride(name)
        } else {
            await catchUp(name)
        }
        if caughtUp {
            await pendingStore.clear(sampleTypes: [name])
        } else if !isDataAvailable() {
            await recordLockedWake(true, [name])
            return
        }
        // The summary's locked-phone snapshot too; throttled and coalesced inside HealthTool.
        if await refreshSummary() {
            await pendingStore.clear(summary: true)
            await syncOfflineCache()
        } else if !isDataAvailable() {
            await recordLockedWake(true, [])
        }
    }

    private func stopObserving(_ name: String) {
        guard activeTypes.remove(name) != nil else { return }
        if let generation = observerGenerations.removeValue(forKey: name) {
            refreshes.cancel(generation)
        }
        if activeTypes.isEmpty { backgroundRefused = false }
        if let query = observers.removeValue(forKey: name) {
            health.stop(query)
        }
        guard registersObservers || deliveryCoordinator !== HealthBackgroundDeliveryCoordinator.shared else { return }
        if let entry = HealthCatalog.entry(named: name), let type = HealthCatalog.objectType(entry) {
            let coordinator = deliveryCoordinator
            let subscriber = Self.subscriberID(for: name)
            let previous = deliveryTask
            deliveryTask = Task {
                await previous?.value
                await coordinator.unsubscribe(subscriberID: subscriber, type: type)
            }
        }
    }

    /// Reads what is new since the snapshot's anchor and merges it in. Does nothing while the phone is locked: HealthKit
    /// cannot be read then, and the previous snapshot stays as it is.
    @discardableResult
    func catchUp(_ name: String, now: Date = Date()) async -> Bool {
        guard !Task.isCancelled, isLoaded(), isUnlocked() else { return false }
        // A pending wake can restore eligibility from disk before launch calls start() a second time.
        if observerGenerations[name] == nil {
            guard watched.contains(name), isHealthDataAvailable() else { return false }
            observe(name)
        }
        guard let generation = observerGenerations[name], let entry = HealthCatalog.entry(named: name) else { return false }
        let waiter = refreshes.enqueue(generation) {
            await self.refresh(entry, generation: generation, now: now)
        }
        let lease = BackgroundTaskLease.begin(named: "health-sample-refresh") { waiter.cancel() }
        defer { lease.end() }
        return await waiter.value
    }

    private func refresh(_ entry: HealthCatalog.Entry, generation: UInt64, now: Date) async -> Bool {
        let name = entry.name
        @MainActor func eligible() -> Bool {
            !Task.isCancelled && isLoaded() && observerGenerations[name] == generation && isUnlocked()
        }
        guard eligible() else { return false }
        let previous: HealthSampleSnapshot?
        do {
            previous = try await store.loadForRefresh(name)
        } catch {
            return false
        }
        let keepAfter = now.addingTimeInterval(-Double(HealthSampleSnapshot.keepDays) * 86400)
        var anchor = previous?.anchor
        // A fresh baseline replaces the previous window, including rows deleted since the last read.
        var samples: [HealthStoredSample] = anchor == nil ? [] : (previous?.samples ?? [])
        let pageSize = 500
        for index in 0..<10 {
            guard eligible() else { return false }
            let page: HealthRecords.Page
            do {
                page = try await readPage(entry, keepAfter, anchor, pageSize, health)
            } catch is CancellationError {
                return false
            } catch let failure as ToolFailure where failure.kind == .invalidArgument && anchor != nil && index == 0 {
                // Only the watcher owns this cursor. External callers must explicitly restart their own windows.
                Self.log.error("Invalid stored sample anchor. Rebuilding the snapshot.")
                anchor = nil
                samples = []
                continue
            } catch {
                Self.log.error("Sample refresh query failed. Retaining the previous snapshot.")
                return false
            }
            samples = HealthSampleSnapshot.merged(samples, added: page.samples, deleted: Set(page.deleted), keepAfter: keepAfter)
            anchor = page.anchor
            if !page.mayHaveMore(limit: pageSize) { break }
        }
        guard eligible() else { return false }
        let snapshot = HealthSampleSnapshot(name: name, asOf: now, anchor: anchor, samples: samples)
        return await store.save(snapshot)
    }
}

/// HealthKit's completion for one background wake, carried to the main actor that calls it.
private nonisolated final class HealthWakeDone: @unchecked Sendable {
    private let completion: () -> Void
    init(_ completion: @escaping () -> Void) { self.completion = completion }
    func call() { completion() }
}
#endif
