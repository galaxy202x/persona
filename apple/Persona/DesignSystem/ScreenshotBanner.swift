import SwiftUI
#if os(iOS)
import UIKit
#endif

/// Settings › Appearance & Display › Persona Banner in Screenshots (#9508), on by default and this device's only: a
/// screenshot of a chat shows the assistant's avatar and name, and GitHub's mark with Persona's repository at the
/// right (`PersonaBrandLockup`, #10172), where the top bar is, while the screen keeps the bar. Off, the bar is drawn as it always was, on screen and in screenshots alike.
nonisolated enum ScreenshotBannerPrefs {
    static let enabledKey = "ui.screenshotBanner"
    static let enabledByDefault = true
}

extension View {
    /// This view on screen, `banner` in screenshots, screen recordings and mirroring (#9508, docs/apple/ios.md
    /// 「Screenshot banner」). The view goes into the layer iOS keeps out of every capture (a secure text field's, the
    /// one that keeps passwords out of screenshots) and the banner is drawn under it, both over `backdrop`: an opaque
    /// fill as tall as `solid` (the whole view when nil) and out over `fade`, carried on to the screen's edges where the
    /// view meets them, so neither shows through the other. Off in Settings, or on a system without that layer, the
    /// view is drawn as it is and screenshots show it.
    func screenshotBanner<Backdrop: View, Banner: View>(solid: CGFloat? = nil, fade: CGFloat = 0,
                                                        @ViewBuilder backdrop: () -> Backdrop,
                                                        @ViewBuilder banner: () -> Banner) -> some View {
        let fill = backdrop()
        return ScreenshotSwap(content: self, backdrop: fill, bannerBackdrop: fill, banner: banner(), solid: solid, fade: fade)
    }

    /// As above, with the banner over a fill of its own: a plain color where the bar's is a material, so the banner
    /// costs no second blur.
    func screenshotBanner<Backdrop: View, BannerBackdrop: View, Banner: View>(solid: CGFloat? = nil, fade: CGFloat = 0,
                                                                              @ViewBuilder backdrop: () -> Backdrop,
                                                                              @ViewBuilder bannerBackdrop: () -> BannerBackdrop,
                                                                              @ViewBuilder banner: () -> Banner) -> some View {
        ScreenshotSwap(content: self, backdrop: backdrop(), bannerBackdrop: bannerBackdrop(), banner: banner(), solid: solid, fade: fade)
    }

    /// Keeps this bar intact on screen and in screenshots on iPhone, while overlaying a single-line centered
    /// GitHub mark + repository name strictly inside the top status-bar center gap in captures only.
    /// Non-iPhone platforms are unaffected (callers use `screenshotBanner` on iPad).
    func phoneScreenshotStatusBarMark<Cover: View>(visible: Bool = true, @ViewBuilder cover: () -> Cover) -> some View {
        PhoneScreenshotStatusBarOverlay(content: self, visible: visible, cover: cover())
    }
}

