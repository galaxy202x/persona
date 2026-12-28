import Foundation
import PersonaWire
import SwiftUI
import Testing
@testable import Persona

@Suite("Duo Wave 3 Inbox & Knowledge Parity")
struct DuoWave3Tests {
    private static func makeInboxItem(
        id: String,
        source: String,
        title: String,
        wherePlace: String? = nil,
        sender: String? = nil,
        chatID: String? = nil,
        updatedAt: Date
    ) throws -> InboxItem {
        var obj: [String: Any] = [
            "id": id,
            "source": source,
            "kind": source == "mail" ? "mail" : "group",
            "account": "acct1",
            "account_name": "Primary",
            "title": title,
            "preview": "preview",
            "count": 1,
            "updated_at": ISO8601DateFormatter().string(from: updatedAt),
        ]
        if let wherePlace { obj["where"] = wherePlace }
        if let sender { obj["sender"] = sender }
        if let chatID {
            obj["lark"] = ["feed_id": chatID, "is_group": true]
        }
        let data = try JSONSerialization.data(withJSONObject: obj)
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        return try decoder.decode(InboxItem.self, from: data)
    }

    @Test("InboxGroups.byChannel groups by chat/sender and sorts newest group first")
    func inboxGroupsByChannel() throws {
        let now = Date(timeIntervalSince1970: 1_760_000_000)
        let larkOld = try Self.makeInboxItem(id: "1", source: "lark", title: "Release Sync", wherePlace: "Release Sync", chatID: "oc_rel", updatedAt: now.addingTimeInterval(-600))
        let mailNew = try Self.makeInboxItem(id: "2", source: "mail", title: "Invoice", sender: "billing@example.com", updatedAt: now.addingTimeInterval(-60))
        let larkNew = try Self.makeInboxItem(id: "3", source: "lark", title: "Release Sync", wherePlace: "Release Sync", chatID: "oc_rel", updatedAt: now)

        let groups = InboxGroups.byChannel([larkOld, mailNew, larkNew])
        #expect(groups.count == 2)
        #expect(groups[0].key == "ch:lark:oc_rel")
        #expect(groups[0].title == "Release Sync")
        #expect(groups[0].items.map(\.id) == ["1", "3"])
        #expect(groups[1].key == "ch:mail:billing@example.com")
        #expect(groups[1].title == "billing@example.com")
    }

    @Test("KBEntry.deepLinkURL encodes path separators safely")
    func kbDeepLinkEncoding() {
        #expect(KBEntry.deepLinkURL(kind: "projects", id: "proj/alpha") == "persona://kb/projects/proj%2Falpha")
        #expect(KBEntry.deepLinkURL(kind: "people", id: "alice") == "persona://kb/people/alice")
    }

    @Test("KBProjectLessonsList decodes Web/Hub payload")
    func kbProjectLessonsDecoding() throws {
        let json = """
        {
          "enabled": true,
          "lessons": [
            {
              "id": "les_1",
              "kind": "repeated_mistake",
              "text": "Run privacy_check before committing.",
              "seen": 3,
              "first_seen_at": "2026-12-01T10:00:00Z",
              "last_seen_at": "2026-12-20T10:00:00Z",
              "stale": false,
              "edited": true,
              "sources": [{"todo_id": "t_42", "title": "Fix CI"}]
            }
          ]
        }
        """
        let decoded = try JSONDecoder().decode(KBProjectLessonsList.self, from: Data(json.utf8))
        #expect(decoded.enabled == true)
        #expect(decoded.lessons.count == 1)
        #expect(decoded.lessons[0].kind == "repeated_mistake")
        #expect(decoded.lessons[0].seen == 3)
        #expect(decoded.lessons[0].edited == true)
        #expect(decoded.lessons[0].sources?.first?.todoID == "t_42")
    }

    @Test("InboxDuoHelpers filters 7d+ stale items and finds chat siblings")
    func inboxStaleAndSiblings() throws {
        let now = Date(timeIntervalSince1970: 1_760_000_000)
        let stale = try Self.makeInboxItem(id: "old", source: "lark", title: "Release Sync", wherePlace: "Release Sync", chatID: "oc_rel", updatedAt: now.addingTimeInterval(-8 * 86_400))
        let fresh1 = try Self.makeInboxItem(id: "new1", source: "lark", title: "Release Sync", wherePlace: "Release Sync", chatID: "oc_rel", updatedAt: now.addingTimeInterval(-3600))
        let other = try Self.makeInboxItem(id: "other", source: "mail", title: "Receipt", sender: "shop@example.com", updatedAt: now.addingTimeInterval(-120))

        let staleList = InboxDuoHelpers.staleItems(in: [stale, fresh1, other], now: now)
        #expect(staleList.map(\.id) == ["old"])

        let siblings = InboxDuoHelpers.chatSiblings(of: fresh1, in: [stale, fresh1, other])
        #expect(siblings.map(\.id) == ["old", "new1"])
    }

