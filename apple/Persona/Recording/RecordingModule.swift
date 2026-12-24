import Foundation
import PersonaModuleAPI
#if os(iOS)
import WidgetKit
#endif

/// Recording requires an explicit grant in the current hub hello. A cached answer never enables capture.
///
/// Off takes away what is new: starting, the all-day switch, and everything that writes through the recording module's
/// routes (rename, minutes, to-dos, the private mark, photos, questions, hand to an Agent). What the user already has
/// stays listed, readable and searchable (the owner's rule, #13430).
nonisolated enum RecordingAllowance: Hashable, Sendable {
    case on
    case off

    /// The hub's answer as the allowance.
    init(hub: HubModules) {
        self = hub.allows(RecordingModule.descriptor) ? .on : .off
    }

    /// New recordings and changes to stored ones are offered.
    var offersWrites: Bool { self == .on }
}

/// Whether what the phone already holds from all-day recording (transcription on the phone, then the text and audio
/// upload) may go on. This is not a grant to record: capture, the switch and every edit keep `RecordingAllowance`.
///
/// A background launch (the catch-up, or WatchConnectivity waking the app for a chunk) runs before any hello, so a
/// live grant never exists there. What the phone holds goes on with the grant this hub gave in its last hello, and
/// the hub's HTTP answer then decides: a hub that has turned the module off refuses the request (`403`, or `404` for
/// a route it no longer serves), and the uploads pause on that answer. A hello that explicitly leaves the module out
/// is remembered, so it stops this too.
nonisolated enum RecordingBacklog: Hashable, Sendable {
    /// This connection's hello grants the module.
    case live
    /// No live hello yet, and the last hello of this hub granted the module.
    case remembered
    /// Neither: nothing heard from this hub, an older hub, or a hub that left the module out.
    case off

    init(hub: HubModules) {
        if hub.allows(RecordingModule.descriptor) {
            self = .live
        } else if let feature = RecordingModule.descriptor.feature, hub.published?.contains(feature) == true {
            self = .remembered
        } else {
            self = .off
        }
    }

    /// The phone's held recordings may be transcribed and uploaded.
    var offersCatchUp: Bool { self != .off }
}

/// The recording feature as the hub's module flags see it. Recording is not a packaged module on Apple yet (its code is
/// in `apple/Persona/Recording`), so it is not in `Modules.builtIn`; it has the module's id, and so its flag.
enum RecordingModule {
    /// `recording`, gated by `module.recording`. It registers nothing, so it names no slot.
    nonisolated static let descriptor = ModuleDescriptor(id: "recording", hubGated: true, slots: [], requiresLiveHello: true)

    #if os(iOS)
    /// History keeps a read path, never a grant to start or edit.
    @MainActor static var showsLibrary: Bool { allowance.offersWrites || !RecordingLibrary.shared.entries.isEmpty }
    #endif

    /// The allowance of the hub the app follows. Observed through the module registry, as the other modules' entries
    /// are: a view that reads it draws again when a hello changes the hub's answer (at most once per hello; a set lookup,
    /// cheap in `body`: docs/apple/performance.md P4, P5).
    @MainActor static var allowance: RecordingAllowance { RecordingAllowance(hub: ModuleState.shared.registry.hub) }

    /// Whether what the phone already holds may be transcribed and uploaded (`RecordingBacklog`), from the same
    /// registry: the live grant, or before this launch's hello the one this hub last gave.
    @MainActor static var backlog: RecordingBacklog { RecordingBacklog(hub: ModuleState.shared.registry.hub) }
}

extension RecordingAllowance {
    /// The allowance as the Apple Watch is told (`PhoneRecordingAllowance`): the phone only ever says allowed or off.
    nonisolated var forWatch: PhoneRecordingAllowance { self == .on ? .allowed : .off }
}

extension RecordingModule {
    /// Everything outside the app's pages that draws from the allowance hears the hub's answer (#15214): the Apple
    /// Watch (`tellWatch`), and on the iPhone the Home Screen and Lock Screen widgets (a snapshot write, which reloads
    /// the Record widget when its part changed) and the Control Center control. The recording's Live Activity follows
    /// by itself (`RecordingActivity` observes the registry). Called after each hello of the hub the app follows and
    /// when another hub is picked. The watch push and the snapshot write skip a value already there; the control is
    /// reloaded at the first call of a run and whenever the answer differs from the one last told.
    @MainActor static func tellSurfaces(awaitingHello: Bool = false) {
        #if canImport(WatchConnectivity)
        tellWatch()
        #endif
        #if os(iOS)
        let now = allowance
        // Once per run, then on every change. The first time whatever the answer: the last run may have ended with the
        // module off, and the control would stay disabled until something else reloaded it.
        if !awaitingHello, !now.offersWrites {
            let capture = RecordingCapture.shared
            if capture.state != .idle { capture.stop(reason: .user) }
        }
        // Held audio stops only when no grant is left at all, checked on every call: before this launch's hello it goes
        // on with the grant remembered for this hub and the hub's HTTP answer decides (`RecordingBacklog`), and a hello
        // that leaves the module out stops it even when the allowance was already off before that hello.
        if !backlog.offersCatchUp { RecordingDayAudioSync.shared.suspendUploads() }
        guard now != toldSurfaces else { return }
        toldSurfaces = now
        QuickAction.publish()
        MeetingReminders.shared.refresh()
        if now.offersWrites {
            RecordingTranscription.shared.resumePending()
            RecordingDayTranscriber.shared.foreground()
            RecordingSync.shared.kick(reconcile: true)
        }
        Task {
            // After the snapshot is on disk: the control reads it.
            await HomeWidgetWriter.shared.flushAndWait()
            ControlCenter.shared.reloadControls(ofKind: recordingControlKind)
        }
        #endif
    }

    #if os(iOS)
    /// The allowance the widgets and the control were last told; nil until the first hello or pick of this run.
    @MainActor private static var toldSurfaces: RecordingAllowance?
    /// `MeetingRecordingControl.kind` (the widget extension's; the app does not compile it).
    nonisolated static let recordingControlKind = "persona.control.meeting-recording"
    #endif
}

#if canImport(WatchConnectivity)
extension RecordingModule {
    /// Tells the Apple Watch what the hub the app follows says now (#15214): after each hello of that hub, when
    /// another hub is picked, and once the watch session is up. Until hello it is off. Skipped by `WatchSync` when the watch already has the same word.
    @MainActor static func tellWatch() {
        WatchSync.shared.pushRecording(allowance.forWatch)
        #if os(iOS)
        MinutesRelay.shared.recordingChanged()
        #endif
    }
}
#endif
