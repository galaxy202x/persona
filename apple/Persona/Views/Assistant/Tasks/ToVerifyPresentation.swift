import Foundation
import PersonaWire
import SwiftUI

/// Pure presentation projection for iOS To Verify (`user_check`) cards in the Assistant action tray (#23511).
/// Keeps summary extraction, deliverable deduplication, criteria counting, and Return routing out of SwiftUI `body`
/// (docs/apple/performance.md P4) so every rule is unit-tested directly.
nonisolated enum ToVerifyPresentation {
    /// Server limit on `reason` for Return feedback.
    static let maxReturnReasonLength = 1000
    /// Maximum number of visual-evidence screenshots rendered per decision card across clients (#38512).
    static let maxVisualEvidenceScreenshots = 4

    struct DeliverableImage: Equatable, Hashable, Identifiable, Sendable {
        enum Source: Equatable, Hashable, Sendable {
            case machineFile(FileRef)
            case remoteURL(URL)
            case hubPath(String)
        }

        var id: String
        var label: String
        var caption: String?
        var source: Source
    }

    struct VisualScreenshotItem: Equatable, Hashable, Identifiable, Sendable {
        var id: String
        var label: String
        var caption: String?
        var image: DeliverableImage?
        var unavailable: Bool
        var rejectedReason: String?
    }

    struct VisualMetricItem: Equatable, Hashable, Identifiable, Sendable {
        var id: String
        var metric: String
        var comparison: String
        var delta: String?
        var tone: DeliverableLink.Tone
    }

    struct VisualEvidenceSummary: Equatable, Sendable {
        var screenshots: [VisualScreenshotItem] = []
        var metrics: [VisualMetricItem] = []
        var links: [TodoCardLink] = []

        var readyImages: [DeliverableImage] {
            screenshots.compactMap { $0.unavailable ? nil : $0.image }
        }

        var isEmpty: Bool {
            screenshots.isEmpty && metrics.isEmpty && links.isEmpty
        }
    }

    struct DeliverableLink: Equatable, Hashable, Identifiable, Sendable {
        enum Kind: Equatable, Hashable, Sendable {
            case pr, deploy, doc, link
        }

        enum Tone: Equatable, Hashable, Sendable {
            case neutral, positive, caution, danger
        }

        var id: String
        var kind: Kind
        var label: String
        var url: URL
        var badge: String?
        var tone: Tone = .neutral
    }

    struct DeliverableFile: Equatable, Hashable, Identifiable, Sendable {
        var id: String
        var label: String
        var ref: FileRef
    }

    struct Deliverables: Equatable, Sendable {
        var images: [DeliverableImage] = []
        var links: [DeliverableLink] = []
        var files: [DeliverableFile] = []

        var isEmpty: Bool { images.isEmpty && links.isEmpty && files.isEmpty }
    }

    struct CriteriaSummary: Equatable, Sendable {
        var items: [ReviewCheckItem]
        var metCount: Int
        var totalCount: Int
    }

    enum ReturnRoute: Equatable, Sendable {
        case verificationFeedback(conversation: String, askedAt: String)
        case taskFeedback(conversation: String)
    }

    struct Card: Equatable, Sendable {
        var summary: String?
        var foldedSubtitle: String?
        var deliverables: Deliverables
        var criteria: CriteriaSummary?
        var returnRoute: ReturnRoute?
        var waitedSeconds: Int
        var forBriefing: Bool
        var isBoilerplateSummary: Bool
        var acceptanceRecheck: TaskSupervision.AcceptanceRecheck?
    }

    // MARK: - Projection

    static func project(todo: TodoItem, ask: TodoAsk?, row: BriefBody.Row? = nil, group: String = "",
                        features: Set<String> = [], now: Date = .now) -> Card {
        let extracted = summary(todo: todo, ask: ask, row: row)
        let deliverables = Self.deliverables(todo: todo, ask: ask, row: row, group: group)
        let criteria = Self.criteriaSummary(todo.supervision)
        let route = returnRoute(todo: todo, ask: ask, features: features)
        let recheck = todo.supervision?.acceptanceRecheck
        let waited: Int
        if let row, row.waitedS > 0 {
            waited = row.waitedS
        } else if let askedAt = ask?.askedAt, let date = JSON.parseDate(askedAt) {
            waited = Int(max(0, now.timeIntervalSince(date)))
        } else if let at = todo.supervision?.latestReview?.at {
            waited = Int(max(0, now.timeIntervalSince(at)))
        } else {
            waited = 0
        }
        return Card(
            summary: extracted.text,
            foldedSubtitle: recheck?.headline ?? extracted.text,
            deliverables: deliverables,
            criteria: criteria,
            returnRoute: route,
            waitedSeconds: waited,
            forBriefing: ask?.isForBriefing ?? row?.forBriefing ?? false,
            isBoilerplateSummary: extracted.isBoilerplate,
            acceptanceRecheck: recheck
        )
    }

    // MARK: - Summary & Boilerplate Filtering

    /// Boilerplate verdict phrases produced by the hub when no rich conclusion was supplied.
    private static let boilerplatePhrases: Set<String> = [
        "done please verify the result",
        "done please verify",
        "please verify the result",
        "please verify",
        "done deployed",
        "done",
        "verified",
        "awaiting your verification",
        "to verify",
        "做完了 请验收结果", // i18n-ignore: matches hub acceptance verdict literal
        "做完了 请验收", // i18n-ignore: matches hub acceptance verdict literal
        "已完成 请验收结果", // i18n-ignore: matches hub acceptance verdict literal
        "已完成 请验收", // i18n-ignore: matches hub acceptance verdict literal
        "请验收结果", // i18n-ignore: matches hub acceptance verdict literal
        "请验收", // i18n-ignore: matches hub acceptance verdict literal
        "待验收", // i18n-ignore: matches hub acceptance verdict literal
        "待你验收", // i18n-ignore: matches hub acceptance verdict literal
        "完了しました 結果を確認してください", // i18n-ignore: matches hub acceptance verdict literal
        "結果を確認してください", // i18n-ignore: matches hub acceptance verdict literal
        "確認してください", // i18n-ignore: matches hub acceptance verdict literal
        "確認待ち", // i18n-ignore: matches hub acceptance verdict literal
    ]

    /// True when `raw` carries only a generic "Done: Please verify the result" template rather than a real conclusion.
    static func isBoilerplate(_ raw: String) -> Bool {
        let stripped = raw
            .replacingOccurrences(of: "✅", with: " ")
            .replacingOccurrences(of: "✔️", with: " ")
            .replacingOccurrences(of: "✓", with: " ")
            .replacingOccurrences(of: "✔", with: " ")
        let normalized = stripped
            .lowercased()
            .map { ch -> Character in
                if ch.isLetter || ch.isNumber { return ch }
                return " "
            }
        let collapsed = String(normalized)
            .split(whereSeparator: \.isWhitespace)
            .joined(separator: " ")
        return collapsed.isEmpty || boilerplatePhrases.contains(collapsed)
    }

    /// Suppresses boilerplate-only verdict lines when `detail` carries a real conclusion (shared with `BriefAcceptRow`).
    static func displayLines(verdict: String?, detail: String?) -> (verdict: String?, detail: String?) {
        let cleanVerdict = verdict.map { Fmt.plain($0).trimmingCharacters(in: .whitespacesAndNewlines) }
            .flatMap { $0.isEmpty ? nil : $0 }
        let cleanDetail = detail.map { Fmt.plain($0).trimmingCharacters(in: .whitespacesAndNewlines) }
            .flatMap { $0.isEmpty ? nil : $0 }
        if let cleanVerdict, let cleanDetail {
            if isBoilerplate(cleanVerdict) && !isBoilerplate(cleanDetail) {
                return (nil, cleanDetail)
            }
            if cleanVerdict == cleanDetail {
                return (cleanVerdict, nil)
            }
        }
        return (cleanVerdict, cleanDetail)
    }

    /// Extracts a concise conclusion (up to 2 distinct sentences), preferring real review/detail notes over boilerplate.
    static func summary(todo: TodoItem, ask: TodoAsk?, row: BriefBody.Row? = nil) -> (text: String?, isBoilerplate: Bool) {
        let latest = todo.supervision?.latestReview
        let doneProgress = todo.supervision?.progress?.kind == "done" ? todo.supervision?.progress?.text : nil
        let candidates: [String?] = [
            latest?.note,
            latest?.reason,
            todo.goalReview?.evidence,
            ask?.detail,
            row?.detail,
            doneProgress,
            ask?.verdict,
            row?.verdict,
        ]
        var fallback: String?
        for candidate in candidates {
            guard let raw = candidate else { continue }
            let plain = Fmt.plain(raw).trimmingCharacters(in: .whitespacesAndNewlines)
            guard !plain.isEmpty else { continue }
            if !isBoilerplate(plain) {
                return (conciseSentences(plain, limit: 2), false)
            }
            if fallback == nil { fallback = plain }
        }
        return (fallback, fallback != nil)
    }

    /// Keeps at most `limit` distinct non-empty sentences so the card leads with a crisp 2-line conclusion.
    static func conciseSentences(_ text: String, limit: Int = 2) -> String {
        guard limit > 0 else { return "" }
        var sentences: [String] = []
        var seen = Set<String>()
        for rawLine in text.components(separatedBy: .newlines) {
            let line = rawLine.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !line.isEmpty else { continue }
            for piece in splitSentences(line) {
                let trimmed = piece.trimmingCharacters(in: .whitespacesAndNewlines)
                guard !trimmed.isEmpty, seen.insert(trimmed).inserted else { continue }
                sentences.append(trimmed)
                if sentences.count >= limit {
                    return sentences.joined(separator: " ")
                }
            }
        }
        return sentences.joined(separator: " ")
    }

    private static func splitSentences(_ line: String) -> [String] {
        var result: [String] = []
        var current = ""
        let chars = Array(line)
        for index in chars.indices {
            let ch = chars[index]
            current.append(ch)
            let isCJKStop = ch == "。" || ch == "！" || ch == "？" // i18n-ignore: CJK sentence-ending punctuation
            let isLatinStop: Bool
            if ch == "." || ch == "!" || ch == "?" {
                let nextIndex = chars.index(after: index)
                isLatinStop = nextIndex == chars.endIndex || chars[nextIndex].isWhitespace
            } else {
                isLatinStop = false
            }
            if isCJKStop || isLatinStop {
                let trimmed = current.trimmingCharacters(in: .whitespacesAndNewlines)
                if !trimmed.isEmpty { result.append(trimmed) }
                current = ""
            }
        }
        let remainder = current.trimmingCharacters(in: .whitespacesAndNewlines)
        if !remainder.isEmpty { result.append(remainder) }
        return result
    }

    // MARK: - Deliverables

    static func deliverables(todo: TodoItem, ask: TodoAsk?, row: BriefBody.Row? = nil, group: String = "") -> Deliverables {
        var images: [DeliverableImage] = []
        var links: [DeliverableLink] = []
        var files: [DeliverableFile] = []

        var seenImages = Set<String>()
        var seenFiles = Set<String>()
        var linkIndexByKey: [String: Int] = [:]

        let linkedAgents = todo.agents.filter { !$0.isDismissed }
        func linkedAgent(machineID: String?) -> TodoItem.Agent? {
            guard let machineID, !machineID.isEmpty else { return nil }
            return linkedAgents.first { $0.machineID == machineID }
        }

        func addLink(_ link: DeliverableLink) {
            let key = deduplicationKey(for: link.url)
            if let existingIndex = linkIndexByKey[key] {
                var existing = links[existingIndex]
                // Prefer PR / deploy classification over generic link, and merged/non-empty status badges.
                if existing.kind == .link && link.kind != .link { existing.kind = link.kind }
                if existing.badge == nil, let badge = link.badge {
                    existing.badge = badge
                    existing.tone = link.tone
                } else if link.tone == .positive && existing.tone != .positive, let badge = link.badge {
                    existing.badge = badge
                    existing.tone = link.tone
                }
                links[existingIndex] = existing
                return
            }
            linkIndexByKey[key] = links.count
            links.append(link)
        }

        func addImage(_ image: DeliverableImage) {
            guard seenImages.insert(image.id).inserted else { return }
            images.append(image)
        }

        func addFile(_ file: DeliverableFile) {
            guard seenFiles.insert(file.id).inserted else { return }
            files.append(file)
        }

        // 1. Registered structured artifacts (goal_review + supervision.criteria + latestReview.checks).
        let goalArtifacts: [TaskSupervision.Artifact] = todo.goalReview?.artifacts ?? []
        let criterionArtifacts: [TaskSupervision.Artifact] = todo.supervision?.criteria.flatMap(\.artifacts) ?? []
        let checkArtifacts: [TaskSupervision.Artifact] = todo.supervision?.latestReview?.checks.flatMap(\.artifacts) ?? []
        let rawArtifacts = goalArtifacts + criterionArtifacts + checkArtifacts
        for artifact in uniqueArtifacts(rawArtifacts) {
            switch artifact.kind {
            case "image":
                if let path = artifact.path, isAllowedMachinePath(path),
                   let agent = linkedAgent(machineID: artifact.machineID) {
                    let ref = FileRef(group: group, machineID: agent.machineID, path: path, cwd: agent.cwd)
                    let label = nonEmpty(artifact.label) ?? fileBasename(path)
                    addImage(DeliverableImage(id: "file:\(agent.machineID):\(path)", label: label, caption: nil,
                                              source: .machineFile(ref)))
                } else if let url = safeURL(artifact.url) {
                    let label = nonEmpty(artifact.label) ?? url.lastPathComponent.nilIfBlank ?? (url.host() ?? url.absoluteString)
                    addImage(DeliverableImage(id: "url:\(url.absoluteString)", label: label, caption: nil,
                                              source: .remoteURL(url)))
                }
            case "file":
                if let path = artifact.path, isAllowedMachinePath(path),
                   let agent = linkedAgent(machineID: artifact.machineID) {
                    let ref = FileRef(group: group, machineID: agent.machineID, path: path, cwd: agent.cwd)
                    let label = nonEmpty(artifact.label) ?? fileBasename(path)
                    addFile(DeliverableFile(id: "file:\(agent.machineID):\(path)", label: label, ref: ref))
                }
            case "pr":
                if let url = safeURL(artifact.url) {
                    let label = nonEmpty(artifact.label) ?? defaultPRLabel(for: url)
                    let status = observedBadge(state: artifact.observedState, build: nil)
                    addLink(DeliverableLink(id: deduplicationKey(for: url), kind: .pr, label: label, url: url,
                                            badge: status.badge, tone: status.tone))
                }
            case "deploy":
                if let url = safeURL(artifact.url) {
                    let label = nonEmpty(artifact.label) ?? url.host() ?? url.absoluteString
                    let build = nonEmpty(artifact.currentBuild) ?? nonEmpty(artifact.build)
                    let status = observedBadge(state: artifact.observedState, build: build)
                    addLink(DeliverableLink(id: deduplicationKey(for: url), kind: .deploy, label: label, url: url,
                                            badge: status.badge, tone: status.tone))
                }
            default:
                if let url = safeURL(artifact.url) {
                    let kind = classifyURL(url, hint: nil)
                    let label = nonEmpty(artifact.label) ?? defaultLabel(for: url, kind: kind)
                    addLink(DeliverableLink(id: deduplicationKey(for: url), kind: kind, label: label, url: url))
                }
            }
        }

        // 2. Sanitized visual evidence screenshots and links on the ask.
        if let visual = ask?.visualEvidence {
            for (index, screenshot) in visual.screenshots.prefix(maxVisualEvidenceScreenshots).enumerated() {
                let rejected = nonEmpty(screenshot.rejectedReason)
                guard !screenshot.unavailable, rejected == nil else { continue }
                let label = nonEmpty(screenshot.label) ?? nonEmpty(screenshot.caption) ?? String(localized: "Screenshot [To Verify]")
                if let hubPath = decisionImagePath(screenshot.imageURL, todoID: todo.id, fallbackManager: todo.manager) {
                    addImage(DeliverableImage(id: "hub:\(hubPath):\(index)", label: label,
                                              caption: nonEmpty(screenshot.caption), source: .hubPath(hubPath)))
                } else if let url = safeURL(screenshot.previewURL) {
                    addImage(DeliverableImage(id: "url:\(url.absoluteString)", label: label,
                                              caption: nonEmpty(screenshot.caption), source: .remoteURL(url)))
                }
            }
            for link in visual.links {
                if let item = cardLinkToDeliverable(link) { addLink(item) }
            }
        }

        // 3. Pull request facts on the todo (`pr_status`, `other_prs`, `pr_url`).
        let prFacts: [TodoPRStatus] = [todo.prStatus].compactMap { $0 } + (todo.otherPRs ?? [])
        for pr in prFacts {
            guard let url = safeURL(pr.url) else { continue }
            let state = pr.state == "merged" ? "merged" : (pr.conflicts ? "conflicts" : pr.state)
            let status = observedBadge(state: state, build: nil)
            addLink(DeliverableLink(id: deduplicationKey(for: url), kind: .pr, label: defaultPRLabel(for: url), url: url,
                                    badge: status.badge, tone: status.tone))
        }
        if let url = safeURL(todo.prURL) {
            addLink(DeliverableLink(id: deduplicationKey(for: url), kind: .pr, label: defaultPRLabel(for: url), url: url))
        }

        // 4. Labeled card links and legacy single links on ask / brief row / latest review.
        let labeledLinks = (ask?.links ?? []) + (row?.links ?? []) + (todo.supervision?.latestReview?.links ?? [])
        for link in labeledLinks {
            if let item = cardLinkToDeliverable(link) { addLink(item) }
        }
        for legacy in [ask?.link, row?.evidenceLink, todo.supervision?.latestReview?.link] {
            guard let url = safeURL(legacy) else { continue }
            let kind = classifyURL(url, hint: nil)
            addLink(DeliverableLink(id: deduplicationKey(for: url), kind: kind, label: defaultLabel(for: url, kind: kind), url: url))
        }

        return Deliverables(images: images, links: links, files: files)
    }

    // MARK: - Decision Visual Evidence (#38512)

    /// Projects `ask.visualEvidence` into bounded, validated screenshot tiles, metric rows, and links
    /// for ordinary decision cards (`DecisionRow`, `BriefAcceptRow`), kept out of SwiftUI `body` (P4).
    static func visualEvidence(todo: TodoItem, ask: TodoAsk?) -> VisualEvidenceSummary? {
        guard let visual = ask?.visualEvidence, visual.hasAny else { return nil }
        let screenshots: [VisualScreenshotItem] = visual.screenshots
            .prefix(maxVisualEvidenceScreenshots)
            .enumerated()
            .map { index, shot in
                let label = nonEmpty(shot.label) ?? String(localized: "Screenshot [To Verify]")
                let caption = nonEmpty(shot.caption)
                let rejected = nonEmpty(shot.rejectedReason)
                if shot.unavailable || rejected != nil {
                    return VisualScreenshotItem(
                        id: "unavailable:\(index):\(label)",
                        label: label,
                        caption: caption,
                        image: nil,
                        unavailable: true,
                        rejectedReason: rejected
                    )
                }
                if let hubPath = decisionImagePath(shot.imageURL, todoID: todo.id, fallbackManager: todo.manager) {
                    let img = DeliverableImage(
                        id: "hub:\(hubPath):\(index)",
                        label: label,
                        caption: caption,
                        source: .hubPath(hubPath)
                    )
                    return VisualScreenshotItem(
                        id: img.id,
                        label: label,
                        caption: caption,
                        image: img,
                        unavailable: false,
                        rejectedReason: nil
                    )
                }
                if let url = safeURL(shot.previewURL) {
                    let img = DeliverableImage(
                        id: "url:\(url.absoluteString):\(index)",
                        label: label,
                        caption: caption,
                        source: .remoteURL(url)
                    )
                    return VisualScreenshotItem(
                        id: img.id,
                        label: label,
                        caption: caption,
                        image: img,
                        unavailable: false,
                        rejectedReason: nil
                    )
                }
                return VisualScreenshotItem(
                    id: "unavailable:\(index):\(label)",
                    label: label,
                    caption: caption,
                    image: nil,
                    unavailable: true,
                    rejectedReason: nil
                )
            }

        let metrics: [VisualMetricItem] = visual.metrics.enumerated().compactMap { index, row in
            let name = nonEmpty(row.metric) ?? ""
            let before = nonEmpty(row.before) ?? ""
            let after = nonEmpty(row.after) ?? ""
            guard !name.isEmpty || !before.isEmpty || !after.isEmpty else { return nil }
            let comparison: String
            if !before.isEmpty && !after.isEmpty {
                comparison = "\(before) → \(after)"
            } else if !after.isEmpty {
                comparison = after
            } else {
                comparison = before
            }
            return VisualMetricItem(
                id: "metric:\(index):\(name)",
                metric: name,
                comparison: comparison,
                delta: nonEmpty(row.delta),
                tone: metricTone(row.status)
            )
        }

        let links = visual.links.filter { safeURL($0.url) != nil }
        let summary = VisualEvidenceSummary(screenshots: screenshots, metrics: metrics, links: links)
        return summary.isEmpty ? nil : summary
    }

    /// Returns true only when both briefing and live ask carry non-empty timestamps for the exact same round.
    /// Prevents legacy briefings without `asked_at` from attaching a later round's live visual evidence.
    static func matchesBriefRound(rowAskedAt: String?, liveAskedAt: String?) -> Bool {
        guard let a = nonEmpty(rowAskedAt), let b = nonEmpty(liveAskedAt) else { return false }
        if a == b { return true }
        guard let dateA = JSON.parseDate(a), let dateB = JSON.parseDate(b) else { return false }
        return dateA == dateB
    }

    private static let maxDecisionImagePathLength = 2048
    private static let maxSafeDecisionImageIndex: UInt64 = 9_007_199_254_740_991

    /// Strictly validates a Hub-relative decision screenshot path (`/api/v1/(tasks|todos)/<todoID>/images/decision-<RFC3339Nano>-<index>(?manager=<id>)?`).
    /// Returns the normalized relative path with `?manager=` attached when applicable, or `nil` when invalid/foreign.
    static func decisionImagePath(_ raw: String?, todoID: String, fallbackManager: String?) -> String? {
        guard let trimmed = nonEmpty(raw), trimmed.count <= maxDecisionImagePathLength else { return nil }
        guard isValidDecisionTodoID(todoID) else { return nil }
        if trimmed.contains("//") || trimmed.contains("\\") || trimmed.contains("#") { return nil }
        if trimmed.unicodeScalars.contains(where: { $0.value <= 0x20 || $0.value == 0x7F }) { return nil }

        let parts = trimmed.split(separator: "?", omittingEmptySubsequences: false)
        guard parts.count <= 2 else { return nil }
        let pathPart = String(parts[0])
        var managerFromQuery: String?
        if parts.count == 2 {
            let query = String(parts[1])
            guard query.hasPrefix("manager=") else { return nil }
            let candidate = String(query.dropFirst("manager=".count))
            guard isValidManagerID(candidate) else { return nil }
            managerFromQuery = candidate
        }

        let segments = pathPart.split(separator: "/", omittingEmptySubsequences: false)
        // Expect ["", "api", "v1", "todos"|"tasks", "<encodedTodoID>", "images", "decision-..."]
        guard segments.count == 7,
              segments[0].isEmpty,
              segments[1] == "api",
              segments[2] == "v1",
              segments[3] == "todos" || segments[3] == "tasks",
              segments[5] == "images" else { return nil }
        let encodedID = String(segments[4])
        guard !encodedID.isEmpty, encodedID != ".", encodedID != "..",
              !encodedID.lowercased().contains("%2f"),
              !encodedID.lowercased().contains("%5c"),
              !encodedID.lowercased().contains("%00"),
              let decodedID = encodedID.removingPercentEncoding,
              isValidDecisionTodoID(decodedID),
              decodedID == todoID else { return nil }

        let imageID = String(segments[6])
        guard isValidDecisionImageID(imageID) else { return nil }

        let effectiveManager = managerFromQuery ?? nonEmpty(fallbackManager).flatMap { isValidManagerID($0) ? $0 : nil }
        if let effectiveManager {
            return "\(pathPart)?manager=\(effectiveManager)"
        }
        return pathPart
    }

    /// Strict ASCII task ID grammar matching Web `DECISION_IMAGE_ID_RE` (`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`).
    private static func isValidDecisionTodoID(_ raw: String) -> Bool {
        let scalars = Array(raw.unicodeScalars)
        guard !scalars.isEmpty, scalars.count <= 64 else { return false }
        let first = scalars[0].value
        let firstOK = (first >= 0x41 && first <= 0x5A)
            || (first >= 0x61 && first <= 0x7A)
            || (first >= 0x30 && first <= 0x39)
        guard firstOK else { return false }
        return scalars.allSatisfy { s in
            let v = s.value
            return (v >= 0x41 && v <= 0x5A)
                || (v >= 0x61 && v <= 0x7A)
                || (v >= 0x30 && v <= 0x39)
                || v == 0x5F || v == 0x2D
        }
    }

    private static func isASCIIDigits(_ slice: Substring) -> Bool {
        !slice.isEmpty && slice.unicodeScalars.allSatisfy { $0.value >= 0x30 && $0.value <= 0x39 }
    }

    private static func isValidManagerID(_ raw: String) -> Bool {
        guard !raw.isEmpty, raw.count <= 32, let first = raw.unicodeScalars.first else { return false }
        guard first.value >= 0x61 && first.value <= 0x7A else { return false }
        return raw.unicodeScalars.allSatisfy { scalar in
            (scalar.value >= 0x61 && scalar.value <= 0x7A)
                || (scalar.value >= 0x30 && scalar.value <= 0x39)
                || scalar.value == 0x2D
        }
    }

    private static func isValidDecisionImageID(_ imageID: String) -> Bool {
        guard imageID.hasPrefix("decision-") else { return false }
        let rest = imageID.dropFirst("decision-".count)
        guard let zDash = rest.range(of: "Z-") else { return false }
        let indexSlice = rest[zDash.upperBound...]
        guard isASCIIDigits(indexSlice) else { return false }
        if indexSlice.count > 1 && indexSlice.first == "0" { return false }
        guard let indexValue = UInt64(indexSlice), indexValue <= maxSafeDecisionImageIndex else { return false }
        let timestampPart = String(rest[..<zDash.lowerBound]) + "Z"
        // Expect YYYY-MM-DDTHH:MM:SS(.nnnnnnnnn)?Z with valid UTC calendar date and no empty segments.
        let isoParts = timestampPart.split(separator: "T", omittingEmptySubsequences: false)
        guard isoParts.count == 2 else { return false }
        let dateParts = isoParts[0].split(separator: "-", omittingEmptySubsequences: false)
        guard dateParts.count == 3,
              dateParts[0].count == 4, dateParts[1].count == 2, dateParts[2].count == 2,
              isASCIIDigits(dateParts[0]), isASCIIDigits(dateParts[1]), isASCIIDigits(dateParts[2]),
              let year = Int(dateParts[0]), let month = Int(dateParts[1]), let day = Int(dateParts[2]),
              year >= 1970, (1...12).contains(month) else { return false }
        let maxDay: Int = switch month {
        case 1, 3, 5, 7, 8, 10, 12: 31
        case 4, 6, 9, 11: 30
        case 2: ((year % 4 == 0 && year % 100 != 0) || year % 400 == 0) ? 29 : 28
        default: 0
        }
        guard (1...maxDay).contains(day) else { return false }
        var timePart = String(isoParts[1])
        guard timePart.hasSuffix("Z") else { return false }
        timePart.removeLast()
        let fracSplit = timePart.split(separator: ".", omittingEmptySubsequences: false)
        guard fracSplit.count <= 2 else { return false }
        if fracSplit.count == 2 {
            let frac = fracSplit[1]
            guard (1...9).contains(frac.count), isASCIIDigits(frac) else { return false }
        }
        let clockParts = fracSplit[0].split(separator: ":", omittingEmptySubsequences: false)
        guard clockParts.count == 3,
              clockParts[0].count == 2, clockParts[1].count == 2, clockParts[2].count == 2,
              isASCIIDigits(clockParts[0]), isASCIIDigits(clockParts[1]), isASCIIDigits(clockParts[2]),
              let hour = Int(clockParts[0]), let minute = Int(clockParts[1]), let second = Int(clockParts[2]),
              (0...23).contains(hour), (0...59).contains(minute), (0...59).contains(second) else { return false }
        return true
    }

    private static func metricTone(_ status: String?) -> DeliverableLink.Tone {
        switch status?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() {
        case "improved", "pass": .positive
        case "regressed", "fail": .danger
        case "warn": .caution
        default: .neutral
        }
    }

    // MARK: - Criteria Summary

    static func criteriaSummary(_ supervision: TaskSupervision?) -> CriteriaSummary? {
        guard let supervision else { return nil }
        let items = supervision.checklist
        guard !items.isEmpty else { return nil }
        let counted = items.filter { $0.mark != .unchecked }
        let met = counted.filter { $0.mark == .met }.count
        return CriteriaSummary(items: items, metCount: met, totalCount: counted.count)
    }

    // MARK: - Return Routing & Normalization

    static func returnRoute(todo: TodoItem, ask: TodoAsk?, features: Set<String>) -> ReturnRoute? {
        _ = features
        guard let origin = nonEmpty(todo.origin) else { return nil }
        if let ask, !ask.askedAt.isEmpty, nonEmpty(ask.outcome) == nil {
            return .verificationFeedback(conversation: origin, askedAt: ask.askedAt)
        }
        return .taskFeedback(conversation: origin)
    }

    /// Normalizes optional Return feedback: uses `fallback` when blank and clamps to the server's 1000-character limit.
    static func normalizedReason(_ raw: String, fallback: String) -> String {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        let effective = trimmed.isEmpty ? fallback.trimmingCharacters(in: .whitespacesAndNewlines) : trimmed
        if effective.count <= maxReturnReasonLength { return effective }
        return String(effective.prefix(maxReturnReasonLength))
    }

    // MARK: - Private Helpers

    private static func uniqueArtifacts(_ all: [TaskSupervision.Artifact]) -> [TaskSupervision.Artifact] {
        var order: [String] = []
        var byKey: [String: TaskSupervision.Artifact] = [:]
        for artifact in all {
            let key: String
            if let url = safeURL(artifact.url), isRepositoryItemPath(url.path) {
                key = deduplicationKey(for: url)
            } else {
                key = [
                    artifact.kind,
                    artifact.machineID ?? "",
                    artifact.path ?? "",
                    artifact.url ?? "",
                    artifact.build ?? "",
                    artifact.kind == "deploy" ? (artifact.headOID ?? "") : "",
                ].joined(separator: "\u{1F}")
            }
            if let existing = byKey[key] {
                let incomingMerged = artifact.observedState == "merged"
                let existingMerged = existing.observedState == "merged"
                let incomingTime = artifact.observedAt.flatMap(JSON.parseDate) ?? .distantPast
                let existingTime = existing.observedAt.flatMap(JSON.parseDate) ?? .distantPast
                if (!existingMerged && incomingMerged) || (incomingTime > existingTime && (!existingMerged || incomingMerged)) {
                    byKey[key] = artifact
                }
            } else {
                order.append(key)
                byKey[key] = artifact
            }
        }
        return order.compactMap { byKey[$0] }
    }

    private static func cardLinkToDeliverable(_ link: TodoCardLink) -> DeliverableLink? {
        guard let url = safeURL(link.url) else { return nil }
        let kind = classifyURL(url, hint: link.kind)
        let label = nonEmpty(link.label) ?? defaultLabel(for: url, kind: kind)
        return DeliverableLink(id: deduplicationKey(for: url), kind: kind, label: label, url: url)
    }

    private static func safeURL(_ raw: String?) -> URL? {
        guard let validated = Elicitation.urlTarget(raw), let url = URL(string: validated) else { return nil }
        return url
    }

    private static func deduplicationKey(for url: URL) -> String {
        if let pr = normalizedPRPath(url) { return pr }
        return url.absoluteString
    }

    private static func normalizedPRPath(_ url: URL) -> String? {
        guard let host = url.host()?.lowercased(), !host.isEmpty else { return nil }
        let segments = url.pathComponents.filter { $0 != "/" }
        for index in segments.indices {
            let part = segments[index].lowercased()
            guard (part == "pull" || part == "merge_requests" || part == "issues"),
                  index + 1 < segments.count,
                  segments[index + 1].allSatisfy(\.isNumber) else { continue }
            let prefix = segments[0...(index + 1)].joined(separator: "/").lowercased()
            return "\(host)/\(prefix)"
        }
        return nil
    }

    private static func isRepositoryItemPath(_ path: String) -> Bool {
        let segments = path.split(separator: "/")
        for index in segments.indices {
            let part = segments[index].lowercased()
            if (part == "pull" || part == "merge_requests" || part == "issues"),
               index + 1 < segments.count,
               segments[index + 1].allSatisfy(\.isNumber) {
                return true
            }
        }
        return false
    }

    private static func prNumber(for url: URL) -> String? {
        let segments = url.pathComponents.filter { $0 != "/" }
        for index in segments.indices {
            let part = segments[index].lowercased()
            if (part == "pull" || part == "merge_requests"),
               index + 1 < segments.count,
               segments[index + 1].allSatisfy(\.isNumber) {
                return segments[index + 1]
            }
        }
        return nil
    }

    private static func defaultPRLabel(for url: URL) -> String {
        if let number = prNumber(for: url) { return "PR #\(number)" }
        return url.host() ?? url.absoluteString
    }

    private static func defaultLabel(for url: URL, kind: DeliverableLink.Kind) -> String {
        switch kind {
        case .pr: defaultPRLabel(for: url)
        case .deploy, .doc, .link: url.host() ?? url.absoluteString
        }
    }

    private static func classifyURL(_ url: URL, hint: TodoCardLinkKind?) -> DeliverableLink.Kind {
        if prNumber(for: url) != nil { return .pr }
        switch hint {
        case .preview?, .dashboard?: return .deploy
        case .report?, .diff?, .recording?: return .doc
        case .unknown(let raw)?:
            let lower = raw.lowercased()
            if lower == "pr" || lower == "pull_request" { return .pr }
            if lower == "deploy" || lower == "deployment" { return .deploy }
            if lower == "doc" || lower == "docs" { return .doc }
            return .link
        case nil:
            let path = url.path.lowercased()
            if path.hasSuffix(".md") || path.contains("/docs/") || path.contains("/wiki/") { return .doc }
            return .link
        }
    }

    private static func observedBadge(state: String?, build: String?) -> (badge: String?, tone: DeliverableLink.Tone) {
        switch state?.lowercased() {
        case "merged": return (String(localized: "Merged [To Verify]"), .positive)
        case "included": return (String(localized: "Live [To Verify]"), .positive)
        case "review", "open": return (String(localized: "In review [To Verify]"), .caution)
        case "conflicts": return (String(localized: "Conflicts [To Verify]"), .danger)
        case "not_in": return (String(localized: "Not live [To Verify]"), .caution)
        case "closed": return (String(localized: "Closed [To Verify]"), .neutral)
        default:
            if let build { return (build, .neutral) }
            return (nil, .neutral)
        }
    }

    private static func isAllowedMachinePath(_ path: String) -> Bool {
        if path.hasPrefix("/") { return true }
        // Windows drive path (e.g. C:\foo or C:/foo) or UNC path (\\server\share)
        let chars = Array(path)
        if chars.count >= 3, chars[0].isASCII, chars[0].isLetter, chars[1] == ":", (chars[2] == "\\" || chars[2] == "/") {
            return true
        }
        if path.hasPrefix("\\\\"), path.count > 4 { return true }
        return false
    }

    private static func fileBasename(_ path: String) -> String {
        let normalized = path.replacingOccurrences(of: "\\", with: "/")
        return normalized.split(separator: "/").last.map(String.init) ?? path
    }

    private static func nonEmpty(_ value: String?) -> String? {
        guard let trimmed = value?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else { return nil }
        return trimmed
    }
}

