import Foundation
import Testing
@testable import Persona
import PersonaWire

/// The subscription windows' pure part (docs/server/usage-windows.md), the same cases as the web's lib/usage-windows.test.ts.
struct UsageWindowsTests {
    let now = Date(timeIntervalSince1970: 1_793_000_000)

    private func win(_ label: String, _ mins: Int, used: Double, left: TimeInterval?, model: String? = nil,
                     protect: Double? = nil) -> UsageWindow {
        UsageWindow(label: label, windowMinutes: mins, usedPercent: used, resetsAt: left.map { now.addingTimeInterval($0) },
                    model: model, protectPercent: protect)
    }

    @Test func decodesTheHubsAnswer() throws {
        let json = """
        {"accounts":[{"id":"claude-1","provider":"claude","name":"work-claude","plan":"Max","sampled_at":"2026-11-05T09:08:06Z",
          "local":true,"machines":["MacBook"],"sources":["Relay"],"problem":"unreachable","stale":true,
          "windows":[{"label":"5h","window_minutes":300,"used_percent":86,"resets_at":"2026-11-05T13:08:06.123456Z"},
                     {"label":"7d","window_minutes":10080,"used_percent":100,"model":"Fable"}]},
         {"id":"codex-1","provider":"codex","name":"Codex Pro","windows":[]}],"checked_at":"2026-11-05T09:08:20Z"}
        """
        struct R: Decodable { var accounts: [UsageAccount] }
        let r = try JSON.decoder.decode(R.self, from: Data(json.utf8))
        let a = r.accounts[0]
        #expect(a.local && a.stale && a.sources == ["Relay"] && a.machines == ["MacBook"] && a.problem == "unreachable")
        #expect(a.sampledAt == JSON.parseDate("2026-11-05T09:08:06Z"))
        #expect(a.windows[0].resetsAt != nil && a.windows[0].windowMinutes == 300)
        #expect(a.windows[1].model == "Fable" && a.windows[1].resetsAt == nil)
        #expect(r.accounts[1].sampledAt == nil && !r.accounts[1].local && r.accounts[1].sources.isEmpty && r.accounts[1].machines.isEmpty)
    }

    @Test func windowLengthFromTheLabel() {
        #expect(UsageWindows.minutes(win("5h", 0, used: 0, left: nil)) == 300)
        #expect(UsageWindows.minutes(win("7d", 0, used: 0, left: nil)) == 10080)
        #expect(UsageWindows.minutes(win("45m", 0, used: 0, left: nil)) == 45)
        #expect(UsageWindows.minutes(win("1w", 0, used: 0, left: nil)) == 10080)
        #expect(UsageWindows.minutes(win("weekly", 10080, used: 0, left: nil)) == 10080)
        #expect(UsageWindows.minutes(win("?", -3, used: 0, left: nil)) == 0)
    }

    @Test func pace() {
        // Half of a 5h window gone: 50% expected.
        let half = UsageWindows.pace(win("5h", 300, used: 50, left: 150 * 60), now: now)
        #expect(half == UsageWindows.Pace(expected: 50, state: .on))
        #expect(UsageWindows.pace(win("5h", 300, used: 56, left: 150 * 60), now: now)?.state == .over)
        #expect(UsageWindows.pace(win("5h", 300, used: 44, left: 150 * 60), now: now)?.state == .under)
        #expect(UsageWindows.pace(win("5h", 300, used: 55, left: 150 * 60), now: now)?.state == .on) // 5 points is within
        // The first 5% is not judged; nor without a reset time, nor a reset farther off than the window.
        #expect(UsageWindows.pace(win("5h", 300, used: 30, left: 290 * 60), now: now) == nil)
        #expect(UsageWindows.pace(win("5h", 300, used: 30, left: nil), now: now) == nil)
        #expect(UsageWindows.pace(win("5h", 300, used: 30, left: 400 * 60), now: now) == nil)
    }

