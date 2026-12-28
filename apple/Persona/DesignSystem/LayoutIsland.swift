import BeautifulUI
import SwiftUI

import UIKit

/// A piece of a page laid out on its own: in a hosting controller of its own, so what changes inside it (a text field
/// gaining a character) does not lay out the page around it. In the page's own view graph every keystroke in the chat's
/// composer laid the whole window out again from the root, the chat list re-measuring its visible rows on the way
/// (about 10 ms a character on the simulator, docs/operations/testing.md「Persona page」). The page only hears from it
/// when its height changes (a new line, a chip above the field): the content measures itself and reports the height,
/// which the page keeps as the island's fixed height.
///
/// What the content draws outside its own frame (a menu hanging above it) shows but takes no touches: the hosting
/// view only hit-tests inside its bounds, and taps there land on the page below. Such content stays out of an island.
///
/// `Content` is Equatable: the page hands it in again on every update, and only a different value reaches the island.
/// The page's environment goes in value by value (`IslandEnvironment`), not whole: `.environment(\.self, …)` also
/// replaced the island's own hosting entries (the root view it renders into, its hosting controller) with the page's,
/// and in a chat (inside the navigation stack's hosting controller) everything in the island was out of the
/// accessibility tree: the composer's field, + and send, for VoiceOver and the UI tests alike (#995, #1006).
struct LayoutIsland<Content: View & Equatable>: View {
    let content: Content
    /// The content's own height, as it last reported it (nil until it has).
    @State private var height: CGFloat?
    @Environment(\.colorScheme) private var colorScheme

    var body: some View {
        IslandHost(content: content, colorScheme: colorScheme) { h in if h != height { height = h } }
            .frame(height: height)
    }
}

/// Zero-frame helper view that watches its attached `UIWindow`'s `UITraitUserInterfaceStyle` so nested
/// `UIHostingController` islands always track live light/dark transitions (including Control Center toggles,
/// `ColorSchemeChoice.apply()` overrides, and background app-switcher snapshots, #4496) even when SwiftUI
/// skips `updateUIViewController`.
private final class IslandWindowStyleObserver: UIView {
    var onStyleChange: ((UIUserInterfaceStyle) -> Void)?
    private weak var watchedWindow: UIWindow?
    private var watchRegistration: UITraitChangeRegistration?

    override init(frame: CGRect) {
        super.init(frame: frame)
        isHidden = true
        isUserInteractionEnabled = false
        backgroundColor = .clear
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) { fatalError("init(coder:) has not been implemented") }

    override func didMoveToWindow() {
        super.didMoveToWindow()
        attach(to: window)
    }

    func attach(to nextWindow: UIWindow?) {
        if nextWindow !== watchedWindow {
            if let registration = watchRegistration, let previous = watchedWindow {
                previous.unregisterForTraitChanges(registration)
            }
            watchedWindow = nextWindow
            watchRegistration = nextWindow?.registerForTraitChanges([UITraitUserInterfaceStyle.self]) { [weak self] (win: UIWindow, _) in
                self?.onStyleChange?(win.traitCollection.userInterfaceStyle)
            }
        }
        if let style = nextWindow?.traitCollection.userInterfaceStyle, style != .unspecified {
            onStyleChange?(style)
        }
    }
}

private struct IslandHost<Content: View & Equatable>: UIViewControllerRepresentable {
    let content: Content
    let colorScheme: ColorScheme
    let measured: (CGFloat) -> Void

    final class Coordinator {
        weak var host: UIHostingController<AnyView>?
        var makeRoot: ((ColorScheme) -> AnyView)?
        var appliedStyle: UIUserInterfaceStyle = .unspecified
        let observer = IslandWindowStyleObserver(frame: .zero)

        func applyWindowStyle(_ style: UIUserInterfaceStyle) {
            guard style != .unspecified, style != appliedStyle, let host else { return }
            appliedStyle = style
            if host.overrideUserInterfaceStyle != style { host.overrideUserInterfaceStyle = style }
            if host.view.overrideUserInterfaceStyle != style { host.view.overrideUserInterfaceStyle = style }
            if let makeRoot {
                host.rootView = makeRoot(style == .dark ? .dark : .light)
            }
        }
    }

    func makeCoordinator() -> Coordinator { Coordinator() }

