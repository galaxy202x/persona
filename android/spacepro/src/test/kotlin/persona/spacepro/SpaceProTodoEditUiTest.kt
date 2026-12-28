package persona.spacepro

import android.content.ComponentName
import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.Column
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithContentDescription
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextReplacement
import java.time.LocalDate
import java.time.ZoneOffset
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Todo
import persona.spacepro.state.SpatialTodoDetailEntry
import persona.spacepro.state.SpatialTodosWorkbenchState
import persona.spacepro.ui.SpatialTodoManagePanel
import persona.spacepro.ui.TodosDeepCallbacks

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "en-w1200dp-h840dp-mdpi", application = android.app.Application::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class SpaceProTodoEditUiTest {
    init {
        val app = RuntimeEnvironment.getApplication()
        Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
    }

    @get:Rule val rule = createComposeRule()

    private var row by mutableStateOf(Todo("task", title = "Pack"))
    private val edits = mutableListOf<Pair<String?, String?>>()

    private fun openEditor() {
        val callbacks = TodosDeepCallbacks(onUpdateDetails = { id, title, notes ->
            assertEquals("task", id)
            edits += title to notes
        })
        rule.setContent {
            SpatialTodoManagePanel(
                todo = row, busy = false, todosState = SpatialTodosWorkbenchState(),
                zone = ZoneOffset.UTC, today = LocalDate.of(2026, 12, 20), callbacks = callbacks,
            )
        }
        rule.onNodeWithText("Edit").performClick()
    }

    @Test fun renamingASummaryOmitsNotesEvenIfDetailsArriveDuringEditing() {
        openEditor()
        rule.onNodeWithContentDescription("To-do title").performTextReplacement("Pack a bag")
        rule.runOnIdle { row = row.copy(notes = "Bring keys") }
        rule.onNodeWithText("Save changes").performClick()
        rule.runOnIdle { assertEquals(listOf("Pack a bag" to null), edits) }
    }

    @Test fun clearingNotesOmitsTheTitleEvenIfItChangedRemotely() {
        row = row.copy(notes = "Bring keys")
        openEditor()
        rule.onNodeWithContentDescription("Notes (optional)").performTextReplacement("")
        rule.runOnIdle { row = row.copy(title = "Pack for Friday") }
        rule.onNodeWithText("Save changes").performClick()
        rule.runOnIdle { assertEquals(listOf(null to ""), edits) }
    }

    @Test fun deletingTheLastBlankLineIsAnExplicitNotesEdit() {
        row = row.copy(notes = "Bring keys\n\n")
        openEditor()
        rule.onNodeWithContentDescription("Notes (optional)").performTextReplacement("Bring keys")
        rule.onNodeWithText("Save changes").performClick()
        rule.runOnIdle { assertEquals(listOf(null to "Bring keys"), edits) }
    }

    @Test fun revertingChangesClosesWithoutWritingOrReplacingRemoteEdits() {
        openEditor()
        val title = rule.onNodeWithContentDescription("To-do title")
        title.performTextReplacement("Pack a bag")
        title.performTextReplacement("Pack")
        rule.runOnIdle { row = row.copy(title = "Pack for Friday", notes = "Bring keys") }
        rule.onNodeWithText("Save changes").performClick()
        rule.onNodeWithText("Edit").performClick()
        rule.onNodeWithText("Pack for Friday").assertExists()
        rule.onNodeWithText("Bring keys").assertExists()
        rule.runOnIdle { assertEquals(emptyList<Pair<String?, String?>>(), edits) }
    }

    @Test fun narrowSummaryBlocksNotesUntilDetailLoadsAllowsTitleRenameAndRetriesOnError() {
        var todosState by mutableStateOf(
            SpatialTodosWorkbenchState(
                detailNeededTodoIds = setOf("task"),
                detailByTodoId = mapOf("task" to SpatialTodoDetailEntry(loading = true)),
            ),
        )
        val detailLoads = mutableListOf<Pair<String, Boolean>>()
        val callbacks = TodosDeepCallbacks(
            onLoadTodoDetail = { id, force -> detailLoads += id to force },
            onUpdateDetails = { id, title, notes ->
                assertEquals("task", id)
                edits += title to notes
            },
        )
        rule.setContent {
            SpatialTodoManagePanel(
                todo = row,
                busy = false,
                todosState = todosState,
                zone = ZoneOffset.UTC,
                today = LocalDate.of(2026, 12, 20),
                callbacks = callbacks,
            )
        }

        // Opening Edit triggers on-demand detail load and blocks unknown notes input while loading.
        rule.onNodeWithText("Edit").performClick()
        rule.runOnIdle { assertEquals(listOf("task" to false), detailLoads) }
        rule.onNodeWithText("Loading notes…").assertExists()
        rule.onNodeWithContentDescription("Notes (optional)").assertDoesNotExist()
        rule.onNodeWithText("Save changes").assertIsNotEnabled()

        // Title can still be edited & saved without touching unknown notes.
        rule.onNodeWithContentDescription("To-do title").performTextReplacement("Pack bag")
        rule.onNodeWithText("Save changes").assertIsEnabled().performClick()
        rule.runOnIdle { assertEquals(listOf("Pack bag" to null), edits) }

        // Detail failure exposes Retry while keeping notes blocked.
        rule.runOnIdle {
            todosState = todosState.copy(
                detailByTodoId = mapOf("task" to SpatialTodoDetailEntry(loading = false, error = "Network timeout")),
            )
        }
        rule.onNodeWithText("Network timeout").assertExists()
        rule.onNodeWithText("Retry").performClick()
        rule.runOnIdle { assertEquals(listOf("task" to false, "task" to true), detailLoads) }

        // Detail arrives: notes box unlocks with server notes while preserving typed title "Pack bag".
        rule.runOnIdle {
            row = row.copy(notes = "Bring keys")
            todosState = todosState.copy(
                detailNeededTodoIds = emptySet(),
                detailByTodoId = mapOf("task" to SpatialTodoDetailEntry(loading = false, loadedRevision = "r1")),
            )
        }
        rule.onNodeWithText("Pack bag").assertExists()
        rule.onNodeWithContentDescription("Notes (optional)").assertExists()
        rule.onNodeWithText("Bring keys").assertExists()
        rule.onNodeWithContentDescription("Notes (optional)").performTextReplacement("Bring keys\nWallet")
        rule.onNodeWithText("Save changes").performClick()
        rule.runOnIdle {
            assertEquals(listOf("Pack bag" to null, "Pack bag" to "Bring keys\nWallet"), edits)
        }
    }

    @Test fun savingTaskADoesNotCloseTaskBEditorOrDiscardTaskBDraft() {
        val rowA by mutableStateOf(Todo("task-a", title = "Task A", notes = "Notes A"))
        val rowB by mutableStateOf(Todo("task-b", title = "Task B", notes = "Notes B"))
        var todosState by mutableStateOf(SpatialTodosWorkbenchState())
        val callbacks = TodosDeepCallbacks(
            onUpdateDetails = { id, title, notes -> edits += "$id:$title" to notes },
        )
        rule.setContent {
            Column {
                SpatialTodoManagePanel(
                    todo = rowA,
                    busy = false,
                    todosState = todosState,
                    zone = ZoneOffset.UTC,
                    today = LocalDate.of(2026, 12, 20),
                    callbacks = callbacks,
                )
                SpatialTodoManagePanel(
                    todo = rowB,
                    busy = false,
                    todosState = todosState,
                    zone = ZoneOffset.UTC,
                    today = LocalDate.of(2026, 12, 20),
                    callbacks = callbacks,
                )
            }
        }

        // Open both editors; edit Task B's draft while Task A saves.
        rule.onAllNodesWithText("Edit")[0].performClick()
        rule.onAllNodesWithText("Edit")[0].performClick()
        rule.onAllNodesWithContentDescription("To-do title")[1].performTextReplacement("Task B draft")
        rule.onAllNodesWithContentDescription("Notes (optional)")[1].performTextReplacement("Keep B notes")

        // Task A save completes (global editSaveEpoch advances, but only task-a per-ID epoch bumps).
        rule.runOnIdle {
            todosState = todosState.copy(
                editSaveEpoch = 1L,
                editSaveEpochsByTodoId = mapOf("task-a" to 1L),
            )
        }

        // Task A closed (1 Edit button visible), while Task B stayed open with its draft intact.
        assertEquals(1, rule.onAllNodesWithText("Edit").fetchSemanticsNodes().size)
        rule.onNodeWithText("Task B draft").assertExists()
        rule.onNodeWithText("Keep B notes").assertExists()
    }

    @Test fun remoteInvalidationWhileEditorOpenPreservesDraftShowsRevalidationStatusAndBlocksStaleNotes() {
        row = Todo("task", title = "Pack", notes = "R1 notes", itemType = "task", updatedAt = "2026-12-28T01:00:00Z")
        var todosState by mutableStateOf(
            SpatialTodosWorkbenchState(
                detailByTodoId = mapOf("task" to SpatialTodoDetailEntry(loading = false, loadedRevision = "2026-12-28T01:00:00Z")),
            ),
        )
        val detailLoads = mutableListOf<Pair<String, Boolean>>()
        val callbacks = TodosDeepCallbacks(
            onLoadTodoDetail = { id, force -> detailLoads += id to force },
            onUpdateDetails = { id, title, notes ->
                assertEquals("task", id)
                edits += title to notes
            },
        )
        rule.setContent {
            SpatialTodoManagePanel(
                todo = row,
                busy = false,
                todosState = todosState,
                zone = ZoneOffset.UTC,
                today = LocalDate.of(2026, 12, 20),
                callbacks = callbacks,
            )
        }

        // Open already-hydrated editor and edit BOTH title and notes draft.
        rule.onNodeWithText("Edit").performClick()
        rule.onNodeWithContentDescription("To-do title").performTextReplacement("Pack carefully")
        rule.onNodeWithContentDescription("Notes (optional)").performTextReplacement("My unsaved draft")
        rule.runOnIdle { assertEquals(emptyList<Pair<String, Boolean>>(), detailLoads) }

        // Background parity advances to R2 and marks notes unknown while editor stays open.
        rule.runOnIdle {
            row = row.copy(notes = "", updatedAt = "2026-12-28T02:00:00Z")
            todosState = todosState.copy(
                detailNeededTodoIds = setOf("task"),
                detailByTodoId = mapOf("task" to SpatialTodoDetailEntry(loading = true)),
            )
        }
        // Revalidation triggers automatically, drafts stay visible, notes input is disabled during revalidation,
        // loading banner shows, and Save stays disabled even though title changed.
        rule.runOnIdle { assertEquals(listOf("task" to false), detailLoads) }
        rule.onNodeWithText("Pack carefully").assertExists()
        rule.onNodeWithText("My unsaved draft").assertExists()
        rule.onNodeWithContentDescription("Notes (optional)").assertIsNotEnabled()
        rule.onNodeWithText("Loading notes…").assertExists()
        rule.onNodeWithText("Save changes").assertIsNotEnabled()

        // If revalidation fails, Retry is surfaced while keeping drafts intact and notes input disabled.
        rule.runOnIdle {
            todosState = todosState.copy(
                detailByTodoId = mapOf("task" to SpatialTodoDetailEntry(loading = false, error = "Sync stale")),
            )
        }
        rule.onNodeWithContentDescription("Notes (optional)").assertIsNotEnabled()
        rule.onNodeWithText("Sync stale").assertExists()
        rule.onNodeWithText("Retry").performClick()
        rule.runOnIdle { assertEquals(listOf("task" to false, "task" to true), detailLoads) }

        // Once R2 detail loads, notes input re-enables, typed drafts are preserved, and Save submits both cleanly.
        rule.runOnIdle {
            row = row.copy(notes = "R2 server notes", updatedAt = "2026-12-28T02:00:00Z")
            todosState = todosState.copy(
                detailNeededTodoIds = emptySet(),
                detailByTodoId = mapOf("task" to SpatialTodoDetailEntry(loading = false, loadedRevision = "2026-12-28T02:00:00Z")),
            )
        }
        rule.onNodeWithContentDescription("Notes (optional)").assertIsEnabled()
        rule.onNodeWithText("Pack carefully").assertExists()
        rule.onNodeWithText("My unsaved draft").assertExists()
        rule.onNodeWithText("Save changes").assertIsEnabled().performClick()
        rule.runOnIdle { assertEquals(listOf("Pack carefully" to "My unsaved draft"), edits) }
    }
}
