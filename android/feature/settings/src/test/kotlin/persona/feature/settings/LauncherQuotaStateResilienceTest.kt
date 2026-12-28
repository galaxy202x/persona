package persona.feature.settings

import persona.core.designsystem.R as DesignSystemR
import android.content.Context
import android.content.res.Resources
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.yield
import kotlinx.serialization.json.JsonElement
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Machine
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.ClaudeSetting
import persona.core.contracts.api.HerdrState
import persona.core.contracts.api.LauncherQuota
import persona.core.contracts.api.LauncherQuotaAnswer
import persona.core.contracts.api.MachineManagement
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import java.io.IOException
import java.net.SocketTimeoutException

private class GatedMachines : MachineManagement {
    val calls = mutableListOf<String>()
    val gates = mutableMapOf<Int, CompletableDeferred<Unit>>()
    val failuresByCall = mutableMapOf<Int, Exception>()
    var gate: CompletableDeferred<Unit>? = null
    var failure: Exception? = null
    var failOnCall: Int? = null

    override suspend fun launcherQuota(machineId: String, name: String, refresh: Boolean): LauncherQuotaAnswer {
        calls += "$machineId $name $refresh"
        val index = calls.size
        failOnCall?.let { limit ->
            if (index >= limit) throw AssertionError("unexpected launcherQuota call #$index")
        }
        (gates[index] ?: gate)?.await()
        (failuresByCall[index] ?: failure)?.let { throw it }
        return LauncherQuotaAnswer(machine = machineId, quota = LauncherQuota("g", note = "call-$index"))
    }

    override suspend fun launchers(machineId: String) = emptyList<AgentLauncher>()
    override suspend fun reconnect(machineId: String) = Unit
    override suspend fun deploy(machineId: String) = Unit
    override suspend fun herdr(machineId: String): HerdrState = error("unused")
    override suspend fun startHerdr(machineId: String): HerdrState = error("unused")
    override suspend fun setEngine(machineId: String, engine: String) = Machine(machineId)
    override suspend fun claudeSettings(machineId: String) = emptyList<ClaudeSetting>()
    override suspend fun setClaudeSetting(machineId: String, key: String, value: JsonElement) = emptyList<ClaudeSetting>()
    override suspend fun codexSettings(machineId: String) = emptyList<ClaudeSetting>()
    override suspend fun setCodexSetting(machineId: String, key: String, value: JsonElement) = emptyList<ClaudeSetting>()
}

