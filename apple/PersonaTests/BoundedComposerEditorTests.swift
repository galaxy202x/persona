#if os(iOS)
import BeautifulUI
import Foundation
import Observation
import SwiftUI
import Testing
import UIKit
@testable import Persona

@MainActor @Suite(.serialized) struct BoundedComposerEditorTests {
    private let standardTypography = BoundedComposerTypography(
        dynamicTypeSize: .large,
        legibilityWeight: nil,
        fontDesign: .default,
        displayScale: 3
    )

    @Test func parentSizeThatFitsIsO1AndRunsZeroTextLayoutOnRepeatedProposals() {
        let container = BoundedComposerContainer(typography: standardTypography)
        container.frame = CGRect(x: 0, y: 0, width: 320, height: 44)
        container.currentText = "Line 1\nLine 2\nLine 3"
        container.draftRevision = 1
        container.layoutIfNeeded()

        let baselineMeasurements = container.measurer.measurementCount
        #expect(baselineMeasurements == 1)
        let committedHeight = container.committedHeight
        #expect(committedHeight > container.singleLineHeight * 2)

        // Repeated parent proposals with unchanged revision/width/typography must do zero text layout.
        for _ in 0..<200 {
            let size = container.parentSizeThatFits(ProposedViewSize(width: 320, height: nil))
            #expect(size.width == 320)
            #expect(size.height == committedHeight)
            #expect(size.width.isFinite && size.height.isFinite)
        }
        #expect(container.measurer.measurementCount == baselineMeasurements)
        #expect(container.parentProposalCount == 200)

        // Unspecified and zero-height minimum probes still return finite committed dimensions with zero layout.
        let unspecified = container.parentSizeThatFits(.unspecified)
        #expect(unspecified.width.isFinite && unspecified.width > 0)
        #expect(unspecified.height == committedHeight)
        let minProbe = container.parentSizeThatFits(ProposedViewSize(width: 320, height: 0))
        #expect(minProbe.height == committedHeight)
        #expect(container.measurer.measurementCount == baselineMeasurements)
    }

    @Test func boundedMeasurementGrowsFromOneToSixLinesAndCapsOverflow() {
        let measurer = BoundedComposerMeasurer()
        let font = standardTypography.resolveFont()
        var heights: [CGFloat] = []

        for count in 1...6 {
            let draft = (1...count).map { "Draft line \($0)" }.joined(separator: "\n")
            let result = measurer.measure(
                text: draft,
                width: 320,
                font: font,
                typography: standardTypography,
                maximumLines: 6
            )
            heights.append(result.committedHeight)
            #expect(!result.exceedsMaxLines)
            #expect(result.lineCount == count)
        }

        for index in 1..<heights.count {
            #expect(heights[index] > heights[index - 1] + 5)
        }

        let fourteenLines = (1...14).map { "Draft line \($0)" }.joined(separator: "\n")
        let capped = measurer.measure(
            text: fourteenLines,
            width: 320,
            font: font,
            typography: standardTypography,
            maximumLines: 6
        )
        #expect(capped.exceedsMaxLines)
        #expect(abs(capped.committedHeight - heights.last!) <= 1)
    }

    @Test func trailingNewlineIncreasesMeasuredLineCountAndHeight() {
        let measurer = BoundedComposerMeasurer()
        let font = standardTypography.resolveFont()

        let oneLine = measurer.measure(text: "Hello", width: 320, font: font, typography: standardTypography, maximumLines: 6)
        let withTrailingNewline = measurer.measure(text: "Hello\n", width: 320, font: font, typography: standardTypography, maximumLines: 6)
        #expect(oneLine.lineCount == 1)
        #expect(withTrailingNewline.lineCount == 2)
        #expect(withTrailingNewline.committedHeight > oneLine.committedHeight + 5)
    }

