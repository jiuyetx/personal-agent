import SwiftUI

@main
struct PersonalAgentApp: App {
    @State private var account = Account()
    @Environment(\.scenePhase) private var scenePhase

    var body: some Scene {
        WindowGroup {
            HomeView()
                .environment(account)
                .task(id: scenePhase) {
                    guard scenePhase == .active, account.session == nil else { return }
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
