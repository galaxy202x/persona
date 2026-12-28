import SwiftUI
import Testing
import UIKit
@testable import Persona

/// The screenshot banner (#9508, docs/apple/ios.md 「Screenshot banner」): a view wrapped with `screenshotBanner` is on
/// screen but out of every capture, the banner under it shows instead; `beginReveal` puts the view back into pictures
/// the app takes of its own window (the iPad's sidebar drag, DEBUG screenshots); the Settings switch off draws the view
/// as it is. In-app pictures (`drawHierarchy`, `snapshotView`) leave the capture layer out as the system's screenshot
/// does, so they stand in for one here.
@MainActor @Suite(.serialized) struct ScreenshotBannerTests {
    /// What a picture shows at the bar's middle.
    enum Seen: Equatable { case bar, banner, other(UInt8, UInt8, UInt8) }

    private static let size = CGSize(width: 240, height: 160)

    /// A red bar 60 pt tall at the top over a white page, the banner blue.
    private struct Sample: View {
        var body: some View {
            VStack(spacing: 0) {
                Color.red
                    .frame(height: 60)
                    .screenshotBanner { Color.white } banner: { Color.blue }
                Spacer(minLength: 0)
            }
            .background(Color.white)
            // The window lies under the status bar: the bar at its very top, where `seen` looks.
            .ignoresSafeArea()
        }
    }

    /// What the bar and the banner were drawn in.
    @Observable final class Looks {
        var bar: ColorScheme?
        var banner: ColorScheme?
        /// What the page's environment says: dark against a light window on purpose, a copy as stale as the one an
        /// Agent chat opened for the first time kept (#9829).
        var page: ColorScheme = .dark
    }

    private struct LookProbe: View {
        let seen: (ColorScheme) -> Void
        @Environment(\.colorScheme) private var scheme

        var body: some View {
            Color.clear.onChange(of: scheme, initial: true) { seen(scheme) }
        }
    }

    /// A bar and its banner that report their look, on a page whose environment says `Looks.page`.
    private struct LookSample: View {
        let looks: Looks

        var body: some View {
            VStack(spacing: 0) {
                LookProbe { looks.bar = $0 }
                    .frame(height: 60)
                    .screenshotBanner { Color.clear } banner: { LookProbe { looks.banner = $0 } }
                Spacer(minLength: 0)
            }
            .environment(\.colorScheme, looks.page)
            .ignoresSafeArea()
        }
    }

    private func window(_ view: some View, style: UIUserInterfaceStyle = .unspecified) async throws -> UIWindow {
        let scene = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first
        let window = scene.map { UIWindow(windowScene: $0) } ?? UIWindow()
        window.frame = CGRect(origin: .zero, size: Self.size)
        window.windowLevel = .alert + 1
        window.overrideUserInterfaceStyle = style
        window.rootViewController = UIHostingController(rootView: view.environment(AppModel.shared))
        window.makeKeyAndVisible()
        try await settle(window)
        return window
    }

    private func settle(_ window: UIWindow) async throws {
        for _ in 0..<10 {
            try await Task.sleep(for: .milliseconds(50))
            window.layoutIfNeeded()
        }
    }

