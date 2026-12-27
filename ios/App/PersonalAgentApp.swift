import SwiftUI

@main
struct PersonalAgentApp: App {
    @State private var account = Account()

    var body: some Scene {
        WindowGroup {
            HomeView()
                .environment(account)
                .task {
                    #if DEBUG
                    guard !ProcessInfo.processInfo.arguments.contains("-SkipSessionRestore") else { return }
                    #endif
                    await account.verify()
                }
        }
    }
}

extension Color {
    static let agentGreen = Color.accentColor
}
