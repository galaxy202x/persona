import Foundation
import Testing
import AuthenticationServices
@testable import Persona
import PersonaWire

/// Unit tests for the Feishu meeting bot join view model (`LarkMeetingJoinModel`) and pure rules
/// (`LarkMeetingJoinRules`) against a stubbed HTTP layer (`FakeHub`) driven by the shared schema
/// fixtures in `spec/fixtures/lark-meeting-join/values.json`.
@MainActor struct LarkMeetingJoinTests {
    // MARK: Fixture loader

    private static let fixturesURL = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()
        .appendingPathComponent("../../spec/fixtures/lark-meeting-join/values.json")

    private static let fixtureValues: [String: Data] = {
        let data = try! Data(contentsOf: fixturesURL)
        let root = try! JSONSerialization.jsonObject(with: data) as! [String: Any]
        let cases = root["cases"] as! [[String: Any]]
        var map: [String: Data] = [:]
        for item in cases {
            let name = item["name"] as! String
            let expected = item["expected"] as! [String: Any]
            let value = expected["value"]!
            map[name] = try! JSONSerialization.data(withJSONObject: value, options: [.sortedKeys, .withoutEscapingSlashes])
        }
        return map
    }()

    private func fixtureData(_ name: String) throws -> Data {
        try #require(Self.fixtureValues[name], "Missing fixture \(name)")
    }

    private func fixtureString(_ name: String) throws -> String {
        String(decoding: try fixtureData(name), as: UTF8.self)
    }

    private func apiError(status: Int, fixture name: String) throws -> APIError {
        let data = try fixtureData(name)
        let decoded = try JSONDecoder().decode(LarkMeetingJoinError.self, from: data)
        return APIError(status: status, message: decoded.error, fields: ["code": decoded.code.rawValue], rawBody: data)
    }

    /// In-memory persistence box for testing relaunch persistence without touching disk.
    private final class MemoryStore: @unchecked Sendable {
        var records: [String: Data] = [:]
        var savedObjects: [String: PersistedLarkMeetingJoin] = [:]

        func save(_ key: String, _ value: PersistedLarkMeetingJoin) {
            savedObjects[key] = value
            let encoder = JSONEncoder()
            encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
            records[key] = try? encoder.encode(value)
        }

        func load(_ key: String) -> PersistedLarkMeetingJoin? {
            guard let data = records[key] else { return nil }
            return try? JSONDecoder().decode(PersistedLarkMeetingJoin.self, from: data)
        }

        func remove(_ key: String) {
            records.removeValue(forKey: key)
            savedObjects.removeValue(forKey: key)
        }
    }

    /// Captures sleep durations requested by poll loops so tests verify exact cadences deterministically.
    private final class FakeClock: @unchecked Sendable {
        var now: Date
        var sleeps: [Duration] = []
        var onSleep: (@MainActor (Int, Duration) -> Void)?

        init(_ iso: String = "2026-12-15T08:15:00Z") {
            self.now = LarkMeetingJoinRules.parseISO8601(iso)!
        }

        @MainActor func sleep(_ duration: Duration) async throws {
            sleeps.append(duration)
            let secs = Double(duration.components.seconds) + Double(duration.components.attoseconds) / 1e18
            now = now.addingTimeInterval(secs)
            onSleep?(sleeps.count, duration)
            await Task.yield()
        }
    }

    private func makeModel(
        hub: FakeHub,
        features: @escaping () -> Set<String> = { [LarkMeetingJoinRules.feature] },
        scope: @escaping () -> String? = { "hub-a" },
        store: MemoryStore = MemoryStore(),
        clock: FakeClock = FakeClock(),
        browserSession: @escaping @MainActor (URL, String) async throws -> URL = { _, _ in
            throw ASWebAuthenticationSessionError(.canceledLogin)
        }
    ) -> LarkMeetingJoinModel {
        LarkMeetingJoinModel(deps: .init(
            api: { hub.client },
            hubFeatures: features,
            hubScope: scope,
            now: { clock.now },
            locale: { Locale(identifier: "en_US") },
            calendar: {
                var cal = Calendar(identifier: .gregorian)
                cal.timeZone = TimeZone(secondsFromGMT: 0)!
                return cal
            },
            loadPersisted: { key in store.load(key) },
            savePersisted: { key, value in store.save(key, value) },
            removePersisted: { key in store.remove(key) },
            sleep: { duration in try await clock.sleep(duration) },
            browserSession: browserSession
        ))
    }

    // MARK: Capability gating

    @Test func capabilityGatingHidesEverythingWithoutFeatureAndOnRefusal() async throws {
        let hub = FakeHub()
        var features: Set<String> = []
        let model = makeModel(hub: hub, features: { features })

        #expect(!model.isOffered)
        await model.loadUpcoming()
        await model.join(meetingNo: "123456789")
        #expect(hub.requests.isEmpty, "No routes called without lark_meeting_join capability")

        features = [LarkMeetingJoinRules.feature]
        model.syncHubState()
        #expect(model.isOffered)

        // 409 lark_meeting_join_off hides the option immediately.
        let offErr = try apiError(status: 409, fixture: "error_off")
        hub.on("GET", "/api/v1/meetings/lark/upcoming") { _ in throw offErr }
        await model.loadUpcoming()
        #expect(!model.isOffered)
        #expect(model.hiddenByRefusal)

        // Switching to another hub clears the refusal state.
        var scope = "hub-a"
        let scopedModel = makeModel(hub: hub, features: { [LarkMeetingJoinRules.feature] }, scope: { scope })
        scopedModel.syncHubState()
        hub.on("GET", "/api/v1/meetings/lark/upcoming") { _ in
            throw APIError(status: 403, message: "Forbidden", fields: ["code": "forbidden"],
                           rawBody: Data(#"{"error":"Forbidden","code":"forbidden"}"#.utf8))
        }
        await scopedModel.loadUpcoming()
        #expect(!scopedModel.isOffered)
        scope = "hub-b"
        scopedModel.syncHubState()
        #expect(scopedModel.isOffered)
    }

    // MARK: Input normalization & password rules

    @Test func meetingNumberAndLinkParsingFollowsProtocol() {
        #expect(LarkMeetingJoinRules.extractDigits(from: "123456789") == "123456789")
        #expect(LarkMeetingJoinRules.extractDigits(from: "123 456 789") == "123456789")
        #expect(LarkMeetingJoinRules.extractDigits(from: "123-456-789") == "123456789")
        #expect(LarkMeetingJoinRules.extractDigits(from: "https://vc.feishu.cn/j/123456789") == "123456789")
        #expect(LarkMeetingJoinRules.extractDigits(from: "https://vc.larksuite.com/j/987654321?from=copy") == "987654321")
        #expect(LarkMeetingJoinRules.extractDigits(from: "https://meetings.larkoffice.com/j/111222333/") == "111222333")
        #expect(LarkMeetingJoinRules.extractDigits(from: "https://example.com/j/123456789") == nil)
        #expect(LarkMeetingJoinRules.extractDigits(from: "12345678") == nil)
        #expect(LarkMeetingJoinRules.extractDigits(from: "1234567890") == nil)
        #expect(LarkMeetingJoinRules.extractDigits(from: "abc123456789") == nil)
        #expect(LarkMeetingJoinRules.clampPassword(String(repeating: "a", count: 80)).count == 64)
        #expect(LarkMeetingJoinRules.safeExternalURL("https://accounts.example.com/oauth") != nil)
        #expect(LarkMeetingJoinRules.safeExternalURL("javascript:alert(1)") == nil)
        #expect(LarkMeetingJoinRules.safeExternalURL("http://accounts.example.com/oauth") == nil)
    }

    // MARK: Upcoming calendar, needs_grant, and grant_pending with grant_link

    @Test func upcomingReadyLoadsEventsWithOrganizerAndPrivateFlag() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming"))
        let model = makeModel(hub: hub)
        await model.loadUpcoming()

        guard case .ready(let rows) = model.calendarState else {
            Issue.record("Expected ready calendar state, got \(model.calendarState)")
            return
        }
        #expect(rows.count == 2)
        #expect(rows[0].displayTitle == "Weekly sync")
        #expect(rows[0].event.inProgress)
        #expect(!rows[0].event.private)
        #expect(rows[0].organizerLabel == "Alex Doe")
        #expect(!rows[0].startClock.isEmpty && !rows[0].endClock.isEmpty)

        #expect(rows[1].displayTitle == "Planning")
        #expect(!rows[1].event.inProgress)
        #expect(rows[1].event.private)
        #expect(rows[1].organizerLabel == nil)
    }

    @Test func needsGrantPostsCalendarGrantOnceAndPollsUntilReady() async throws {
        let hub = FakeHub()
        let clock = FakeClock()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        hub.on("POST", "/api/v1/meetings/lark/calendar-grant", json: try fixtureString("calendar_grant"))
        let model = makeModel(hub: hub, clock: clock)

        await model.loadUpcoming()
        guard case .needsGrant(let pending, let link, false, false) = model.calendarState else {
            Issue.record("Expected needsGrant, got \(model.calendarState)")
            return
        }
        #expect(!pending && link == nil)
        #expect(hub.sent("POST", "/api/v1/meetings/lark/calendar-grant").isEmpty)

        // Owner taps Allow -> POST calendar-grant -> grant_link ready for tap.
        await model.requestCalendarGrant()
        #expect(hub.sent("POST", "/api/v1/meetings/lark/calendar-grant").count == 1)
        guard case .needsGrant(true, let grantURL, false, false) = model.calendarState else {
            Issue.record("Expected grant_pending after Allow, got \(model.calendarState)")
            return
        }
        #expect(grantURL?.absoluteString == "https://accounts.example.com/oauth/v1/device/verify?user_code=ABCD-EFGH")

        // Calling requestCalendarGrant again while pending MUST NOT POST again.
        await model.requestCalendarGrant()
        #expect(hub.sent("POST", "/api/v1/meetings/lark/calendar-grant").count == 1)

        // While authorization is open, GET upcoming reports grant_pending + grant_link until approved.
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_grant_pending"))
        let readyJSON = try fixtureString("upcoming")
        clock.onSleep = { count, _ in
            if count == 2 {
                hub.on("GET", "/api/v1/meetings/lark/upcoming", json: readyJSON)
            }
        }
        await model.pollUpcomingWhileGrantPending()
        #expect(clock.sleeps == [.seconds(5), .seconds(5)])
        if case .ready(let rows) = model.calendarState {
            #expect(rows.count == 2)
        } else {
            Issue.record("Expected calendar ready after grant completed, got \(model.calendarState)")
        }
    }

    @Test func expiredGrantPendingReturnsToNeedsGrantAllowState() async throws {
        let hub = FakeHub()
        let clock = FakeClock()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_grant_pending"))
        let model = makeModel(hub: hub, clock: clock)
        await model.loadUpcoming()
        #expect(model.isGrantPending)

        // When the open authorization expires, upcoming returns needs_grant without grant_pending.
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        await model.pollUpcomingWhileGrantPending()
        #expect(clock.sleeps == [.seconds(5)])
        #expect(!model.isGrantPending)
        guard case .needsGrant(false, nil, false, false) = model.calendarState else {
            Issue.record("Expected Allow state after grant expiry, got \(model.calendarState)")
            return
        }
    }

    @Test func grantPendingFromUpcomingUsesGrantLinkDirectlyAndNeverPostsCalendarGrant() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_grant_pending"))
        hub.on("POST", "/api/v1/meetings/lark/calendar-grant", json: try fixtureString("calendar_grant"))
        let model = makeModel(hub: hub)

        await model.loadUpcoming()
        guard case .needsGrant(true, let link, false, false) = model.calendarState else {
            Issue.record("Expected grant_pending with grant_link, got \(model.calendarState)")
            return
        }
        #expect(link?.absoluteString == "https://accounts.example.com/oauth/v1/device/verify?user_code=ABCD-EFGH")

        // Even if invoked again, never POSTs calendar-grant while grant_pending is true.
        await model.requestCalendarGrant()
        #expect(hub.sent("POST", "/api/v1/meetings/lark/calendar-grant").isEmpty)
    }

