import Foundation
import PersonaWire
import SwiftUI
import Testing
@testable import Persona

@MainActor @Suite(.serialized) struct PhoneChatsTests {
    private func session(_ id: String, manager: String = "assistant", archived: Bool = false) throws -> Session {
        let source = #"{"machine_id":"box","session_id":"\#(id)","title":"\#(id)","manager":"\#(manager)","status":"idle","assistant":true,"archived":\#(archived)}"#
        return try JSON.decoder.decode(Session.self, from: Data(source.utf8))
    }

    private func withPhone(_ body: (AppModel, UserDefaults) throws -> Void) throws {
        let name = "test-phone-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: name))
        defer { defaults.removePersistentDomain(forName: name) }
        let folder = FileManager.default.temporaryDirectory.appending(path: name)
        let registry = HubRegistry(hubs: [PairedHub(id: "first", config: ServerConfig(url: URL(string: "https://example.com")!, token: "sample"))])
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(registry) }, hubSelectionDefaults: defaults,
                             homeDefaults: defaults)
        var state = APIClient.AssistantState(machineID: "box", launcher: "sample", cwd: "/example", conversations: [])
        state.main = "main"
        let managerData = #"{"default":"assistant","managers":[{"id":"assistant","name":"One","online":true,"default":true},{"id":"second","name":"Two","online":true}]}"#
        model.managerRosters[""] = ManagerRoster(try JSON.decoder.decode(APIClient.ManagerList.self, from: Data(managerData.utf8)))
        model.assistantSettingsSaved(state)
        model.applySessions([MachineRef(group: "", id: "box"): [try session("main"), try session("ordinary"),
                                                                try session("another", manager: "second")]])
        let scope = try #require(model.phoneChatScope)
        model.phoneChats.setEnabled(true)
        model.phoneChats.resume(scope, in: model)
        try body(model, defaults)
    }

    @Test func inheritedOrderAllowsFourAndPreservesUnavailableSlots() {
        let original = ["inbox", "absent", "kb", "routines", "future"]
        var list = PhoneBarOrder(original, available: ["inbox", "kb", "agents", "routines", "home"], messages: false)
        #expect(list.visible == ["inbox", "kb", "routines"])
        #expect({ list.place("agents", at: 1) }())
        #expect(list.all == ["inbox", "absent", "agents", "kb", "future", "routines"])
        #expect(!{ list.place("home", at: 1) }())
        #expect(!{ list.place("absent", at: 1) }())
        #expect({ list.place("routines", at: 0) }())
        #expect(list.visible == ["routines", "inbox", "agents", "kb"])
        #expect({ list.place("agents", at: nil) }())
        #expect(list.visible == ["routines", "inbox", "kb"])
        #expect(list.all.filter { !list.available.contains($0) } == ["absent", "future"])
        #expect(PhoneBarOrder([], available: list.available, messages: false).visible.isEmpty)
    }

    @Test func fixedEndsAndMessagesRespectTheSeparatePlacement() {
        var bar = PhoneBarOrder(["assistant", "more", "inbox", "inbox", "kb", "routines", "home"],
                                available: ["messages", "inbox", "agents", "kb", "routines", "home"], messages: true)
        #expect(bar.visible == ["messages", "inbox", "kb", "routines"])
        #expect(!{ bar.place("messages", at: nil) }())
        #expect(!{ bar.place("more", at: 0) }())
        #expect(!{ bar.place("assistant", at: nil) }())
        #expect({ bar.place("kb", at: nil) }())
        #expect(bar.visible == ["messages", "inbox", "routines", "home"])
        let withoutMessages = PhoneBarOrder(bar.all, available: bar.available.subtracting(["messages"]), messages: false)
        #expect(withoutMessages.visible == ["inbox", "routines", "home"])
    }

    @Test func gridAndStripHaveDistinctDropRegions() {
        for width: CGFloat in [320, 375, 402, 440] {
            let strip = CGRect(x: 0, y: 580, width: width, height: 54)
            func slot(_ x: CGFloat, y: CGFloat = 600, rtl: Bool = false) -> Int? {
                PhoneBarOrder.slot(at: .init(x: x, y: y), strip: strip, others: 3, rtl: rtl)
            }
            #expect(slot(0) == 0 && slot(width) == 3)
            #expect(slot(width, rtl: true) == 0 && slot(0, rtl: true) == 3)
            #expect(slot(width / 2, y: 340) == nil)
            #expect(slot(width / 2, y: strip.minY - 8) != nil)
        }
    }

    @Test func historyDoesNotPromoteAPinToAnotherKindOfChat() throws {
        let rows = try [session("main"), session("b"), session("a"), session("c"), session("closed", archived: true), session("background")]
        let list = AssistantSidebarGroups.history(rows, main: rows[0].key, pins: ["main", "a", "a", "closed"],
                                                  background: "background", order: ["c", "a", "b"], tasks: .none, includeTasks: false)
        #expect(list.pinned.map(\.sessionID) == ["a"])
        #expect(list.recent.map(\.sessionID) == ["c", "b"])
        #expect(AssistantSidebarSearch.filter(list.pinned + list.recent, "B").map(\.sessionID) == ["b"])
    }

    @Test func mainFirstThenSelectionAndDraftSurviveReturnAndAnIncompleteList() throws {
        try withPhone { model, defaults in
            let scope = try #require(model.phoneChatScope)
            let other = try session("ordinary").key
            #expect(model.assistantCurrent == model.assistantMain)
            #expect(model.assistantMain?.sessionID == "main")
            model.openAssistantConversation(other)
            model.setDraft("Not sent", for: other)
            #expect(defaults.string(forKey: scope.choiceKey) == other.path)
            model.phoneChats.setEnabled(false)
            model.applySessions([other.machineRef: []], complete: false)
            model.phoneChats.setEnabled(true)
            model.phoneChats.resume(scope, in: model)
            #expect(model.assistantCurrent == other)
            #expect(model.drafts[other] == "Not sent")
            model.openAssistantConversation(try #require(model.assistantMain))
            model.phoneChats.fallBack(from: other, in: model)
            #expect(model.assistantCurrent == model.assistantMain)
            #expect(defaults.object(forKey: scope.choiceKey) == nil)
        }
    }

    @Test func newChatAndTargetedOpensBeatStaleRestoration() throws {
        try withPhone { model, defaults in
            let scope = try #require(model.phoneChatScope)
            let other = try session("ordinary").key
            model.openAssistantConversation(other)
            model.phoneChats.setEnabled(false)
            model.phoneChats.setEnabled(true)
            model.phoneChats.resume(scope, in: model)
            model.openAssistantConversation(other)
            model.phoneChats.fallBack(from: other, in: model)
            #expect(model.assistantCurrent == other, "even reopening the same row cancels the older lookup")
            model.openAssistantConversation(try session("another").key, manager: "second")
            #expect(model.assistantCurrent?.sessionID == "another")
            #expect(defaults.string(forKey: scope.choiceKey) == other.path)
            model.noteNewAssistantChat()
            model.assistantCurrent = nil
            model.selectAssistantMain(after: model.assistantNewChat)
            #expect(model.assistantCurrent == nil)
            #expect(defaults.string(forKey: scope.choiceKey) == "")
        }
    }

    @Test func archivedRestoreFallsBackAndOtherAccountsCannotReadTheChoice() throws {
        try withPhone { model, defaults in
            let scope = try #require(model.phoneChatScope)
            let chat = try session("ordinary")
            model.openAssistantConversation(chat.key)
            model.phoneChats.saveBar(["agents"], for: scope)
            let second = PhoneChatResume.Scope(group: "", account: scope.account, assistant: "second")
            let replaced = PhoneChatResume.Scope(group: "", account: "replacement", assistant: scope.assistant)
            for new in [second, replaced] {
                #expect(defaults.object(forKey: new.choiceKey) == nil)
                model.phoneChats.resume(new, in: model)
                #expect(model.assistantCurrent != chat.key)
                #expect(model.phoneChats.bar == nil)
                model.phoneChats.saveBar(["kb"], for: scope)
                #expect(model.phoneChats.bar == nil)
            }
            model.phoneChats.resume(scope, in: model)
            #expect(model.assistantCurrent == chat.key && model.phoneChats.bar == ["agents"])
            model.applySessions([chat.key.machineRef: [try session("ordinary", archived: true)]])
            #expect(model.assistantCurrent == model.assistantMain)
            #expect(defaults.object(forKey: scope.choiceKey) == nil)
        }
    }

    @Test func switchingOffRestoresTheSavedPlaceWithoutRewritingIt() throws {
        try withPhone { model, defaults in
            let scope = try #require(model.phoneChatScope)
            let original = try session("ordinary").key
            defaults.set("sidebar", forKey: "app.navigation")
            defaults.set(["kb", "other-device"], forKey: "shell.tabs.pins")
            defaults.set(AppTab.chats.rawValue, forKey: "app.tab")
            defaults.set(original.path, forKey: "assistant.current")
            model.phoneChats.saveBar(["agents"], for: scope)
            model.setPhoneChats(false)
            #expect(!model.usesPhoneChats)
            #expect(model.selectedTab == .chats)
            #expect(model.assistantCurrent == original)
            model.setPhoneChats(true)
            #expect(model.selectedTab == .assistant)
            #expect(model.assistantCurrent == model.assistantMain)
            #expect(model.phoneChats.bar == ["agents"])
            #expect(defaults.string(forKey: "app.navigation") == "sidebar")
            #expect(defaults.stringArray(forKey: "shell.tabs.pins") == ["kb", "other-device"])
            #expect(defaults.string(forKey: "app.tab") == AppTab.chats.rawValue)
            #expect(defaults.string(forKey: "assistant.current") == original.path)
        }
    }

    @Test func visitingAgentsInTheTrialDoesNotConsumeOrReplaceTheRegularRestoreMarker() throws {
        try withPhone { model, _ in
            let original = AppModel.rememberedChat
            defer { AppModel.rememberedChat = original }
            let prior = SessionKey(machineID: "box", sessionID: "prior")
            let other = SessionKey(machineID: "box", sessionID: "another-agent")
            AppModel.rememberedChat = prior.path
            model.selectHomeTab(.chats)
            #expect(model.agentVisit == nil && model.openChat == nil)
            #expect(AppModel.rememberedChat == prior.path)
            model.open(other)
            #expect(model.openChat == other)
            model.rememberAgentVisit(other)
            #expect(AppModel.rememberedChat == prior.path)
            model.setPhoneChats(false)
            #expect(model.agentVisit == prior.path)
        }
    }

    @Test func replacingAPairingInTheSameGroupCannotInheritDraftsOrOverrideADirectOpen() async throws {
        let suite = "test-chat-owner-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appending(path: suite)
        let config = ServerConfig(url: URL(string: "https://example.com")!, token: "sample")
        let first = HubRegistry(hubs: [PairedHub(id: "first", config: config)])
        let second = HubRegistry(hubs: [PairedHub(id: "second", config: config)])
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(first) }, hubSelectionDefaults: defaults,
                             homeDefaults: defaults)
        let row = try session("ordinary")
        let main = try session("main")
        model.applySessions([main.machineRef: [main, row]])
        model.setPhoneChats(true)
        let original = try #require(model.phoneChatScope)
        model.setDraft("Original", for: main.key)
        model.setDraft("Keep", for: row.key)
        model.openAssistantConversation(row.key)
        model.registry = second
        model.buildLinks()
        let replacement = try #require(model.phoneChatScope)
        #expect(replacement != original)
        #expect(model.drafts[main.key] == nil && model.draftState(row.key).text.isEmpty)
        model.openAssistantConversation(row.key)
        model.phoneChats.resume(replacement, in: model)
        #expect(model.assistantCurrent == row.key && defaults.string(forKey: replacement.choiceKey) == row.key.path)
        model.setDraft("Second", for: main.key)
        await model.phoneChats.replacement?.value
        model.registry = first
        model.buildLinks()
        model.setDraft("New", for: row.key)
        model.setDraft("", for: row.key)
        await model.phoneChats.replacement?.value
        #expect(model.drafts[main.key] == "Original" && model.drafts[row.key] == nil)
        model.registry = second
        model.buildLinks()
        await model.phoneChats.replacement?.value
        #expect(model.drafts[main.key] == "Second")
    }

    @Test func anOpenBeforeTheFirstRefreshBindsTheNewOwner() throws {
        try withPhone { model, defaults in
            let prior = try #require(model.phoneChatScope)
            model.registry.hubs[0].id = "next"
            let next = try #require(model.phoneChatScope)
            let ordinary = try session("ordinary").key
            model.openAssistantConversation(ordinary)
            model.phoneChats.resume(next, in: model)
            #expect(model.assistantCurrent == ordinary)
            #expect(defaults.object(forKey: prior.choiceKey) == nil)
            #expect(defaults.string(forKey: next.choiceKey) == ordinary.path)
        }
    }

    @Test func anExplicitOpenWaitsForItsRowAndNeverStealsAnotherAssistantsPlace() throws {
        try withPhone { model, defaults in
            let scope = try #require(model.phoneChatScope)
            let late = try session("late")
            let other = try session("other", manager: "second")
            model.openAssistantConversation(late.key)
            #expect(defaults.object(forKey: scope.choiceKey) == nil)
            model.applySessions([late.machineRef: [late]], complete: false)
            #expect(defaults.string(forKey: scope.choiceKey) == late.key.path)
            model.openAssistantConversation(other.key, manager: "second")
            model.applySessions([other.machineRef: [other, late]], complete: false)
            #expect(model.assistantCurrent == other.key)
            #expect(defaults.string(forKey: scope.choiceKey) == late.key.path)
        }
    }

    @Test func aHistoryOnlyAnswerEndsRestorationButNotAnExplicitOpen() throws {
        try withPhone { model, defaults in
            let scope = try #require(model.phoneChatScope)
            var row = try session("history")
            row.unlisted = true
            defaults.set(row.key.path, forKey: scope.choiceKey)
            model.phoneChats.setEnabled(false)
            model.setPhoneChats(true)
            #expect(model.assistantCurrent == row.key)
            model.holdHistory(row)
            #expect(model.assistantCurrent == model.assistantMain)
            #expect(defaults.object(forKey: scope.choiceKey) == nil)
            model.openAssistantConversation(row.key)
            model.holdHistory(row)
            #expect(model.assistantCurrent == row.key)
        }
    }

    @Test func lateStarterReadCannotReplaceTypingErasureOrASentDraft() {
        let draft = StarterDraft()
        var edits: [String] = []
        draft.didEdit = { edits.append($0) }
        draft.restore("Saved", for: 0)
        #expect(draft.text == "Saved" && edits.isEmpty)
        draft.text = "Typing"
        draft.restore("Earlier", for: 0)
        #expect(draft.text == "Typing")
        draft.text = ""
        draft.restore("Earlier", for: 0)
        #expect(draft.text.isEmpty && edits == ["Typing", ""])
        let sent = StarterDraft()
        sent.sent()
        sent.restore("Earlier", for: 0)
        #expect(sent.text.isEmpty)
    }

    @Test func barEditsAreLocalAndTransactionalIncludingAnEmptySearch() throws {
        try withPhone { model, defaults in
            let bar = PhoneBarEditor()
            let scope = try #require(model.phoneChatScope)
            model.phoneChats.saveBar([], for: scope)
            bar.follow(model)
            defer { bar.stop() }
            let agent = try #require(bar.main.first { $0.id == "agents" })
            let legacy = defaults.stringArray(forKey: "shell.tabs.pins")
            bar.query = "no such destination"
            #expect(bar.main.isEmpty)
            bar.edit()
            #expect(bar.query.isEmpty && !bar.main.isEmpty)
            bar.choose(agent)
            #expect(bar.tabs.map(\.id) == ["assistant", "agents", "more"])
            bar.cancel()
            #expect(bar.tabs.map(\.id) == ["assistant", "more"])
            bar.edit()
            bar.choose(agent)
            bar.confirm(in: model)
            #expect(model.phoneChats.bar == ["agents"])
            #expect(defaults.stringArray(forKey: "shell.tabs.pins") == legacy)
            bar.edit()
            bar.place(agent, at: nil)
            bar.stop()
            #expect(!bar.editing && bar.tabs.map(\.id) == ["assistant", "agents", "more"])
        }
    }
}
