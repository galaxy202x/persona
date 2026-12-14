package persona.feature.agents

import android.content.res.Resources
import android.text.format.DateFormat
import java.time.Instant
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.time.temporal.ChronoUnit
import java.util.Locale
import kotlin.math.abs
import persona.core.contracts.generated.OwnerAsk
import persona.core.contracts.generated.OwnerAskKind
import persona.core.contracts.generated.TodoLine
import persona.core.contracts.generated.TodoLineArg
import persona.core.contracts.generated.TodoLineKey
import persona.core.contracts.parseTime
import persona.core.domain.tasks.blockedChoice
import persona.core.domain.tasks.isBlockedDelivery

internal const val TodoViewSeparator = " · "

internal enum class TodoViewLineTone { Needs, Danger, Ready, Plain }

internal data class TodoViewLinePresentation(
    val lead: String?,
    val rest: String? = null,
    val tone: TodoViewLineTone = TodoViewLineTone.Plain,
    val timed: Boolean = false,
) {
    fun joined(): String = listOfNotNull(lead, rest).filter(String::isNotBlank).joinToString(TodoViewSeparator)
}

/**
 * Formats a server-authored [TodoLine] into localized copy using generated [TodoLineKey] and [TodoLineArg]
 * constants (spec/fixtures/todo-view/README.md "Line keys"). Returns null for absent or unknown keys.
 */
