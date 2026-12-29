package persona.feature.chat

import androidx.compose.runtime.Stable
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue

/**
 * Shared contract for assistant-side `/clear` actions intercepted by the composer (`MainChatClear` for the main
 * conversation and `DirectionChatClear` for a direction leader conversation).
 */
@Stable
sealed interface AssistantChatClear {
    fun request(onStart: () -> Unit = {}, onFailed: () -> Unit = {})
}

/**
 * The main conversation's Clear context (#5100, guarded by #18013): `/clear` in its composer's "/" list and sent alone
 * clears it through the hub instead of going to Persona. A running turn, waiting cards or staged attachments first ask
 * in the app's own dialog. The assistant page provides it around its main conversation while the hub offers it, and
 * nothing anywhere else. [clear] runs [onFailed] when the hub did not clear it, so the composer puts `/clear` back.
 */
@Stable
class MainChatClear(
    private val needsHostConfirmation: () -> Boolean = { false },
    private val askConfirmation: ((accepted: () -> Unit) -> Unit) = { it() },
    private val clear: (onFailed: () -> Unit) -> Unit,
) : AssistantChatClear {
    /** The main composer keeps this current so the title action can also honor an unsent image or file. */
    var stagedAttachments by mutableStateOf(false)

    override fun request(onStart: () -> Unit, onFailed: () -> Unit) {
        val run = {
            onStart()
            clear(onFailed)
        }
        if (mainClearNeedsConfirmation(needsHostConfirmation(), stagedAttachments)) askConfirmation(run) else run()
    }
}

val LocalMainChatClear = compositionLocalOf<MainChatClear?> { null }

/**
 * Direction conversation `/clear` (`assistant_direction_clear`): offered in the `/` list while the hub allows it, and
 * intercepts bare `/clear` while offered, checking, or busy so `/clear` is never sent as a plain message.
 */
@Stable
class DirectionChatClear(
    private val isOffered: () -> Boolean = { true },
    private val isBusy: () -> Boolean = { false },
    private val isChecking: () -> Boolean = { false },
    private val clear: (onFailed: () -> Unit) -> Unit,
) : AssistantChatClear {
    val offered: Boolean get() = isOffered()
    val interceptsCommand: Boolean get() = isOffered() || isBusy() || isChecking()

    override fun request(onStart: () -> Unit, onFailed: () -> Unit) {
        if (!isOffered() || isBusy()) return
        onStart()
        clear(onFailed)
    }
}

val LocalDirectionChatClear = compositionLocalOf<DirectionChatClear?> { null }

/** Whether a main-chat clear needs its confirmation dialog: work/cards from the page, or a staged attachment here. */
internal fun mainClearNeedsConfirmation(hostRisk: Boolean, stagedAttachments: Boolean): Boolean =
    hostRisk || stagedAttachments

/** A draft that is the `/clear` command alone (web `isClearCommand`): the word, nothing attached; anything more is a message. */
internal fun isMainClearCommand(text: String, attachments: Int, extraContent: Boolean): Boolean =
    attachments == 0 && !extraContent && text.trim().equals(SlashCommand.CLEAR, ignoreCase = true)
