package persona.feature.chat

import persona.core.domain.lines.ChatLine
import persona.core.domain.tasks.AssistantExtra
import persona.core.domain.tasks.BackgroundRound
import persona.core.domain.tasks.UnifiedBackgroundGroup
import persona.core.domain.tasks.UnifiedFoldMember

/**
 * Plain main-chat timeline filter for the native Agent console template (#40371, aligned with iOS #17129):
 * keeps owner questions, replies, live supervision work, plans, tasks, live cards and errors, while hiding
 * finished background supervision rounds and briefing/day/inbox-suggestion feed lines.
 */
internal fun filterPlainMainChatLines(lines: List<ChatLine>): List<ChatLine> = lines.filter { line ->
    val extra = line as? ChatLine.Extra ?: return@filter true
    when (val payload = extra.payload) {
        is BackgroundRound -> payload.live
        is UnifiedBackgroundGroup -> payload.live
        is UnifiedFoldMember.ServerFold -> payload.live
        is AssistantExtra.Feed -> payload.item.kind !in PLAIN_MAIN_CHAT_HIDDEN_FEED_KINDS
        else -> true
    }
}

private val PLAIN_MAIN_CHAT_HIDDEN_FEED_KINDS = setOf("brief", "today", "inbox_suggestion", "inboxSuggestion")
