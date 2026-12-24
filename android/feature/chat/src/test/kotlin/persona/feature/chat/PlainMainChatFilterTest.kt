package persona.feature.chat

import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Test
import persona.core.contracts.FeedItem
import persona.core.contracts.Item
import persona.core.contracts.MessageSource
import persona.core.domain.lines.ChatLine
import persona.core.domain.lines.ChatRow
import persona.core.domain.lines.LineItem
import persona.core.domain.tasks.AssistantExtra
import persona.core.domain.tasks.BackgroundCategoryCount
import persona.core.domain.tasks.BackgroundFoldCategories
import persona.core.domain.tasks.BackgroundRound
import persona.core.domain.tasks.UnifiedBackgroundGroup
import persona.core.domain.tasks.UnifiedFoldMember

class PlainMainChatFilterTest {
    @Test
    fun hidesFinishedSupervisionAndBriefTodayInboxSuggestionFeedLinesWhileKeepingLiveAndOwnerLines() {
        val ownerRow = ChatLine.Row(
            ChatRow(
                type = "user",
                item = LineItem(Item(id = "u-1", seq = 1, role = "user", kind = "text", text = "Deploy the release")),
            ),
        )
        val finishedRound = ChatLine.Extra(
            id = "bg-1",
            payload = BackgroundRound(
                id = "bg-1",
                source = MessageSource("supervision"),
                lines = emptyList(),
                open = false,
                live = false,
            ),
        )
        val liveRound = ChatLine.Extra(
            id = "bg-live",
            payload = BackgroundRound(
                id = "bg-live",
                source = MessageSource("supervision"),
                lines = emptyList(),
                open = false,
                live = true,
            ),
        )
        val finishedUnified = ChatLine.Extra(
            id = "u-bg-1",
            payload = UnifiedBackgroundGroup(
                id = "u-bg-1",
                count = 1,
                counts = listOf(BackgroundCategoryCount(BackgroundFoldCategories.SUPERVISION, 1)),
                live = false,
                open = false,
                members = listOf(UnifiedFoldMember.Round(finishedRound.payload as BackgroundRound, "supervision")),
            ),
        )
        val briefFeed = ChatLine.Extra("f-brief", AssistantExtra.Feed(FeedItem(id = "f-brief", kind = "brief", body = JsonObject(emptyMap()))))
        val todayFeed = ChatLine.Extra("f-today", AssistantExtra.Feed(FeedItem(id = "f-today", kind = "today", body = JsonObject(emptyMap()))))
        val inboxSuggestionFeed = ChatLine.Extra("f-sug", AssistantExtra.Feed(FeedItem(id = "f-sug", kind = "inbox_suggestion", body = JsonObject(emptyMap()))))
        val planFeed = ChatLine.Extra("f-plan", AssistantExtra.Feed(FeedItem(id = "f-plan", kind = "plan", body = JsonObject(emptyMap()))))

        val filtered = filterPlainMainChatLines(
            listOf(ownerRow, finishedRound, liveRound, finishedUnified, briefFeed, todayFeed, inboxSuggestionFeed, planFeed),
        )
        assertEquals(listOf("u-1", "bg-live", "f-plan"), filtered.map { it.id })
    }
}
