import SwiftUI
import Testing
import UIKit
@testable import Persona

/// The shell composer's model button (#1091): the short model names and "model · effort".
@MainActor
struct ComposerModesTitleTests {
    @Test func shortModelNames() {
        #expect(SessionModes.modelName("claude-opus-5-5") == "Opus 5.5")
        #expect(SessionModes.modelName("claude-sonnet-4-5-20250929") == "Sonnet 4.5")
        #expect(SessionModes.modelName("claude-haiku-5-5") == "Haiku 5.5")
        #expect(SessionModes.modelName("claude-fable-5-1") == "Fable 5.1")
        #expect(SessionModes.modelName("opus") == "Opus")
        #expect(SessionModes.modelName("opus[1m]") == "Opus")
        #expect(SessionModes.modelName("claude-opus-5-5[1m]") == "Opus 5.5")
        #expect(SessionModes.modelName("claude-fable-5-2[1m]") == "Fable 5.2")
        #expect(SessionModes.modelName("claude-sonnet-5-5[1m]") == "Sonnet 5.5")
        #expect(SessionModes.modelName("claude-opus-5-5-20260101") == "Opus 5.5")
        #expect(SessionModes.modelName("claude-3-5-sonnet-20241022") == "Sonnet 3.5")
        #expect(SessionModes.modelName("openai/gpt-5.5") == "GPT-5.5")
        #expect(SessionModes.modelName("") == nil)
        #expect(SessionModes.modelName(nil) == nil)
    }

    @Test(arguments: [
        ("gpt-6.1-sol", "GPT-6.1 Sol"),
        ("gpt-6.1", "GPT-6.1"),
        ("openai/gpt-6.1-sol", "GPT-6.1 Sol"),
        ("GPT-6.1-SOL", "GPT-6.1 Sol"),
        ("gpt-5.5-codex", "GPT-5.5 Codex"),
        ("gpt-5.5-mini", "GPT-5.5 Mini"),
        ("gpt-4o-mini", "GPT-4o Mini"),
        ("gpt-6.1-sol-codex-mini-preview-2026-11-05", "GPT-6.1 Sol Codex Mini Preview 2026 11 05"),
        ("gpt-6.1-sol[1m]", "GPT-6.1 Sol"),
        ("gpt-", "GPT"),
        ("gpt--6.1", "GPT 6.1"),
        ("my-gpt-6.1-sol", "My GPT 6.1 Sol"),
        ("glm-5.3", "GLM 5.3"),
        ("deepseek-v4", "DeepSeek V4")
    ])
    func gptDisplayNames(raw: String, expected: String) {
        #expect(SessionModes.modelName(raw) == expected)
        #expect(SessionModes.composerTitle(model: SessionModes.modelName(raw), effort: "高")?.spoken == "\(expected) 高")
    }

    @Test(arguments: [
        ("gemini-4-carbon-high", "Gemini 4 Carbon"),
        ("gemini-4-neon-xhigh", "Gemini 4 Neon"),
        ("gemini-3.8-flash-medium", "Gemini 3.8 Flash"),
        ("gemini-4-carbon-low", "Gemini 4 Carbon"),
        ("gemini-4-neon-max", "Gemini 4 Neon"),
        ("google/GEMINI-4-CARBON", "Gemini 4 Carbon"),
        ("gemini-pro-orchestrator", "Gemini Pro Orchestrator"),
        ("gemini-pro-orchestrator-neon", "Gemini Pro Orchestrator Neon"),
        ("gemini-pro-orchestrator-neon-high", "Gemini Pro Orchestrator Neon"),
        ("gemini-4-flash-high-preview", "Gemini 4 Flash High Preview"),
        ("gemini--4", "Gemini 4"),
        ("Gemini 4 Carbon", "Gemini 4 Carbon")
    ])
    func geminiDisplayNames(raw: String, expected: String) {
        let model = SessionModes.modelName(raw)
        #expect(model == expected)
        #expect(SessionModes.composerTitle(model: model, effort: "High")?.spoken == "\(expected) High")
    }

    @Test func emptyAndUnknownNames() {
        #expect(SessionModes.modelName("   ") == nil)
        #expect(SessionModes.modelName("unknown-model") == "Unknown Model")
        #expect(SessionModes.composerTitle(model: SessionModes.modelName(""), effort: "高")?.spoken == "思考 高")
        #expect(SessionModes.composerTitle(model: SessionModes.modelName(nil), effort: nil) == nil)
    }

    @Test func titles() {
        #expect(SessionModes.composerTitle(model: "Opus 5.5", effort: "高") == .init(model: "Opus 5.5", effort: "高"))
        #expect(SessionModes.composerTitle(model: "Opus 5.5", effort: "高")?.spoken == "Opus 5.5 高") // no 「·」 (#1117)
        #expect(SessionModes.composerTitle(model: "gpt-5.5", effort: nil) == .init(model: "gpt-5.5"))
        #expect(SessionModes.composerTitle(model: "gpt-5.5", effort: nil)?.spoken == "gpt-5.5")
        #expect(SessionModes.composerTitle(model: nil, effort: "很高") == .init(model: "思考", effort: "很高"))
        #expect(SessionModes.composerTitle(model: nil, effort: nil) == nil)
    }

