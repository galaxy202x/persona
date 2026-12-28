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
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.api.BindPrompt
import persona.core.contracts.api.BindQrCode
import persona.core.contracts.api.ChannelAccount
import persona.core.contracts.api.ChannelCapabilities
import persona.core.contracts.api.ChannelChange
import persona.core.contracts.api.ChannelDetail
import persona.core.contracts.api.ChannelFeature
import persona.core.contracts.api.ChannelManagement
import persona.core.contracts.api.ChannelSettingsMoved
import persona.core.contracts.api.ChannelTarget
import persona.core.contracts.api.HubChannel
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import java.io.IOException
import java.net.SocketTimeoutException

private val sampleChannel = HubChannel(
    id = "sample",
    name = "Sample Chat",
    kind = "im",
    source = "plugin",
    extension = "sample",
    installed = true,
    enabled = true,
    state = "connected",
    account = ChannelAccount(name = "Sample User"),
    description = "Talk to Persona in Sample Chat",
    bind = "qr",
    revision = "rev-1",
    target = ChannelTarget.Main,
    features = listOf(
        ChannelFeature("asks", "Questions and approvals", on = true),
        ChannelFeature("pushes", "Push notifications", on = false),
    ),
    capabilities = ChannelCapabilities(),
)

private class GatedChannels(initial: ChannelDetail = ChannelDetail(sampleChannel)) : ChannelManagement {
    override val available = flowOf(true)
    var detail = initial
    var list = listOf(initial.channel)
    var serverRevision = initial.channel.revision ?: "rev-1"
    var channelsGate: CompletableDeferred<Unit>? = null
    var channelGate: CompletableDeferred<Unit>? = null
    var updateGate: CompletableDeferred<Unit>? = null
    var bindGate: CompletableDeferred<Unit>? = null
    var unbindGate: CompletableDeferred<Unit>? = null
    var testGate: CompletableDeferred<Unit>? = null
    var channelsFailure: Exception? = null
    var channelFailure: Exception? = null
    var updateFailure: Exception? = null
    var bindFailure: Exception? = null
    var unbindFailure: Exception? = null
    var testFailure: Exception? = null
    var channelsCalls = 0
    var channelCalls = 0
    var updateCalls = 0
    var bindCalls = 0
    var unbindCalls = 0
    var testCalls = 0
    val changes = mutableListOf<ChannelChange>()
    val steps = mutableListOf<Pair<String?, Map<String, String>?>>()
    var prompts = ArrayDeque<BindPrompt>()

    fun moveServerTo(revision: String) {
        serverRevision = revision
        detail = detail.copy(channel = detail.channel.copy(revision = revision))
    }

    override suspend fun channels(): List<HubChannel> {
        channelsCalls++
        channelsGate?.await()
        channelsFailure?.let { throw it }
        return list
    }

    override suspend fun channel(id: String): ChannelDetail {
        channelCalls++
        channelGate?.await()
        channelFailure?.let { throw it }
        return detail
    }

    override suspend fun update(id: String, change: ChannelChange): ChannelDetail {
        updateCalls++
        changes += change
        updateGate?.await()
        updateFailure?.let { throw it }
        if (change.expectedRevision != serverRevision) {
            throw ChannelSettingsMoved("settings moved", currentRevision = serverRevision)
        }
        var channel = detail.channel
        change.enabled?.let { channel = channel.copy(enabled = it, state = if (it) "connected" else "disabled") }
        change.target?.let { channel = channel.copy(target = it) }
        channel = channel.copy(
            features = channel.features.map { feature ->
                change.features[feature.id]?.let { feature.copy(on = it) } ?: feature
            },
            revision = serverRevision,
        )
        detail = detail.copy(channel = channel)
        return detail
    }

    override suspend fun bind(id: String, step: String?, values: Map<String, String>?): BindPrompt {
        bindCalls++
        steps += step to values
        bindGate?.await()
        bindFailure?.let { throw it }
        val next = prompts.removeFirst()
        if (next.done) {
            detail = detail.copy(channel = detail.channel.copy(state = "connected", account = ChannelAccount(name = next.account.orEmpty())))
        }
        return next
    }

    override suspend fun unbind(id: String): ChannelDetail {
        unbindCalls++
        unbindGate?.await()
        unbindFailure?.let { throw it }
        detail = detail.copy(channel = detail.channel.copy(state = "not_connected", account = null))
        return detail
    }

