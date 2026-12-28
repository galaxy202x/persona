import SwiftUI

extension EnvironmentValues {
    /// Set by the iPhone chat roots only, never by the Agents page or a nested composer.
    @Entry var phoneChatComposer = false
}

extension Theme {
    /// Shared geometry for the iPhone reading layout. The two fields have the same resting baseline.
    nonisolated enum PhoneChats {
        static let inset = Space.l + Space.xs
        static let editorInset = Space.m
        static let restingHeight = Size.tapTarget + Space.s
        static let editorCorner = Space.xl
        static let editorLine = Size.wellXS - Size.line
        static let editorFoot = Space.xxs
        static let editorReserve = Size.tapTarget - Space.s
        static let pageControls = Size.tapTarget + Space.s
        static let editorMinTop = Size.avatarXL
        static func lineLimit(viewport: CGFloat, line: CGFloat) -> Int {
            guard viewport > 0, line > 0 else { return editorLimit }
            let available = viewport - Size.box120 - editorToolbar - Space.l
            return max(2, min(editorLimit, Int(available / line)))
        }
        static let editorToolbar = Size.avatarXL
        static let editorLimit = 7
        static let editorExpandAt = 5
        static let editorShadow = Color.black.opacity(0.085)
        static let editorBlue = Color(red: 0, green: 155.0 / 255, blue: 1)
        static var editorAccent: Color { ThemeColor.current == .style && StyleSpec.current.usesGlass ? editorBlue : Theme.accent }
        static let historyLead = Size.box50
        static let historyTravel: CGFloat = 0.68
        static let tabHeight = Size.avatarXL
        static func tabWidth(for count: Int) -> CGFloat {
            // Four slots leave a little more breathing room at the edges. Wider strips share what fits.
            Size.box80 + Space.sm - (count == 4 ? Space.xs / 3 : 0)
        }
        static let indicatorClearance = Space.l + Space.xxs
        /// Keep the home indicator and its gesture band clear, even in landscape. A keyboard is not a window inset.
        static func bottomAllowance(_ inset: CGFloat) -> CGFloat {
            min(Space.l, max(0, inset - indicatorClearance))
        }
        static let pillWidth = Size.box64 + Space.xxs
        static let pillHeight = Size.tapTarget - Space.xs
        static let raisedWidth = pillWidth + Space.s
        static let raisedHeight = Size.avatarL
        static let tabMark = Size.iconXS + Size.line
        static let ribbonBox = Size.icon
        static let tabSurface = Color(white: 250.0 / 255)
        static let tabPill = Color(white: 232.0 / 255)
        static let tabSelected = Color(white: 24.0 / 255)
        static let tabNormal = Color(white: 120.0 / 255)
        static let tabFixed = Color(white: 170.0 / 255)
        static let tabMovable = Color(white: 110.0 / 255)
        static let editingRibbonOpacity = 0.63
        static let markRise = Space.xs
        static let fullBadgeRise = Space.sm
        static let cardHeight = Size.box120 + Space.xs + Size.line
        static let cardGap = Space.l + Size.line
        static let cardRadius = Radius.panel + Size.line
        static let cardStroke = Size.lineMedium / 2
        static let cardMark = Size.wellS
        static let headerGap = cardGap
        static let searchInk = Color(white: 125.0 / 255)
        static let searchIcon = Size.iconS
        @MainActor static func fieldHeight(_ typeSize: DynamicTypeSize) -> CGFloat {
            // The composer grows with its tool row, not with the keyboard or a text field's AX bounds.
            restingHeight + Size.avatarXL * max(0, Theme.sizeScale(typeSize) - Theme.sizeScale(.large))
        }
        static let doneWidth = Size.box72 + Size.line
        static let doneHeight = Size.tapTarget + Size.line
        static let tilt = 0.7
        static let halfCycle: TimeInterval = 0.18
        static let shuffle = Animation.timingCurve(0.42, 0, 0.58, 1, duration: halfCycle)
        static let liftHeight = Space.xl
        static let liftScale: CGFloat = 1.13
        static let dragOpacity = 0.86
        static let menuWidth = Size.box200
        static let menuShade = Color.black.opacity(0.17)
        static let snapDistance = Size.tapTarget
        static let snapSlop = Space.sm
        static let cardShade = Color.black.opacity(0.06)
        static let liftShade = Color.black.opacity(0.16)
        static let hold: TimeInterval = 0.32
        static let editHold: TimeInterval = 0.18

        static func canvas(_ scheme: ColorScheme) -> Color {
            scheme == .light && StyleSpec.current.usesGlass ? Color(white: 252.0 / 255) : Theme.pageBackground
        }

        static func paper(_ scheme: ColorScheme) -> Color {
            scheme == .light && StyleSpec.current.usesGlass ? .white : Theme.card
        }

        static func edge(_ scheme: ColorScheme) -> Color {
            scheme == .light && StyleSpec.current.usesGlass
                ? Color(red: 230.0 / 255, green: 230.0 / 255, blue: 232.0 / 255) : Theme.cardStroke
        }

        static func ink(_ scheme: ColorScheme) -> Color {
            scheme == .light ? Color(red: 23.0 / 255, green: 23.0 / 255, blue: 25.0 / 255) : Theme.primaryText
        }

        static func quiet(_ scheme: ColorScheme) -> Color {
            scheme == .light ? Color(red: 133.0 / 255, green: 133.0 / 255, blue: 139.0 / 255) : .secondary
        }
    }
}