    func makeUIViewController(context: Context) -> UIHostingController<AnyView> {
        let env = context.environment
        let initialScheme = colorScheme
        let uiStyle: UIUserInterfaceStyle = initialScheme == .dark ? .dark : .light
        let builder: (ColorScheme) -> AnyView = { [content, measured] scheme in
            AnyView(
                EquatableView(content: content)
                    .fixedSize(horizontal: false, vertical: true)
                    .onGeometryChange(for: CGFloat.self, of: { ceil($0.size.height) }) { measured($0) }
                    .frame(maxHeight: .infinity, alignment: .bottom) // a frame grown taller than the last report: from the bottom
                    .modifier(IslandEnvironment(env, colorScheme: scheme))
            )
        }
        let host = UIHostingController(rootView: builder(initialScheme))
        // The page keeps the keyboard and the screen edges off it already.
        host.safeAreaRegions = []
        host.sizingOptions = []
        host.view.backgroundColor = .clear
        host.overrideUserInterfaceStyle = uiStyle
        host.view.overrideUserInterfaceStyle = uiStyle
        let coordinator = context.coordinator
        coordinator.host = host
        coordinator.makeRoot = builder
        coordinator.appliedStyle = uiStyle
        coordinator.observer.onStyleChange = { [weak coordinator] style in
            coordinator?.applyWindowStyle(style)
        }
        host.view.addSubview(coordinator.observer)
        return host
    }

    func updateUIViewController(_ host: UIHostingController<AnyView>, context: Context) {
        // The environment (color scheme, type size, style) can change without the content changing; the content
        // itself is compared (`EquatableView`) and left alone when it is the same.
        let env = context.environment
        let windowStyle = host.view.window?.traitCollection.userInterfaceStyle ?? .unspecified
        let resolvedStyle: UIUserInterfaceStyle = windowStyle != .unspecified ? windowStyle : (colorScheme == .dark ? .dark : .light)
        let resolvedScheme: ColorScheme = resolvedStyle == .dark ? .dark : .light
        let builder: (ColorScheme) -> AnyView = { [content, measured] scheme in
            AnyView(
                EquatableView(content: content)
                    .fixedSize(horizontal: false, vertical: true)
                    .onGeometryChange(for: CGFloat.self, of: { ceil($0.size.height) }) { measured($0) }
                    .frame(maxHeight: .infinity, alignment: .bottom) // a frame grown taller than the last report: from the bottom
                    .modifier(IslandEnvironment(env, colorScheme: scheme))
            )
        }
        context.coordinator.makeRoot = builder
        context.coordinator.appliedStyle = resolvedStyle
        if host.overrideUserInterfaceStyle != resolvedStyle { host.overrideUserInterfaceStyle = resolvedStyle }
        if host.view.overrideUserInterfaceStyle != resolvedStyle { host.view.overrideUserInterfaceStyle = resolvedStyle }
        host.rootView = builder(resolvedScheme)
    }

    /// Before the content has reported its height (the first layout): ask the hosting controller.
    func sizeThatFits(_ proposal: ProposedViewSize, uiViewController host: UIHostingController<AnyView>, context: Context) -> CGSize? {
        guard let width = proposal.width, width.isFinite else { return nil }
        if let h = proposal.height, h.isFinite { return CGSize(width: width, height: h) }
        let fit = host.sizeThatFits(in: CGSize(width: width, height: .greatestFiniteMagnitude))
        return CGSize(width: width, height: ceil(fit.height))
    }
}

/// A menu button drawn in a view graph of its own (#10738), for a menu inside a list that live updates redraw.
///
/// SwiftUI hands a `Menu`'s items to UIKit again (`UIContextMenuInteraction.updateVisibleMenuWithBlock:`) each time its
/// view graph updates the menu, even with the same items, and UIKit then replaces the open menu and scrolls it back to
/// its first item (`replaceVisibleMenu`, `scrollToFirstSignificantAction`). In the sidebar's list that happened several
/// times a second while agents worked: the Agents heading's menu, scrolled down to the machines, jumped back to its top
/// under the finger. Neither its items nor its environment had changed; the list's own updates reached it.
///
/// Here the menu is the root of a hosting controller that the page leaves alone: it gets a new root only when its
/// `Content` (Equatable) or the look around it changes (`IslandLook`). What the menu shows from the app model and its
/// stored choices it follows itself (Observation), as anywhere. It is as wide and as tall as its label.
///
/// The traits the page hands down stop at `MenuIslandController` (#29052): SwiftUI sets the representable's override
/// trait collection again whenever the environment where it sits changes, and in a chat's composer that is every push.
/// Each time, the island's graph ran again and the open menu was replaced, though its root, environment, size and
/// place had not changed.
struct MenuIsland<Content: View & Equatable>: View {
    let content: Content
    @Environment(\.colorScheme) private var colorScheme

