#if os(iOS)
import Foundation
import PersonaWire
import UIKit

/// The device experiment does not rewrite app.navigation, the console template or the regular tab's last place.
/// Like the assistant pick, the last explicit choice is a small preference. Drafts and scroll events are not.
@MainActor @Observable final class PhoneChatResume {
    static let setting = "labs.phoneChats"
    private let defaults: UserDefaults
    private(set) var enabled: Bool

    nonisolated struct Scope: Equatable, Sendable {
        let group: String
        let account: String
        let assistant: String

        var suffix: String { "\(account).\(group.utf8.count).\(group).\(assistant)" }
        var choiceKey: String { "phoneChats.choice." + suffix }
    }

    /// No choice means follow Main, even if an old snapshot has not supplied its route yet. An explicit empty
    /// choice is the new-chat editor, not a request to pick a chat on the next refresh.
    nonisolated enum Choice: Equatable {
        case main, starter, conversation(SessionKey)

        init(saved: String?, group: String) {
            if saved == "" { self = .starter }
            else if let saved, let key = SessionKey(path: saved), key.group == group { self = .conversation(key) }
            else { self = .main }
        }

        var saved: String? {
            switch self {
            case .main: nil
            case .starter: ""
            case .conversation(let key): key.path
            }
        }
    }

    private(set) var scope: Scope?
    private(set) var bar: [String]?

    /// Only this experiment's order on this phone. Absence inherits navigation.tabs; [] is an intentional empty bar.
    func saveBar(_ order: [String], for expected: Scope) {
        guard enabled, let scope, scope == expected, order != bar else { return }
        defaults.set(order, forKey: "phoneChats.bar." + scope.suffix)
        bar = order
    }
    @ObservationIgnored private(set) var choice: Choice = .main
    @ObservationIgnored private(set) var restoring: SessionKey?
    @ObservationIgnored private var awaitingRow: SessionKey?
    @ObservationIgnored private var applying = false

    init(defaults: UserDefaults, phone: Bool) {
        self.defaults = defaults
        enabled = phone && defaults.bool(forKey: Self.setting)
    }

    @ObservationIgnored private var starters: [String: StarterDraft] = [:]
    @ObservationIgnored let starterWriter = Debouncer()
    @ObservationIgnored private var edited: [String: StarterDraft] = [:]

    /// The editor exists before the first send gives it a SessionKey. Read once on the cache queue;
    /// a slow read must never replace typing, including typing the person has since erased.
    func starter(in scope: Scope, folder: URL?) -> StarterDraft {
        let owner = scope.suffix
        if let draft = starters[owner] { return draft }
        let id = "phone-starter-" + DeviceCredentialTrade.fingerprint(owner)
        let draft = StarterDraft()
        starters[owner] = draft
        let generation = draft.generation
        CacheWrites.enqueue { [weak draft] in
            let saved = StateCache.load(id, as: String.self, in: folder)
            Task { @MainActor [weak draft] in
                if let saved { draft?.restore(saved, for: generation) }
            }
        }
        draft.didEdit = { [weak self, weak draft] _ in
            guard let self, let draft else { return }
            edited[id] = draft
            starterWriter.run { [weak self] in
                guard let self else { return }
                for (key, value) in edited {
                    if !value.text.isEmpty { StateCache.saveIfChanged(key, value.text, in: folder) }
                    else { StateCache.removeInWriteOrder(key, in: folder) }
                }
                edited.removeAll()
            }
        }
        return draft
    }

    /// A different pairing may reuse the default group and the same session paths. Keep the departing
    /// account's unsent content under its own key, not in the next pairing's composer.
    nonisolated struct SavedInputs: Codable, Sendable {
        var drafts: [SessionKey: String]
        var contexts: [SessionKey: [ContextRef]]
        var comments: [SessionKey: [MessageComment]]
    }

    @ObservationIgnored private(set) var replacement: Task<Void, Never>?
    @ObservationIgnored private var replacingGroup: String?
    @ObservationIgnored private var editedAfterReplacement: Set<SessionKey> = []

    func noteTyping(in key: SessionKey) {
        if replacingGroup == key.group { editedAfterReplacement.insert(key) }
    }

    func changedPairing(from old: Scope, to next: Scope, in model: AppModel) {
        guard enabled, old.group == next.group, old.account != next.account else { return }
        let folder = model.stateFolder
        let saved = model.takePhoneInputs(in: old.group)
        func name(_ scope: Scope) -> String { "phone-inputs-" + DeviceCredentialTrade.fingerprint(scope.account) }
        let previous = name(old)
        let target = name(next)
        let pending = replacingGroup == old.group
        let touched = editedAfterReplacement
        CacheWrites.enqueue {
            var snapshot = saved
            if pending, let older = StateCache.load(previous, as: SavedInputs.self, in: folder) {
                // Switching again while the read is pending must not replace its drafts with an empty page.
                snapshot.drafts.merge(older.drafts.filter { !touched.contains($0.key) }) { current, _ in current }
                snapshot.contexts.merge(older.contexts.filter { !touched.contains($0.key) }) { current, _ in current }
                snapshot.comments.merge(older.comments.filter { !touched.contains($0.key) }) { current, _ in current }
            }
            StateCache.saveNow(previous, snapshot, in: folder)
        }
        replacement?.cancel()
        replacingGroup = next.group
        editedAfterReplacement = []
        replacement = Task { [weak self, weak model] in
            let inputs: SavedInputs? = await withCheckedContinuation { continuation in
                CacheWrites.enqueue { continuation.resume(returning: StateCache.load(target, as: SavedInputs.self, in: folder)) }
            }
            guard let self, !Task.isCancelled else { return }
            defer { replacingGroup = nil; editedAfterReplacement = []; replacement = nil }
            guard let model, let inputs, model.phoneAccount(in: next.group) == next.account else { return }
            model.restorePhoneInputs(inputs, group: next.group, excluding: editedAfterReplacement)
        }
    }