#if os(iOS)
/// Pure geometry calculator for the iPhone status-bar center gap screenshot mark.
/// Places the lockup horizontally centered on the full window, vertically aligned with the status-bar
/// clock/battery baseline, and omits it whenever the top safe area is missing, too short (e.g. classic
/// Home-button iPhones where the clock occupies the center, or landscape), too narrow, or the bar itself
/// already shares the status-bar row (open iPhone Duo upright).
nonisolated struct PhoneScreenshotStatusBarLayout: Equatable, Sendable {
    /// Center-gap rectangle in the host bar's local coordinate space (extending into negative Y above the bar).
    let rect: CGRect

    /// Minimum top safe area of a Face ID / Dynamic Island iPhone portrait status bar.
    /// Classic non-notch iPhones have ~20 pt (with centered clock); landscape phones have 0 pt.
    static let minimumSafeTop: CGFloat = 44
    /// Vertical thickness of the mark's own slot inside the status bar.
    static let slotHeight: CGFloat = 18
    /// Minimum horizontal clearance reserved from each edge of the window for the left clock and right
    /// signal/Wi-Fi/battery indicators (plus breathing room), so a centered lockup never overlaps them.
    static let minimumSideReserve: CGFloat = 114
    /// Minimum available width required for the single-line `GitHub mark + nwverse/persona` lockup.
    static let minimumCenterWidth: CGFloat = 132

    /// Computes the centered status-bar slot in the bar host's local coordinates, or `nil` when there is
    /// not enough safe room and the mark must be skipped to avoid overlapping system status-bar items or
    /// app chrome.
    static func slot(
        hostFrameInWindow hostFrame: CGRect,
        windowBounds: CGRect,
        safeAreaInsets safe: UIEdgeInsets,
        statusBarHidden: Bool = false,
        statusBarFrame: CGRect = .zero,
        statusBarRow: StatusBarRow = .none,
        contentWidth: CGFloat = minimumCenterWidth
    ) -> PhoneScreenshotStatusBarLayout? {
        guard !statusBarHidden,
              statusBarRow == .none,
              windowBounds.width > 0,
              windowBounds.height > windowBounds.width, // portrait phone only
              safe.top >= minimumSafeTop,
              hostFrame.width > 0,
              hostFrame.minY > 0,
              hostFrame.minY <= safe.top + 0.5
        else { return nil }

        // Ensure the bar spans the full window width (e.g. skip narrow split columns or sheets).
        guard abs(hostFrame.minX) <= 1, abs(windowBounds.width - hostFrame.maxX) <= 1 else {
            return nil
        }

        // If the system reports an active taller status bar (e.g. expanded hotspot / call / navigation banner)
        // that differs markedly from the safe area, do not risk colliding with it.
        if !statusBarFrame.isEmpty, statusBarFrame.height > safe.top + 8 {
            return nil
        }

        let sideReserve = max(minimumSideReserve, windowBounds.width * 0.28)
        let availableCenterWidth = windowBounds.width - sideReserve * 2
        let neededWidth = max(minimumCenterWidth, contentWidth)
        guard availableCenterWidth >= neededWidth else { return nil }

        // Vertically align with the portrait status-bar clock/battery row inside the top safe area:
        // on Dynamic Island iPhones (safeTop ~59–62 pt) the clock/battery centers around ~31–32 pt from top;
        // on notch iPhones (safeTop ~44–50 pt) it centers around ~23–26 pt from top.
        // Using ~52% of `effectiveTopBand` (clamped inside the top safe area with bottom margin above the bar) lands
        // squarely between the time and battery without touching the app's own top bar below `hostFrame.minY`.
        let effectiveTopBand = min(hostFrame.minY, safe.top)
        let targetMidY = (effectiveTopBand * 0.52).rounded()
        let topInWindow = max(4, min(targetMidY - slotHeight / 2, effectiveTopBand - slotHeight - 2))
        guard topInWindow + slotHeight <= effectiveTopBand else { return nil }

        let width = min(availableCenterWidth, ceil(neededWidth) + Theme.Space.s)
        let xInWindow = ((windowBounds.width - width) / 2).rounded()
        let localRect = CGRect(
            x: xInWindow - hostFrame.minX,
            y: topInWindow - hostFrame.minY,
            width: width,
            height: slotHeight
        )
        return PhoneScreenshotStatusBarLayout(rect: localRect)
    }
}
#endif

private struct PhoneScreenshotStatusBarOverlay<Content: View, Cover: View>: View {
    let content: Content
    let visible: Bool
    let cover: Cover
    @StoredValue(ScreenshotBannerPrefs.enabledKey) private var enabled = ScreenshotBannerPrefs.enabledByDefault

    var body: some View {
        #if os(iOS)
        if ScreenshotBanner.wrapsPhoneStatusBar(enabled) {
            content.overlay(alignment: .top) {
                PhoneCaptureMarkHost(cover: cover, visible: visible)
                    .allowsHitTesting(false)
                    .accessibilityHidden(true)
            }
        } else {
            content
        }
        #else
        content
        #endif
    }
}

/// The banner a chat's screenshot shows where its bar is: the brand lockup across it between the page margins (the
/// face and the name at the leading one, the repository at the trailing one), centred in `row` (the bar's row of
/// buttons) or in the whole height; slim where the large one does not fit (a folded header, large text).
struct ScreenshotBannerContent: View {
    /// The row the lockup stands in: from the top by `top`, `height` tall; nil centres it in the whole banner.
    var row: (top: CGFloat, height: CGFloat)?
    /// The name the page's bar says (the Assistant chat's, with another assistant's conversation its own); nil: whose
    /// page it is (`AppModel.assistantTitleName`, #12243).
    var name: String? = nil
    /// The status bar in the banner's row (the open iPhone Duo upright, #7682): kept clear of, as the bar does.
    var beside = StatusBarRow.none