    var body: some View { MenuIslandHost(content: content, colorScheme: colorScheme) }
}

private struct MenuIslandHost<Content: View & Equatable>: UIViewControllerRepresentable {
    let content: Content
    let colorScheme: ColorScheme

    /// What the root was last made of.
    final class Coordinator {
        var content: Content?
        var look: IslandLook?
    }

    func makeCoordinator() -> Coordinator { Coordinator() }

    func makeUIViewController(context: Context) -> MenuIslandController {
        let env = context.environment
        let look = IslandLook(env, colorScheme: colorScheme)
        let uiStyle = Self.interfaceStyle(for: look.colorScheme)
        let builder: (ColorScheme) -> AnyView = { [content] scheme in
            AnyView(content.id(scheme).modifier(IslandEnvironment(env, colorScheme: scheme)))
        }
        let host = UIHostingController(rootView: builder(look.colorScheme))
        host.safeAreaRegions = []
        host.sizingOptions = .intrinsicContentSize
        host.view.backgroundColor = .clear
        host.overrideUserInterfaceStyle = uiStyle
        host.view.overrideUserInterfaceStyle = uiStyle
        let coordinator = context.coordinator
        coordinator.content = content
        coordinator.look = look
        let island = MenuIslandController(host: host, interfaceStyle: uiStyle)
        island.configureRootBuilder(builder, appliedStyle: uiStyle) { [weak coordinator] scheme in
            coordinator?.look?.colorScheme = scheme
        }
        return island
    }

    func updateUIViewController(_ island: MenuIslandController, context: Context) {
        // A root handed in again, even an equal one, updates the menu and replaces it if it is open (#29052).
        let env = context.environment
        let resolvedScheme = island.resolvedColorScheme(fallback: colorScheme)
        let resolvedStyle = Self.interfaceStyle(for: resolvedScheme)
        let look = IslandLook(env, colorScheme: resolvedScheme)
        guard content != context.coordinator.content
            || look != context.coordinator.look
            || island.appliedInterfaceStyle != resolvedStyle
        else { return }
        context.coordinator.content = content
        context.coordinator.look = look
        let builder: (ColorScheme) -> AnyView = { [content] scheme in
            AnyView(content.id(scheme).modifier(IslandEnvironment(env, colorScheme: scheme)))
        }
        island.configureRootBuilder(builder, appliedStyle: resolvedStyle) { [weak coordinator = context.coordinator] scheme in
            coordinator?.look?.colorScheme = scheme
        }
        island.syncInterfaceStyle(resolvedStyle)
        island.host.rootView = builder(resolvedScheme)
    }

    private static func interfaceStyle(for scheme: ColorScheme) -> UIUserInterfaceStyle {
        scheme == .dark ? .dark : .light
    }

    func sizeThatFits(_ proposal: ProposedViewSize, uiViewController island: MenuIslandController, context: Context) -> CGSize? {
        let fit = island.host.sizeThatFits(in: CGSize(width: proposal.width ?? .greatestFiniteMagnitude,
                                                      height: proposal.height ?? .greatestFiniteMagnitude))
        return CGSize(width: ceil(fit.width), height: ceil(fit.height))
    }
}

