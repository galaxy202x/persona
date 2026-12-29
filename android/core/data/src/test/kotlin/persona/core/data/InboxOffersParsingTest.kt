package persona.core.data

import java.nio.file.Files
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.InboxAssistantConnection
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.SessionsRepository

@OptIn(ExperimentalCoroutinesApi::class)
class InboxOffersParsingTest {
    private fun newRepo(transport: InboxAssistantTransport, scope: TestScope): RealInboxRepository {
        val dir = Files.createTempDirectory("inbox-offers-test").toFile()
        val connection = object : InboxAssistantConnection {
            override val current: StateFlow<InboxAssistantTransport?> = MutableStateFlow(transport)
        }
        val sessions = object : SessionsRepository {
            override val machines = MutableStateFlow(emptyList<persona.core.contracts.Machine>())
            override val sessions = MutableStateFlow(emptyList<persona.core.contracts.Session>())
            override suspend fun refresh() = Unit
        }
        val interactions = object : InteractionCenter {
            override val pending = MutableStateFlow(emptyList<persona.core.contracts.Interaction>())
            override val arrivals = kotlinx.coroutines.flow.emptyFlow<persona.core.contracts.Interaction>()
            override val lostAnswers = kotlinx.coroutines.flow.emptyFlow<Unit>()
            override suspend fun refresh() = Unit
            override suspend fun resolve(id: String, resolution: persona.core.contracts.Resolution) = Unit
        }
        return RealInboxRepository(
            connection = connection,
            journal = InboxReplyJournal(dir, "hub1/gen1"),
            sessions = sessions,
            interactions = interactions,
            scope = scope.backgroundScope,
            download = { _, _ -> "" },
        )
    }

    private class FakeTransport(private val listJson: String) : InboxAssistantTransport {
        override val scope = "hub1/gen1"
        override suspend fun inbox(): JsonObject = JsonCodec.parseToJsonElement(listJson).jsonObject
        override suspend fun setDone(itemId: String, done: Boolean) = JsonObject(emptyMap())
        override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String) = JsonObject(emptyMap())
        override suspend fun messages(feedId: String, around: Long?, before: String?, after: String?) = JsonObject(emptyMap())
        override suspend fun assistant() = JsonObject(emptyMap())
        override suspend fun createConversation(main: Boolean) = JsonObject(emptyMap())
        override suspend fun pins() = JsonObject(emptyMap())
        override suspend fun mutes() = JsonObject(emptyMap())
        override suspend fun media(ref: String) = ByteArray(0)
    }

    @Test fun decodesTriStateCanReplyAndCanDraftOffers() = runTest(StandardTestDispatcher()) {
        val transport = FakeTransport(
            """{"items":[
                {"id":"lark-ro","source":"lark","account":"feishu","account_name":"Lark","kind":"dm","title":"Read-only","preview":"Hi","count":1,"lark":{"feed_id":"c1"},"can_reply":false,"can_draft":false},
                {"id":"lark-nodraft","source":"lark","account":"feishu","account_name":"Lark","kind":"dm","title":"No draft","preview":"Hi","count":1,"lark":{"feed_id":"c2"},"can_reply":true,"can_draft":false},
                {"id":"legacy","source":"mail","account":"m1","account_name":"Mail","kind":"mail","title":"Legacy","preview":"Hi","count":1},
                {"id":"malformed","source":"lark","account":"feishu","account_name":"Lark","kind":"dm","title":"String bool","preview":"Hi","count":1,"can_reply":"false","can_draft":"true"}
            ]}""",
        )
        val repo = newRepo(transport, this)
        repo.refresh()

        val byId = repo.snapshot.value.records.associateBy { it.hubItemId }
        assertEquals(false, byId.getValue("lark-ro").canReply)
        assertEquals(false, byId.getValue("lark-ro").canDraft)
        assertEquals(true, byId.getValue("lark-nodraft").canReply)
        assertEquals(false, byId.getValue("lark-nodraft").canDraft)
        assertNull(byId.getValue("legacy").canReply)
        assertNull(byId.getValue("legacy").canDraft)
        assertNull(byId.getValue("malformed").canReply)
        assertNull(byId.getValue("malformed").canDraft)
    }
}
