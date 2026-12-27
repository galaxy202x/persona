package persona.feature.inbox

import androidx.compose.runtime.Composable
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import persona.core.inbox.InboxPolicyTarget

/** Sheet, menu and dialog state owned by the Inbox page. */
@Stable
internal class InboxSheetState {
    var showFilters by mutableStateOf(false)
    var filterPage by mutableStateOf<String?>(null)
    var handingOff by mutableStateOf<String?>(null)
    var composeDraft by mutableStateOf<MailDraft?>(null)
    var showMutes by mutableStateOf(false)
    var showRules by mutableStateOf(false)
    var ruleTarget by mutableStateOf<InboxPolicyTarget?>(null)
    var pickedMenu by mutableStateOf(false)
    var jumpMenu by mutableStateOf<InboxJumpMenu?>(null)
    var jumpTo by mutableStateOf<String?>(null)
    var showMore by mutableStateOf(false)
}

@Composable
internal fun rememberInboxSheetState(): InboxSheetState = remember { InboxSheetState() }