    func setEnabled(_ value: Bool) {
        starterWriter.flush()
        guard enabled != value else { return }
        defaults.set(value, forKey: Self.setting)
        enabled = value
        scope = nil
        bar = nil
        restoring = nil
        awaitingRow = nil
        choice = .main
    }

    /// Reopen the regular layout's place before turning off the trial, while neither setter writes it back.
    func leave(in model: AppModel) {
        guard enabled else { return }
        applying = true
        defer { applying = false; setEnabled(false) }
        let original = Choice(saved: defaults.string(forKey: "assistant.current"), group: model.hub?.group ?? "")
        switch original {
        case .starter: model.assistantCurrent = nil
        case .conversation(let key) where !model.isDeletedConversation(key) && model.latest(key).map({ accepts($0, in: model) }) != false:
            model.assistantCurrent = key
        default: model.assistantCurrent = model.assistantMain
        }
        let tab = defaults.string(forKey: "app.tab").flatMap(AppTab.init(rawValue:)) ?? .assistant
        model.selectedTab = tab == .chats || tab == .messages ? tab : .assistant
    }

    /// Bind before applying a navigation intent. A replacement pairing may keep the same group and
    /// receive a notification before the first snapshot for the new account arrives.
    private func bind(_ next: Scope) {
        scope = next
        bar = defaults.stringArray(forKey: "phoneChats.bar." + next.suffix)
        choice = Choice(saved: defaults.string(forKey: next.choiceKey), group: next.group)
        restoring = nil
        awaitingRow = nil
    }

    func resume(_ scope: Scope?, in model: AppModel) {
        guard enabled, let scope, scope != self.scope else { return }
        bind(scope)
        applying = true
        defer { applying = false }
        switch choice {
        case .main: model.assistantCurrent = model.assistantMain
        case .starter: model.assistantCurrent = nil
        case .conversation(let key):
            restoring = key
            if model.isDeletedConversation(key) || model.latest(key).map({ !accepts($0, in: model) }) == true {
                returnToMain(model.assistantMain, in: model)
            } else {
                // A paged, filtered or offline list is not proof that a chat has gone away.
                model.assistantCurrent = key
            }
        }
    }

    private func accepts(_ row: Session, in model: AppModel) -> Bool {
        row.assistant && row.archived != true && row.deleted != true && !row.unlisted && !row.inSpace && model.assistantShows(row.manager)
    }

    /// A new intent supersedes restoration, including a notification targeting the same key. Never save a different
    /// assistant's transient deep link under the assistant that happened to be selected.
    func selected(_ key: SessionKey?, in model: AppModel) {
        guard enabled, !applying, let scope = model.phoneChatScope else { return }
        if scope != self.scope { bind(scope) }
        restoring = nil
        awaitingRow = nil
        guard let key else { record(.starter, scope: scope); return }
        guard key.group == scope.group, model.otherAssistant(of: key) == nil else { return }
        if key == model.assistantMain {
            record(.main, scope: scope)
        } else if let row = model.latest(key) {
            if accepts(row, in: model) { record(.conversation(key), scope: scope) }
        } else {
            // A direct open can precede the local list. Wait for its owner before persisting it, never
            // treating an explicit open as a restoration eligible for automatic fallback.
            awaitingRow = key
        }
    }

    func reconcile(in model: AppModel) {
        guard enabled, let key = restoring ?? awaitingRow, model.assistantCurrent == key, let row = model.latest(key) else { return }
        if awaitingRow == key { selected(key, in: model) }
        else if !accepts(row, in: model) { fallBack(from: key, in: model) }
    }

    func fallBack(from key: SessionKey, in model: AppModel) {
        guard enabled, restoring == key, model.assistantCurrent == key else { return }
        returnToMain(model.assistantMain, in: model)
    }

    func returnToMain(_ main: SessionKey?, in model: AppModel) {
        guard let scope, scope == model.phoneChatScope else { return }
        restoring = nil
        awaitingRow = nil
        record(.main, scope: scope)
        applying = true
        defer { applying = false }
        model.assistantCurrent = main
    }

    private func record(_ next: Choice, scope: Scope) {
        guard choice != next else { return }
        choice = next
        if let value = next.saved { defaults.set(value, forKey: scope.choiceKey) }
        else { defaults.removeObject(forKey: scope.choiceKey) }
    }
}

extension AppModel {
    func phoneAccount(in group: String) -> String? {
        if link(group)?.isDemo == true { return NavigationCounts.demo }
        guard let pairing = registry.primary(group) else { return nil }
        // Retain the account through a pairing-to-device credential trade, not a replacement pairing.
        return pairing.id + "-" + (pairing.tradedPairing ?? DeviceCredentialTrade.fingerprint(pairing.config.token))
    }

    var phoneChatScope: PhoneChatResume.Scope? {
        guard let hub, let account = phoneAccount(in: hub.group) else { return nil }
        return .init(group: hub.group, account: account,
                     assistant: assistantManagerID ?? managerRoster?.defaultID ?? ManagerRoster.assistant)
    }

    func setPhoneChats(_ on: Bool) {
        guard on != phoneChats.enabled, UIDevice.current.userInterfaceIdiom == .phone else { return }
        if on {
            phoneChats.setEnabled(true)
            phoneChats.resume(phoneChatScope, in: self)
            selectedTab = .assistant
        } else {
            phoneChats.leave(in: self)
        }
    }
}
#endif