    @Test func noPaceForAnOutOfDateReading() {
        // #12411: a stale account keeps its numbers but says nothing about how fast it is being used now.
        let w = win("5h", 300, used: 80, left: 150 * 60)
        #expect(UsageWindows.pace(w, stale: false, now: now)?.state == .over)
        #expect(UsageWindows.pace(w, stale: true, now: now) == nil)
    }

    @Test func resetLabel() {
        var cal = Calendar(identifier: .gregorian)
        cal.timeZone = TimeZone(identifier: "UTC")!
        cal.locale = Locale(identifier: "en_US_POSIX")
        // now is 2026-10-26 07:33:20 UTC.
        #expect(UsageWindows.resetLabel(now.addingTimeInterval(-1), now: now, calendar: cal) == "即将重置")
        #expect(UsageWindows.resetLabel(now.addingTimeInterval(44 * 60 + 10), now: now, calendar: cal) == "45m 后重置")
        // Typed in steps outside #expect: Xcode 26.0's Swift spends seconds on literal chains that mix * into + (#34374).
        let twoDays: TimeInterval = 2 * 86400, threeHours: TimeInterval = 3 * 3600
        let twoDaysThreeHours: TimeInterval = twoDays + threeHours + 30
        #expect(UsageWindows.resetLabel(now.addingTimeInterval(twoDaysThreeHours), now: now, calendar: cal) == "2d 3h 后重置")
        let today = UsageWindows.resetLabel(now.addingTimeInterval(3 * 3600), now: now, calendar: cal)
        #expect(today.hasSuffix(" 重置") && !today.contains("后") && today.contains("10:33"))
        #expect(UsageWindows.resetLabel(nil, now: now, calendar: cal) == "")
    }

    @Test func sampleAge() {
        #expect(UsageWindows.sampleAge(now.addingTimeInterval(-12), now: now) == "12 秒前")
        #expect(UsageWindows.sampleAge(now.addingTimeInterval(-190), now: now) == "3 分钟前")
        #expect(UsageWindows.sampleAge(now.addingTimeInterval(-3 * 3600 - 5), now: now) == "3 小时前")
        #expect(UsageWindows.sampleAge(now.addingTimeInterval(-2 * 86400), now: now) == "2 天前")
        #expect(UsageWindows.sampleAge(nil, now: now) == "")
        let stale = UsageAccount(id: "a", provider: "codex", name: "A", windows: [], sampledAt: now.addingTimeInterval(-7200), stale: true)
        #expect(UsageWindows.ageLabel(stale, now: now) == "已过期 · 2 小时前")
    }

    @Test func liveDropsOldSamplesAndResetWindows() {
        let fresh = UsageAccount(id: "a", provider: "codex", name: "A",
                                 windows: [win("5h", 300, used: 10, left: -60), win("7d", 10080, used: 20, left: 3600)], sampledAt: now)
        let allReset = UsageAccount(id: "b", provider: "codex", name: "B", windows: [win("5h", 300, used: 10, left: -1)], sampledAt: now)
        let old = UsageAccount(id: "c", provider: "codex", name: "C", windows: [win("7d", 10080, used: 1, left: 3600)],
                               sampledAt: now.addingTimeInterval(-4 * 86400))
        let live = UsageWindows.live([fresh, allReset, old], now: now)
        #expect(live.map(\.id) == ["a"])
        #expect(live[0].windows.map(\.label) == ["7d"])
    }