/// `MenuIsland`'s hosting controller in a container that keeps the traits it hands down to it (#29052). SwiftUI sets the
/// container's override trait collection whenever the environment where the island sits changes, a chat's composer on
/// every push, and the hosting controller took each as a trait change: its graph ran again, and SwiftUI handed the open
/// menu to UIKit again, which put it back at its first item. The container hands down the traits it had when it last
/// took them, as a whole, and takes them again only when one that changes how the island draws does (the look, the text
/// size, the size classes, the scale, the direction); a menu open at that moment is replaced, as anywhere. The traits
/// also carry the page's environment (SwiftUI hands it to a nested hosting controller with them), so the island sees it
/// as it was when the traits were last taken. What can change while the island is on screen comes in its root
/// (`IslandEnvironment`), set both ways.
///
/// The container itself never locks `overrideUserInterfaceStyle` so it never blocks UIKit trait propagation from its
/// `UIWindow`. Instead, it directly watches its attached `UIWindow`'s `UITraitUserInterfaceStyle` (as `DrawerSidebarHost`
/// does for #4496) and updates both the child `UIHostingController` and its root's `ColorScheme` whenever the window's
/// live appearance changes (Dark↔Light switch, `ColorSchemeChoice.apply()`, or background app-switcher snapshots).
final class MenuIslandController: UIViewController {
    let host: UIHostingController<AnyView>
    /// Fallback style used only before window attachment (or when `window.traitCollection.userInterfaceStyle` is `.unspecified`).
    private var fallbackInterfaceStyle: UIUserInterfaceStyle
    /// Last concrete style pushed to `host` and `host.rootView`.
    private(set) var appliedInterfaceStyle: UIUserInterfaceStyle
    private var rootBuilder: ((ColorScheme) -> AnyView)?
    private var onWindowColorSchemeChange: ((ColorScheme) -> Void)?
    private weak var watchedWindow: UIWindow?
    private var windowTraitWatch: UITraitChangeRegistration?
    /// Counts `host.rootView` re-assignments driven by window style updates (for unit test assertions on #29052 stability).
    private(set) var windowStyleRebuildCount = 0

    private final class WindowObservingView: UIView {
        var onMovedToWindow: (() -> Void)?
        override func didMoveToWindow() {
            super.didMoveToWindow()
            onMovedToWindow?()
        }
    }

    init(host: UIHostingController<AnyView>, interfaceStyle: UIUserInterfaceStyle = .unspecified) {
        self.host = host
        self.fallbackInterfaceStyle = interfaceStyle
        self.appliedInterfaceStyle = interfaceStyle
        super.init(nibName: nil, bundle: nil)
        // Keep the container itself at `.unspecified` so parent/window trait changes always reach it.
        if interfaceStyle != .unspecified {
            host.overrideUserInterfaceStyle = interfaceStyle
            host.viewIfLoaded?.overrideUserInterfaceStyle = interfaceStyle
        }
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) { fatalError("init(coder:) has not been implemented") }

    override func loadView() {
        let view = WindowObservingView()
        view.backgroundColor = .clear
        view.onMovedToWindow = { [weak self] in self?.watchWindow() }
        self.view = view
    }

    override func viewDidLoad() {
        super.viewDidLoad()
        addChild(host)
        host.view.frame = view.bounds
        host.view.autoresizingMask = [.flexibleWidth, .flexibleHeight]
        let initial = effectiveInterfaceStyle
        applyHostInterfaceStyle(initial)
        view.addSubview(host.view)
        host.didMove(toParent: self)
        keepTraits()
        registerForTraitChanges(Self.drawingTraits) { (island: MenuIslandController, _: UITraitCollection) in
            island.keepTraits()
            island.syncFromWindowIfNeeded()
        }
        watchWindow()
    }

    /// Made before it is in a window, it takes the traits again as it comes on screen, where they are the window's.
    override func viewIsAppearing(_ animated: Bool) {
        super.viewIsAppearing(animated)
        watchWindow()
        keepTraits()
    }

    override func didMove(toParent parent: UIViewController?) {
        super.didMove(toParent: parent)
        if isViewLoaded {
            watchWindow()
            keepTraits()
        }
    }

    func configureRootBuilder(_ builder: @escaping (ColorScheme) -> AnyView,
                              appliedStyle: UIUserInterfaceStyle,
                              onWindowColorSchemeChange: @escaping (ColorScheme) -> Void) {
        self.rootBuilder = builder
        self.appliedInterfaceStyle = appliedStyle
        self.onWindowColorSchemeChange = onWindowColorSchemeChange
    }

    /// Live `UIUserInterfaceStyle` for the hosted menu: prefers the attached `UIWindow`'s concrete style whenever
    /// available (matching `DrawerSidebarHost` / #4496), falling back to the SwiftUI environment style off-window.
    var effectiveInterfaceStyle: UIUserInterfaceStyle {
        if let windowStyle = viewIfLoaded?.window?.traitCollection.userInterfaceStyle, windowStyle != .unspecified {
            return windowStyle
        }
        if fallbackInterfaceStyle != .unspecified {
            return fallbackInterfaceStyle
        }
        return traitCollection.userInterfaceStyle
    }

