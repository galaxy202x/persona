package persona.spacepro.state

import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerBuilder
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.answer.ParsedScreenDialog
import persona.core.domain.answer.ParsedScreenOption
import persona.core.domain.answer.ScreenAnswers
import persona.core.domain.answer.ScreenOptionKind
import persona.core.domain.sort.canAnswerInteraction
import persona.core.domain.tasks.SessionReviewPresentation

internal val Interaction.hasSpatialAnswerForm: Boolean
    get() = !isSessionReview && (kind == "question" || kind == "screen")

internal fun Interaction.canUseSpatialForm(session: Session?): Boolean =
    hasSpatialAnswerForm && !isDisplayMirror && !isSupervisorHeld && !isTerminalOnly &&
        !answerLocked && secret != true && session?.canAnswerInteraction(this) != false

/** A form belongs to one occurrence. A new terminal revision must never inherit a pending choice. */
internal class SpatialAnswerForm(val request: Interaction) {
    val occurrence = SessionReviewPresentation.occurrenceKey(request)
    val screen: ParsedScreenDialog? = when {
        request.kind != "screen" || request.secret == true -> null
        request.dialog == null -> ScreenAnswers.parse(request.screen.orEmpty())
        else -> requireNotNull(request.dialog).let { dialog ->
            ParsedScreenDialog(
                dialog.header, dialog.question, dialog.detail,
                dialog.options.map { option ->
                    val kind = when (option.kind) {
                        null, "", "plain" -> ScreenOptionKind.Plain
                        "type_something" -> ScreenOptionKind.TypeSomething
                        "chat" -> ScreenOptionKind.Chat
                        else -> ScreenOptionKind.Unknown
                    }
                    ParsedScreenOption(option.key, option.label, option.detail, kind)
                },
                steps = emptyList(),
            )
        }
    }
    val multi = request.dialog?.multi == true
    val initial = if (multi) {
        val checked = request.dialog?.options.orEmpty().filter { it.checked }.mapTo(mutableSetOf()) { it.key }
        AnswerDraft(selected = screen?.options.orEmpty().filter {
            it.kind == ScreenOptionKind.Plain && it.key in checked
        }.mapTo(mutableSetOf()) { it.key })
    } else AnswerDraft()

    fun matches(current: Interaction): Boolean =
        occurrence == SessionReviewPresentation.occurrenceKey(current) &&
            request.kind == current.kind && request.questions == current.questions &&
            request.dialog == current.dialog && (request.dialog != null || request.screen == current.screen) &&
            request.secret == current.secret

    /** Picking a row only updates the local draft, even if the core could already build a complete answer. */
    fun pick(draft: AnswerDraft, page: Int, index: Int): AnswerDraft {
        val question = request.questions?.getOrNull(page) ?: return draft
        val input = draft.copy(page = page, optionIndex = index, other = draft.other - question.question)
        val result = AnswerBuilder.build(request, AnswerAction.PickOption, input)
        return if (result.allowed) result.draft.copy(page = page) else draft
    }

    fun type(draft: AnswerDraft, page: Int, text: String): AnswerDraft {
        val key = request.questions?.getOrNull(page)?.question ?: return draft
        return draft.copy(
            page = page,
            picks = if (text.isBlank()) draft.picks else draft.picks - key,
            other = draft.other + (key to text),
        )
    }

    fun choose(draft: AnswerDraft, option: ParsedScreenOption): AnswerDraft {
        if (option !in screen?.options.orEmpty() || option.kind == ScreenOptionKind.Unknown || option.key.isBlank()) return draft
        if (!multi) return draft.copy(option = option.key)
        if (option.kind == ScreenOptionKind.Chat) {
            return draft.copy(option = if (draft.option == option.key) "" else option.key)
        }
        val result = AnswerBuilder.build(request, AnswerAction.ScreenOption, draft.copy(option = option.key))
        return if (result.allowed) result.draft.copy(option = "") else draft
    }

    /** Only the final, explicit Send action can hand a validated resolution to the coordinator. */
    fun submitAction(draft: AnswerDraft): AnswerAction? {
        if (!request.canUseSpatialForm(null)) return null
        val action = when (request.kind) {
            "question" -> AnswerAction.Submit
            "screen" -> {
                val selected = screen?.options?.firstOrNull { it.key == draft.option && it.key.isNotBlank() }
                when {
                    selected?.kind == ScreenOptionKind.Unknown -> return null
                    multi && selected?.kind != ScreenOptionKind.Chat -> AnswerAction.ScreenSubmit
                    selected == null -> return null
                    else -> AnswerAction.ScreenOption
                }
            }
            else -> return null
        }
        return action.takeIf { AnswerBuilder.build(request, it, draft).resolution != null }
    }
}
