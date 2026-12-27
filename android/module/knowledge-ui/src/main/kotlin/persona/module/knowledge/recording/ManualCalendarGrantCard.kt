package persona.module.knowledge.recording

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.layout.Layout
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.isTraversalGroup
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.traversalIndex
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Constraints
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JNotice
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.rememberCopy
import persona.module.knowledge.R
import kotlinx.coroutines.delay

/** How long the "Copied" confirmation stays visible. */
private const val COPY_CONFIRM_MILLIS = 2_000L

/**
 * Structured manual callback setup card shown when the hub refuses calendar authorization with `manual=true`
 * (#39762). Copies the callback address verbatim, opens the developer console, and continues with the one-time
 * authorize URL (or requests a fresh link when the hub omitted it). When [grant] has no valid callback address the
 * wording is generic and the address block is hidden (review boundary P3).
 */
@Composable
internal fun ManualCalendarGrantCard(
    grant: ManualCalendarGrant,
    providerName: String,
    busy: Boolean,
    failed: Boolean,
    onOpenConsole: (String) -> Unit,
    onContinue: () -> Unit,
    testTagPrefix: String,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val shape = PersonaTheme.shapes.controlShape
    val copy = rememberCopy()
    var copied by remember { mutableStateOf(false) }
    // Bumped on every successful copy so repeated successes restart the confirmation window; a failure only clears
    // the label and leaves the pending timer to expire harmlessly.
    var copyGeneration by remember { mutableStateOf(0) }
    LaunchedEffect(copyGeneration) {
        if (copyGeneration > 0) {
            delay(COPY_CONFIRM_MILLIS)
            copied = false
        }
    }

    Column(
        modifier = modifier
            .fillMaxWidth()
            .clip(shape)
            .background(palette.sunken)
            .padding(Tokens.Space.m)
            .testTag("$testTagPrefix-card"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Text(
            text = stringResource(
                if (grant.hasCallbackAddress) {
                    R.string.knowledge_ui_grant_manual_title
                } else {
                    R.string.knowledge_ui_grant_manual_title_generic
                },
                providerName,
            ),
            style = PersonaTheme.type.bodyStrong,
            color = palette.ink,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )
        Text(
            text = stringResource(
                if (grant.hasCallbackAddress) {
                    R.string.knowledge_ui_grant_manual_detail
                } else {
                    R.string.knowledge_ui_grant_manual_detail_generic
                },
                providerName,
            ),
            style = PersonaTheme.type.caption,
            color = palette.ink2,
            maxLines = 4,
            overflow = TextOverflow.Ellipsis,
        )
        grant.message?.takeIf { it.isNotBlank() }?.let { message ->
            Text(
                text = message,
                style = PersonaTheme.type.caption,
                color = palette.ink2,
                maxLines = 4,
                overflow = TextOverflow.Ellipsis,
            )
        }

        if (grant.hasCallbackAddress) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                SelectionContainer(modifier = Modifier.weight(1f)) {
                    Text(
                        text = grant.redirectUri.orEmpty(),
                        style = PersonaTheme.type.caption,
                        color = palette.ink,
                        maxLines = 3,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.testTag("$testTagPrefix-redirect"),
                    )
                }
                JButton(
                    text = stringResource(
                        if (copied) R.string.knowledge_ui_grant_manual_copied
                        else R.string.knowledge_ui_grant_manual_copy,
                    ),
                    onClick = {
                        grant.redirectUri?.let { uri ->
                            // The shared action owns the clipboard write and success/failure feedback; the inline
                            // "Copied" state follows its result, so a refusal clears a stale confirmation instead of
                            // leaving the button claiming success (#43278 P2, #43360 review).
                            val succeeded = copy(uri, null)
                            copied = succeeded
                            if (succeeded) copyGeneration += 1
                        }
                    },
                    kind = JButtonKind.Secondary,
                    size = JButtonSize.Small,
                    icon = if (copied) PersonaIcons.done else PersonaIcons.copy,
                    modifier = Modifier.testTag("$testTagPrefix-copy"),
                )
            }
        }

        if (grant.hasConsole) {
            StackingGrantActions(
                secondary = { actionModifier ->
                    JButton(
                        text = stringResource(R.string.knowledge_ui_grant_manual_console),
                        onClick = { grant.consoleUrl?.let(onOpenConsole) },
                        kind = JButtonKind.Secondary,
                        size = JButtonSize.Small,
                        icon = PersonaIcons.openExternal,
                        modifier = actionModifier.testTag("$testTagPrefix-console"),
                    )
                },
                primary = { actionModifier ->
                    JButton(
                        text = stringResource(
                            if (grant.hasAuthorize) R.string.knowledge_ui_grant_manual_continue
                            else R.string.knowledge_ui_grant_manual_get_link,
                            providerName,
                        ),
                        onClick = onContinue,
                        kind = JButtonKind.Primary,
                        size = JButtonSize.Small,
                        loading = busy,
                        modifier = actionModifier.testTag("$testTagPrefix-continue"),
                    )
                },
            )
        } else {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                JButton(
                    text = stringResource(
                        if (grant.hasAuthorize) R.string.knowledge_ui_grant_manual_continue
                        else R.string.knowledge_ui_grant_manual_get_link,
                        providerName,
                    ),
                    onClick = onContinue,
                    kind = JButtonKind.Primary,
                    size = JButtonSize.Small,
                    loading = busy,
                    modifier = Modifier.testTag("$testTagPrefix-continue"),
                )
            }
        }

        if (failed) {
            JNotice(
                text = stringResource(R.string.knowledge_ui_grant_manual_failed),
                status = Status.NeedsYou,
                modifier = Modifier.testTag("$testTagPrefix-error"),
            )
        }
    }
}