internal fun formatTodoViewLine(
    res: Resources,
    line: TodoLine?,
    since: String?,
    closedReason: String?,
    asks: List<OwnerAsk>,
    canWait: Boolean,
    supervisorHandling: Boolean,
    now: Instant,
    zone: ZoneId,
    locale: Locale,
): TodoViewLinePresentation? {
    line ?: return null
    val key = TodoLineKey.of(line.key)
    if (key is TodoLineKey.Unknown) return null
    val args = line.args.orEmpty()
    fun arg(name: String): String? = args[name]?.trim()?.takeIf(String::isNotEmpty)
    fun time(name: String): Instant? = arg(name)?.let(::parseTime)
    var timed = false
    fun day(instant: Instant): String {
        timed = true
        return formatTodoViewDay(instant, now, zone, locale)
    }
    val sinceInstant = parseTime(since)
    fun sinceRest(): String? = sinceInstant?.let { res.getString(R.string.agents_todo_view_line_since, day(it)) }
    val checkAndTick = res.getString(R.string.agents_todo_view_line_check_and_tick)
    val run = arg(TodoLineArg.RUN)
    val genericAgent = res.getString(R.string.agents_todo_view_line_agent_generic)

    val blockedChoice = asks.firstOrNull { it.isBlockedDelivery }?.blockedChoice
    val formatted: TodoViewLinePresentation = when (key) {
        TodoLineKey.FailedStart -> TodoViewLinePresentation(
            lead = res.getString(R.string.agents_todo_view_line_failed_start),
            rest = arg(TodoLineArg.ERROR),
            tone = if (supervisorHandling) TodoViewLineTone.Plain else TodoViewLineTone.Danger,
        )
        TodoLineKey.AgentAsks -> {
            val who = run ?: genericAgent
            val text = arg(TodoLineArg.TEXT)
            val fallbackAsk = if (text == null) askKindHint(res, asks.firstOrNull()) else null
            TodoViewLinePresentation(
                lead = if (text != null) {
                    res.getString(R.string.agents_todo_view_line_agent_asks_text, who, text)
                } else {
                    res.getString(R.string.agents_todo_view_line_agent_asks_plain, who)
                },
                rest = fallbackAsk,
                tone = if (canWait) TodoViewLineTone.Plain else TodoViewLineTone.Needs,
            )
        }
        TodoLineKey.Interrupted -> TodoViewLinePresentation(
            lead = res.getString(R.string.agents_todo_view_line_stopped, run ?: genericAgent),
            tone = TodoViewLineTone.Needs,
        )
        TodoLineKey.StoppedUnfinished -> TodoViewLinePresentation(
            lead = res.getString(R.string.agents_todo_view_line_stopped, run ?: genericAgent),
            rest = arg(TodoLineArg.TEXT),
            tone = TodoViewLineTone.Needs,
        )
        TodoLineKey.Decision -> TodoViewLinePresentation(
            lead = arg(TodoLineArg.TEXT) ?: res.getString(R.string.agents_todo_view_line_decision_generic),
            rest = blockedChoice?.let {
                res.getString(persona.core.designsystem.R.string.designsystem_blocked_round_recorded, it)
            } ?: arg(TodoLineArg.RECOMMEND)?.let { res.getString(R.string.agents_todo_view_line_recommended, it) },
            tone = if (blockedChoice != null || !canWait) TodoViewLineTone.Needs else TodoViewLineTone.Plain,
        )
        TodoLineKey.DecisionDefault -> {
            val defaultAt = time(TodoLineArg.DEFAULT_AT)
            val today = defaultAt != null && isSameTodoViewDay(defaultAt, now, zone)
            val whenText = defaultAt?.let(::day)
            TodoViewLinePresentation(
                lead = arg(TodoLineArg.TEXT),
                rest = blockedChoice?.let {
                    res.getString(persona.core.designsystem.R.string.designsystem_blocked_round_recorded, it)
                } ?: formatDecisionDefault(res, arg(TodoLineArg.RECOMMEND), whenText, today),
                tone = if (blockedChoice != null) TodoViewLineTone.Needs else TodoViewLineTone.Plain,
            )
        }
        TodoLineKey.Cannot -> TodoViewLinePresentation(
            lead = res.getString(R.string.agents_todo_view_line_cannot),
            tone = TodoViewLineTone.Needs,
        )
        TodoLineKey.AwaitsReply -> TodoViewLinePresentation(
            lead = res.getString(R.string.agents_todo_view_line_awaits_reply),
            rest = arg(TodoLineArg.TEXT) ?: run?.let { res.getString(R.string.agents_todo_view_line_awaits_reply_run, it) },
            tone = TodoViewLineTone.Plain,
        )
        TodoLineKey.Working -> {
            val who = run ?: genericAgent
            val text = arg(TodoLineArg.TEXT)
            if (text != null) {
                TodoViewLinePresentation(lead = who, rest = text)
            } else {
                TodoViewLinePresentation(lead = res.getString(R.string.agents_todo_view_line_working_run, who))
            }
        }
        TodoLineKey.PersonaWorking -> {
            val text = arg(TodoLineArg.TEXT)
            if (text != null) {
                TodoViewLinePresentation(lead = res.getString(R.string.agents_todo_view_line_persona_name), rest = text)
            } else {
                TodoViewLinePresentation(lead = res.getString(R.string.agents_todo_view_line_persona_working))
            }
        }
        TodoLineKey.Starting -> TodoViewLinePresentation(
            lead = run?.let { res.getString(R.string.agents_todo_view_line_starting_run, it) }
                ?: res.getString(R.string.agents_todo_view_line_starting),
        )
        TodoLineKey.Background -> TodoViewLinePresentation(
            lead = res.getString(R.string.agents_todo_view_line_background, run ?: genericAgent),
        )
        TodoLineKey.Parked -> {
            val until = time(TodoLineArg.UNTIL)?.let { res.getString(R.string.agents_todo_view_line_until, day(it)) }
            TodoViewLinePresentation(
                lead = arg(TodoLineArg.REASON) ?: res.getString(R.string.agents_todo_view_line_parked_default),
                rest = until ?: sinceRest(),
            )
        }
        TodoLineKey.Finished -> TodoViewLinePresentation(
            lead = run?.let { res.getString(R.string.agents_todo_view_line_finished_run, it) }
                ?: res.getString(R.string.agents_todo_view_line_finished),
            rest = checkAndTick,
            tone = TodoViewLineTone.Ready,
        )
        TodoLineKey.Accepted -> TodoViewLinePresentation(
            lead = res.getString(R.string.agents_todo_state_accepted),
            rest = checkAndTick,
            tone = TodoViewLineTone.Ready,
        )
        TodoLineKey.Deployed -> TodoViewLinePresentation(
            lead = res.getString(R.string.agents_todo_view_line_deployed),
            rest = checkAndTick,
            tone = TodoViewLineTone.Ready,
        )
        TodoLineKey.PrOpen -> TodoViewLinePresentation(
            lead = res.getString(R.string.agents_todo_view_line_pr_open),
            rest = sinceRest(),
        )
        TodoLineKey.UsageLimit -> TodoViewLinePresentation(
            lead = run?.let { res.getString(R.string.agents_todo_view_line_usage_limit_run, it) }
                ?: res.getString(R.string.agents_todo_view_line_usage_limit),
            rest = time(TodoLineArg.RESETS_AT)?.let { res.getString(R.string.agents_todo_view_line_back, day(it)) },
        )
        TodoLineKey.RunWaits -> {
            val who = run ?: genericAgent
            val lead = if (arg(TodoLineArg.ON) == "agent") {
                res.getString(R.string.agents_todo_view_line_run_waits_agent, who)
            } else {
                res.getString(R.string.agents_todo_view_line_run_waits_external, who)
            }
            TodoViewLinePresentation(lead = lead, rest = sinceRest())
        }
        TodoLineKey.FinishedSeen -> TodoViewLinePresentation(
            lead = time(TodoLineArg.AT)?.let { res.getString(R.string.agents_todo_view_line_finished_at, day(it)) }
                ?: res.getString(R.string.agents_todo_view_line_finished),
        )
        TodoLineKey.Completed -> {
            val lead = when (arg(TodoLineArg.BY)) {
                "auto" -> res.getString(R.string.agents_todo_view_line_completed_auto)
                "review" -> res.getString(R.string.agents_todo_view_line_completed_review)
                null -> res.getString(R.string.agents_todo_view_line_completed_owner)
                else -> res.getString(R.string.agents_todos_done)
            }
            TodoViewLinePresentation(lead = lead, rest = closedReason?.trim()?.takeIf(String::isNotEmpty))
        }
        TodoLineKey.Canceled -> TodoViewLinePresentation(
            lead = res.getString(R.string.agents_todo_view_line_canceled),
            rest = arg(TodoLineArg.REASON),
        )
        TodoLineKey.Reported -> TodoViewLinePresentation(
            lead = res.getString(R.string.agents_todo_view_line_reported),
        )
        TodoLineKey.Superseded -> TodoViewLinePresentation(
            lead = res.getString(R.string.agents_todo_view_line_superseded),
        )
        TodoLineKey.Someday -> TodoViewLinePresentation(
            lead = res.getString(R.string.agents_todos_section_someday),
            rest = time(TodoLineArg.UNTIL)?.let { res.getString(R.string.agents_todo_view_line_from, day(it)) },
        )
        is TodoLineKey.Unknown -> return null
    }

    val step = arg(TodoLineArg.STEP)
    val withStepLead = if (step != null && formatted.lead?.startsWith(step) != true) {
        formatted.lead?.let { "$step$TodoViewSeparator$it" } ?: step
    } else {
        formatted.lead
    }
    return formatted.copy(lead = withStepLead, timed = timed)
}

