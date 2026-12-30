import SwiftUI

/// Design tokens for the minimalist visual system. Semantic colors stay on
/// system materials so dark mode and accessibility sizes keep working; brand
/// color comes from the AccentColor asset (see Color.agentGreen).
extension Color {
    /// Hairline stroke for cards that float on the grouped background.
    static let hairline = Color.primary.opacity(0.08)
}

/// Shared empty state: an unDraw illustration (CC0) above a short title and
/// explanation. Used instead of ContentUnavailableView where a custom image
/// is wanted.
struct EmptyState: View {
    let image: String
    let title: String
    var message: String?
    var tint: Color = .secondary

    var body: some View {
        VStack(spacing: 12) {
            Image(image)
                .resizable()
                .scaledToFit()
                .frame(maxWidth: 200)
                .accessibilityHidden(true)
            Text(title)
                .font(.headline)
            if let message, !message.isEmpty {
                Text(message)
                    .font(.subheadline)
                    .foregroundStyle(tint)
                    .multilineTextAlignment(.center)
            }
        }
        .frame(maxWidth: .infinity)
        .padding(.horizontal, 32)
        .padding(.vertical, 24)
    }
}
