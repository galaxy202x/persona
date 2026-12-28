package persona.core.contracts.api

import java.time.Instant
import persona.core.contracts.Session
import persona.core.contracts.SessionKey

/** The manager owns tier membership, order and reasons. Older peers can omit the paged session preview. */
enum class HighlightTier(val wire: String) {
    NeedsYou("needs_you"), Focused("focused"), Recent("recent_quiet"), Unknown(""),
}

enum class HighlightReason(val wire: String) {
    NeedsYou("needs_you"), Pinned("pinned"), Unread("unread"), Finished("just_finished"),
    Progress("new_progress"), Message("recent_msg"), Opened("recent_open"), Working("working"),
    Direction("direction"), Todo("todo"), Unknown(""),
}

data class HighlightRow(
    val key: SessionKey,
    val summary: Session?,
    val reason: HighlightReason,
    val detail: String = "",
    val opened: Instant? = null,
)

data class HighlightSection(
    val tier: HighlightTier,
    val folded: Boolean,
    val rows: List<HighlightRow>,
)

/** A running count has no total yet. Disk and index measurements arrive independently. */
data class KnowledgeOverview(val total: Int?, val documents: Int?, val projects: Int?, val bytes: Long?)
