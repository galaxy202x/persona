import PersonaWire
import SwiftUI
#if canImport(UIKit)
import UIKit
#endif

/// Read-only body of a request only another app takes the answer to (`terminal_only: true` with `answer_in: "orca"`,
/// #41220): shows the full readable content (plan Markdown + full-screen sheet, tool command/diff/Markdown + full
/// output sheet, all questions and choices including flattened multi-question payloads + Details sheet, text selection
/// and copying) with zero answer controls. Used in both the default and BeautifulUI styles.
struct CardToReadForm: View {
    var interaction: Interaction
    @Binding var showFullPlan: Bool

    var body: some View {
        switch interaction.kind {
        case .plan:
            CardToReadScroll {
                CardPlan(plan: interaction.plan ?? "") { showFullPlan = true }
            }
            .sheet(isPresented: $showFullPlan) {
                PlanTextSheet(plan: interaction.plan ?? "") { showFullPlan = false }
            }
        case .permission:
            CardToReadPermissionBody(interaction: interaction)
        case .question:
            CardToReadQuestionsBody(interaction: interaction)
        case .screen:
            CardToReadScreenBody(interaction: interaction)
        case .elicitation:
            CardToReadScroll {
                if let message = interaction.elicitation?.message, !message.isEmpty {
                    Text(message)
                        .font(Theme.Font.body)
                        .lineHeight(.body)
                        .fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                }
            }
        }
    }
}

/// One bounded scroll area for a read-only card's content, matching `CardForm`'s cap (`cardFormCap`) without an empty
/// answers footer.
private struct CardToReadScroll<Content: View>: View {
    @Environment(\.cardFormCap) private var formCap
    @ViewBuilder var content: () -> Content
    @State private var contentHeight: CGFloat = 0

    private var cap: CGFloat {
        guard formCap > 0, formCap.isFinite else { return .infinity }
        return max(formCap, Theme.Size.tapTarget)
    }

    var body: some View {
        ScrollView {
            CardBodyStack(cap: cap, spacing: Theme.Space.m) { content() }
                .frame(maxWidth: .infinity, alignment: .leading)
                .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { contentHeight = $0 }
        }
        .scrollBounceBehavior(.basedOnSize)
        .frame(height: cap.isFinite ? min(contentHeight == 0 ? cap : contentHeight, cap) : nil)
    }
}

/// Read-only permission body: tool name, agent's reason, unconfirmed-read notice, and the expandable command, diff,
/// settings diff, or Markdown preview.
private struct CardToReadPermissionBody: View {
    var interaction: Interaction

    private var tool: String {
        interaction.toolDisplayName ?? String(localized: "Tool")
    }

    var body: some View {
        CardToReadScroll {
            HStack(spacing: Theme.Space.s) {
                ThemedIcon(ToolPresentation.symbol(interaction.toolName ?? "")).foregroundStyle(Theme.accent)
                Text(tool)
                    .font(Theme.Font.secondaryStrong)
                    .textSelection(.enabled)
            }
            if let reason = interaction.reason, !reason.isEmpty {
                Text(reason)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                    .textSelection(.enabled)
            }
            UnconfirmedReadNote(interaction: interaction)
            permissionDetail
        }
    }

    @ViewBuilder private var permissionDetail: some View {
        if let settings = interaction.settingsApprovalDiff {
            CardSettingsDiff(diff: settings, title: tool)
        } else if let diff = PermissionDiff(interaction) {
            PermissionDiffView(diff: diff, key: interaction.id)
        } else if interaction.format == "markdown" {
            CardMarkdown(text: interaction.permissionSubject ?? "", title: tool)
        } else {
            CardCode(text: interaction.permissionSubject ?? "", title: tool, id: "permission-command")
        }
    }
}

/// Read-only question body: structured single or multiple questions (including `orcahost`'s flattened multi-question
/// text), each with its choices and descriptions selectable inline, plus a Details sheet with Copy All for multi-question
/// or overflowing cards.
private struct CardToReadQuestionsBody: View {
    @Environment(\.cardFormCap) private var formCap
    var interaction: Interaction
    @State private var contentHeight: CGFloat = 0
    @State private var detailsHeight: CGFloat = 0
    @State private var showDetails = false

    private var blocks: [ReadQuestions.Block] {
        ReadQuestions.parse(interaction)
    }

    private var isMarkdown: Bool {
        interaction.format == "markdown"
    }

    private var offersDetails: Bool {
        blocks.count > 1 || (scrollCap.isFinite && contentHeight > scrollCap + 1)
    }

    private var scrollCap: CGFloat {
        guard formCap > 0, formCap.isFinite else { return .infinity }
        let reserve = detailsHeight > 0 ? detailsHeight + Theme.Space.s : 0
        return max(formCap - reserve, Theme.Size.tapTarget)
    }

    private var sheetTitle: String {
        if blocks.count > 1 {
            return String(localized: "The Agent Has Several Questions")
        }
        if let first = blocks.first?.question, !first.isEmpty {
            return first
        }
        return interaction.title
    }

    var body: some View {
        let cap = scrollCap
        let items = blocks
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            ScrollView {
                ReadQuestionsList(blocks: items, markdown: isMarkdown, contextView: items.count == 1 ? interaction.contextView : nil,
                                  interactionUID: interaction.uid)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { contentHeight = $0 }
            }
            .scrollBounceBehavior(.basedOnSize)
            .frame(height: cap.isFinite ? min(contentHeight == 0 ? cap : contentHeight, cap) : nil)
            if offersDetails {
                DisclosureButton(kind: .details, open: false, identifier: "card-to-read.details", action: expand)
                    .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { detailsHeight = $0 }
            }
        }
        .sheet(isPresented: $showDetails) {
            ReadQuestionsSheet(title: sheetTitle, blocks: items, markdown: isMarkdown) { showDetails = false }
        }
    }

    private func expand() {
        Haptics.tap()
        showDetails = true
    }
}