    @Test(arguments: [
        ("Gemini 4 Neon", "Neon"),
        ("Gemini 4 Carbon", "Carbon"),
        ("Gemini 3.8 Flash", "3.8 Flash"),
        ("Gemini Pro Orchestrator Neon", "Orchestrator Neon"),
        ("GPT-6.2 Sol", "6.2 Sol"),
        ("GPT-6.1 Terra", "6.1 Terra"),
        ("Doubao Seed 1.6 Thinking", "Seed 1.6"),
        ("DeepSeek V4", "DS V4"),
        ("Kimi K2.5 Thinking", "K2.5"),
        ("MiniMax M2.5 Highspeed", "M2.5"),
        ("Default (recommended)", "Default"),
        ("Opus 5.5", nil),
        ("Seed Ultrafast", nil),
        ("GPT-5.5", nil),
        ("GLM 5.3", nil),
        ("Default", nil),
        ("Reading", nil),
    ])
    func composerTitleCompactCandidates(full: String, expectedCompact: String?) {
        let title = SessionModes.composerTitle(model: full, effort: "高")
        #expect(title?.model == full)
        #expect(title?.compactModel == expectedCompact)
        // Spoken VoiceOver label always keeps the full model name.
        #expect(title?.spoken == "\(full) 高")
    }

    @Test func composerModelLabelAdaptsToAvailableWidth() throws {
        let adaptive = try #require(SessionModes.composerTitle(model: "Gemini 4 Neon", effort: "高"))
        #expect(adaptive.compactModel == "Neon")
        let fullOnly = SessionModes.ComposerTitle(model: "Gemini 4 Neon", effort: "高", compactModel: nil)
        let compactOnly = SessionModes.ComposerTitle(model: "Neon", effort: "高", compactModel: nil)

        // Wide width: renders identically to the full-name label.
        let wideAdaptive = try renderLabel(adaptive, width: 240)
        let wideFull = try renderLabel(fullOnly, width: 240)
        let wideCompact = try renderLabel(compactOnly, width: 240)
        #expect(wideAdaptive == wideFull, "wide width must keep full model name")
        #expect(wideAdaptive != wideCompact, "wide width must not prematurely switch to compact name")

        // Narrow width where the full model name with the effort overflows but the compact one fits: renders identically to compact.
        let narrowAdaptive = try renderLabel(adaptive, width: 105)
        let narrowCompact = try renderLabel(compactOnly, width: 105)
        let narrowFull = try renderLabel(fullOnly, width: 105)
        #expect(narrowAdaptive == narrowCompact, "narrow width must switch to compact model name")
        #expect(narrowAdaptive != narrowFull, "narrow width must not truncate full model name mid-word")

        // Very narrow width where even the compact name with the effort cannot fit: falls back to compact with trailing truncation.
        let tinyAdaptive = try renderLabel(adaptive, width: 64)
        let tinyCompact = try renderLabel(compactOnly, width: 64)
        #expect(tinyAdaptive == tinyCompact, "ultra-narrow width must truncate compact name rather than full name")
    }

    @Test func menuIslandAdaptiveModelLabelSwitchesAndKeepsVoiceOverFullName() async throws {
        let adaptive = try #require(SessionModes.composerTitle(model: "Gemini 4 Neon", effort: "高"))
        let menu = ComposerModesMenu(title: adaptive, disclosure: true, items: StaticMenuItems())

        // Simulate MenuIsland sizing inside ComposerBoxLayout:
        // 1. Wide proposal: MenuIsland fits the full name, "Gemini 4 Neon", with the effort.
        // 2. Narrow proposal: MenuIsland shrinks to fit "Neon" with the effort instead of clipping "Gemini 4 N...".
        let island = MenuIsland(content: menu)
        let host = UIHostingController(rootView: island)
        host.safeAreaRegions = []
        host.view.backgroundColor = .clear

        let wideFit = host.sizeThatFits(in: CGSize(width: 240, height: 60))
        let narrowFit = host.sizeThatFits(in: CGSize(width: 110, height: 60))
        #expect(wideFit.width > 120, "wide proposal should measure full model name width")
        #expect(narrowFit.width <= 110, "narrow proposal should fit compact model name within offered width")
        #expect(narrowFit.width < wideFit.width - 20, "compact switch should significantly reduce pill width")

        // Spoken accessibility value remains the full model name + effort.
        #expect(adaptive.spoken == "Gemini 4 Neon 高")
    }

    @Test func starterLauncherLegacyDefaultMatchesAnEmptyModel() {
        let modes = StarterComposer.ShellModes(launcher: .constant("old"), launcherModel: .constant(nil), mode: .constant(""), effort: .constant(""))
        let app = AppModel()
        let legacy = StarterModesMenu.title(modes: modes, launchers: [Launcher(name: "old", model: "默认")], model: app)
        #expect(legacy == StarterModesMenu.title(modes: modes, launchers: [Launcher(name: "old")], model: app))
        #expect(legacy?.model != "默认")
        let explicit = StarterModesMenu.title(modes: modes, launchers: [Launcher(name: "old", model: "claude-opus-5-5")], model: app)
        #expect(explicit?.model == "Opus 5.5")
    }

    private func renderLabel(_ title: SessionModes.ComposerTitle, width: CGFloat) throws -> Data {
        let view = ComposerModelLabel(title: title, disclosure: true, compact: false)
            .frame(maxWidth: width, alignment: .trailing)
            .frame(width: width, height: 48, alignment: .trailing)
            .background(Color.white)
            .environment(\.colorScheme, .light)
        let renderer = ImageRenderer(content: view)
        renderer.scale = 2
        return try #require(renderer.uiImage?.pngData())
    }
}

private struct StaticMenuItems: View, Equatable {
    nonisolated static func == (_: Self, _: Self) -> Bool { true }
    var body: some View { EmptyView() }
}