/// A two-stroke history mark, also used at the top of More and the preview in Settings.
struct HistoryMark: View {
    var roomy = false

    var body: some View {
        VStack(alignment: .leading, spacing: roomy ? Theme.Space.s : Theme.Space.sm) {
            Capsule().fill(Theme.primaryText).frame(width: roomy ? Theme.PhoneChats.tabMark : Theme.Size.iconXS, height: Theme.Size.rule)
            Capsule().fill(Theme.primaryText).frame(width: Theme.Size.markXS + (roomy ? Theme.Size.line : 0), height: Theme.Size.rule)
        }
        .accessibilityHidden(true)
    }
}

struct PhoneMoreControls<History: View, Settings: View>: View {
    let phoneMore: Bool
    let history: History
    let settings: Settings

    var body: some View {
        HStack(alignment: phoneMore ? .center : .top, spacing: phoneMore ? Theme.Space.s : nil) {
            history
            Spacer(minLength: Theme.Space.s)
            settings
        }
    }
}

#if os(iOS)
/// Keep the ends of the scroll view visible behind the floating controls, without tinting the cards.
struct PhoneMoreEdge: View {
    var top: Bool
    @Environment(\.colorScheme) private var scheme
    @Environment(\.accessibilityReduceTransparency) private var solid

    var body: some View {
        let paper = Theme.PhoneChats.canvas(scheme)
        Group {
            if top {
                // Keep the entire control row opaque. Only the gap below the row fades into the grid.
                paper.ignoresSafeArea(.container, edges: .top)
                    .overlay(alignment: .bottom) {
                        if !solid {
                            LinearGradient(colors: [paper, paper.opacity(0)], startPoint: .top, endPoint: .bottom)
                                .frame(height: Theme.PhoneChats.headerGap)
                                .offset(y: Theme.PhoneChats.headerGap)
                        }
                    }
            } else {
                LinearGradient(colors: solid ? [paper, paper] : [paper, paper.opacity(0.95), paper.opacity(0)],
                               startPoint: .bottom, endPoint: .top)
                    .padding(.top, -Theme.Space.s)
                    .ignoresSafeArea(.container, edges: .bottom)
            }
        }
        .allowsHitTesting(false)
        .accessibilityHidden(true)
    }
}

struct PhoneBarMenuRow: LabelStyle {
    func makeBody(configuration: Configuration) -> some View {
        HStack(spacing: Theme.Space.s) {
            configuration.title.font(Theme.Font.secondaryMedium).lineLimit(1).minimumScaleFactor(0.8)
            Spacer(minLength: Theme.Space.flush)
            configuration.icon.font(Theme.Font.secondary).fontWeight(StyleSpec.current.icons.weight)
                .accessibilityHidden(true)
        }
        .padding(.horizontal, Theme.Space.l).tapTargetHeight().contentShape(.rect)
    }
}

