#if os(iOS)
import Foundation
import HealthKit
import PersonaWire
import Testing
@testable import Persona

/// Synthetic results only. No HealthKit queries or authorization requests run.
@MainActor
struct HealthSampleRecoveryTests {
    private let row = HealthStoredSample(id: "sample", end: Date(timeIntervalSince1970: 60), json: .object([:]))

    @Test func malformedArchiveCannotRestartAnIncrementalRead() throws {
        #expect(try HealthRecords.decodeAnchor(nil) == nil)
        #expect(throws: ToolFailure.self) {
            _ = try HealthRecords.decodeAnchor(Data("invalid".utf8))
        }
    }

    @Test func emptyFirstPageRecoversOnlyACompleteWindowWithoutInventingACursor() async throws {
        let rows = [row]
        let missing = HealthRecords.Page(samples: [], deleted: [], anchor: nil)
        let recovered = try await HealthRecords.checkedPage(missing, previous: nil, limit: 1) { rows }
        #expect(recovered.samples == rows)
        #expect(recovered.recovery == .missingAnchor)
        #expect(recovered.anchor == nil)
        #expect(!recovered.mayHaveMore(limit: 1))

        let empty = HealthRecords.Page(samples: [], deleted: [], anchor: Data([1]))
        let mismatch = try await HealthRecords.checkedPage(empty, previous: nil, limit: 1) { rows }
        #expect(mismatch.recovery == .emptyInitialPage)
        #expect(mismatch.anchor == nil)
        let confirmed = try await HealthRecords.checkedPage(empty, previous: nil, limit: 1) { [] }
        #expect(confirmed.samples.isEmpty)
        #expect(confirmed.anchor == empty.anchor)
        await #expect(throws: ToolFailure.self) {
            _ = try await HealthRecords.checkedPage(missing, previous: nil, limit: 1) { rows + rows }
        }
        await #expect(throws: ToolFailure.self) {
            _ = try await HealthRecords.checkedPage(missing, previous: nil, limit: 1) { [] }
        }
    }

    @Test func incrementalReadsNeverReplayTheWindowOrEchoAMissingAnchor() async throws {
        let previous = Data([1])
        let unexpected: @Sendable () async throws -> [HealthStoredSample] = {
            Issue.record("A delta must not fetch the whole window")
            return []
        }
        let empty = HealthRecords.Page(samples: [], deleted: [], anchor: previous)
        let delta = try await HealthRecords.checkedPage(empty, previous: previous, limit: 1, readWindow: unexpected)
        #expect(delta.samples.isEmpty)
        #expect(delta.anchor == previous)
        let deletions = HealthRecords.Page(samples: [], deleted: ["old"], anchor: Data([2]))
        let page = try await HealthRecords.checkedPage(deletions, previous: previous, limit: 1, readWindow: unexpected)
        #expect(page.mayHaveMore(limit: 1))
        #expect(page.deleted == ["old"])
        let missing = HealthRecords.Page(samples: [], deleted: [], anchor: nil)
        let stalled = HealthRecords.Page(samples: [row], deleted: [], anchor: previous)
        for invalid in [missing, stalled] {
            await #expect(throws: ToolFailure.self) {
                _ = try await HealthRecords.checkedPage(invalid, previous: previous, limit: 1, readWindow: unexpected)
            }
        }
    }

    @Test func overlappingWakesShareOneTrailingRefreshEvenAfterFailure() async {
        let queue = HealthSampleRefreshQueue()
        var passes: [Int] = []
        let first = queue.enqueue(1) { passes.append(1); return false }
        let second = queue.enqueue(1) { passes.append(2); return true }
        let third = queue.enqueue(1) { passes.append(3); return false }
        #expect(await first.value == false)
        #expect(await second.value)
        #expect(await third.value)
        #expect(passes == [1, 2])
        let next = queue.enqueue(1) { passes.append(4); return true }
        #expect(await next.value)
        #expect(passes == [1, 2, 4])
    }

    @Test func cancellationDoesNotStrandAQueuedRefresh() async {
        let queue = HealthSampleRefreshQueue()
        let first = queue.enqueue(1) { Issue.record("Cancelled pass ran"); return true }
        let next = queue.enqueue(1) { true }
        first.cancel()
        #expect(await first.value == false)
        #expect(await next.value)
    }

    @Test func expiredQueuedWaiterLeavesRoomForANewWake() async {
        let queue = HealthSampleRefreshQueue()
        var passes: [Int] = []
        let first = queue.enqueue(1) { passes.append(1); return true }
        let expired = queue.enqueue(1) { passes.append(2); return true }
        expired.cancel()
        let replacement = queue.enqueue(1) { passes.append(3); return true }
        expired.cancel() // A late lease callback must leave the replacement alone.
        #expect(await expired.value == false)
        #expect(await first.value)
        #expect(await replacement.value)
        #expect(passes == [1, 3])
    }

    @Test func cancellingOneCallerKeepsTheOtherQueuedWaiterAlive() async {
        let queue = HealthSampleRefreshQueue()
        let release = AsyncStream<Void>.makeStream()
        let first = queue.enqueue(1) {
            for await _ in release.stream {}
            return true
        }
        var passes = 0
        let short = queue.enqueue(1) { passes += 1; return true }
        let foreground = queue.enqueue(1) { Issue.record("Expected a shared pass"); return false }
        let waiting = AsyncStream<Void>.makeStream()
        let caller = Task { @MainActor in
            waiting.continuation.finish()
            return await short.value
        }
        for await _ in waiting.stream {}
        caller.cancel()
        #expect(await caller.value == false)
        release.continuation.finish()
        #expect(await first.value)
        #expect(await foreground.value)
        #expect(passes == 1)
    }

    @Test func leaseExpiryAfterPromotionDoesNotCancelAnotherCaller() async {
        let queue = HealthSampleRefreshQueue()
        let started = AsyncStream<Void>.makeStream()
        let release = AsyncStream<Void>.makeStream()
        let first = queue.enqueue(1) { true }
        let short = queue.enqueue(1) {
            started.continuation.finish()
            for await _ in release.stream {}
            return !Task.isCancelled
        }
        let survivor = queue.enqueue(1) { false }
        #expect(await first.value)
        for await _ in started.stream {}
        short.cancel()
        release.continuation.finish()
        #expect(await short.value == false)
        #expect(await survivor.value)
    }

    @Test func stoppingCancelsBothPassesWithoutBlockingANewWatch() async {
        let queue = HealthSampleRefreshQueue()
        let first = queue.enqueue(1) { true }
        let queued = queue.enqueue(1) { true }
        queue.cancel(1)
        let restarted = queue.enqueue(2) { true }
        #expect(await first.value == false)
        #expect(await queued.value == false)
        #expect(await restarted.value)
    }

    @Test func refreshDistinguishesAbsentFilesFromReadErrors() async throws {
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString, directoryHint: .isDirectory)
        defer { try? FileManager.default.removeItem(at: root) }
        let store: any HealthSampleStoring = HealthSampleStore(directory: root)
        #expect(try await store.loadForRefresh("step_count") == nil)
        try FileManager.default.createDirectory(at: root.appending(path: "step_count.json"), withIntermediateDirectories: true)
        await #expect(throws: (any Error).self) {
            _ = try await store.loadForRefresh("step_count")
        }
        #expect(await store.load("step_count") == nil)
    }

    @Test(arguments: [false, true])
    func coldCatchUpRequiresBothUnlockAndHealthAvailability(unlocked: Bool) async throws {
        let suite = "HealthUnavailableWatch.\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        defaults.set(["heart_rate"], forKey: "health.watchedTypes")
        let watcher = HealthSampleWatcher(
            store: HealthRecordsTests.FakeSampleStore(), defaults: defaults, registersObservers: false,
            isHealthDataAvailable: { !unlocked }, isUnlocked: { unlocked },
            readPage: { _, _, _, _, _ in
                Issue.record("The watch must stay inactive")
                throw CancellationError()
            }
        )
        #expect(await watcher.catchUp("heart_rate") == false)
        #expect(!watcher.isObserving)
    }

    @Test(arguments: [false, true])
    func coldCatchUpRestoresAWatchedTypeBeforeTheSecondStart(foreground: Bool) async throws {
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString, directoryHint: .isDirectory)
        let suite = "HealthColdWatch.\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer {
            defaults.removePersistentDomain(forName: suite)
            try? FileManager.default.removeItem(at: root)
        }
        let prior = HealthBackgroundEligibility(directory: root, defaults: defaults, mirrorKey: "prior",
                                                isLocalHealthEnabled: { true })
        prior.recordHello(group: "", hubID: "hub-cold", features: ["modules", "module.health"], isActiveHub: true)
        await prior.flushPersistence()
        let cold = HealthBackgroundEligibility(directory: root, defaults: defaults, mirrorKey: "empty",
                                               isLocalHealthEnabled: { true })
        let pending = HealthPendingRefreshStore(directory: root)
        let store = HealthSampleStore(directory: root)
        let name = "step_count"
        defaults.set([name], forKey: "health.watchedTypes")
        var reads: [String] = []
        let watcher = HealthSampleWatcher(
            store: store, defaults: defaults, registersObservers: false,
            isLoaded: { cold.isEligibleForActiveScope }, isHealthDataAvailable: { true },
            pendingStore: pending, isUnlocked: { true },
            readPage: { entry, _, _, _, _ in
                reads.append(entry.name)
                return HealthRecords.Page(samples: [], deleted: [], anchor: Data([1]))
            }
        )
        watcher.start()
        #expect(!watcher.isObserving)
        #expect(await watcher.catchUp(name) == false)
        if foreground {
            await cold.loadFromDisk()
            await watcher.foreground()
        } else {
            await pending.markPending(sampleTypes: [name])
            let drained = await HealthBackgroundRefreshTask.drainPendingIfUnlocked(
                store: pending, isDataAvailable: { true }, isEligible: { cold.isEligibleForActiveScope },
                ensureEligibilityLoaded: { await cold.loadFromDisk() },
                catchUpSample: { await watcher.catchUp($0) }, deliversInBackground: { false }
            )
            #expect(drained)
            #expect(!(await pending.load().hasPendingWork))
        }
        #expect(watcher.activeTypes == [name])
        #expect(await store.load(name)?.anchor == Data([1]))
        #expect(await watcher.catchUp("heart_rate") == false)
        await watcher.set([name], stop: true)
        #expect(await watcher.catchUp(name) == false)
        #expect(!watcher.isObserving)
        #expect(reads == [name])
    }

    @Test func overlappingStagesAndDuplicateNightsCountOnceAcrossMidnight() throws {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = try #require(TimeZone(secondsFromGMT: 0))
        let type = try #require(HKCategoryType.categoryType(forIdentifier: .sleepAnalysis))
        func hour(_ value: Double) -> Date { Date(timeIntervalSince1970: value * 3600) }
        func sample(_ start: Double, _ end: Double, _ stage: HKCategoryValueSleepAnalysis) -> HKCategorySample {
            HKCategorySample(type: type, value: stage.rawValue, start: hour(start), end: hour(end), metadata: nil)
        }
        let rows = [
            sample(24, 26, .asleepCore), sample(21, 25, .asleepUnspecified),
            sample(21, 25, .asleepUnspecified), sample(23, 24, .asleepREM),
            sample(26, 27, .awake), sample(26, 28, .inBed), sample(27, 30, .asleepDeep),
        ]
        let totals = HealthTool.sleepHours(rows, start: hour(22), end: hour(28.5), calendar: calendar)
        #expect(totals == ["1970-01-01": .number(2), "1970-01-02": .number(3.5)])
    }

    @Test func daylightSavingDayUsesElapsedTimeBetweenLocalMidnights() throws {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = try #require(TimeZone(identifier: "America/Los_Angeles"))
        let start = try #require(calendar.date(from: DateComponents(year: 2024, month: 3, day: 10)))
        let end = try #require(calendar.date(byAdding: .day, value: 1, to: start))
        let type = try #require(HKCategoryType.categoryType(forIdentifier: .sleepAnalysis))
        let sample = HKCategorySample(type: type, value: HKCategoryValueSleepAnalysis.asleepUnspecified.rawValue,
                                      start: start, end: end, metadata: nil)
        let totals = HealthTool.sleepHours([sample, sample], start: start, end: end, calendar: calendar)
        #expect(totals == ["2024-03-10": .number(23)])
    }
}
#endif
