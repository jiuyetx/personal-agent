import SwiftUI
import UserNotifications

@main
struct PersonalAgentApp: App {
    @State private var account: Account
    @Environment(\.scenePhase) private var scenePhase

    init() {
        let account = Account()
        _account = State(initialValue: account)
        UNUserNotificationCenter.current().delegate = account.mailAlerts
    }

    private struct Watch: Equatable {
        let active: Bool
        let tag: String?
        let accounts: [String]
    }

    var body: some Scene {
        WindowGroup {
            @Bindable var alerts = account.mailAlerts
            HomeView()
                .environment(account)
                .sheet(item: $alerts.target) { target in
                    MailNotificationView(target: target).environment(account)
                }
                .task(id: scenePhase) {
                    guard scenePhase == .active, account.session == nil else { return }
                    #if DEBUG
                    guard !ProcessInfo.processInfo.arguments.contains("-SkipSessionRestore") else { return }
                    #endif
                    await account.verify()
                }
                .task(id: Watch(active: scenePhase == .active, tag: account.session?.tag, accounts: alerts.accounts)) {
                    if scenePhase == .active { await alerts.run(account, foreground: true) }
                }
        }
        .backgroundTask(.appRefresh(MailAlerts.refreshID)) { [account] in
            await account.mailAlerts.backgroundRefresh(account)
        }
    }
}

extension Color {
    static let agentGreen = Color.accentColor
}
