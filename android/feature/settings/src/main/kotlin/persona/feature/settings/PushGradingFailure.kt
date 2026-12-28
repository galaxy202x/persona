package persona.feature.settings

import persona.core.designsystem.UiText
import persona.core.designsystem.failureReasonText
import persona.core.hub.HubFailure

/**
 * Shared failure wording for the push-grading settings controllers.
 *
 * A Hub answer that carries its own sentence (for example a 409 conflict reason) is kept verbatim.
 * A synthetic "HTTP 500" status or a transport exception (unknown host, timeout, …) has no words a
 * non-technical user can act on, so writes fall back to the shared localized wording and loads
 * return null for the screen's own sentence instead of showing an error code or an English name.
 */
internal fun hubFailureOf(error: Throwable): HubFailure? =
    generateSequence(error) { it.cause }.filterIsInstance<HubFailure>().firstOrNull()

/**
 * Words for a failed write. A Hub answer with its own sentence keeps it; a synthesized HTTP status
 * or a transport failure maps to the shared localized wording; other typed messages stay as before.
 */
internal fun failureSettingsText(error: Throwable, fallback: SettingsUiText): SettingsUiText {
    val hubFailure = hubFailureOf(error)
    if (hubFailure != null) {
        return when (val reason = failureReasonText(hubFailure)) {
            is UiText.Plain -> reason.text.takeIf { it.isNotBlank() }
                ?.let(SettingsUiText::Raw) ?: fallback
            is UiText.Res -> SettingsUiText.Res(reason.id, reason.args)
            is UiText.Plural -> fallback
        }
    }
    return when (val reason = failureReasonText(error)) {
        is UiText.Plain -> reason.text
            .takeIf { it.isNotBlank() && !it.startsWith("HTTP ", ignoreCase = true) }
            ?.let(SettingsUiText::Raw) ?: fallback
        is UiText.Res -> SettingsUiText.Res(reason.id, reason.args)
        is UiText.Plural -> fallback
    }
}

/**
 * Detail text for a failed load, shown under the page's own sentence. Real Hub/typed words are kept;
 * a synthetic HTTP status or a transport failure returns null so the screen uses its localized
 * explanation (the callers render the page sentence when detail is null).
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