    private func seen(_ picture: UIImage) throws -> Seen {
        let cg = try #require(picture.cgImage)
        var px = [UInt8](repeating: 0, count: cg.width * cg.height * 4)
        let ctx = try #require(CGContext(data: &px, width: cg.width, height: cg.height, bitsPerComponent: 8, bytesPerRow: cg.width * 4,
                                         space: CGColorSpaceCreateDeviceRGB(), bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue))
        ctx.draw(cg, in: CGRect(x: 0, y: 0, width: cg.width, height: cg.height))
        // The bar's middle (30 pt down), in the picture's own pixels (the buffer's first row is the picture's top).
        let x = cg.width / 2, y = Int(30 * CGFloat(cg.height) / Self.size.height)
        let i = (y * cg.width + x) * 4
        let (r, g, b) = (px[i], px[i + 1], px[i + 2])
        // The system's red and blue (255, 66, 69 and 0, 145, 255 here).
        if r > 200 && g < 120 && b < 120 { return .bar }
        if b > 200 && r < 80 { return .banner }
        return .other(r, g, b)
    }

    private func drawn(_ window: UIWindow, afterScreenUpdates: Bool = true) throws -> Seen {
        let format = UIGraphicsImageRendererFormat()
        format.scale = 1
        let image = UIGraphicsImageRenderer(size: Self.size, format: format).image { _ in
            _ = window.drawHierarchy(in: window.bounds, afterScreenUpdates: afterScreenUpdates)
        }
        return try seen(image)
    }

    @Test func thisSystemHasTheCaptureLayer() {
        #expect(ScreenshotBanner.isAvailable)
        #expect(ScreenshotBannerPrefs.enabledByDefault)
    }

    @Test func theNameIsNotSaidTwice() {
        #expect(!PersonaBrandLockup.showsProduct(after: "Persona"))
        #expect(!PersonaBrandLockup.showsProduct(after: "persona "))
        #expect(PersonaBrandLockup.showsProduct(after: "小白"))
        #expect(PersonaBrandLockup.showsProduct(after: "Persona Two"))
    }

    /// The banner's row (#10172): the face and the name at the left, GitHub's mark and the repository at the right.
    /// Where an iPhone's bar has room the large row keeps the repository whole and cuts a long name; at the bar's
    /// largest text size (xxxLarge) and in the narrowest iPad split the slim row keeps it; only where not even the slim
    /// row has room for the name's first characters beside it, the mark alone. The banner draws what the row it picks
    /// draws, to the pixel, as `FirstFittingTests` checks `ViewThatFits`.
    @Test func theRepositoryStaysWholeWhileTheNameIsCut() throws {
        let long = "家庭生活、研究资料与日程整理全能助理", short = "助手"
        func banner(_ name: String, _ width: CGFloat, _ size: DynamicTypeSize = .large) throws -> Data {
            try png(PersonaBrandLockup(size: .banner, name: name), width: width, typeSize: size)
        }
        func row(_ name: String, slim: Bool, repository: Bool, _ width: CGFloat, _ size: DynamicTypeSize = .large) throws -> Data {
            try png(PersonaBannerRow(name: name, slim: slim, showsRepository: repository), width: width, typeSize: size)
        }
        // An iPhone 17 Pro's bar and a 375 pt iPhone's, between the page margins: large, with the repository.
        for width: CGFloat in [370, 343] {
            for name in [long, short] {
                #expect(try banner(name, width) == row(name, slim: false, repository: true, width), "\(width) pt, \(name)")
            }
            #expect(try banner(long, width) != row(long, slim: false, repository: false, width))
        }
        // xxxLarge on the iPhone 17 Pro, and the narrowest iPad split (320 pt): slim, the repository still there. Before
        // iOS 26 the bar, and the banner with it, stops growing a size earlier (`Theme.Shell.topBarLargestTypeSize`,
        // #6730): there it draws a row with the repository at that size.
        let largest = Theme.Shell.topBarLargestTypeSize
        for name in [long, short] {
            if largest == .xxxLarge {
                #expect(try banner(name, 370, .xxxLarge) == row(name, slim: true, repository: true, 370, .xxxLarge), "xxxLarge, \(name)")
            } else {
                let drawn = try banner(name, 370, .xxxLarge)
                #expect(try [false, true].contains { try drawn == row(name, slim: $0, repository: true, 370, largest) },
                        "\(largest), \(name)")
            }
            #expect(try banner(name, 288) == row(name, slim: true, repository: true, 288), "288 pt, \(name)")
        }
        // Narrower than any bar: the mark alone.
        let narrow: CGFloat = 200
        #expect(try banner(long, narrow) == row(long, slim: true, repository: false, narrow), "\(narrow) pt: the mark alone")
        save(try banner(long, 370, .xxxLarge), "banner-row-xxxLarge-370")
        save(try banner(long, 288), "banner-row-288")
        save(try banner(long, narrow), "banner-row-200")
        #expect(PersonaBrandLockup.repository == "nwverse/persona")
    }

    private func png(_ v: some View, width: CGFloat, typeSize: DynamicTypeSize = .large) throws -> Data {
        let r = ImageRenderer(content: v.frame(width: width, alignment: .leading).background(Color.white)
            .environment(AppModel.shared).dynamicTypeSize(typeSize))
        r.scale = 2
        return try #require(r.uiImage?.pngData())
    }

    /// TEST_RUNNER_PERSONA_SHOTS=<dir> keeps the rows drawn here, for a look.
    private func save(_ png: Data, _ name: String) {
        guard let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] else { return }
        try? FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        try? png.write(to: URL(fileURLWithPath: dir).appendingPathComponent("\(name).png"))
    }

    /// A picture of the window shows the banner where the bar is; revealed, the bar; after, the banner again.
    @Test func picturesShowTheBannerUnlessRevealed() async throws {
        let w = try await window(Sample())
        defer { w.isHidden = true }
        let captured = try drawn(w)
        #expect(captured == .banner, "a picture showed \(captured)")
        ScreenshotBanner.beginReveal()
        let revealed = try drawn(w)
        #expect(revealed == .bar, "revealed, a picture showed \(revealed)")
        // Nested: still revealed until the last end.
        ScreenshotBanner.beginReveal()
        ScreenshotBanner.endReveal()
        let nested = try drawn(w)
        #expect(nested == .bar, "after a nested reveal ended, a picture showed \(nested)")
        ScreenshotBanner.endReveal()
        let after = try drawn(w)
        #expect(after == .banner, "after the reveal, a picture showed \(after)")
    }

    /// The iPad's sidebar drag takes its pictures right after revealing, after the screen updates while a bar is in the
    /// layer (`hasLayers`; a picture of the frame already drawn still leaves it out): they have the bar, not the banner
    /// (laid over the window, the picture covers the bar's own layer, captured again).
    @Test func aSnapshotRightAfterRevealingHasTheBar() async throws {
        let w = try await window(Sample())
        defer { w.isHidden = true }
        let root = try #require(w.rootViewController?.view)
        #expect(ScreenshotBanner.hasLayers)
        ScreenshotBanner.beginReveal()
        let snap = try #require(root.snapshotView(afterScreenUpdates: ScreenshotBanner.hasLayers))
        ScreenshotBanner.endReveal()
        snap.frame = w.bounds
        w.addSubview(snap)
        defer { snap.removeFromSuperview() }
        let pictured = try drawn(w)
        #expect(pictured == .bar, "the snapshot showed \(pictured)")
    }

    /// Off in Settings: the view is drawn as it is, so pictures (and screenshots) show it.
    @Test func switchedOffThePicturesShowTheBar() async throws {
        let defaults = UserDefaults.standard
        let before = defaults.object(forKey: ScreenshotBannerPrefs.enabledKey)
        defaults.set(false, forKey: ScreenshotBannerPrefs.enabledKey)
        defer {
            if let before { defaults.set(before, forKey: ScreenshotBannerPrefs.enabledKey) } else { defaults.removeObject(forKey: ScreenshotBannerPrefs.enabledKey) }
        }
        let w = try await window(Sample())
        defer { w.isHidden = true }
        let pictured = try drawn(w)
        #expect(pictured == .bar, "switched off, a picture showed \(pictured)")
    }

    /// The bar and the banner take the look of the window they are drawn in (#9829), as the drawer's sidebar does (#4496,
    /// `DrawerSidebarLookTests`): their hosting controllers get a copy of the page's environment, only as new as the
    /// last update SwiftUI sent, and an Agent chat opened for the first time drew its header and banner light above the
    /// dark chat.
    @Test func theBarAndTheBannerFollowTheirWindow() async throws {
        let looks = Looks()
        let w = try await window(LookSample(looks: looks), style: .light)
        defer { w.isHidden = true }
        #expect(looks.bar == .light && looks.banner == .light,
                "a light window, the page's environment dark: the bar drew \(String(describing: looks.bar)), the banner \(String(describing: looks.banner))")

        // The window changes look (the system's, or Settings › Appearance › Light & Dark): both follow it.
        w.overrideUserInterfaceStyle = .dark
        try await settle(w)
        #expect(looks.bar == .dark && looks.banner == .dark,
                "the window went dark: the bar drew \(String(describing: looks.bar)), the banner \(String(describing: looks.banner))")

        // An update from the page in the other look does not take them with it.
        looks.page = .light
        try await settle(w)
        #expect(looks.bar == .dark && looks.banner == .dark,
                "the page updated in the other look: the bar drew \(String(describing: looks.bar)), the banner \(String(describing: looks.banner))")
    }

    /// The banner is for pictures only: VoiceOver never reaches it, and it takes no touches.
    @Test func theBannerIsOutOfReach() async throws {
        let w = try await window(Sample())
        defer { w.isHidden = true }
        let hidden = allViews(w).filter { $0.accessibilityElementsHidden }
        #expect(hidden.contains { !$0.isUserInteractionEnabled })
    }

    // MARK: - iPhone status-bar screenshot mark geometry

    @Test func phoneStatusBarSlotFitsDynamicIslandAndNotchPortrait() throws {
        // iPhone 17 Pro portrait (402×874, safeTop 62)
        let pro = try #require(PhoneScreenshotStatusBarLayout.slot(
            hostFrameInWindow: CGRect(x: 0, y: 62, width: 402, height: 58),
            windowBounds: CGRect(x: 0, y: 0, width: 402, height: 874),
            safeAreaInsets: UIEdgeInsets(top: 62, left: 0, bottom: 34, right: 0),
            contentWidth: 132
        ))
        let proInWindow = pro.rect.offsetBy(dx: 0, dy: 62)
        #expect(abs(proInWindow.midX - 201) <= 1)
        #expect(proInWindow.minY >= 4 && proInWindow.maxY <= 62)
        #expect(proInWindow.width >= 132)
        #expect(proInWindow.minX >= PhoneScreenshotStatusBarLayout.minimumSideReserve - 1)
        #expect(402 - proInWindow.maxX >= PhoneScreenshotStatusBarLayout.minimumSideReserve - 1)

        // iPhone 14 / 15 portrait (390×844, safeTop 47)
        let notch = try #require(PhoneScreenshotStatusBarLayout.slot(
            hostFrameInWindow: CGRect(x: 0, y: 47, width: 390, height: 58),
            windowBounds: CGRect(x: 0, y: 0, width: 390, height: 844),
            safeAreaInsets: UIEdgeInsets(top: 47, left: 0, bottom: 34, right: 0),
            contentWidth: 132
        ))
        let notchInWindow = notch.rect.offsetBy(dx: 0, dy: 47)
        #expect(abs(notchInWindow.midX - 195) <= 1)
        #expect(notchInWindow.minY >= 4 && notchInWindow.maxY <= 47)
    }

    @Test func phoneStatusBarSlotSkipsWhenUnsafeOrTight() {
        let portraitBounds = CGRect(x: 0, y: 0, width: 402, height: 874)
        let portraitHost = CGRect(x: 0, y: 62, width: 402, height: 58)
        let portraitSafe = UIEdgeInsets(top: 62, left: 0, bottom: 34, right: 0)

        // Classic Home-button iPhone (SE: safeTop 20, clock centered) -> skip.
        #expect(PhoneScreenshotStatusBarLayout.slot(
            hostFrameInWindow: CGRect(x: 0, y: 20, width: 375, height: 58),
            windowBounds: CGRect(x: 0, y: 0, width: 375, height: 667),
            safeAreaInsets: UIEdgeInsets(top: 20, left: 0, bottom: 0, right: 0)
        ) == nil)

        // Landscape iPhone -> skip.
        #expect(PhoneScreenshotStatusBarLayout.slot(
            hostFrameInWindow: CGRect(x: 62, y: 0, width: 750, height: 58),
            windowBounds: CGRect(x: 0, y: 0, width: 874, height: 402),
            safeAreaInsets: UIEdgeInsets(top: 0, left: 62, bottom: 21, right: 62)
        ) == nil)

        // Hidden status bar -> skip.
        #expect(PhoneScreenshotStatusBarLayout.slot(
            hostFrameInWindow: portraitHost,
            windowBounds: portraitBounds,
            safeAreaInsets: portraitSafe,
            statusBarHidden: true
        ) == nil)

        // Expanded taller status bar (e.g. call / hotspot banner) -> skip.
        #expect(PhoneScreenshotStatusBarLayout.slot(
            hostFrameInWindow: portraitHost,
            windowBounds: portraitBounds,
            safeAreaInsets: portraitSafe,
            statusBarFrame: CGRect(x: 0, y: 0, width: 402, height: 80)
        ) == nil)

        // Bar sharing the status-bar row (open iPhone Duo upright) -> skip.
        #expect(PhoneScreenshotStatusBarLayout.slot(
            hostFrameInWindow: portraitHost,
            windowBounds: portraitBounds,
            safeAreaInsets: portraitSafe,
            statusBarRow: StatusBarRow(lift: 30, leading: 0, trailing: 140)
        ) == nil)

        // Narrow phone / lockup wider than available gap -> skip rather than overlap clock/battery.
        #expect(PhoneScreenshotStatusBarLayout.slot(
            hostFrameInWindow: CGRect(x: 0, y: 50, width: 320, height: 58),
            windowBounds: CGRect(x: 0, y: 0, width: 320, height: 693),
            safeAreaInsets: UIEdgeInsets(top: 50, left: 0, bottom: 34, right: 0),
            contentWidth: 132
        ) == nil)

        // Sheet or split column not spanning window top edge -> skip.
        #expect(PhoneScreenshotStatusBarLayout.slot(
            hostFrameInWindow: CGRect(x: 0, y: 120, width: 402, height: 58),
            windowBounds: portraitBounds,
            safeAreaInsets: portraitSafe
        ) == nil)
        #expect(PhoneScreenshotStatusBarLayout.slot(
            hostFrameInWindow: CGRect(x: 120, y: 62, width: 282, height: 58),
            windowBounds: portraitBounds,
            safeAreaInsets: portraitSafe
        ) == nil)
    }

    @Test func phoneStatusBarLockupRendersRepositoryText() throws {
        let renderer = ImageRenderer(content: PersonaScreenshotRepoLockup()
            .padding(Theme.Space.xs)
            .background(Color.white)
            .environment(AppModel.shared))
        renderer.scale = 2
        let image = try #require(renderer.uiImage)
        #expect(image.size.width > 80 && image.size.width < 170)
        #expect(image.size.height > 12 && image.size.height < 30)
    }

    private func allViews(_ v: UIView) -> [UIView] { [v] + v.subviews.flatMap(allViews) }
}