/// The small illustrations use the same objects as the navigation marks. There is no tile behind them.
/// Draw the few objects whose front and back need distinct materials on a shared 32-unit artboard.
private nonisolated enum PhoneObject: String {
    case agents, home, inbox, todos, kb, machines, folder

    func draw(in context: inout GraphicsContext, size: CGSize, tint: Color) {
        context.scaleBy(x: size.width / 32, y: size.height / 32)
        func rect(_ x: CGFloat, _ y: CGFloat, _ w: CGFloat, _ h: CGFloat, _ r: CGFloat) -> Path {
            Path(roundedRect: CGRect(x: x, y: y, width: w, height: h), cornerRadius: r, style: .continuous)
        }
        func glaze(_ light: Color, _ deep: Color, _ top: CGFloat = 0, _ bottom: CGFloat = 32) -> GraphicsContext.Shading {
            .linearGradient(Gradient(colors: [light, deep]), startPoint: CGPoint(x: 12, y: top), endPoint: CGPoint(x: 18, y: bottom))
        }
        switch self {
        case .agents:
            context.fill(rect(4, 2, 27, 23, 6), with: glaze(.cyan, tint))
            context.fill(rect(0, 7, 27, 23, 6), with: glaze(.indigo, tint, 7))
            var prompt = Path()
            prompt.move(to: CGPoint(x: 6, y: 14))
            prompt.addLine(to: CGPoint(x: 11, y: 18))
            prompt.addLine(to: CGPoint(x: 6, y: 22))
            context.stroke(prompt, with: .color(.white), style: StrokeStyle(lineWidth: 2.5, lineCap: .round, lineJoin: .round))
            context.fill(rect(13, 21, 8, 2.5, 1.25), with: .color(.white))
        case .home:
            context.fill(rect(1, 1, 13, 17, 4), with: glaze(.yellow, .orange, 1, 18))
            context.fill(rect(17, 1, 14, 11, 4), with: glaze(.orange, tint, 1, 12))
            context.fill(rect(1, 21, 13, 10, 4), with: glaze(.orange, tint, 21, 31))
            context.fill(rect(17, 15, 14, 16, 4), with: glaze(.yellow, .orange, 15, 31))
        case .inbox, .folder:
            let folder = self == .folder
            if folder { context.fill(rect(1, 3, 13, 9, 3), with: .color(tint)) }
            context.fill(rect(1, folder ? 6 : 2, 30, 24, 5), with: .color(tint))
            context.fill(rect(4, folder ? 9 : 5, 24, 17, 3), with: .color(.white.opacity(0.65)))
            context.fill(rect(4, folder ? 11 : 9, 24, 15, 3), with: .color(.white))
            var front = rect(0, 13, 32, 17, 5)
            if !folder { front = front.subtracting(rect(10, 10, 12, 8, 4)) }
            context.fill(front, with: glaze(folder ? .cyan : .orange, tint, 13, 34))
        case .todos:
            context.fill(rect(2, 4, 28, 27, 6), with: glaze(.cyan, tint, 4, 27))
            context.fill(rect(4, 11, 24, 18, 4), with: .color(.white))
            for x: CGFloat in [8, 21] { context.fill(rect(x, 1, 3, 7, 1.5), with: .color(tint)) }
            var tick = Path()
            tick.move(to: CGPoint(x: 10, y: 20))
            tick.addLine(to: CGPoint(x: 14, y: 24))
            tick.addLine(to: CGPoint(x: 22, y: 16))
            context.stroke(tick, with: .color(tint), style: StrokeStyle(lineWidth: 3, lineCap: .round, lineJoin: .round))
        case .kb:
            context.fill(rect(1, 3, 8, 27, 2.5), with: glaze(.purple, tint))
            context.fill(rect(10, 1, 7, 29, 2.5), with: glaze(.cyan, tint))
            context.fill(rect(3, 8, 4, 2, 1), with: .color(.white.opacity(0.86)))
            context.fill(rect(12, 23, 3, 2, 1), with: .color(.white.opacity(0.86)))
            context.translateBy(x: 17, y: 6)
            context.rotate(by: .degrees(-16))
            context.fill(rect(0, 0, 8, 26, 2.5), with: glaze(.indigo, .purple, 0, 24))
            context.fill(rect(2, 16, 4, 2, 1), with: .color(.white.opacity(0.86)))
        case .machines:
            context.fill(rect(1, 4, 26, 20, 4), with: .color(tint))
            context.fill(rect(3, 6, 22, 15, 2), with: glaze(.mint, tint, 4, 25))
            context.fill(rect(0, 24, 18, 3, 1.5), with: .color(tint))
            context.fill(rect(18, 10, 14, 21, 4), with: .color(.white))
            context.fill(rect(19.5, 11.5, 11, 18, 3), with: glaze(.teal, tint, 10, 29))
            context.fill(rect(23, 26, 4, 1.5, 1), with: .color(.white))
        }
    }
}

