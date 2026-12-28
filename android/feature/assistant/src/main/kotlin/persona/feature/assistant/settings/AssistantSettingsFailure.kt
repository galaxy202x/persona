package persona.feature.assistant.settings

import persona.core.contracts.api.AssistantRefused
import persona.core.designsystem.UiText
import persona.core.designsystem.failureReasonText
import persona.core.hub.HubFailure

/**
 * Shared failure wording for the Assistant settings controllers.
 *
 * A Hub answer that carries its own sentence (for example a 409 conflict reason) is kept verbatim.
 * A synthetic "HTTP 500" status or a transport exception (unknown host, timeout, …) has no words a
 * non-technical user can act on, so callers fall back to their localized page sentence instead of
 * showing an error code or an English exception name.
 */
internal fun hubFailureOf(error: Throwable): HubFailure? =
    generateSequence(error) { it.cause }.filterIsInstance<HubFailure>().firstOrNull()

/**
 * Words for a failed write. A Hub answer with its own sentence keeps it; a synthesized HTTP status
 * or a transport failure maps to the shared localized wording; other typed messages stay as before.
 */
internal fun failureSettingsText(error: Throwable, fallback: SettingsText): SettingsText {
    val hubFailure = hubFailureOf(error)
    if (hubFailure != null) {
        return when (val reason = failureReasonText(hubFailure)) {
            is UiText.Plain -> reason.text.takeIf { it.isNotBlank() }
                ?.let(SettingsText::plain) ?: fallback
            is UiText.Res -> SettingsText(reason.id, *reason.args.toTypedArray())
            is UiText.Plural -> fallback
        }
    }
    return when (val reason = failureReasonText(error)) {
        is UiText.Plain -> reason.text
            .takeIf { it.isNotBlank() && !it.startsWith("HTTP ", ignoreCase = true) }
            ?.let(SettingsText::plain) ?: fallback
        is UiText.Res -> SettingsText(reason.id, *reason.args.toTypedArray())
        is UiText.Plural -> fallback
    }
}

/**
 * Detail text for a failed load, shown under the page's own sentence. Real Hub/typed words are kept;
 * a synthetic HTTP status or a transport failure returns null so the screen uses its localized
 * explanation (the callers render an empty string, which their `ifBlank` fallback turns into that).
 */
internal fun failureDetailReason(error: Throwable): String? {
    val hubFailure = hubFailureOf(error)
    if (hubFailure != null) {
        return (failureReasonText(hubFailure) as? UiText.Plain)?.text?.takeIf { it.isNotBlank() }
    }
    return (failureReasonText(error) as? UiText.Plain)
        ?.text
        ?.takeIf { it.isNotBlank() && !it.startsWith("HTTP ", ignoreCase = true) }
}

/** The Hub's own words for a refused read (e.g. skills), never a synthetic HTTP/transport message. */
internal fun hubOwnedReason(error: Throwable): String? {
    val hubFailure = hubFailureOf(error)
    if (hubFailure != null) {
        return (failureReasonText(hubFailure) as? UiText.Plain)?.text?.takeIf { it.isNotBlank() }
    }
    if (error is AssistantRefused) {
        val raw = error.message?.trim().orEmpty()
        return raw.takeIf { it.isNotEmpty() && !it.startsWith("HTTP ", ignoreCase = true) }
    }
    return null
}