    var body: some View {
        PersonaBrandLockup(size: .banner, name: name)
            .padding(.leading, max(Theme.Space.l, beside.leading))
            .padding(.trailing, max(Theme.Space.l, beside.trailing))
            .frame(maxWidth: .infinity, alignment: .leading)
            .frame(height: row?.height)
            .padding(.top, row?.top ?? 0)
            .frame(maxHeight: .infinity, alignment: row == nil ? .center : .top)
            .clipped()
            .allowsHitTesting(false)
            .accessibilityHidden(true)
    }
}

private struct ScreenshotSwap<Content: View, Backdrop: View, BannerBackdrop: View, Banner: View>: View {
    let content: Content
    let backdrop: Backdrop
    let bannerBackdrop: BannerBackdrop
    let banner: Banner
    let solid: CGFloat?
    let fade: CGFloat
    @StoredValue(ScreenshotBannerPrefs.enabledKey) private var enabled = ScreenshotBannerPrefs.enabledByDefault
    /// The content's own height as it last reported it (nil until it has): the host is as tall.
    @State private var height: CGFloat?

    var body: some View {
        #if os(iOS)
        if ScreenshotBanner.wraps(enabled) {
            CaptureSwapHost(content: content, backdrop: backdrop, bannerBackdrop: bannerBackdrop, banner: banner, solid: solid, fade: fade) { h in
                if h != height { height = h }
            }
            .frame(height: height)
        } else {
            content
        }
        #else
        content
        #endif
    }
}

#if os(iOS)
/// The capture layer's switch for the whole app: what turns it off where the app takes pictures of its own window.
@MainActor enum ScreenshotBanner {
    /// The text fields that keep the bars' layers out of captures (one per bar on screen).
    private static var fields = NSHashTable<UITextField>.weakObjects()
    private static var reveals = 0
    private static var probed: Bool?

    /// Whether a bar goes into the capture layer: the switch is on and the system has the layer. A bar whose own
    /// background the backdrop replaces leaves it out when this is true.
    static func wraps(_ enabled: Bool) -> Bool { enabled && isAvailable }

    /// Whether an iPhone chat uses the status-bar center-gap screenshot mark (keeping the original top bar intact)
    /// rather than replacing the top bar with a full-width brand banner (iPad keeps `wraps`).
    static var usesPhoneStatusBarMark: Bool {
        UIDevice.current.userInterfaceIdiom == .phone
    }

    /// Whether the bar itself should be replaced by the full-width brand banner in captures (iPad, or non-phone iOS).
    static func wrapsBarReplacement(_ enabled: Bool) -> Bool {
        !usesPhoneStatusBarMark && wraps(enabled)
    }

    /// Whether the iPhone status-bar center-gap screenshot mark should be installed.
    static func wrapsPhoneStatusBar(_ enabled: Bool) -> Bool {
        usesPhoneStatusBarMark && wraps(enabled)
    }

    /// Whether this system still has the layer (iOS gives a secure text field a drawing view of its own).
    static var isAvailable: Bool {
        if let probed { return probed }
        let found = SecureCanvas.make() != nil
        probed = found
        return found
    }

    /// Draws the bars into in-app pictures of the window until `endReveal()`: `snapshotView` and `drawHierarchy`
    /// leave the capture layer out like a screenshot, so the iPad's sidebar drag (its picture of the page) and DEBUG
    /// screenshots would show the banner instead of the bar. Nested calls count. Pictures taken at once after it need
    /// `afterScreenUpdates: true` (`hasLayers`).
    static func beginReveal() {
        reveals += 1
        if reveals == 1 { apply() }
    }

    static func endReveal() {
        reveals = max(0, reveals - 1)
        if reveals == 0 { apply() }
    }

    /// Whether a bar is in the capture layer now. A picture taken right after `beginReveal()` must then be taken after
    /// the screen updates (`afterScreenUpdates: true`): one of the frame already drawn still leaves the bars out.
    static var hasLayers: Bool { !fields.allObjects.isEmpty }

    fileprivate static func register(_ field: UITextField) {
        fields.add(field)
        field.isSecureTextEntry = reveals == 0
    }