struct PhoneToolMark: View {
    let card: MorePage.Card

    private var drawing: PhoneObject? {
        if card.symbol == Theme.Icon.folder { return .folder }
        if card.symbol == Theme.Icon.todo { return .todos }
        return PhoneObject(rawValue: card.id)
    }

    var body: some View {
        Group {
            if let drawing {
                Canvas { context, size in drawing.draw(in: &context, size: size, tint: card.color) }
            } else {
                ThemedIcon(card.symbol.isEmpty ? Theme.Icon.plugins : card.symbol, fitted: true)
                    .symbolRenderingMode(.palette).symbolVariant(.fill)
                    .foregroundStyle(card.color.gradient, card.color.opacity(0.65), card.color.opacity(0.38))
            }
        }
        .frame(width: Theme.PhoneChats.cardMark, height: Theme.PhoneChats.cardMark, alignment: .leading)
        .accessibilityHidden(true)
    }
}

/// Only the artwork moves. The button, transition source and touch anchor keep their layout frames.
private struct PhoneCardShuffle: ViewModifier {
    let active: Bool
    let id: String
    @Environment(\.scenePhase) private var phase
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @State private var visible = false
    @State private var reverse = false

    func body(content: Content) -> some View {
        let moving = active && visible && phase == .active && !reduceMotion
        let step = id.utf8.reduce(0) { ($0 + Int($1)) % 11 }
        let tilt = step.isMultiple(of: 2) ? Theme.PhoneChats.tilt : -Theme.PhoneChats.tilt
        let delay = Theme.PhoneChats.halfCycle * Double(step) / 11
        return content
            .rotationEffect(.degrees(moving ? (reverse ? tilt : -tilt) : 0))
            .animation(moving ? Theme.PhoneChats.shuffle.repeatForever(autoreverses: true).delay(delay) : nil, value: reverse)
            .onScrollVisibilityChange(threshold: 0.01) { visible = $0 }
            .onChange(of: moving, initial: true) { _, on in reverse = on }
            .onDisappear { visible = false; reverse = false }
    }
}

/// Outside the transition source's clip. The static shadow belongs to a simple silhouette, not the
/// moving text, badge or artwork. The lifted copy draws its own shadow instead.
struct PhoneTileShadow: View {
    @Environment(\.colorScheme) private var scheme
    @Environment(\.accessibilityReduceTransparency) private var solid

    var body: some View {
        if scheme == .light && !solid {
            RoundedRectangle(cornerRadius: Theme.PhoneChats.cardRadius, style: .continuous)
                .fill(Theme.PhoneChats.paper(scheme))
                .shadow(color: Theme.PhoneChats.cardShade, radius: Theme.Space.l, y: Theme.Space.xs)
                .allowsHitTesting(false)
                .accessibilityHidden(true)
        }
    }
}

