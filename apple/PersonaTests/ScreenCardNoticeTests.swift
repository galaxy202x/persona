import Foundation
import SwiftUI
import Testing
import UIKit
@testable import Persona
import PersonaWire

/// Regression tests for #23311: generic screen cards (no `dialog.command`) show the same live countdown
/// (`deadline_at` + `deadline_action`) and warning (`warning` + known risk / Show original) as command prompts,
/// across default (`ScreenForm`), BeautifulUI (`BUIScreenForm`), and read-only (`CardToReadForm`) surfaces,
/// while rendering nothing and adding zero spacing when neither a non-empty warning nor a valid deadline is present.
@MainActor @Suite(.serialized)
struct ScreenCardNoticeTests {
    private static let sessionJSON =
        #"{"machine_id":"box","session_id":"s1","status":"idle","state":"needs_you","cwd":"/tmp/demo","agent":"claude","capabilities":{"read":true,"send":true,"approve":true}}"#

    private static let deleteRiskText = String(localized: "Can't confirm this command won't delete files")
    private static let genericRiskText = String(localized: "Claude Code warns about this command")
    private static let expiredDenyText = String(localized: "Time's up: Claude Code denies it")
    private static let expiredAllowText = String(localized: "Time's up: Claude Code allows it")
    private static let expandedValue = String(localized: "Expanded")

    private static let deleteWarning =
        "Dangerous rm operation not ruled out — the shell may read this command differently than it was parsed"
    private static let denyDeadlineSentence =
        "Claude Code will automatically block this request in 1:44, to avoid holding up an unattended session"