    /// Kept numbers age by `stale_at` (#1905): a group whose refresh fails keeps its last answer, and an account the hub
    /// called fresh then fades and reads "Outdated" once its time has passed; the bars put it last.
    @Test func liveJudgesStaleByStaleAt() throws {
        let json = """
        {"accounts":[{"id":"k","provider":"codex","name":"kept","sampled_at":"2026-11-05T09:00:00Z","stale_at":"2026-11-05T09:30:00Z",
          "windows":[{"label":"7d","window_minutes":10080,"used_percent":80}]}]}
        """
        struct R: Decodable { var accounts: [UsageAccount] }
        let kept = try #require(try JSON.decoder.decode(R.self, from: Data(json.utf8)).accounts.first)
        let staleAt = try #require(kept.staleAt)
        #expect(!kept.stale && staleAt == JSON.parseDate("2026-11-05T09:30:00Z"))
        #expect(UsageWindows.live([kept], now: staleAt.addingTimeInterval(-1)).first?.stale == false)
        let later = staleAt.addingTimeInterval(3600)
        let aged = try #require(UsageWindows.live([kept], now: later).first)
        #expect(aged.stale && UsageWindows.ageLabel(aged, now: later).hasPrefix("已过期"))
        let other = UsageAccount(id: "o", provider: "claude", name: "other",
                                 windows: [UsageWindow(label: "7d", windowMinutes: 10080, usedPercent: 10, resetsAt: later.addingTimeInterval(3600), model: nil)], sampledAt: later)
        #expect(UsageWindows.top(UsageWindows.live([kept, other], now: later)).map(\.id) == ["o", "k"], "stale ones last")
        var older = kept // an older hub sends no stale_at: its own mark stands
        older.staleAt = nil
        #expect(UsageWindows.live([older], now: later).first?.stale == false)
    }

    @Test func fullestAndTop() {
        let scoped = UsageAccount(id: "s", provider: "claude", name: "S",
                                  windows: [win("5h", 300, used: 30, left: 60), win("7d", 10080, used: 100, left: 60, model: "Fable")], sampledAt: now)
        #expect(UsageWindows.fullest(scoped) == 30) // a model running out is not the account running out
        let onlyModel = UsageAccount(id: "m", provider: "claude", name: "M", windows: [win("7d", 10080, used: 70, left: 60, model: "X")], sampledAt: now)
        #expect(UsageWindows.fullest(onlyModel) == 70)
        let high = UsageAccount(id: "h", provider: "codex", name: "H", windows: [win("5h", 300, used: 90, left: 60)], sampledAt: now)
        let staleFull = UsageAccount(id: "z", provider: "codex", name: "Z", windows: [win("5h", 300, used: 99, left: 60)], sampledAt: now, stale: true)
        #expect(UsageWindows.top([scoped, staleFull, onlyModel, high]).map(\.id) == ["h", "m"])
        #expect(UsageWindows.top([staleFull, scoped], n: 5).map(\.id) == ["s", "z"])
    }

    @Test func topChoosesTheLeastProtectionRelativeHeadroom() {
        let five = UsageAccount(id: "five", provider: "claude", name: "Five",
                                windows: [win("5h", 300, used: 70, left: 60, protect: 75)], sampledAt: now)
        let sixteen = UsageAccount(id: "sixteen", provider: "codex", name: "Sixteen",
                                   windows: [win("5h", 300, used: 84, left: 60, protect: 100)], sampledAt: now)
        let fifteen = UsageAccount(id: "fifteen", provider: "claude", name: "Fifteen",
                                   windows: [win("5h", 300, used: 85, left: 60, protect: 100)], sampledAt: now)
        #expect([five, sixteen, fifteen].map { UsageWindows.headroom($0) } == [5, 16, 15])
        #expect(UsageWindows.top([sixteen, five, fifteen]).map(\.id) == ["five", "fifteen"])
        #expect(UsageWindows.top([sixteen, five, fifteen], n: 3).map(\.id) == ["five", "fifteen", "sixteen"])
    }