struct PhoneTileFace: View {
    let card: MorePage.Card
    var shuffling: Bool
    var badge: Int?
    /// While lifted, keep the label laid out at its source size. Only the paper and one mark change bounds.
    var sourceSize: CGSize? = nil
    var dockWidth: CGFloat? = nil
    var raised = false
    @Environment(\.colorScheme) private var scheme
    @Environment(\.accessibilityReduceTransparency) private var solid
    @Environment(\.dynamicTypeSize) private var typeSize

    private var docked: Bool { dockWidth != nil }
    private var dockHeight: CGFloat { raised ? Theme.PhoneChats.raisedHeight : Theme.PhoneChats.pillHeight }

    var body: some View {
        let radius = docked ? dockHeight / 2 : Theme.PhoneChats.cardRadius
        let shape = RoundedRectangle(cornerRadius: radius, style: .continuous)
        face
            .frame(width: sourceSize?.width, height: sourceSize?.height)
            .opacity(docked ? 0 : 1)
            .frame(width: dockWidth ?? sourceSize?.width, height: docked ? dockHeight : sourceSize?.height)
            .overlay(alignment: .bottomLeading) { mark }
            .clipShape(shape)
            .background {
                if raised && !solid {
                    Color.clear.lensSurface(in: shape)
                        .background(Theme.PhoneChats.paper(scheme).opacity(0.68), in: shape)
                        .shadow(color: Theme.PhoneChats.liftShade, radius: Theme.Space.m, y: Theme.Space.xs)
                } else if sourceSize != nil && !solid {
                    shape.fill(Theme.PhoneChats.paper(scheme))
                        .shadow(color: Theme.PhoneChats.liftShade, radius: Theme.Space.l, y: Theme.Space.xs)
                } else {
                    shape.fill(Theme.PhoneChats.paper(scheme))
                }
            }
            .overlay { shape.strokeBorder(Theme.PhoneChats.edge(scheme), lineWidth: Theme.PhoneChats.cardStroke) }
            .modifier(PhoneCardShuffle(active: shuffling, id: card.id))
            .contentShape(shape)
    }

    private var mark: some View {
        let side = docked ? Theme.PhoneChats.tabMark : Theme.PhoneChats.cardMark
        return ZStack {
            if docked { PhoneBarGlyph(card: card).foregroundStyle(Theme.PhoneChats.ink(scheme)) }
            else { PhoneToolMark(card: card) }
        }
        .transaction { $0.animation = nil }
        .frame(width: side, height: side)
        .padding(.leading, dockWidth.map { ($0 - side) / 2 } ?? Theme.PhoneChats.inset)
        .padding(.bottom, docked ? (dockHeight - side) / 2 : Theme.PhoneChats.inset)
        .accessibilityHidden(true)
    }

    private var face: some View {
        VStack(alignment: .leading, spacing: Theme.Space.flush) {
            HStack(alignment: .top, spacing: Theme.Space.xs) {
                Text(card.title).font(Theme.Font.body).fontWeight(.medium).shellScaled()
                    .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
                    .foregroundStyle(Theme.PhoneChats.ink(scheme))
                    .lineLimit(1).minimumScaleFactor(0.78)
                Spacer(minLength: Theme.Space.flush)
                if let badge { TabBarCount(count: badge) }
            }
            Spacer(minLength: Theme.Space.m)
            Color.clear.frame(height: Theme.PhoneChats.cardMark)
        }
        .padding(Theme.PhoneChats.inset)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .frame(minHeight: Theme.PhoneChats.cardHeight * max(1, Theme.sizeScale(typeSize) / Theme.sizeScale(.xLarge)))
    }
}

/// The prototype's ribbon, on its original 40-unit artboard. Each gradient is relative to its own path.
private struct PhoneChatRibbon: View {
    let selected: Bool
    @Environment(\.colorScheme) private var scheme
    @Environment(\.colorSchemeContrast) private var contrast

    private func shade(_ r: Double, _ g: Double, _ b: Double, gray: Double) -> Color {
        if selected { return Color(red: r / 255, green: g / 255, blue: b / 255) }
        let tone = contrast == .increased ? gray * 0.6 : gray
        return Color(white: (scheme == .light ? tone : 255 - tone) / 255)
    }