/**
 * Two manual-grant actions kept in one row while both labels fit whole; otherwise stacked vertically with the
 * primary action on top and each button across the row. The decision is measured from the labels' intrinsic widths,
 * not the text size (DESIGN_SYSTEM.md 1.2 rule 3 and 3.7 `StackingButtonRow`; the Android counterpart of that
 * pattern). The accessibility traversal order follows the same order as placement: secondary first on the row,
 * primary first when stacked, so TalkBack never reads a different order than the person sees.
 */
@Composable
private fun StackingGrantActions(
    secondary: @Composable (Modifier) -> Unit,
    primary: @Composable (Modifier) -> Unit,
    modifier: Modifier = Modifier,
) {
    val gap = Tokens.Space.s
    // Written from measure once the intrinsic-width decision is known; the guarded update converges in one pass.
    var stacked by remember { mutableStateOf(false) }
    Layout(
        content = {
            secondary(
                Modifier.semantics { traversalIndex = if (stacked) 1f else 0f },
            )
            primary(
                Modifier.semantics { traversalIndex = if (stacked) 0f else 1f },
            )
        },
        modifier = modifier
            .fillMaxWidth()
            .semantics { isTraversalGroup = true },
    ) { measurables, constraints ->
        val gapPx = gap.roundToPx()
        val available = constraints.maxWidth
        val loose = constraints.copy(minWidth = 0, minHeight = 0)
        val secondaryWidth = measurables[0].maxIntrinsicWidth(Constraints.Infinity)
        val primaryWidth = measurables[1].maxIntrinsicWidth(Constraints.Infinity)
        val isStacked = available != Constraints.Infinity && secondaryWidth + primaryWidth + gapPx > available
        if (isStacked != stacked) stacked = isStacked
        if (!isStacked) {
            val rowWidth = if (available == Constraints.Infinity) {
                secondaryWidth + gapPx + primaryWidth
            } else {
                available
            }
            val secondaryPlaceable = measurables[0].measure(loose.copy(maxWidth = secondaryWidth))
            val primaryPlaceable = measurables[1].measure(loose.copy(maxWidth = primaryWidth))
            val height = maxOf(secondaryPlaceable.height, primaryPlaceable.height)
            layout(rowWidth, height) {
                secondaryPlaceable.placeRelative(0, (height - secondaryPlaceable.height) / 2)
                primaryPlaceable.placeRelative(
                    secondaryPlaceable.width + gapPx,
                    (height - primaryPlaceable.height) / 2,
                )
            }
        } else {
            val fullWidth = loose.copy(minWidth = available, maxWidth = available)
            val secondaryPlaceable = measurables[0].measure(fullWidth)
            val primaryPlaceable = measurables[1].measure(fullWidth)
            val height = primaryPlaceable.height + gapPx + secondaryPlaceable.height
            layout(available, height) {
                primaryPlaceable.placeRelative(0, 0)
                secondaryPlaceable.placeRelative(0, primaryPlaceable.height + gapPx)
            }
        }
    }
}