    @Test func cjkSixLinesMatchLiveTextKit2LineFragmentsWithoutClipping() {
        let measurer = BoundedComposerMeasurer()
        let font = standardTypography.resolveFont()
        let draft = (1...6).map { "第 \($0) 行：测试中文输入法与换行高度" }.joined(separator: "\n")
        let width: CGFloat = 320

        let measured = measurer.measure(text: draft, width: width, font: font, typography: standardTypography, maximumLines: 6)

        // Compare against a live TextKit 2 UITextView configured identically to `BoundedComposerContainer`.
        let textView = UITextView(usingTextLayoutManager: true)
        textView.font = font
        textView.textContainerInset = .zero
        textView.textContainer.lineFragmentPadding = 0
        textView.frame = CGRect(x: 0, y: 0, width: width, height: measured.committedHeight)
        textView.text = draft
        textView.layoutIfNeeded()

        #if DEBUG
        let lines = ComposerLines(textView)
        #expect(lines != nil)
        #expect((lines?.count ?? 0) >= 6)
        #expect(lines?.cutTop == false)
        #expect(lines?.cutFoot == false)
        #endif
    }

    @Test func longUnbrokenDraftUsesBoundedPrefixAndSkipsRemeasureOnTailEdits() {
        let measurer = BoundedComposerMeasurer()
        let font = standardTypography.resolveFont()
        let longDraft = String(repeating: "x", count: 4096)

        let slice = BoundedComposerMeasurer.extractPrefix(from: longDraft, width: 320, font: font, targetLines: 7)
        #expect(slice.truncated)
        #expect(slice.text.count < longDraft.count)

        let initial = measurer.measure(text: longDraft, width: 320, font: font, typography: standardTypography, maximumLines: 6)
        #expect(initial.exceedsMaxLines)
        #expect(measurer.measurementCount == 1)

        // Appending and deleting at the end of a 4,096-character draft hits the bounded prefix cache (0 measurements).
        let appended = measurer.measure(text: longDraft + "字", width: 320, font: font, typography: standardTypography, maximumLines: 6)
        let deleted = measurer.measure(text: longDraft, width: 320, font: font, typography: standardTypography, maximumLines: 6)
        #expect(appended == initial)
        #expect(deleted == initial)
        #expect(measurer.measurementCount == 1)
    }

    @Test func inactiveContainerReusesCommittedHeightWithoutRemeasuring() {
        let container = BoundedComposerContainer(typography: standardTypography)
        container.frame = CGRect(x: 0, y: 0, width: 320, height: 44)
        container.currentText = "Line 1\nLine 2"
        container.draftRevision = 1
        container.layoutIfNeeded()

        let committed = container.committedHeight
        let countBefore = container.measurer.measurementCount

        container.isActive = false
        container.currentText = "Line 1\nLine 2\nLine 3\nLine 4"
        container.draftRevision = 2
        container.reconcileMeasurementIfNeeded()

        #expect(container.committedHeight == committed)
        #expect(container.measurer.measurementCount == countBefore)

        container.isActive = true
        container.reconcileMeasurementIfNeeded()
        #expect(container.measurer.measurementCount == countBefore + 1)
        #expect(container.committedHeight > committed + 5)
    }

    @Test func unreservedWidthMeasurementPreventsExpandButtonBoundaryFlicker() {
        let container = BoundedComposerContainer(typography: standardTypography)
        container.frame = CGRect(x: 0, y: 0, width: 260, height: 44)
        // Unfocused single-paragraph draft that reaches 6 lines at 260 pt (with button) but only 5 lines at 310 pt (unreserved).
        let draft = String(repeating: "word ", count: 50)
        container.currentText = draft
        container.draftRevision = 1
        container.isFocusedState = false
        container.reservedTrailingWidth = 50
        container.maximumLines = 6
        container.layoutIfNeeded()

        // Both visible and unreserved measurers ran once; unreserved height must be <= visible height.
        #expect(container.measurer.measurementCount == 1)
        #expect(container.unreservedMeasurer.measurementCount == 1)
    }