    private static func apply() {
        for field in fields.allObjects { field.isSecureTextEntry = reveals == 0 }
        CATransaction.flush()
    }
}

/// A secure text field's drawing view, taken out of the field: what it holds is on screen and left out of
/// screenshots, screen recordings and mirroring. Public API only; the field stays alive, since switching its
/// `isSecureTextEntry` is what turns that on and off.
@MainActor enum SecureCanvas {
    static func make() -> (field: UITextField, canvas: UIView)? {
        let field = UITextField()
        field.isSecureTextEntry = true
        guard let canvas = field.subviews.first else { return nil }
        canvas.removeFromSuperview()
        canvas.subviews.forEach { $0.removeFromSuperview() }
        canvas.isUserInteractionEnabled = true
        canvas.clipsToBounds = false
        canvas.backgroundColor = .clear
        return (field, canvas)
    }
}

/// How far past the host's bounds its backdrop reaches: to the screen's edge where the host meets the safe area (the
/// status bar over a top bar), as the bars' fogs do.
@MainActor @Observable private final class CaptureSwapGeometry {
    var outset = EdgeInsets()
}

private struct CaptureSwapHost<Content: View, Backdrop: View, BannerBackdrop: View, Banner: View>: UIViewControllerRepresentable {
    let content: Content
    let backdrop: Backdrop
    let bannerBackdrop: BannerBackdrop
    let banner: Banner
    let solid: CGFloat?
    let fade: CGFloat
    let measured: (CGFloat) -> Void

    func makeUIViewController(context: Context) -> CaptureSwapController {
        let vc = CaptureSwapController()
        vc.show(cover: cover(vc.geometry), banner: bannerRoot(vc.geometry), environment: context.environment)
        return vc
    }

    func updateUIViewController(_ vc: CaptureSwapController, context: Context) {
        vc.show(cover: cover(vc.geometry), banner: bannerRoot(vc.geometry), environment: context.environment)
    }

    /// Before the content has reported its height (the first layout): ask the bar's hosting controller.
    func sizeThatFits(_ proposal: ProposedViewSize, uiViewController vc: CaptureSwapController, context: Context) -> CGSize? {
        guard let width = proposal.width, width.isFinite else { return nil }
        if let h = proposal.height, h.isFinite { return CGSize(width: width, height: h) }
        let fit = vc.coverHost.sizeThatFits(in: CGSize(width: width, height: .greatestFiniteMagnitude))
        return CGSize(width: width, height: ceil(fit.height))
    }

    private func cover(_ geometry: CaptureSwapGeometry) -> AnyView {
        let measured = measured
        return AnyView(
            content
                .fixedSize(horizontal: false, vertical: true)
                .onGeometryChange(for: CGFloat.self, of: { ceil($0.size.height) }) { measured($0) }
                .background(alignment: .top) { CaptureBackdrop(fill: backdrop, solid: solid, fade: fade, geometry: geometry) }
                .frame(maxHeight: .infinity, alignment: .top)
        )
    }

    private func bannerRoot(_ geometry: CaptureSwapGeometry) -> AnyView {
        AnyView(
            banner
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
                .background(alignment: .top) { CaptureBackdrop(fill: bannerBackdrop, solid: solid, fade: fade, geometry: geometry) }
        )
    }
}

/// The opaque fill under the bar and under the banner alike: `solid` tall (or the whole host) and out over `fade`,
/// carried on past the host's bounds by the outset.
private struct CaptureBackdrop<Fill: View>: View {
    let fill: Fill
    let solid: CGFloat?
    let fade: CGFloat
    let geometry: CaptureSwapGeometry

    var body: some View {
        GeometryReader { g in
            let o = geometry.outset
            let height = max(1, o.top + (solid ?? g.size.height) + fade)
            fill
                .frame(width: g.size.width + o.leading + o.trailing, height: height)
                .mask {
                    LinearGradient(stops: EasedFade.stops(.black, from: (height - fade) / height, over: fade / height),
                                   startPoint: .top, endPoint: .bottom)
                }
                .offset(x: -o.leading, y: -o.top)
        }
        .allowsHitTesting(false)
        .accessibilityHidden(true)
    }
}

/// The page's environment for the bar's own hosting controller: the layout island's values (`IslandEnvironment`) and
/// the ones the bars read besides (the shell's, the tab's, the chat's link and port openers).
private struct CaptureEnvironment: ViewModifier {
    let env: EnvironmentValues

