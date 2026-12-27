import Foundation
import SwiftUI
import Testing
@testable import Persona
import PersonaWire

/// The current assistant (docs/assistant/managers.md "Clients"): the assistant's routes name the manager picked in the
/// sidebar's switcher, except one conversation's and the health space's, and an item's client names only its own manager,
/// which stamps the conversations relayed from it; the page starts on the default, keeps the pick on this device across
/// launches, goes back to the default when its manager leaves the roster, reads itself again when the default moves or
/// its manager is back, lists that manager's conversations, holds what it read of each manager in this run, opens another
/// assistant's conversation from elsewhere without switching, and sends nothing to an offline one. Made-up values.
@MainActor
struct ManagerSwitchTests {
    private static let header = "X-Persona-Manager"

    /// The default (`assistant`), `m-1` online and `m-2` offline.
    private static let roster = #"""
    {"default":"assistant","managers":[
      {"id":"assistant","name":"助手","online":true,"default":true,"builtin":true},
      {"id":"m-1","name":"工作","online":true},
      {"id":"m-2","name":"家里","online":false,"last_seen":"2026-11-08T05:00:00Z"}]}
    """#
    private static let withoutWork = #"""
    {"default":"assistant","managers":[
      {"id":"assistant","name":"助手","online":true,"default":true,"builtin":true},
      {"id":"m-2","name":"家里","online":false}]}
    """#
    private static let oneManager = #"{"default":"assistant","managers":[{"id":"assistant","name":"助手","online":true,"default":true}]}"#

    private static func roster(_ json: String = roster) throws -> ManagerRoster {
        ManagerRoster(try JSON.decoder.decode(APIClient.ManagerList.self, from: Data(json.utf8)))
    }

    private func session(_ id: String, manager: String?, archived: Bool = false, space: String? = nil) throws -> Session {
        let stamp = manager.map { #","manager":"\#($0)""# } ?? ""
        let where_ = space.map { #","space":"\#($0)""# } ?? ""
        return try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"box","session_id":"\#(id)","status":"idle","assistant":true,"archived":\#(archived)\#(stamp)\#(where_)}"#.utf8))
    }

    /// A model on one made-up hub: no socket, its requests go to `hub`. `folder`: where it keeps its state (a second
    /// model on the same one is the next launch).
    private func model(_ hub: FakeHub, roster: ManagerRoster?, folder: URL? = nil) throws -> AppModel {
        let transport = try #require(hub.client.transport)
        let model = AppModel(stateFolder: folder ?? FileManager.default.temporaryDirectory.appending(path: "manager-switch-" + UUID().uuidString))
        model.linkHooksForTests = (transport: transport, socket: { SyncSocket() })
        model.connectOnly(.demo)
        model.managerRosters[""] = roster
        return model
    }

    // MARK: requests

    @Test func onlyTheAssistantsOwnRoutesGoByThePage() {
        #expect(APIClient.assistantRoute("/api/v1/assistant", query: [:]))
        #expect(APIClient.assistantRoute("/api/v1/assistant/main/new", query: [:]))
        #expect(APIClient.assistantRoute("/api/v1/assistant/conversations", query: [:]), "starting one is the page's")
        #expect(!APIClient.assistantRoute("/api/v1/assistant/conversations/c1/feed", query: [:]), "one conversation's: its own manager's")
        #expect(!APIClient.assistantRoute("/api/v1/assistant/memory", query: ["space": "health"]), "the health space: the default's")
        #expect(!APIClient.assistantRoute("/api/v1/assistant?space=health", query: [:]))
        #expect(APIClient.assistantRoute("/api/v1/assistant/memory", query: ["space": ""]), "an empty space is none")
        #expect(!APIClient.assistantRoute("/api/v1/assistants", query: [:]) && !APIClient.assistantRoute("/api/v1/inbox", query: [:]))
    }

    @Test func theRequestsNameThePagesManagerOrTheItemsOwn() async throws {
        let hub = FakeHub()
        let page = hub.client.showing("m-1")
        _ = try? await page.assistant()
        _ = try? await page.scheduledTasks()
        _ = try? await page.startConversation(prompt: "hi")
        _ = try? await page.startConversation(prompt: "hi", space: Session.healthSpace)
        _ = try? await page.healthConversations()
        _ = try? await page.archiveConversation("c1", archived: true)
        _ = try? await page.managers()
        _ = try? await page.manager(nil).assistant()
        _ = try? await page.manager("m-2").archiveConversation("c2", archived: true)
        _ = try? await hub.client.assistant()
        let named = hub.requests.map { $0.headers[Self.header] }
        #expect(named == ["m-1", "m-1", "m-1", nil, nil, nil, nil, nil, "m-2", nil],
                "the page's routes name it; a health start, the health list, a conversation's route, another API, the default item's client and no pick name none; an item's client names its own")
        #expect(hub.requests[3].path == "/api/v1/assistant/conversations")
    }

    @Test func anotherManagersRelayedConversationsAreStampedWithIt() async throws {
        let saved = UserDefaults.standard.object(forKey: "assistant.current")
        defer { UserDefaults.standard.set(saved, forKey: "assistant.current") }
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant", json: #"{"machine_id":"w","launcher":"codex","cwd":"/w","conversations":[{"machine_id":"w","session_id":"w1","status":"idle","assistant":true},{"machine_id":"w","session_id":"w2","status":"idle","assistant":true,"manager":"m-2"}]}"#)
        hub.on("POST", "/api/v1/assistant/conversations", json: #"{"session":{"machine_id":"w","session_id":"w3","status":"idle","assistant":true}}"#)
        let page = hub.client.showing("m-1")
        #expect(try await page.assistant().conversations.map(\.manager) == ["m-1", "m-2"], "a stamp it came with stays")
        #expect(try await page.startConversation(prompt: "hi").manager == "m-1")
        #expect(try await page.startConversation(prompt: "hi", space: Session.healthSpace).manager == nil, "the health space: the default's")
        #expect(try await page.manager("m-2").startConversation(prompt: "hi").manager == "m-2")
        #expect(try await hub.client.assistant().conversations.map(\.manager) == [nil, "m-2"], "the default's page names none and stamps none")

        let model = try model(hub, roster: try Self.roster())
        model.selectAssistantManager("m-1")
        let api = try #require(model.api)
        let s = try await api.startConversation(prompt: "hi")
        model.began(s, text: "hi")
        #expect(model.assistantConversations.map(\.sessionID) == ["w3"], "listed on its manager's page")
        model.openAssistantConversation(s.key)
        #expect(model.assistantManagerID == "m-1", "and opened there")
    }

    @Test func aTimeZoneSavedForTheManagerShownBeforeDoesntLand() async throws {
        let saved = UserDefaults.standard.object(forKey: "assistant.current")
        defer { UserDefaults.standard.set(saved, forKey: "assistant.current") }
        let hub = FakeHub()
        let tz = TimeZone.current.identifier
        hub.on("GET", "/api/v1/assistant") { req in
            Data((req.headers[Self.header] == "m-1" ? #"{"machine_id":"w","launcher":"codex","cwd":"/w","conversations":[],"timezone":"\#(tz)"}"#
                                                     : #"{"machine_id":"a","launcher":"claude","cwd":"/a","conversations":[],"timezone":"Nowhere/Else"}"#).utf8)
        }
        let model = try model(hub, roster: try Self.roster())
        hub.on("PUT", "/api/v1/assistant") { _ in
            model.selectAssistantManager("m-1") // the page moves on while the default's zone is saved
            return Data(#"{"machine_id":"a","launcher":"late","cwd":"/a","conversations":[],"timezone":"\#(tz)"}"#.utf8)
        }
        await model.refreshAssistant()
        #expect(model.assistantManagerID == "m-1" && model.assistantConfig?.launcher != "late")
        #expect(model.assistantByGroup[model.hub?.group ?? ""]?.launcher == "claude", "the default's held settings are what its page read")
    }

    @Test func anotherDefaultOrTheShownManagerBackOnlineReadsThePageAgain() async throws {
        let saved = UserDefaults.standard.object(forKey: "assistant.current")
        defer { UserDefaults.standard.set(saved, forKey: "assistant.current") }
        let hub = FakeHub()
        let tz = TimeZone.current.identifier
        hub.on("GET", "/api/v1/assistant", json: #"{"machine_id":"a","launcher":"claude","cwd":"/a","conversations":[],"timezone":"\#(tz)"}"#)
        let model = try model(hub, roster: try Self.roster())
        func reads(_ m: String?) -> Int { hub.sent("GET", "/api/v1/assistant").filter { $0.headers[Self.header] == m }.count }
        model.selectAssistantManager("m-2")
        await waitUntil { reads("m-2") == 1 }
        hub.on("GET", "/api/v1/managers", json: #"""
        {"default":"assistant","managers":[{"id":"assistant","name":"助手","online":true,"default":true,"builtin":true},
          {"id":"m-1","name":"工作","online":true},{"id":"m-2","name":"家里","online":true}]}
        """#)
        await model.refreshManagerRoster("")
        #expect(model.assistantManagerOffline == nil)
        await waitUntil { reads("m-2") == 2 }
        #expect(reads("m-2") == 2, "back online: its page is read again")

        // The default's settings read while m-2 was current show at once: wait for its page's own read too.
        await waitUntil { model.assistantByGroup[""] != nil }
        let settled = reads(nil)
        model.selectAssistantManager(nil)
        await waitUntil { model.assistantConfig?.launcher == "claude" && reads(nil) == settled + 1 }
        hub.on("GET", "/api/v1/managers", json: #"""
        {"default":"m-1","managers":[{"id":"assistant","name":"助手","online":true,"builtin":true},
          {"id":"m-1","name":"工作","online":true,"default":true},{"id":"m-2","name":"家里","online":true}]}
        """#)
        let before = reads(nil)
        await model.refreshManagerRoster("")
        #expect(model.assistantConfig == nil, "what was held as the default's is the one before's")
        await waitUntil { reads(nil) == before + 1 }
        #expect(reads(nil) == before + 1, "the new default's page is read")
    }

    @Test func theDefaultMovingUnderAnotherManagersPageReadsTheNewDefaultsSettings() async throws {
        let saved = UserDefaults.standard.object(forKey: "assistant.current")
        defer { UserDefaults.standard.set(saved, forKey: "assistant.current") }
        let hub = FakeHub()
        let tz = TimeZone.current.identifier
        hub.on("GET", "/api/v1/assistant") { req in
            Data((req.headers[Self.header] == "m-1" ? #"{"machine_id":"w","launcher":"codex","cwd":"/w","conversations":[],"timezone":"\#(tz)"}"#
                                                     : #"{"machine_id":"h","launcher":"claude","cwd":"/h","conversations":[],"timezone":"\#(tz)"}"#).utf8)
        }
        let model = try model(hub, roster: try Self.roster())
        model.selectAssistantManager("m-1")
        await waitUntil { model.assistantConfig?.launcher == "codex" }
        hub.on("GET", "/api/v1/managers", json: #"""
        {"default":"m-2","managers":[{"id":"assistant","name":"助手","online":true,"builtin":true},
          {"id":"m-1","name":"工作","online":true},{"id":"m-2","name":"家里","online":true,"default":true}]}
        """#)
        await model.refreshManagerRoster("")
        #expect(model.assistantManagerID == "m-1")
        let group = model.hub?.group ?? ""
        await waitUntil { model.assistantByGroup[group] != nil }
        #expect(model.assistantByGroup[group]?.launcher == "claude", "Health and the channels have the new default's settings")
    }

    @Test func aSettingsReadForAPageLeftDoesntSayTheyCouldntLoad() async throws {
        let saved = UserDefaults.standard.object(forKey: "assistant.current")
        defer { UserDefaults.standard.set(saved, forKey: "assistant.current") }
        let hub = FakeHub()
        let tz = TimeZone.current.identifier
        hub.on("GET", "/api/v1/assistant") { req in
            Data((req.headers[Self.header] == "m-1" ? #"{"machine_id":"w","launcher":"codex","cwd":"/w","conversations":[],"timezone":"\#(tz)"}"#
                                                     : #"{"machine_id":"a","launcher":"","cwd":"/a","conversations":[],"timezone":"Nowhere/Else"}"#).utf8)
        }
        let model = try model(hub, roster: try Self.roster())
        hub.on("PUT", "/api/v1/assistant") { _ in
            model.selectAssistantManager("m-1") // the page moves on while the default's zone is saved, which fails
            throw APIError(status: 500, message: "down")
        }
        await model.refreshAssistant()
        #expect(model.assistantManagerID == "m-1" && !model.assistantConfigLoadFailed)
    }

    @Test func noMainConversationStartsBeforeItsManagersSettingsAreRead() async throws {
        let saved = UserDefaults.standard.object(forKey: "assistant.current")
        defer { UserDefaults.standard.set(saved, forKey: "assistant.current") }
        let hub = FakeHub()
        let tz = TimeZone.current.identifier
        hub.on("GET", "/api/v1/assistant") { _ in throw APIError(status: 503, message: "away") }
        hub.on("POST", "/api/v1/assistant/conversations",
               json: #"{"session":{"session_id":"s1","status":"working","state":"working","assistant":true,"pending_interactions":0}}"#)
        let model = try model(hub, roster: try Self.roster())
        func main() throws -> Any? {
            let body = try #require(hub.sent("POST", "/api/v1/assistant/conversations").last?.body)
            return try #require(JSONSerialization.jsonObject(with: body) as? [String: Any])["main"]
        }
        model.selectAssistantManager("m-1")
        await model.askPersona("hello")
        #expect(try main() == nil, "whether m-1 has a main conversation is unknown: a plain one, which replaces none")
        hub.on("GET", "/api/v1/assistant", json: #"{"machine_id":"w","launcher":"codex","cwd":"/w","conversations":[],"timezone":"\#(tz)"}"#)
        await model.refreshAssistant()
        await model.askPersona("hello again")
        #expect(try main() as? Bool == true, "read, with none: the first becomes it")
    }

    private func waitUntil(_ what: () -> Bool) async {
        let deadline = Date.now + 5
        while !what(), Date.now < deadline { try? await Task.sleep(for: .milliseconds(20)) }
    }

    // MARK: whose page it is

    /// The screenshot banner (#9508) names the page as the top bar does (#12243): with one assistant the current one
    /// (the localized assistant name in the sidebar's head and the bar), not the persona's name, which the banner drew before; with
    /// several the picked one; without a roster the persona's. The composer, calls and voice keep `assistantShownName`.
    @Test func theScreenshotBannerSaysTheTopBarsName() throws {
        let model = try model(FakeHub(), roster: try Self.roster(Self.oneManager))
        let bar = "助手" // i18n-ignore: the made-up roster's assistant
        #expect(model.persona.name != bar && model.managerRoster?.isMulti == false && model.assistantManager == nil)
        #expect(model.assistantTitleName == bar, "one assistant: the bar's and the sidebar head's name")
        #expect(model.assistantTitleName(in: SessionKey(machineID: "box", sessionID: "chat")) == bar)
        #expect(model.assistantShownName == model.persona.name, "the composer and calls keep the persona's name")
        #expect(try drawn(PersonaBrandLockup(size: .banner), model) == drawn(PersonaBrandLockup(size: .banner, name: bar), model),
                "the banner draws the bar's name")
        #expect(try drawn(PersonaBrandLockup(size: .banner), model) != drawn(PersonaBrandLockup(size: .banner, name: model.persona.name), model))

        model.managerRosters[""] = try Self.roster()
        model.selectAssistantManager("m-1")
        #expect(model.assistantTitleName == "工作" && model.assistantShownName == "工作", "several: the picked one") // i18n-ignore: made-up name
        model.managerRosters[""] = nil
        #expect(model.assistantTitleName == model.persona.name, "no roster: the persona's name, as the sidebar's head")
    }

    /// A banner as a picture, drawn with `model`.
    private func drawn(_ v: some View, _ model: AppModel) throws -> Data {
        let r = ImageRenderer(content: v.frame(width: 370, alignment: .leading).background(Color.white).environment(model))
        r.scale = 2
        return try #require(r.uiImage?.pngData())
    }

    // MARK: the page's manager

    @Test func thePageStartsOnTheDefaultAndShowsThePick() throws {
        let hub = FakeHub()
        let model = try model(hub, roster: try Self.roster())
        #expect(model.assistantManagerID == nil && model.assistantManager?.id == "assistant" && model.api?.shownManager == nil)
        model.selectAssistantManager("m-1")
        #expect(model.assistantManagerID == "m-1" && model.assistantManager?.name == "工作")
        #expect(model.api?.shownManager == "m-1" && model.api("")?.shownManager == "m-1")
        let before = try #require(model.api)
        model.selectAssistantManager("gone")
        #expect(model.assistantManagerID == "m-1", "one the roster doesn't have can't be picked")
        model.selectAssistantManager(nil)
        #expect(model.assistantManagerID == nil && model.assistantPicks.isEmpty, "no pick: the hub's default")
        #expect(!model.showsPage(of: before), "what was read for the manager before doesn't land")
        model.selectAssistantManager("m-2")
        #expect(model.assistantManagerOffline?.id == "m-2" && model.currentAssistant?.id == "m-2", "an offline one can be looked at")
        model.selectAssistantManager("assistant")
        #expect(model.assistantManagerID == nil && model.assistantPicks == ["": "assistant"], "the default, picked: none is named")

        model.managerRosters[""] = try Self.roster(Self.oneManager)
        model.selectAssistantManager("m-1")
        #expect(model.assistantManagerID == nil && model.assistantManager == nil, "one manager: nothing is named")
        #expect(model.currentAssistant?.name == "助手" && model.managerRoster?.isMulti == false && model.showsAssistantHeader,
                "one manager: it is current in a static header")
        #expect(!model.showsAssistantSwitcher, "one manager: nothing to switch to")
        model.managerRosters[""] = nil
        #expect(model.currentAssistant == nil && !model.showsAssistantSwitcher, "a hub without a roster: no switcher")
    }

    @Test func thePickIsKeptOnThisDeviceAcrossLaunches() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "manager-switch-" + UUID().uuidString)
        let hub = FakeHub()
        let first = try model(hub, roster: try Self.roster(), folder: folder)
        first.selectAssistantManager("m-1")
        #expect(AssistantPickStore.load(folder: folder) == ["": "m-1"])

        // The next launch routes to the saved pick before the roster arrives, not to another assistant's settings.
        hub.on("GET", "/api/v1/managers", json: Self.roster)
        let next = try model(hub, roster: nil, folder: folder)
        #expect(next.assistantPicks == ["": "m-1"] && next.assistantManagerID == "m-1" && next.api?.shownManager == "m-1")
        await next.refreshManagerRoster("")
        #expect(next.assistantManagerID == "m-1" && next.currentAssistant?.name == "工作" && next.api?.shownManager == "m-1")

        // Gone from the roster: back to the default, for good.
        hub.on("GET", "/api/v1/managers", json: Self.withoutWork)
        await next.refreshManagerRoster("")
        #expect(next.assistantManagerID == nil && next.currentAssistant?.id == "assistant")
        #expect(AssistantPickStore.load(folder: folder).isEmpty)
    }

    /// A hub that answers the roster with a plain 404 (from before managers, or put back to one) has none: the roster
    /// kept from the last launch goes, and the sidebar's header is Persona's name again.
    @Test func aHubWithoutARosterDropsTheOneKeptFromTheLastLaunch() async throws {
        let old = FakeHub() // no roster route: 404 with no code, as such a hub's router answers
        let model = try model(old, roster: try Self.roster()) // as the snapshot leaves it
        #expect(model.currentAssistant?.id == "assistant")
        await model.refreshManagerRoster("")
        #expect(model.managerRoster == nil && model.currentAssistant == nil, "none from this hub: no switcher")
    }

    @Test func aLegacyHubDoesNotNameTheRememberedPickOnceAbsenceIsConfirmed() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "manager-startup-" + UUID().uuidString)
        let first = try model(FakeHub(), roster: try Self.roster(), folder: folder)
        first.selectAssistantManager("m-1")
        let legacy = try model(FakeHub(), roster: nil, folder: folder)
        #expect(legacy.assistantManagerID == "m-1")
        await legacy.refreshManagerRoster("")
        #expect(legacy.assistantManagerID == nil && legacy.api?.shownManager == nil)
        #expect(legacy.assistantPicks == ["": "m-1"], "a compatibility read does not erase the user's pick")
    }

    @Test func thePickStaysOnItsManagerWhenTheDefaultMoves() async throws {
        let saved = UserDefaults.standard.object(forKey: "assistant.current")
        defer { UserDefaults.standard.set(saved, forKey: "assistant.current") }
        let hub = FakeHub()
        let model = try model(hub, roster: try Self.roster())
        model.selectAssistantManager("m-1")
        hub.on("GET", "/api/v1/managers", json: #"""
        {"default":"m-1","managers":[{"id":"assistant","name":"助手","online":true,"builtin":true},
          {"id":"m-1","name":"工作","online":true,"default":true},{"id":"m-2","name":"家里","online":false}]}
        """#)
        await model.refreshManagerRoster("")
        #expect(model.currentAssistant?.id == "m-1" && model.assistantManagerID == nil, "still 工作, now the default: none is named")
        model.selectAssistantManager("assistant")
        #expect(model.assistantManagerID == "assistant" && model.api?.shownManager == "assistant", "the hub's own, no longer the default, is named")
    }

    @Test func eachManagersSettingsComeBackWithIt() async throws {
        let saved = UserDefaults.standard.object(forKey: "assistant.current")
        defer { UserDefaults.standard.set(saved, forKey: "assistant.current") }
        let hub = FakeHub()
        let tz = TimeZone.current.identifier
        hub.on("GET", "/api/v1/assistant") { req in
            let other = req.headers[Self.header] == "m-1"
            return Data((other ? #"{"machine_id":"w","launcher":"codex","cwd":"/w","conversations":[],"timezone":"\#(tz)"}"#
                               : #"{"machine_id":"a","launcher":"claude","cwd":"/a","conversations":[],"timezone":"\#(tz)","main":"main-a"}"#).utf8)
        }
        let model = try model(hub, roster: try Self.roster())
        await model.refreshAssistant()
        #expect(model.assistantConfig?.main == "main-a")
        model.selectAssistantManager("m-1")
        #expect(model.assistantConfig == nil, "nothing read of it yet in this run")
        await model.refreshAssistant()
        #expect(model.assistantConfig?.launcher == "codex" && model.assistantConfig?.main == nil)
        #expect(model.healthMachineID == "a", "the health space stays on the default's machine")
        model.selectAssistantManager(nil)
        #expect(model.assistantConfig?.main == "main-a", "the default's, held")
        model.selectAssistantManager("m-1")
        #expect(model.assistantConfig?.launcher == "codex", "what it read in this run")
    }

    @Test func aManagerLeavingTheRosterTakesThePageBackToTheDefault() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/managers", json: Self.withoutWork)
        let model = try model(hub, roster: try Self.roster())
        model.selectAssistantManager("m-1")
        await model.refreshManagerRoster("")
        #expect(model.assistantManagerID == nil && model.assistantManager?.id == "assistant" && model.api?.shownManager == nil)
        #expect(model.assistantPicks.isEmpty, "it doesn't come back with the manager")
    }

    /// The built-in assistant picked, then kept out of the switcher (`hidden`, #9055): the page goes back to the default,
    /// as for one no longer installed, and it can't be picked again while it is hidden.
    @Test func aHiddenAssistantTakesThePageBackToTheDefault() async throws {
        let saved = UserDefaults.standard.object(forKey: "assistant.current")
        defer { UserDefaults.standard.set(saved, forKey: "assistant.current") }
        let hub = FakeHub()
        let model = try model(hub, roster: try Self.roster(#"""
        {"default":"m-1","managers":[{"id":"assistant","name":"助手","online":true,"builtin":true},
          {"id":"m-1","name":"工作","online":true,"default":true}]}
        """#))
        model.selectAssistantManager("assistant")
        #expect(model.assistantManagerID == "assistant" && model.currentAssistant?.id == "assistant")
        hub.on("GET", "/api/v1/managers", json: #"""
        {"default":"m-1","managers":[{"id":"assistant","name":"助手","online":true,"builtin":true,"hide":true,"hidden":true},
          {"id":"m-1","name":"工作","online":true,"default":true}]}
        """#)
        await model.refreshManagerRoster("")
        #expect(model.assistantManagerID == nil && model.currentAssistant?.id == "m-1" && model.api?.shownManager == nil)
        #expect(model.assistantPicks.isEmpty, "it doesn't come back when it is shown again")
        #expect(model.managerRoster?.isMulti == true, "still counted: the pages still scope by assistant")
        model.selectAssistantManager("assistant")
        #expect(model.assistantManagerID == nil, "not picked while hidden")
    }

    @Test func theListsAreTheShownManagers() throws {
        let roster = try Self.roster()
        let sessions = [try session("a1", manager: "assistant"), try session("w1", manager: "m-1"), try session("n1", manager: nil),
                        try session("x1", manager: "gone"), try session("w2", manager: "m-1", archived: true),
                        try session("h1", manager: "assistant", space: Session.healthSpace), try session("h2", manager: "m-1", space: Session.healthSpace)]
        let every = AssistantLists(sessions, group: "")
        #expect(Set(every.open.map(\.sessionID)) == ["a1", "w1", "n1", "x1"] && every.health.count == 2, "one manager: every conversation")
        let work = AssistantLists(sessions, group: "", shown: .init(roster: roster, manager: "m-1"))
        #expect(work.open.map(\.sessionID) == ["w1"] && work.archived.map(\.sessionID) == ["w2"])
        #expect(work.health.map(\.sessionID) == ["h1"], "the health space stays the default's")
        let mine = AssistantLists(sessions, group: "", shown: .init(roster: roster, manager: "assistant"))
        #expect(Set(mine.open.map(\.sessionID)) == ["a1", "n1", "x1"], "no stamp, or one the roster doesn't have: the default's")
    }

    @Test func anotherAssistantsConversationOpensWithoutSwitching() throws {
        let saved = UserDefaults.standard.object(forKey: "assistant.current")
        defer { UserDefaults.standard.set(saved, forKey: "assistant.current") }
        let hub = FakeHub()
        let model = try model(hub, roster: try Self.roster())
        model.applySessions([MachineRef(group: "", id: "box"): [try session("w1", manager: "m-1"), try session("a1", manager: "assistant"),
                                                                 try session("h1", manager: "assistant", space: Session.healthSpace)]])
        model.openAssistantConversation(SessionKey(machineID: "box", sessionID: "w1"))
        #expect(model.assistantManagerID == nil && model.assistantCurrent?.sessionID == "w1", "that conversation, on the current assistant")
        #expect(model.assistantConversations.map(\.sessionID) == ["a1"], "whose lists stay its own")
        model.relistAssistant()
        #expect(model.assistantCurrent?.sessionID == "w1", "a push that relists leaves it on screen")

        model.selectAssistantManager("m-1")
        #expect(model.assistantConversations.map(\.sessionID) == ["w1"] && model.assistantCurrent?.sessionID == "w1")
        #expect(model.defaultAssistantConversations.map(\.sessionID) == ["a1"], "a channel's targets stay the default's")
        model.openAssistantConversation(SessionKey(machineID: "box", sessionID: "a1"))
        model.selectAssistantManager("m-2")
        #expect(model.assistantCurrent?.sessionID != "a1", "switching leaves another assistant's conversation")
        model.openAssistantConversation(SessionKey(machineID: "box", sessionID: "h1"))
        #expect(model.assistantManagerID == "m-2" && model.assistantCurrent?.sessionID == "h1", "the health space is the default's and opens too")
    }

    /// Another assistant's conversation names that assistant (the top bar), by its listing or, not listed yet, by the
    /// manager it was opened for, which also reads its links; neither switches.
    @Test func anotherAssistantsConversationNamesItsOwnAssistant() throws {
        let saved = UserDefaults.standard.object(forKey: "assistant.current")
        defer { UserDefaults.standard.set(saved, forKey: "assistant.current") }
        let hub = FakeHub()
        let model = try model(hub, roster: try Self.roster())
        model.applySessions([MachineRef(group: "", id: "box"): [try session("w1", manager: "m-1"), try session("a1", manager: "assistant"),
                                                                 try session("h1", manager: "assistant", space: Session.healthSpace)]])
        let listed = SessionKey(machineID: "box", sessionID: "w1"), unlisted = SessionKey(machineID: "box", sessionID: "n1")
        #expect(model.otherAssistant(of: listed)?.name == "工作", "工作's conversation while 助手 is current")
        #expect(model.otherAssistant(of: SessionKey(machineID: "box", sessionID: "a1")) == nil, "the current one's: none")
        #expect(model.otherAssistant(of: SessionKey(machineID: "box", sessionID: "h1")) == nil, "the health space: none")
        #expect(model.otherAssistant(of: unlisted) == nil, "not listed and opened for nobody: none")

        model.openAssistantConversation(unlisted, manager: "m-2")
        #expect(model.assistantCurrent == unlisted && model.assistantManagerID == nil, "opened, not switched")
        #expect(model.assistantItemManagers[unlisted] == "m-2" && model.otherAssistant(of: unlisted)?.name == "家里")
        #expect(model.managerRoster?.offlineManager(of: model.assistantItemManagers[unlisted])?.id == "m-2", "家里 is offline: its note shows")
        model.selectAssistantManager("m-1")
        #expect(model.otherAssistant(of: listed) == nil, "工作 current: its own conversation names no other")
    }

    /// Only a change of the current assistant closes the Persona page's pushed pages and takes another assistant's
    /// conversation off screen; re-reading the same one (back online) does neither.
    @Test func onlyASwitchClosesPagesAndLeavesAnotherAssistantsConversation() async throws {
        let saved = UserDefaults.standard.object(forKey: "assistant.current")
        defer { UserDefaults.standard.set(saved, forKey: "assistant.current") }
        let hub = FakeHub()
        let model = try model(hub, roster: try Self.roster())
        model.applySessions([MachineRef(group: "", id: "box"): [try session("w1", manager: "m-1"), try session("a1", manager: "assistant")]])
        model.selectAssistantManager("m-2") // m-2, offline
        let switches = model.assistantSwitches
        model.openAssistantConversation(SessionKey(machineID: "box", sessionID: "w1")) // m-1's, from a notification
        hub.on("GET", "/api/v1/managers", json: #"""
        {"default":"assistant","managers":[{"id":"assistant","name":"助手","online":true,"default":true,"builtin":true},
          {"id":"m-1","name":"工作","online":true},{"id":"m-2","name":"家里","online":true}]}
        """#)
        await model.refreshManagerRoster("") // m-2 back online: read again, not switched
        #expect(model.assistantManagerID == "m-2" && model.assistantSwitches == switches)
        #expect(model.assistantCurrent?.sessionID == "w1", "工作's conversation stays through a re-read")
        model.selectAssistantManager(nil)
        #expect(model.assistantSwitches == switches + 1, "a switch closes the pushed pages")
        #expect(model.assistantCurrent?.sessionID != "w1", "and leaves another assistant's conversation")
    }

    /// Back from an assistant without a main conversation (none on screen, as a relaunch there finds it), the default's
    /// main conversation opens once its settings are read.
    @Test func backFromAnAssistantWithoutAMainConversationTheDefaultsOpens() async throws {
        let saved = UserDefaults.standard.object(forKey: "assistant.current")
        defer { UserDefaults.standard.set(saved, forKey: "assistant.current") }
        let hub = FakeHub()
        let tz = TimeZone.current.identifier
        hub.on("GET", "/api/v1/assistant") { req in
            Data((req.headers[Self.header] == "m-1" ? #"{"machine_id":"w","launcher":"codex","cwd":"/w","conversations":[],"timezone":"\#(tz)"}"#
                                                     : #"{"machine_id":"a","launcher":"claude","cwd":"/a","conversations":[],"timezone":"\#(tz)","main":"main-a"}"#).utf8)
        }
        let model = try model(hub, roster: try Self.roster())
        model.selectAssistantManager("m-1")
        await waitUntil { model.assistantConfig?.launcher == "codex" }
        model.assistantCurrent = nil // m-1 has no main conversation: its new-conversation page
        model.selectAssistantManager(nil)
        await waitUntil { model.assistantCurrent != nil }
        #expect(model.assistantCurrent?.sessionID == "main-a", "the default's main conversation")
    }

    /// While another assistant is current, the default's settings (Health, the channels) are read once in this run.
    @Test func anotherAssistantCurrentStillReadsTheDefaultsSettingsOnce() async throws {
        let hub = FakeHub()
        let tz = TimeZone.current.identifier
        hub.on("GET", "/api/v1/assistant") { req in
            Data((req.headers[Self.header] == "m-1" ? #"{"machine_id":"w","launcher":"codex","cwd":"/w","conversations":[],"timezone":"\#(tz)"}"#
                                                     : #"{"machine_id":"h","launcher":"claude","cwd":"/h","conversations":[],"timezone":"\#(tz)"}"#).utf8)
        }
        hub.on("GET", "/api/v1/managers", json: Self.roster)
        func defaults() -> Int { hub.sent("GET", "/api/v1/assistant").filter { $0.headers[Self.header] == nil }.count }
        let folder = FileManager.default.temporaryDirectory.appending(path: "manager-switch-" + UUID().uuidString)
        AssistantPickStore.save(["": "m-1"], folder: folder)
        let model = try model(hub, roster: nil, folder: folder) // a launch on m-1, its roster not read yet
        await model.refreshManagerRoster("")
        #expect(model.assistantManagerID == "m-1")
        await waitUntil { model.assistantByGroup[""] != nil }
        #expect(model.assistantByGroup[""]?.machineID == "h" && model.healthMachineID == "h", "Health follows the default's machine")
        let after = defaults()
        hub.on("GET", "/api/v1/managers", json: #"""
        {"default":"assistant","managers":[{"id":"assistant","name":"助手","online":true,"default":true,"builtin":true},
          {"id":"m-1","name":"工作","online":true},{"id":"m-2","name":"家里","online":true}]}
        """#)
        await model.refreshManagerRoster("") // the roster changed (m-2 back), the default didn't
        #expect(defaults() == after, "once in this run")
    }

    /// A cold start with a snapshot is on the assistant picked before, with the settings it held of it, before the hub
    /// answers.
    @Test func aColdStartFromTheSnapshotIsOnThePickedAssistant() throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "manager-switch-" + UUID().uuidString)
        let roster = try Self.roster()
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        try JSON.encoder.encode(AppModel.DevSnapshot(machines: [], sessions: [], interactions: [], assistant: try Self.state("claude"),
                                                     managers: roster.managers, defaultManager: roster.defaultID,
                                                     picked: try Self.state("codex"), pickedManager: "m-1"))
            .write(to: folder.appending(path: AppModel.snapshotName("") + ".json"))
        AssistantPickStore.save(["": "m-1"], folder: folder)
        let model = try model(FakeHub(), roster: nil, folder: folder)
        model.restoreSaved()
        #expect(model.currentAssistant?.name == "工作" && model.assistantManagerID == "m-1" && model.api?.shownManager == "m-1")
        #expect(model.assistantConfig?.launcher == "codex", "its settings as the snapshot kept them")
        #expect(model.assistantByGroup[""]?.launcher == "claude", "and the default's, for Health and the channels")
    }

    /// The snapshot's fields for the current assistant come back as written, and a snapshot from before them reads.
    @Test func theSnapshotKeepsTheRosterAndThePickedAssistantAndReadsAnOldOne() throws {
        let roster = try Self.roster()
        let snap = AppModel.DevSnapshot(machines: [], sessions: [], interactions: [], assistant: nil, managers: roster.managers,
                                        defaultManager: "assistant", picked: try Self.state("codex"), pickedManager: "m-1")
        let back = try JSON.decoder.decode(AppModel.DevSnapshot.self, from: JSON.encoder.encode(snap))
        #expect(back.managers == roster.managers && back.defaultManager == "assistant" && back.pickedManager == "m-1")
        #expect(back.picked?.launcher == "codex")
        let old = try JSON.decoder.decode(AppModel.DevSnapshot.self, from: Data(#"{"machines":[],"sessions":[],"interactions":[]}"#.utf8))
        #expect(old.managers == nil && old.defaultManager == nil && old.picked == nil && old.pickedManager == nil)
    }

    private static func state(_ launcher: String) throws -> APIClient.AssistantState {
        try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(#"{"machine_id":"x","launcher":"\#(launcher)","cwd":"/x","conversations":[]}"#.utf8))
    }

    @Test func nothingGoesToAnOfflineManager() async throws {
        let hub = FakeHub()
        let model = try model(hub, roster: try Self.roster())
        #expect(model.offlineManager(of: try session("h", manager: "m-2"))?.name == "家里")
        #expect(model.offlineManager(of: try session("w", manager: "m-1")) == nil && model.offlineManager(of: nil) == nil)
        model.selectAssistantManager("m-2")
        await model.askPersona("hello")
        #expect(model.toast?.style == .error && model.toast?.message.contains("家里") == true)
        #expect(hub.sent("POST", "/api/v1/assistant/conversations").isEmpty)
        model.managerRosters[""] = try Self.roster(Self.oneManager)
        #expect(model.offlineManager(of: try session("h", manager: "m-2")) == nil, "one manager: nothing of it shows")
    }

    // MARK: multi-hub atomic switch & cross-hub state

    private func multiHubModel(
        hubA: FakeHub = FakeHub(url: "http://127.0.0.1:1"),
        hubB: FakeHub = FakeHub(url: "http://127.0.0.1:2"),
        hubC: FakeHub? = nil,
        folder: URL? = nil,
        defaults: UserDefaults
    ) throws -> AppModel {
        let state = folder ?? FileManager.default.temporaryDirectory.appending(path: "manager-multihub-" + UUID().uuidString)
        let model = AppModel(stateFolder: state, readHubRegistry: { .registry(HubRegistry()) }, hubSelectionDefaults: defaults)
        model.saveRegistryForTests = { _ in }
        var hubs = [
            PairedHub(id: "h-a", config: ServerConfig(url: URL(string: "http://127.0.0.1:1")!, token: "t-a"), group: "", hubID: "HA", hubName: "Persona Hub"),
            PairedHub(id: "h-b", config: ServerConfig(url: URL(string: "http://127.0.0.1:2")!, token: "t-b"), group: "g1", hubID: "HB", hubName: "devbox"),
        ]
        if hubC != nil {
            hubs.append(PairedHub(id: "h-c", config: ServerConfig(url: URL(string: "http://127.0.0.1:3")!, token: "t-c"), group: "g2", hubID: "HC", hubName: "Legacy Hub"))
        }
        model.registry = HubRegistry(hubs: hubs)
        model.linkHooksForTests = (transport: try #require(hubA.client.transport), socket: { SyncSocket() })
        model.buildLinks()
        model.link("g1")?.transportForTests = hubB.client.transport
        if let hubC {
            model.link("g2")?.transportForTests = hubC.client.transport
        }
        return model
    }

    @Test func selectHubWithAssistantSwitchesAtomicallyAndPersistsPick() async throws {
        let saved = UserDefaults.standard.object(forKey: "assistant.current")
        defer { UserDefaults.standard.set(saved, forKey: "assistant.current") }
        let suite = "manager-switch-multihub-\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appending(path: "manager-multihub-" + UUID().uuidString)

        let tz = TimeZone.current.identifier
        let hubA = FakeHub(url: "http://127.0.0.1:1")
        let hubB = FakeHub(url: "http://127.0.0.1:2")
        let hubC = FakeHub(url: "http://127.0.0.1:3")
        for hub in [hubA, hubB, hubC] {
            hub.on("GET", "/api/v1/assistant", json: #"{"machine_id":"box","launcher":"claude","cwd":"/","conversations":[],"timezone":"\#(tz)"}"#)
        }

        let model = try multiHubModel(hubA: hubA, hubB: hubB, hubC: hubC, folder: folder, defaults: defaults)
        defer { for link in model.links { link.live.disconnect() } }

        let singleRoster = try Self.roster(Self.oneManager)
        let multiRoster = ManagerRoster(managers: [
            HubManager(id: "assistant", name: "Asuna", online: true, isDefault: true, builtin: true),
            HubManager(id: "m-1", name: "工作", online: true),
            HubManager(id: "m-h", name: "隐藏", online: true, builtin: false, hide: true, hidden: true),
        ], defaultID: "assistant")
        model.managerRosters[""] = singleRoster
        model.managerRosters["g1"] = multiRoster
        model.managerRosters["g2"] = nil

        // 1. Atomic switch from single-assistant Hub A to Hub B's non-default assistant `m-1`.
        model.selectHub("g1", assistant: "m-1")
        #expect(model.hub?.group == "g1")
        #expect(model.currentAssistant?.id == "m-1")
        #expect(model.assistantManagerID == "m-1")
        #expect(model.api?.shownManager == "m-1")
        #expect(AssistantPickStore.load(folder: folder) == ["g1": "m-1"])
        await waitUntil { !hubB.sent("GET", "/api/v1/assistant").isEmpty }
        #expect(hubB.sent("GET", "/api/v1/assistant").allSatisfy { $0.headers[Self.header] == "m-1" },
                "hubChanged's first refresh targets m-1 directly with no intermediate default request")

        // 2. Switching to single-assistant Hub A does not pollute assistantPicks for a single-assistant hub.
        model.selectHub("", assistant: "assistant")
        #expect(model.hub?.group == "")
        #expect(model.currentAssistant?.id == "assistant")
        #expect(model.assistantManagerID == nil)
        #expect(model.assistantScope == nil)
        #expect(model.assistantPicks[""] == nil)
        #expect(AssistantPickStore.load(folder: folder) == ["g1": "m-1"])

        // 2b. Single-argument selectHub(_:) keeps the destination hub's remembered assistant.
        model.selectHub("g1")
        #expect(model.hub?.group == "g1" && model.currentAssistant?.id == "m-1" && model.assistantPicks["g1"] == "m-1")

        // 3. Unpickable manager IDs (missing or hidden) keep the target hub's existing pick intact.
        model.selectHub("g1", assistant: "gone")
        #expect(model.hub?.group == "g1" && model.currentAssistant?.id == "m-1" && model.assistantPicks["g1"] == "m-1")
        model.selectHub("", assistant: nil)
        model.selectHub("g1", assistant: "m-h")
        #expect(model.hub?.group == "g1" && model.currentAssistant?.id == "m-1" && model.assistantPicks["g1"] == "m-1")

        // 3b. Passing assistant: nil across hubs resets a multi-assistant hub's pick back to default.
        model.selectHub("", assistant: nil)
        model.selectHub("g1", assistant: nil)
        #expect(model.hub?.group == "g1")
        #expect(model.currentAssistant?.id == "assistant")
        #expect(model.assistantManagerID == nil)
        #expect(model.assistantPicks["g1"] == nil)
        #expect(AssistantPickStore.load(folder: folder).isEmpty)

        // 4. Switching from Hub A back to Hub B's default assistant updates pick and clears X-Persona-Manager.
        model.selectHub("", assistant: nil)
        model.selectHub("g1", assistant: "assistant")
        #expect(model.hub?.group == "g1")
        #expect(model.currentAssistant?.id == "assistant")
        #expect(model.assistantManagerID == nil)
        #expect(model.assistantPicks["g1"] == "assistant")
        #expect(AssistantPickStore.load(folder: folder) == ["g1": "assistant"])

        // 5. Same-hub call delegates to selectAssistantManager.
        model.selectHub("g1", assistant: "m-1")
        #expect(model.hub?.group == "g1" && model.currentAssistant?.id == "m-1" && model.assistantManagerID == "m-1")

        // 6. Hub without roster switches cleanly without writing a pick for it.
        model.selectHub("g2", assistant: "m-1")
        #expect(model.hub?.group == "g2")
        #expect(model.assistantPicks["g2"] == nil)
        #expect(model.assistantPicks["g1"] == "m-1")

        // 7. Unknown group is ignored.
        model.selectHub("does-not-exist", assistant: "m-1")
        #expect(model.hub?.group == "g2")
    }

    @Test func crossHubComputerNamesBadgesAndOthersWaitingStayIsolated() async throws {
        let suite = "manager-switch-crosshub-\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }

        let model = try multiHubModel(defaults: defaults)
        defer { for link in model.links { link.live.disconnect() } }
        await model.navigationCounts.restore()
        model.countsHello(HubHello(), group: "")
        model.countsHello(HubHello(), group: "g1")

        model.managerRosters[""] = try Self.roster(Self.oneManager)
        model.managerRosters["g1"] = try Self.roster()

        var homeMac = try JSON.decoder.decode(Machine.self, from: Data(#"{"id":"box","name":"Home Mac","hostname":"shared-host","kind":"ssh","online":true}"#.utf8))
        homeMac.group = ""
        var devBox = try JSON.decoder.decode(Machine.self, from: Data(#"{"id":"box","name":"Dev Box","hostname":"shared-host","kind":"ssh","online":true}"#.utf8))
        devBox.group = "g1"
        model.replaceMachines("", [homeMac])
        model.replaceMachines("g1", [devBox])

        let probe = HubManager(id: "assistant", name: "助手", online: true, host: "shared-host")
        #expect(model.managerComputerNames(for: "").name(for: probe) == "Home Mac")
        #expect(model.managerComputerNames(for: "g1").name(for: probe) == "Dev Box")
        #expect(model.managerComputerNames.name(for: probe) == "Home Mac")

        var homeWaiting = try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"box","session_id":"s-home","state":"needs_you","manager":"assistant"}"#.utf8))
        homeWaiting.group = ""
        model.applySessions([homeWaiting.machineRef: [homeWaiting]])

        #expect(model.assistantBadges(in: "") == ["assistant": 1])
        #expect(model.assistantBadges(in: "g1").isEmpty, "current hub's waiting sessions never leak into another hub")
        #expect(!model.othersWaiting, "only the current hub's current assistant has something waiting")

        // Another hub's assistant (even with the same "assistant" ID) sets othersWaiting.
        model.inboxNeedsYou["g1"] = ["assistant": 2]
        #expect(model.assistantBadges(in: "g1") == ["assistant": 2])
        #expect(model.assistantBadges(in: "") == ["assistant": 1])
        #expect(model.othersWaiting)

        var workWaiting = try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"box","session_id":"s-work","state":"needs_you","manager":"m-1"}"#.utf8))
        workWaiting.group = "g1"
        model.applySessions([homeWaiting.machineRef: [homeWaiting], workWaiting.machineRef: [workWaiting]])
        #expect(model.assistantBadges(in: "g1") == ["assistant": 2, "m-1": 1])

        // Switch atomically to g1/m-1; clear all other assistants' waiting items -> othersWaiting becomes false.
        model.selectHub("g1", assistant: "m-1")
        #expect(model.managerComputerNames.name(for: probe) == "Dev Box")
        #expect(model.othersWaiting, "home hub and g1's default assistant still wait")
        model.inboxNeedsYou["g1"] = [:]
        model.applySessions([homeWaiting.machineRef: [], workWaiting.machineRef: [workWaiting]])
        #expect(model.assistantBadges(in: "g1") == ["m-1": 1])
        #expect(model.assistantBadges(in: "").isEmpty)
        #expect(!model.othersWaiting, "only current (g1/m-1) has something waiting")
    }

    @Test func countsViewHubStaysAuthoritativeWhileSiblingLegacyHubCountsIndependently() async throws {
        let suite = "manager-switch-countsview-\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }

        let hubA = FakeHub(url: "http://127.0.0.1:1")
        hubA.on("GET", "/api/v1/managers", json: #"""
        {"default":"assistant","managers":[{"id":"assistant","name":"助手","online":true,"default":true,"builtin":true,"counts_view":true}]}
        """#)
        let hubB = FakeHub(url: "http://127.0.0.1:2")
        let model = try multiHubModel(hubA: hubA, hubB: hubB, defaults: defaults)
        defer { for link in model.links { link.live.disconnect() } }
        await model.navigationCounts.restore()

        // Hub A advertises counts_view; Hub B is a legacy hub without counts_view.
        model.countsHello(HubHello(features: [CountsViewMessage.feature]), group: "")
        await model.refreshManagerRoster("")
        let frame = Data(#"""
            {"type":"counts","manager":"assistant","view":{"epoch":"e1","rev":1,"as_of":1,"build":"fixture",
              "counts":{"agents_needs_you":{"n":4},"persona_cards":{"n":1}}}}
            """#.utf8)
        model.handle(try #require(ServerEvent.decode(frame)), group: "")

        model.countsHello(HubHello(), group: "g1")
        model.managerRosters["g1"] = try Self.roster()

        #expect(!model.usesLegacySwitcherCounts(in: ""))
        #expect(model.usesLegacySwitcherCounts(in: "g1"))
        #expect(model.resolveNavigationCounts([.agentsNeedsYou], in: ["": .manager("assistant")]) == .authoritative(4))

        // Legacy sessions and inbox counts on the counts_view hub must never leak into its switcher badges while
        // inbox_unread is not part of the counts view; the legacy sibling hub still reports its own badges.
        var homeWaiting = try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"box","session_id":"s-home","state":"needs_you","manager":"assistant"}"#.utf8))
        homeWaiting.group = ""
        model.inboxNeedsYou[""] = ["assistant": 3]
        model.inboxNeedsYou["g1"] = ["m-1": 2]
        model.applySessions([homeWaiting.machineRef: [homeWaiting]])

        #expect(model.assistantBadges(in: "").isEmpty, "counts_view hub does not fall back to legacy switcher counts")
        #expect(model.assistantBadges(in: "g1") == ["m-1": 2])
        #expect(model.othersWaiting, "legacy sibling hub still drives the other-assistant indicator")

        model.inboxNeedsYou["g1"] = [:]
        #expect(model.assistantBadges(in: "g1").isEmpty)
        #expect(!model.othersWaiting)
    }
}