    func resolvedColorScheme(fallback: ColorScheme) -> ColorScheme {
        if let windowStyle = viewIfLoaded?.window?.traitCollection.userInterfaceStyle, windowStyle != .unspecified {
            return windowStyle == .dark ? .dark : .light
        }
        return fallback
    }

    /// Synchronizes `overrideUserInterfaceStyle` on the child hosting controller, its view, and child trait overrides
    /// without locking `self.overrideUserInterfaceStyle` (which would block live window trait changes).
    func syncInterfaceStyle(_ style: UIUserInterfaceStyle) {
        fallbackInterfaceStyle = style
        let resolved = effectiveInterfaceStyle
        let needsSync = appliedInterfaceStyle != resolved
            || host.overrideUserInterfaceStyle != resolved
            || host.viewIfLoaded?.overrideUserInterfaceStyle != resolved
        guard needsSync else { return }
        appliedInterfaceStyle = resolved
        applyHostInterfaceStyle(resolved)
        if isViewLoaded { keepTraits() }
    }

    private func watchWindow() {
        let currentWindow = viewIfLoaded?.window
        if currentWindow !== watchedWindow {
            if let watch = windowTraitWatch, let previous = watchedWindow {
                previous.unregisterForTraitChanges(watch)
            }
            watchedWindow = currentWindow
            windowTraitWatch = currentWindow?.registerForTraitChanges([UITraitUserInterfaceStyle.self]) { [weak self] (_: UIWindow, _) in
                self?.syncFromWindowIfNeeded()
            }
        }
        syncFromWindowIfNeeded()
    }

    private func syncFromWindowIfNeeded() {
        guard let windowStyle = viewIfLoaded?.window?.traitCollection.userInterfaceStyle,
              windowStyle != .unspecified else { return }
        let styleChanged = appliedInterfaceStyle != windowStyle
        let hostOutOfSync = host.overrideUserInterfaceStyle != windowStyle
            || host.viewIfLoaded?.overrideUserInterfaceStyle != windowStyle
        guard styleChanged || hostOutOfSync else { return }
        appliedInterfaceStyle = windowStyle
        applyHostInterfaceStyle(windowStyle)
        keepTraits()
        if styleChanged {
            let scheme: ColorScheme = windowStyle == .dark ? .dark : .light
            onWindowColorSchemeChange?(scheme)
            if let rootBuilder {
                windowStyleRebuildCount += 1
                host.rootView = rootBuilder(scheme)
            }
        }
    }

    private func applyHostInterfaceStyle(_ style: UIUserInterfaceStyle) {
        guard style != .unspecified else { return }
        if overrideUserInterfaceStyle != .unspecified { overrideUserInterfaceStyle = .unspecified }
        if let view = viewIfLoaded, view.overrideUserInterfaceStyle != .unspecified {
            view.overrideUserInterfaceStyle = .unspecified
        }
        if host.overrideUserInterfaceStyle != style { host.overrideUserInterfaceStyle = style }
        if let hostView = host.viewIfLoaded, hostView.overrideUserInterfaceStyle != style {
            hostView.overrideUserInterfaceStyle = style
        }
    }

    /// The traits that change how the island draws: when one of these changes, the island takes the traits again, which
    /// replaces a menu that is open. Not the active appearance: nothing the island draws depends on it, and it can change
    /// while the user is in the menu (#29052).
    private static let drawingTraits: [UITrait] = [
        UITraitUserInterfaceStyle.self, UITraitAccessibilityContrast.self, UITraitUserInterfaceLevel.self,
        UITraitPreferredContentSizeCategory.self, UITraitLegibilityWeight.self, UITraitLayoutDirection.self,
        UITraitHorizontalSizeClass.self, UITraitVerticalSizeClass.self, UITraitDisplayScale.self,
    ]