    @Test func modelOnlyPoolsUseTheLeastConstrainedPoolLikeWeb() {
        let exhausted = win("5h", 300, used: 100, left: 60, model: "Fable", protect: 100)
        let healthy = win("5h", 300, used: 30, left: 60, model: "Opus", protect: 100)
        let split = UsageAccount(id: "split", provider: "claude", name: "Split",
                                 windows: [exhausted, healthy], sampledAt: now)
        #expect(UsageWindows.headroom(exhausted) == 0)
        #expect(UsageWindows.headroom(healthy) == 70)
        #expect(UsageWindows.headroom(split) == 70, "the healthy model pool must win, as web tightestRemaining does")
        #expect(!UsageWindows.needsAttention(split))
        let tight = UsageAccount(id: "tight", provider: "codex", name: "Tight",
                                 windows: [win("5h", 300, used: 85, left: 60)], sampledAt: now)
        #expect(UsageWindows.top([split, tight]).map(\.id) == ["tight", "split"])

        let tiedNames = UsageAccount(id: "tied", provider: "claude", name: "Tied",
                                     windows: [exhausted, { var w = healthy; w.model = "  OPUS  "; return w }()], sampledAt: now)
        #expect(UsageWindows.headroom(tiedNames) == 70, "model names are grouped after trimming and lowercasing")

        let protectedPlan = UsageAccount(
            id: "plan", provider: "claude", name: "Plan",
            windows: [win("5h", 300, used: 70, left: 60, protect: 75), exhausted], sampledAt: now)
        #expect(UsageWindows.headroom(protectedPlan) == 5, "a plan window takes precedence over model-only pools")
        #expect(UsageWindows.headroom(UsageAccount(id: "empty", provider: "codex", name: "Empty", windows: [], sampledAt: now)) == 100)
    }

    @Test func sidebarAttentionUsesTheExistingHeadroomBand() {
        let calm = UsageAccount(id: "calm", provider: "codex", name: "Calm", windows: [win("5h", 300, used: 60, left: 60)], sampledAt: now)
        let near = UsageAccount(id: "near", provider: "claude", name: "Near", windows: [win("5h", 300, used: 81, left: 60)], sampledAt: now)
        let degraded = UsageAccount(id: "degraded", provider: "claude", name: "Degraded",
                                    windows: [win("5h", 300, used: 10, left: 60)], sampledAt: now, problem: "unreachable")
        let protected = UsageAccount(id: "protected", provider: "claude", name: "Protected",
                                     windows: [win("7d", 10080, used: 70, left: 60, protect: 80)], sampledAt: now)
        let scoped = UsageAccount(id: "scoped", provider: "claude", name: "Scoped",
                                  windows: [win("5h", 300, used: 30, left: 60), win("7d", 10080, used: 100, left: 60, model: "Fable")], sampledAt: now)
        #expect(UsageWindows.headroom(near.windows[0]) == 19)
        #expect(!UsageWindows.needsAttention(calm))
        #expect(UsageWindows.needsAttention(near))
        #expect(UsageWindows.needsAttention(degraded), "a degraded source wins over calm-looking saved numbers, as on web")
        #expect(UsageWindows.needsAttention(protected), "the protection line is the relevant limit")
        #expect(!UsageWindows.needsAttention(scoped), "a model allowance alone does not make the plan account tight")
    }

    @Test func compactToneUsesProtectionRelativeHeadroom() {
        let protectedTight = UsageAccount(
            id: "protected-tight", provider: "codex", name: "Protected",
            windows: [win("5h", 300, used: 55, left: 60, protect: 60)], sampledAt: now)
        let protectedPaused = UsageAccount(
            id: "protected-paused", provider: "codex", name: "Paused",
            windows: [win("5h", 300, used: 55, left: 60, protect: 55)], sampledAt: now)
        let calm = UsageAccount(
            id: "calm", provider: "codex", name: "Calm",
            windows: [win("5h", 300, used: 30, left: 60)], sampledAt: now)
        let warned = UsageAccount(
            id: "warned", provider: "codex", name: "Warned",
            windows: [win("5h", 300, used: 80, left: 60)], sampledAt: now)

        #expect(UsageWindows.tone(protectedTight) == .caution)
        #expect(UsageWindows.tone(protectedPaused) == .danger)
        #expect(UsageWindows.tone(calm) == .calm)
        #expect(UsageWindows.tone(warned) == .caution)
    }