    @Test("CoreTaskHandoffItem decodes real Hub TodoContextHandoff wire records including pending without summary")
    func coreTaskHandoffParsing() throws {
        let hubJSON = """
        [
          {
            "id": "handoff_pending_1",
            "operation_id": "op_1",
            "todo_id": "todo_1",
            "source_launcher": "claude",
            "source_agent": "claude-opus",
            "target_launcher": "agy",
            "target_agent": "agy-pro",
            "strategy": "same_profile_refresh",
            "generator": "deterministic_v1",
            "summary": "",
            "delivery_status": "pending"
          },
          {
            "id": "handoff_rejected_2",
            "operation_id": "op_2",
            "todo_id": "todo_1",
            "source_launcher": "codex",
            "target_launcher": "claude",
            "summary": "Continued after quota exhaustion",
            "delivery_status": "rejected",
            "delivery_error": "target machine offline"
          },
          {
            "id": "handoff_accepted_3",
            "operation_id": "op_3",
            "todo_id": "todo_1",
            "source_agent": "claude",
            "target_agent": "agy",
            "summary": "Handed over polish pass cleanly",
            "delivery_status": "accepted"
          }
        ]
        """
        let raw = try JSONDecoder().decode([JSONValue].self, from: Data(hubJSON.utf8))
        let parsed = CoreTaskHandoffItem.parse(raw)
        #expect(parsed.count == 3)

        // Pending handoff with empty summary is NEVER dropped.
        #expect(parsed[0].id == "handoff_pending_1")
        #expect(parsed[0].deliveryStatus == .pending)
        #expect(parsed[0].summary.isEmpty)
        #expect(parsed[0].routeLabel == "claude-opus → agy-pro")
        #expect(parsed[0].blocking == true)

        // Rejected handoff preserves delivery_error and launcher route fallback.
        #expect(parsed[1].id == "handoff_rejected_2")
        #expect(parsed[1].deliveryStatus == .rejected)
        #expect(parsed[1].deliveryError == "target machine offline")
        #expect(parsed[1].routeLabel == "codex → claude")
        #expect(parsed[1].blocking == true)

        // Accepted handoff is non-blocking.
        #expect(parsed[2].id == "handoff_accepted_3")
        #expect(parsed[2].deliveryStatus == .accepted)
        #expect(parsed[2].summary == "Handed over polish pass cleanly")
        #expect(parsed[2].blocking == false)
    }

    @MainActor @Test func directionTreeWaitingAndExternalWaitKindDecodePreservingLegacyStates() throws {
        let json = """
        {
          "directions": [
            {
              "id": "dir-eval",
              "name": "独立端评价",
              "secretary": false,
              "running": true,
              "counts": { "working": 1, "needs_you": 0, "stuck": 0, "review": 4, "user_check": 4, "planned": 0 },
              "tasks": [
                {
                  "id": "todo-verify-1",
                  "title": "统计未送审高优反馈",
                  "state": "review",
                  "agents": [{ "machine_id": "mac1", "session_id": "sess-1", "title": "统计脚本", "state": "idle" }]
                },
                {
                  "id": "todo-work-2",
                  "title": "评价迁移 phase 2",
                  "state": "working",
                  "agents": [{ "machine_id": "mac1", "session_id": "sess-2", "title": "迁移工具", "state": "working" }]
                },
                {
                  "id": "todo-ext-3",
                  "title": "账号融合服务联调",
                  "state": "waiting",
                  "wait_kind": "external",
                  "agents": [{ "machine_id": "mac1", "session_id": "sess-3", "title": "联调检查", "state": "idle" }]
                },
                {
                  "id": "todo-multi-4",
                  "title": "多 Agent 联合验证",
                  "state": "working",
                  "agents": [
                    { "machine_id": "mac1", "session_id": "sess-4a", "title": "Agent A", "state": "working" },
                    { "machine_id": "mac1", "session_id": "sess-4b", "title": "Agent B", "state": "idle" }
                  ]
                }
              ]
            }
          ]
        }
        """
        let tree = try JSONDecoder().decode(DirectionTree.self, from: Data(json.utf8))
        let dir = try #require(tree.leader("dir-eval"))
        #expect(dir.tasks.count == 4)

        // Legacy TaskState enum cases remain unchanged while waiting + wait_kind decode cleanly.
        #expect(DirectionTree.TaskState.allCases == [.needsYou, .review, .stuck, .working, .planned])
        #expect(dir.tasks[2].isWaiting == true)
        #expect(dir.tasks[2].waitKind == "external")

        // Regular-width presentation matches Web SidebarTree (「待验收」 / 「进行中」 / 「等外部进展」).
        #expect(DirectionTreeRegularPresentation.stateDisplay(for: dir.tasks[0]).text == "待验收")
        #expect(DirectionTreeRegularPresentation.stateDisplay(for: dir.tasks[1]).text == "进行中")
        #expect(DirectionTreeRegularPresentation.stateDisplay(for: dir.tasks[2]).text == "等外部进展")
        #expect(DirectionTreeRegularPresentation.countsSummary(dir.counts) == "待验收 4")
        #expect(DirectionTreeRegularPresentation.aggregateSummary(for: [dir]) == "待验收 4")

        // Single-agent shortcut applies to pinned direction tasks at regular width; multi-agent unfolds.
        #expect(SidebarConversationTaskPresentation.singleAgent(dir.tasks[0])?.sessionID == "sess-1")
        #expect(SidebarConversationTaskPresentation.singleAgent(dir.tasks[1])?.sessionID == "sess-2")
        #expect(SidebarConversationTaskPresentation.singleAgent(dir.tasks[3]) == nil)
    }