    var body: some View {
        Canvas { context, size in
            context.scaleBy(x: size.width / 40, y: size.height / 40)
            func paint(_ path: Path, _ gradient: Gradient, from a: CGPoint, to b: CGPoint) -> GraphicsContext.Shading {
                let box = path.cgPath.boundingBoxOfPath
                func point(_ unit: CGPoint) -> CGPoint {
                    CGPoint(x: box.minX + box.width * unit.x, y: box.minY + box.height * unit.y)
                }
                return .linearGradient(gradient, startPoint: point(a), endPoint: point(b))
            }
            var ink = Path()
            ink.move(to: CGPoint(x: 5.7, y: 27.9))
            ink.addCurve(to: CGPoint(x: 26.2, y: 3.8), control1: CGPoint(x: 4.9, y: 16), control2: CGPoint(x: 14, y: 4.1))
            ink.addCurve(to: CGPoint(x: 36.5, y: 15.4), control1: CGPoint(x: 33.8, y: 3.6), control2: CGPoint(x: 37.9, y: 8.6))
            ink.addCurve(to: CGPoint(x: 17.4, y: 28.4), control1: CGPoint(x: 34.9, y: 23.3), control2: CGPoint(x: 26.4, y: 30.6))
            ink.addLine(to: CGPoint(x: 20.8, y: 21.7))
            ink.addCurve(to: CGPoint(x: 30.8, y: 14.2), control1: CGPoint(x: 24.7, y: 23.2), control2: CGPoint(x: 30.4, y: 18.4))
            ink.addCurve(to: CGPoint(x: 26.5, y: 10.6), control1: CGPoint(x: 31, y: 11.7), control2: CGPoint(x: 29.4, y: 10))
            ink.addCurve(to: CGPoint(x: 9.9, y: 34.4), control1: CGPoint(x: 19, y: 11.8), control2: CGPoint(x: 14.7, y: 27.7))
            ink.addCurve(to: CGPoint(x: 6, y: 33.7), control1: CGPoint(x: 8.6, y: 36.2), control2: CGPoint(x: 6.4, y: 35.9))
            ink.closeSubpath()
            let blue = Gradient(stops: [
                .init(color: shade(130, 214, 255, gray: 160), location: 0),
                .init(color: shade(56, 154, 254, gray: 121), location: 0.52),
                .init(color: shade(49, 88, 236, gray: 87), location: 1)
            ])
            context.fill(ink, with: paint(ink, blue, from: .zero, to: CGPoint(x: 0.85, y: 1)))

            var turn = Path()
            turn.move(to: CGPoint(x: 6, y: 33.7))
            turn.addCurve(to: CGPoint(x: 26.8, y: 10.6), control1: CGPoint(x: 8.6, y: 22.9), control2: CGPoint(x: 17.9, y: 10))
            turn.addCurve(to: CGPoint(x: 15, y: 33.7), control1: CGPoint(x: 21.4, y: 12.6), control2: CGPoint(x: 20.2, y: 26.6))
            turn.addCurve(to: CGPoint(x: 6, y: 33.7), control1: CGPoint(x: 11.9, y: 38), control2: CGPoint(x: 6.5, y: 36.9))
            turn.closeSubpath()
            let deep = Gradient(colors: [shade(33, 73, 200, gray: 78), shade(40, 125, 255, gray: 108)])
            context.fill(turn, with: paint(turn, deep, from: CGPoint(x: 0, y: 0.7), to: CGPoint(x: 0.45, y: 0.12)))

            var fold = Path()
            fold.move(to: CGPoint(x: 2.3, y: 21))
            fold.addCurve(to: CGPoint(x: 20.9, y: 12), control1: CGPoint(x: 5, y: 12.5), control2: CGPoint(x: 14.2, y: 9.8))
            fold.addCurve(to: CGPoint(x: 6, y: 33.7), control1: CGPoint(x: 12.2, y: 15), control2: CGPoint(x: 8.1, y: 26.2))
            fold.addCurve(to: CGPoint(x: 2.3, y: 21), control1: CGPoint(x: 3.4, y: 31.3), control2: CGPoint(x: 0.6, y: 26.3))
            fold.closeSubpath()
            let sky = Gradient(colors: [shade(171, 235, 255, gray: 183), shade(40, 186, 250, gray: 133)])
            context.fill(fold, with: paint(fold, sky, from: .zero, to: CGPoint(x: 0.82, y: 1)))
        }
        .frame(width: Theme.PhoneChats.ribbonBox, height: Theme.PhoneChats.ribbonBox)
    }
}