    /// Hands the current traits down as a whole, using the live `effectiveInterfaceStyle` so an island loaded before
    /// window attachment never freezes `host.traitCollection` in `.light`, and a dark→light window transition never
    /// stays frozen in `.dark`.
    private func keepTraits() {
        let resolvedStyle = effectiveInterfaceStyle
        applyHostInterfaceStyle(resolvedStyle)
        let traits: UITraitCollection = if resolvedStyle != .unspecified, traitCollection.userInterfaceStyle != resolvedStyle {
            traitCollection.modifyingTraits { $0.userInterfaceStyle = resolvedStyle }
        } else {
            traitCollection
        }
        setOverrideTraitCollection(traits, forChild: host)
    }
}

/// What of the page's environment a `MenuIsland` draws again for: the look and the type size, the style (its font design
/// too) and its theme color, Bold Text, and whether the page has it enabled. The rest it reads from the app model as it
/// changes.
/// The island holds the traits the page hands down (`MenuIslandController`), and with them the page's environment as it
/// was when it took them: a value that can change while the island is on screen (whether the page is enabled, the
/// style's font design) reaches it only as its root carries it (`IslandEnvironment`), so it must be in both, and the
/// root sets it both ways (#29052).
struct IslandLook: Equatable {
    var colorScheme: ColorScheme
    var dynamicTypeSize: DynamicTypeSize
    var readingTypeSize: DynamicTypeSize?
    var locale: Locale
    var layoutDirection: LayoutDirection
    var legibilityWeight: LegibilityWeight?
    var isEnabled: Bool
    var style: AppStyle
    var color: ThemeColor

    init(_ env: EnvironmentValues, colorScheme overrideScheme: ColorScheme? = nil) {
        colorScheme = overrideScheme ?? env.colorScheme
        dynamicTypeSize = env.dynamicTypeSize
        readingTypeSize = env.readingTypeSize
        locale = env.locale
        layoutDirection = env.layoutDirection
        legibilityWeight = env.legibilityWeight
        isEnabled = env.isEnabled
        style = AppStyle.current
        color = ThemeColor.current
    }
}

/// What the app's views read from the environment, taken from the page's: the model, the style's theme, the shell,
/// the type size and the look. The rest is the island's own hosting controller's (color scheme and the system's
/// settings also come with its trait collection). A view in an island that reads another value set by the page needs it
/// here.
struct IslandEnvironment: ViewModifier {
    let env: EnvironmentValues
    let colorSchemeOverride: ColorScheme?

    init(_ env: EnvironmentValues, colorScheme: ColorScheme? = nil) {
        self.env = env
        self.colorSchemeOverride = colorScheme
    }

    func body(content: Content) -> some View {
        let resolvedScheme = colorSchemeOverride ?? env.colorScheme
        content
            .environment(AppModel.shared)
            .environment(\.shell, env.shell)
            .environment(\.shellChat, env.shellChat)
            .environment(\.buiTheme, env.buiTheme)
            .environment(\.shellBaseTypeSize, env.shellBaseTypeSize)
            .environment(\.dynamicTypeSize, env.dynamicTypeSize)
            .environment(\.readingTypeSize, env.readingTypeSize)
            .environment(\.colorScheme, resolvedScheme)
            .environment(\.islandColorScheme, resolvedScheme)
            .environment(\.locale, env.locale)
            .environment(\.layoutDirection, env.layoutDirection)
            .environment(\.legibilityWeight, env.legibilityWeight)
            .fontDesign(AppStyle.current.fontDesign) // RootView's: the style's (Clay's rounded words)
            // Whether the page is enabled around the island (a composer that cannot send), both ways: `.disabled(false)`
            // cannot enable an island that took a disabled environment when it appeared (#29052).
            .environment(\.isEnabled, env.isEnabled)
            .tint(Theme.accent) // RootView's
    }
}

extension EnvironmentValues {
    /// Explicit light/dark scheme delivered by `MenuIsland` / `LayoutIsland` from the live `UIWindow`.
    /// Prevents SwiftUI's private `UITraitCollection` environment bridge from overriding `colorScheme` with a stale
    /// value inside `Menu` labels during Dark↔Light transitions or background app-switcher snapshots (#4496).
    @Entry var islandColorScheme: ColorScheme? = nil
}

extension View where Self: Equatable {
    /// This view laid out apart from the page (`LayoutIsland`).
    @ViewBuilder func layoutIsland(enabled: Bool = true) -> some View {
        if enabled { LayoutIsland(content: self) } else { self.equatable() }
    }
}