private nonisolated extension String {
    var nilIfBlank: String? {
        let trimmed = trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty ? nil : trimmed
    }
}

/// Inline Return state machine for To Verify (`user_check`) cards (#23511).
/// Keyed by `(group, todoID, round)` so collapsing/scrolling a tray row keeps any in-flight state, draft, or result.
@MainActor @Observable final class ToVerifyReturnActions {
    enum Outcome: Equatable, Sendable {
        case busy
        /// Returned cleanly; `delivered == false` when the return was recorded but Agent delivery failed.
        case returned(delivered: Bool)
        /// 409 on a verification round that was already handled elsewhere.
        case alreadyHandled
        /// Network / hub error; draft stays intact for retry.
        case failed(String)

        var isSettled: Bool {
            switch self {
            case .returned, .alreadyHandled: true
            case .busy, .failed: false
            }
        }
    }

    static let shared = ToVerifyReturnActions()

    private(set) var opened: Set<String> = []
    private(set) var drafts: [String: String] = [:]
    private(set) var outcomes: [String: Outcome] = [:]

    @ObservationIgnored private let sendVerificationFeedback: @MainActor (_ conversation: String, _ todoID: String,
                                                                          _ askedAt: String, _ text: String, _ group: String) async throws -> Void
    @ObservationIgnored private let sendTaskFeedback: @MainActor (_ conversation: String, _ todoID: String,
                                                                  _ text: String, _ group: String) async throws -> Void
    @ObservationIgnored private let reloadTodos: @MainActor () -> Void

