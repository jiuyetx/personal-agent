import SwiftUI

/// A small sprout echoes the two leaves in the app icon.
struct AgentAvatar: View {
    private let pine = Color(red: 0.055, green: 0.25, blue: 0.21)
    private let shade = Color(red: 0.65, green: 0.80, blue: 0.74)

    var body: some View {
        ZStack {
            Ellipse().fill(pine.opacity(0.14)).frame(width: 80, height: 9).blur(radius: 6).offset(y: 65)
            Capsule().fill(pine).frame(width: 4, height: 24).rotationEffect(.degrees(8)).offset(y: -40)
            leaf.frame(width: 33, height: 21).rotationEffect(.degrees(-17)).offset(x: 15, y: -53)
            leaf.frame(width: 25, height: 16).scaleEffect(x: -1).rotationEffect(.degrees(18)).offset(x: -10, y: -49)
            RoundedRectangle(cornerRadius: 23, style: .continuous)
                .fill(LinearGradient(colors: [.white, shade], startPoint: .top, endPoint: .bottom))
                .frame(width: 62, height: 42).offset(y: 33)
            Capsule().fill(LinearGradient(colors: [.mint, pine], startPoint: .top, endPoint: .bottom))
                .frame(width: 122, height: 32).offset(y: 5)
            RoundedRectangle(cornerRadius: 39, style: .continuous)
                .fill(RadialGradient(colors: [.white, Color(red: 0.98, green: 1, blue: 0.95), shade],
                                     center: UnitPoint(x: 0.40, y: 0.17), startRadius: 10, endRadius: 79))
                .overlay(RoundedRectangle(cornerRadius: 39, style: .continuous).stroke(.white.opacity(0.72), lineWidth: 1))
                .shadow(color: pine.opacity(0.20), radius: 5, y: 7)
                .frame(width: 111, height: 88)
            RoundedRectangle(cornerRadius: 25, style: .continuous)
                .fill(LinearGradient(colors: [pine, Color(red: 0.12, green: 0.37, blue: 0.30)], startPoint: .top, endPoint: .bottom))
                .frame(width: 85, height: 50)
                .overlay {
                    HStack(spacing: 28) {
                        ForEach(0..<2, id: \.self) { _ in
                            Capsule().fill(Color(red: 0.83, green: 1, blue: 0.87))
                                .frame(width: 7, height: 14).shadow(color: .mint.opacity(0.7), radius: 4)
                        }
                    }.offset(y: -3)
                    Path { path in
                        path.move(to: CGPoint(x: 37, y: 32))
                        path.addQuadCurve(to: CGPoint(x: 48, y: 32), control: CGPoint(x: 42.5, y: 38))
                    }.stroke(.white, style: StrokeStyle(lineWidth: 2.5, lineCap: .round))
                }.offset(y: 4)
        }
        .frame(width: 146, height: 148)
        .accessibilityHidden(true)
    }

    private var leaf: some View {
        UnevenRoundedRectangle(topLeadingRadius: 20, bottomTrailingRadius: 20)
            .fill(LinearGradient(colors: [Color(red: 0.58, green: 0.86, blue: 0.56), Color(red: 0.05, green: 0.51, blue: 0.37)],
                                 startPoint: .top, endPoint: .bottom))
    }
}
