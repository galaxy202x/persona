import SwiftUI
import PersonaWire
import Testing
import UIKit
@testable import Persona

/// The Sidebar layout's column lines its head and main conversation up with the list's rows (`AssistantSidebarUI.rowsLeading`,
/// measured on a row in the list). An iPhone Duo grown from split screen to full screen while an Agent's reply streamed
/// froze until the watchdog ended it (#12318): the list's frame swung between two widths 9 pt apart for ever inside one
/// layout pass, because the measured line moved the head, the head moved the list, and the list moved the line.
@MainActor struct SidebarRowsLineTests {
    /// A measure that only swings back to the one before it is the layout answering its own write, and is not written.
    @Test func aMeasureThatSwingsBackIsNotWrittenAgain() {
        var line = LayoutEchoGuard()
        let written = [(72.3, 0.0), (72.4, 0.01), (81.7, 0.02), (72.3, 0.03), (81.7, 0.04)].map { line.accepts($0.0, now: $0.1) }
        // The first line; the same line again; a new one; back to the one before at once (the echo the Duo looped on);
        // the line it kept.
        #expect(written == [true, false, true, false, false])
    }

    /// A real change is written: a new line, or the old one again after a while (turned there and back).
    @Test func aRealChangeIsWritten() {
        var line = LayoutEchoGuard()
        let written = [(16.0, 0.0), (88.0, 0.1), (16.0, 2.0), (24.0, 2.1)].map { line.accepts($0.0, now: $0.1) }
        #expect(written == [true, true, true, true])
    }