    init(
        sendVerificationFeedback: @escaping @MainActor (_ conversation: String, _ todoID: String,
                                                        _ askedAt: String, _ text: String, _ group: String) async throws -> Void = { conversation, todoID, askedAt, text, group in
            guard let api = AppModel.shared.api(group)?.manager(TodoStore.shared.named(todoID)) else {
                throw APIError(status: 0, message: String(localized: "Not connected to a hub [Todo Store 04f822]"))
            }
            _ = try await api.route(conversation: conversation, todoID: todoID, text: text, askedAt: askedAt, opID: UUID(), verification: true)
        },
        sendTaskFeedback: @escaping @MainActor (_ conversation: String, _ todoID: String,
                                                _ text: String, _ group: String) async throws -> Void = { conversation, todoID, text, group in
            guard let api = AppModel.shared.api(group)?.manager(TodoStore.shared.named(todoID)) else {
                throw APIError(status: 0, message: String(localized: "Not connected to a hub [Todo Store 04f822]"))
            }
            _ = try await api.route(conversation: conversation, todoID: todoID, text: text, askedAt: nil, opID: UUID(), verification: false)
        },
        reloadTodos: @escaping @MainActor () -> Void = { TasksStore.shared.reloadTodos() }
    ) {
        self.sendVerificationFeedback = sendVerificationFeedback
        self.sendTaskFeedback = sendTaskFeedback
        self.reloadTodos = reloadTodos
    }

