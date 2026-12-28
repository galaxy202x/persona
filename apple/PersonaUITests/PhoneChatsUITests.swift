import XCTest

/// A paired, isolated iPhone. Every interaction uses the actual shell, including touches that cross stacks.
@MainActor final class PhoneChatsUITests: XCTestCase {
    private let app = XCUIApplication()
    private let longChat = "server/b2e4d6f8-0000-4000-8000-000000000004"
    private let main = "server/b2e4d6f8-0000-4000-8000-000000000001"
    private let agent = "macbook/a1f3c2d4-0000-4000-8000-000000000001"

    private func launch(_ extra: [String] = []) throws {
        continueAfterFailure = false
        let hub = try XCTUnwrap(ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"])
        guard let url = URL(string: hub), ["localhost", "127.0.0.1"].contains(url.host) else { throw XCTSkip("Use the loopback fixture") }
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-AppleLanguages", "(zh-Hans)", "-labs.phoneChats", "YES",
                               "-app.navigation", "sidebar", "-showScrollState", "YES", "-dev.openChat", ""] + extra
        app.launchPinned(navigation: false)
    }

    private func item(_ id: String) -> XCUIElement {
        let label: String
        switch id {
        case "assistant-new": label = "新对话"
        case "assistant-session-copy-id": label = "拷贝会话 ID"
        default: return app.descendants(matching: .any)[id].firstMatch
        }
        let row = NSPredicate(format: "identifier == %@ OR (identifier == '' AND label == %@)", id, label)
        return app.buttons.matching(row).element
    }