    @MainActor @Test func unifiedSidebarDirectionTodoAndTaskAgentMainCanvasRouting() {
        let sidebar = UnifiedSidebar()
        var navPath = NavigationPath()
        let agentKey = SessionKey(machineID: "mac1", sessionID: "sess-1")

        // Opening a direction to-do sets it as the main-canvas root beside the sidebar (non-sheet).
        sidebar.activeDirectionID = "dir-eval"
        sidebar.select(.page(AnyHashable(TodoDetailRoute(id: "todo-verify-1"))), path: Binding(get: { navPath }, set: { navPath = $0 }), contentChanged: true)
        #expect(sidebar.shownTodoID == "todo-verify-1")
        #expect(sidebar.shownAgent == nil)
        #expect(sidebar.activeDirectionID == "dir-eval")

        // Opening the to-do's single Agent via `[💬]` switches main canvas to the Agent chat and preserves backing to-do context.
        sidebar.select(.page(AnyHashable(agentKey)), path: Binding(get: { navPath }, set: { navPath = $0 }), contentChanged: true)
        sidebar.chatBackingTodo = .init(key: agentKey, todoID: "todo-verify-1", title: "统计未送审高优反馈", directionID: "dir-eval")
        #expect(sidebar.shownAgent == agentKey)
        #expect(sidebar.shownTodoID == nil)
        #expect(sidebar.chatBackingTodo?.todoID == "todo-verify-1")

        // Opening DirectionPage (`All ›`) exposes shownDirectionID and preserves activeDirectionID.
        sidebar.select(.page(AnyHashable(DirectionPageRoute(id: "dir-eval"))), path: Binding(get: { navPath }, set: { navPath = $0 }), contentChanged: true)
        sidebar.activeDirectionID = "dir-eval"
        #expect(sidebar.shownDirectionID == "dir-eval")
        #expect(sidebar.shownTodoID == nil)
        #expect(sidebar.activeDirectionID == "dir-eval")

        // Navigating to another place clears stale backing-to-do, direction page, and activeDirectionID context.
        sidebar.select(.page(AnyHashable(ShellRoute.inbox)), path: Binding(get: { navPath }, set: { navPath = $0 }))
        #expect(sidebar.shownPlace == .inbox)
        #expect(sidebar.shownDirectionID == nil)
        #expect(sidebar.chatBackingTodo == nil)
        #expect(sidebar.activeDirectionID == nil)

        // PadRouter records monotonic requests for Direction → To-do and Direction → Task Agent shortcuts.
        let router = PadRouter(unified: true)
        router.openDirectionTodo("todo-verify-1", directionID: "dir-eval")
        #expect(router.directionTodoRequest?.todoID == "todo-verify-1")
        #expect(router.directionTodoRequest?.serial == 1)

        router.openDirectionTaskAgent(agentKey, todoID: "todo-verify-1", todoTitle: "统计未送审高优反馈", directionID: "dir-eval")
        #expect(router.directionTaskAgentRequest?.key == agentKey)
        #expect(router.directionTaskAgentRequest?.todoID == "todo-verify-1")
        #expect(router.directionTaskAgentRequest?.serial == 1)
    }
}