    /// However far in the line stands, the head and the main row never make the column wider than it is offered, so the
    /// line cannot move the list it is measured in (the frame the device's log showed swinging).
    @Test func theLineNeverMovesTheList() throws {
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "rows-line-" + UUID().uuidString))
        let state = UnifiedSidebar()
        let column = UnifiedSidebarColumn(state: state) { rows in
            List { if let rows { rows } }.listStyle(.plain)
        }
        let host = UIHostingController(rootView: column.environment(model))
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 320, height: 640)
        window.rootViewController = host
        window.isHidden = false
        defer { window.isHidden = true }
        func listFrame() throws -> CGRect {
            window.layoutIfNeeded()
            let list = try #require(Self.collectionView(in: host.view), "no list in the column")
            return list.convert(list.bounds, to: window)
        }
        let before = try listFrame()
        // The line far past the column's edge: a head or a main row standing on it would widen the column.
        state.ui.placeRows(at: 400)
        let after = try listFrame()
        #expect(abs(after.minX - before.minX) < 0.5 && abs(after.width - before.width) < 0.5,
                "the list moved from \(before) to \(after) when the line moved")
        #expect(after.width <= 320.5, "the list took \(after.width) pt of a 320 pt column")
    }

    private static func collectionView(in view: UIView) -> UICollectionView? {
        if let list = view as? UICollectionView { return list }
        for sub in view.subviews { if let list = collectionView(in: sub) { return list } }
        return nil
    }

    /// Out-of-range `List` cell geometry spikes (e.g. 60–80 pt global safe-area fallback during page switches) are
    /// rejected before reaching `LayoutEchoGuard`, preventing the top-left Assistant header from jumping right or
    /// locking out subsequent genuine insets. Expanded Duo regular sidebars always keep a deterministic leading inset.
    @Test func rowsLeadingRejectsGlobalSafeAreaSpikesAndKeepsDuoHeaderAligned() {
        let ui = AssistantSidebarUI()
        ui.placeRows(at: Theme.Space.s) // 8 pt nominal plain-list row inset
        #expect(ui.rowsLeading == Theme.Space.s)

        // Transient safe-area / global coordinate spikes must never overwrite `rowsLeading` or poison echo guard.
        for bogus: CGFloat in [-16, 60, 76, 84, 400, .nan, .infinity] {
            ui.placeRows(at: bogus)
            #expect(ui.rowsLeading == Theme.Space.s, "bogus inset \(bogus) must be rejected")
        }

        // A genuine in-range change immediately after rejected spikes is still accepted.
        ui.placeRows(at: Theme.Space.l)
        #expect(ui.rowsLeading == Theme.Space.l)

        // Expanded Duo regular sidebar ignores dynamic `rowsLeading` and stays locked to the Main Chat tile alignment.
        let expectedDuoLeading = Theme.Space.s + AssistantSidebar.headShift
        #expect(AssistantSidebar.unifiedHeaderLeading(rowsLeading: nil, duoRegular: true) == expectedDuoLeading)
        #expect(AssistantSidebar.unifiedHeaderLeading(rowsLeading: 76, duoRegular: true) == expectedDuoLeading)
        #expect(AssistantSidebar.unifiedHeaderLeading(rowsLeading: Theme.Space.l, duoRegular: true) == expectedDuoLeading)

        // Non-Duo layouts still accept valid in-range measurements and fall back safely on out-of-range values.
        #expect(AssistantSidebar.unifiedHeaderLeading(rowsLeading: Theme.Space.s, duoRegular: false) == Theme.Space.s + AssistantSidebar.headShift)
        #expect(AssistantSidebar.unifiedHeaderLeading(rowsLeading: 76, duoRegular: false) == Theme.Space.xl)
        #expect(AssistantSidebar.unifiedHeaderLeading(rowsLeading: -4, duoRegular: false) == Theme.Space.xl)
    }

    /// The sidebar top-left fold button stays borderless (no circular glass/fill frame) with a 44 pt tap target.
    @Test func sidebarFoldButtonIsBorderlessWithComfortableTapTarget() throws {
        let appleRoot = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        let source = try String(contentsOf: appleRoot.appending(path: "Persona/Views/Assistant/AssistantSidebar.swift"), encoding: .utf8)
        let marker = try #require(source.range(of: "if part == .header {"))
        let end = try #require(source.range(of: "} else if besideBar {", range: marker.upperBound..<source.endIndex))
        let snippet = String(source[marker.lowerBound..<end.lowerBound])
        #expect(!snippet.contains("AssistantTopBar.circle("), "fold button must not wrap in circular glass surface")
        #expect(snippet.contains("Theme.Size.tapTarget"))
        #expect(snippet.contains(".contentShape(.rect)"))
        #expect(snippet.contains("sidebar-fold-column"))
    }

    /// Coordinated sidebar ↔ `DuoLeadingIconRail` transition moves the divider monotonically (`320 ↔ 56`),
    /// never shows the rail alongside a half-collapsed sidebar, and keeps portrait overlay detail stationary.
    @Test func coordinatedSidebarRailTransitionIsMonotonicWithoutOverlap() {
        #expect(SplitColumnState.shouldUseCoordinatedToggle(hasLeadingRail: true, reduceMotion: false, hasSplit: true))
        #expect(!SplitColumnState.shouldUseCoordinatedToggle(hasLeadingRail: false, reduceMotion: false, hasSplit: true))
        #expect(!SplitColumnState.shouldUseCoordinatedToggle(hasLeadingRail: true, reduceMotion: true, hasSplit: true))
        #expect(!SplitColumnState.shouldUseCoordinatedToggle(hasLeadingRail: true, reduceMotion: false, hasSplit: false))

        let landscape = SplitRailTransitionGeometry(totalWidth: 951, sidebarWidth: 320, railWidth: 56, beside: true)
        let start = landscape.frame(progress: 0, expanding: false)
        let mid = landscape.frame(progress: 0.5, expanding: false)
        let end = landscape.frame(progress: 1, expanding: false)

        // Collapse start: full sidebar open, rail completely hidden, detail at 320.
        #expect(start.dividerX == 320)
        #expect(start.sidebarAlpha == 1)
        #expect(start.railAlpha == 0)
        #expect(start.detailLeadingX == 320)

        // Mid-collapse: rail is still hidden (zero rail + half-sidebar overlap) and detail has monotonically expanded.
        #expect(mid.dividerX == 188)
        #expect(mid.railAlpha == 0)
        #expect(mid.sidebarAlpha == 1)
        #expect(mid.detailLeadingX == 188)
        #expect(mid.detailLeadingX < start.detailLeadingX)

        // Collapse end: exact rail landing at 56 pt, sidebar gone, rail fully visible.
        #expect(end.dividerX == 56)
        #expect(end.sidebarAlpha == 0)
        #expect(end.railAlpha == 1)
        #expect(end.detailLeadingX == 56)

        // Monotonic sweep across 20 steps: divider and detail leading edge never reverse or jump.
        var lastDivider = CGFloat.infinity
        for step in 0...20 {
            let f = landscape.frame(progress: CGFloat(step) / 20, expanding: false)
            #expect(f.dividerX <= lastDivider + 0.001)
            #expect(f.detailLeadingX == f.dividerX)
            lastDivider = f.dividerX
        }

        // Expand is the clean mirror from 56 → 320.
        let expStart = landscape.frame(progress: 0, expanding: true)
        let expMid = landscape.frame(progress: 0.5, expanding: true)
        let expEnd = landscape.frame(progress: 1, expanding: true)
        #expect(expStart.dividerX == 56 && expStart.railAlpha == 1 && expStart.sidebarAlpha == 0)
        #expect(expMid.dividerX == 188 && expMid.railAlpha == 0 && expMid.sidebarAlpha == 1)
        #expect(expEnd.dividerX == 320 && expEnd.railAlpha == 0 && expEnd.sidebarAlpha == 1)

        // Portrait overlay (`beside == false`): detail leading edge stays fixed at 56 pt across the entire fold (zero reflow).
        let portrait = SplitRailTransitionGeometry(totalWidth: 669, sidebarWidth: 264, railWidth: 56, beside: false)
        for step in 0...10 {
            let f = portrait.frame(progress: CGFloat(step) / 10, expanding: false)
            #expect(f.detailLeadingX == 56)
        }
        #expect(portrait.frame(progress: 0, expanding: false).overlayDimAlpha == Theme.Split.overDim)
        #expect(portrait.frame(progress: 1, expanding: false).overlayDimAlpha == 0)
    }

    /// Duo expanded sidebar density: compact default width (~264 pt), portrait overlay preserved, adaptive 1-row grid
    /// for ≤ 5 nav entries (eliminating an orphan 2nd-row "More"), and Moshi-style divider resize + threshold collapse.
    @Test func duoSidebarDensityAdaptiveGridAndThresholdCollapse() {
        #expect(Theme.Size.sidebarPhone >= 256 && Theme.Size.sidebarPhone <= 268)
        #expect(Theme.Size.sidebarPhone == 264)
        #expect(669 - Theme.Size.sidebarPhone < Theme.Size.splitPageMinPhone, "Duo portrait keeps overlay posture")
        #expect(951 - Theme.Size.sidebarPhone >= Theme.Size.splitPageMinPhone, "Duo landscape keeps side-by-side posture")

        // Adaptive nav grid fits 1..5 entries on a single compact row and wraps to 4 columns for 6+.
        #expect(AssistantSidebar.duoGridColumnCount(for: 1) == 1)
        #expect(AssistantSidebar.duoGridColumnCount(for: 4) == 4)
        #expect(AssistantSidebar.duoGridColumnCount(for: 5) == 5)
        #expect(AssistantSidebar.duoGridColumnCount(for: 6) == 4)
        #expect(AssistantSidebar.duoGridColumnCount(for: 8) == 4)

        // Moshi-style divider drag resize & threshold collapse model.
        let model = SidebarDragResizeModel(
            minWidth: Theme.Split.phoneWidthMin,
            maxWidth: Theme.Split.phoneWidthMax,
            collapseThreshold: Theme.Split.phoneCollapseThreshold,
            defaultWidth: Theme.Size.sidebarPhone,
            railWidth: Theme.Shell.tabBarItemWidth
        )
        // Normal resize right stays unarmed and clamps within [220, 340].
        let wider = model.sample(startWidth: 264, dx: 40, opening: false)
        #expect(wider.line == 304 && !wider.collapseArmed && wider.scrimAlpha == 0)
        #expect(model.outcome(line: wider.line, velocity: 0, opening: false, beside: true) == .resize(width: 304))

        // Dragging right past maxWidth clamps cleanly.
        let overMax = model.sample(startWidth: 264, dx: 200, opening: false)
        #expect(overMax.line == 340 && !overMax.collapseArmed)

        // Narrowing between threshold (180) and minWidth (220) stays unarmed and snaps back to minWidth on release.
        let nearMin = model.sample(startWidth: 264, dx: -70, opening: false)
        #expect(nearMin.line == 194 && !nearMin.collapseArmed && nearMin.scrimAlpha == 0)
        #expect(model.outcome(line: nearMin.line, velocity: 0, opening: false, beside: true) == .resize(width: 220))

        // Crossing below collapse threshold (180) arms collapse with dark scrim + centered ×, collapsing on release.
        let armed = model.sample(startWidth: 264, dx: -100, opening: false)
        #expect(armed.line == 164 && armed.collapseArmed && armed.scrimAlpha == Theme.Split.collapseScrim)
        #expect(model.outcome(line: armed.line, velocity: 0, opening: false, beside: true) == .collapse(landingLine: 56))

        // Pulling back above threshold before release disarms collapse and restores normal appearance.
        let disarmed = model.sample(startWidth: 264, dx: -40, opening: false)
        #expect(disarmed.line == 224 && !disarmed.collapseArmed && disarmed.scrimAlpha == 0)
        #expect(model.outcome(line: disarmed.line, velocity: 0, opening: false, beside: true) == .resize(width: 224))

        // Fast leftward fling collapses immediately even above threshold.
        #expect(model.outcome(line: 240, velocity: -700, opening: false, beside: true) == .collapse(landingLine: 56))

        // Dragging right from collapsed rail past halfway reopens to defaultWidth.
        #expect(model.outcome(line: 200, velocity: 0, opening: true, beside: true) == .resize(width: 264))
        #expect(model.outcome(line: 90, velocity: 0, opening: true, beside: true) == .collapse(landingLine: 56))
    }
}