    @Test func calendarGrantUnavailableFallsBackToNumberEntry() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        hub.on("POST", "/api/v1/meetings/lark/calendar-grant") { _ in
            let body = Data(#"{"error":"Not available here.","code":"lark_calendar_grant_unavailable"}"#.utf8)
            throw APIError(status: 503, message: "Not available here.", fields: ["code": "lark_calendar_grant_unavailable"], rawBody: body)
        }
        let model = makeModel(hub: hub)
        await model.loadUpcoming()
        await model.requestCalendarGrant()
        #expect(model.calendarState == .unavailable)
    }

    // MARK: Browser OAuth calendar grant (in-app /lark-oauth return)

    private static let hubOrigin = "https://fake.invalid"
    private static let syncOAuthPath = "/api/v1/bots/feishu/sync/oauth"
    private static let calendarGrantPath = "/api/v1/meetings/lark/calendar-grant"

    private func browserAuthorizeLink() -> String {
        var components = URLComponents(string: "https://accounts.example.com/open-apis/authen/v1/authorize")!
        components.queryItems = [
            URLQueryItem(name: "client_id", value: "cli_calendar"),
            URLQueryItem(name: "response_type", value: "code"),
            URLQueryItem(name: "redirect_uri", value: "\(Self.hubOrigin)/lark-oauth"),
            URLQueryItem(name: "state", value: "s1"),
        ]
        return components.url!.absoluteString
    }

    private func larkCallback(_ query: String) -> URL {
        URL(string: "\(Self.hubOrigin)/lark-oauth?\(query)")!
    }

    private func jsonBody(_ request: LocalRequest) throws -> [String: Any] {
        guard let data = request.body, !data.isEmpty,
              let object = try JSONSerialization.jsonObject(with: data) as? [String: Any] else { return [:] }
        return object
    }

    private func grantLinkJSON(_ link: String) -> Data {
        try! JSONSerialization.data(withJSONObject: ["link": link])
    }