    init(_ env: EnvironmentValues) { self.env = env }

    func body(content: Content) -> some View {
        content
            .modifier(IslandEnvironment(env))
            .environment(\.shellRailEdge, env.shellRailEdge)
            .environment(\.statusBarRow, env.statusBarRow)
            .environment(\.shellPillFollowsStrip, env.shellPillFollowsStrip)
            .environment(\.tabIsActive, env.tabIsActive)
            .environment(\.openURL, env.openURL)
            .environment(\.openPort, env.openPort)
            .environment(\.openLink, env.openLink)
    }
}

/// The banner's hosting controller under a secure canvas with the bar's: on screen the bar covers the banner, in a
/// capture the canvas is gone and the banner shows. The banner takes no touches and is out of VoiceOver's reach.
private final class CaptureSwapController: UIViewController {
    let geometry = CaptureSwapGeometry()
    let coverHost = UIHostingController(rootView: AnyView(EmptyView()))
    private let bannerHost = UIHostingController(rootView: AnyView(EmptyView()))
    private var field: UITextField?
    /// The bar and the banner as the page last handed them in, and the page's environment for both.
    private var cover = AnyView(EmptyView())
    private var banner = AnyView(EmptyView())
    private var environment = EnvironmentValues()
    /// The window whose look the bar and the banner follow, and the registration for its changes.
    private weak var watched: UIWindow?
    private var watching: UITraitChangeRegistration?

    override func loadView() {
        let root = CaptureSwapView()
        root.geometry = geometry
        root.movedToWindow = { [weak self] in self?.watchWindow() }
        root.clipsToBounds = false
        for host in [bannerHost, coverHost] {
            host.safeAreaRegions = []
            host.sizingOptions = []
            host.view.backgroundColor = .clear
            host.view.clipsToBounds = false
        }
        addChild(bannerHost)
        bannerHost.view.frame = root.bounds
        bannerHost.view.autoresizingMask = [.flexibleWidth, .flexibleHeight]
        bannerHost.view.isUserInteractionEnabled = false
        bannerHost.view.accessibilityElementsHidden = true
        root.addSubview(bannerHost.view)
        bannerHost.didMove(toParent: self)

        addChild(coverHost)
        let canvas: UIView
        if let secure = SecureCanvas.make() {
            field = secure.field
            ScreenshotBanner.register(secure.field)
            canvas = secure.canvas
        } else {
            canvas = UIView() // no capture layer: the bar is drawn as usual and screenshots show it
        }
        canvas.frame = root.bounds
        canvas.autoresizingMask = [.flexibleWidth, .flexibleHeight]
        root.addSubview(canvas)
        coverHost.view.frame = canvas.bounds
        coverHost.view.autoresizingMask = [.flexibleWidth, .flexibleHeight]
        canvas.addSubview(coverHost.view)
        coverHost.didMove(toParent: self)
        view = root
    }

    func show(cover: AnyView, banner: AnyView, environment: EnvironmentValues) {
        self.cover = cover
        self.banner = banner
        self.environment = environment
        render()
    }

    /// In a window, another one or none: follow its look.
    private func watchWindow() {
        let window = viewIfLoaded?.window
        if window !== watched {
            if let watching, let watched { watched.unregisterForTraitChanges(watching) }
            watched = window
            watching = window?.registerForTraitChanges([UITraitUserInterfaceStyle.self]) { [weak self] (_: UIWindow, _) in
                self?.render()
            }
        }
        render()
    }

    /// The page's environment with the window's look in it, and both hosting controllers' traits on that look, for what
    /// UIKit and the glass draw (#9829). The copy of the page's environment is only as new as the last update SwiftUI
    /// sent, and SwiftUI hands the same stale look to this controller's traits: an Agent chat opened for the first time
    /// drew its header and banner light above the dark chat (the drawer's sidebar had the same, #4496). The bars are in
    /// pages drawn in their window's look. Not in a window yet: the page's.
    private func render() {
        var look = environment
        let style = viewIfLoaded?.window?.traitCollection.userInterfaceStyle ?? .unspecified
        if style == .dark { look.colorScheme = .dark } else if style == .light { look.colorScheme = .light }
        for host in [coverHost, bannerHost] where host.overrideUserInterfaceStyle != style {
            host.overrideUserInterfaceStyle = style
        }
        coverHost.rootView = AnyView(cover.modifier(CaptureEnvironment(look)))
        bannerHost.rootView = AnyView(banner.modifier(CaptureEnvironment(look)))
    }
}