/// Renders one or more read-only question blocks, each with its optional header, question text, optional body preview,
/// and non-interactive selectable choices well.
struct ReadQuestionsList: View {
    var blocks: [ReadQuestions.Block]
    var markdown: Bool = false
    var contextView: InteractionContextView? = nil
    var interactionUID: String = ""

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            ForEach(blocks) { block in
                if block.id > 0 {
                    Divider()
                }
                ReadQuestionBlockView(block: block, markdown: markdown)
            }
            if let contextView {
                QuestionContextEvidence(context: contextView).id(interactionUID)
            }
        }
    }
}

private struct ReadQuestionBlockView: View {
    var block: ReadQuestions.Block
    var markdown: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            if let header = block.header, !header.isEmpty {
                Text(header)
                    .font(Theme.Font.labelStrong)
                    .foregroundStyle(.secondary)
                    .textSelection(.enabled)
            }
            if !block.question.isEmpty {
                if markdown {
                    InteractionMarkdown(text: block.question)
                } else {
                    Text(block.question)
                        .font(Theme.Font.heading)
                        .fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                }
            }
            if Question.hasBody(block.body) {
                QuestionBodyPreview(text: block.body, format: block.bodyFormat)
            }
            if !block.options.isEmpty {
                ReadQuestionChoicesWell(options: block.options)
            }
        }
    }
}

/// Non-interactive choices box for a card to read: bulleted rows with bold choice labels, Recommended tags, and
/// secondary descriptions, all selectable and copyable.
private struct ReadQuestionChoicesWell: View {
    var options: [ReadQuestions.Choice]

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            ForEach(options) { opt in
                if opt.id > 0 {
                    Divider().padding(.leading, Theme.Space.l)
                }
                ReadQuestionChoiceRow(choice: opt)
            }
        }
        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
    }
}

private struct ReadQuestionChoiceRow: View {
    var choice: ReadQuestions.Choice

    var body: some View {
        let parsed = QuestionOption.display(choice.label)
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
            Text(verbatim: "•")
                .font(Theme.Font.secondaryStrong)
                .foregroundStyle(.secondary)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                HStack(spacing: Theme.Space.sm) {
                    Text(parsed.0)
                        .font(Theme.Font.secondaryStrong)
                        .foregroundStyle(.primary)
                        .fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                    if parsed.1 { RecommendedTag() }
                }
                if let desc = choice.description, !desc.isEmpty {
                    Text(desc)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                }
            }
            Spacer(minLength: 0)
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.s)
    }
}

/// Full-screen sheet showing all questions and choices of a read-only card, with Dynamic Type reading support,
/// text selection, and Copy All.
struct ReadQuestionsSheet: View {
    var title: String
    var blocks: [ReadQuestions.Block]
    var markdown: Bool = false
    var done: () -> Void

    var body: some View {
        NavigationStack {
            ScrollView {
                ReadQuestionsList(blocks: blocks, markdown: markdown)
                    .readingContent()
                    .padding(Theme.Space.page)
            }
            .navigationTitle(title)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose { done() }
                #if canImport(UIKit)
                ToolbarItem(placement: .primaryAction) {
                    Button(action: copy) {
                        Label("Copy All [Tool Views 1c5144]", systemImage: Theme.Icon.copy)
                    }
                }
                #endif
            }
        }
    }

    #if canImport(UIKit)
    private func copy() {
        UIPasteboard.general.string = ReadQuestions.plainText(blocks)
    }
    #endif
}

/// Read-only screen body when a terminal dialog is marked `answer_in`.
private struct CardToReadScreenBody: View {
    @Environment(AppModel.self) private var model
    var interaction: Interaction

    private var agentLabel: String {
        model.session(interaction.sessionKey)?.agentLabel ?? "Claude"
    }

    var body: some View {
        let screen = interaction.screen ?? ""
        CardToReadScroll {
            if let d = interaction.screenDialog {
                if let ask = d.commandAsk {
                    Text(CommandAsk.title(agent: agentLabel))
                        .font(Theme.Font.heading)
                        .fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                    ScreenCommandAskBody(ask: ask, agent: agentLabel)
                } else {
                    if !d.question.isEmpty {
                        Text(d.question)
                            .font(Theme.Font.heading)
                            .fixedSize(horizontal: false, vertical: true)
                            .textSelection(.enabled)
                    }
                    if let detail = d.detail {
                        CardCode(text: detail, title: d.question.isEmpty ? interaction.title : d.question,
                                 box: .well, secondary: true, id: "screen-detail")
                    }
                    if let notice = d.notice {
                        ScreenNoticeBody(notice: notice)
                    }
                    let plainOptions = d.options.filter { $0.kind == .plain }.enumerated().map { i, opt in
                        ReadQuestions.Choice(id: i, label: opt.label, description: opt.detail)
                    }
                    if !plainOptions.isEmpty {
                        ReadQuestionChoicesWell(options: plainOptions)
                    }
                }
            } else {
                CardTerminal(screen: screen, title: interaction.sessionTitle ?? String(localized: "Terminal"))
            }
        }
    }
}