    /// Registers the `needs_grant` upcoming read and a calendar-grant answer with a browser OAuth link.
    private func registerBrowserGrant(hub: FakeHub, link: String,
                                      grantBody: @escaping (Data) -> Void = { _ in }) {
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try! fixtureString("upcoming_needs_grant"))
        hub.on("POST", Self.calendarGrantPath) { request in
            grantBody(request.body ?? Data())
            return self.grantLinkJSON(link)
        }
    }

    @Test func browserGrantSendsRedirectURIFinishesOAuthAndRefreshesSchedule() async throws {
        let hub = FakeHub()
        let link = browserAuthorizeLink()
        var sentRedirect: String?
        registerBrowserGrant(hub: hub, link: link) { data in
            sentRedirect = (try? JSONSerialization.jsonObject(with: data) as? [String: Any])?["redirect_uri"] as? String
        }
        hub.on("POST", Self.syncOAuthPath) { request in
            let body = try jsonBody(request)
            #expect(body["code"] as? String == "cd")
            #expect(body["state"] as? String == "st")
            return Data("{}".utf8)
        }
        let model = makeModel(hub: hub, browserSession: { _, redirect in
            #expect(redirect == "\(Self.hubOrigin)/lark-oauth")
            return larkCallback("code=cd&state=st")
        })

        await model.loadUpcoming()
        await model.requestCalendarGrant()
        #expect(sentRedirect == "\(Self.hubOrigin)/lark-oauth")
        guard case .needsGrant(true, let grantLink?, _, _) = model.calendarState else {
            Issue.record("Expected grant_pending with the browser link, got \(model.calendarState)")
            return
        }
        #expect(grantLink.absoluteString == link)
        #expect(model.grantUsesBrowser(grantLink) == true)

        // The hub now sees the grant, so the post-exchange refresh lists the schedule.
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming"))
        await model.openGrantBrowser()

        #expect(hub.sent("POST", Self.syncOAuthPath).count == 1)
        let upcomingReads = hub.sent("GET", "/api/v1/meetings/lark/upcoming")
        #expect(upcomingReads.count == 2, "one initial read plus the refresh after the OAuth exchange")
        guard case .ready = model.calendarState else {
            Issue.record("Expected the schedule to refresh to ready, got \(model.calendarState)")
            return
        }
    }

    @Test func browserGrantCanceledByOwnerStaysPendingWithoutError() async throws {
        let hub = FakeHub()
        registerBrowserGrant(hub: hub, link: browserAuthorizeLink())
        let model = makeModel(hub: hub, browserSession: { _, _ in
            throw ASWebAuthenticationSessionError(.canceledLogin)
        })
        await model.loadUpcoming()
        await model.requestCalendarGrant()

        await model.openGrantBrowser()

        #expect(model.grantError == nil)
        guard case .needsGrant(true, let link?, _, let opened) = model.calendarState else {
            Issue.record("Cancellation must keep the pending grant card, got \(model.calendarState)")
            return
        }
        #expect(link.absoluteString == browserAuthorizeLink())
        #expect(opened == true)
        #expect(hub.sent("POST", Self.syncOAuthPath).isEmpty)
    }

    @Test func browserGrantAccessDeniedShowsErrorAndReturnsToAllow() async throws {
        let hub = FakeHub()
        registerBrowserGrant(hub: hub, link: browserAuthorizeLink())
        let model = makeModel(hub: hub, browserSession: { _, _ in
            larkCallback("error=access_denied&state=s1")
        })
        await model.loadUpcoming()
        await model.requestCalendarGrant()

        await model.openGrantBrowser()

        #expect(model.grantError != nil)
        guard case .needsGrant(false, nil, false, false) = model.calendarState else {
            Issue.record("Declined grant must return to the Allow state, got \(model.calendarState)")
            return
        }
        #expect(hub.sent("POST", Self.syncOAuthPath).isEmpty)
    }

    @Test func browserGrantRejectsForeignOrEmptyCallbackURLs() async throws {
        let hub = FakeHub()
        registerBrowserGrant(hub: hub, link: browserAuthorizeLink())
        let foreign = makeModel(hub: hub, browserSession: { _, _ in
            URL(string: "https://evil.example/lark-oauth?code=cd&state=st")!
        })
        await foreign.loadUpcoming()
        await foreign.requestCalendarGrant()
        await foreign.openGrantBrowser()
        #expect(foreign.grantError != nil)
        #expect(hub.sent("POST", Self.syncOAuthPath).isEmpty)
        guard case .needsGrant(false, nil, false, false) = foreign.calendarState else {
            Issue.record("Foreign callback must not complete, got \(foreign.calendarState)")
            return
        }

        // A matching path without code/error is a declined (empty) return, not a success.
        let hub2 = FakeHub()
        registerBrowserGrant(hub: hub2, link: browserAuthorizeLink())
        let empty = makeModel(hub: hub2, browserSession: { _, _ in larkCallback("state=s1") })
        await empty.loadUpcoming()
        await empty.requestCalendarGrant()
        await empty.openGrantBrowser()
        #expect(empty.grantError != nil)
        #expect(hub2.sent("POST", Self.syncOAuthPath).isEmpty)
    }

    @Test func browserGrantExchangeFailureReturnsToAllowWithError() async throws {
        let hub = FakeHub()
        registerBrowserGrant(hub: hub, link: browserAuthorizeLink())
        hub.on("POST", Self.syncOAuthPath) { _ in
            throw APIError(status: 500, message: "boom", rawBody: Data("{}".utf8))
        }
        let model = makeModel(hub: hub, browserSession: { _, _ in larkCallback("code=cd&state=st") })
        await model.loadUpcoming()
        await model.requestCalendarGrant()

        await model.openGrantBrowser()

        #expect(model.grantError != nil)
        guard case .needsGrant(false, nil, false, false) = model.calendarState else {
            Issue.record("Failed exchange must return to Allow, got \(model.calendarState)")
            return
        }
    }

    /// Suspends the browser session until the test switches hubs, then lets the stale callback land.
    private actor BrowserGate {
        private var continuation: CheckedContinuation<Void, Never>?
        func wait() async {
            await withCheckedContinuation { continuation in self.continuation = continuation }
        }
        func release() {
            continuation?.resume()
            continuation = nil
        }
    }

    @Test func browserGrantAfterHubSwitchDiscardsStaleCallback() async throws {
        let hub = FakeHub()
        registerBrowserGrant(hub: hub, link: browserAuthorizeLink())
        let gate = BrowserGate()
        var scopeValue: String? = "hub-a"
        let model = makeModel(hub: hub, scope: { scopeValue }, browserSession: { _, _ in
            await gate.wait()
            return larkCallback("code=cd&state=st")
        })
        await model.loadUpcoming()
        await model.requestCalendarGrant()

        let task = Task { await model.openGrantBrowser() }
        for _ in 0..<30 { await Task.yield() }

        scopeValue = "hub-b"
        model.syncHubState()
        await gate.release()
        await task.value

        #expect(hub.sent("POST", Self.syncOAuthPath).isEmpty)
        #expect(model.calendarState == .idle)
        #expect(model.grantError == nil)
    }

    @Test func deviceCodeGrantNeverUsesTheInAppBrowser() async throws {
        let hub = FakeHub()
        let deviceLink = "https://accounts.example.com/oauth/v1/device/verify?user_code=ABCD-EFGH"
        var sentRedirect: String?
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        hub.on("POST", Self.calendarGrantPath) { request in
            sentRedirect = (try? jsonBody(request))?["redirect_uri"] as? String
            return grantLinkJSON(deviceLink)
        }
        var sessionCalls = 0
        let model = makeModel(hub: hub, browserSession: { _, _ in
            sessionCalls += 1
            return larkCallback("code=cd&state=st")
        })
        await model.loadUpcoming()
        await model.requestCalendarGrant()
        #expect(sentRedirect == "\(Self.hubOrigin)/lark-oauth")
        guard case .needsGrant(true, let link?, _, _) = model.calendarState else {
            Issue.record("Expected device-code pending link, got \(model.calendarState)")
            return
        }
        #expect(model.grantUsesBrowser(link) == false)
        await model.openGrantBrowser()
        #expect(sessionCalls == 0)
        #expect(hub.sent("POST", Self.syncOAuthPath).isEmpty)
    }

    @Test func browserRedirectMatchingIsStrictAboutHostAndPath() {
        let expected = "\(Self.hubOrigin)/lark-oauth"
        let make = { (redirect: String) -> URL in
            var c = URLComponents(string: "https://accounts.example.com/authorize")!
            c.queryItems = [URLQueryItem(name: "redirect_uri", value: redirect)]
            return c.url!
        }
        #expect(LarkMeetingJoinRules.browserOAuthRedirect(in: make(expected), expectedRedirect: expected) == expected)
        #expect(LarkMeetingJoinRules.browserOAuthRedirect(
            in: make("https://other.example/lark-oauth"), expectedRedirect: expected) == nil)
        #expect(LarkMeetingJoinRules.browserOAuthRedirect(
            in: make("\(Self.hubOrigin)/lark-oauth/extra"), expectedRedirect: expected) == nil)
        #expect(LarkMeetingJoinRules.browserOAuthRedirect(
            in: URL(string: "https://accounts.example.com/device?user_code=1")!,
            expectedRedirect: expected) == nil)
    }

    // MARK: Structured manual calendar-grant redirect guidance (Issue #39762)

    private func manualGrantData(_ object: [String: Any]) -> Data {
        try! JSONSerialization.data(withJSONObject: object, options: [.sortedKeys, .withoutEscapingSlashes])
    }

    /// Throws a 503 `lark_calendar_grant_unavailable` refusal carrying the manual-redirect fields.
    private func registerManualGrant(hub: FakeHub, object: [String: Any]? = nil) {
        let payload: [String: Any] = object ?? [
            "error": "Add the callback address in the app settings first.",
            "code": "lark_calendar_grant_unavailable",
            "manual": true,
            "redirect_uri": "\(Self.hubOrigin)/lark-oauth",
            "console_url": "https://console.example.com/app",
            "authorize_url": "https://accounts.example.com/open-apis/authen/v1/authorize?state=one-time-state"
        ]
        hub.on("POST", Self.calendarGrantPath) { _ in
            let data = manualGrantData(payload)
            throw APIError(status: 503,
                           message: payload["error"] as? String ?? "",
                           fields: ["code": payload["code"] as? String ?? "lark_calendar_grant_unavailable"],
                           rawBody: data)
        }
    }

    @Test func manualGrantDecodesAllFieldsAndRedactsTheOAuthState() throws {
        let json = #"""
        {"error":"Add the callback address first.","code":"lark_calendar_grant_unavailable",
         "manual":true,"redirect_uri":"https://fake.invalid/lark-oauth",
         "console_url":"https://console.example.com/app",
         "authorize_url":"https://accounts.example.com/authorize?state=secret-state"}
        """#
        let error = try JSONDecoder().decode(LarkMeetingJoinError.self, from: Data(json.utf8))
        let grant = try #require(LarkMeetingJoinRules.manualCalendarGrant(from: error))
        #expect(grant.message == "Add the callback address first.")
        #expect(grant.redirectURI == "https://fake.invalid/lark-oauth")
        #expect(grant.consoleURL?.absoluteString == "https://console.example.com/app")
        #expect(grant.authorizeURL?.query == "state=secret-state")
        // The one-time OAuth state must never appear in a debug description/log mirror.
        #expect(!String(describing: grant).contains("secret-state"))
        #expect(!String(describing: LarkCalendarState.manualGrant(grant)).contains("secret-state"))
    }

    @Test func manualGrantKeepsMissingOptionalFields() throws {
        let json = #"{"error":"Set it in the console.","code":"lark_calendar_grant_unavailable","manual":true,"redirect_uri":"https://fake.invalid/lark-oauth"}"#
        let error = try JSONDecoder().decode(LarkMeetingJoinError.self, from: Data(json.utf8))
        let grant = try #require(LarkMeetingJoinRules.manualCalendarGrant(from: error))
        #expect(grant.redirectURI == "https://fake.invalid/lark-oauth")
        #expect(grant.consoleURL == nil)
        #expect(grant.authorizeURL == nil)
    }

    @Test func manualGrantAcceptsAMessageOnlyWhenFieldsAreAbsent() throws {
        let json = #"{"error":"Set it in the console.","code":"lark_calendar_grant_unavailable","manual":true}"#
        let error = try JSONDecoder().decode(LarkMeetingJoinError.self, from: Data(json.utf8))
        let grant = try #require(LarkMeetingJoinRules.manualCalendarGrant(from: error))
        #expect(grant.message == "Set it in the console.")
        #expect(grant.redirectURI == nil && grant.consoleURL == nil && grant.authorizeURL == nil)
    }

    @Test func nonManualAndMissingManualFieldKeepTheLegacyFallback() throws {
        for json in [
            #"{"error":"Not available here.","code":"lark_calendar_grant_unavailable","manual":false}"#,
            #"{"error":"Not available here.","code":"lark_calendar_grant_unavailable"}"#
        ] {
            let error = try JSONDecoder().decode(LarkMeetingJoinError.self, from: Data(json.utf8))
            #expect(LarkMeetingJoinRules.manualCalendarGrant(from: error) == nil)
        }
    }

    @Test func safeHTTPURLAllowsHttpAndHttpsButRejectsUnsafeValues() {
        #expect(LarkMeetingJoinRules.safeHTTPURL("https://console.example.com/app")?.host == "console.example.com")
        #expect(LarkMeetingJoinRules.safeHTTPURL("http://console.example.com/console")?.scheme == "http")
        #expect(LarkMeetingJoinRules.safeHTTPURL("javascript:alert(1)") == nil)
        #expect(LarkMeetingJoinRules.safeHTTPURL("ftp://console.example.com") == nil)
        #expect(LarkMeetingJoinRules.safeHTTPURL("https://user@console.example.com") == nil)
        #expect(LarkMeetingJoinRules.safeHTTPURL("https://console.example.com\\@evil.example") == nil)
        #expect(LarkMeetingJoinRules.safeHTTPURL(nil) == nil)
        #expect(LarkMeetingJoinRules.safeHTTPURL("   ") == nil)
    }

    @Test func manualGrantDropsUnsafeRedirectConsoleAndAuthorizeURLs() throws {
        let json = #"""
        {"code":"lark_calendar_grant_unavailable","manual":true,
         "redirect_uri":"javascript:alert(1)",
         "console_url":"https://user@console.example.com",
         "authorize_url":"https://evil.example\\@accounts.example/auth?state=s"}
        """#
        let error = try JSONDecoder().decode(LarkMeetingJoinError.self, from: Data(json.utf8))
        // Every address is invalid, so nothing actionable remains and the legacy fallback applies.
        #expect(LarkMeetingJoinRules.manualCalendarGrant(from: error) == nil)
    }

    @Test func manualGrantUnavailableEntersStructuredStateWithServerMessage() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        registerManualGrant(hub: hub)
        let model = makeModel(hub: hub)
        await model.loadUpcoming()
        await model.requestCalendarGrant()
        guard case .manualGrant(let grant) = model.calendarState else {
            Issue.record("Expected manualGrant state, got \(model.calendarState)")
            return
        }
        #expect(grant.message == "Add the callback address in the app settings first.")
        #expect(grant.redirectURI == "\(Self.hubOrigin)/lark-oauth")
        #expect(grant.consoleURL?.absoluteString == "https://console.example.com/app")
        #expect(grant.authorizeURL?.absoluteString.hasPrefix("https://accounts.example.com/") == true)
        #expect(model.grantError == nil)
    }

    @Test func manualFalseAndAbsentStayOnLegacyUnavailable() async throws {
        for manual in [false, nil] {
            let hub = FakeHub()
            hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
            var payload: [String: Any] = [
                "error": "Not available here.",
                "code": "lark_calendar_grant_unavailable"
            ]
            if let manual { payload["manual"] = manual }
            registerManualGrant(hub: hub, object: payload)
            let model = makeModel(hub: hub)
            await model.loadUpcoming()
            await model.requestCalendarGrant()
            #expect(model.calendarState == .unavailable)
        }
    }

    @Test func continueManualGrantOpensInAppBrowserCompletesOAuthAndRefreshes() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        registerManualGrant(hub: hub)
        hub.on("POST", Self.syncOAuthPath) { request in
            let body = try jsonBody(request)
            #expect(body["code"] as? String == "cd")
            #expect(body["state"] as? String == "st")
            return Data("{}".utf8)
        }
        var seenURL: URL?
        var seenRedirect: String?
        let model = makeModel(hub: hub, browserSession: { url, redirect in
            seenURL = url
            seenRedirect = redirect
            return larkCallback("code=cd&state=st")
        })
        await model.loadUpcoming()
        await model.requestCalendarGrant()
        guard case .manualGrant(let grant) = model.calendarState else {
            Issue.record("Expected manualGrant, got \(model.calendarState)")
            return
        }

        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming"))
        await model.continueManualGrant()

        #expect(seenURL == grant.authorizeURL)
        #expect(seenRedirect == "\(Self.hubOrigin)/lark-oauth")
        #expect(hub.sent("POST", Self.calendarGrantPath).count == 1, "must not re-request when authorize_url exists")
        #expect(hub.sent("POST", Self.syncOAuthPath).count == 1)
        let reads = hub.sent("GET", "/api/v1/meetings/lark/upcoming")
        #expect(reads.count == 2, "initial read plus refresh after OAuth completion")
        guard case .ready = model.calendarState else {
            Issue.record("Expected schedule refreshed to ready, got \(model.calendarState)")
            return
        }
    }

    @Test func continueManualGrantWithoutAuthorizeURLReRequestsGrant() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        var calls = 0
        hub.on("POST", Self.calendarGrantPath) { _ in
            calls += 1
            if calls == 1 {
                let data = manualGrantData([
                    "error": "Add the callback address first.",
                    "code": "lark_calendar_grant_unavailable",
                    "manual": true,
                    "redirect_uri": "\(Self.hubOrigin)/lark-oauth",
                    "console_url": "https://console.example.com/app"
                ])
                throw APIError(status: 503, message: "Add the callback address first.",
                               fields: ["code": "lark_calendar_grant_unavailable"], rawBody: data)
            }
            return grantLinkJSON(browserAuthorizeLink())
        }
        let model = makeModel(hub: hub)
        await model.loadUpcoming()
        await model.requestCalendarGrant()
        #expect(calls == 1)
        guard case .manualGrant = model.calendarState else {
            Issue.record("Expected manualGrant, got \(model.calendarState)")
            return
        }
        await model.continueManualGrant()
        #expect(calls == 2, "missing authorize_url triggers a fresh grant request")
        guard case .needsGrant(true, let link?, false, false) = model.calendarState else {
            Issue.record("Expected a new grant link pending, got \(model.calendarState)")
            return
        }
        #expect(link.absoluteString == browserAuthorizeLink())
    }

    @Test func continueManualGrantCancelStaysOnCardWithoutError() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        registerManualGrant(hub: hub)
        let model = makeModel(hub: hub, browserSession: { _, _ in
            throw ASWebAuthenticationSessionError(.canceledLogin)
        })
        await model.loadUpcoming()
        await model.requestCalendarGrant()
        await model.continueManualGrant()
        #expect(model.grantError == nil)
        guard case .manualGrant = model.calendarState else {
            Issue.record("Cancellation must keep the manual card, got \(model.calendarState)")
            return
        }
        #expect(hub.sent("POST", Self.syncOAuthPath).isEmpty)
    }

    @Test func continueManualGrantDeclinedKeepsCardAndShowsError() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        registerManualGrant(hub: hub)
        let model = makeModel(hub: hub, browserSession: { _, _ in
            larkCallback("error=access_denied&state=one-time-state")
        })
        await model.loadUpcoming()
        await model.requestCalendarGrant()
        await model.continueManualGrant()
        #expect(model.grantError != nil)
        guard case .manualGrant = model.calendarState else {
            Issue.record("Declined authorization must keep the manual card, got \(model.calendarState)")
            return
        }
        #expect(hub.sent("POST", Self.syncOAuthPath).isEmpty)
    }

    @Test func manualGrantResponseAfterHubSwitchIsDiscarded() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        let gate = BrowserGate()
        var scopeValue: String? = "hub-a"
        hub.onAsync("POST", Self.calendarGrantPath) { _ in
            await gate.wait()
            let data = manualGrantData([
                "error": "Add the callback address first.",
                "code": "lark_calendar_grant_unavailable",
                "manual": true,
                "redirect_uri": "\(Self.hubOrigin)/lark-oauth"
            ])
            throw APIError(status: 503, message: "Add the callback address first.",
                           fields: ["code": "lark_calendar_grant_unavailable"], rawBody: data)
        }
        let model = makeModel(hub: hub, scope: { scopeValue })
        await model.loadUpcoming()
        let task = Task { await model.requestCalendarGrant() }
        for _ in 0..<30 { await Task.yield() }

        scopeValue = "hub-b"
        model.syncHubState()
        await gate.release()
        await task.value

        #expect(model.calendarState == .idle)
        #expect(model.grantError == nil)
    }

    // MARK: Manual grant survival through quiet refreshes and link recovery

    @Test func quietUpcomingRefreshPreservesManualGrantWithCallbackAndLink() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        registerManualGrant(hub: hub)
        let model = makeModel(hub: hub)
        await model.loadUpcoming()
        await model.requestCalendarGrant()
        guard case .manualGrant(let before) = model.calendarState else {
            Issue.record("Expected manualGrant, got \(model.calendarState)")
            return
        }

        // Returning from Feishu app settings triggers a quiet refresh; the hub still reports the grant unfinished.
        await model.loadUpcoming(quiet: true)

        guard case .manualGrant(let grant) = model.calendarState else {
            Issue.record("Quiet refresh must preserve the manual grant, got \(model.calendarState)")
            return
        }
        #expect(grant.message == before.message)
        #expect(grant.redirectURI == before.redirectURI)
        #expect(grant.consoleURL == before.consoleURL)
        #expect(grant.authorizeURL == before.authorizeURL)
        #expect(model.grantError == nil)
    }

    @Test func quietUpcomingRefreshSwitchesManualGrantToReady() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        registerManualGrant(hub: hub)
        let model = makeModel(hub: hub)
        await model.loadUpcoming()
        await model.requestCalendarGrant()

        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming"))
        await model.loadUpcoming(quiet: true)

        guard case .ready = model.calendarState else {
            Issue.record("Completed grant must switch the manual card to ready, got \(model.calendarState)")
            return
        }
    }

    @Test func quietUpcomingRefreshSwitchesManualGrantToPendingLink() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        registerManualGrant(hub: hub)
        let model = makeModel(hub: hub)
        await model.loadUpcoming()
        await model.requestCalendarGrant()

        let pendingJSON = #"{"calendar":"needs_grant","events":[],"grant_pending":true,"grant_link":"https://accounts.example.com/oauth/v1/device/verify?user_code=ABCD-EFGH"}"#
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: pendingJSON)
        await model.loadUpcoming(quiet: true)

        guard case .needsGrant(true, let link?, false, false) = model.calendarState else {
            Issue.record("A pending grant link must replace the manual card, got \(model.calendarState)")
            return
        }
        #expect(link.absoluteString == "https://accounts.example.com/oauth/v1/device/verify?user_code=ABCD-EFGH")
    }

    @Test func nonQuietUpcomingRefreshReplacesManualGrant() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        registerManualGrant(hub: hub)
        let model = makeModel(hub: hub)
        await model.loadUpcoming()
        await model.requestCalendarGrant()

        await model.loadUpcoming(quiet: false)

        guard case .needsGrant(false, nil, false, false) = model.calendarState else {
            Issue.record("An explicit refresh must replace the manual card, got \(model.calendarState)")
            return
        }
    }

    @Test func manualGrantDeclineDropsConsumedAuthorizeURLButKeepsGuidanceAndReissuesLink() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        var grantCalls = 0
        hub.on("POST", Self.calendarGrantPath) { _ in
            grantCalls += 1
            if grantCalls == 1 {
                let data = manualGrantData([
                    "error": "Add the callback address in the app settings first.",
                    "code": "lark_calendar_grant_unavailable",
                    "manual": true,
                    "redirect_uri": "\(Self.hubOrigin)/lark-oauth",
                    "console_url": "https://console.example.com/app",
                    "authorize_url": "https://accounts.example.com/open-apis/authen/v1/authorize?state=one-time-state"
                ])
                throw APIError(status: 503, message: "Add the callback address in the app settings first.",
                               fields: ["code": "lark_calendar_grant_unavailable"], rawBody: data)
            }
            return grantLinkJSON(browserAuthorizeLink())
        }
        let model = makeModel(hub: hub, browserSession: { _, _ in
            larkCallback("error=access_denied&state=one-time-state")
        })
        await model.loadUpcoming()
        await model.requestCalendarGrant()
        await model.continueManualGrant()

        #expect(model.grantError != nil)
        guard case .manualGrant(let grant) = model.calendarState else {
            Issue.record("Declined authorization must keep the manual card, got \(model.calendarState)")
            return
        }
        #expect(grant.authorizeURL == nil, "The consumed authorize URL must be cleared so a new link can be requested")
        #expect(grant.redirectURI == "\(Self.hubOrigin)/lark-oauth")
        #expect(grant.consoleURL?.absoluteString == "https://console.example.com/app")
        #expect(grant.message == "Add the callback address in the app settings first.")

        // The card now offers a fresh link; continuing re-requests instead of opening the dead URL.
        await model.continueManualGrant()
        #expect(grantCalls == 2)
        guard case .needsGrant(true, let link?, false, false) = model.calendarState else {
            Issue.record("A fresh grant link should be pending after retry, got \(model.calendarState)")
            return
        }
        #expect(link.absoluteString == browserAuthorizeLink())
    }

    @Test func manualGrantExchangeFailureDropsAuthorizeURL() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        registerManualGrant(hub: hub)
        hub.on("POST", Self.syncOAuthPath) { _ in
            throw APIError(status: 500, message: "The authorization state was rejected.",
                           fields: ["code": "lark_oauth_state_invalid"], rawBody: Data())
        }
        let model = makeModel(hub: hub, browserSession: { _, _ in
            larkCallback("code=cd&state=st")
        })
        await model.loadUpcoming()
        await model.requestCalendarGrant()
        await model.continueManualGrant()

        #expect(model.grantError != nil)
        guard case .manualGrant(let grant) = model.calendarState else {
            Issue.record("Failed exchange must keep the manual card, got \(model.calendarState)")
            return
        }
        #expect(grant.authorizeURL == nil, "A rejected exchange consumes the one-time state; the link must not be reused")
        #expect(grant.redirectURI == "\(Self.hubOrigin)/lark-oauth")
        #expect(grant.consoleURL != nil)
    }

    @Test func canceledManualBrowserKeepsUnconsumedAuthorizeURL() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        registerManualGrant(hub: hub)
        let model = makeModel(hub: hub, browserSession: { _, _ in
            throw ASWebAuthenticationSessionError(.canceledLogin)
        })
        await model.loadUpcoming()
        await model.requestCalendarGrant()
        await model.continueManualGrant()

        #expect(model.grantError == nil)
        guard case .manualGrant(let grant) = model.calendarState else {
            Issue.record("Cancellation must keep the manual card, got \(model.calendarState)")
            return
        }
        #expect(grant.authorizeURL?.query == "state=one-time-state",
                "Closing the browser sends no callback, so the unconsumed state stays usable")
    }

    @Test func expiredManualAuthorizeLinkIsDroppedOnQuietRefreshAndReissued() async throws {
        let clock = FakeClock()
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        var grantCalls = 0
        hub.on("POST", Self.calendarGrantPath) { _ in
            grantCalls += 1
            if grantCalls == 1 {
                let data = manualGrantData([
                    "error": "Add the callback address in the app settings first.",
                    "code": "lark_calendar_grant_unavailable",
                    "manual": true,
                    "redirect_uri": "\(Self.hubOrigin)/lark-oauth",
                    "console_url": "https://console.example.com/app",
                    "authorize_url": "https://accounts.example.com/open-apis/authen/v1/authorize?state=expiring"
                ])
                throw APIError(status: 503, message: "Add the callback address in the app settings first.",
                               fields: ["code": "lark_calendar_grant_unavailable"], rawBody: data)
            }
            return grantLinkJSON(browserAuthorizeLink())
        }
        var browserOpened = false
        let model = makeModel(hub: hub, clock: clock, browserSession: { _, _ in
            browserOpened = true
            return larkCallback("code=cd&state=st")
        })
        await model.loadUpcoming()
        await model.requestCalendarGrant()

        // The hub's one-time authorize state outlives its 10-minute window.
        clock.now = clock.now.addingTimeInterval(LarkMeetingJoinRules.grantPollWindow + 1)
        await model.loadUpcoming(quiet: true)

        guard case .manualGrant(let grant) = model.calendarState else {
            Issue.record("Quiet refresh must keep the manual card, got \(model.calendarState)")
            return
        }
        #expect(grant.authorizeURL == nil, "An expired link must be dropped while the callback guidance stays")
        #expect(grant.redirectURI == "\(Self.hubOrigin)/lark-oauth")

        await model.continueManualGrant()
        #expect(browserOpened == false, "Must not open the expired link")
        #expect(grantCalls == 2)
        guard case .needsGrant(true, let link?, false, false) = model.calendarState else {
            Issue.record("A fresh link should be issued after expiry, got \(model.calendarState)")
            return
        }
        #expect(link.absoluteString == browserAuthorizeLink())
    }

    @Test func expiredManualAuthorizeLinkOnContinueRequestsFreshLink() async throws {
        let clock = FakeClock()
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        var grantCalls = 0
        hub.on("POST", Self.calendarGrantPath) { _ in
            grantCalls += 1
            if grantCalls == 1 {
                let data = manualGrantData([
                    "error": "Add the callback address first.",
                    "code": "lark_calendar_grant_unavailable",
                    "manual": true,
                    "redirect_uri": "\(Self.hubOrigin)/lark-oauth",
                    "authorize_url": "https://accounts.example.com/open-apis/authen/v1/authorize?state=expiring"
                ])
                throw APIError(status: 503, message: "Add the callback address first.",
                               fields: ["code": "lark_calendar_grant_unavailable"], rawBody: data)
            }
            return grantLinkJSON(browserAuthorizeLink())
        }
        var browserOpened = false
        let model = makeModel(hub: hub, clock: clock, browserSession: { _, _ in
            browserOpened = true
            return larkCallback("code=cd&state=st")
        })
        await model.loadUpcoming()
        await model.requestCalendarGrant()

        clock.now = clock.now.addingTimeInterval(LarkMeetingJoinRules.grantPollWindow + 1)
        await model.continueManualGrant()

        #expect(browserOpened == false)
        #expect(grantCalls == 2)
        guard case .needsGrant(true, let link?, false, false) = model.calendarState else {
            Issue.record("Expired link must be replaced with a fresh request, got \(model.calendarState)")
            return
        }
        #expect(link.absoluteString == browserAuthorizeLink())
    }

    @Test func manualGrantGuidanceDependsOnAValidCallbackAddress() {
        #expect(LarkMeetingJoinRules.manualGrantGuidance(
            redirectURI: "https://fake.invalid/lark-oauth") == .callbackAddress)
        #expect(LarkMeetingJoinRules.manualGrantGuidance(redirectURI: nil) == .generic)
        #expect(LarkMeetingJoinRules.manualGrantGuidance(redirectURI: "   ") == .generic)
        #expect(LarkMeetingJoinRules.manualGrantGuidance(
            redirectURI: "javascript:alert(1)") == .generic)
    }

    @Test func messageOnlyManualGrantEntersStateWithoutCallbackAddress() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        hub.on("POST", Self.calendarGrantPath) { _ in
            let data = manualGrantData([
                "error": "Set it in the console.",
                "code": "lark_calendar_grant_unavailable",
                "manual": true
            ])
            throw APIError(status: 503, message: "Set it in the console.",
                           fields: ["code": "lark_calendar_grant_unavailable"], rawBody: data)
        }
        let model = makeModel(hub: hub)
        await model.loadUpcoming()
        await model.requestCalendarGrant()

        guard case .manualGrant(let grant) = model.calendarState else {
            Issue.record("A message-only manual refusal must still show guidance, got \(model.calendarState)")
            return
        }
        #expect(grant.redirectURI == nil)
        #expect(grant.consoleURL == nil)
        #expect(grant.authorizeURL == nil)
        #expect(grant.message == "Set it in the console.")
        #expect(LarkMeetingJoinRules.manualGrantGuidance(redirectURI: grant.redirectURI) == .generic)
    }

    // MARK: State mapping from retryable and action (never reason)

    @Test func failureAffordancesComeStrictlyFromRetryableAndAction() async throws {
        let hub = FakeHub()
        let model = makeModel(hub: hub)

        // 1. failed_password -> retryable=true, action=password; retrying requires password and sends it.
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("failed_password"))
        await model.join(meetingNo: "https://vc.feishu.cn/j/123456789")
        guard case .failed(let pwMsg, true, .password, false, nil, false) = model.status?.phase else {
            Issue.record("Expected failed_password state, got \(String(describing: model.status))")
            return
        }
        #expect(pwMsg == "This meeting needs a password.")
        // Empty password does not retry.
        await model.retryFailed(password: "   ")
        #expect(hub.sent("POST", "/api/v1/meetings/lark/join").count == 1)

        // Supplying password retries and succeeds.
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("joined"))
        await model.retryFailed(password: "2468")
        #expect(hub.sent("POST", "/api/v1/meetings/lark/join").count == 2)
        let secondReqBody = try #require(hub.sent("POST", "/api/v1/meetings/lark/join").last?.body)
        let decodedReq = try JSONDecoder().decode(LarkMeetingJoinRequest.self, from: secondReqBody)
        #expect(decodedReq.meetingNo == "https://vc.feishu.cn/j/123456789")
        #expect(decodedReq.password == "2468")
        guard case .joined(let rid) = model.status?.phase else {
            Issue.record("Expected joined after password retry, got \(String(describing: model.status))")
            return
        }
        #expect(rid.rawValue == "5f0c6d3e-7a91-5b2e-8c44-1f2e3d4c5b6a")
        #expect(model.status?.shouldAutoOpen == true)

        // 2. failed_no_permission -> retryable=true, action=enable_permissions; configure handles apply_url & console_url.
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("failed_no_permission"))
        await model.join(meetingNo: "123456789")
        guard case .failed(_, true, .enablePermissions, false, nil, false) = model.status?.phase else {
            Issue.record("Expected failed_no_permission state, got \(String(describing: model.status))")
            return
        }
        hub.on("POST", "/api/v1/bots/feishu/meetings/configure",
               json: #"{"ok":false,"reason":"Admin review needed.","apply_url":"https://open.example.com/apply","console_url":"https://open.example.com/console"}"#)
        await model.enableMeetingPermissions()
        guard case .failed(_, true, .enablePermissions, false, let followUp?, false) = model.status?.phase else {
            Issue.record("Expected apply_url follow-up, got \(String(describing: model.status))")
            return
        }
        #expect(followUp.isApplyLink)
        #expect(followUp.url?.absoluteString == "https://open.example.com/apply")
        #expect(followUp.reason == "Admin review needed.")

        // Fallback to console_url when apply_url is absent.
        hub.on("POST", "/api/v1/bots/feishu/meetings/configure",
               json: #"{"ok":false,"reason":"Open the developer console.","console_url":"https://open.example.com/console"}"#)
        await model.enableMeetingPermissions()
        guard case .failed(_, true, .enablePermissions, false, let consoleFollowUp?, false) = model.status?.phase else {
            Issue.record("Expected console_url follow-up, got \(String(describing: model.status))")
            return
        }
        #expect(!consoleFollowUp.isApplyLink)
        #expect(consoleFollowUp.url?.absoluteString == "https://open.example.com/console")

        // Configure ok=true marks permissionsEnabled.
        hub.on("POST", "/api/v1/bots/feishu/meetings/configure", json: #"{"ok":true,"configured":true,"published":true}"#)
        await model.enableMeetingPermissions()
        guard case .failed(_, true, .enablePermissions, false, nil, true) = model.status?.phase else {
            Issue.record("Expected permissionsEnabled=true, got \(String(describing: model.status))")
            return
        }

        // 3. failed_not_found -> retryable=false, action=none; retryFailed is a no-op.
        let callsBeforeNotFound = hub.sent("POST", "/api/v1/meetings/lark/join").count
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("failed_not_found"))
        await model.join(meetingNo: "123456789")
        guard case .failed(_, false, .none, false, nil, false) = model.status?.phase else {
            Issue.record("Expected non-retryable failed_not_found, got \(String(describing: model.status))")
            return
        }
        await model.retryFailed()
        #expect(hub.sent("POST", "/api/v1/meetings/lark/join").count == callsBeforeNotFound + 1)

        // 4. failed_agents_not_allowed -> retryable=true, action=none.
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("failed_agents_not_allowed"))
        await model.join(meetingNo: "123456789")
        guard case .failed(_, true, .none, false, nil, false) = model.status?.phase else {
            Issue.record("Expected retryable failed_agents_not_allowed, got \(String(describing: model.status))")
            return
        }

        // 4b. failed_ai_summary_off -> the hub's words, retryable=true, action=none.
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("failed_ai_summary_off"))
        await model.join(meetingNo: "123456789")
        guard case .failed(_, true, .none, false, nil, false) = model.status?.phase else {
            Issue.record("Expected retryable failed_ai_summary_off, got \(String(describing: model.status))")
            return
        }

        // 5. Client never derives affordances from `reason`: even mismatched reason follows hub's retryable & action.
        hub.on("POST", "/api/v1/meetings/lark/join",
               json: #"{"state":"failed","reason":"password_required","message":"No retry.","retryable":false,"action":"none"}"#)
        await model.join(meetingNo: "123456789")
        guard case .failed(_, false, .none, false, nil, false) = model.status?.phase else {
            Issue.record("Client must obey retryable/action, not reason")
            return
        }
    }

    // MARK: Persistence without password & relaunch restoration

    @Test func waitingJoinPersistsExactProtocolFieldsWithoutPasswordAndRestoresOnRelaunch() async throws {
        let hub = FakeHub()
        let store = MemoryStore()
        let clock = FakeClock()
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("waiting"))
        let model = makeModel(hub: hub, store: store, clock: clock)

        let eventID = LarkCalendarEventID("a1b2c3d4-0000-4000-8000-000000000001_1765785600")
        await model.join(meetingNo: "123456789", eventID: eventID, title: "Weekly sync", isPrivate: true, password: "secret-pass-99")

        // Verify exact persisted JSON keys and that the password is NEVER stored.
        let cacheKey = LarkMeetingJoinRules.cacheKey(for: "hub-a")
        let rawBytes = try #require(store.records[cacheKey])
        let rawText = String(decoding: rawBytes, as: UTF8.self)
        #expect(!rawText.contains("secret-pass-99"), "Password must never be persisted")
        #expect(!rawText.contains("password"), "No password key in persisted payload")
        let dict = try #require(try JSONSerialization.jsonObject(with: rawBytes) as? [String: Any])
        #expect(Set(dict.keys) == ["recording_id", "name", "give_up_at", "meeting_no", "event_id"])
        #expect(dict["recording_id"] as? String == "0b7e3c52-9d1a-4f60-8e2b-6c5d4a3b2f10")
        #expect(dict["name"] as? String == "Weekly sync")
        #expect(dict["give_up_at"] as? String == "2026-12-15T03:00:00Z")
        #expect(dict["meeting_no"] as? String == "123456789")
        #expect(dict["event_id"] as? String == eventID.rawValue)

        // Private event title is never handed to local device recording (which shows on Lock Screen Live Activity).
        #expect(model.status?.localFallbackTitle == "")

        // Simulate app relaunch: fresh model restores persisted waiting join and immediately polls status.
        let joinID = "0b7e3c52-9d1a-4f60-8e2b-6c5d4a3b2f10"
        hub.on("GET", "/api/v1/meetings/lark/join/\(joinID)", json: try fixtureString("failed_agents_not_allowed"))
        let relaunched = makeModel(hub: hub, store: store, clock: clock)
        await relaunched.restoreIfNeeded()

        #expect(hub.sent("GET", "/api/v1/meetings/lark/join/\(joinID)").count == 1)
        #expect(store.records[cacheKey] == nil, "Cleared once status is no longer waiting")
        guard case .failed(_, true, .none, false, nil, false) = relaunched.status?.phase else {
            Issue.record("Expected retryable failure after restore poll, got \(String(describing: relaunched.status))")
            return
        }
        // Restored status keeps meeting_no + event_id for Try again (and keeps localFallbackTitle empty).
        #expect(relaunched.status?.localFallbackTitle == "")
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("joined"))
        await relaunched.retryFailed()
        let retryBody = try #require(hub.sent("POST", "/api/v1/meetings/lark/join").last?.body)
        let retryReq = try JSONDecoder().decode(LarkMeetingJoinRequest.self, from: retryBody)
        #expect(retryReq.meetingNo == "123456789")
        #expect(retryReq.eventId == eventID)
        #expect(retryReq.password == nil)
    }

    // MARK: Polling cadence, cancel, and lost-state rule (404 -> GET /api/v1/kb/recordings/{id})

    @Test func waitingPollCadenceAndCancelViaRecordingStop() async throws {
        let hub = FakeHub()
        let store = MemoryStore()
        let clock = FakeClock()
        let joinID = "0b7e3c52-9d1a-4f60-8e2b-6c5d4a3b2f10"
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("waiting"))
        hub.on("GET", "/api/v1/meetings/lark/join/\(joinID)", json: try fixtureString("waiting"))
        let model = makeModel(hub: hub, store: store, clock: clock)

        await model.join(meetingNo: "123456789", title: "Weekly sync")
        #expect(model.isWaiting)

        let joinedJSON = try fixtureString("joined")
        clock.onSleep = { count, _ in
            if count == 2 {
                hub.on("GET", "/api/v1/meetings/lark/join/\(joinID)", json: joinedJSON)
            }
        }
        await model.runWaitingPollLoop(pollImmediately: true)
        #expect(clock.sleeps == [.seconds(15), .seconds(15)])
        #expect(hub.sent("GET", "/api/v1/meetings/lark/join/\(joinID)").count == 3)
        guard case .joined(let finalID) = model.status?.phase else {
            Issue.record("Expected joined after poll transition, got \(String(describing: model.status))")
            return
        }
        #expect(finalID.rawValue == "5f0c6d3e-7a91-5b2e-8c44-1f2e3d4c5b6a")
        #expect(store.records.isEmpty)

        // Cancel a waiting join through POST /api/v1/recordings/{id}/stop.
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("waiting"))
        hub.on("POST", "/api/v1/recordings/\(joinID)/stop", json: #"{"state":"ended"}"#)
        await model.join(meetingNo: "123456789", title: "Weekly sync")
        #expect(model.isWaiting)
        await model.cancelWaiting()
        #expect(hub.sent("POST", "/api/v1/recordings/\(joinID)/stop").count == 1)
        #expect(model.status == nil)
        #expect(store.records.isEmpty)
    }

    @Test func lostStateOn404OpensRecordingOn200AndDropsCardOn404() async throws {
        let hub = FakeHub()
        let store = MemoryStore()
        let joinID = "0b7e3c52-9d1a-4f60-8e2b-6c5d4a3b2f10"
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("waiting"))
        let notFoundErr = APIError(
            status: 404,
            message: "Join not found.",
            fields: ["code": "join_not_found"],
            rawBody: Data(#"{"error":"Join not found.","code":"join_not_found"}"#.utf8)
        )
        hub.on("GET", "/api/v1/meetings/lark/join/\(joinID)") { _ in throw notFoundErr }

        // Case 1: GET /api/v1/kb/recordings/{id} returns 200 -> bot joined, open recording.
        hub.on("GET", "/api/v1/kb/recordings/\(joinID)", json: #"{"detail":{"id":"\#(joinID)"}}"#)
        let model = makeModel(hub: hub, store: store)
        await model.join(meetingNo: "123456789", title: "Weekly sync")
        await model.pollJoinStatus()
        #expect(hub.sent("GET", "/api/v1/kb/recordings/\(joinID)").count == 1)
        guard case .joined(let rid) = model.status?.phase else {
            Issue.record("Expected joined on lost-state 200, got \(String(describing: model.status))")
            return
        }
        #expect(rid.rawValue == joinID)
        #expect(model.status?.shouldAutoOpen == true)
        #expect(store.records.isEmpty)
        let opened = model.consumeAutoOpen()
        #expect(opened?.id == joinID && opened?.name == "Weekly sync")
        #expect(model.consumeAutoOpen() == nil)

        // Case 2: GET /api/v1/kb/recordings/{id} returns 404 -> bot never got in, drop card.
        hub.on("GET", "/api/v1/kb/recordings/\(joinID)") { _ in throw APIError(status: 404, message: "not found") }
        await model.join(meetingNo: "123456789", title: "Weekly sync")
        await model.pollJoinStatus()
        #expect(model.status == nil)
        #expect(store.records.isEmpty)

        // Case 3: GET /api/v1/kb/recordings/{id} returns 503 -> transient error keeps waiting card.
        hub.on("GET", "/api/v1/kb/recordings/\(joinID)") { _ in throw APIError(status: 503, message: "offline") }
        await model.join(meetingNo: "123456789", title: "Weekly sync")
        await model.pollJoinStatus()
        #expect(model.isWaiting)
    }

    @Test func invalidMeetingNoRefusalIsNonRetryable() async throws {
        let hub = FakeHub()
        let err = try apiError(status: 400, fixture: "error_invalid_number")
        hub.on("POST", "/api/v1/meetings/lark/join") { _ in throw err }
        let model = makeModel(hub: hub)

        await model.join(meetingNo: "123456789")
        guard case .failed(let msg, false, .none, false, nil, false) = model.status?.phase else {
            Issue.record("Expected non-retryable failed card for invalid_meeting_no, got \(String(describing: model.status))")
            return
        }
        #expect(msg == "Enter the 9-digit meeting number, or paste the meeting link.")
        #expect(model.isOffered)
    }

    // MARK: Review-round edge cases (cross-hub, cancel 404, grant race, revocation, timeout, NBSP, encoding)

    @Test func hubSwitchDiscardsInFlightResponsesAndSeparatesCaches() async throws {
        let hub = FakeHub()
        let store = MemoryStore()
        var currentScope: String? = "hub-a"
        let model = makeModel(hub: hub, scope: { currentScope }, store: store)

        var releaseJoin: CheckedContinuation<Void, Never>?
        let waitingJSON = try fixtureString("waiting")
        hub.onAsync("POST", "/api/v1/meetings/lark/join") { _ in
            await withCheckedContinuation { releaseJoin = $0 }
            return Data(waitingJSON.utf8)
        }

        let joinTask = Task { await model.join(meetingNo: "123456789", title: "Hub A Sync") }
        for _ in 0..<200 where releaseJoin == nil { try await Task.sleep(for: .milliseconds(5)) }

        // Switch to Hub B while Hub A's join request is still in flight.
        currentScope = "hub-b"
        model.syncHubState()
        #expect(model.status == nil)

        // Hub A's response returns late: MUST be discarded and MUST NOT touch Hub B's status or cache!
        releaseJoin?.resume()
        await joinTask.value
        #expect(model.status == nil)
        #expect(store.records[LarkMeetingJoinRules.cacheKey(for: "hub-b")] == nil)
        #expect(store.records[LarkMeetingJoinRules.cacheKey(for: "hub-a")] == nil)

        // Default hub ("") vs unpaired (nil) are distinct; forget(groups:) clears cache and in-memory state.
        currentScope = ""
        model.syncHubState()
        hub.onAsync("POST", "/api/v1/meetings/lark/join") { _ in Data(waitingJSON.utf8) }
        await model.join(meetingNo: "123456789", title: "Default Hub Meeting")
        let defaultKey = LarkMeetingJoinRules.cacheKey(for: "")
        #expect(model.isWaiting)
        #expect(store.records[defaultKey] != nil)

        // Unpair default hub: forget(groups: [""]) removes persisted wait and clears in-memory state.
        currentScope = nil
        model.forget(groups: [""])
        #expect(model.status == nil)
        #expect(store.records[defaultKey] == nil)
        #expect(!model.isOffered)

        // Re-pairing a new default hub starts completely clean.
        currentScope = ""
        await model.restoreIfNeeded()
        #expect(model.status == nil)
    }

    @Test func cancelWaitingHandles404RecordingNotFoundWithoutStuckError() async throws {
        let hub = FakeHub()
        let store = MemoryStore()
        let joinID = "0b7e3c52-9d1a-4f60-8e2b-6c5d4a3b2f10"
        let notFoundStop = APIError(
            status: 404,
            message: "Recording not found.",
            fields: ["code": "recording_not_found"],
            rawBody: Data(#"{"error":"Recording not found.","code":"recording_not_found"}"#.utf8)
        )
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("waiting"))
        hub.on("POST", "/api/v1/recordings/\(joinID)/stop") { _ in throw notFoundStop }

        // Case 1: Stop 404 -> poll sees failed (e.g. timed out in background) -> shows failed card & clears cache.
        hub.on("GET", "/api/v1/meetings/lark/join/\(joinID)", json: try fixtureString("failed_not_found"))
        let model = makeModel(hub: hub, store: store)
        await model.join(meetingNo: "123456789", title: "Weekly sync")
        await model.cancelWaiting()
        guard case .failed(_, false, .none, false, nil, false) = model.status?.phase else {
            Issue.record("Expected failed card after 404 stop + failed poll, got \(String(describing: model.status))")
            return
        }
        #expect(store.records.isEmpty)

        // Case 2: Stop 404 -> poll returns 404 join_not_found -> KB 404 -> drops card & clears cache cleanly.
        let lostErr = APIError(
            status: 404,
            message: "Join not found.",
            fields: ["code": "join_not_found"],
            rawBody: Data(#"{"error":"Join not found.","code":"join_not_found"}"#.utf8)
        )
        hub.on("GET", "/api/v1/meetings/lark/join/\(joinID)") { _ in throw lostErr }
        hub.on("GET", "/api/v1/kb/recordings/\(joinID)") { _ in throw APIError(status: 404, message: "not found") }
        await model.join(meetingNo: "123456789", title: "Weekly sync")
        await model.cancelWaiting()
        #expect(model.status == nil)
        #expect(store.records.isEmpty)

        // Case 3: Stop 404 -> poll returns 404 -> KB 200 -> opens joined recording.
        hub.on("GET", "/api/v1/kb/recordings/\(joinID)", json: #"{"detail":{"id":"\#(joinID)"}}"#)
        await model.join(meetingNo: "123456789", title: "Weekly sync")
        await model.cancelWaiting()
        guard case .joined(let rid) = model.status?.phase else {
            Issue.record("Expected joined on 404 stop + lost-state 200, got \(String(describing: model.status))")
            return
        }
        #expect(rid.rawValue == joinID)
        #expect(store.records.isEmpty)

        // Case 4: Stop 404 -> poll fails transiently (503) -> still drops waiting card instead of trapping user.
        hub.on("GET", "/api/v1/meetings/lark/join/\(joinID)") { _ in throw APIError(status: 503, message: "offline") }
        await model.join(meetingNo: "123456789", title: "Weekly sync")
        await model.cancelWaiting()
        #expect(model.status == nil)
        #expect(store.records.isEmpty)
    }

    @Test func quietUpcomingRefreshCannotClobberInFlightOrCompletedCalendarGrant() async throws {
        let hub = FakeHub()
        let needsGrantJSON = try fixtureString("upcoming_needs_grant")
        let grantJSON = try fixtureString("calendar_grant")
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: needsGrantJSON)
        hub.on("POST", "/api/v1/meetings/lark/calendar-grant", json: grantJSON)
        let model = makeModel(hub: hub)
        await model.loadUpcoming()

        // Start a slow quiet upcoming refresh BEFORE tapping Allow.
        var releaseQuietUpcoming: CheckedContinuation<Void, Never>?
        hub.onAsync("GET", "/api/v1/meetings/lark/upcoming") { _ in
            await withCheckedContinuation { releaseQuietUpcoming = $0 }
            return Data(needsGrantJSON.utf8)
        }
        let quietTask = Task { await model.loadUpcoming(quiet: true) }
        for _ in 0..<200 where releaseQuietUpcoming == nil { try await Task.sleep(for: .milliseconds(5)) }

        // User taps Allow while the slow quiet upcoming is in flight.
        await model.requestCalendarGrant()
        #expect(hub.sent("POST", "/api/v1/meetings/lark/calendar-grant").count == 1)
        #expect(model.isGrantPending)

        // Now the stale quiet upcoming response lands with grant_pending=false: MUST be ignored!
        releaseQuietUpcoming?.resume()
        await quietTask.value
        guard case .needsGrant(true, let link?, false, false) = model.calendarState else {
            Issue.record("Stale quiet upcoming clobbered grantPending: \(model.calendarState)")
            return
        }
        #expect(link.absoluteString == "https://accounts.example.com/oauth/v1/device/verify?user_code=ABCD-EFGH")

        // Subsequent requestCalendarGrant MUST NOT double-POST.
        await model.requestCalendarGrant()
        #expect(hub.sent("POST", "/api/v1/meetings/lark/calendar-grant").count == 1)
    }

    @Test func invalidOrEmptyGrantLinkFallsBackToAllowableState() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        hub.on("POST", "/api/v1/meetings/lark/calendar-grant", json: #"{"link":"javascript:alert(1)"}"#)
        let model = makeModel(hub: hub)
        await model.loadUpcoming()
        await model.requestCalendarGrant()

        // Must NOT enter grantPending with nil link (buttonless dead end).
        guard case .needsGrant(false, nil, false, false) = model.calendarState else {
            Issue.record("Invalid grant link should stay in Allow state, got \(model.calendarState)")
            return
        }
        #expect(model.grantError != nil)

        // Same when upcoming reports grant_pending=true with an invalid/empty grant_link.
        hub.on("GET", "/api/v1/meetings/lark/upcoming",
               json: #"{"calendar":"needs_grant","events":[],"grant_pending":true,"grant_link":""}"#)
        await model.loadUpcoming()
        guard case .needsGrant(false, nil, false, false) = model.calendarState else {
            Issue.record("Empty upcoming grant_link should fall back to Allow state, got \(model.calendarState)")
            return
        }
    }

    @Test func capabilityRevocationAnd403ClearStatusCardAndGuardActions() async throws {
        let hub = FakeHub()
        let store = MemoryStore()
        var features: Set<String> = [LarkMeetingJoinRules.feature]
        let model = makeModel(hub: hub, features: { features }, store: store)

        // 1. Waiting card + persisted wait cleared immediately when hello revokes lark_meeting_join.
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("waiting"))
        await model.join(meetingNo: "123456789", title: "Weekly sync")
        #expect(model.isWaiting)
        #expect(!store.records.isEmpty)

        // While waiting, attempting another join is refused so it cannot orphan the active wait.
        await model.join(meetingNo: "987654321", title: "Other meeting")
        #expect(hub.sent("POST", "/api/v1/meetings/lark/join").count == 1)
        #expect(model.status?.meetingNo == "123456789")

        features = ["other_feature"]
        model.syncHubState()
        #expect(model.status == nil)
        #expect(store.records.isEmpty)

        // 2. enableMeetingPermissions is a no-op when capability is revoked/hidden.
        features = [LarkMeetingJoinRules.feature]
        model.syncHubState()
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("failed_no_permission"))
        await model.join(meetingNo: "123456789")
        let offErr = try apiError(status: 409, fixture: "error_off")
        hub.on("GET", "/api/v1/meetings/lark/upcoming") { _ in throw offErr }
        await model.loadUpcoming()
        #expect(!model.isOffered)
        #expect(model.status == nil, "409 lark_meeting_join_off drops stale status card")
        await model.enableMeetingPermissions()
        #expect(hub.sent("POST", "/api/v1/bots/feishu/meetings/configure").isEmpty)
    }

    @Test func timeoutsNbspOverlongNumbersAndOpaqueIdEncoding() async throws {
        // NBSP (U+00A0) accepted as meeting number separator.
        #expect(LarkMeetingJoinRules.extractDigits(from: "123\u{00A0}456\u{00A0}789") == "123456789")
        #expect(LarkMeetingJoinRules.meetingNoForRequest("123\u{00A0}456\u{00A0}789") == "123456789")
        #expect(LarkMeetingJoinRules.formatNumberField("123\u{00A0}456\u{00A0}789") == "123 456 789")

        // >9 digits are NOT silently truncated by formatNumberField.
        #expect(LarkMeetingJoinRules.formatNumberField("1234567890") == "1234567890")
        #expect(LarkMeetingJoinRules.extractDigits(from: "1234567890") == nil)

        // All three Feishu-backed hub routes use explicit 50-second timeout (> hub's 45s).
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        hub.on("POST", "/api/v1/meetings/lark/calendar-grant", json: try fixtureString("calendar_grant"))
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("joined"))
        let model = makeModel(hub: hub)
        await model.loadUpcoming()
        await model.requestCalendarGrant()
        await model.join(meetingNo: "123456789")
        #expect(hub.sent("GET", "/api/v1/meetings/lark/upcoming").first?.timeout == 50)
        #expect(hub.sent("POST", "/api/v1/meetings/lark/calendar-grant").first?.timeout == 50)
        #expect(hub.sent("POST", "/api/v1/meetings/lark/join").first?.timeout == 50)

        // Opaque recording IDs with special characters are percent-encoded as a single path segment.
        let encoded = LarkMeetingJoinRules.encodePathSegment("a/b?c%d")
        #expect(encoded == "a%2Fb%3Fc%25d")

        // 404 body with {"error":"..."} and no "code" still triggers lost-state check.
        let bare404Hub = FakeHub()
        let joinID = "0b7e3c52-9d1a-4f60-8e2b-6c5d4a3b2f10"
        bare404Hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("waiting"))
        bare404Hub.on("GET", "/api/v1/meetings/lark/join/\(joinID)") { _ in
            throw APIError(status: 404, message: "not found", rawBody: Data(#"{"error":"not found"}"#.utf8))
        }
        bare404Hub.on("GET", "/api/v1/kb/recordings/\(joinID)") { _ in throw APIError(status: 404, message: "not found") }
        let bareModel = makeModel(hub: bare404Hub)
        await bareModel.join(meetingNo: "123456789")
        await bareModel.pollJoinStatus()
        #expect(bare404Hub.sent("GET", "/api/v1/kb/recordings/\(joinID)").count == 1)
        #expect(bareModel.status == nil)
    }
}
