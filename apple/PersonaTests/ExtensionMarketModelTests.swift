import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Holds the first catalog read until the test releases it, so a newer read can finish first.
@MainActor
private final class ExtensionMarketLoadGate {
    private var entered = false
    private var enter: CheckedContinuation<Void, Never>?
    private var releases: [CheckedContinuation<Void, Never>] = []

    func hold() async {
        entered = true
        enter?.resume()
        enter = nil
        await withCheckedContinuation { releases.append($0) }
    }

    func waitForEntered() async {
        if entered { return }
        await withCheckedContinuation { enter = $0 }
    }

    func open() {
        let all = releases
        releases.removeAll()
        all.forEach { $0.resume() }
    }
}

/// Extension Market (ExtensionMarketModel, MarketExtensionModel) and a plugin's declarative UI (ExtensionViewModel, ExtensionLauncherModel):
/// what the hub sends decodes; the catalog is searched and filtered by market; markets are added (the hub's reason
/// comes back), refreshed, given a token and removed; installing and upgrading go preview → the digest agreed to;
/// removing is only for a plugin from this market; a View's fields go back on submit, a secret never prefilled; a
/// launcher section that says unsupported is hidden without an error.
@MainActor
struct ExtensionMarketModelTests {
    private static let markets = #"""
    [{"id":"m1","spec":"https://plugins.example.com/","name":"Example 插件","has_token":false,"plugins":2,"warnings":[],
      "fetched_at":"2026-11-04T06:00:00Z","added_at":"2026-11-01T08:00:00Z"},
     {"id":"m2","spec":"github:example/team","name":"团队插件","has_token":true,"plugins":1,"warnings":["第 3 个插件：没有 manifest"],
      "error":"读不到索引"}]
    """#

    private static func catalog(_ plugins: String) -> String {
        #"{"markets":"# + markets + #","plugins":["# + plugins + #"],"platform":"linux-amd64"}"#
    }

    private static let calendar = #"""
    {"market":"m1","market_name":"Example 插件","id":"example-calendar","name":"Example 日历","version":"0.9.0","tags":["日历"],
     "permissions":[{"key":"runs_code","title":"在运行 Persona 服务器的电脑上运行程序"}]}
    """#
    private static let gateway = #"""
    {"market":"m1","id":"example-gateway","name":"Example 网关面板","version":"1.1.0","installed":"1.0.0","installed_source":"installed",
     "from_this_market":true,"upgradable":true,"tags":[]}
    """#
    private static let windows = #"""
    {"market":"m2","id":"team-windows","name":"Windows 工具","version":"0.2.0","problem":"没有这台 hub 能用的包"}
    """#
    private static let notes = #"""
    {"market":"m1","id":"example-notes","name":"Example Notes","version":"1.2.0","installed":"1.2.0","installed_source":"installed"}
    """#

    private static let detail = #"{"id":"example-calendar","name":"Example 日历","kind":"connectors","status":"running"}"#

    private func market(_ hub: FakeHub, roster: ManagerRoster? = nil) -> ExtensionMarketModel {
        ExtensionMarketModel(deps: .init(api: { hub.client }, roster: { roster }))
    }

    @Test func theCatalogDecodesAndSaysHowEachStands() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/plugins/-/catalog", json: Self.catalog([Self.calendar, Self.gateway, Self.windows, Self.notes].joined(separator: ",")))
        let page = market(hub)
        await page.load()
        let items = try #require(page.items)
        #expect(page.error == nil && items.count == 4 && page.markets.count == 2 && page.platform == "linux-amd64")
        let byID = Dictionary(uniqueKeysWithValues: items.map { ($0.pluginID, $0) })
        let calendar = try #require(byID["example-calendar"])
        let gateway = try #require(byID["example-gateway"])
        #expect(ExtensionMarketText.step(calendar) == .install)
        #expect(ExtensionMarketText.step(gateway) == .upgrade)
        #expect(ExtensionMarketText.step(try #require(byID["team-windows"])) == .unavailable)
        #expect(ExtensionMarketText.step(try #require(byID["example-notes"])) == .upToDate)
        #expect(ExtensionMarketText.state(gateway) == "可升级 · 1.0.0 → 1.1.0")
        #expect(calendar.id == "m1/example-calendar" && calendar.marketName == "Example 插件")
        #expect(page.markets[1].hasToken && page.markets[1].error == "读不到索引" && page.markets[1].warnings == ["第 3 个插件：没有 manifest"])
        #expect(page.markets[0].fetchedAt != nil)
    }

    /// The official market reads Official Extensions on its chip and its plugins, whatever its index calls it (#5017); others keep theirs.
    @Test func theOfficialMarketReadsOfficialExtensions() async throws {
        let hub = FakeHub()
        let json = #"""
        {"markets":[{"id":"o1","spec":"github:example/extensions","name":"Example 扩展","official":true,"has_token":false},
                    {"id":"m1","spec":"https://plugins.example.com/","name":"Example 插件","has_token":false}],
         "plugins":[{"market":"o1","market_name":"Example 扩展","id":"a","name":"A","version":"1.0.0"},
                    {"market":"m1","market_name":"Example 插件","id":"b","name":"B","version":"1.0.0"}]}
        """#
        hub.on("GET", "/api/v1/plugins/-/catalog", json: json)
        let page = market(hub)
        await page.load()
        let items = try #require(page.items)
        #expect(page.markets.map(\.title) == ["官方扩展", "Example 插件"])
        #expect(items.map(\.marketName) == ["官方扩展", "Example 插件"])
    }

    @Test func searchAndMarketGoToTheHub() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/plugins/-/catalog", json: Self.catalog(Self.calendar))
        let page = market(hub)
        page.query = "  日历 "
        page.market = "m1"
        await page.load(refresh: true)
        let q = hub.sent("GET", "/api/v1/plugins/-/catalog").last?.query
        #expect(q == ["q": "日历", "market": "m1", "refresh": "1"])
        // A market that is gone is no longer the filter.
        page.market = "gone"
        await page.load()
        #expect(page.market == nil)
    }

    @Test func addingAMarketSaysWhyTheHubRefused() async throws {
        let hub = FakeHub()
        var sent: JSONValue?
        hub.on("POST", "/api/v1/plugins/-/markets") { req in
            sent = try JSON.decoder.decode(JSONValue.self, from: req.body ?? Data())
            if sent?["token"] == nil { throw APIError(status: 400, message: "private market needs a token", fields: ["code": "market_failed"]) }
            return Data(#"{"id":"m3","spec":"github:example/private","name":"Private","has_token":true,"plugins":0}"#.utf8)
        }
        let page = market(hub)
        #expect(await page.addMarket(spec: " ", token: "") == .failed(String(localized: "Enter the market's address")))
        #expect(await page.addMarket(spec: "github:example/private", token: " ") == .failed("private market needs a token"))
        #expect(sent == .object(["spec": .string("github:example/private")]))
        #expect(await page.addMarket(spec: "github:example/private", token: "t0ken") == .saved)
        #expect(sent == .object(["spec": .string("github:example/private"), "token": .string("t0ken")]))
        #expect(page.markets.map(\.id) == ["m3"] && page.markets[0].hasToken)
    }

    @Test func marketsAreRefreshedGivenATokenAndRemoved() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/plugins/-/markets", json: #"{"markets":"# + Self.markets + "}")
        hub.on("POST", "/api/v1/plugins/-/markets/m2/refresh", json: #"{"id":"m2","spec":"github:example/team","name":"团队插件","has_token":true,"plugins":3}"#)
        var token: JSONValue?
        hub.on("PUT", "/api/v1/plugins/-/markets/m2/token") { req in
            token = try JSON.decoder.decode(JSONValue.self, from: req.body ?? Data())
            return Data(#"{"id":"m2","spec":"github:example/team","name":"团队插件","has_token":false,"plugins":3}"#.utf8)
        }
        hub.on("DELETE", "/api/v1/plugins/-/markets/m1", json: #"{"ok":true}"#)
        let page = market(hub)
        await page.loadMarkets()
        #expect(page.markets.count == 2)
        await page.refreshMarket("m2")
        #expect(page.markets[1].plugins == 3 && page.markets[1].error == nil && page.busyMarket == nil)
        #expect(await page.setToken("m2", token: "") == .saved)
        #expect(token == .object(["token": .string("")]) && !page.markets[1].hasToken)
        page.market = "m1"
        await page.removeMarket("m1")
        #expect(page.markets.map(\.id) == ["m2"] && page.market == nil && page.error == nil)
    }

    @Test func removalCountsOnlyTheDefaultManagersAffectedExtensions() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/plugins", json: #"{"plugins":[{"id":"a","name":"A","kind":"ui","status":"running","source":"installed","auto_upgrade":true,"market":"m1"},{"id":"b","name":"B","kind":"ui","status":"disabled","source":"installed","auto_upgrade":false,"market":"m1"},{"id":"c","name":"C","kind":"ui","status":"running","source":"installed","auto_upgrade":true,"market":"m2"},{"id":"other","name":"Other","kind":"ui","status":"running","source":"installed","manager":"other","auto_upgrade":true,"market":"m1"}]}"#)
        let roster = ManagerRoster(managers: [
            HubManager(id: "assistant", name: "Assistant", online: true),
            HubManager(id: "other", name: "Other", online: true),
        ], defaultID: "assistant")
        let page = market(hub, roster: roster)
        await page.prepareRemoval(of: "m1")
        #expect(page.removalMarket == "m1" && page.removalCount == 2)
        #expect(page.error == nil, "counting is explanatory and must not block the market page")
    }

    private static let managerCopies = #"{"plugins":[{"id":"default","name":"Default","kind":"ui","status":"running","manager":"m-2","auto_upgrade":true,"market":"m1"},{"id":"builtin","name":"Built-in assistant","kind":"ui","status":"running","manager":"assistant","auto_upgrade":true,"market":"m1"},{"id":"unstamped","name":"Unstamped","kind":"ui","status":"running","auto_upgrade":true,"market":"m1"}]}"#

    @Test func removalCountUsesTheRostersActualDefaultManager() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/plugins", json: Self.managerCopies)
        let roster = ManagerRoster(managers: [
            HubManager(id: "m-2", name: "Second", online: true),
            HubManager(id: "assistant", name: "Assistant", online: true),
        ], defaultID: "m-2")
        let page = market(hub, roster: roster)
        await page.prepareRemoval(of: "m1")
        #expect(page.removalCount == 2, "the m-2 copy and the default's unstamped copy count; the assistant's copy does not")
    }

    @Test func removalCountStaysUnknownWhenTheDefaultManagerIsUnknown() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/plugins", json: Self.managerCopies)
        let page = market(hub)
        await page.prepareRemoval(of: "m1")
        #expect(page.removalCount == nil, "without the roster, an explicitly stamped assistant is not necessarily the default")
    }

    @Test func removalCountDistinguishesAnOldHubFromNoAffectedExtensions() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/plugins", json: #"{"plugins":[{"id":"old","name":"Old","kind":"ui","status":"running","source":"installed","auto_upgrade":true}]}"#)
        let page = market(hub)
        await page.prepareRemoval(of: "m1")
        #expect(page.removalMarket == "m1" && page.removalCount == nil, "an auto-upgrade item without market means the hub cannot give a trustworthy count")

        hub.on("GET", "/api/v1/plugins", json: #"{"plugins":[{"id":"c","name":"C","kind":"ui","status":"running","source":"installed","auto_upgrade":true,"market":"m2"}]}"#)
        await page.prepareRemoval(of: "m1")
        #expect(page.removalCount == 0)
    }

    @Test func removalCopyCoversUnknownNoneOneAndSeveral() {
        #expect(ExtensionMarketText.removalReason(nil) == "Persona 服务器不再读这个市场。从它装的扩展留着，但不再升级，直到用同样的地址把市场加回来。")
        #expect(ExtensionMarketText.removalReason(0) == "Persona 服务器不再读这个市场。没有扩展是从它装的。")
        #expect(ExtensionMarketText.removalReason(1) == "Persona 服务器不再读这个市场。从它装的 1 个扩展留着，但不再升级，直到用同样的地址把市场加回来。")
        #expect(ExtensionMarketText.removalReason(2) == "Persona 服务器不再读这个市场。从它装的 2 个扩展留着，但不再升级，直到用同样的地址把市场加回来。")
    }

    @Test func installingGoesThroughThePreviewsDigest() async throws {
        let hub = FakeHub()
        var installed = false
        hub.on("GET", "/api/v1/plugins/-/catalog") { _ in
            Data(Self.catalog(installed ? #"{"market":"m1","id":"example-calendar","name":"Example 日历","version":"0.9.0","installed":"0.9.0","installed_source":"installed","from_this_market":true}"# : Self.calendar).utf8)
        }
        var previewBody: JSONValue?, installBody: JSONValue?
        let expires = Date.now.addingTimeInterval(3600).ISO8601Format()
        hub.on("POST", "/api/v1/plugins/-/catalog/preview") { req in
            previewBody = try JSON.decoder.decode(JSONValue.self, from: req.body ?? Data())
            return Data(#"{"preview_id":"pv1","manifest":{"id":"example-calendar","name":"Example 日历","version":"0.9.0"},"permissions":[{"key":"runs_code","title":"在运行 Persona 服务器的电脑上运行程序"}],"permissions_digest":"d1","expires_at":"\#(expires)","market":"m1"}"#.utf8)
        }
        hub.on("POST", "/api/v1/plugins/-/install") { req in
            installBody = try JSON.decoder.decode(JSONValue.self, from: req.body ?? Data())
            installed = true
            return Data(Self.detail.utf8)
        }
        hub.on("DELETE", "/api/v1/plugins/example-calendar/-/", json: #"{"ok":true}"#)
        let page = MarketExtensionModel(market: "m1", id: "example-calendar", deps: .init(api: { hub.client }))
        await page.load()
        #expect(page.step == .install && !page.canUninstall)
        #expect(await page.uninstall() == false, "nothing to remove yet")
        await page.prepare()
        let pv = try #require(page.preview)
        #expect(previewBody == .object(["market": .string("m1"), "plugin": .string("example-calendar")]))
        #expect(pv.permissions.map(\.key) == ["runs_code"] && pv.upgrade != true)
        #expect(await page.confirm())
        #expect(installBody == .object(["preview_id": .string("pv1"), "permissions_digest": .string("d1")]))
        #expect(page.preview == nil && page.step == .upToDate && page.canUninstall)
        #expect(await page.uninstall())
        #expect(hub.sent("DELETE", "/api/v1/plugins/example-calendar/-/").count == 1)
    }

    @Test func anUpgradeListsWhatItAsksForInAddition() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/plugins/-/catalog", json: Self.catalog(Self.gateway))
        hub.on("POST", "/api/v1/plugins/-/catalog/preview", json: #"""
        {"preview_id":"pv2","manifest":{"id":"example-gateway","version":"1.1.0"},"permissions":[],"permissions_digest":"d2","upgrade":true,"from":"1.0.0",
         "more_permissions":true,"added_permissions":[{"key":"network","title":"访问网络","detail":"status.example.com"}]}
        """#)
        var upgraded: JSONValue?
        hub.on("POST", "/api/v1/plugins/example-gateway/-/upgrade") { req in
            upgraded = try JSON.decoder.decode(JSONValue.self, from: req.body ?? Data())
            return Data(#"{"id":"example-gateway","name":"Example 网关面板","kind":"ui","status":"running"}"#.utf8)
        }
        let page = MarketExtensionModel(market: "m1", id: "example-gateway", deps: .init(api: { hub.client }))
        await page.load()
        #expect(page.step == .upgrade && page.canUninstall)
        await page.prepare()
        #expect(page.preview?.addedPermissions?.map(\.detail) == ["status.example.com"] && page.preview?.from == "1.0.0")
        #expect(await page.confirm())
        #expect(upgraded == .object(["preview_id": .string("pv2"), "permissions_digest": .string("d2")]))
    }

    /// A rename (#2511): the upgrade row says the ID changes, and a market page opened under the old ID (a link from
    /// before the rename) still finds the extension and upgrades the installed one.
    @Test func aRenamedExtensionIsFoundUnderEitherID() async throws {
        let upgrade = try JSON.decoder.decode(ExtensionUpgrade.self, from: Data(
            #"{"id":"old-gateway","market":"m1","from":"1.0.0","to":"1.1.0","state":"needs_permission","rename_from":"old-gateway","rename_to":"example-gateway","detail":"ID 从 old-gateway 改为 example-gateway"}"#.utf8))
        #expect(upgrade.id == "old-gateway" && upgrade.renameTo == "example-gateway")
        #expect(ExtensionText.upgradeDetail(upgrade) == "ID 从 old-gateway 改为 example-gateway", "the hub's words for the ID change, not a permissions change")

        let hub = FakeHub()
        hub.on("GET", "/api/v1/plugins/-/catalog", json: Self.catalog(#"""
        {"market":"m1","id":"example-gateway","name":"Example 网关面板","version":"1.1.0","installed":"1.0.0","installed_source":"installed",
         "from_this_market":true,"upgradable":true,"replaces":"old-gateway","rename_from":"old-gateway"}
        """#))
        hub.on("POST", "/api/v1/plugins/-/catalog/preview", json: #"""
        {"preview_id":"pv3","manifest":{"id":"example-gateway","version":"1.1.0"},"permissions":[],"permissions_digest":"d3","upgrade":true,"from":"1.0.0",
         "rename_from":"old-gateway"}
        """#)
        hub.on("POST", "/api/v1/plugins/old-gateway/-/upgrade", json: #"{"id":"example-gateway","name":"Example 网关面板","kind":"ui","status":"running"}"#)
        let page = MarketExtensionModel(market: "m1", id: "old-gateway", deps: .init(api: { hub.client }))
        await page.load()
        #expect(page.error == nil && page.item?.pluginID == "example-gateway" && page.step == .upgrade)
        await page.prepare()
        #expect(await page.confirm())
        #expect(hub.sent("POST", "/api/v1/plugins/old-gateway/-/upgrade").count == 1)
    }

    @Test func aRefusedPreviewIsSaid() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/plugins/-/catalog", json: Self.catalog(Self.windows))
        hub.on("POST", "/api/v1/plugins/-/catalog/preview") { _ in
            throw APIError(status: 400, message: "没有这台 hub 能用的包", fields: ["code": "invalid_plugin"])
        }
        let page = MarketExtensionModel(market: "m2", id: "team-windows", deps: .init(api: { hub.client }))
        await page.load()
        #expect(page.step == .unavailable)
        await page.prepare()
        #expect(page.preview == nil && page.error == "没有这台 hub 能用的包" && !page.working)
    }

    @Test func theExtensionListSaysWhetherThereAreMarkets() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/plugins", json: #"{"plugins":[],"can_install":true,"markets":true}"#)
        let page = ExtensionsModel(deps: .init(api: { hub.client }))
        await page.load()
        #expect(page.markets && page.plugins?.isEmpty == true)
        hub.on("GET", "/api/v1/plugins", json: #"{"plugins":[]}"#)
        await page.load()
        #expect(!page.markets, "an older hub: no market")
        hub.on("GET", "/api/v1/plugins/example-gateway/-/", json: #"""
        {"id":"example-gateway","name":"Example 网关面板","kind":"ui","status":"running",
         "ui":[{"plugin":"example-gateway","id":"home","title":"概况","placement":"plugin_page"},
               {"plugin":"example-gateway","id":"panel","title":"面板","placement":"launcher_section"}]}
        """#)
        let detail = ExtensionModel(id: "example-gateway", deps: .init(api: { hub.client }))
        await detail.load()
        #expect(detail.detail?.ui.map(\.id) == ["home"])
    }

    // MARK: Cancellation, plain errors and stale catalog answers

    @Test func aCancelledCatalogLoadLeavesTheCatalogAndErrorAlone() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/plugins/-/catalog", json: Self.catalog(Self.calendar))
        let page = market(hub)
        await page.load()
        #expect(page.items?.map(\.pluginID) == ["example-calendar"])

        hub.on("GET", "/api/v1/plugins/-/catalog") { _ in throw CancellationError() }
        await page.load(refresh: true)
        #expect(page.items?.map(\.pluginID) == ["example-calendar"])
        #expect(page.error == nil)
        #expect(page.loading == false)
    }

    @Test func aStaleCatalogAnswerDoesNotOverwriteANewerLoad() async {
        let hub = FakeHub()
        let gate = ExtensionMarketLoadGate()
        var calls = 0
        hub.onAsync("GET", "/api/v1/plugins/-/catalog") { _ in
            calls += 1
            if calls == 1 {
                await gate.hold()
                return Data(Self.catalog(Self.calendar).utf8)
            }
            return Data(Self.catalog(Self.gateway).utf8)
        }
        let page = market(hub)
        let first = Task { await page.load() }
        await gate.waitForEntered()
        await page.load()
        #expect(page.items?.map(\.pluginID) == ["example-gateway"])
        await gate.open()
        await first.value
        #expect(page.items?.map(\.pluginID) == ["example-gateway"])
        #expect(page.loading == false)
    }

    @Test func aTransportFailureInCatalogOrMarketReadShowsPlainLanguage() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/plugins/-/catalog") { _ in throw URLError(.badServerResponse) }
        hub.on("GET", "/api/v1/plugins/-/markets") { _ in throw URLError(.badServerResponse) }
        let page = market(hub)
        await page.load()
        let text = try #require(page.error)
        #expect(text == String(localized: "Can't reach the hub"))
        #expect(!text.contains("NSURLErrorDomain") && !text.contains("error -"))

        hub.on("GET", "/api/v1/plugins/-/catalog", json: Self.catalog(Self.calendar))
        await page.load()
        #expect(page.error == nil)
        await page.loadMarkets()
        let marketText = try #require(page.error)
        #expect(marketText == String(localized: "Can't reach the hub"))
    }

    @Test func aCancelledMarketLoadAndAutoUpgradeToggleWriteNoError() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/plugins/-/markets") { _ in throw CancellationError() }
        hub.on("PUT", "/api/v1/plugins/-/upgrades") { _ in throw CancellationError() }
        let page = market(hub)
        await page.loadMarkets()
        #expect(page.error == nil && page.loading == false)
        await page.setAutoUpgrade(true)
        #expect(page.autoUpgrade == nil)
        #expect(page.error == nil)
    }

    @Test func marketActionsUsePlainLanguageAndStaySilentOnCancellation() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/plugins/-/markets") { _ in throw URLError(.badServerResponse) }
        hub.on("PUT", "/api/v1/plugins/-/markets/m1/token") { _ in throw URLError(.badServerResponse) }
        hub.on("POST", "/api/v1/plugins/-/markets/m1/refresh") { _ in throw URLError(.badServerResponse) }
        let page = market(hub)
        #expect(await page.addMarket(spec: "github:example/repo", token: "") == .failed(String(localized: "Can't reach the hub")))
        #expect(await page.setToken("m1", token: "t") == .failed(String(localized: "Can't reach the hub")))
        await page.refreshMarket("m1")
        let busyText = try #require(page.error)
        #expect(busyText == String(localized: "Can't reach the hub"))
        #expect(page.busyMarket == nil)

        hub.on("GET", "/api/v1/plugins/-/catalog", json: Self.catalog(Self.calendar))
        await page.load()
        #expect(page.error == nil)
        hub.on("POST", "/api/v1/plugins/-/markets") { _ in throw CancellationError() }
        hub.on("PUT", "/api/v1/plugins/-/markets/m1/token") { _ in throw CancellationError() }
        hub.on("POST", "/api/v1/plugins/-/markets/m1/refresh") { _ in throw CancellationError() }
        #expect(await page.addMarket(spec: "github:example/repo", token: "") == .cancelled)
        #expect(await page.setToken("m1", token: "t") == .cancelled)
        await page.refreshMarket("m1")
        #expect(page.error == nil)
        #expect(page.busyMarket == nil)
    }

    @Test func aCancelledMarketSaveWithATransportErrorIsNotAFailure() async {
        let hub = FakeHub()
        let addGate = ExtensionMarketLoadGate()
        hub.onAsync("POST", "/api/v1/plugins/-/markets") { _ in
            await addGate.hold()
            throw URLError(.badServerResponse)
        }
        let page = market(hub)
        let add = Task { await page.addMarket(spec: "github:example/repo", token: "") }
        await addGate.waitForEntered()
        add.cancel()
        await addGate.open()
        #expect(await add.value == .cancelled)

        let tokenHub = FakeHub()
        let tokenGate = ExtensionMarketLoadGate()
        tokenHub.onAsync("PUT", "/api/v1/plugins/-/markets/m1/token") { _ in
            await tokenGate.hold()
            throw URLError(.badServerResponse)
        }
        let tokenPage = market(tokenHub)
        let token = Task { await tokenPage.setToken("m1", token: "t") }
        await tokenGate.waitForEntered()
        token.cancel()
        await tokenGate.open()
        #expect(await token.value == .cancelled)
    }

    @Test func aStaleMarketListAnswerDoesNotOverwriteMutations() async {
        let hub = FakeHub()
        let gate = ExtensionMarketLoadGate()
        hub.onAsync("GET", "/api/v1/plugins/-/markets") { _ in
            await gate.hold()
            return Data(#"{"markets":[{"id":"m1","spec":"https://old.example.com/","name":"Old","has_token":false,"plugins":1}]}"#.utf8)
        }
        hub.on("POST", "/api/v1/plugins/-/markets", json: #"{"id":"m3","spec":"github:example/repo","name":"New","has_token":false,"plugins":0}"#)
        let page = market(hub)
        let pending = Task { await page.loadMarkets() }
        await gate.waitForEntered()
        #expect(await page.addMarket(spec: "github:example/repo", token: "") == .saved)
        await gate.open()
        await pending.value
        #expect(page.markets.map(\.id) == ["m1", "m3"])
        #expect(page.loading == false)
    }

    @Test func aFailedFirstAddKeepsTheMarketsFromTheOpeningRead() async {
        let hub = FakeHub()
        let gate = ExtensionMarketLoadGate()
        hub.onAsync("GET", "/api/v1/plugins/-/markets") { _ in
            await gate.hold()
            return Data(#"{"markets":[{"id":"m1","spec":"https://old.example.com/","name":"Old","has_token":false,"plugins":1}]}"#.utf8)
        }
        hub.on("POST", "/api/v1/plugins/-/markets") { _ in throw APIError(status: 400, message: "cannot read index") }
        let page = market(hub)
        let pending = Task { await page.loadMarkets() }
        await gate.waitForEntered()
        #expect(await page.addMarket(spec: "github:example/repo", token: "") == .failed("cannot read index"))
        await gate.open()
        await pending.value
        #expect(page.markets.map(\.id) == ["m1"])
        #expect(page.loading == false)
    }

    @Test func aStaleMarketListAnswerDoesNotRestoreARemovedMarket() async {
        let hub = FakeHub()
        let gate = ExtensionMarketLoadGate()
        var calls = 0
        hub.onAsync("GET", "/api/v1/plugins/-/markets") { _ in
            calls += 1
            if calls == 2 {
                await gate.hold()
            }
            return Data(#"{"markets":[{"id":"m1","spec":"https://old.example.com/","name":"Old","has_token":false,"plugins":1},{"id":"m2","spec":"github:example/team","name":"Team","has_token":false,"plugins":1}]}"#.utf8)
        }
        hub.on("DELETE", "/api/v1/plugins/-/markets/m1", json: #"{"ok":true}"#)
        let page = market(hub)
        await page.loadMarkets()
        #expect(page.markets.map(\.id) == ["m1", "m2"])
        let pending = Task { await page.loadMarkets() }
        await gate.waitForEntered()
        await page.removeMarket("m1")
        await gate.open()
        await pending.value
        #expect(page.markets.map(\.id) == ["m2"])
        #expect(page.loading == false)
    }

    @Test func deletingAMarketDuringTheFirstReadKeepsItOutOfTheLateSnapshot() async {
        let hub = FakeHub()
        let gate = ExtensionMarketLoadGate()
        hub.onAsync("GET", "/api/v1/plugins/-/markets") { _ in
            await gate.hold()
            return Data(#"{"markets":[{"id":"m1","spec":"https://old.example.com/","name":"Old","has_token":false,"plugins":1},{"id":"m2","spec":"github:example/team","name":"Team","has_token":false,"plugins":1},{"id":"m3","spec":"github:example/repo","name":"New","has_token":false,"plugins":0}]}"#.utf8)
        }
        hub.on("DELETE", "/api/v1/plugins/-/markets/m1", json: #"{"ok":true}"#)
        let page = market(hub)
        let pending = Task { await page.loadMarkets() }
        await gate.waitForEntered()
        await page.removeMarket("m1")
        await gate.open()
        await pending.value
        #expect(page.markets.map(\.id) == ["m2", "m3"])
        #expect(page.markets.first { $0.id == "m2" }?.name == "Team")
        #expect(page.loading == false)
    }

    @Test func addingThenDeletingAMarketDuringTheFirstReadKeepsItDeleted() async {
        let hub = FakeHub()
        let gate = ExtensionMarketLoadGate()
        hub.onAsync("GET", "/api/v1/plugins/-/markets") { _ in
            await gate.hold()
            return Data(#"{"markets":[{"id":"m1","spec":"https://old.example.com/","name":"Old","has_token":false,"plugins":1},{"id":"m2","spec":"github:example/team","name":"Team","has_token":false,"plugins":1},{"id":"m3","spec":"github:example/repo","name":"Snapshot Copy","has_token":false,"plugins":1}]}"#.utf8)
        }
        hub.on("POST", "/api/v1/plugins/-/markets", json: #"{"id":"m3","spec":"github:example/repo","name":"New","has_token":false,"plugins":0}"#)
        hub.on("DELETE", "/api/v1/plugins/-/markets/m3", json: #"{"ok":true}"#)
        let page = market(hub)
        let pending = Task { await page.loadMarkets() }
        await gate.waitForEntered()
        #expect(await page.addMarket(spec: "github:example/repo", token: "") == .saved)
        await page.removeMarket("m3")
        await gate.open()
        await pending.value
        #expect(page.markets.map(\.id) == ["m1", "m2"])
        #expect(page.loading == false)
    }

    @Test func readdingAMarketAfterDeleteSurvivesTheLateFirstSnapshot() async throws {
        let hub = FakeHub()
        let gate = ExtensionMarketLoadGate()
        hub.onAsync("GET", "/api/v1/plugins/-/markets") { _ in
            await gate.hold()
            return Data(#"{"markets":[{"id":"m1","spec":"https://old.example.com/","name":"Old","has_token":false,"plugins":1},{"id":"m2","spec":"github:example/team","name":"Team","has_token":false,"plugins":1},{"id":"m3","spec":"github:example/repo","name":"Snapshot Copy","has_token":false,"plugins":1}]}"#.utf8)
        }
        var adds = 0
        hub.on("POST", "/api/v1/plugins/-/markets") { _ in
            adds += 1
            if adds == 1 {
                return Data(#"{"id":"m3","spec":"github:example/repo","name":"First","has_token":false,"plugins":0}"#.utf8)
            }
            return Data(#"{"id":"m3","spec":"github:example/repo","name":"Readded","has_token":true,"plugins":3}"#.utf8)
        }
        hub.on("DELETE", "/api/v1/plugins/-/markets/m3", json: #"{"ok":true}"#)
        let page = market(hub)
        let pending = Task { await page.loadMarkets() }
        await gate.waitForEntered()
        #expect(await page.addMarket(spec: "github:example/repo", token: "") == .saved)
        await page.removeMarket("m3")
        #expect(await page.addMarket(spec: "github:example/repo", token: "token") == .saved)
        await gate.open()
        await pending.value
        #expect(page.markets.map(\.id) == ["m1", "m2", "m3"])
        let readded = try #require(page.markets.first { $0.id == "m3" })
        #expect(readded.name == "Readded" && readded.hasToken && readded.plugins == 3)
        #expect(page.loading == false)
    }

    @Test func aStaleCatalogAnswerDoesNotOverwriteATokenChange() async {
        let hub = FakeHub()
        let gate = ExtensionMarketLoadGate()
        hub.onAsync("GET", "/api/v1/plugins/-/catalog") { _ in
            await gate.hold()
            return Data(#"{"markets":[{"id":"m1","spec":"https://plugins.example.com/","name":"Example","has_token":false,"plugins":1}],"plugins":[]}"#.utf8)
        }
        hub.on("PUT", "/api/v1/plugins/-/markets/m1/token", json: #"{"id":"m1","spec":"https://plugins.example.com/","name":"Example","has_token":true,"plugins":1}"#)
        let page = market(hub)
        let pending = Task { await page.load() }
        await gate.waitForEntered()
        #expect(await page.setToken("m1", token: "t") == .saved)
        await gate.open()
        await pending.value
        #expect(page.markets.map(\.hasToken) == [true])
        #expect(page.loading == false)
    }
}

/// A plugin's View (docs/extensions/extensions.md「Declarative UI」).
@MainActor
struct ExtensionViewModelTests {
    private static let view = #"""
    {"view":{"title":"Example 网关","state":"tab=overview","sections":[
      {"title":"概况","items":[{"type":"metric","label":"余额","value":"¥ 182.40","tone":"positive"},
                              {"type":"progress","label":"今日","ratio":0.93,"tone":"danger"},{"type":"divider"},
                              {"type":"row","title":"工作","badge":{"text":"有效","tone":"positive"},"action":{"id":"key:work"}}]},
      {"items":[{"type":"field","name":"note","label":"备注","kind":"text","value":"hi"},
                {"type":"field","name":"token","label":"Token","kind":"secret","value":"leaked"},
                {"type":"field","name":"auto","label":"提醒","kind":"toggle"},
                {"type":"field","name":"plan","label":"套餐","kind":"choice","value":"team","choices":[{"value":"solo","title":"个人"},{"value":"team"}]},
                {"type":"button","title":"保存","action":{"id":"save","submit":true}},
                {"type":"link","title":"后台","url":"https://example.com/console"}]}]}}
    """#

    @Test func aViewDecodesAndItsFieldsStartAsTheySay() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/plugins/example-gateway/-/ui/home", json: Self.view)
        let page = ExtensionViewModel(plugin: "example-gateway", ui: "home", deps: .init(api: { hub.client }))
        await page.load()
        let v = try #require(page.view)
        #expect(v.title == "Example 网关" && v.sections.count == 2 && v.sections[0].items.map(\.type) == ["metric", "progress", "divider", "row"])
        #expect(v.sections[0].items[1].progress?.ratio == 0.93 && v.sections[0].items[3].row?.badge?.tone == "positive")
        #expect(v.sections[1].items[3].field?.choices?.map(\.label) == ["个人", "team"])
        #expect(page.values == ["note": "hi", "token": "", "auto": "false", "plan": "team"], "a secret is never prefilled")
        #expect(ExtensionUIStyle.tone("danger") == Theme.danger && ExtensionUIStyle.tone("bogus") == .secondary)
        // Drawing sends no action and no values; the context says where and for whom (docs/extensions/extensions.md「UI slots」, context).
        let body = try JSON.decoder.decode(JSONValue.self, from: hub.requests.last?.body ?? Data())
        #expect(body["action"] == nil && body["values"] == nil && body["state"] == nil)
        #expect(body["context"]?["ui_version"] == .number(18) && body["context"]?["platform"] == .string("ios"))
        #expect(body["context"]?["tz"]?.string == TimeZone.current.identifier && body["context"]?["locale"]?.string?.isEmpty == false)
        #expect(body["context"]?["launcher"] == nil && body["context"]?["machine"] == nil)
    }

    @Test func submitTakesTheFieldsAndTheStateAlong() async throws {
        let hub = FakeHub()
        var bodies: [JSONValue] = []
        hub.on("POST", "/api/v1/plugins/example-gateway/-/ui/home") { req in
            let b = try JSON.decoder.decode(JSONValue.self, from: req.body ?? Data())
            bodies.append(b)
            switch b["action"]?.string {
            case "save": return Data(#"{"toast":"已保存"}"#.utf8)
            case "key:work": return Data(#"{"open_url":"https://example.com/console/keys"}"#.utf8)
            case "bad": return Data(#"{"open_url":"http://example.com/plain"}"#.utf8)
            default: return Data(Self.view.utf8)
            }
        }
        let page = ExtensionViewModel(plugin: "example-gateway", ui: "home", context: ExtensionUIContext.here(launcher: "work"), deps: .init(api: { hub.client }))
        await page.load()
        page.values["token"] = "s3cret"
        page.values["auto"] = "true"
        let saved = await page.perform(ExtensionAction(id: "save", submit: true))
        #expect(saved == .init(toast: "已保存"))
        #expect(bodies[1]["context"]?["launcher"] == .string("work"))
        var sent = bodies[1]
        if case .object(var o) = sent { o["context"] = nil; sent = .object(o) }
        #expect(sent == .object(["state": .string("tab=overview"), "action": .string("save"),
                                      "values": .object(["note": .string("hi"), "token": .string("s3cret"), "auto": .string("true"), "plan": .string("team")])]))
        let opened = await page.perform(ExtensionAction(id: "key:work"))
        #expect(opened.url?.absoluteString == "https://example.com/console/keys")
        #expect(bodies[2]["values"] == nil, "only a submit sends the fields")
        #expect(await page.perform(ExtensionAction(id: "bad")).url == nil, "only https opens")
        // Nothing in the answer: drawn again.
        hub.on("POST", "/api/v1/plugins/example-gateway/-/ui/home") { req in
            let b = try JSON.decoder.decode(JSONValue.self, from: req.body ?? Data())
            bodies.append(b)
            return Data((b["action"] == nil ? Self.view : "{}").utf8)
        }
        let before = bodies.count
        #expect(await page.perform(ExtensionAction(id: "noop")) == .init())
        #expect(bodies.count == before + 2 && bodies.last?["action"] == nil)
    }

    @Test func aFailureIsSaidAndCanBeRetried() async {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/plugins/example-gateway/-/ui/home") { _ in
            throw APIError(status: 502, message: "插件没有回答", fields: ["code": "plugin_failed"])
        }
        let page = ExtensionViewModel(plugin: "example-gateway", ui: "home", deps: .init(api: { hub.client }))
        await page.load()
        #expect(page.view == nil && page.error == "插件没有回答" && !page.unsupported)
        hub.on("POST", "/api/v1/plugins/example-gateway/-/ui/home", json: Self.view)
        await page.load()
        #expect(page.view != nil && page.error == nil)
    }

    /// #1339: a section without hosts lists itself on every launcher; drawn for one whose gateway is not its own, the
    /// plugin says 404 unsupported and the section is not shown — no error either.
    @Test func anUnsupportedLauncherSectionIsHidden() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/plugins/-/ui", json: #"""
        {"ui":[{"plugin":"example-gateway","id":"panel","title":"Example 网关","placement":"launcher_section"},
               {"plugin":"example-gateway","id":"elsewhere","title":"别的网关","placement":"launcher_section"}]}
        """#)
        hub.on("POST", "/api/v1/plugins/example-gateway/-/ui/panel", json: #"{"view":{"sections":[{"items":[{"type":"metric","label":"余额","value":"1"}]}]}}"#)
        hub.on("POST", "/api/v1/plugins/example-gateway/-/ui/elsewhere") { _ in
            throw APIError(status: 404, message: "not this plugin's gateway", fields: ["code": "unsupported"])
        }
        let page = ExtensionLauncherModel(launcher: "work", deps: .init(api: { hub.client }))
        await page.load()
        #expect(hub.sent("GET", "/api/v1/plugins/-/ui").last?.query == ["placement": "launcher_section", "launcher": "work"])
        #expect(page.shown.map(\.place.id) == ["panel"])
        let hidden = try #require(page.models["example-gateway/elsewhere"])
        #expect(hidden.unsupported && hidden.error == nil)
        // Another 404 (the plugin gone) is an error, still shown.
        hub.on("POST", "/api/v1/plugins/example-gateway/-/ui/elsewhere") { _ in
            throw APIError(status: 404, message: "no such plugin", fields: ["code": "not_found"])
        }
        let other = ExtensionViewModel(plugin: "example-gateway", ui: "elsewhere", deps: .init(api: { hub.client }))
        await other.load()
        #expect(!other.unsupported && other.error == "no such plugin")
    }

    @Test func missingExtensionRouteOpensOfficialMarketInstallPageAndRespectsHubCapabilities() throws {
        let json = #"""
        {"markets":[
            {"id":"official","spec":"github:nwverse/persona-extensions","name":"Official","official":true,"has_token":false},
            {"id":"broken","spec":"github:example/broken-market","name":"Broken","official":true,"has_token":false,"error":"offline"},
            {"id":"community","spec":"https://plugins.example.com/","name":"Community","official":false,"has_token":false}
        ],
        "extensions":[
            {"market":"official","id":"mail","name":"Mail","version":"1.0.0"},
            {"market":"official","id":"github","name":"GitHub","version":"0.8.0"},
            {"market":"official","id":"recording","name":"Recording","version":"1.2.0","installed":"1.2.0"},
            {"market":"official","id":"briefing","name":"Briefing","version":"1.0.0","problem":"needs newer hub"},
            {"market":"broken","id":"second-opinion","name":"Second Opinion","version":"1.0.0"},
            {"market":"community","id":"web-publishing","name":"Web Publishing","version":"1.0.0"}
        ]}
        """#
        let catalog = try JSON.decoder.decode(ExtensionCatalog.self, from: Data(json.utf8))
        let withMarket: Set<String> = ["modules", "extension_manager"]
        let withoutMarket: Set<String> = ["modules"]

        // Direct official install page for missing extensions (mail, github).
        #expect(
            MissingExtensionInstallRoute.destination(extensionID: "mail", features: withMarket, catalog: catalog)
                == .marketExtension(market: "official", id: "mail")
        )
        #expect(
            MissingExtensionInstallRoute.destination(extensionID: "github", features: withMarket, catalog: catalog)
                == .marketExtension(market: "official", id: "github")
        )
        // Explicit manager is preserved on both direct install page and marketplace list fallback.
        #expect(
            MissingExtensionInstallRoute.destination(extensionID: "mail", features: withMarket, catalog: catalog, manager: "work")
                == .marketExtension(market: "official", id: "mail", manager: "work")
        )
        #expect(
            MissingExtensionInstallRoute.destination(extensionID: "recording", features: withMarket, catalog: catalog, manager: "work")
                == .pluginMarketFor(manager: "work")
        )
        #expect(
            MissingExtensionInstallRoute.destination(extensionID: "mail", features: withMarket, catalog: catalog, manager: "  ")
                == .marketExtension(market: "official", id: "mail", manager: nil)
        )
        // Already installed, problematic, errored market, or unofficial market fall back to the marketplace list.
        #expect(
            MissingExtensionInstallRoute.destination(extensionID: "recording", features: withMarket, catalog: catalog)
                == .pluginMarket
        )
        #expect(
            MissingExtensionInstallRoute.destination(extensionID: "briefing", features: withMarket, catalog: catalog)
                == .pluginMarket
        )
        #expect(
            MissingExtensionInstallRoute.destination(extensionID: "second-opinion", features: withMarket, catalog: catalog)
                == .pluginMarket
        )
        #expect(
            MissingExtensionInstallRoute.destination(extensionID: "web-publishing", features: withMarket, catalog: catalog)
                == .pluginMarket
        )
        // Older hub without extension_manager offers no marketplace route.
        #expect(
            MissingExtensionInstallRoute.destination(extensionID: "mail", features: withoutMarket, catalog: catalog)
                == nil
        )
        // Catalog read failure offers no marketplace route so the page stays on the explanation line.
        #expect(
            MissingExtensionInstallRoute.destination(extensionID: "mail", features: withMarket, catalog: nil)
                == nil
        )
    }

    @Test func missingExtensionPresentationPreservesExplanationAcrossMatchFailureAndNoMatch() throws {
        let json = #"""
        {"markets":[
            {"id":"official","spec":"github:nwverse/persona-extensions","name":"Official","official":true,"has_token":false}
        ],
        "extensions":[
            {"market":"official","id":"mail","name":"Mail","version":"1.0.0"}
        ]}
        """#
        let catalog = try JSON.decoder.decode(ExtensionCatalog.self, from: Data(json.utf8))
        let withMarket: Set<String> = ["modules", "extension_manager"]
        let withoutMarket: Set<String> = ["modules"]
        let mailOffLine = MailModule.settingsOffLine
        let connectorMissingLine = "The hub doesn't have this connector"

        // 1. Module off + catalog has official match -> install page keeps explanation line at top.
        let matched = MissingExtensionInstallRoute.presentation(
            extensionID: "mail", features: withMarket, catalog: catalog, line: mailOffLine, manager: "work"
        )
        #expect(matched == .marketExtension(market: "official", id: "mail", manager: "work", notice: mailOffLine))
        #expect(matched.notice == mailOffLine)

        // 2. Module off + catalog read failed (nil) -> stays on explanation line only, never switches to market list.
        let readFailed = MissingExtensionInstallRoute.presentation(
            extensionID: "mail", features: withMarket, catalog: nil, line: mailOffLine, manager: "work"
        )
        #expect(readFailed == .noticeOnly(notice: mailOffLine))
        #expect(readFailed.notice == mailOffLine)

        // 3. Module off + catalog succeeded without official match -> market list keeps explanation line at top.
        let noMatch = MissingExtensionInstallRoute.presentation(
            extensionID: "recording", features: withMarket, catalog: catalog, line: connectorMissingLine, manager: "work"
        )
        #expect(noMatch == .pluginMarket(manager: "work", notice: connectorMissingLine))
        #expect(noMatch.notice == connectorMissingLine)

        // Hub without extension_manager keeps explanation line only.
        #expect(
            MissingExtensionInstallRoute.presentation(
                extensionID: "mail", features: withoutMarket, catalog: catalog, line: mailOffLine
            ) == .noticeOnly(notice: mailOffLine)
        )
    }

    @Test func explicitManagerRoutesCatalogPreviewInstallAndOperationsToThatAssistant() async throws {
        let hub = FakeHub()
        let catalogJSON = #"""
        {"markets":[{"id":"official","spec":"github:nwverse/persona-extensions","name":"Official","official":true,"has_token":false}],
         "plugins":[{"market":"official","id":"mail","name":"Mail","version":"1.0.0"}]}
        """#
        let previewJSON = #"""
        {"preview_id":"pv-1","permissions_digest":"sha256:abc","market":"official",
         "manifest":{"id":"mail","name":"Mail","version":"1.0.0"},
         "permissions":[]}
        """#
        let installedJSON = #"{"id":"mail","name":"Mail","kind":"connectors","status":"running"}"#
        hub.on("GET", "/api/v1/plugins/-/catalog", json: catalogJSON)
        hub.on("POST", "/api/v1/plugins/-/catalog/preview", json: previewJSON)
        hub.on("POST", "/api/v1/plugins/-/install", json: installedJSON)
        hub.on("GET", "/api/v1/plugins/-/operations", json: #"{"operations":[]}"#)

        // Base API points to "current-assistant", while the opened market/detail page belongs to "work".
        let currentClient = hub.client.manager("current-assistant")
        let market = ExtensionMarketModel(manager: "work", deps: .init(api: { currentClient }))
        await market.load()
        #expect(hub.sent("GET", "/api/v1/plugins/-/catalog").last?.headers[APIClient.managerHeader] == "work")

        let directOps = ExtensionOperations(deps: .init(api: { currentClient }, features: { [] }, hub: { "h1" }))
        let detail = MarketExtensionModel(market: "official", id: "mail", manager: "work", deps: .init(api: { currentClient }), operations: directOps)
        #expect(detail.manager == "work")
        await detail.load()
        await detail.prepare()
        let agreed = try #require(detail.preview)
        let ok = await detail.confirm(agreed)
        #expect(ok)
        #expect(!hub.sent("POST", "/api/v1/plugins/-/catalog/preview").isEmpty)
        #expect(!hub.sent("POST", "/api/v1/plugins/-/install").isEmpty)

        // Stepped operations reload also scopes to "work".
        let steppedOps = ExtensionOperations(deps: .init(api: { currentClient }, features: { ["extension_operations"] }, hub: { "h1" }))
        let steppedDetail = MarketExtensionModel(market: "official", id: "mail", manager: "work", deps: .init(api: { currentClient }), operations: steppedOps)
        await steppedDetail.loadOperations()
        #expect(!hub.sent("GET", "/api/v1/plugins/-/operations").isEmpty)
        #expect(hub.requests.allSatisfy { $0.headers[APIClient.managerHeader] == "work" })

        // Without an explicit manager, the page falls back to the current assistant as before.
        let beforeCount = hub.requests.count
        let defaultDetail = MarketExtensionModel(market: "official", id: "mail", deps: .init(api: { currentClient }), operations: directOps)
        #expect(defaultDetail.manager == "current-assistant")
        await defaultDetail.load()
        #expect(hub.requests.dropFirst(beforeCount).allSatisfy { $0.headers[APIClient.managerHeader] == "current-assistant" })
    }

    @Test func marketStateChipOperationLookupFollowsPageManagerAndFallsBackToCurrentAssistant() throws {
        let hub = FakeHub()
        let currentClient = hub.client.manager("current-assistant")
        let ops = ExtensionOperations(deps: .init(api: { currentClient }, features: { ["extension_operations"] }, hub: { "h1" }))

        let item = try JSON.decoder.decode(
            ExtensionCatalogItem.self,
            from: Data(#"{"market":"official","id":"mail","name":"Mail","version":"1.0.0"}"#.utf8)
        )
        var currentOp = ExtensionOperation(
            id: "op-current",
            kind: .install,
            extensionID: "mail",
            market: "official",
            state: .failed
        )
        currentOp.manager = "current-assistant"
        var workOp = ExtensionOperation(
            id: "op-work",
            kind: .install,
            extensionID: "mail",
            market: "official",
            state: .running
        )
        workOp.manager = "work"
        let defaultOp = ExtensionOperation(
            id: "op-default",
            kind: .upgrade,
            extensionID: "mail",
            market: "official",
            state: .needsConsent
        )
        ops.received(currentOp)
        ops.received(workOp)
        ops.received(defaultOp)

        // Market list and detail models opened for "work" expose manager == "work" even when current assistant differs.
        let workMarket = ExtensionMarketModel(manager: "work", deps: .init(api: { currentClient }))
        let workDetail = MarketExtensionModel(market: "official", id: "mail", manager: "work", deps: .init(api: { currentClient }), operations: ops)
        #expect(workMarket.manager == "work")
        #expect(workDetail.manager == "work")

        // Chip lookup for a "work" page finds "work"'s running operation instead of "current-assistant"'s failed one.
        let listChipOp = ExtensionMarketText.operation(for: item, manager: workMarket.manager, currentManager: "current-assistant", in: ops)
        let detailChipOp = ExtensionMarketText.operation(for: item, manager: workDetail.manager, currentManager: "current-assistant", in: ops)
        #expect(listChipOp?.id == "op-work" && listChipOp?.state == .running)
        #expect(detailChipOp?.id == "op-work" && detailChipOp?.state == .running)
        #expect(detailChipOp?.id == workDetail.operation?.id)

        // When no page manager is specified, lookup falls back to the current assistant (or default nil) as before.
        let defaultMarket = ExtensionMarketModel(deps: .init(api: { currentClient }))
        #expect(defaultMarket.manager == "current-assistant")
        let fallbackOp = ExtensionMarketText.operation(for: item, manager: nil, currentManager: "current-assistant", in: ops)
        #expect(fallbackOp?.id == "op-current" && fallbackOp?.state == .failed)
        let defaultAssistantOp = ExtensionMarketText.operation(for: item, manager: nil, currentManager: nil, in: ops)
        #expect(defaultAssistantOp?.id == "op-default" && defaultAssistantOp?.state == .needsConsent)

        // A page for an assistant with no operation does not pick up another assistant's operation.
        let otherOp = ExtensionMarketText.operation(for: item, manager: "other", currentManager: "current-assistant", in: ops)
        #expect(otherOp == nil)
    }
}
