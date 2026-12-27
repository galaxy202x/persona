import MarkdownUI
import SwiftUI
import Testing
import BeautifulUI
import PersonaKit
@testable import Persona

/// Issue #41211 Apple typography polish: size-tuned tracking, top-heavy Markdown heading rhythm, optically scaled
/// inline code, and the wide-screen prose measure with images/table/code and inline-math exclusion.
@MainActor
struct TypographyPolishTests {
    // MARK: - Size-tuned tracking

    @Test func levelTrackingIsSizeTuned() {
        #expect(Theme.Level.display.tracking < Theme.Level.title.tracking)
        #expect(Theme.Level.title.tracking < Theme.Level.heading.tracking)
        #expect(Theme.Level.heading.tracking < Theme.Level.body.tracking)
        #expect(Theme.Level.body.tracking < Theme.Level.secondary.tracking)
        #expect(Theme.Level.secondary.tracking < 0)
        // Body prose stays subtle, small labels open, monospace resets to neutral.
        #expect(Theme.Level.body.tracking == -0.01)
        #expect(Theme.Level.caption.tracking > 0)
        #expect(Theme.Level.label.tracking > Theme.Level.caption.tracking)
        #expect(Theme.Level.code.tracking == 0)
    }

    @Test func trackingPointsScaleWithDynamicType() {
        let sizes = DynamicTypeSize.allCases
        var previous = CGFloat(0)
        for size in sizes {
            let scale = Theme.textScale(size)
            let points = Theme.Level.body.trackingPoints(textScale: scale)
            #expect(points == Theme.Level.body.tracking * Theme.Level.body.size * scale)
            // Negative tracking grows in magnitude with the font size (proportional em), never shrinking toward zero.
            #expect(points <= previous, "body tracking must stay proportional and grow across \(size)")
            previous = points
        }
        let standard = Theme.Level.title.trackingPoints(textScale: Theme.textScale(.large))
        let ax5 = Theme.Level.title.trackingPoints(textScale: Theme.textScale(.accessibility5))
        #expect(ax5 < standard, "title tracking must be tighter in points at AX5")
        #expect(Theme.textScale(.accessibility5) > 1)
    }

    @Test func beautifulUIUsesSizeTunedTrackingAndNeutralMono() {
        #expect(BUITextStyle(size: 22).tracking == -0.02)
        #expect(BUITextStyle(size: 18).tracking == -0.015)
        #expect(BUITextStyle(size: 13).tracking == -0.01)
        #expect(BUITextStyle(size: 12).tracking == 0.01)
        #expect(BUITextStyle(size: 11).tracking == 0.02)
        #expect(BUITextStyle(size: 12, design: .monospaced).tracking == 0)
        // An explicit override still wins.
        #expect(BUITextStyle(size: 12, tracking: -0.008).tracking == -0.008)
    }

    // MARK: - Markdown rhythm and inline code