// Robolectric: the words come from the app's resources, in Simplified Chinese (robolectric.properties).
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class LauncherQuotaStateResilienceTest {
    private val res: Resources get() = ApplicationProvider.getApplicationContext<Context>().resources
    private val unreachable get() = res.getString(DesignSystemR.string.designsystem_reason_unreachable)
    private val failedRetry get() = res.getString(DesignSystemR.string.designsystem_feedback_failed_retry)

    private fun quotaFailed(reason: String) = res.getString(R.string.settings_src_quota_read_failed, reason)

    private fun assertHasReason(message: String?, reason: String) {
        assertNotNull("message must be present", message)
        assertTrue("message '$message' must contain reason '$reason'", message!!.contains(reason))
    }

    private fun transportFailure(): HubFailure = HubFailure.from(IOException("connection reset")).also {
        assertEquals(HubError.Transport, it.kind)
    }

    private fun timeoutFailure(): HubFailure = HubFailure.from(SocketTimeoutException("read timed out")).also {
        assertEquals(HubError.Timeout, it.kind)
    }

    private suspend fun CoroutineScope.assertReturnsWhileInFlight(name: String, block: suspend () -> Unit) {
        var returned = false
        val job = launch(start = CoroutineStart.UNDISPATCHED) {
            block()
            returned = true
        }
        try {
            assertTrue("$name must return before the in-flight request is released", job.isCompleted)
            assertFalse("$name must not be cancelled", job.isCancelled)
            assertTrue("$name must return normally", returned)
        } finally {
            job.cancelAndJoin()
        }
    }

    @Test fun loadCancellationClearsLoadingAndAllowsRetry() = runBlocking {
        val api = GatedMachines()
        val model = LauncherQuotaModel(api, "machine-1", "launcher-a")
        api.gate = CompletableDeferred()
        var observed: Throwable? = null
        val job = launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                model.load()
            } catch (error: CancellationException) {
                observed = error
                throw error
            }
        }
        assertTrue(model.state.value.loading)
        job.cancelAndJoin()
        assertTrue(observed is CancellationException)
        assertFalse(model.state.value.loading)
        assertNull(model.state.value.answer)
        assertNull(model.state.value.failed)

        api.gate = null
        model.load()
        assertEquals("call-2", model.state.value.answer?.quota?.note)
        assertFalse(model.state.value.loading)
    }

    @Test fun refreshDuringReadCoalescesAndStaysLoadingUntilFollowUpReturns() = runBlocking {
        val api = GatedMachines()
        val model = LauncherQuotaModel(api, "machine-1", "launcher-a")
        val firstGate = CompletableDeferred<Unit>()
        val secondGate = CompletableDeferred<Unit>()
        val thirdGate = CompletableDeferred<Unit>()
        api.gates[1] = firstGate
        api.gates[2] = secondGate
        api.gates[3] = thirdGate
        api.failOnCall = 4
        api.failuresByCall[1] = transportFailure()
        val first = launch(start = CoroutineStart.UNDISPATCHED) { model.load() }
        assertTrue(model.state.value.loading)
        assertReturnsWhileInFlight("first queued quota refresh") { model.load(refresh = true) }
        assertReturnsWhileInFlight("second queued quota refresh") { model.load(refresh = true) }
        assertEquals(1, api.calls.size)
        assertTrue(model.state.value.loading)

        firstGate.complete(Unit)
        yield()
        assertEquals(2, api.calls.size)
        assertEquals("machine-1 launcher-a true", api.calls[1])
        assertTrue(model.state.value.loading)
        assertNotNull(model.state.value.failed)
        assertReturnsWhileInFlight("quota refresh while follow-up is in flight") { model.load(refresh = true) }
        assertEquals(2, api.calls.size)
        assertTrue(model.state.value.loading)

        secondGate.complete(Unit)
        yield()
        assertEquals(3, api.calls.size)
        assertEquals("machine-1 launcher-a true", api.calls[2])
        assertTrue(model.state.value.loading)

        thirdGate.complete(Unit)
        first.join()
        assertEquals(
            listOf("machine-1 launcher-a false", "machine-1 launcher-a true", "machine-1 launcher-a true"),
            api.calls,
        )
        assertEquals("call-3", model.state.value.answer?.quota?.note)
        assertNull(model.state.value.failed)
        assertFalse(model.state.value.loading)
    }

    @Test fun refreshCancellationKeepsLastAnswerAndClearsLoading() = runBlocking {
        val api = GatedMachines()
        val model = LauncherQuotaModel(api, "machine-1", "launcher-a")
        model.load()
        assertEquals("call-1", model.state.value.answer?.quota?.note)

        api.gate = CompletableDeferred()
        var observed: Throwable? = null
        val job = launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                model.load(refresh = true)
            } catch (error: CancellationException) {
                observed = error
                throw error
            }
        }
        assertTrue(model.state.value.loading)
        job.cancelAndJoin()
        assertTrue(observed is CancellationException)
        assertFalse(model.state.value.loading)
        assertEquals("call-1", model.state.value.answer?.quota?.note)
        assertNull(model.state.value.failed)

        api.gate = null
        model.load(refresh = true)
        assertEquals("call-3", model.state.value.answer?.quota?.note)
        assertNull(model.state.value.failed)
        assertFalse(model.state.value.loading)
    }

    @Test fun http5xxAndTransportFailuresUsePlainWordsAndKeepLastAnswer() = runBlocking {
        val api = GatedMachines()
        val model = LauncherQuotaModel(api, "machine-1", "launcher-a")
        model.load()

        api.failure = HubFailure(HubError.Server, "HTTP 503", 503)
        model.load(refresh = true)
        assertEquals(quotaFailed(failedRetry), model.state.value.failed?.resolve(res))
        assertHasReason(model.state.value.failed?.resolve(res), failedRetry)
        assertEquals("call-1", model.state.value.answer?.quota?.note)

        api.failure = transportFailure()
        model.load(refresh = true)
        assertEquals(quotaFailed(unreachable), model.state.value.failed?.resolve(res))
        assertHasReason(model.state.value.failed?.resolve(res), unreachable)
        assertEquals("call-1", model.state.value.answer?.quota?.note)

        api.failure = null
        model.load(refresh = true)
        assertNull(model.state.value.failed)
        assertEquals("call-4", model.state.value.answer?.quota?.note)

        api.failure = timeoutFailure()
        model.load(refresh = true)
        assertEquals(quotaFailed(unreachable), model.state.value.failed?.resolve(res))
        assertHasReason(model.state.value.failed?.resolve(res), unreachable)
        assertEquals("call-4", model.state.value.answer?.quota?.note)

        api.failure = null
        model.load(refresh = true)
        assertNull(model.state.value.failed)
        assertNotNull(model.state.value.answer)
        assertEquals("call-6", model.state.value.answer?.quota?.note)
    }
}