    @Test func sourcesPlanAndProblem() {
        var a = UsageAccount(id: "a", provider: "codex", name: "Codex Pro", plan: "pro", windows: [], sampledAt: now, local: true, sources: ["Relay"])
        #expect(UsageWindows.sourceNames(a) == ["电脑", "Relay"]) // an older hub: no names, never "this device" (#1907)
        a.machines = ["MacBook", "Studio"]
        #expect(UsageWindows.sourceNames(a) == ["MacBook", "Studio", "Relay"])
        #expect(UsageWindows.planNote(a) == "") // the name says it
        a.name = "team-seat-2"
        #expect(UsageWindows.planNote(a) == "pro")
        #expect(UsageWindows.problemText(a) == "")
        a.problem = "unreachable"
        #expect(UsageWindows.problemText(a).contains("上次"))
        a.problem = "rejected" // the key was turned away: says where to fix it, not that the network is down (#1902)
        #expect(UsageWindows.problemText(a).contains("用量来源") && !UsageWindows.problemText(a).contains("暂时读不到"))
        a.problem = "failed"
        #expect(UsageWindows.problemText(a) == "读网关出错，显示的是上次的数字")
        a.problem = "something-newer"
        #expect(UsageWindows.problemText(a) == "")
        #expect(UsageWindows.isWarn(80) && !UsageWindows.isWarn(79.9))
        #expect(UsageWindows.percentText(85.6) == "86%")
        #expect(UsageWindows.fraction(140) == 1 && UsageWindows.fraction(-3) == 0)
    }

    // MARK: - Per-account `use` status (#34632)

    private func useAccount(_ useJSON: String? = nil) -> UsageAccount {
        let useField = useJSON.map { ",\"use\":\($0)" } ?? ""
        let json = """
        {"accounts":[{"id":"agy-1","provider":"agy","name":"Antigravity","windows":[]\(useField)}]}
        """
        struct R: Decodable { var accounts: [UsageAccount] }
        // Decode loudly: a malformed fixture must fail the test, not silently fall back to a default account.
        return try! JSON.decoder.decode(R.self, from: Data(json.utf8)).accounts[0]
    }

