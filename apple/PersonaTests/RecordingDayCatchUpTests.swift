import Foundation
import PersonaModuleAPI
import Testing
@testable import Persona

/// All-day recording's held work after a background launch, which never has a live hello: it goes on with the grant this
/// hub last gave (`RecordingBacklog`), the hub's HTTP answers decide from there, and while the phone holds a recent day
/// the catch-up never ends its own chain. New recordings and changes still need the live grant (`RecordingAllowance`).
@MainActor struct RecordingDayCatchUpTests {
    private let now = Date(timeIntervalSince1970: 1_800_000_000)

    // MARK: The backlog grant

    @Test func theBacklogGrantFollowsTheLiveOrRememberedAnswer() {
        #expect(RecordingBacklog(hub: HubModules(hello: ["modules", "module.recording"])) == .live)
        #expect(RecordingBacklog(hub: HubModules(stored: ["module.recording"])) == .remembered,
                "a background launch before its hello, on a hub that granted the module")
        #expect(RecordingBacklog(hub: HubModules(stored: ["module.health", "module.recording"])) == .remembered)
        #expect(RecordingBacklog(hub: HubModules(hello: ["modules", "module.voice"])) == .off, "a live hello without the grant")
        #expect(RecordingBacklog(hub: HubModules(hello: ["modules"])) == .off)
        #expect(RecordingBacklog(hub: HubModules(hello: ["file_upload", "recording_day"])) == .off, "an older hub")
        #expect(RecordingBacklog(hub: HubModules(stored: ["module.voice"])) == .off)
        #expect(RecordingBacklog(hub: HubModules(stored: nil)) == .off, "nothing remembered for this hub")
        #expect(RecordingBacklog(hub: .everyOn) == .off)
        #expect(RecordingBacklog.live.offersCatchUp && RecordingBacklog.remembered.offersCatchUp)
        #expect(!RecordingBacklog.off.offersCatchUp)
    }

    @Test func aRememberedGrantNeverOffersNewRecordingsOrChanges() {
        let cached = HubModules(stored: ["module.recording"])
        #expect(RecordingAllowance(hub: cached) == .off, "capture, the switch and edits keep the live grant")
        #expect(RecordingBacklog(hub: cached).offersCatchUp, "what the phone already holds may go")
    }

    @Test func aHelloThatLeavesTheModuleOutIsRememberedAndStopsTheBacklog() {
        let suite = "persona.test.recording-backlog.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }
        let group = "hub-a"

        HubModuleMemory.remember(hello: ["modules", "module.recording"], group: group, in: defaults)
        #expect(RecordingBacklog(hub: HubModuleMemory.remembered(group, in: defaults)) == .remembered)

        HubModuleMemory.remember(hello: ["modules"], group: group, in: defaults)
        #expect(RecordingBacklog(hub: HubModuleMemory.remembered(group, in: defaults)) == .off,
                "the next background launch sends nothing")
        #expect(RecordingBacklog(hub: HubModuleMemory.remembered("hub-b", in: defaults)) == .off,
                "another hub's grant is never borrowed")
    }

    // MARK: Asking for the next run

    @Test func aColdStartRunKeepsAskingWhileARecentDayIsHeld() {
        var remembered = RecordingDayCatchUp.Run(grant: .remembered)
        remembered.holdsRecentDay = true
        #expect(remembered.asksAgain, "a refused or not-yet-ready pass must not end the chain")
        remembered.holdsRecentDay = false
        #expect(!remembered.asksAgain, "nothing held, nothing left: the chain ends")

        var off = RecordingDayCatchUp.Run(grant: .off)
        off.holdsRecentDay = true
        #expect(off.asksAgain, "no grant yet: the held day waits for one instead of being forgotten")
        off.holdsRecentDay = false
        #expect(!off.asksAgain)
    }

    @Test func aLiveRunAsksAgainOnlyForWorkLeft() {
        var live = RecordingDayCatchUp.Run(grant: .live)
        live.holdsRecentDay = true
        #expect(!live.asksAgain, "the live answer is current: only work left asks again")
        let flags: [WritableKeyPath<RecordingDayCatchUp.Run, Bool>] = [\.textLeft, \.audioLeft, \.transcriptionLeft]
        for keyPath in flags {
            var run = RecordingDayCatchUp.Run(grant: .live)
            run[keyPath: keyPath] = true
            #expect(run.asksAgain)
        }
    }

    @Test func aRunCutShortAlwaysAsksAgain() {
        for grant in [RecordingBacklog.live, .remembered, .off] {
            var run = RecordingDayCatchUp.Run(grant: grant)
            let asked = run.cancel()
            #expect(asked)
            #expect(run.cancelled && run.asksAgain)
        }
    }

    @Test func onlyRecentDayRecordingsKeepTheCatchUp() {
        let window = (RecordingDayContract.audioMaxDays + 1) * RecordingDayRetention.day
        let recent = RecordingEntry(id: UUID(), createdAt: now.addingTimeInterval(-3600), source: .watch, kind: .day)
        let edge = RecordingEntry(id: UUID(), createdAt: now.addingTimeInterval(-window), source: .watch, kind: .day)
        let old = RecordingEntry(id: UUID(), createdAt: now.addingTimeInterval(-window - 60), source: .watch, kind: .day)
        let meeting = RecordingEntry(id: UUID(), createdAt: now, source: .phone)

        #expect(RecordingDayCatchUp.holdsRecentDay([recent], now: now))
        #expect(RecordingDayCatchUp.holdsRecentDay([old, edge], now: now))
        #expect(!RecordingDayCatchUp.holdsRecentDay([old], now: now), "retention's window has passed")
        #expect(!RecordingDayCatchUp.holdsRecentDay([meeting], now: now), "a meeting recording is not the day's work")
        #expect(!RecordingDayCatchUp.holdsRecentDay([], now: now))
    }

    // MARK: Diagnostics

    @Test func theDiagnosticsCarryOnlyFixedWordsAndFlags() {
        var run = RecordingDayCatchUp.Run(grant: .remembered)
        run.audioLeft = true
        run.holdsRecentDay = true
        #expect(run.diagnostics
            == "grant=remembered text_left=0 audio_left=1 transcription_left=0 recent_day=1 cancelled=0 again=1")

        let allowed: Set<String> = ["0", "1", "live", "remembered", "off"]
        for grant in [RecordingBacklog.live, .remembered, .off] {
            var each = RecordingDayCatchUp.Run(grant: grant)
            each.textLeft = true
            let fields = each.diagnostics.split(separator: " ")
            #expect(fields.count == 7)
            for field in fields {
                let pair = field.split(separator: "=", omittingEmptySubsequences: false)
                #expect(pair.count == 2)
                #expect(allowed.contains(String(pair.last ?? "")), "no names, ids, text or audio: \(field)")
            }
        }
    }
}