private fun askKindHint(res: Resources, ask: OwnerAsk?): String? = when (ask?.kind) {
    OwnerAskKind.PLAN -> res.getString(R.string.agents_todo_view_line_ask_plan)
    OwnerAskKind.TOOL -> res.getString(R.string.agents_todo_view_line_ask_tool)
    else -> null
}

private fun formatDecisionDefault(res: Resources, pick: String?, whenText: String?, today: Boolean): String? = when {
    pick != null && whenText != null && today -> res.getString(R.string.agents_todo_view_line_default_picks_at, pick, whenText)
    pick != null && whenText != null -> res.getString(R.string.agents_todo_view_line_default_picks_on, pick, whenText)
    pick == null && whenText != null && today -> res.getString(R.string.agents_todo_view_line_default_decides_at, whenText)
    pick == null && whenText != null -> res.getString(R.string.agents_todo_view_line_default_decides_on, whenText)
    pick != null -> res.getString(R.string.agents_todo_view_line_default_picks, pick)
    else -> null
}

private fun isSameTodoViewDay(target: Instant, now: Instant, zone: ZoneId): Boolean =
    target.atZone(zone).toLocalDate() == now.atZone(zone).toLocalDate()

/** Compact absolute time words matching Apple `TodoTimeWords.day`: "10:00" today, weekday within 6 days, month/day beyond. */
internal fun formatTodoViewDay(target: Instant, now: Instant, zone: ZoneId, locale: Locale): String {
    val targetLocal = target.atZone(zone)
    val nowLocal = now.atZone(zone)
    val skeleton = when {
        targetLocal.toLocalDate() == nowLocal.toLocalDate() -> "HHmm"
        abs(ChronoUnit.DAYS.between(nowLocal.toLocalDate(), targetLocal.toLocalDate())) <= 6 -> "EEE"
        else -> "MMMd"
    }
    val pattern = runCatching { DateFormat.getBestDateTimePattern(locale, skeleton) }
        .getOrElse {
            when (skeleton) {
                "HHmm" -> "HH:mm"
                "EEE" -> "EEE"
                else -> "MMM d"
            }
        }
    return DateTimeFormatter.ofPattern(pattern, locale).format(targetLocal)
}