    @Test func accountUseDecodesFullFields() throws {
        let a = useAccount(#"{"state":"active","active_on":["Desk","Laptop"],"cooling_until":"2026-12-18T10:00:00Z"}"#)
        let use = try #require(a.use)
        #expect(use.state == .active)
        #expect(use.activeOn == ["Desk", "Laptop"])
        let expected = try #require(ISO8601DateFormatter().date(from: "2026-12-18T10:00:00Z"))
        #expect(use.coolingUntil == expected)
    }

    @Test func accountUseStateEncodesAndDecodesAllCases() throws {
        let cases: [(raw: String, state: UsageAccountUse.State)] = [
            ("active", .active),
            ("cooling", .cooling),
            ("standby", .standby),
            ("future_state", .unknown("future_state")),
        ]
        for (raw, state) in cases {
            let decoded = try JSON.decoder.decode(UsageAccountUse.State.self, from: Data(#""\#(raw)""#.utf8))
            #expect(decoded == state)
            // Encoding restores the exact wire string, including an unknown value.
            let encoded = try JSON.encoder.encode(decoded)
            #expect(String(data: encoded, encoding: .utf8) == #""\#(raw)""#)
        }
        // A whole `use` decodes the unknown state into the explicit case with its raw value.
        let unknown = useAccount(#"{"state":"future_state","active_on":["Desk"]}"#)
        #expect(try #require(unknown.use).state == .unknown("future_state"))
        #expect(unknown.use?.activeOn == ["Desk"])
    }

    @Test func accountUseIsAbsentForAnOldHub() {
        let a = useAccount(nil)
        #expect(a.use == nil)
        // The rest of the row still decodes as before.
        #expect(a.id == "agy-1" && a.provider == "agy" && a.windows.isEmpty)
    }

    @Test func accountUseToleratesUnknownStateAndMalformedPayload() throws {
        // A state this build does not know decodes to the explicit unknown case, never a decode failure.
        let unknown = useAccount(#"{"state":"future_state","active_on":["Desk"]}"#)
        #expect(unknown.use?.state == .unknown("future_state"))
        // A malformed `use` object degrades to safe empty fields; the whole account still decodes and draws no line.
        let malformed = useAccount(#"{"state":42,"active_on":"nope"}"#)
        #expect(malformed.use?.state == .unknown(""))
        #expect(malformed.use?.activeOn == [])
        #expect(UsageWindows.accountUseLine(malformed.use, accountsWithUse: 2, now: now) == nil)
        #expect(malformed.id == "agy-1")
        // A structurally wrong `use` value is ignored wholesale without failing the account.
        let raw = """
        {"accounts":[{"id":"x","provider":"agy","name":"X","windows":[],"use":42}]}
        """
        struct R: Decodable { var accounts: [UsageAccount] }
        let wrongType = try JSON.decoder.decode(R.self, from: Data(raw.utf8)).accounts[0]
        #expect(wrongType.use == nil && wrongType.id == "x")
        // Missing fields inside a valid `use` decode to safe empty values.
        let bare = useAccount(#"{"state":"standby"}"#)
        #expect(bare.use?.state == .standby)
        #expect(bare.use?.activeOn == [])
        #expect(bare.use?.coolingUntil == nil)
    }

    @Test func activeUseNamesTheMachinesSingleAndMultiple() throws {
        var cal = Calendar(identifier: .gregorian)
        cal.timeZone = TimeZone(identifier: "UTC")!
        cal.locale = Locale(identifier: "en_US_POSIX")
        // `now` is 2026-10-26 07:33:20 UTC, so 40 minutes later is 08:13:20.
        let resetWire = "2026-10-26T08:13:20Z"
        let resetAt = try #require(JSON.parseDate(resetWire))
        let reset = UsageWindows.resetLabel(resetAt, now: now, calendar: cal)

        let one = useAccount(#"{"state":"active","active_on":["Desk"]}"#)
        let single = try #require(UsageWindows.accountUseLine(one.use, accountsWithUse: 1, now: now, calendar: cal))
        #expect(single.tone == .active)
        #expect(single.text.contains("Desk"))
        #expect(!single.text.contains(reset))

        let two = useAccount(#"{"state":"active","active_on":[" Desk ","Laptop"]}"#)
        let multi = try #require(UsageWindows.accountUseLine(two.use, accountsWithUse: 2, now: now, calendar: cal))
        #expect(multi.tone == .active)
        #expect(multi.text.contains("Desk") && multi.text.contains("Laptop"))
        #expect(multi.text.contains(", "))

        // A used-up quota reported on an active account appends the same reset wording.
        let activeCooling = useAccount("""
        {"state":"active","active_on":["Desk"],"cooling_until":"\(resetWire)"}
        """)
        let cooled = try #require(UsageWindows.accountUseLine(activeCooling.use, accountsWithUse: 1, now: now, calendar: cal))
        #expect(cooled.tone == .active && cooled.text.contains("Desk") && cooled.text.contains(reset))

        // Active without any machine name says nothing rather than an empty line.
        let noMachine = useAccount(#"{"state":"active","active_on":[]}"#)
        #expect(UsageWindows.accountUseLine(noMachine.use, accountsWithUse: 2, now: now, calendar: cal) == nil)
        let blankMachine = useAccount(#"{"state":"active","active_on":["  "]}"#)
        #expect(UsageWindows.accountUseLine(blankMachine.use, accountsWithUse: 2, now: now, calendar: cal) == nil)
    }

    @Test func coolingUseCarriesTheEarliestRecoveryTime() throws {
        var cal = Calendar(identifier: .gregorian)
        cal.timeZone = TimeZone(identifier: "UTC")!
        cal.locale = Locale(identifier: "en_US_POSIX")
        let resetWire = "2026-10-26T08:13:20Z"
        let resetAt = try #require(JSON.parseDate(resetWire))
        let reset = UsageWindows.resetLabel(resetAt, now: now, calendar: cal)

        let cooling = useAccount("""
        {"state":"cooling","cooling_until":"\(resetWire)"}
        """)
        let line = try #require(UsageWindows.accountUseLine(cooling.use, accountsWithUse: 2, now: now, calendar: cal))
        #expect(line.tone == .cooling)
        #expect(line.text.contains(reset))
        #expect(line.text.contains("40"))

        // Cooling without a parseable recovery time is hidden, as on the web/Android.
        let noReset = useAccount(#"{"state":"cooling"}"#)
        #expect(UsageWindows.accountUseLine(noReset.use, accountsWithUse: 2, now: now, calendar: cal) == nil)
        let badDate = useAccount(#"{"state":"cooling","cooling_until":"not-a-date"}"#)
        #expect(UsageWindows.accountUseLine(badDate.use, accountsWithUse: 2, now: now, calendar: cal) == nil)
    }

    @Test func standbyUseIsHiddenForOneAccountAndShownForSeveral() throws {
        let standby = useAccount(#"{"state":"standby"}"#)
        #expect(UsageWindows.accountUseLine(standby.use, accountsWithUse: 1, now: now) == nil)
        let shown = try #require(UsageWindows.accountUseLine(standby.use, accountsWithUse: 2, now: now))
        #expect(shown.tone == .standby && !shown.text.isEmpty)
    }

    @Test func unknownAndMissingUseRenderNothing() {
        #expect(UsageWindows.accountUseLine(nil, accountsWithUse: 3, now: now) == nil)
        let unknown = useAccount(#"{"state":"future_state"}"#)
        #expect(unknown.use?.state == .unknown("future_state"))
        #expect(UsageWindows.accountUseLine(unknown.use, accountsWithUse: 3, now: now) == nil)
    }

    @Test(arguments: ["en", "zh-Hans", "ja"])
    func accountUseCopyShipsInAllThreeLanguages(_ language: String) throws {
        func text(_ value: String.LocalizationValue) -> String {
            var resource = LocalizedStringResource(value)
            resource.locale = Locale(identifier: language)
            return String(localized: resource)
        }
        // Interpolate ordinary Swift strings exactly as the helper does; the reset phrase is an argument.
        let machines = "Desk, Laptop"
        let desk = "Desk"
        let reset = "45m"
        let active = text("In use on \(machines)")
        let activeCooling = text("In use on \(desk) · quota used up · \(reset)")
        let cooling = text("Quota used up · \(reset)")
        let standby = text("Standby")

        switch language {
        case "en":
            #expect(active == "In use on Desk, Laptop")
            #expect(activeCooling == "In use on Desk · quota used up · 45m")
            #expect(cooling == "Quota used up · 45m")
            #expect(standby == "Standby")
        case "zh-Hans":
            #expect(active == "正在 Desk, Laptop 上使用")
            #expect(activeCooling == "正在 Desk 上使用 · 额度已用完 · 45m")
            #expect(cooling == "额度已用完 · 45m")
            #expect(standby == "待命")
        default:
            #expect(active == "Desk, Laptop で使用中")
            #expect(activeCooling == "Desk で使用中 · 上限に到達 · 45m")
            #expect(cooling == "上限に到達 · 45m")
            #expect(standby == "待機中")
        }
    }
}