/// The regular Duo header has only the whole-section fold and New Chat. Group folds stay in the list;
/// pin capability, an empty list and a saved fold must never introduce another header control.
@MainActor @Suite(.serialized)
struct DuoChatsHeadingTests {
    enum Content: CaseIterable { case pinned, legacy, empty }

    @Test(arguments: Content.allCases, [(false, false), (false, true), (true, false), (true, true)])
    func headingAndGroupFolds(content: Content, presentation: (Bool, Bool)) async throws {
        let (regular, folded) = presentation
        try automation(true)
        defer { try? automation(false) }
        let keys = ["sidebar.fold.chats", "sidebar.fold.directions", "assistant.sidebar.recent.folded"]
        let saved = keys.map { UserDefaults.standard.object(forKey: $0) }
        defer {
            for (key, value) in zip(keys, saved) {
                if let value { UserDefaults.standard.set(value, forKey: key) }
                else { UserDefaults.standard.removeObject(forKey: key) }
            }
        }
        let chatsFold = StoredValue(wrappedValue: false, keys[0])
        let directionsFold = StoredValue(wrappedValue: false, keys[1])
        let recentFold = StoredValue(wrappedValue: false, keys[2])
        chatsFold.wrappedValue = folded
        directionsFold.wrappedValue = false
        recentFold.wrappedValue = false

        let folder = FileManager.default.temporaryDirectory.appending(path: "duo-heading-" + UUID().uuidString)
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        defer { try? FileManager.default.removeItem(at: folder) }
        model.forgetRestoredForTests()
        model.apiForTests = FakeHub().client
        let pins = content == .pinned
        let leaders = content == .empty ? "[]" : #"["direction"]"#
        let settings = """
        {"machine_id":"hub","launcher":"claude","cwd":"/work","conversations":[],
         "leaders":\(leaders),"conversation_pins_supported":\(pins),"conversation_pins_orthogonal":\(pins),
         "pinned_conversations":[{"conversation_id":"direction","machine_id":"hub"}]}
        """
        model.assistantSettingsSaved(try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(settings.utf8)))
        if content != .empty {
            let sessions = try ["direction", "recent"].map { id in
                try JSON.decoder.decode(Session.self, from: Data("""
                {"machine_id":"hub","session_id":"\(id)","title":"\(id)","assistant":true,
                 "status":"idle","state":"idle","updated_at":"2026-12-27T00:00:00Z"}
                """.utf8))
            }
            model.applySessions([MachineRef(group: "", id: "hub"): sessions])
            #expect(model.assistantConversations.count == 2)
        }
        var created = 0
        let sidebar = AssistantSidebar(current: nil, open: { _ in }, openDirectionAgent: { _ in },
                                       newConversation: { created += 1 }, openProfile: {}, openRoutines: {},
                                       openKnowledge: {}, openSettings: nil, drawer: nil, part: .rows)
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.rootViewController = UIHostingController(rootView:
            List { sidebar }.listStyle(.plain).frame(width: 360)
                .environment(model).environment(\.duoRegularWindow, regular))
        window.makeKeyAndVisible()
        defer { window.isHidden = true }
        func elements() -> [RuntimeCLI.Element] {
            window.layoutIfNeeded()
            return RuntimeCLI.elements(matching: [:]).filter { RuntimeCLI.view(of: $0.object)?.window === window }
        }
        func find(_ id: String) -> RuntimeCLI.Element? { elements().first { $0.id == id } }
        func settle() async throws { try await Task.sleep(for: .milliseconds(300)); window.layoutIfNeeded() }
        try await settle()
        let heading = try #require(find("sidebar-fold-chats"))
        #expect(heading.value == String(localized: folded ? "Collapsed" : "Expanded"))
        #expect(find("sidebar-chats-filter-toggle") == nil, "the redundant header control stays removed")
        #expect((find("sidebar-chats-add") != nil) == regular, "compact keeps its existing header")
        if regular {
            try #require(find("sidebar-chats-add")?.object.accessibilityActivate() == true)
            #expect(created == 1)
        }
        if folded {
            #expect(find("sidebar-conversation") == nil)
            #expect(find("sidebar-directions-fold") == nil)
            #expect(find("sidebar-recent-fold") == nil)
            try #require(heading.object.accessibilityActivate())
            try await settle()
            #expect(!chatsFold.wrappedValue)
        }
        if content != .empty {
            #expect(find("sidebar-conversation") != nil, "opening the heading restores its chats")
            #expect((find("sidebar-directions-fold") != nil) == (regular && content == .legacy))
            if regular && content == .legacy {
                try #require(find("sidebar-directions-fold")?.object.accessibilityActivate() == true)
                try await settle()
                #expect(directionsFold.wrappedValue)
                #expect(find("sidebar-recent-fold") != nil, "folding directions leaves Recent available")
                try #require(find("sidebar-directions-fold")?.object.accessibilityActivate() == true)
                try await settle()
                #expect(!directionsFold.wrappedValue)
            }
            let recent = try #require(find("sidebar-recent-fold"))
            let collapse = try #require(recent.object.accessibilityCustomActions?.first {
                $0.name == String(localized: "Collapse")
            })
            try #require(collapse.actionHandler?(collapse) == true)
            try await settle()
            #expect(recentFold.wrappedValue, "Recent keeps its own fold")
        } else {
            #expect(find("sidebar-conversation") == nil)
            #expect(find("sidebar-directions-fold") == nil)
        }
        try #require(find("sidebar-fold-chats")?.object.accessibilityActivate() == true)
        try await settle()
        #expect(chatsFold.wrappedValue)
        #expect(find("sidebar-conversation") == nil)
        #expect(find("sidebar-directions-fold") == nil)
        #expect(find("sidebar-recent-fold") == nil)
    }

    /// Unfolded iPhone Duo landscape (`isPhone`, regular width, `sideBars`, not drawer) shares one tight bottom
    /// baseline across the left sidebar footer and right chat composer, while compact iPhones, folded Duo outer
    /// cover displays, unfolded Duo portrait, and iPads remain completely untouched.
    @Test func duoExpandedLandscapeBottomLayoutAlignsColumnsAndLeavesOtherPosturesUntouched() {
        // Active ONLY on unfolded iPhone Duo landscape.
        #expect(DuoExpandedBottomLayout.isActive(isPhone: true, isRegularWidth: true, sideBars: true, inDrawer: false))
        // Zero regression on all other postures.
        #expect(!DuoExpandedBottomLayout.isActive(isPhone: true, isRegularWidth: false, sideBars: false, inDrawer: false), "compact iPhone")
        #expect(!DuoExpandedBottomLayout.isActive(isPhone: true, isRegularWidth: false, sideBars: true, inDrawer: false), "folded Duo outer screen")
        #expect(!DuoExpandedBottomLayout.isActive(isPhone: true, isRegularWidth: true, sideBars: false, inDrawer: false), "unfolded Duo portrait")
        #expect(!DuoExpandedBottomLayout.isActive(isPhone: false, isRegularWidth: true, sideBars: true, inDrawer: false), "iPad")
        #expect(!DuoExpandedBottomLayout.isActive(isPhone: true, isRegularWidth: true, sideBars: true, inDrawer: true), "drawer")

        // Tightened resting bottom clearance clears the Home Indicator and display corners without stacking 34 + 8 pt.
        let withIndicator = DuoExpandedBottomLayout.restingBottomClearance(windowSafeBottom: 34)
        let withoutIndicator = DuoExpandedBottomLayout.restingBottomClearance(windowSafeBottom: 0)
        #expect(withIndicator == Theme.Space.l + Theme.Space.xs)
        #expect(withoutIndicator == Theme.Space.l)

        // Chat composer bottom padding: tightened on Duo landscape at rest, compact above docked keyboard, unchanged elsewhere.
        #expect(DuoExpandedBottomLayout.chatFooterBottomPadding(duoLandscapeClearance: withIndicator, composerTyping: false) == withIndicator)
        #expect(DuoExpandedBottomLayout.chatFooterBottomPadding(duoLandscapeClearance: nil, composerTyping: true) == Theme.Space.xs)
        #expect(DuoExpandedBottomLayout.chatFooterBottomPadding(duoLandscapeClearance: nil, composerTyping: false) == Theme.Space.s)

        // Left sidebar footer aligns optically on the composer midline (44 pt pills + 2 pt = 48 pt composer) and never clips at 0 safe area.
        let sidebarLandscape = DuoExpandedBottomLayout.sidebarFooterBottomPadding(duoLandscapeSafeBottom: 34, isDuoRegularSidebar: true)
        #expect(sidebarLandscape == withIndicator + Theme.Space.xxs)
        let sidebarZeroSafe = DuoExpandedBottomLayout.sidebarFooterBottomPadding(duoLandscapeSafeBottom: 0, isDuoRegularSidebar: true)
        #expect(sidebarZeroSafe == withoutIndicator + Theme.Space.xxs)
        // Duo portrait / iPad and compact keep existing paddings.
        #expect(DuoExpandedBottomLayout.sidebarFooterBottomPadding(duoLandscapeSafeBottom: nil, isDuoRegularSidebar: true) == Theme.Space.s)
        #expect(DuoExpandedBottomLayout.sidebarFooterBottomPadding(duoLandscapeSafeBottom: nil, isDuoRegularSidebar: false) == Theme.Space.m)

        // Floating transcript overlap avoids double-counting `paneSafeBottom` when container bottom safe area is ignored.
        #expect(DuoExpandedBottomLayout.floatingUnderFooter(footerHeight: 80, paneSafeBottom: 34, ignoresContainerBottomSafeArea: true) == 80)
        #expect(DuoExpandedBottomLayout.floatingUnderFooter(footerHeight: 80, paneSafeBottom: 34, ignoresContainerBottomSafeArea: false) == 114)
    }

    private func automation(_ enabled: Bool) throws {
        let library = try #require(dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW))
        defer { dlclose(library) }
        let set = try #require(dlsym(library, "_AXSSetAutomationEnabled"))
        typealias SetEnabled = @convention(c) (Int32) -> Void
        unsafeBitCast(set, to: SetEnabled.self)(enabled ? 1 : 0)
    }
}