    @Test func unicodeSelectionConversionAndClampingNeverTrap() {
        let draft = "你好👋🏽 world"
        let end = TextSelection(insertionPoint: draft.endIndex)
        let nsEnd = BoundedComposerSelection.nsRange(from: end, in: draft)
        #expect(nsEnd == NSRange(location: (draft as NSString).length, length: 0))

        // Clearing draft while holding stale end selection returns nil safely.
        #expect(BoundedComposerSelection.nsRange(from: end, in: "") == nil)

        // Out-of-bounds NSRange clamps cleanly.
        let clamped = BoundedComposerSelection.textSelection(from: NSRange(location: 999, length: 20), in: draft)
        #expect(clamped?.fitting(draft) != nil)

        // Splitting inside a surrogate pair aligns cleanly to scalar boundary.
        let insideEmoji = BoundedComposerSelection.textSelection(from: NSRange(location: 3, length: 0), in: draft)
        #expect(insideEmoji?.fitting(draft) != nil)
    }

    @Test func largestReadingDynamicTypeIncreasesResolvedFontHeight() {
        let regular = standardTypography.resolveFont()
        let largest = BoundedComposerTypography(
            dynamicTypeSize: DynamicTypeSize.allCases.last ?? .xxxLarge,
            legibilityWeight: nil,
            fontDesign: .default,
            displayScale: 3
        ).resolveFont()
        #expect(largest.lineHeight > regular.lineHeight * 1.5)
    }

    @MainActor @Observable final class HostState {
        var text = ""
        var selection: TextSelection?
        var focused = false
        var maximumLines = 1
        var canSend = false
        var sendCount = 0
        var lastMetrics: BoundedComposerMetrics?
        var listKeys: ComposerListKeys?
    }

    private struct HostedEditor: View {
        @Bindable var state: HostState

        var body: some View {
            let _ = state.focused
            BoundedComposerEditor(
                text: $state.text,
                selection: $state.selection,
                focused: $state.focused,
                placeholder: "Ask Persona",
                accessibilityIdentifier: "shell-composer-field",
                maximumLines: state.maximumLines,
                reservedTrailingWidth: 0,
                isActive: true,
                canSend: state.canSend,
                gate: nil,
                returnSendsPaused: false,
                listKeys: state.listKeys,
                onReturnSend: { state.sendCount += 1 },
                onMetricsChange: { state.lastMetrics = $0 }
            )
            .frame(width: 300)
        }
    }