struct PhoneBarGlyph: View {
    let card: MorePage.Card
    var selected = false

    @ViewBuilder var body: some View {
        if card.id == "assistant" {
            PhoneChatRibbon(selected: selected)
        } else {
            let symbol = card.symbol.isEmpty ? Theme.Icon.plugins : card.symbol
            let side = card.id == "more" ? Theme.Size.iconXS - Theme.Size.line : Theme.PhoneChats.tabMark
            ThemedIcon(Theme.Icon.outline(symbol), fitted: true)
                .symbolRenderingMode(.monochrome)
                .symbolVariant(selected ? .fill : .none)
                .frame(width: side, height: side)
        }
    }
}

/// A tab has one semantic owner: its Button. Render the existing styled glyphs and badges as
/// Canvas symbols, not live child views that the system tab bar can promote to extra buttons.
private struct PhoneTabArtwork<Artwork: View>: View {
    @ViewBuilder var artwork: Artwork

    var body: some View {
        Canvas { context, size in
            if let symbol = context.resolveSymbol(id: 0) {
                context.draw(symbol, at: CGPoint(x: size.width / 2, y: size.height / 2))
            }
        } symbols: {
            artwork.tag(0)
        }
        .allowsHitTesting(false)
        .accessibilityHidden(true)
    }
}

/// A single moving aperture paints the selected artwork. Only this decorative layer follows the finger;
/// the real buttons, their badges and their accessibility state never move during a sweep.
struct PhoneBarTrack: View {
    let bar: PhoneBarEditor
    let selection: ShellTabChoice
    @Environment(\.colorScheme) private var scheme
    @Environment(\.colorSchemeContrast) private var contrast
    @Environment(\.layoutDirection) private var direction
    @Environment(\.accessibilityReduceMotion) private var reduced
    @Environment(\.accessibilityReduceTransparency) private var solid

    var body: some View {
        GeometryReader { proxy in
            let index = bar.tabs.firstIndex { $0.choice == selection }
            if !bar.editing, let index, bar.lift?.fromBar != true {
                track(index: index, size: proxy.size)
            } else {
                marks(selected: false)
            }
        }
        .frame(height: Theme.PhoneChats.tabHeight)
        .allowsHitTesting(false).accessibilityHidden(true)
    }

    private func track(index: Int, size: CGSize) -> some View {
        let n = CGFloat(bar.tabs.count)
        let pitch = size.width / max(n, 1)
        let touching = bar.preview != nil
        let place = bar.preview ?? CGFloat(index)
        let x = (place - (n - 1) / 2) * pitch * (direction == .rightToLeft ? -1 : 1)
        let pressed = touching && !reduced
        let stretch = 1 + Theme.Motion.lensStretch * abs(place.rounded() - place) * 2
        let width = min(max(0, pitch - Theme.Space.xs), pressed ? Theme.PhoneChats.raisedWidth * stretch : Theme.PhoneChats.pillWidth)
        let height = pressed ? (solid ? Theme.PhoneChats.raisedHeight : Theme.PhoneChats.tabHeight) : Theme.PhoneChats.pillHeight
        let aperture = Capsule().frame(width: width, height: height).offset(x: x)
        let color = scheme == .dark || contrast == .increased ? Theme.Shell.segment : Theme.PhoneChats.tabPill
        return ZStack {
            aperture.foregroundStyle(color).opacity(pressed && !solid ? 0.55 : 1)
            marks(selected: false)
                .mask { Rectangle().overlay { aperture.blendMode(.destinationOut) }.compositingGroup() }
            if !solid && !reduced {
                Color.clear.frame(width: width, height: height)
                    .lensSurface(in: .capsule)
                    .overlay { rim }
                    .shadow(color: .black.opacity(scheme == .light ? 0.085 : 0.24),
                            radius: Theme.Space.xs, y: Theme.Space.xxs)
                    .opacity(pressed ? 1 : 0).offset(x: x)
            }
            marks(selected: true).mask { aperture }
        }
        .environment(\.layoutDirection, .leftToRight)
        .animation(reduced ? nil : Theme.Motion.state, value: touching)
    }