    @Test func screenNoticeModelCoversWarningDeadlineAndBoundaries() throws {
        // Neither a trimmed warning nor a valid deadline produces nil, even if a raw deadline sentence or risk exists.
        #expect(ScreenNotice() == nil)
        #expect(ScreenNotice(warning: "   \n\t ", risk: "delete", deadline: Self.denyDeadlineSentence, deadlineAction: "deny", deadlineAt: nil) == nil)

        // Known risk ("delete") vs unknown / missing risk.
        let deleteOnly = try #require(ScreenNotice(warning: "  \(Self.deleteWarning)  ", risk: "delete"))
        #expect(deleteOnly.warning == Self.deleteWarning)
        #expect(deleteOnly.riskLine == Self.deleteRiskText)
        #expect(deleteOnly.original == Self.deleteWarning)
        #expect(deleteOnly.deadlineAt == nil)
        #expect(deleteOnly.countdownLine(now: Date(timeIntervalSince1970: 1_800_000_000)) == nil)

        let genericOnly = try #require(ScreenNotice(warning: "Careful with external state", risk: "other", deadline: Self.denyDeadlineSentence))
        #expect(genericOnly.riskLine == Self.genericRiskText)
        #expect(genericOnly.original == "Careful with external state\n\(Self.denyDeadlineSentence)")

        // Countdown formatting (deny, allow, 1-second ceil, and expired states) without a warning.
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        let denyCountdown = try #require(ScreenNotice(warning: "  ", deadlineAction: "deny", deadlineAt: now.addingTimeInterval(104)))
        #expect(denyCountdown.warning == nil && denyCountdown.riskLine == nil)
        #expect(denyCountdown.countdownLine(now: now) == String(localized: "Denied automatically in \("1:44")"))
        #expect(denyCountdown.countdownLine(now: now.addingTimeInterval(103.5)) == String(localized: "Denied automatically in \("0:01")"))
        #expect(denyCountdown.countdownLine(now: now.addingTimeInterval(104)) == Self.expiredDenyText)
        #expect(denyCountdown.countdownLine(now: now.addingTimeInterval(200)) == Self.expiredDenyText)

        let allowCountdown = try #require(ScreenNotice(deadlineAction: "allow", deadlineAt: now.addingTimeInterval(61)))
        #expect(allowCountdown.countdownLine(now: now) == String(localized: "Allowed automatically in \("1:01")"))
        #expect(allowCountdown.countdownLine(now: now.addingTimeInterval(61)) == Self.expiredAllowText)

        // Generic dialog carries `notice` without `commandAsk`; command dialog carries identical `notice` on both.
        let genericJSON = #"""
        {"question":"Do you want to proceed?","rev":"r-gen",
         "warning":"Dangerous rm operation not ruled out — the shell may read this command differently than it was parsed",
         "risk":"delete","deadline":"Claude Code will automatically block this request in 1:44, to avoid holding up an unattended session",
         "deadline_action":"deny","deadline_at":"2026-11-12T03:00:00Z",
         "options":[{"key":"1","label":"Yes","keys":["1"]},{"key":"2","label":"No","keys":["2"]}]}
        """#
        let genericParsed = try JSON.decoder.decode(ScreenDialog.self, from: Data(genericJSON.utf8)).parsed
        #expect(genericParsed.commandAsk == nil)
        let genericNotice = try #require(genericParsed.notice)
        #expect(genericNotice.riskLine == Self.deleteRiskText)
        #expect(genericNotice.deadlineAt == ISO8601DateFormatter().date(from: "2026-11-12T03:00:00Z"))

        let commandJSON = genericJSON.replacingOccurrences(of: #""rev":"r-gen","#, with: #""rev":"r-cmd","command":"ls ./dist","#)
        let commandParsed = try JSON.decoder.decode(ScreenDialog.self, from: Data(commandJSON.utf8)).parsed
        let ask = try #require(commandParsed.commandAsk)
        #expect(ask.notice == genericNotice)
        #expect(commandParsed.notice == genericNotice)
    }

    @Test func genericScreenCardShowsKnownRiskWarningLiveCountdownAndTogglesOriginal() async throws {
        let futureISO = Self.iso8601(Date.now.addingTimeInterval(180))
        let card = try makeScreenInteraction(
            id: "ix-generic-both",
            dialog: [
                "question": "Do you want to proceed?",
                "detail": "Remove stale build artifacts from ./dist",
                "warning": Self.deleteWarning,
                "risk": "delete",
                "deadline": Self.denyDeadlineSentence,
                "deadline_action": "deny",
                "deadline_at": futureISO,
                "rev": "r-both",
                "options": [
                    ["key": "1", "label": "Yes", "keys": ["1"]],
                    ["key": "2", "label": "No", "keys": ["2"]],
                ],
            ]
        )
        let parsed = try #require(card.screenDialog)
        #expect(parsed.commandAsk == nil)
        #expect(parsed.allowDeny == nil)

        try await withAppStyle(.glass) {
            let session = try await hostPanel(card) { elements in
                elements.contains { $0.id == "screen-detail" }
                    && elements.contains { $0.id == "screen-countdown" }
                    && elements.contains { $0.id == "screen-warning-original" }
            }
            defer { session.close() }

            let elements = session.elements()
            #expect(elements.contains { $0.label.contains(Self.deleteRiskText) })

            let countdown = try #require(elements.first { $0.id == "screen-countdown" })
            assertCountdownLabel(countdown.label, allows: false)
            #expect(!countdown.label.contains(Self.expiredDenyText))

            let originalButton = try #require(elements.first { $0.id == "screen-warning-original" })
            let initialCollapsedValue = originalButton.value
            #expect(!initialCollapsedValue.isEmpty && initialCollapsedValue != Self.expandedValue)
            #expect(!elements.contains { $0.label.contains(Self.deleteWarning) })

            // Expand "Show original" and confirm both the terminal warning and countdown sentence appear.
            #expect(originalButton.object.accessibilityActivate())
            let expanded = try await session.waitFor { current in
                current.contains { $0.id == "screen-warning-original" && $0.value == Self.expandedValue }
                    && current.contains { $0.label.contains(Self.deleteWarning) }
            }
            #expect(expanded.contains { $0.label.contains(Self.deleteWarning) })
            #expect(expanded.contains { $0.label.contains(Self.denyDeadlineSentence) })

            // Collapse back and confirm raw original text disappears.
            let expandedButton = try #require(expanded.first { $0.id == "screen-warning-original" })
            #expect(expandedButton.object.accessibilityActivate())
            let collapsed = try await session.waitFor { current in
                current.contains { $0.id == "screen-warning-original" && $0.value == initialCollapsedValue }
                    && !current.contains { $0.label.contains(Self.deleteWarning) }
            }
            #expect(!collapsed.contains { $0.label.contains(Self.deleteWarning) })
        }
    }

    @Test func genericScreenCardShowsUnknownRiskWarningWithoutCountdown() async throws {
        let customWarning = "Unusual network request to https://example.com/hooks requires confirmation"
        let card = try makeScreenInteraction(
            id: "ix-generic-warn-only",
            dialog: [
                "question": "Do you want to proceed?",
                "detail": "Inspect webhook payload targeting https://example.com/hooks",
                "warning": customWarning,
                "risk": "network",
                "rev": "r-warn",
                "options": [
                    ["key": "1", "label": "Yes", "keys": ["1"]],
                    ["key": "2", "label": "No", "keys": ["2"]],
                ],
            ]
        )
        #expect(card.screenDialog?.commandAsk == nil)

        try await withAppStyle(.glass) {
            let session = try await hostPanel(card) { elements in
                elements.contains { $0.id == "screen-warning-original" }
                    && elements.contains { $0.label.contains(Self.genericRiskText) }
            }
            defer { session.close() }

            let elements = session.elements()
            #expect(elements.contains { $0.label.contains(Self.genericRiskText) })
            #expect(!elements.contains { $0.id == "screen-countdown" })

            let originalButton = try #require(elements.first { $0.id == "screen-warning-original" })
            #expect(originalButton.object.accessibilityActivate())
            let expanded = try await session.waitFor { current in
                current.contains { $0.label.contains(customWarning) }
            }
            #expect(expanded.contains { $0.label.contains(customWarning) })
        }
    }

    @Test func genericScreenCardShowsAllowCountdownAndExpiredStatesWithoutWarning() async throws {
        // Live allow countdown with whitespace-only warning renders only countdown and no warning row.
        let futureAllow = try makeScreenInteraction(
            id: "ix-generic-allow-live",
            dialog: [
                "question": "Do you want to proceed?",
                "detail": "Run read-only status check",
                "warning": "   \n\t ",
                "deadline_action": "allow",
                "deadline_at": Self.iso8601(Date.now.addingTimeInterval(150)),
                "rev": "r-allow",
                "options": [
                    ["key": "1", "label": "Yes", "keys": ["1"]],
                    ["key": "2", "label": "No", "keys": ["2"]],
                ],
            ]
        )
        // Expired deny and expired allow deadlines must not crash and must show the expired wording.
        let pastISO = Self.iso8601(Date.now.addingTimeInterval(-45))
        let expiredDeny = try makeScreenInteraction(
            id: "ix-generic-expired-deny",
            dialog: [
                "question": "Do you want to proceed?",
                "deadline_action": "deny",
                "deadline_at": pastISO,
                "rev": "r-exp-deny",
                "options": [
                    ["key": "1", "label": "Yes", "keys": ["1"]],
                    ["key": "2", "label": "No", "keys": ["2"]],
                ],
            ]
        )
        let expiredAllow = try makeScreenInteraction(
            id: "ix-generic-expired-allow",
            dialog: [
                "question": "Do you want to proceed?",
                "deadline_action": "allow",
                "deadline_at": pastISO,
                "rev": "r-exp-allow",
                "options": [
                    ["key": "1", "label": "Yes", "keys": ["1"]],
                    ["key": "2", "label": "No", "keys": ["2"]],
                ],
            ]
        )

        try await withAppStyle(.glass) {
            let liveSession = try await hostPanel(futureAllow) { elements in
                elements.contains { $0.id == "screen-countdown" }
            }
            defer { liveSession.close() }
            let liveElements = liveSession.elements()
            let liveCountdown = try #require(liveElements.first { $0.id == "screen-countdown" })
            assertCountdownLabel(liveCountdown.label, allows: true)
            #expect(!liveElements.contains { $0.id == "screen-warning-original" })
            #expect(!liveElements.contains { $0.label.contains(Self.deleteRiskText) || $0.label.contains(Self.genericRiskText) })

            let denySession = try await hostPanel(expiredDeny) { elements in
                elements.contains { $0.id == "screen-countdown" }
            }
            defer { denySession.close() }
            let denyCountdown = try #require(denySession.elements().first { $0.id == "screen-countdown" })
            #expect(denyCountdown.label.contains(Self.expiredDenyText))

            let allowSession = try await hostPanel(expiredAllow) { elements in
                elements.contains { $0.id == "screen-countdown" }
            }
            defer { allowSession.close() }
            let allowCountdown = try #require(allowSession.elements().first { $0.id == "screen-countdown" })
            #expect(allowCountdown.label.contains(Self.expiredAllowText))
        }
    }

    @Test func genericScreenCardDropsMalformedDeadlinesAndAddsZeroSpacingWhenEmpty() async throws {
        // Malformed, empty, whitespace, and zero-time deadline_at values must decode to nil (never epoch 1970 or throw).
        let badPayloads = [
            #"{"question":"Continue?","rev":"r1","deadline_at":"","options":[{"key":"1","label":"Yes"}]}"#,
            #"{"question":"Continue?","rev":"r2","deadline_at":"   ","options":[{"key":"1","label":"Yes"}]}"#,
            #"{"question":"Continue?","rev":"r3","deadline_at":"not-a-date","options":[{"key":"1","label":"Yes"}]}"#,
            #"{"question":"Continue?","rev":"r4","deadline_at":"0001-01-01T00:00:00Z","options":[{"key":"1","label":"Yes"}]}"#,
            #"{"question":"Continue?","rev":"r5","deadline_at":"1970-01-01T00:00:00Z","options":[{"key":"1","label":"Yes"}]}"#,
        ]
        for json in badPayloads {
            let fromAppDecoder = try JSON.decoder.decode(ScreenDialog.self, from: Data(json.utf8))
            #expect(fromAppDecoder.deadlineAt == nil, "Expected nil deadlineAt for \(json)")
            let fromDefaultDecoder = try JSONDecoder().decode(ScreenDialog.self, from: Data(json.utf8))
            #expect(fromDefaultDecoder.deadlineAt == nil, "Expected nil deadlineAt with default decoder for \(json)")
        }

        // Plain generic card vs generic card carrying whitespace-only warning, frozen deadline text without valid
        // deadline_at, and malformed deadline_at: neither renders warning/countdown, and both have identical height.
        let plain = try makeScreenInteraction(
            id: "ix-generic-plain",
            dialog: [
                "question": "Do you want to proceed?",
                "detail": "Check workspace status before continuing",
                "rev": "r-plain",
                "options": [
                    ["key": "1", "label": "Yes", "keys": ["1"]],
                    ["key": "2", "label": "No", "keys": ["2"]],
                ],
            ]
        )
        let noisyEmpty = try makeScreenInteraction(
            id: "ix-generic-empty-notice",
            dialog: [
                "question": "Do you want to proceed?",
                "detail": "Check workspace status before continuing",
                "warning": "   \n  ",
                "risk": "delete",
                "deadline": Self.denyDeadlineSentence,
                "deadline_action": "deny",
                "deadline_at": "not-a-date",
                "rev": "r-empty",
                "options": [
                    ["key": "1", "label": "Yes", "keys": ["1"]],
                    ["key": "2", "label": "No", "keys": ["2"]],
                ],
            ]
        )

        try await withAppStyle(.glass) {
            let plainSession = try await hostPanel(plain) { elements in
                elements.contains { $0.id == "screen-detail" }
            }
            defer { plainSession.close() }
            let plainElements = plainSession.elements()
            #expect(!plainElements.contains { $0.id == "screen-countdown" })
            #expect(!plainElements.contains { $0.id == "screen-warning-original" })
            #expect(!plainElements.contains { $0.label.contains(Self.deleteRiskText) || $0.label.contains(Self.genericRiskText) })

            let noisySession = try await hostPanel(noisyEmpty) { elements in
                elements.contains { $0.id == "screen-detail" }
            }
            defer { noisySession.close() }
            let noisyElements = noisySession.elements()
            #expect(!noisyElements.contains { $0.id == "screen-countdown" })
            #expect(!noisyElements.contains { $0.id == "screen-warning-original" })
            #expect(!noisyElements.contains { $0.label.contains(Self.deleteRiskText) || $0.label.contains(Self.genericRiskText) })
            #expect(!noisyElements.contains { $0.label.contains(Self.denyDeadlineSentence) })

            let plainHeight = plainSession.fittedHeight()
            let noisyHeight = noisySession.fittedHeight()
            #expect(abs(plainHeight - noisyHeight) <= 0.5,
                    "Empty/malformed notice must not add vertical spacing (plain=\(plainHeight), noisy=\(noisyHeight))")
        }
    }

    @Test func beautifulUIAndReadOnlyGenericScreenCardsRenderNoticeAndStayCleanWithoutIt() async throws {
        let withNotice = try makeScreenInteraction(
            id: "ix-generic-bui-notice",
            dialog: [
                "question": "Do you want to proceed?",
                "detail": "Clean temporary cache files",
                "warning": Self.deleteWarning,
                "risk": "delete",
                "deadline": Self.denyDeadlineSentence,
                "deadline_action": "deny",
                "deadline_at": Self.iso8601(Date.now.addingTimeInterval(120)),
                "rev": "r-bui",
                "options": [
                    ["key": "1", "label": "Yes", "keys": ["1"]],
                    ["key": "2", "label": "No", "keys": ["2"]],
                ],
            ]
        )
        let withoutNotice = try makeScreenInteraction(
            id: "ix-generic-bui-plain",
            dialog: [
                "question": "Do you want to proceed?",
                "detail": "Clean temporary cache files",
                "warning": "  ",
                "deadline_at": "",
                "rev": "r-bui-plain",
                "options": [
                    ["key": "1", "label": "Yes", "keys": ["1"]],
                    ["key": "2", "label": "No", "keys": ["2"]],
                ],
            ]
        )

        let plainBUI = try makeScreenInteraction(
            id: "ix-generic-bui-truly-plain",
            dialog: [
                "question": "Do you want to proceed?",
                "detail": "Clean temporary cache files",
                "rev": "r-bui-truly-plain",
                "options": [
                    ["key": "1", "label": "Yes", "keys": ["1"]],
                    ["key": "2", "label": "No", "keys": ["2"]],
                ],
            ]
        )

        // BeautifulUI style (`BUIScreenForm`).
        try await withAppStyle(.beautiful) {
            let noticeSession = try await hostPanel(withNotice) { elements in
                elements.contains { $0.id == "screen-countdown" }
                    && elements.contains { $0.id == "screen-warning-original" }
            }
            defer { noticeSession.close() }
            let noticeElements = noticeSession.elements()
            #expect(noticeElements.contains { $0.label.contains(Self.deleteRiskText) })
            let countdown = try #require(noticeElements.first { $0.id == "screen-countdown" })
            assertCountdownLabel(countdown.label, allows: false)
            let originalButton = try #require(noticeElements.first { $0.id == "screen-warning-original" })
            #expect(originalButton.object.accessibilityActivate())
            let expanded = try await noticeSession.waitFor { current in
                current.contains { $0.label.contains(Self.deleteWarning) }
            }
            #expect(expanded.contains { $0.label.contains(Self.deleteWarning) })
            #expect(expanded.contains { $0.label.contains(Self.denyDeadlineSentence) })

            let noisySession = try await hostPanel(withoutNotice) { elements in
                elements.contains { $0.id == "screen-detail" }
            }
            defer { noisySession.close() }
            let noisyElements = noisySession.elements()
            #expect(!noisyElements.contains { $0.id == "screen-countdown" })
            #expect(!noisyElements.contains { $0.id == "screen-warning-original" })

            let plainSession = try await hostPanel(plainBUI) { elements in
                elements.contains { $0.id == "screen-detail" }
            }
            defer { plainSession.close() }
            let noisyHeight = noisySession.fittedHeight()
            let plainHeight = plainSession.fittedHeight()
            #expect(abs(plainHeight - noisyHeight) <= 0.5,
                    "Empty/malformed notice must not add vertical spacing in BeautifulUI (plain=\(plainHeight), noisy=\(noisyHeight))")
        }

        // Read-only card (`CardToReadScreenBody`, `answer_in: "orca"`).
        let readOnlyNotice = try makeScreenInteraction(
            id: "ix-generic-readonly-notice",
            extra: ["terminal_only": true, "answer_in": "orca"],
            dialog: [
                "question": "Do you want to proceed?",
                "detail": "Clean temporary cache files",
                "warning": Self.deleteWarning,
                "risk": "delete",
                "deadline": Self.denyDeadlineSentence,
                "deadline_action": "deny",
                "deadline_at": Self.iso8601(Date.now.addingTimeInterval(120)),
                "rev": "r-ro",
                "options": [
                    ["key": "1", "label": "Yes", "keys": ["1"]],
                    ["key": "2", "label": "No", "keys": ["2"]],
                ],
            ]
        )
        let readOnlyPlain = try makeScreenInteraction(
            id: "ix-generic-readonly-plain",
            extra: ["terminal_only": true, "answer_in": "orca"],
            dialog: [
                "question": "Do you want to proceed?",
                "detail": "Clean temporary cache files",
                "rev": "r-ro-plain",
                "options": [
                    ["key": "1", "label": "Yes", "keys": ["1"]],
                    ["key": "2", "label": "No", "keys": ["2"]],
                ],
            ]
        )
        try await withAppStyle(.glass) {
            let noticeSession = try await hostPanel(readOnlyNotice, locked: true) { elements in
                elements.contains { $0.id == "screen-countdown" }
                    && elements.contains { $0.id == "screen-warning-original" }
            }
            defer { noticeSession.close() }
            #expect(noticeSession.elements().contains { $0.label.contains(Self.deleteRiskText) })

            let plainSession = try await hostPanel(readOnlyPlain, locked: true) { elements in
                elements.contains { $0.id == "screen-detail" }
            }
            defer { plainSession.close() }
            #expect(!plainSession.elements().contains { $0.id == "screen-countdown" })
            #expect(!plainSession.elements().contains { $0.id == "screen-warning-original" })
        }
    }

    @Test(arguments: [ColorScheme.light, .dark])
    func genericScreenCardRendersInLightAndDarkAppearance(scheme: ColorScheme) async throws {
        let card = try makeScreenInteraction(
            id: "ix-generic-appearance-\(scheme == .dark ? "dark" : "light")",
            dialog: [
                "question": "Do you want to proceed?",
                "detail": "Remove stale build artifacts from ./dist",
                "warning": Self.deleteWarning,
                "risk": "delete",
                "deadline": Self.denyDeadlineSentence,
                "deadline_action": "deny",
                "deadline_at": Self.iso8601(Date.now.addingTimeInterval(180)),
                "rev": "r-appearance",
                "options": [
                    ["key": "1", "label": "Yes", "keys": ["1"]],
                    ["key": "2", "label": "No", "keys": ["2"]],
                ],
            ]
        )
        let suffix = scheme == .dark ? "dark" : "light"
        try await withAppStyle(.glass) {
            let session = try await hostPanel(card, scheme: scheme) { elements in
                elements.contains { $0.id == "screen-countdown" }
                    && elements.contains { $0.id == "screen-warning-original" }
            }
            defer { session.close() }
            try session.saveShot("generic-screen-default-\(suffix)")
            let elements = session.elements()
            #expect(elements.contains { $0.label.contains(Self.deleteRiskText) && !$0.frame.isEmpty })
            let countdown = try #require(elements.first { $0.id == "screen-countdown" })
            #expect(!countdown.frame.isEmpty)
            assertCountdownLabel(countdown.label, allows: false)
        }
        try await withAppStyle(.beautiful) {
            let session = try await hostPanel(card, scheme: scheme) { elements in
                elements.contains { $0.id == "screen-countdown" }
                    && elements.contains { $0.id == "screen-warning-original" }
            }
            defer { session.close() }
            try session.saveShot("generic-screen-bui-\(suffix)")
            let elements = session.elements()
            #expect(elements.contains { $0.label.contains(Self.deleteRiskText) && !$0.frame.isEmpty })
            let countdown = try #require(elements.first { $0.id == "screen-countdown" })
            #expect(!countdown.frame.isEmpty)
        }
    }

    // MARK: Helpers

    private static func iso8601(_ date: Date) -> String {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime]
        return formatter.string(from: date)
    }

    private func assertCountdownLabel(_ label: String, allows: Bool) {
        let marker = "__TIME__"
        let template = allows
            ? String(localized: "Allowed automatically in \(marker)")
            : String(localized: "Denied automatically in \(marker)")
        let fragments = template.components(separatedBy: marker)
            .map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }
            .filter { !$0.isEmpty }
        #expect(!fragments.isEmpty)
        for fragment in fragments {
            #expect(label.contains(fragment), "Countdown label '\(label)' missing expected fragment '\(fragment)'")
        }
    }

    private func makeScreenInteraction(id: String, extra: [String: Any] = [:], dialog: [String: Any]) throws -> Interaction {
        var payload: [String: Any] = [
            "id": id,
            "machine_id": "box",
            "session_id": "s1",
            "kind": "screen",
            "screen": "Do you want to proceed?\n1. Yes\n2. No",
            "dialog": dialog,
        ]
        for (k, v) in extra { payload[k] = v }
        let data = try JSONSerialization.data(withJSONObject: payload)
        return try JSON.decoder.decode(Interaction.self, from: data)
    }

    private func withAppStyle(_ style: AppStyle, body: () async throws -> Void) async throws {
        let previous = AppStyle.current
        AppStyle.current = style
        defer { AppStyle.current = previous }
        try await body()
    }

    @MainActor
    private final class HostedPanel {
        private let window: UIWindow
        private let host: UIHostingController<AnyView>
        private let folder: URL
        private let disableAutomation: () -> Void
        private var closed = false

        init(window: UIWindow, host: UIHostingController<AnyView>, folder: URL, disableAutomation: @escaping () -> Void) {
            self.window = window
            self.host = host
            self.folder = folder
            self.disableAutomation = disableAutomation
        }

        func elements() -> [RuntimeCLI.Element] {
            RuntimeCLI.elements(matching: [:]).filter { RuntimeCLI.view(of: $0.object)?.window === window }
        }

        func waitFor(_ predicate: ([RuntimeCLI.Element]) -> Bool) async throws -> [RuntimeCLI.Element] {
            var current: [RuntimeCLI.Element] = []
            for _ in 0..<25 {
                try await Task.sleep(for: .milliseconds(80))
                current = elements()
                if predicate(current) { return current }
            }
            return current
        }

        func fittedHeight() -> CGFloat {
            host.view.layoutIfNeeded()
            return host.sizeThatFits(in: CGSize(width: 390, height: UIView.layoutFittingExpandedSize.height)).height
        }

        func saveShot(_ name: String) throws {
            guard let directory = ProcessInfo.processInfo.environment["PERSONA_SHOTS"], !directory.isEmpty else { return }
            let folder = URL(fileURLWithPath: directory, isDirectory: true)
            let image = UIGraphicsImageRenderer(bounds: window.bounds).image { _ in
                #expect(window.drawHierarchy(in: window.bounds, afterScreenUpdates: true))
            }
            let png = try #require(image.pngData())
            try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
            try png.write(to: folder.appending(path: name + ".png"))
        }

        func close() {
            guard !closed else { return }
            closed = true
            window.isHidden = true
            window.rootViewController = nil
            disableAutomation()
            try? FileManager.default.removeItem(at: folder)
        }
    }

    private func hostPanel(
        _ fixture: Interaction,
        locked: Bool = false,
        scheme: ColorScheme = .light,
        waitFor: ([RuntimeCLI.Element]) -> Bool
    ) async throws -> HostedPanel {
        let folder = FileManager.default.temporaryDirectory.appending(path: "screen-notice-\(UUID().uuidString)")
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.forgetRestoredForTests()
        let session = try JSON.decoder.decode(Session.self, from: Data(Self.sessionJSON.utf8))
        model.applySessions([MachineRef(group: "", id: fixture.machineID): [session]])
        model.replaceInteractions("", [fixture])
        let card = try #require(model.interactions(for: fixture.sessionKey).first)

        try setAutomation(true)
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 760)
        window.overrideUserInterfaceStyle = scheme == .dark ? .dark : .light

        let view = AnyView(
            InteractionPanel(interaction: card, locked: locked)
                .environment(model)
                .environment(\.cardRoom, 844)
                .environment(\.cardArea, 560)
                .environment(\.colorScheme, scheme)
                .dynamicTypeSize(.large)
                .padding(Theme.Space.l)
                .frame(maxWidth: .infinity, alignment: .top)
                .background(Theme.pageBackground)
        )
        let host = UIHostingController(rootView: view)
        host.safeAreaRegions = []
        window.rootViewController = host
        window.isHidden = false
        window.layoutIfNeeded()

        let panel = HostedPanel(window: window, host: host, folder: folder) { [self] in
            try? self.setAutomation(false)
        }
        _ = try await panel.waitFor(waitFor)
        return panel
    }

    private func setAutomation(_ on: Bool) throws {
        let handle = try #require(dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW))
        defer { dlclose(handle) }
        let set = try #require(dlsym(handle, "_AXSSetAutomationEnabled"))
        typealias Enable = @convention(c) (Int32) -> Void
        unsafeBitCast(set, to: Enable.self)(on ? 1 : 0)
    }
}
