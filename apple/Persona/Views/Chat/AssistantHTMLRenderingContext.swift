import SwiftUI

/// Assistant-only execution context. Extension pages never receive this environment and do not run HTML.
struct AssistantHTMLRenderingContext {
    var cardID: String = ""
    var version: Int64
    var fallback: String?
    var answered: Bool
    var replyConsumed: Bool = false
    var enabled: Bool
    var bridgeAvailable: Bool
    var displayMode: String? = nil
    var density: VisualAnswersDensity = .auto
    var intelligentUIV1: Bool = false
    var isStreaming: Bool = false
    var onRequest: (HTMLCardRequest, String, Int64) async -> Bool
    var liveState: ((String?, ExtensionV14ItemLocation?) -> HTMLFullscreenItem.AssistantCard.LiveState?)? = nil
}

extension EnvironmentValues {
    @Entry var assistantHTMLRendering: AssistantHTMLRenderingContext? = nil
}