    /// Catch light on the same lens, leaving the refracting centre clear over the artwork.
    private var rim: some View {
        let glint = Color.white.opacity(scheme == .light ? 0.94 : 0.34)
        let shade = Color.black.opacity(scheme == .light ? 0.058 : 0.19)
        return Capsule().strokeBorder(
            LinearGradient(colors: [glint, glint.opacity(0.24), glint], startPoint: .top, endPoint: .bottom),
            lineWidth: Theme.Size.hairline)
            .overlay {
                Capsule().inset(by: Theme.Size.hairline).strokeBorder(
                    LinearGradient(colors: [.clear, shade], startPoint: .center, endPoint: .bottom),
                    lineWidth: Theme.Size.line)
            }
    }

    private func marks(selected: Bool) -> some View {
        HStack(spacing: Theme.Space.flush) {
            ForEach(bar.tabs) { card in
                PhoneTabArtwork {
                    PhoneBarGlyph(card: card, selected: selected)
                        .foregroundStyle(ink(for: card, selected: selected))
                }
                .frame(width: Theme.Size.well, height: Theme.Size.well)
                .opacity(bar.editing && card.id == "assistant" && contrast != .increased ? Theme.PhoneChats.editingRibbonOpacity : 1)
                .opacity(bar.lift?.card.id == card.id ? 0 : 1)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
                .transition(.identity)
            }
        }
        .environment(\.layoutDirection, direction)
    }

    private func ink(for card: MorePage.Card, selected: Bool) -> Color {
        if contrast == .increased { return Theme.primaryText }
        if bar.editing {
            if scheme == .dark { return bar.canMove(card) ? .primary : .secondary }
            return bar.canMove(card) ? Theme.PhoneChats.tabMovable : Theme.PhoneChats.tabFixed
        }
        if scheme == .dark { return selected ? Theme.primaryText : .secondary }
        return selected ? Theme.PhoneChats.tabSelected : Theme.PhoneChats.tabNormal
    }
}

struct PhoneTabFace: View {
    let card: MorePage.Card
    let badge: Int?
    let selected: Bool

    var body: some View {
        Color.clear.frame(width: Theme.Size.well, height: Theme.Size.well)
            .overlay(alignment: .topTrailing) {
                if let badge {
                    PhoneTabArtwork { TabBarCount(count: badge) }
                        .frame(width: Theme.Size.box64, height: Theme.Size.well)
                        .tabBarBadgeSpot()
                        .offset(y: badge > 99 ? -Theme.PhoneChats.fullBadgeRise : -Theme.PhoneChats.markRise)
                }
            }
            .dynamicTypeSize(...Theme.Shell.switchTypeSize)
            .frame(minWidth: Theme.Size.tapTarget, maxWidth: .infinity, minHeight: Theme.PhoneChats.tabHeight)
            .contentShape(.rect)
            .accessibilityShowsLargeContentViewer { PhoneBarGlyph(card: card, selected: selected); Text(card.title) }
    }
}
#endif

struct PhoneHistoryGlass: View {
    @Environment(\.accessibilityReduceTransparency) private var solid

    var body: some View {
        if solid {
            Theme.pageBackground
        } else {
            Rectangle().fill(.thinMaterial).overlay(Theme.pageBackground.opacity(0.36))
        }
    }
}