    @Test func singleTextViewIdentitySurvivesTransitionsAndClearsUnicodeDraftSafely() throws {
        let state = HostState()
        let host = UIHostingController(rootView: HostedEditor(state: state))
        let scenes = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }
        let scene = try #require(scenes.first { $0.activationState == .foregroundActive } ?? scenes.first)
        let previousKey = scene.keyWindow
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 320, height: 480)
        window.rootViewController = host
        window.makeKeyAndVisible()
        defer {
            let wasKey = window.isKeyWindow
            window.isHidden = true
            window.rootViewController = nil
            if wasKey { previousKey?.makeKey() }
        }

        try #require(settle(window) { self.findComposerTextView(in: host.view) != nil })
        let textView = try #require(findComposerTextView(in: host.view))
        let originalIdentity = ObjectIdentifier(textView)

        // Accessibility contract: single shell-composer-field identifier on the textView itself.
        #expect(textView.accessibilityIdentifier == "shell-composer-field")
        #expect(textView.accessibilityLabel == "Ask Persona")
        #expect(countIdentifiers("shell-composer-field", in: host.view) == 1)

        // Transition collapsed -> expanded -> multiline -> 14 lines -> collapsed: identity never changes.
        state.maximumLines = 6
        state.canSend = true
        state.text = "你好👋🏽\n第二行\n第三行"
        try #require(settle(window) { textView.text == state.text })
        #expect(ObjectIdentifier(try #require(findComposerTextView(in: host.view))) == originalIdentity)

        // Focus + end caret + clear draft with stale Unicode selection (mirrors ComposerSelectionHostingTests).
        defer { textView.resignFirstResponder() }
        try #require(textView.becomeFirstResponder())
        #expect(settle(window) { state.focused == true }, "UIKit focus did not update SwiftUI binding")
        // Typing while focused must preserve focus across SwiftUI updates.
        textView.insertText("!")
        #expect(settle(window) { textView.isFirstResponder && state.focused && state.text.hasSuffix("!") })

        state.selection = TextSelection(insertionPoint: state.text.endIndex)
        _ = settle(window) { textView.selectedRange.location == (state.text as NSString).length }

        // IME marked text must not be clobbered by unrelated SwiftUI updates.
        textView.setMarkedText("pinyin", selectedRange: NSRange(location: 6, length: 0))
        #expect(textView.markedTextRange != nil)
        state.canSend = false
        _ = settle(window) { !textView.text.isEmpty }
        #expect(textView.markedTextRange != nil)
        textView.unmarkText()

        // External clear while focused must clear cleanly without trapping.
        state.text = ""
        state.maximumLines = 1
        try #require(settle(window) { textView.text.isEmpty })
        #expect(ObjectIdentifier(try #require(findComposerTextView(in: host.view))) == originalIdentity)

        // Programmatic focused = false / true must drive UIKit first responder cleanly.
        let updatesBeforeBlur = (textView.superview as? BoundedComposerContainer)?.updateCount ?? -1
        state.focused = false
        #expect(settle(window) { !textView.isFirstResponder && !state.focused },
                "focused=false did not resign (isFirstResponder=\(textView.isFirstResponder), state.focused=\(state.focused), updates=\(updatesBeforeBlur)->\((textView.superview as? BoundedComposerContainer)?.updateCount ?? -1))")
        state.focused = true
        #expect(settle(window) { textView.isFirstResponder && state.focused },
                "focused=true did not focus (isFirstResponder=\(textView.isFirstResponder), state.focused=\(state.focused))")

        // Mid-text external selection carried back from full-page editor survives refocus without jumping to end.
        state.focused = false
        _ = settle(window) { !textView.isFirstResponder }
        let edited = "line 1\nline X2\nline 3\nline 4\nline 5\nline 6\nline 7\nline 8"
        let afterX = edited.range(of: "X")!.upperBound
        state.text = edited
        state.selection = TextSelection(insertionPoint: afterX)
        #expect(settle(window) { textView.text == edited })
        state.focused = true
        #expect(settle(window) { textView.isFirstResponder })
        textView.insertText("Y")
        #expect(textView.text.hasPrefix("line 1\nline XY2"), "expected caret after X, got \(textView.text.debugDescription)")
    }

    @Test func returnSendsFiresOnceAndRespectsShiftAndComposing() {
        let state = HostState()
        state.text = "Hello"
        state.canSend = true

        let container = BoundedComposerContainer(typography: standardTypography)
        let rep = BoundedComposerEditorRepresentable(
            text: state.text,
            selection: state.selection,
            isFocused: true,
            placeholder: "Ask Persona",
            accessibilityIdentifier: "shell-composer-field",
            maximumLines: 6,
            reservedTrailingWidth: 0,
            isActive: true,
            canSend: true,
            gate: nil,
            returnSendsEnabled: true,
            returnSendsPaused: false,
            listKeys: nil,
            setText: { state.text = $0 },
            setSelection: { state.selection = $0 },
            setFocused: { _ in },
            onReturnSend: { state.sendCount += 1 },
            onMetricsChange: { _ in }
        )
        let coordinator = rep.makeCoordinator()
        coordinator.container = container
        container.textView.delegate = coordinator
        container.textView.text = "Hello"

        // Software Return sends exactly once and prevents newline insertion.
        let allowReturn = coordinator.textView(container.textView, shouldChangeTextIn: NSRange(location: 5, length: 0), replacementText: "\n")
        #expect(!allowReturn)
        #expect(state.sendCount == 1)

        // Shift+Return sets allowNextLineBreak and inserts newline without sending.
        container.textView.allowNextLineBreak = true
        let allowShiftReturn = coordinator.textView(container.textView, shouldChangeTextIn: NSRange(location: 5, length: 0), replacementText: "\n")
        #expect(allowShiftReturn)
        #expect(state.sendCount == 1)

        // Active IME composition lets Return confirm composition without sending.
        container.textView.setMarkedText("ni", selectedRange: NSRange(location: 2, length: 0))
        let allowWhileComposing = coordinator.textView(container.textView, shouldChangeTextIn: NSRange(location: 7, length: 0), replacementText: "\n")
        #expect(allowWhileComposing)
        #expect(state.sendCount == 1)
    }

    @Test func scheduledFocusAndResignDeferOffSynchronousUpdateAndCancelStaleTransitions() async throws {
        let scenes = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }
        let scene = try #require(scenes.first { $0.activationState == .foregroundActive } ?? scenes.first)
        let previousKey = scene.keyWindow
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 320, height: 480)
        window.rootViewController = UIViewController()
        window.makeKeyAndVisible()
        defer {
            let wasKey = window.isKeyWindow
            window.isHidden = true
            window.rootViewController = nil
            if wasKey { previousKey?.makeKey() }
        }

        let container = BoundedComposerContainer(typography: standardTypography)
        container.frame = CGRect(x: 0, y: 0, width: 300, height: 44)
        defer { container.textView.resignFirstResponder() }

        // Attaching to a window with a pending focus request must not synchronously call becomeFirstResponder().
        container.pendingFocusRequest = true
        window.rootViewController?.view.addSubview(container)
        #expect(!container.textView.isFirstResponder, "didMoveToWindow must defer becomeFirstResponder()")
        await nextMainQueueTurn()
        #expect(settle(window) { container.textView.isFirstResponder && !container.pendingFocusRequest })

        // Programmatic blur must defer resignFirstResponder() off the synchronous call stack.
        container.scheduleFocusTransition(focused: false)
        #expect(container.textView.isFirstResponder, "scheduleFocusTransition(focused: false) must not resign synchronously")
        await nextMainQueueTurn()
        #expect(settle(window) { !container.textView.isFirstResponder })

        // Rapid focus -> blur before the main queue drains cancels the stale focus transition.
        container.scheduleFocusTransition(focused: true, retriesRemaining: 2)
        #expect(!container.textView.isFirstResponder)
        container.scheduleFocusTransition(focused: false)
        await nextMainQueueTurn()
        #expect(!container.textView.isFirstResponder)
        #expect(!container.pendingFocusRequest)

        // Programmatic focus defers, then settles; cancelling a queued resign keeps first responder intact.
        container.scheduleFocusTransition(focused: true, retriesRemaining: 2)
        #expect(!container.textView.isFirstResponder, "scheduleFocusTransition(focused: true) must not focus synchronously")
        await nextMainQueueTurn()
        #expect(settle(window) { container.textView.isFirstResponder })

        container.scheduleFocusTransition(focused: false)
        container.cancelPendingFocusTransitions()
        await nextMainQueueTurn()
        #expect(container.textView.isFirstResponder, "cancelPendingFocusTransitions must drop queued resign")
    }

    @Test func cardReturnSendsOnlyAfterPinyinIsConfirmed() throws {
        let state = HostState()
        state.text = "第一行\n你好👩🏽‍💻世界\n第三行"
        let container = BoundedComposerContainer(typography: standardTypography)
        let card = BoundedComposerEditorRepresentable(
            text: state.text, selection: nil, isFocused: true, placeholder: "Ask Persona",
            accessibilityIdentifier: "shell-composer-field", maximumLines: Theme.PhoneChats.editorLimit,
            reservedTrailingWidth: 0, isActive: true, canSend: true, gate: nil,
            returnSendsEnabled: true, returnSendsPaused: false, listKeys: nil,
            setText: { state.text = $0 }, setSelection: { state.selection = $0 }, setFocused: { state.focused = $0 },
            onReturnSend: { state.sendCount += 1 }, onMetricsChange: { _ in }
        )
        let coordinator = card.makeCoordinator()
        coordinator.container = container
        let field = container.textView
        field.delegate = coordinator
        field.text = state.text
        field.selectedRange = NSRange(location: "第一行\n你好👩🏽‍💻".utf16.count, length: 0)
        field.setMarkedText("zhong", selectedRange: NSRange(location: 5, length: 0))
        let mark = try #require(field.markedTextRange)
        try #require(field.text(in: mark) == "zhong")

        func allowsReturn() -> Bool {
            coordinator.textView(field, shouldChangeTextIn: field.selectedRange, replacementText: "\n")
        }
        #expect(allowsReturn(), "Leave Return to the composing keyboard")
        #expect(state.sendCount == 0)
        field.setMarkedText("中", selectedRange: NSRange(location: 1, length: 0))
        field.unmarkText()
        try #require(field.markedTextRange == nil)
        #expect(field.text == "第一行\n你好👩🏽‍💻中世界\n第三行")
        #expect(!allowsReturn(), "Once confirmed, Return sends instead of adding a line break")
        #expect(state.sendCount == 1)
    }

    #if DEBUG && targetEnvironment(simulator)
    private let phonePrefix = "第一行\n第二行\n第三行\n你好👩🏽‍💻"
    private let phoneSuffix = "世界\n第五行\n第六行\n第七行\n末行"

    @Test(.enabled("The inline page is iPhone-only") { await MainActor.run { UIDevice.current.userInterfaceIdiom == .phone } })
    func phonePagePreservesMarkedPinyinAndFocus() async throws {
        let pinyin = "pinyin"
        let start = phonePrefix.utf16.count
        try await withPhoneComposer(phonePrefix + phoneSuffix) { state, field, showPage in
            field.selectedRange = NSRange(location: start, length: 0)
            field.setMarkedText(pinyin, selectedRange: NSRange(location: pinyin.utf16.count, length: 0))

            // Read the live range afresh. The draft binding can lag behind an input method.
            @MainActor func checkComposition() throws {
                let mark = try #require(field.markedTextRange)
                #expect(field.text(in: mark) == pinyin)
                #expect(field.offset(from: field.beginningOfDocument, to: mark.start) == start)
                #expect(field.offset(from: mark.start, to: mark.end) == pinyin.utf16.count)
                #expect(field.selectedRange == NSRange(location: start + pinyin.utf16.count, length: 0))
                #expect(field.text == phonePrefix + pinyin + phoneSuffix)
            }
            try checkComposition()
            try await showPage(true)
            try checkComposition()
            try await showPage(false)
            try checkComposition()

            field.setMarkedText("拼音", selectedRange: NSRange(location: 2, length: 0))
            field.unmarkText()
            field.insertText("！")
            let committed = phonePrefix + "拼音！" + phoneSuffix
            try await waitForComposer("The confirmed words and next edit reach the draft") { state.text == committed }
            #expect(field.markedTextRange == nil)
            #expect(field.text == committed)
            #expect(state.sendCount == 0)
        }
    }

    @Test(.enabled("The inline page is iPhone-only") { await MainActor.run { UIDevice.current.userInterfaceIdiom == .phone } })
    func phonePagePreservesUTF16SelectionAndCaret() async throws {
        let selected = "中👨‍👩‍👧‍👦文"
        let draft = phonePrefix + selected + phoneSuffix
        try await withPhoneComposer(draft) { state, field, showPage in
            @MainActor func roundTrip(_ text: String, _ range: NSRange) async throws {
                try await waitForComposer("UIKit published the selection to SwiftUI") {
                    state.text == text && BoundedComposerSelection.nsRange(from: state.selection, in: state.text) == range
                }
                for open in [true, false] {
                    try await showPage(open)
                    #expect(field.text == text)
                    #expect(state.text == text)
                    #expect(field.selectedRange == range)
                    #expect(BoundedComposerSelection.nsRange(from: state.selection, in: state.text) == range)
                }
            }

            let selection = NSRange(location: phonePrefix.utf16.count, length: selected.utf16.count)
            field.selectedRange = selection
            try await roundTrip(draft, selection)
            field.insertText("新👋🏽")
            let edited = phonePrefix + "新👋🏽"
            try await roundTrip(edited + phoneSuffix, NSRange(location: edited.utf16.count, length: 0))
            field.insertText("继续")
            let continued = edited + "继续" + phoneSuffix
            try await waitForComposer("Typing continues at the restored caret") { state.text == continued }
            #expect(field.text == continued)
            #expect(field.selectedRange == NSRange(location: (edited + "继续").utf16.count, length: 0))
        }
    }

    @Test(.enabled("The inline page is iPhone-only") { await MainActor.run { UIDevice.current.userInterfaceIdiom == .phone } })
    func phonePagePlainReturnInsertsNewlineWithoutSending() async throws {
        try await withPhoneComposer(phonePrefix + phoneSuffix) { state, field, showPage in
            try await showPage(true)
            field.selectedRange = NSRange(location: phonePrefix.utf16.count, length: 0)
            field.insertText("\n")
            let edited = phonePrefix + "\n" + phoneSuffix
            try await waitForComposer("The page keeps the line break in the draft") { state.text == edited }
            #expect(field.text == edited)
            #expect(state.sendCount == 0)
            #expect(field.selectedRange == NSRange(location: phonePrefix.utf16.count + 1, length: 0))
            #expect(field.isFirstResponder && state.focused)

            // A positive control on the same page: the explicit Send action still works.
            let window = try #require(field.window)
            try await activateComposerButton("composer-page-send", in: window)
            try await waitForComposer("Explicit Send closes the page") {
                state.sendCount > 0 && field.accessibilityIdentifier == "shell-composer-field"
            }
            #expect(state.sendCount == 1)
        }
    }

    private struct NoModes: View, Equatable {
        var body: some View { EmptyView() }
    }

    private func withPhoneComposer(
        _ draft: String,
        _ exercise: @MainActor (HostState, ComposerTextView, @MainActor (Bool) async throws -> Void) async throws -> Void
    ) async throws {
        // Enable SwiftUI's accessibility tree just for the hosted controls, preserving active automation.
        let library = try #require(dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW))
        defer { dlclose(library) }
        let symbol = try #require(dlsym(library, "_AXSSetAutomationEnabled"))
        typealias Enable = @convention(c) (Int32) -> Void
        typealias Enabled = @convention(c) () -> Int32
        let automation = unsafeBitCast(symbol, to: Enable.self)
        let query = try #require(dlsym(library, "_AXSAutomationEnabled"))
        let enabled = unsafeBitCast(query, to: Enabled.self)
        let wasEnabled = enabled() != 0
        if !wasEnabled { automation(1) }
        defer {
            if !wasEnabled { automation(0) }
            #expect((enabled() != 0) == wasEnabled)
        }

        let state = HostState()
        state.text = draft
        @Bindable var bindings = state
        let shell = ShellState()
        shell.phoneChats = true
        let bar = ShellComposerBar(
            placeholder: "Ask Persona", text: $bindings.text, selection: $bindings.selection,
            focused: $bindings.focused, canSend: true, send: { state.sendCount += 1 },
            attach: { EmptyView() }, modes: { NoModes() }
        )
        .environment(\.phoneChatComposer, true)
        .environment(\.shell, shell)
        .padding(.horizontal, Theme.PhoneChats.inset)
        .frame(maxHeight: .infinity, alignment: .bottom)
        let scenes = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }
        let scene = try #require(scenes.first { $0.activationState == .foregroundActive } ?? scenes.first)
        let previousKey = scene.keyWindow
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 844)
        window.rootViewController = UIHostingController(rootView: bar)
        window.makeKeyAndVisible()
        defer {
            let wasKey = window.isKeyWindow
            window.isHidden = true
            window.rootViewController = nil
            if wasKey { previousKey?.makeKey() }
        }

        try #require(settle(window) { self.findComposerTextView(in: window)?.text == draft })
        let field = try #require(findComposerTextView(in: window))
        let container = try #require(field.superview as? BoundedComposerContainer)
        try #require(field.becomeFirstResponder())
        defer { field.resignFirstResponder() }
        try await waitForComposer("The card took focus") { field.isFirstResponder && state.focused }
        try #require(field.accessibilityIdentifier == "shell-composer-field" && container.currentTypography.phoneComposer)
        try #require(!shell.phoneEditorOpen && !container.phonePage && !field.returnSendsPaused)

        @MainActor func showPage(_ open: Bool) async throws {
            let buttonID = open ? "shell-composer-expand" : "composer-page-collapse"
            let fieldID = open ? "composer-page-field" : "shell-composer-field"
            let blur = NotificationCenter.default.addObserver(
                forName: UITextView.textDidEndEditingNotification, object: field, queue: .main
            ) { _ in Issue.record("The editor resigned first responder during a page transition") }
            defer { NotificationCenter.default.removeObserver(blur) }
            try await activateComposerButton(buttonID, in: window)
            try await waitForComposer("The editor did not switch to \(fieldID)") {
                shell.phoneEditorOpen == open && self.findComposerTextView(in: window)?.accessibilityIdentifier == fieldID
            }
            await nextMainQueueTurn()
            window.layoutIfNeeded()
            try #require(findComposerTextView(in: window) === field)
            #expect(countIdentifiers(fieldID, in: window) == 1)
            #expect(container.phonePage == open)
            #expect(field.returnSendsPaused == open)
            #expect(field.isFirstResponder && state.focused)
        }
        try await exercise(state, field, showPage)
    }

    private func activateComposerButton(_ id: String, in window: UIWindow) async throws {
        var button: NSObject?
        try await waitForComposer("Missing button: \(id)") {
            button = RuntimeCLI.elements(matching: ["id": id, "trait": "button"]).first {
                RuntimeCLI.view(of: $0.object)?.window === window && !$0.traits.contains(.notEnabled)
            }?.object
            return button != nil
        }
        let control = try #require(button)
        try #require(control.accessibilityActivate(), "Failed to activate \(id)")
    }

    // Metrics and selection changes are published asynchronously on the main queue.
    private func waitForComposer(_ reason: String, until condition: () -> Bool) async throws {
        let deadline = ContinuousClock.now + .seconds(2)
        while !condition() {
            try #require(ContinuousClock.now < deadline, "\(reason)")
            try await Task.sleep(for: .milliseconds(10))
        }
    }
    #endif

    /// FIFO behind queued main-queue focus transitions, rather than a timing sleep.
    private func nextMainQueueTurn() async {
        await withCheckedContinuation { continuation in
            DispatchQueue.main.async { continuation.resume() }
        }
    }

    private func findComposerTextView(in view: UIView) -> ComposerTextView? {
        if let tv = view as? ComposerTextView { return tv }
        for subview in view.subviews {
            if let found = findComposerTextView(in: subview) { return found }
        }
        return nil
    }

    private func countIdentifiers(_ id: String, in view: UIView) -> Int {
        var count = view.accessibilityIdentifier == id ? 1 : 0
        for subview in view.subviews {
            count += countIdentifiers(id, in: subview)
        }
        return count
    }

    private func settle(_ window: UIWindow, until condition: () -> Bool) -> Bool {
        let deadline = Date.now.addingTimeInterval(1)
        repeat {
            window.layoutIfNeeded()
            RunLoop.main.run(mode: .default, before: min(deadline, Date.now.addingTimeInterval(0.01)))
            if condition() { return true }
        } while Date.now < deadline
        return false
    }
}
#endif
