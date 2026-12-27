import Foundation
import Testing
@testable import Persona

/// Settings › Meetings conversation-mode copy and toggle semantics (#28676):
/// distinguishes a stored `participant` default (answers out loud) from `listener` (answers on screen only)
/// and `off` (Persona not invited automatically) across all three locales without mutating stored values on read.
@MainActor
struct MeetingSettingsTests {
    private func localized(_ resource: LocalizedStringResource, language: String) -> String {
        var copy = resource
        copy.locale = Locale(identifier: language)
        return String(localized: copy)
    }

    private func assistantState(meetingAttendanceDefault rawValue: String?) throws -> APIClient.AssistantState {
        let field = rawValue.map { ",\"meeting_attendance_default\":\"\($0)\"" } ?? ""
        let json = #"{"machine_id":"box","launcher":"claude","cwd":"/work","conversations":[]"# + field + "}"
        return try JSONDecoder().decode(APIClient.AssistantState.self, from: Data(json.utf8))
    }

    @Test func storedRoleDecodesSupportedValuesAndDefaultsUnknownToOff() {
        #expect(MeetingSettingsView.storedRole(from: "participant") == .participant)
        #expect(MeetingSettingsView.storedRole(from: "listener") == .listener)
        #expect(MeetingSettingsView.storedRole(from: "off") == .off)
        #expect(MeetingSettingsView.storedRole(from: "notes") == .notes)
        #expect(MeetingSettingsView.storedRole(from: nil) == .off)
        #expect(MeetingSettingsView.storedRole(from: "future_role") == .off)
    }

    @Test func inviteSwitchReflectsStoredRoleAndTogglesBetweenOffAndListener() {
        // Opening Settings keeps participant and listener both reading as on without overwriting participant.
        #expect(MeetingSettingsView.inviteSwitchIsOn(for: .participant) == true)
        #expect(MeetingSettingsView.inviteSwitchIsOn(for: .listener) == true)
        #expect(MeetingSettingsView.inviteSwitchIsOn(for: .off) == false)
        #expect(MeetingSettingsView.inviteSwitchIsOn(for: .notes) == false)
        #expect(MeetingSettingsView.inviteSwitchIsOn(for: nil) == false)

        // Turning off stores .off; turning back on stores .listener (answers on screen only).
        let afterOff = MeetingSettingsView.roleAfterInviteToggle(false)
        #expect(afterOff == .off)
        #expect(MeetingSettingsView.inviteSwitchIsOn(for: afterOff) == false)

        let afterOn = MeetingSettingsView.roleAfterInviteToggle(true)
        #expect(afterOn == .listener)
        #expect(MeetingSettingsView.inviteSwitchIsOn(for: afterOn) == true)
        #expect(!afterOn.speaks)
    }

