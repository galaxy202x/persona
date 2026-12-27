package persona.core.hub

import kotlinx.coroutines.runBlocking
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.MockResponse
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.HubScope
import persona.core.contracts.generated.MeetingBookingID
import persona.core.contracts.generated.MeetingBookingRepeat
import persona.core.contracts.generated.MeetingBookingRequest
import persona.core.contracts.generated.MeetingCalendarAccess
import persona.core.contracts.generated.MeetingJoinID
import persona.core.contracts.generated.MeetingJoinRequest
import persona.core.contracts.generated.MeetingJoinState
import persona.core.contracts.generated.MeetingProviderID
import persona.core.hub.ProtocolCompatibilityMockServer as MockWebServer

class MeetingsHttpTest {

    private fun repository(server: MockWebServer, current: () -> Boolean = { true }) =
        HttpKnowledgeRepository(
            HubScope("demo", "generation"),
            server.url("/").toString(),
            "fixture-token",
            OkHttpClient(),
            current,
        )

    @Test fun upcomingSendsDaysAndFromAndDecodesProvidersAndEvents() = runBlocking {
        MockWebServer().use { server ->
            val repo = repository(server)
            server.enqueue(
                MockResponse().setBody(
                    """{"providers":[{"provider":"feishu","calendar":"ready"}],"events":[{"provider":"feishu","event_id":"ev-1","title":"Weekly sync","start":"2026-12-16T02:00:00Z","end":"2026-12-16T03:00:00Z","repeating":true,"booking_id":"b-1","overlaps":["b-2"]}],"until":"2026-12-29T08:00:00Z"}""",
                ),
            )
            val first = repo.meetingsUpcoming(14)
            assertEquals(MeetingCalendarAccess.Ready, first.providers.single().calendar)
            assertEquals("ev-1", first.events.single().eventId.raw)
            assertEquals("b-1", first.events.single().bookingId?.raw)
            assertEquals(listOf("b-2"), first.events.single().overlaps?.map { it.raw })
            val req = server.takeRequest()
            assertEquals("GET", req.method)
            assertEquals("/api/v1/meetings/upcoming", req.requestUrl!!.encodedPath)
            assertTrue(req.requestUrl!!.queryParameter("days") == "14")
            assertEquals("Bearer fixture-token", req.getHeader("Authorization"))

            server.enqueue(
                MockResponse().setBody(
                    """{"providers":[],"events":[],"until":"2027-01-12T08:00:00Z"}""",
                ),
            )
            repo.meetingsUpcoming(14, "2026-12-29T08:00:00Z")
            val more = server.takeRequest()
            assertEquals("2026-12-29T08:00:00Z", more.requestUrl!!.queryParameter("from"))
        }
    }