    private func tap(_ id: String) {
        let target = item(id)
        XCTAssertTrue(target.waitForExistence(timeout: 12), "Missing \(id)")
        target.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.5)).tap()
    }

    private func drag(_ source: String, to target: XCUICoordinate) {
        let start = item(source)
        XCTAssertTrue(start.waitForExistence(timeout: 8))
        start.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.5))
            .press(forDuration: 0.65, thenDragTo: target, withVelocity: .slow, thenHoldForDuration: 0.25)
    }

    private func position(_ id: String, _ x: CGFloat = 0.5) -> XCUICoordinate {
        item(id).coordinate(withNormalizedOffset: .init(dx: x, dy: 0.5))
    }

    func testDragEditCancelAndEmptyResults() throws {
        try launch(["-openAssistant", main])
        let key = NSPredicate(format: "label CONTAINS %@", "key=" + main)
        let state = item("chat.scrollState")
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: key, object: state)], timeout: 15), .completed)
        let composer = item("shell-composer-field")
        XCTAssertTrue(composer.waitForExistence(timeout: 10))
        let before = composer.frame.midY
        tap("phone-tab-more")
        XCTAssertTrue(item("more-card-agents").waitForExistence(timeout: 12))
        let search = item("more-search")
        let baseline = search.frame.midY
        XCTAssertEqual(before, baseline, accuracy: 5, "Compare the two resting fields before editing as well as after")
        drag("more-card-agents", to: position("phone-bar"))
        XCTAssertTrue(item("phone-bar-done").waitForExistence(timeout: 5))
        XCTAssertTrue(item("phone-tab-agents").exists)
        tap("more-card-inbox")
        XCTAssertTrue(item("phone-tab-inbox").waitForExistence(timeout: 5))
        drag("phone-tab-inbox", to: position("phone-bar", 0.26))
        XCTAssertLessThan(item("phone-tab-inbox").frame.midX, item("phone-tab-agents").frame.midX)
        drag("phone-tab-inbox", to: app.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.45)))
        XCTAssertTrue(item("more-card-inbox").waitForExistence(timeout: 4))
        tap("phone-bar-cancel")
        XCTAssertTrue(item("more-card-agents").waitForExistence(timeout: 4))
        XCTAssertFalse(item("phone-tab-inbox").exists)
        tap("more-search")
        search.typeText("zzzzzzzz")
        XCTAssertTrue(item("more-card-inbox").waitForNonExistence(timeout: 5))
        tap("phone-bar-edit")
        tap("more-card-agents")
        drag("phone-tab-agents", to: app.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.4)))
        XCTAssertTrue(item("more-card-agents").waitForExistence(timeout: 4))
        tap("phone-bar-done")
        XCTAssertTrue(search.waitForExistence(timeout: 4))
        XCTAssertEqual(search.frame.midY, baseline, accuracy: 3)
        tap("phone-tab-assistant")
        XCTAssertTrue(composer.waitForExistence(timeout: 10))
        XCTAssertTrue(key.evaluate(with: state))
        XCTAssertEqual(composer.frame.midY, baseline, accuracy: 5)
    }

    func testSearchNewDraftAndAgentCard() throws {
        try launch(["-openAssistant", main])
        tap("assistant-sidebar-button")
        let rows = app.buttons.matching(identifier: "sidebar-conversation")
        XCTAssertTrue(rows.firstMatch.waitForExistence(timeout: 8))
        tap("assistant-sidebar-search")
        let search = item("assistant-sidebar-search")
        search.typeText("zzzzzzzz")
        XCTAssertTrue(rows.firstMatch.waitForNonExistence(timeout: 8))
        XCTAssertTrue(item("sidebar-main").exists)
        XCTAssertTrue(app.drawerNewChatButton.exists)
        tap("sidebar-new")
        let welcome = item("assistant-welcome")
        XCTAssertTrue(welcome.waitForExistence(timeout: 8))
        tap("shell-composer-field")
        let field = item("shell-composer-field")
        field.typeText("starter")
        let draft = try XCTUnwrap(field.value as? String)
        XCTAssertTrue(draft.hasSuffix("starter"))
        XCUIDevice.shared.press(.home)
        XCTAssertTrue(app.wait(for: .runningBackground, timeout: 5) || app.state == .runningBackgroundSuspended)
        app.terminate()
        try launch()
        XCTAssertTrue(welcome.waitForExistence(timeout: 15))
        let restored = NSPredicate(format: "value == %@", draft)
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: restored, object: field)], timeout: 8), .completed)
        tap("shell-composer-field")
        app.typeKey("a", modifierFlags: .command)
        app.typeText(XCUIKeyboardKey.delete.rawValue)
        tap("assistant-sidebar-button")
        tap("sidebar-main")
        XCTAssertTrue(welcome.waitForNonExistence(timeout: 8))
        tap("phone-tab-more")
        tap("more-card-agents")
        XCTAssertTrue(item("agents-new").waitForExistence(timeout: 10))
        tap("phone-tab-assistant")
        tap("assistant-chat-more")
        XCTAssertTrue(item("assistant-new").waitForExistence(timeout: 8))
        tap("assistant-new")
        XCTAssertTrue(welcome.waitForExistence(timeout: 8))
    }

    func testDraftAndReadingAnchorSurviveBackgroundAndRelaunch() throws {
        try launch(["-openAssistant", longChat, "-composerBaseline", "YES", "-probes", "NO"])
        let state = item("chat.scrollState")
        XCTAssertTrue(state.waitForExistence(timeout: 20))
        let target = NSPredicate(format: "label CONTAINS %@", "key=" + longChat)
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: target, object: state)], timeout: 12), .completed)
        let field = item("shell-composer-field")
        tap("shell-composer-field")
        field.typeText("draft")
        let top = app.coordinate(withNormalizedOffset: .init(dx: 0.4, dy: 0.2))
        let bottom = app.coordinate(withNormalizedOffset: .init(dx: 0.4, dy: 0.63))
        for _ in 0..<3 { top.press(forDuration: 0.04, thenDragTo: bottom) }
        XCTAssertTrue(item("phone-tab-more").waitForExistence(timeout: 5), "dragging dismissed the keyboard")
        let read = NSPredicate(format: "label CONTAINS 'bottom=0' AND NOT label CONTAINS 'top=-' AND label CONTAINS 'mode=reading'")
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: read, object: state)], timeout: 10), .completed)
        let anchor = try XCTUnwrap(state.label.split(separator: " ").first { $0.hasPrefix("top=") }).dropFirst(4)
        let draft = try XCTUnwrap(field.value as? String)
        XCTAssertTrue(draft.hasSuffix("draft"))
        XCUIDevice.shared.press(.home)
        XCTAssertTrue(app.wait(for: .runningBackground, timeout: 5) || app.state == .runningBackgroundSuspended)
        app.terminate()
        XCTAssertTrue(app.wait(for: .notRunning, timeout: 8))
        try launch(["-composerBaseline", "YES", "-probes", "NO"])
        let resumed = NSPredicate(format: "label CONTAINS %@ AND label CONTAINS 'restoredVisible=1' AND label CONTAINS 'bottom=0'", "restored=" + anchor)
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: resumed, object: state)], timeout: 20), .completed)
        XCTAssertTrue(target.evaluate(with: state), "A checkpoint from another chat is not a restoration")
        XCTAssertEqual(field.value as? String, draft)
        let jump = app.buttons["回到最新"].firstMatch
        XCTAssertTrue(jump.waitForExistence(timeout: 8))
        jump.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.5)).tap()
        let latest = NSPredicate(format: "label CONTAINS 'bottom=1' AND label CONTAINS 'arrow=0' AND label CONTAINS 'newestShown=1'")
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: latest, object: state)], timeout: 10), .completed)
        XCTAssertTrue(jump.waitForNonExistence(timeout: 3))
        tap("shell-composer-field")
        app.typeKey("a", modifierFlags: .command)
        app.typeText(XCUIKeyboardKey.delete.rawValue)
        XCTAssertFalse((field.value as? String)?.hasSuffix("draft") == true)
        XCUIDevice.shared.press(.home)
        XCTAssertTrue(app.wait(for: .runningBackground, timeout: 5) || app.state == .runningBackgroundSuspended)
    }

    func testSelectionSurvivesARelaunchAndTargetedOpensWin() throws {
        try launch(["-openAssistant", main])
        XCTAssertTrue(item("assistant-sidebar-button").waitForExistence(timeout: 15))
        let edge = app.coordinate(withNormalizedOffset: .init(dx: 0.015, dy: 0.49))
        edge.press(forDuration: 0.06, thenDragTo: app.coordinate(withNormalizedOffset: .init(dx: 0.83, dy: 0.5)))
        let mainRow = app.buttons.matching(NSPredicate(format: "label BEGINSWITH %@", "主对话")).firstMatch
        XCTAssertTrue(mainRow.waitForExistence(timeout: 8))
        XCTAssertFalse(item("shell-tab-agents").exists)
        let rows = app.buttons.matching(identifier: "sidebar-conversation")
        XCTAssertTrue(rows.firstMatch.waitForExistence(timeout: 8))
        let row = rows.firstMatch
        let name = row.label.components(separatedBy: CharacterSet(charactersIn: ",，")).first!
        row.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.5)).tap()
        XCTAssertTrue(mainRow.waitForNonExistence(timeout: 5))
        let title = item("persona-avatar")
        XCTAssertTrue(title.waitForExistence(timeout: 8))
        XCTAssertTrue(title.label.contains(name))
        tap("phone-tab-more")
        tap("phone-tab-assistant")
        XCTAssertTrue(title.label.contains(name))
        app.terminate()
        try launch()
        XCTAssertTrue(title.waitForExistence(timeout: 15))
        XCTAssertTrue(title.label.contains(name))
        app.terminate()
        try launch(["-openAssistant", longChat, "-simulateTap", agent, "-probes", "YES"])
        let exact = app.staticTexts.matching(identifier: "chat.scrollState").matching(NSPredicate(format: "label CONTAINS %@", agent)).firstMatch
        XCTAssertTrue(exact.waitForExistence(timeout: 20), "The exact Agent must open even without a pinned tab")
    }

    func testTitleAndMoreMenuInOrdinaryAndMainChats() throws {
        let ordinary = "server/b2e4d6f8-0000-4000-8000-000000000002"
        try launch(["-openAssistant", ordinary])
        checkNewChatFromMenu(ordinary, title: "早报 · 周三")
        tap("assistant-sidebar-button")
        tap("sidebar-main")
        checkNewChatFromMenu(main, title: "助手")
        checkStaticTitleAndDismissMenu("助手", hasChat: false)
        XCTAssertTrue(item("assistant-welcome").exists)
    }

    private func checkNewChatFromMenu(_ key: String, title: String) {
        let selected = app.staticTexts.matching(identifier: "chat.scrollState")
            .matching(NSPredicate(format: "label CONTAINS %@", "key=" + key)).firstMatch
        XCTAssertTrue(selected.waitForExistence(timeout: 15))
        let welcome = item("assistant-welcome")
        XCTAssertFalse(welcome.exists)
        let field = item("shell-composer-field")
        XCTAssertTrue(field.waitForExistence(timeout: 10))
        let original = field.value as? String ?? ""
        let insertDraft = key != main && original.isEmpty
        let draft = insertDraft ? "2468" : original
        if insertDraft {
            tap("shell-composer-field")
            field.typeText(draft)
            XCTAssertEqual(field.value as? String, draft)
            app.tapChatMargin(above: field)
        }

        checkStaticTitleAndDismissMenu(title, hasChat: true)
        XCTAssertTrue(selected.exists)
        XCTAssertFalse(welcome.exists)
        XCTAssertTrue(field.exists)
        XCTAssertEqual(field.value as? String ?? "", draft)
        if insertDraft {
            tap("shell-composer-field")
            app.typeKey("a", modifierFlags: .command)
            app.typeText(XCUIKeyboardKey.delete.rawValue)
            XCTAssertEqual(field.value as? String ?? "", original)
        }
        tap("assistant-chat-more")
        tap("assistant-new")
        XCTAssertTrue(welcome.waitForExistence(timeout: 8))
    }

    private func checkStaticTitleAndDismissMenu(_ name: String, hasChat: Bool) {
        let titles = app.descendants(matching: .any).matching(identifier: "persona-avatar")
        XCTAssertTrue(titles.matching(NSPredicate(format: "label == %@", name)).firstMatch.waitForExistence(timeout: 8))
        XCTAssertEqual(titles.count, 1)
        XCTAssertNotEqual(titles.firstMatch.elementType, .button)
        let newChat = item("assistant-new")
        XCTAssertFalse(newChat.exists)
        tap("persona-avatar")
        XCTAssertFalse(newChat.exists)
        let more = item("assistant-chat-more")
        XCTAssertTrue(more.isHittable)
        XCTAssertGreaterThan(more.frame.midX, titles.firstMatch.frame.maxX)
        tap("assistant-chat-more")
        XCTAssertTrue(newChat.waitForExistence(timeout: 5))
        let row = newChat.frame, screen = app.frame
        guard let root = try? app.snapshot() else { return XCTFail("Missing menu snapshot") }
        var menu = CGRect.null
        func collectRows(_ node: XCUIElementSnapshot) {
            let frame = node.frame
            if node.elementType == .button, !frame.isEmpty, frame.intersects(screen),
               abs(frame.minX - row.minX) < 1, abs(frame.maxX - row.maxX) < 1 {
                menu = menu.union(frame)
            }
            for child in node.children { collectRows(child) }
        }
        collectRows(root)
        XCTAssertEqual(menu.minY, row.minY, "New Chat must be the topmost button in the menu column")
        XCTAssertGreaterThan(menu.maxY, row.maxY, "Expected another menu row below New Chat")
        XCTAssertEqual(newChat.isEnabled, hasChat)
        XCTAssertEqual(item("assistant-session-copy-id").exists, hasChat)
        let gutter = menu.minX - screen.minX
        XCTAssertGreaterThan(gutter, 0)
        let outside = app.coordinate(withNormalizedOffset: .zero)
            .withOffset(.init(dx: gutter / 2, dy: menu.midY - screen.minY))
        XCTAssertFalse(menu.contains(outside.screenPoint))
        outside.tap()
        XCTAssertTrue(newChat.waitForNonExistence(timeout: 5))
        XCTAssertEqual(titles.firstMatch.label, name)
    }
}