    override suspend fun test(id: String) {
        testCalls++
        testGate?.await()
        testFailure?.let { throw it }
    }
}

// Robolectric: the words come from the app's resources, in Simplified Chinese (robolectric.properties).
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class ChannelsStateResilienceTest {
    private val res: Resources get() = ApplicationProvider.getApplicationContext<Context>().resources
    private val unreachable get() = res.getString(DesignSystemR.string.designsystem_reason_unreachable)
    private val failedRetry get() = res.getString(DesignSystemR.string.designsystem_feedback_failed_retry)

    private fun readFailed(reason: String) = res.getString(R.string.settings_src_read_failed, reason)
    private fun notRefreshed(reason: String) = res.getString(R.string.settings_src_channel_not_refreshed, reason)
    private fun notChanged(reason: String) = res.getString(R.string.settings_src_channel_not_changed, reason)
    private fun notSent(reason: String) = res.getString(R.string.settings_src_channel_not_sent, reason)
    private fun notBound(reason: String) = res.getString(R.string.settings_src_channel_not_bound, reason)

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

    private suspend fun CoroutineScope.assertReturnsWhileInFlight(
        name: String,
        expected: Boolean,
        block: suspend () -> Boolean,
    ) {
        var result: Boolean? = null
        val job = launch(start = CoroutineStart.UNDISPATCHED) { result = block() }
        try {
            assertTrue("$name must return before the in-flight request is released", job.isCompleted)
            assertFalse("$name must not be cancelled", job.isCancelled)
            assertEquals(expected, result)
        } finally {
            job.cancelAndJoin()
        }
    }

    @Test fun channelListLoadCancellationPropagatesAndClearsLoading() = runBlocking {
        val api = GatedChannels()
        api.channelsGate = CompletableDeferred()
        val model = ChannelListModel(api)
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
        assertNull(model.state.value.channels)
        assertNull(model.state.value.error)

        api.channelsGate = null
        model.load()
        assertEquals(listOf(sampleChannel), model.state.value.channels)
        assertFalse(model.state.value.loading)
        assertEquals(2, api.channelsCalls)
    }

    @Test fun channelListConcurrentRefreshIsSingleFlight() = runBlocking {
        val api = GatedChannels()
        val gate = CompletableDeferred<Unit>()
        api.channelsGate = gate
        val model = ChannelListModel(api)
        val first = launch(start = CoroutineStart.UNDISPATCHED) { model.load() }
        assertEquals(1, api.channelsCalls)
        assertReturnsWhileInFlight("concurrent channel list refresh") { model.load() }
        assertEquals(1, api.channelsCalls)
        assertTrue(model.state.value.loading)

        gate.complete(Unit)
        first.join()
        assertEquals(1, api.channelsCalls)
        assertEquals(listOf(sampleChannel), model.state.value.channels)
        assertFalse(model.state.value.loading)
    }

    @Test fun channelListFailuresUsePlainWordsAndKeepLoadedChannels() = runBlocking {
        val api = GatedChannels()
        val model = ChannelListModel(api)
        model.load()
        assertNull(model.state.value.error)

        api.channelsFailure = HubFailure(HubError.Server, "HTTP 503", 503)
        model.load()
        assertEquals(readFailed(failedRetry), model.state.value.error?.resolve(res))
        assertHasReason(model.state.value.error?.resolve(res), failedRetry)
        assertEquals(listOf(sampleChannel), model.state.value.channels)

        api.channelsFailure = transportFailure()
        model.load()
        assertEquals(readFailed(unreachable), model.state.value.error?.resolve(res))
        assertHasReason(model.state.value.error?.resolve(res), unreachable)
        assertEquals(listOf(sampleChannel), model.state.value.channels)

        api.channelsFailure = null
        model.load()
        assertNull(model.state.value.error)
        assertFalse(model.state.value.loading)

        val timeoutApi = GatedChannels()
        val timeoutModel = ChannelListModel(timeoutApi)
        timeoutModel.load()
        assertNull(timeoutModel.state.value.error)
        timeoutApi.channelsFailure = timeoutFailure()
        timeoutModel.load()
        assertEquals(readFailed(unreachable), timeoutModel.state.value.error?.resolve(res))
        assertHasReason(timeoutModel.state.value.error?.resolve(res), unreachable)
        assertEquals(listOf(sampleChannel), timeoutModel.state.value.channels)
    }

    @Test fun serverFailureWithLocalizedUserMessageShowsItWithStatus() = runBlocking {
        val api = GatedChannels()
        api.channelsFailure = HubFailure(
            HubError.Server,
            "HTTP 503",
            503,
            requestId = "req-1",
            userMessage = "The hub is restarting.",
        )
        val model = ChannelListModel(api)
        model.load()
        assertEquals(readFailed("The hub is restarting. (HTTP 503, req-1)"), model.state.value.error?.resolve(res))
        assertHasReason(model.state.value.error?.resolve(res), "The hub is restarting. (HTTP 503, req-1)")
    }

    @Test fun channelDetailLoadCancellationPropagatesAndClearsLoading() = runBlocking {
        val api = GatedChannels()
        val model = ChannelModel(api, "sample")
        model.load()
        val initial = model.state.value.detail
        assertEquals(1, api.channelCalls)

        api.channelGate = CompletableDeferred()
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
        assertReturnsWhileInFlight("concurrent channel detail refresh") { model.load() }
        assertEquals(2, api.channelCalls)
        job.cancelAndJoin()
        assertTrue(observed is CancellationException)
        assertFalse(model.state.value.loading)
        assertEquals(initial, model.state.value.detail)
        assertNull(model.state.value.error)

        api.channelGate = null
        model.load()
        assertEquals(initial, model.state.value.detail)
        assertEquals(3, api.channelCalls)
        assertFalse(model.state.value.loading)
    }

    @Test fun channelChangeCancellationClearsBusyAndPropagates() = runBlocking {
        val api = GatedChannels()
        val model = ChannelModel(api, "sample")
        model.load()

        api.updateGate = CompletableDeferred()
        var observed: Throwable? = null
        val job = launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                model.setEnabled(false)
            } catch (error: CancellationException) {
                observed = error
                throw error
            }
        }
        assertEquals(ChannelBusy.Enabled, model.state.value.busy)
        assertReturnsWhileInFlight("concurrent channel feature change", false) { model.setFeature("asks", false) }
        assertEquals(1, api.updateCalls)
        job.cancelAndJoin()
        assertTrue(observed is CancellationException)
        assertNull(model.state.value.busy)
        assertNull(model.state.value.error)
        assertTrue(model.state.value.channel!!.enabled)
        assertTrue(model.state.value.channel!!.features.first { it.id == "asks" }.on)
        assertEquals(1, api.updateCalls)

        api.updateGate = null
        assertTrue(model.setEnabled(false))
        assertFalse(model.state.value.channel!!.enabled)
        assertNull(model.state.value.busy)
        assertEquals(2, api.updateCalls)
    }

    @Test fun channelTestAndUnbindCancellationClearBusy() = runBlocking {
        val api = GatedChannels()
        val model = ChannelModel(api, "sample")
        model.load()

        api.testGate = CompletableDeferred()
        var observed: Throwable? = null
        val testJob = launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                model.test()
            } catch (error: CancellationException) {
                observed = error
                throw error
            }
        }
        assertEquals(ChannelBusy.Test, model.state.value.busy)
        testJob.cancelAndJoin()
        assertTrue(observed is CancellationException)
        assertNull(model.state.value.busy)
        assertNull(model.state.value.error)

        api.testGate = null
        assertTrue(model.test())
        assertEquals(2, api.testCalls)

        api.unbindGate = CompletableDeferred()
        observed = null
        val unbindJob = launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                model.unbind()
            } catch (error: CancellationException) {
                observed = error
                throw error
            }
        }
        assertEquals(ChannelBusy.Unbind, model.state.value.busy)
        unbindJob.cancelAndJoin()
        assertTrue(observed is CancellationException)
        assertNull(model.state.value.busy)
        assertNull(model.state.value.error)
        assertEquals("connected", model.state.value.channel?.state)

        api.unbindGate = null
        assertTrue(model.unbind())
        assertEquals("not_connected", model.state.value.channel?.state)
    }

    @Test fun bindFailuresUsePlainWordsForServerAndTransportErrors() = runBlocking {
        val api = GatedChannels()
        val model = ChannelModel(api, "sample")
        model.load()

        api.bindFailure = HubFailure(HubError.Server, "HTTP 502", 502)
        assertFalse(model.startBind())
        assertEquals(notBound(failedRetry), model.state.value.bind.error?.resolve(res))
        assertHasReason(model.state.value.bind.error?.resolve(res), failedRetry)
        assertFalse(model.state.value.bind.sending)

        api.bindFailure = transportFailure()
        assertFalse(model.startBind())
        assertEquals(notBound(unreachable), model.state.value.bind.error?.resolve(res))
        assertHasReason(model.state.value.bind.error?.resolve(res), unreachable)
        assertFalse(model.state.value.bind.sending)

        api.bindFailure = timeoutFailure()
        assertFalse(model.startBind())
        assertEquals(notBound(unreachable), model.state.value.bind.error?.resolve(res))
        assertHasReason(model.state.value.bind.error?.resolve(res), unreachable)
        assertFalse(model.state.value.bind.sending)
    }

    @Test fun bindPollCancellationPropagatesWithoutError() = runBlocking {
        val api = GatedChannels()
        val model = ChannelModel(api, "sample")
        model.load()
        api.prompts += BindPrompt(step = "scan", kind = "qr", interval = 1, qr = BindQrCode(2, listOf("10", "01")))
        assertTrue(model.startBind())

        val gate = CompletableDeferred<Unit>()
        var observed: Throwable? = null
        val job = launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                model.poll { gate.await() }
            } catch (error: CancellationException) {
                observed = error
                throw error
            }
        }
        job.cancelAndJoin()
        assertTrue(observed is CancellationException)
        assertTrue(model.state.value.bind.polled)
        assertFalse(model.state.value.bind.sending)
        assertNull(model.state.value.bind.error)
        assertEquals(1, api.bindCalls)
    }

    @Test fun quietBindRequestCancellationPropagatesWithoutError() = runBlocking {
        val api = GatedChannels()
        val model = ChannelModel(api, "sample")
        model.load()
        api.prompts += BindPrompt(step = "scan", kind = "qr", interval = 1, qr = BindQrCode(2, listOf("10", "01")))
        assertTrue(model.startBind())

        api.bindGate = CompletableDeferred()
        var observed: Throwable? = null
        val job = launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                model.catchUp()
            } catch (error: CancellationException) {
                observed = error
                throw error
            }
        }
        assertEquals(2, api.bindCalls)
        assertFalse(model.state.value.bind.sending)
        job.cancelAndJoin()
        assertTrue(observed is CancellationException)
        assertTrue(model.state.value.bind.polled)
        assertFalse(model.state.value.bind.sending)
        assertNull(model.state.value.bind.error)
        assertEquals(listOf<Pair<String?, Map<String, String>?>>(null to null, "scan" to null), api.steps)
    }

    @Test fun conflictRecoveryCancellationClearsBusyAndKeepsDraft() = runBlocking {
        val api = GatedChannels()
        val model = ChannelModel(api, "sample")
        model.load()

        api.moveServerTo("rev-2")
        assertFalse(model.setTarget(ChannelTarget.conversation("hub", "s1")))
        val conflict = model.state.value.conflict
        assertNotNull(conflict)
        assertEquals("rev-2", conflict!!.currentRevision)
        assertEquals("rev-1", api.changes.single().expectedRevision)
        assertNull(conflict.latestDetail)
        assertNull(model.state.value.busy)

        api.channelGate = CompletableDeferred()
        var observed: Throwable? = null
        val reload = launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                model.reloadKeepingDraft()
            } catch (error: CancellationException) {
                observed = error
                throw error
            }
        }
        assertEquals(ChannelBusy.Target, model.state.value.busy)
        reload.cancelAndJoin()
        assertTrue(observed is CancellationException)
        assertNull(model.state.value.busy)
        assertNull(model.state.value.error)
        assertNotNull(model.state.value.conflict)
        assertNull(model.state.value.conflict?.latestDetail)

        api.channelGate = CompletableDeferred()
        observed = null
        val discard = launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                model.discardDraftAndReload()
            } catch (error: CancellationException) {
                observed = error
                throw error
            }
        }
        assertEquals(ChannelBusy.Target, model.state.value.busy)
        discard.cancelAndJoin()
        assertTrue(observed is CancellationException)
        assertNull(model.state.value.busy)
        assertNotNull(model.state.value.conflict)
        api.channelGate = null

        api.updateGate = CompletableDeferred()
        observed = null
        val apply = launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                model.applyDraftToLatest()
            } catch (error: CancellationException) {
                observed = error
                throw error
            }
        }
        assertEquals(ChannelBusy.Target, model.state.value.busy)
        assertEquals(2, api.changes.size)
        assertEquals("rev-2", api.changes.last().expectedRevision)
        apply.cancelAndJoin()
        assertTrue(observed is CancellationException)
        assertNull(model.state.value.busy)
        assertNotNull(model.state.value.conflict)

        api.updateGate = null
        assertTrue(model.applyDraftToLatest())
        assertEquals(3, api.changes.size)
        assertEquals("rev-2", api.changes.last().expectedRevision)
        assertNull(model.state.value.conflict)
        assertEquals(ChannelTarget.conversation("hub", "s1"), model.state.value.channel?.target)
        assertEquals("rev-2", model.state.value.channel?.revision)
        assertNull(model.state.value.busy)
    }

    @Test fun channelModelFailuresUsePlainWordsForServerAndTransportErrors() = runBlocking {
        val api = GatedChannels()
        val model = ChannelModel(api, "sample")
        model.load()

        api.channelFailure = HubFailure(HubError.Server, "HTTP 503", 503)
        model.load()
        assertEquals(notRefreshed(failedRetry), model.state.value.error?.resolve(res))
        assertHasReason(model.state.value.error?.resolve(res), failedRetry)
        assertNotNull(model.state.value.detail)

        api.channelFailure = transportFailure()
        model.load()
        assertEquals(notRefreshed(unreachable), model.state.value.error?.resolve(res))
        assertHasReason(model.state.value.error?.resolve(res), unreachable)

        api.channelFailure = null
        model.load()
        assertNull(model.state.value.error)
        api.channelFailure = timeoutFailure()
        model.load()
        assertEquals(notRefreshed(unreachable), model.state.value.error?.resolve(res))
        assertHasReason(model.state.value.error?.resolve(res), unreachable)

        api.channelFailure = null
        api.updateFailure = HubFailure(HubError.Server, "HTTP 502", 502)
        assertFalse(model.setEnabled(false))
        assertEquals(notChanged(failedRetry), model.state.value.error?.resolve(res))
        assertHasReason(model.state.value.error?.resolve(res), failedRetry)
        assertTrue(model.state.value.channel!!.enabled)

        api.updateFailure = transportFailure()
        assertFalse(model.setEnabled(false))
        assertEquals(notChanged(unreachable), model.state.value.error?.resolve(res))
        assertHasReason(model.state.value.error?.resolve(res), unreachable)

        api.updateFailure = null
        assertTrue(model.setEnabled(false))
        assertNull(model.state.value.error)
        api.updateFailure = timeoutFailure()
        assertFalse(model.setEnabled(true))
        assertEquals(notChanged(unreachable), model.state.value.error?.resolve(res))
        assertHasReason(model.state.value.error?.resolve(res), unreachable)

        api.updateFailure = null
        api.testFailure = HubFailure(HubError.Server, "HTTP 500", 500)
        assertFalse(model.test())
        assertEquals(notSent(failedRetry), model.state.value.error?.resolve(res))
        assertHasReason(model.state.value.error?.resolve(res), failedRetry)

        api.testFailure = transportFailure()
        assertFalse(model.test())
        assertEquals(notSent(unreachable), model.state.value.error?.resolve(res))
        assertHasReason(model.state.value.error?.resolve(res), unreachable)

        api.testFailure = null
        assertTrue(model.test())
        assertNull(model.state.value.error)
        api.testFailure = timeoutFailure()
        assertFalse(model.test())
        assertEquals(notSent(unreachable), model.state.value.error?.resolve(res))
        assertHasReason(model.state.value.error?.resolve(res), unreachable)

        val failedApi = GatedChannels().apply { channelFailure = HubFailure(HubError.Server, "HTTP 503", 503) }
        val failed = ChannelModel(failedApi, "sample")
        failed.load()
        assertNull(failed.state.value.detail)
        assertEquals(readFailed(failedRetry), failed.state.value.error?.resolve(res))
        assertHasReason(failed.state.value.error?.resolve(res), failedRetry)
    }

}