    @Test fun grantJoinStatusCancelBookingSkipAndCancelFollowWire() = runBlocking {
        MockWebServer().use { server ->
            val repo = repository(server)

            server.enqueue(MockResponse().setBody("""{"link":"https://accounts.example.com/device"}"""))
            val grant = repo.meetingsCalendarGrant(MeetingProviderID("feishu"))
            assertEquals("https://accounts.example.com/device", grant.link)
            assertEquals("POST", server.takeRequest().method)

            server.enqueue(
                MockResponse().setBody(
                    """{"provider":"feishu","join_id":"j-1","state":"waiting","message":"wait","give_up_at":"2026-12-16T03:30:00Z"}""",
                ),
            )
            val join = repo.meetingsJoin(
                MeetingJoinRequest(provider = MeetingProviderID("feishu"), eventId = null, input = "123 456 789"),
            )
            assertEquals(MeetingJoinState.Waiting, join.state)
            assertEquals(MeetingJoinID("j-1"), join.joinId)
            val joinReq = server.takeRequest()
            assertEquals("POST", joinReq.method)
            assertEquals("/api/v1/meetings/join", joinReq.path)
            assertTrue(joinReq.body.readUtf8().contains("\"input\":\"123 456 789\""))

            server.enqueue(
                MockResponse().setBody("""{"provider":"feishu","state":"joined","recording_id":"r-1"}"""),
            )
            val status = repo.meetingsJoinStatus(MeetingJoinID("j-1"))
            assertEquals(MeetingJoinState.Joined, status.state)
            assertEquals("/api/v1/meetings/joins/j-1", server.takeRequest().path)

            server.enqueue(MockResponse().setBody("""{"provider":"feishu","state":"cancelled"}"""))
            val cancelled = repo.meetingsCancelJoin(MeetingJoinID("j-1"))
            assertEquals(MeetingJoinState.Cancelled, cancelled.state)
            val cancelReq = server.takeRequest()
            assertEquals("DELETE", cancelReq.method)
            assertEquals("/api/v1/meetings/joins/j-1", cancelReq.path)

            server.enqueue(
                MockResponse().setBody(
                    """{"bookings":[{"id":"b-1","provider":"feishu","repeat":"series","source":"owner","created_at":"2026-12-15T08:00:00Z","next":{"start":"2026-12-16T02:00:00Z"}}]}""",
                ),
            )
            val bookings = repo.meetingsBookings()
            assertEquals("b-1", bookings.bookings.single().id.raw)
            assertEquals("/api/v1/meetings/bookings", server.takeRequest().path)

            server.enqueue(
                MockResponse().setBody(
                    """{"id":"b-1","provider":"feishu","repeat":"once","source":"owner","created_at":"2026-12-15T08:00:00Z"}""",
                ),
            )
            val booked = repo.meetingsBook(
                MeetingBookingRequest(
                    provider = MeetingProviderID("feishu"),
                    eventId = persona.core.contracts.generated.MeetingEventID("ev-1"),
                    repeat = MeetingBookingRepeat.Series,
                ),
            )
            assertEquals("b-1", booked.id.raw)
            val bookReq = server.takeRequest()
            assertEquals("POST", bookReq.method)
            assertEquals("/api/v1/meetings/bookings", bookReq.path)
            assertTrue(bookReq.body.readUtf8().contains("\"repeat\":\"series\""))

            server.enqueue(
                MockResponse().setBody(
                    """{"id":"b-1","provider":"feishu","repeat":"series","source":"rule","created_at":"2026-12-15T08:00:00Z"}""",
                ),
            )
            val skipped = repo.meetingsSkipBooking(MeetingBookingID("b-1"), null)
            assertEquals("b-1", skipped.id.raw)
            val skipReq = server.takeRequest()
            assertEquals("POST", skipReq.method)
            assertEquals("/api/v1/meetings/bookings/b-1/skip", skipReq.path)

            server.enqueue(MockResponse().setBody("""{"bookings":[]}"""))
            val left = repo.meetingsCancelBooking(MeetingBookingID("b-1"), MeetingBookingRepeat.Series)
            assertTrue(left.bookings.isEmpty())
            val delReq = server.takeRequest()
            assertEquals("DELETE", delReq.method)
            assertEquals("/api/v1/meetings/bookings/b-1", delReq.requestUrl!!.encodedPath)
            assertEquals("series", delReq.requestUrl!!.queryParameter("repeat"))
        }
    }

    @Test fun refusalCodesAreExposedWithoutMappingProviderReasons() = runBlocking {
        MockWebServer().use { server ->
            val repo = repository(server)

            server.enqueue(
                MockResponse().setResponseCode(403)
                    .setBody("""{"error":"Only your own signed-in devices can ask.","code":"forbidden"}"""),
            )
            val forbidden = runCatching { repo.meetingsUpcoming() }.exceptionOrNull() as? HubFailure
            assertNotNull(forbidden)
            assertEquals(403, forbidden!!.status)
            assertEquals("forbidden", forbidden.code)
            assertEquals("Only your own signed-in devices can ask.", forbidden.message)

            server.enqueue(
                MockResponse().setResponseCode(409)
                    .setBody("""{"error":"Persona can't join online meetings on this server now.","code":"meetings_off"}"""),
            )
            val off = runCatching { repo.meetingsBookings() }.exceptionOrNull() as? HubFailure
            assertEquals("meetings_off", off?.code)

            // Old hub: bare 404 with no code for the collection route.
            server.enqueue(MockResponse().setResponseCode(404).setBody("not found"))
            val oldHub = runCatching { repo.meetingsUpcoming() }.exceptionOrNull() as? HubFailure
            assertEquals(404, oldHub?.status)
            assertEquals(null, oldHub?.code)

            // A coded not_found on one join is distinct from the missing collection route.
            server.enqueue(
                MockResponse().setResponseCode(404)
                    .setBody("""{"error":"No such join","code":"not_found"}"""),
            )
            val missingJoin = runCatching { repo.meetingsJoinStatus(MeetingJoinID("j-gone")) }.exceptionOrNull() as? HubFailure
            assertEquals("not_found", missingJoin?.code)
        }
    }
}
