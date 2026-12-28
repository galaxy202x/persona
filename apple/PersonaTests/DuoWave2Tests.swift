import Foundation
import Testing
@testable import Persona

@Suite("DuoWave2Tests")
struct DuoWave2Tests {
    @Test func questionOptionPreviewDecodesAndMatchesWebOptionPreviewText() throws {
        let json = #"{"label":"Option A","description":"Layout mockup","preview":"```ascii\n+---+---+\n| A | B |\n+---+---+\n```"}"#
        let opt = try JSONDecoder().decode(QuestionOption.self, from: Data(json.utf8))
        #expect(opt.preview != nil)
        #expect(QuestionOption.previewText(opt.preview) == "+---+---+\n| A | B |\n+---+---+")
        #expect(QuestionOption.previewText("   \n ") == nil)
        #expect(QuestionOption.previewText("plain text") == "plain text")

        // Preserves leading indentation on first non-blank line (ASCII mockups / code blocks).
        let indented = "\n    func run() {\n        print(1)\n    }\n"
        #expect(QuestionOption.previewText(indented) == "    func run() {\n        print(1)\n    }")

        // Multi-block fenced preview keeps all blocks and fences intact (matches web/src/lib/option-preview.ts:10-16).
        let multiBlock = "```swift\nlet a = 1\n```\n\n```swift\nlet b = 2\n```"
        #expect(QuestionOption.previewText(multiBlock) == multiBlock)

        // Single tilde-fenced block is unwrapped cleanly.
        let tildeBlock = "~~~json\n  {\"ok\": true}\n~~~"
        #expect(QuestionOption.previewText(tildeBlock) == "  {\"ok\": true}")
    }

    @MainActor @Test func composerPresentationExpandsOnRegularWidth() {
        // Compact (Duo outer display): idle composer is a compact capsule.
        #expect(ComposerPresentation(onPhone: true, dictating: false, focused: false, hasDraft: false, hasAttachments: false) == .capsule)
        // Regular (Duo unfolded): idle composer uses the full line presentation instead of collapsing into a phone capsule.
        #expect(ComposerPresentation(onPhone: false, dictating: false, focused: false, hasDraft: false, hasAttachments: false) == .line)
        // Focused or with draft: opens into full card on both.
        #expect(ComposerPresentation(onPhone: true, dictating: false, focused: true, hasDraft: false, hasAttachments: false) == .card)
    }

    @Test func chatSearchMatcherFindsUserAssistantAndTools() {
        let items = [
            Item(id: "i1", seq: 1, role: "user", kind: .text, text: "Check the Duo split layout"),
            Item(id: "i2", seq: 2, role: "assistant", kind: .toolUse, text: nil, toolName: "read_file", toolInput: .string("SplitNavigation.swift")),
            Item(id: "i3", seq: 3, role: "assistant", kind: .text, text: "SplitNavigation handles Duo columns cleanly."),
        ]
        let hits = ChatSearchMatcher.search(items, query: "SplitNavigation")
        #expect(hits.count == 2)
        #expect(hits.first?.itemID == "i3")
        #expect(hits.last?.category == .tool)
    }

    @Test func contextBreakdownEstimatesBuckets() {
        let items = [
            Item(id: "u1", seq: 1, role: "user", kind: .text, text: String(repeating: "a", count: 100)),
            Item(id: "t1", seq: 2, role: "assistant", kind: .toolResult, text: String(repeating: "b", count: 400), toolName: "bash"),
            Item(id: "a1", seq: 3, role: "assistant", kind: .text, text: String(repeating: "c", count: 200)),
        ]
        let breakdown = ContextBreakdown.analyze(items)
        #expect(breakdown.totalChars == 700)
        #expect(breakdown.buckets.first?.kind == .tools)
        #expect(breakdown.heaviest.first?.itemID == "t1")
    }

    @Test func turnSourcesExtractorDeduplicatesWebToolURLs() {
        let items = [
            Item(id: "w1", seq: 1, role: "assistant", kind: .toolResult, text: "See https://developer.apple.com/documentation/swiftui and https://developer.apple.com/documentation/swiftui again", toolName: "web_search"),
            Item(id: "b1", seq: 2, role: "assistant", kind: .toolResult, text: "https://ignored.example.com", toolName: "bash"),
        ]
        let sources = TurnSourcesExtractor.extract(from: items)
        #expect(sources.count == 1)
        #expect(sources.first?.host == "developer.apple.com")
    }

    @Test func turnSourcesExtractorMapsCompletedTurnAnswersAndExcludesLiveTurn() {
        let webUse = Item(id: "u1", seq: 1, role: "assistant", kind: .toolUse, text: nil, toolName: "web_fetch", toolInput: .string("https://swift.org/documentation"))
        let webRes = Item(id: "r1", seq: 2, role: "user", kind: .toolResult, text: "Loaded https://swift.org/documentation and https://github.com/apple/swift", toolName: "web_fetch")
        let doneAnswer = Item(id: "ans-1", seq: 3, role: "assistant", kind: .text, text: "Summary reply")
        let doneTurn = Turn(
            id: "turn-done",
            process: [.tools([.call(ToolCall(use: webUse, result: webRes))])],
            answer: .assistant(doneAnswer)
        )

        let liveAnswer = Item(id: "ans-live", seq: 6, role: "assistant", kind: .text, text: "Still streaming")
        let liveTurn = Turn(
            id: "turn-live",
            process: [.tools([.call(ToolCall(use: webUse, result: webRes))])],
            answer: .assistant(liveAnswer)
        )

        let mapped = TurnSourcesExtractor.sourcesByAnswerID(
            from: [.turn(doneTurn), .turn(liveTurn)],
            excludingLiveTurnID: "turn-live"
        )
        #expect(mapped["ans-live"] == nil)
        #expect(mapped["ans-1"]?.map(\.host) == ["swift.org", "github.com"])
    }

    @Test func wideWidthToggleOnlyShowsOnRegularNonPhoneScreens() throws {
        #expect(ChatView.showsWideWidthToggle(isRegular: true, isPhone: false))
        #expect(!ChatView.showsWideWidthToggle(isRegular: true, isPhone: true))
        #expect(!ChatView.showsWideWidthToggle(isRegular: false, isPhone: false))
        #expect(!ChatView.showsWideWidthToggle(isRegular: false, isPhone: true))

        // SourceMessage stretches full width without trailing xxl inset so Agent conversation cards align with capsules.
        let appleRoot = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        let sourceMessage = try String(contentsOf: appleRoot.appending(path: "Persona/Views/Chat/SourceMessage.swift"), encoding: .utf8)
        #expect(!sourceMessage.contains(".padding(.trailing, Theme.Space.xxl)"))
        #expect(sourceMessage.contains(".frame(maxWidth: .infinity, alignment: .leading)"))
    }
}