    @Test func markdownHeadingsAreTopHeavy() {
        let rhythm: [(top: CGFloat, bottom: CGFloat)] = [
            (ReplyMetrics.heading1.top, ReplyMetrics.heading1.bottom),
            (ReplyMetrics.heading2.top, ReplyMetrics.heading2.bottom),
            (ReplyMetrics.heading3.top, ReplyMetrics.heading3.bottom),
            (ReplyMetrics.heading4.top, ReplyMetrics.heading4.bottom),
        ]
        for (index, heading) in rhythm.enumerated() {
            #expect(heading.top >= heading.bottom * 2.5,
                    "H\(index + 1) top \(heading.top) must be >= 2.5× bottom \(heading.bottom)")
            #expect(heading.top > heading.bottom)
        }
    }

    @Test func inlineCodeIsOpticallyScaled() {
        #expect(ReplyMetrics.inlineCode >= 0.875)
        #expect(ReplyMetrics.inlineCode <= 0.88)
        // Whole-points rounding MarkdownUI draws: 0.88 em of the 17 pt body is 15 pt.
        #expect(ReplyMetrics.points(ReplyMetrics.inlineCode, of: 17) == 15)
    }

    @Test func proseMeasureIsInTheComfortableRange() {
        #expect(MarkdownProse.measure >= 640)
        #expect(MarkdownProse.measure <= 680)
    }

    // MARK: - Wide-screen measure classification

    @Test func plainProseHeadingsListsAndQuotesCapAtMeasure() {
        #expect(MarkdownProse.capsMeasure("A plain paragraph of prose."))
        #expect(MarkdownProse.capsMeasure("# Heading"))
        #expect(MarkdownProse.capsMeasure("- A plain bullet item"))
        #expect(MarkdownProse.capsMeasure("> A plain quote"))
    }

    @Test func tablesAndCodeBlocksStayFullWidth() {
        #expect(!MarkdownProse.capsMeasure("```kotlin\nval x = 1\n```"))
        #expect(!MarkdownProse.capsMeasure("~~~sh\necho hi\n~~~"))
        #expect(!MarkdownProse.capsMeasure("| A | B |\n| --- | --- |\n| 1 | 2 |"))
    }

    @Test func contentImagesKeepTheBlockFullWidth() {
        #expect(!MarkdownProse.capsMeasure("![diagram](diagram.png)"))
        #expect(!MarkdownProse.capsMeasure("Image then prose ![inline](inline.png) on the line."))
        #expect(!MarkdownProse.capsMeasure("[![badge](badge.png)](https://example.com)"))
        #expect(!MarkdownProse.capsMeasure("![ref][r]\n\n[r]: ref.png"))
        #expect(!MarkdownProse.capsMeasure("<img src=\"diagram.png\"/>"))
        // A code example mentioning image Markdown is code, not an image block.
        #expect(MarkdownProse.capsMeasure("Use the example `![diagram](diagram.png)` inline."))
    }

    @Test func inlineMathImagesStayOnTheProseMeasure() {
        let tex = MathMarkdown.url(String("x+y"))
        #expect(MarkdownProse.capsMeasure("A formula \(tex) flows with the prose."))
        #expect(MarkdownProse.capsMeasure("# Heading \(tex)"))
        #expect(MarkdownProse.capsMeasure("- Item \(tex)"))
        #expect(MarkdownProse.capsMeasure("> Quote \(tex)"))
        // Real image beside inline math is still a content image.
        #expect(!MarkdownProse.capsMeasure("Text \(tex) then ![img](img.png) inline."))
    }

    @Test func rawHTMLImageInsideInlineCodeIsProse() {
        // An `<img>` example written inside an inline code span is code text, not a real image block, so the paragraph
        // keeps the 680 pt measure (Issue #43472 follow-up).
        #expect(MarkdownProse.capsMeasure("Use the literal `<img src=\"x\">` in a sentence."))
        #expect(MarkdownProse.capsMeasure("Example `<img src=x>` and more prose."))
        // A real HTML image outside a code span still opts out of the cap and stays full width.
        #expect(!MarkdownProse.capsMeasure("<img src=\"diagram.png\"/>"))
    }

    @Test func measureModifierCachesDecisionWhenBuilt() {
        // The modifier derives `shouldCap` once in `init`; `body` only branches (no scan or regex compile per redraw).
        func cached(_ markdown: String) -> Bool {
            let modifier = MarkdownMeasureModifier(markdown: markdown)
            return Mirror(reflecting: modifier).children.first { $0.label == "shouldCap" }?.value as? Bool ?? false
        }
        #expect(cached("A plain paragraph of prose."))
        #expect(!cached("<img src=\"diagram.png\"/>"))
        #expect(!cached("```swift\nlet x = 1\n```"))
    }

    // MARK: - Markdown tracking style scales with the resolved font size

    @Test func markdownTrackingStyleCarriesPointsAndResetsCode() {
        var attributes = AttributeContainer()
        MarkdownTracking(points: Theme.Level.body.trackingPoints(textScale: 1.5))
            ._collectAttributes(in: &attributes)
        #expect(attributes.tracking == Theme.Level.body.trackingPoints(textScale: 1.5))

        var code = AttributeContainer()
        MarkdownTracking(points: 0)._collectAttributes(in: &code)
        #expect(code.tracking == 0)
    }
}
