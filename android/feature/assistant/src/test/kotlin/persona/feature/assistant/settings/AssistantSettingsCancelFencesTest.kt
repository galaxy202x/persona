package persona.feature.assistant.settings

import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.yield
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.AssistantSkills
import persona.core.contracts.api.AgentSkill
import persona.core.contracts.api.DirectionLeader
import persona.core.contracts.api.DirectionNotesResult
import persona.core.contracts.api.DefaultRepositoryProviders
import persona.core.contracts.api.MemoryEdit
import persona.core.contracts.api.MemoryFile
import persona.core.contracts.api.RepositoryBinding
import persona.core.contracts.api.RepositoryCatalog
import persona.core.contracts.api.RepositoryInput
import persona.core.contracts.api.RepositoryProvider
import persona.core.contracts.api.RepositoryRemoval
import persona.core.contracts.api.SavedPlace
import persona.core.contracts.api.TaskTrustKind

/**
 * Regression coverage for the assistant settings list read/write races: cancelled reads must settle their loading
 * flag, stale reads must not overwrite newer reads or fenced writes, fenced write failures clear the loading flag,
 * `runCatching` must not swallow cancellation, and optimistic deletes roll back when the write is cancelled.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class AssistantSettingsCancelFencesTest {

    private class Zone : TimezoneChoice {
        override val phoneZone = "Asia/Shanghai"
        override var followPhone = true
    }

    /** A list of read answers: each [enqueue]ed answer is consumed by the next read call, so overlapping reads can race. */
    private class ReadGate<T> {
        private val pending = ArrayDeque<CompletableDeferred<T>>()
        fun enqueue(): CompletableDeferred<T> = CompletableDeferred<T>().also { pending.addLast(it) }
        suspend fun awaitOr(fallback: () -> T): T {
            val deferred = pending.removeFirstOrNull() ?: return fallback()
            return deferred.await()
        }
    }

    private class GateApi : AssistantSettingsApi {
        var config = AssistantConfig(machineId = "server")
        var configGate: CompletableDeferred<AssistantConfig>? = null
        var configFailure: Throwable? = null

        override suspend fun config(): AssistantConfig {
            configGate?.await()
            configFailure?.let { throw it }
            return config
        }

        override suspend fun updateConfig(update: AssistantConfigUpdate): AssistantConfig = config

        var memoryFiles = listOf(memoryFile("m1.md"))
        val memoryGate = ReadGate<List<MemoryFile>>()
        var memoryFailure: Throwable? = null
        var editFailure: Throwable? = null
        var deleteMemoryFailure: Throwable? = null
        var editGate: CompletableDeferred<MemoryFile>? = null
        var deleteMemoryGate: CompletableDeferred<Unit>? = null

        override suspend fun memory(): List<MemoryFile> =
            memoryGate.awaitOr { memoryFiles }.also { memoryFailure?.let { e -> throw e } }

        override suspend fun editMemory(name: String, edit: MemoryEdit): MemoryFile {
            editGate?.await()
            editFailure?.let { throw it }
            return memoryFiles.first { it.name == name }
        }

        override suspend fun deleteMemory(name: String) {
            deleteMemoryGate?.await()
            deleteMemoryFailure?.let { throw it }
            memoryFiles = memoryFiles.filterNot { it.name == name }
        }

        var places = listOf(place("p1", "Home"))
        val placesGate = ReadGate<List<SavedPlace>>()
        var placesReadCount = 0
        var savePlaceFailure: Throwable? = null
        var deletePlaceFailure: Throwable? = null
        var savePlaceGate: CompletableDeferred<SavedPlace>? = null
        var deletePlaceGate: CompletableDeferred<Unit>? = null

        override suspend fun places(): List<SavedPlace> {
            placesReadCount++
            return placesGate.awaitOr { places }
        }

        override suspend fun savePlace(place: SavedPlace): SavedPlace {
            savePlaceGate?.await()
            savePlaceFailure?.let { throw it }
            return place
        }

        override suspend fun deletePlace(id: String) {
            deletePlaceGate?.await()
            deletePlaceFailure?.let { throw it }
            places = places.filterNot { it.id == id }
        }

        var skills = AssistantSkills("server", "Server", listOf(AgentSkill("lark", "Lark", "builtin")))
        val skillsGate = ReadGate<AssistantSkills>()
        override suspend fun skills(): AssistantSkills = skillsGate.awaitOr { skills }

        var trust = listOf(TaskTrustKind(key = "mac|/repo|edit", machine = "mac", cwd = "/repo", readonly = false))
        val trustGate = ReadGate<List<TaskTrustKind>>()
        var revokeFailure: Throwable? = null
        var revokeGate: CompletableDeferred<Unit>? = null

        override suspend fun taskTrust(): List<TaskTrustKind> = trustGate.awaitOr { trust }

        override suspend fun revokeTaskTrust(key: String) {
            revokeGate?.await()
            revokeFailure?.let { throw it }
            trust = trust.filterNot { it.key == key }
        }

        var leaders = listOf(DirectionLeader(id = "d1", name = "One", ended = false))
        val leadersGate = ReadGate<List<DirectionLeader>>()
        var notesFailure: Throwable? = null
        var notesGate: CompletableDeferred<DirectionNotesResult>? = null

        override suspend fun leaders(): List<DirectionLeader> = leadersGate.awaitOr { leaders }

        override suspend fun updateDirectionNotes(
            id: String,
            notes: String,
            notesAt: String?,
        ): DirectionNotesResult {
            notesGate?.await()
            notesFailure?.let { throw it }
            return DirectionNotesResult(notes = notes, notesAt = "2026-12-28T00:00:00Z")
        }

        var repos = listOf(repo("r1"))
        val reposGate = ReadGate<RepositoryCatalog>()
        var repositoriesReadCount = 0
        var providersGate: CompletableDeferred<List<RepositoryProvider>>? = null
        var providersFailure: Throwable? = null
        var createFailure: Throwable? = null
        var updateFailure: Throwable? = null
        var deleteRepoFailure: Throwable? = null
        var restoreFailure: Throwable? = null
        var createGate: CompletableDeferred<RepositoryBinding>? = null
        var deleteRepoGate: CompletableDeferred<RepositoryRemoval>? = null
        var restoreGate: CompletableDeferred<RepositoryBinding>? = null

        override suspend fun repositories(): RepositoryCatalog {
            repositoriesReadCount++
            return reposGate.awaitOr { RepositoryCatalog(manager = "assistant", repositories = repos) }
        }

        override suspend fun repositoryProviders(): List<RepositoryProvider> {
            providersGate?.await()
            providersFailure?.let { throw it }
            return DefaultRepositoryProviders
        }

        override suspend fun createRepository(input: RepositoryInput): RepositoryBinding {
            createGate?.await()
            createFailure?.let { throw it }
            return repo("r-new").copy(name = input.name)
        }

        override suspend fun updateRepository(id: String, input: RepositoryInput): RepositoryBinding {
            updateFailure?.let { throw it }
            return repo(id).copy(name = input.name)
        }

        override suspend fun deleteRepository(id: String): RepositoryRemoval {
            deleteRepoGate?.await()
            deleteRepoFailure?.let { throw it }
            return RepositoryRemoval(manager = "assistant", receipt = "rcpt-$id")
        }

        override suspend fun restoreRepository(id: String, receipt: String): RepositoryBinding {
            restoreGate?.await()
            restoreFailure?.let { throw it }
            return repo(id)
        }
    }

    private suspend fun waitUntil(predicate: () -> Boolean) {
        while (!predicate()) yield()
    }

    /** Runs a read in a child job, cancels it, and asserts its loading flag settles to false. */
    private suspend fun cancelReadAndCheck(
        api: GateApi,
        start: suspend AssistantSettingsState.() -> Unit,
        isLoading: (AssistantSettingsUiState) -> Boolean,
    ) = coroutineScope {
        val state = AssistantSettingsState(api, Zone())
        val job = async { state.start() }
        waitUntil { isLoading(state.state.value) }
        job.cancel()
        val error = runCatching { job.await() }.exceptionOrNull()
        assertTrue("expected cancellation to propagate", error is CancellationException)
        assertFalse("loading must clear after cancellation", isLoading(state.state.value))
    }

    @Test fun cancellationClearsLoadingForEveryList() = runTest {
        cancelReadAndCheck(GateApi().also { it.memoryGate.enqueue() }, { loadMemory() }) { it.memory.loading }
        cancelReadAndCheck(GateApi().also { it.skillsGate.enqueue() }, { loadSkills() }) { it.skills.loading }
        cancelReadAndCheck(GateApi().also { it.placesGate.enqueue() }, { loadPlaces() }) { it.places.loading }
        cancelReadAndCheck(GateApi().also { it.trustGate.enqueue() }, { loadTaskTrust() }) { it.taskTrust.loading }
        cancelReadAndCheck(GateApi().also { it.leadersGate.enqueue() }, { loadLeaders() }) { it.directionNotes.loading }
        cancelReadAndCheck(GateApi().also { it.reposGate.enqueue() }, { loadRepositories() }) { it.repositories.loading }
    }

    // ------------------------------------------------------------------ stale reads do not win

    @Test fun olderMemoryReadDoesNotOverwriteNewerRead() = runTest {
        val api = GateApi()
        val first = api.memoryGate.enqueue()
        val second = api.memoryGate.enqueue()
        val state = AssistantSettingsState(api, Zone())
        val older = async { state.loadMemory() }
        val newer = async { state.loadMemory() }
        waitUntil { state.state.value.memory.loading }
        second.complete(listOf(memoryFile("new.md")))
        newer.join()
        assertEquals(listOf("new.md"), state.state.value.memory.entries?.map { it.file.name })
        first.complete(listOf(memoryFile("old.md")))
        older.join()
        assertEquals(listOf("new.md"), state.state.value.memory.entries?.map { it.file.name })
        assertFalse(state.state.value.memory.loading)
    }

    @Test fun olderSkillsReadDoesNotOverwriteNewerRead() = runTest {
        val api = GateApi()
        val first = api.skillsGate.enqueue()
        val second = api.skillsGate.enqueue()
        val state = AssistantSettingsState(api, Zone())
        val older = async { state.loadSkills() }
        val newer = async { state.loadSkills() }
        waitUntil { state.state.value.skills.loading }
        second.complete(AssistantSkills("server", skills = listOf(AgentSkill("new", "New", "builtin"))))
        newer.join()
        assertEquals(listOf("new"), state.state.value.skills.list?.skills?.map { it.name })
        first.complete(AssistantSkills("server", skills = listOf(AgentSkill("old", "Old", "builtin"))))
        older.join()
        assertEquals(listOf("new"), state.state.value.skills.list?.skills?.map { it.name })
        assertFalse(state.state.value.skills.loading)
    }

    @Test fun olderPlacesReadDoesNotOverwriteNewerRead() = runTest {
        val api = GateApi()
        val first = api.placesGate.enqueue()
        val second = api.placesGate.enqueue()
        val state = AssistantSettingsState(api, Zone())
        val older = async { state.loadPlaces() }
        val newer = async { state.loadPlaces() }
        waitUntil { state.state.value.places.loading }
        second.complete(listOf(place("p2", "New")))
        newer.join()
        assertEquals(listOf("New"), state.state.value.places.entries?.map { it.name })
        first.complete(listOf(place("p1", "Old")))
        older.join()
        assertEquals(listOf("New"), state.state.value.places.entries?.map { it.name })
        assertFalse(state.state.value.places.loading)
    }

    @Test fun olderTaskTrustReadDoesNotOverwriteNewerRead() = runTest {
        val api = GateApi()
        val first = api.trustGate.enqueue()
        val second = api.trustGate.enqueue()
        val state = AssistantSettingsState(api, Zone())
        val older = async { state.loadTaskTrust() }
        val newer = async { state.loadTaskTrust() }
        waitUntil { state.state.value.taskTrust.loading }
        second.complete(listOf(TaskTrustKind(key = "new")))
        newer.join()
        assertEquals(listOf("new"), state.state.value.taskTrust.kinds?.map { it.key })
        first.complete(listOf(TaskTrustKind(key = "old")))
        older.join()
        assertEquals(listOf("new"), state.state.value.taskTrust.kinds?.map { it.key })
        assertFalse(state.state.value.taskTrust.loading)
    }

    @Test fun olderLeadersReadDoesNotOverwriteNewerRead() = runTest {
        val api = GateApi()
        val first = api.leadersGate.enqueue()
        val second = api.leadersGate.enqueue()
        val state = AssistantSettingsState(api, Zone())
        val older = async { state.loadLeaders() }
        val newer = async { state.loadLeaders() }
        waitUntil { state.state.value.directionNotes.loading }
        second.complete(listOf(DirectionLeader(id = "new", name = "New")))
        newer.join()
        assertEquals(listOf("new"), state.state.value.directionNotes.leaders?.map { it.id })
        first.complete(listOf(DirectionLeader(id = "old", name = "Old")))
        older.join()
        assertEquals(listOf("new"), state.state.value.directionNotes.leaders?.map { it.id })
        assertFalse(state.state.value.directionNotes.loading)
    }

    @Test fun olderRepositoriesReadDoesNotOverwriteNewerRead() = runTest {
        val api = GateApi()
        val first = api.reposGate.enqueue()
        val second = api.reposGate.enqueue()
        val state = AssistantSettingsState(api, Zone())
        val older = async { state.loadRepositories() }
        val newer = async { state.loadRepositories() }
        waitUntil { state.state.value.repositories.loading }
        second.complete(RepositoryCatalog(repositories = listOf(repo("r-new"))))
        newer.join()
        assertEquals(listOf("r-new"), state.state.value.repositories.catalog?.repositories?.map { it.id })
        first.complete(RepositoryCatalog(repositories = listOf(repo("r-old"))))
        older.join()
        assertEquals(listOf("r-new"), state.state.value.repositories.catalog?.repositories?.map { it.id })
        assertFalse(state.state.value.repositories.loading)
    }

    // ------------------------------------------------------------------ failed writes settle the fenced read

    @Test fun failedSaveMemoryClearsFencedLoading() = runTest {
        val api = GateApi().apply { editFailure = RuntimeException("edit failed") }
        val state = AssistantSettingsState(api, Zone())
        state.loadMemory()
        val stale = api.memoryGate.enqueue()
        val read = async { state.loadMemory() }
        waitUntil { state.state.value.memory.loading }

        assertFalse(state.saveMemory("m1.md", MemoryEdit(revision = "r1", title = "T", body = "B")))
        assertFalse(state.state.value.memory.loading)
        assertTrue(state.state.value.notice?.error == true)

        stale.complete(listOf(memoryFile("stale.md")))
        read.join()
        assertFalse(state.state.value.memory.loading)
        assertEquals(listOf("m1.md"), state.state.value.memory.entries?.map { it.file.name })
    }

    @Test fun failedDeleteMemoryClearsFencedLoading() = runTest {
        val api = GateApi().apply { deleteMemoryFailure = RuntimeException("delete failed") }
        val state = AssistantSettingsState(api, Zone())
        state.loadMemory()
        val stale = api.memoryGate.enqueue()
        val read = async { state.loadMemory() }
        waitUntil { state.state.value.memory.loading }

        assertFalse(state.deleteMemory("m1.md"))
        assertFalse(state.state.value.memory.loading)

        stale.complete(listOf(memoryFile("stale.md")))
        read.join()
        assertFalse(state.state.value.memory.loading)
        assertEquals(listOf("m1.md"), state.state.value.memory.entries?.map { it.file.name })
    }

    @Test fun failedSavePlaceClearsFencedLoading() = runTest {
        val api = GateApi().apply { savePlaceFailure = RuntimeException("save failed") }
        val state = AssistantSettingsState(api, Zone())
        state.loadPlaces()
        // The initial list is already loaded; this is a refresh in flight, not the first read.
        assertEquals(listOf("p1"), state.state.value.places.entries?.map { it.id })
        val stale = api.placesGate.enqueue()
        val read = async { state.loadPlaces() }
        waitUntil { state.state.value.places.loading }

        assertNull(state.savePlace(place("p2", "New")))
        assertFalse(state.state.value.places.loading)
        assertTrue(state.state.value.notice?.error == true)
        // An existing list is kept, so the failed write must not trigger another reload.
        assertEquals(2, api.placesReadCount)

        stale.complete(listOf(place("stale", "Stale")))
        read.join()
        assertFalse(state.state.value.places.loading)
        assertEquals(listOf("p1"), state.state.value.places.entries?.map { it.id })
        assertEquals(2, api.placesReadCount)
    }

    @Test fun savePlaceReconcilesInterruptedInitialLoadOnSuccess() = runTest {
        val api = GateApi()
        val initial = api.placesGate.enqueue()
        val state = AssistantSettingsState(api, Zone())
        val read = async { state.loadPlaces() }
        waitUntil { state.state.value.places.loading }
        assertNull(state.state.value.places.entries)

        // The hub already stores p1; the save creates p2, and the reconcile reload must bring both back.
        api.places = listOf(place("p1", "Home"), place("p2", "New"))
        assertNotNull(state.savePlace(place("p2", "New")))
        assertFalse(state.state.value.places.loading)
        assertEquals(listOf("p1", "p2"), state.state.value.places.entries?.map { it.id })
        assertEquals(2, api.placesReadCount)

        initial.complete(listOf(place("stale", "Stale")))
        read.join()
        assertFalse(state.state.value.places.loading)
        assertEquals(listOf("p1", "p2"), state.state.value.places.entries?.map { it.id })
        assertEquals(2, api.placesReadCount)
    }

    @Test fun savePlaceReconcilesInterruptedInitialLoadOnFailureAndKeepsNotice() = runTest {
        val api = GateApi().apply { savePlaceFailure = RuntimeException("save failed") }
        val initial = api.placesGate.enqueue()
        val state = AssistantSettingsState(api, Zone())
        val read = async { state.loadPlaces() }
        waitUntil { state.state.value.places.loading }
        assertNull(state.state.value.places.entries)

        assertNull(state.savePlace(place("p2", "New")))
        assertFalse(state.state.value.places.loading)
        assertTrue(state.state.value.notice?.error == true)
        // The interrupted first read is fenced, so the reconcile reload restores the full server list.
        assertEquals(listOf("p1"), state.state.value.places.entries?.map { it.id })
        assertEquals(2, api.placesReadCount)

        initial.complete(listOf(place("stale", "Stale")))
        read.join()
        assertFalse(state.state.value.places.loading)
        assertEquals(listOf("p1"), state.state.value.places.entries?.map { it.id })
        assertTrue(state.state.value.notice?.error == true)
        assertEquals(2, api.placesReadCount)
    }

    @Test fun secondSuccessfulSavePlaceReconcilesTheFencedReconcileLoad() = runTest {
        val api = GateApi()
        val initial = api.placesGate.enqueue()
        val reconcile = api.placesGate.enqueue()
        val state = AssistantSettingsState(api, Zone())
        val initialRead = async { state.loadPlaces() }
        waitUntil { state.state.value.places.loading }
        assertNull(state.state.value.places.entries)

        // The first save fences the initial read; its reconcile load is still in flight when the second save lands.
        val firstSave = async { state.savePlace(place("p2", "New")) }
        waitUntil { api.placesReadCount == 2 }
        assertTrue(state.state.value.places.loading)

        // The hub stores the original row plus both newly created rows; the second save fences the first reconcile.
        api.places = listOf(place("p1", "Home"), place("p2", "New"), place("p3", "Third"))
        assertNotNull(state.savePlace(place("p3", "Third")))
        assertEquals(listOf("p1", "p2", "p3"), state.state.value.places.entries?.map { it.id })
        assertEquals(3, api.placesReadCount)

        reconcile.complete(listOf(place("stale-reconcile", "Stale")))
        firstSave.join()
        initial.complete(listOf(place("stale-initial", "Stale")))
        initialRead.join()
        assertFalse(state.state.value.places.loading)
        assertEquals(listOf("p1", "p2", "p3"), state.state.value.places.entries?.map { it.id })
        assertEquals(3, api.placesReadCount)
    }

    @Test fun failedSecondSavePlaceStillReconcilesTheFencedReconcileLoadAndKeepsNotice() = runTest {
        val api = GateApi()
        val initial = api.placesGate.enqueue()
        val reconcile = api.placesGate.enqueue()
        val state = AssistantSettingsState(api, Zone())
        val initialRead = async { state.loadPlaces() }
        waitUntil { state.state.value.places.loading }
        assertNull(state.state.value.places.entries)

        val firstSave = async { state.savePlace(place("p2", "New")) }
        waitUntil { api.placesReadCount == 2 }
        assertTrue(state.state.value.places.loading)

        // The second save fails and fences the first reconcile; the hub still stores the first saved row.
        api.savePlaceFailure = RuntimeException("save failed again")
        api.places = listOf(place("p1", "Home"), place("p2", "New"))
        assertNull(state.savePlace(place("p3", "Third")))
        assertTrue(state.state.value.notice?.error == true)
        assertEquals(listOf("p1", "p2"), state.state.value.places.entries?.map { it.id })
        assertEquals(3, api.placesReadCount)

        reconcile.complete(listOf(place("stale-reconcile", "Stale")))
        firstSave.join()
        initial.complete(listOf(place("stale-initial", "Stale")))
        initialRead.join()
        assertFalse(state.state.value.places.loading)
        assertEquals(listOf("p1", "p2"), state.state.value.places.entries?.map { it.id })
        assertTrue(state.state.value.notice?.error == true)
        assertEquals(3, api.placesReadCount)
    }

    @Test fun failedDeletePlaceRestoresAndReloads() = runTest {
        val api = GateApi().apply { deletePlaceFailure = RuntimeException("delete failed") }
        val state = AssistantSettingsState(api, Zone())
        state.loadPlaces()
        val stale = api.placesGate.enqueue()
        val read = async { state.loadPlaces() }
        waitUntil { state.state.value.places.loading }

        assertFalse(state.deletePlace(place("p1", "Home")))
        // The failure path reloads, which consumes no queued gate and settles immediately.
        assertFalse(state.state.value.places.loading)

        stale.complete(listOf(place("stale", "Stale")))
        read.join()
        assertFalse(state.state.value.places.loading)
        assertEquals(listOf("p1"), state.state.value.places.entries?.map { it.id })
    }

    @Test fun failedRevokeTaskTrustRestoresAndReloads() = runTest {
        val api = GateApi().apply { revokeFailure = RuntimeException("revoke failed") }
        val state = AssistantSettingsState(api, Zone())
        state.loadTaskTrust()
        val stale = api.trustGate.enqueue()
        val read = async { state.loadTaskTrust() }
        waitUntil { state.state.value.taskTrust.loading }

        assertFalse(state.revokeTaskTrust(TaskTrustKind(key = "mac|/repo|edit")))
        assertFalse(state.state.value.taskTrust.loading)

        stale.complete(listOf(TaskTrustKind(key = "stale")))
        read.join()
        assertFalse(state.state.value.taskTrust.loading)
        assertEquals(listOf("mac|/repo|edit"), state.state.value.taskTrust.kinds?.map { it.key })
    }

    @Test fun failedSaveDirectionNotesClearsFencedLoading() = runTest {
        val api = GateApi().apply { notesFailure = RuntimeException("notes failed") }
        val state = AssistantSettingsState(api, Zone())
        state.loadLeaders()
        val stale = api.leadersGate.enqueue()
        val read = async { state.loadLeaders() }
        waitUntil { state.state.value.directionNotes.loading }

        assertNull(state.saveDirectionNotes("d1", "keep it short", expectedNotesAt = "t"))
        assertFalse(state.state.value.directionNotes.loading)
        assertTrue(state.state.value.notice?.error == true)

        stale.complete(listOf(DirectionLeader(id = "stale")))
        read.join()
        assertFalse(state.state.value.directionNotes.loading)
        assertEquals(listOf("d1"), state.state.value.directionNotes.leaders?.map { it.id })
    }

    @Test fun failedSaveRepositoryClearsFencedLoading() = runTest {
        val api = GateApi().apply { createFailure = RuntimeException("create failed") }
        val state = AssistantSettingsState(api, Zone())
        state.loadRepositories()
        // The initial catalog is already loaded; this is a refresh in flight, not the first read.
        assertEquals(listOf("r1"), state.state.value.repositories.catalog?.repositories?.map { it.id })
        val stale = api.reposGate.enqueue()
        val read = async { state.loadRepositories() }
        waitUntil { state.state.value.repositories.loading }

        assertNull(state.saveRepository(null, validRepoInput()))
        assertFalse(state.state.value.repositories.loading)
        assertTrue(state.state.value.notice?.error == true)
        // An existing catalog is kept, so the failed write must not trigger another reload.
        assertEquals(2, api.repositoriesReadCount)

        stale.complete(RepositoryCatalog(repositories = listOf(repo("stale"))))
        read.join()
        assertFalse(state.state.value.repositories.loading)
        assertEquals(listOf("r1"), state.state.value.repositories.catalog?.repositories?.map { it.id })
        assertEquals(2, api.repositoriesReadCount)
    }

    @Test fun saveRepositoryReconcilesInterruptedInitialLoadOnFailureAndKeepsNotice() = runTest {
        val api = GateApi().apply { createFailure = RuntimeException("create failed") }
        val initial = api.reposGate.enqueue()
        val state = AssistantSettingsState(api, Zone())
        val read = async { state.loadRepositories() }
        waitUntil { state.state.value.repositories.loading }
        assertNull(state.state.value.repositories.catalog)

        assertNull(state.saveRepository(null, validRepoInput()))
        assertFalse(state.state.value.repositories.loading)
        assertTrue(state.state.value.notice?.error == true)
        // The interrupted first read is fenced, so the reconcile reload restores the full catalog.
        assertEquals(listOf("r1"), state.state.value.repositories.catalog?.repositories?.map { it.id })
        assertEquals(2, api.repositoriesReadCount)

        initial.complete(RepositoryCatalog(repositories = listOf(repo("stale"))))
        read.join()
        assertFalse(state.state.value.repositories.loading)
        assertEquals(listOf("r1"), state.state.value.repositories.catalog?.repositories?.map { it.id })
        assertTrue(state.state.value.notice?.error == true)
        assertEquals(2, api.repositoriesReadCount)
    }

    @Test fun failedSecondSaveRepositoryStillReconcilesTheFencedReconcileLoadAndKeepsNotice() = runTest {
        val api = GateApi()
        val initial = api.reposGate.enqueue()
        val reconcile = api.reposGate.enqueue()
        val state = AssistantSettingsState(api, Zone())
        val initialRead = async { state.loadRepositories() }
        waitUntil { state.state.value.repositories.loading }
        assertNull(state.state.value.repositories.catalog)

        val firstSave = async { state.saveRepository(null, validRepoInput()) }
        waitUntil { api.repositoriesReadCount == 2 }
        assertTrue(state.state.value.repositories.loading)

        // The second save fails and fences the first reconcile; the hub still stores the first saved repository.
        api.createFailure = RuntimeException("create failed again")
        api.repos = listOf(repo("r1"), repo("r-new"))
        assertNull(state.saveRepository(null, validRepoInput()))
        assertTrue(state.state.value.notice?.error == true)
        assertEquals(listOf("r1", "r-new"), state.state.value.repositories.catalog?.repositories?.map { it.id })
        assertEquals(3, api.repositoriesReadCount)

        reconcile.complete(RepositoryCatalog(repositories = listOf(repo("stale-reconcile"))))
        firstSave.join()
        initial.complete(RepositoryCatalog(repositories = listOf(repo("stale-initial"))))
        initialRead.join()
        assertFalse(state.state.value.repositories.loading)
        assertEquals(listOf("r1", "r-new"), state.state.value.repositories.catalog?.repositories?.map { it.id })
        assertTrue(state.state.value.notice?.error == true)
        assertEquals(3, api.repositoriesReadCount)
    }

    @Test fun failedDeleteRepositoryRestoresAndReloads() = runTest {
        val api = GateApi().apply { deleteRepoFailure = RuntimeException("delete failed") }
        val state = AssistantSettingsState(api, Zone())
        state.loadRepositories()
        val stale = api.reposGate.enqueue()
        val read = async { state.loadRepositories() }
        waitUntil { state.state.value.repositories.loading }

        assertFalse(state.deleteRepository(repo("r1")))
        assertFalse(state.state.value.repositories.loading)

        stale.complete(RepositoryCatalog(repositories = listOf(repo("stale"))))
        read.join()
        assertFalse(state.state.value.repositories.loading)
        assertEquals(listOf("r1"), state.state.value.repositories.catalog?.repositories?.map { it.id })
    }

    @Test fun failedUndoDeleteRepositoryClearsFencedLoading() = runTest {
        val api = GateApi().apply { restoreFailure = RuntimeException("restore failed") }
        val state = AssistantSettingsState(api, Zone())
        state.loadRepositories()
        assertTrue(state.deleteRepository(repo("r1")))

        val stale = api.reposGate.enqueue()
        val read = async { state.loadRepositories() }
        waitUntil { state.state.value.repositories.loading }

        assertFalse(state.undoDeleteRepository())
        assertFalse(state.state.value.repositories.loading)

        stale.complete(RepositoryCatalog(repositories = listOf(repo("stale"))))
        read.join()
        assertFalse(state.state.value.repositories.loading)
        // The undo is still pending after a failed restore, and the catalog keeps r1.
        assertEquals(listOf("r1"), state.state.value.repositories.catalog?.repositories?.map { it.id })
        assertNotNull(state.state.value.repositories.undo)
    }

    // ------------------------------------------------------------------ runCatching must propagate cancellation

    @Test fun loadLeadersPropagatesConfigCancellation() = runTest {
        val api = GateApi().apply { configFailure = CancellationException("config cancelled") }
        val state = AssistantSettingsState(api, Zone())
        val job = async { state.loadLeaders() }
        val error = runCatching { job.await() }.exceptionOrNull()
        assertTrue("CancellationException must propagate from config()", error is CancellationException)
        assertFalse(state.state.value.directionNotes.loading)
    }

    @Test fun loadRepositoriesPropagatesProvidersCancellation() = runTest {
        val api = GateApi().apply { providersFailure = CancellationException("providers cancelled") }
        val state = AssistantSettingsState(api, Zone())
        val job = async { state.loadRepositories() }
        val error = runCatching { job.await() }.exceptionOrNull()
        assertTrue("CancellationException must propagate from repositoryProviders()", error is CancellationException)
        assertFalse(state.state.value.repositories.loading)
    }

    // ------------------------------------------------------------------ optimistic deletes roll back on cancel

    @Test fun deletePlaceRestoresRowWhenCancelled() = runTest {
        val api = GateApi()
        api.deletePlaceGate = CompletableDeferred()
        val state = AssistantSettingsState(api, Zone())
        state.loadPlaces()

        val job = async { state.deletePlace(place("p1", "Home")) }
        waitUntil { state.state.value.places.entries?.none { it.id == "p1" } == true && state.state.value.busy }
        job.cancel()
        val error = runCatching { job.await() }.exceptionOrNull()
        assertTrue(error is CancellationException)
        assertEquals(listOf("p1"), state.state.value.places.entries?.map { it.id })
        assertFalse(state.state.value.busy)
    }

    @Test fun revokeTaskTrustRestoresRowWhenCancelled() = runTest {
        val api = GateApi()
        api.revokeGate = CompletableDeferred()
        val state = AssistantSettingsState(api, Zone())
        state.loadTaskTrust()
        val kind = TaskTrustKind(key = "mac|/repo|edit")

        val job = async { state.revokeTaskTrust(kind) }
        waitUntil { state.state.value.taskTrust.kinds?.none { it.key == kind.key } == true && state.state.value.busy }
        job.cancel()
        val error = runCatching { job.await() }.exceptionOrNull()
        assertTrue(error is CancellationException)
        assertEquals(listOf(kind.key), state.state.value.taskTrust.kinds?.map { it.key })
        assertFalse(state.state.value.busy)
    }

    @Test fun deleteRepositoryRestoresCatalogWhenCancelled() = runTest {
        val api = GateApi()
        api.deleteRepoGate = CompletableDeferred()
        val state = AssistantSettingsState(api, Zone())
        state.loadRepositories()

        val job = async { state.deleteRepository(repo("r1")) }
        waitUntil { state.state.value.repositories.catalog?.repositories?.none { it.id == "r1" } == true && state.state.value.busy }
        job.cancel()
        val error = runCatching { job.await() }.exceptionOrNull()
        assertTrue(error is CancellationException)
        assertEquals(listOf("r1"), state.state.value.repositories.catalog?.repositories?.map { it.id })
        assertFalse(state.state.value.busy)
    }

    // ------------------------------------------------------------------ busy no-op must not advance fences

    @Test fun busyWriteDoesNotAdvanceAnyGeneration() = runTest {
        val api = GateApi()
        api.deletePlaceGate = CompletableDeferred()
        val state = AssistantSettingsState(api, Zone())
        state.loadPlaces()

        val active = async { state.deletePlace(place("p1", "Home")) }
        waitUntil { state.state.value.busy }
        val names = listOf(
            "memoryGeneration",
            "skillsGeneration",
            "placesGeneration",
            "taskTrustGeneration",
            "directionNotesGeneration",
            "repositoriesGeneration",
        )
        val before = names.associateWith { generation(state, it) }

        assertFalse(state.saveMemory("m1.md", MemoryEdit(revision = "r1")))
        assertFalse(state.deleteMemory("m1.md"))
        assertNull(state.savePlace(place("p9", "Busy")))
        assertFalse(state.deletePlace(place("p1", "Home")))
        assertFalse(state.revokeTaskTrust(TaskTrustKind(key = "mac|/repo|edit")))
        assertNull(state.saveDirectionNotes("d1", "n", expectedNotesAt = "t"))
        assertNull(state.saveRepository(null, validRepoInput()))
        assertFalse(state.deleteRepository(repo("r1")))
        assertFalse(state.undoDeleteRepository())

        names.forEach { name ->
            assertEquals("busy no-op advanced $name", before[name], generation(state, name))
        }

        api.deletePlaceGate?.complete(Unit)
        active.join()
    }

    private fun generation(state: AssistantSettingsState, name: String): Int {
        val field = AssistantSettingsState::class.java.getDeclaredField(name)
        field.isAccessible = true
        return field.getInt(state)
    }
}

private fun memoryFile(name: String) = MemoryFile(
    name = name,
    content = "---\nname: $name\n---\n\nBody for $name.",
    updatedAt = "2026-12-28T00:00:00Z",
)

private fun place(id: String, name: String) =
    SavedPlace(id = id, name = name, address = "1 Main St", latitude = 31.2, longitude = 121.4, radiusMeters = 150)

private fun repo(id: String) = RepositoryBinding(
    id = id,
    provider = "github",
    instanceUrl = "https://github.com",
    path = "acme/$id",
    canonicalUrl = "https://github.com/acme/$id",
    name = "Repo $id",
    taskWorkflow = "isolated",
)

private fun validRepoInput() = RepositoryInput(
    url = "https://github.com/acme/new",
    name = "New Repo",
    purpose = "Core",
    taskWorkflow = "isolated",
)