private final class CaptureSwapView: UIView {
    weak var geometry: CaptureSwapGeometry?
    /// It went into a window, or out of one.
    var movedToWindow: () -> Void = {}

    override func layoutSubviews() {
        super.layoutSubviews()
        guard let window else { return }
        let f = convert(bounds, to: window)
        let safe = window.safeAreaInsets
        let w = window.bounds.width
        // Only where the view meets the safe area's edge: a bar under the status bar reaches up to the screen's top.
        let outset = EdgeInsets(top: f.minY > 0 && f.minY <= safe.top + 0.5 ? f.minY : 0,
                                leading: f.minX > 0 && f.minX <= safe.left + 0.5 ? f.minX : 0,
                                bottom: 0,
                                trailing: w - f.maxX > 0 && w - f.maxX <= safe.right + 0.5 ? w - f.maxX : 0)
        if geometry?.outset != outset { geometry?.outset = outset }
    }

    override func didMoveToWindow() {
        super.didMoveToWindow()
        setNeedsLayout()
        movedToWindow()
    }
}

/// Hosts the iPhone status-bar center-gap screenshot mark:
/// - `markHost` draws `PersonaScreenshotRepoLockup` horizontally centered in the status-bar gap (visible in captures).
/// - `coverHost` sits above it inside a `SecureCanvas`, drawing an opaque cover matching the bar's status-bar background
///   so the mark is completely invisible during normal on-screen use (and revealed only in system screenshots / recordings).
/// - Both hosts are non-interactive and hidden from accessibility; the app's own top bar is untouched.
private struct PhoneCaptureMarkHost<Cover: View>: UIViewControllerRepresentable {
    let cover: Cover
    let visible: Bool

    func makeUIViewController(context: Context) -> PhoneCaptureMarkController {
        let vc = PhoneCaptureMarkController()
        vc.show(cover: AnyView(cover), visible: visible, environment: context.environment)
        return vc
    }

    func updateUIViewController(_ vc: PhoneCaptureMarkController, context: Context) {
        vc.show(cover: AnyView(cover), visible: visible, environment: context.environment)
    }
}

private final class PhoneCaptureMarkController: UIViewController {
    private let container = HiddenAccessibilityView()
    private let markHost = UIHostingController(rootView: AnyView(EmptyView()))
    private let coverHost = UIHostingController(rootView: AnyView(EmptyView()))
    private var secureCanvas: UIView?
    private var field: UITextField?
    private var cover = AnyView(EmptyView())
    private var markVisible = true
    private var environment = EnvironmentValues()
    private weak var watched: UIWindow?
    private var watching: UITraitChangeRegistration?
    private var measuredLockupSize = CGSize(width: PhoneScreenshotStatusBarLayout.minimumCenterWidth,
                                            height: PhoneScreenshotStatusBarLayout.slotHeight)

    override func loadView() {
        let root = PhoneCaptureMarkRootView()
        root.clipsToBounds = false
        root.isUserInteractionEnabled = false
        root.accessibilityElementsHidden = true
        root.isAccessibilityElement = false
        root.onLayout = { [weak self] in self?.updateSlotFrame() }
        root.movedToWindow = { [weak self] in self?.watchWindow() }

        container.backgroundColor = .clear
        container.clipsToBounds = true
        container.isUserInteractionEnabled = false
        container.accessibilityElementsHidden = true
        container.isAccessibilityElement = false
        container.isHidden = true
        root.addSubview(container)

        for host in [markHost, coverHost] {
            host.safeAreaRegions = []
            host.sizingOptions = []
            host.view.backgroundColor = .clear
            host.view.clipsToBounds = false
            host.view.isUserInteractionEnabled = false
            host.view.accessibilityElementsHidden = true
            host.view.isAccessibilityElement = false
        }

        addChild(markHost)
        container.addSubview(markHost.view)
        markHost.didMove(toParent: self)

        addChild(coverHost)
        let canvas: UIView
        if let secure = SecureCanvas.make() {
            field = secure.field
            ScreenshotBanner.register(secure.field)
            canvas = secure.canvas
            canvas.isUserInteractionEnabled = false
            canvas.accessibilityElementsHidden = true
            canvas.isAccessibilityElement = false
            secureCanvas = canvas
        } else {
            // Without a secure capture layer we cannot hide the mark on screen, so never show it.
            canvas = UIView()
            canvas.isUserInteractionEnabled = false
        }
        canvas.frame = container.bounds
        canvas.autoresizingMask = [.flexibleWidth, .flexibleHeight]
        container.addSubview(canvas)
        coverHost.view.frame = canvas.bounds
        coverHost.view.autoresizingMask = [.flexibleWidth, .flexibleHeight]
        canvas.addSubview(coverHost.view)
        coverHost.didMove(toParent: self)

        view = root
    }