    nonisolated static func key(todoID: String, round: String?, group: String) -> String {
        "\(group)|return|\(todoID)|\(round ?? "")"
    }

    func isOpen(_ key: String) -> Bool { opened.contains(key) }
    func draft(_ key: String) -> String { drafts[key] ?? "" }
    func outcome(_ key: String) -> Outcome? { outcomes[key] }
    func isBusy(_ key: String) -> Bool { outcomes[key] == .busy }
    func isSettled(_ key: String) -> Bool { outcomes[key]?.isSettled == true }

    func open(_ key: String) {
        guard !isSettled(key) else { return }
        opened.insert(key)
    }

    func cancel(_ key: String) {
        guard !isBusy(key) else { return }
        opened.remove(key)
        if case .failed? = outcomes[key] { outcomes[key] = nil }
    }

    func setDraft(_ text: String, for key: String) {
        drafts[key] = text.isEmpty ? nil : text
        if case .failed? = outcomes[key] { outcomes[key] = nil }
    }

    func submit(key: String, todoID: String, group: String, route: ToVerifyPresentation.ReturnRoute,
                defaultReason: String = String(localized: "Returned for rework — please review and update. [To Verify]")) async {
        guard !isBusy(key), !isSettled(key) else { return }
        let rawDraft = draft(key).trimmingCharacters(in: .whitespacesAndNewlines)
        let reason = ToVerifyPresentation.normalizedReason(rawDraft, fallback: defaultReason)
        outcomes[key] = .busy
        do {
            switch route {
            case .verificationFeedback(let conversation, let askedAt):
                let text = rawDraft.isEmpty
                    ? reason
                    : String(localized: "Please rework this task based on my feedback: \(reason) [To Verify]")
                try await sendVerificationFeedback(conversation, todoID, askedAt, text, group)
                outcomes[key] = .returned(delivered: true)
            case .taskFeedback(let conversation):
                let text = rawDraft.isEmpty
                    ? reason
                    : String(localized: "Please rework this task based on my feedback: \(reason) [To Verify]")
                try await sendTaskFeedback(conversation, todoID, text, group)
                outcomes[key] = .returned(delivered: true)
            }
            drafts[key] = nil
            opened.remove(key)
            Haptics.success()
            reloadTodos()
        } catch let error as APIError where error.status == 409 {
            outcomes[key] = .alreadyHandled
            drafts[key] = nil
            opened.remove(key)
            reloadTodos()
        } catch {
            Haptics.error()
            outcomes[key] = .failed(String(localized: "Couldn't return: \(error.localizedDescription) [To Verify]"))
        }
    }
}