    @Test func inviteFooterDistinguishesParticipantFromListenerAndOffInAllLocales() {
        let participantFooter = MeetingSettingsView.inviteFooter(for: .participant)
        let listenerFooter = MeetingSettingsView.inviteFooter(for: .listener)
        let offFooter = MeetingSettingsView.inviteFooter(for: .off)
        let notesFooter = MeetingSettingsView.inviteFooter(for: .notes)
        let nilFooter = MeetingSettingsView.inviteFooter(for: nil)

        for lang in ["en", "zh-Hans", "ja"] {
            let participant = localized(participantFooter, language: lang)
            let listener = localized(listenerFooter, language: lang)
            let off = localized(offFooter, language: lang)
            let notes = localized(notesFooter, language: lang)
            let unloaded = localized(nilFooter, language: lang)

            #expect(participant != listener, "participant and listener footers must differ in \(lang)")
            #expect(participant != off, "participant and off footers must differ in \(lang)")
            #expect(listener != off, "listener and off footers must differ in \(lang)")
            #expect(notes == off, "notes displays as off in \(lang)")
            #expect(unloaded == off, "unloaded displays as off in \(lang)")
        }

        // Participant explicitly tells the user Persona answers out loud and how to switch back to screen-only.
        let participantEn = localized(participantFooter, language: "en")
        let participantZh = localized(participantFooter, language: "zh-Hans")
        let participantJa = localized(participantFooter, language: "ja")
        #expect(participantEn.contains("answering out loud"))
        #expect(participantEn.contains("on screen only"))
        #expect(participantZh.contains("出声回答"))
        #expect(participantZh.contains("仅在屏幕上回答"))
        #expect(participantJa.contains("声で回答"))
        #expect(participantJa.contains("画面での回答のみ"))

        // Listener states Persona answers on screen and never claims it speaks out loud.
        let listenerEn = localized(listenerFooter, language: "en")
        let listenerZh = localized(listenerFooter, language: "zh-Hans")
        let listenerJa = localized(listenerFooter, language: "ja")
        #expect(listenerEn.contains("answering on screen"))
        #expect(!listenerEn.contains("out loud"))
        #expect(listenerZh.contains("在屏幕上回答"))
        #expect(!listenerZh.contains("出声"))
        #expect(listenerJa.contains("画面で回答"))
        #expect(!listenerJa.contains("声で"))

        // Off states a meeting starts with only you.
        #expect(localized(offFooter, language: "en").contains("only you"))
        #expect(localized(offFooter, language: "zh-Hans").contains("只有你"))
        #expect(localized(offFooter, language: "ja").contains("あなただけ"))
    }

    @Test func storedDefaultAlignmentWithMeetingStartBehavior() throws {
        let store = UserDefaults.standard
        let keys = [
            MeetingAttendanceDefaults.offeredKey,
            MeetingAttendanceDefaults.roleKey,
            MeetingAttendanceDefaults.conversationKey,
            MeetingAttendanceDefaults.liveViewKey,
            MeetingAttendanceDefaults.notesKey,
        ]
        let before = keys.map { store.object(forKey: $0) }
        defer { for (key, value) in zip(keys, before) { store.set(value, forKey: key) } }

        MeetingAttendanceDefaults.remember(hello: ["meeting_attendance", "meeting_conversation"], role: .off, store)

        // Participant stored default: invited and one-tap start speak out loud.
        let participantModel = AppModel()
        participantModel.assistantSettingsSaved(try assistantState(meetingAttendanceDefault: "participant"))
        let participantDefault = MeetingAttendees.defaultRole(participantModel)
        #expect(participantDefault == .participant)
        #expect(MeetingAttendees.invitedRole(participantModel, invited: true) == .participant)
        #expect(MeetingAttendees.invitedRole(participantModel, invited: true).speaks)
        #expect(MeetingAttendees.startAttendance(participantModel).role == .participant)

        // Listener stored default: invited and one-tap start answer on screen only.
        let listenerModel = AppModel()
        listenerModel.assistantSettingsSaved(try assistantState(meetingAttendanceDefault: "listener"))
        let listenerDefault = MeetingAttendees.defaultRole(listenerModel)
        #expect(listenerDefault == .listener)
        #expect(MeetingAttendees.invitedRole(listenerModel, invited: true) == .listener)
        #expect(!MeetingAttendees.invitedRole(listenerModel, invited: true).speaks)
        #expect(MeetingAttendees.startAttendance(listenerModel).role == .listener)

        // Off stored default: one-tap start does not answer; manual invite defaults to listener (screen only).
        let offModel = AppModel()
        offModel.assistantSettingsSaved(try assistantState(meetingAttendanceDefault: "off"))
        #expect(MeetingAttendees.defaultRole(offModel) == .off)
        #expect(!MeetingAttendees.startAttendance(offModel).role.answers)
        #expect(MeetingAttendees.invitedRole(offModel, invited: true) == .listener)
        #expect(!MeetingAttendees.invitedRole(offModel, invited: true).speaks)
        #expect(MeetingAttendees.invitedRole(offModel, invited: false) == .off)
    }
}