    func show(cover: AnyView, visible: Bool, environment: EnvironmentValues) {
        self.cover = cover
        self.markVisible = visible
        self.environment = environment
        render()
        updateSlotFrame()
    }

    private func watchWindow() {
        let window = viewIfLoaded?.window
        if window !== watched {
            if let watching, let watched { watched.unregisterForTraitChanges(watching) }
            watched = window
            watching = window?.registerForTraitChanges([UITraitUserInterfaceStyle.self]) { [weak self] (_: UIWindow, _) in
                self?.render()
            }
        }
        render()
        updateSlotFrame()
    }

    private func render() {
        var look = environment
        let style = viewIfLoaded?.window?.traitCollection.userInterfaceStyle ?? .unspecified
        if style == .dark { look.colorScheme = .dark } else if style == .light { look.colorScheme = .light }
        for host in [markHost, coverHost] where host.overrideUserInterfaceStyle != style {
            host.overrideUserInterfaceStyle = style
        }
        markHost.rootView = AnyView(
            PersonaScreenshotRepoLockup()
                .modifier(CaptureEnvironment(look))
        )
        coverHost.rootView = AnyView(
            cover
                .frame(maxWidth: .infinity, maxHeight: .infinity)
                .modifier(CaptureEnvironment(look))
        )
        let fit = markHost.sizeThatFits(in: CGSize(width: 400, height: PhoneScreenshotStatusBarLayout.slotHeight))
        if fit.width.isFinite, fit.width > 0, fit.height.isFinite, fit.height > 0 {
            measuredLockupSize = CGSize(width: ceil(fit.width), height: min(ceil(fit.height), PhoneScreenshotStatusBarLayout.slotHeight))
        }
    }

    private func updateSlotFrame() {
        guard let root = viewIfLoaded,
              let window = root.window,
              secureCanvas != nil,
              markVisible
        else {
            container.isHidden = true
            return
        }
        let hostFrame = root.convert(root.bounds, to: window)
        let statusBarManager = window.windowScene?.statusBarManager
        let layout = PhoneScreenshotStatusBarLayout.slot(
            hostFrameInWindow: hostFrame,
            windowBounds: window.bounds,
            safeAreaInsets: window.safeAreaInsets,
            statusBarHidden: statusBarManager?.isStatusBarHidden ?? false,
            statusBarFrame: statusBarManager?.statusBarFrame ?? .zero,
            statusBarRow: environment.statusBarRow,
            contentWidth: measuredLockupSize.width
        )
        guard let layout else {
            container.isHidden = true
            return
        }
        container.isHidden = false
        if container.frame != layout.rect {
            container.frame = layout.rect
        }
        let markFrame = CGRect(
            x: ((container.bounds.width - measuredLockupSize.width) / 2).rounded(),
            y: ((container.bounds.height - measuredLockupSize.height) / 2).rounded(),
            width: measuredLockupSize.width,
            height: measuredLockupSize.height
        )
        if markHost.view.frame != markFrame {
            markHost.view.frame = markFrame
        }
    }
}

private class HiddenAccessibilityView: UIView {
    override var accessibilityElements: [Any]? {
        get { [] }
        set {}
    }

    override func accessibilityElementCount() -> Int { 0 }
}

private final class PhoneCaptureMarkRootView: HiddenAccessibilityView {
    var onLayout: () -> Void = {}
    var movedToWindow: () -> Void = {}

    override func layoutSubviews() {
        super.layoutSubviews()
        onLayout()
    }

    override func didMoveToWindow() {
        super.didMoveToWindow()
        setNeedsLayout()
        movedToWindow()
    }
}
#endif
