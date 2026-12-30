import SwiftUI
import UserNotifications

@main
struct PersonalAgentApp: App {
    @UIApplicationDelegateAdaptor(AgentAppDelegate.self) private var appDelegate
    @AppStorage(AgentPush.preference) private var pushOptIn = ""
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

    private struct PushWatch: Equatable {
        let active: Bool
        let tag: String?
        let optIn: String
        let token: String?
    }

    var body: some Scene {
        WindowGroup {
            @Bindable var alerts = account.mailAlerts
            HomeView()
                .environment(account)
                .sheet(item: $alerts.target) { target in
                    MailNotificationView(target: target).environment(account)
                }
                .task(id: PushWatch(active: scenePhase == .active, tag: account.session?.tag,
                                    optIn: pushOptIn, token: AgentPush.shared.token)) {
                    if scenePhase == .active { await AgentPush.shared.sync(account, enabled: pushOptIn) }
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

struct PushLocation: Equatable, Sendable {
    let target: String
    let revision: Int?

    init?(deliveryURL url: URL) {
        guard url.scheme == "personalagent", url.host == "conversation",
              let id = url.path.split(separator: "/").first.map(String.init), url.path == "/" + id, Webchat.isID(id),
              let raw = URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems?
                .first(where: { $0.name == "revision" })?.value,
              let value = Int(raw), value > 0 else { return nil }
        target = id
        revision = value
    }

    init?(payload: [AnyHashable: Any]) {
        guard let id = payload["pa_target"] as? String, Webchat.isID(id),
              let kind = payload["pa_kind"] as? String,
              ["followup", "workflow", "turn"].contains(kind) else { return nil }
        let revision = payload["pa_revision"] as? Int
        guard kind != "turn" || (revision ?? 0) > 0 else { return nil }
        target = id
        self.revision = kind == "turn" ? revision : nil
    }
}

@MainActor @Observable
final class AgentPush {
    static let shared = AgentPush()
    static let preference = "agent-push-enabled-session"
    private(set) var token: String?
    private(set) var error: String?
    var destination: PushLocation?
    var deliveryVersion = 0
    private var registeredTag: String?
    private var registeredToken: String?
    private var registeredAt: Date?

    static var mode: String {
        Bundle.main.object(forInfoDictionaryKey: "AgentPushEnvironment") as? String == "production" ? "production" : "sandbox"
    }

    func receiveToken(_ data: Data) {
        token = data.map { String(format: "%02x", $0) }.joined()
        error = nil
    }

    func registrationFailed() {
        error = "系统未能注册 Agent 通知。请检查设备和推送签名配置。"
    }

    func setEnabled(_ enabled: Bool, account: Account) async throws {
        guard let session = account.session, let api = account.api else { throw AgentError.http(401) }
        if enabled {
            guard try await api.pushStatus(session).available else {
                throw AgentError.unavailable("服务端尚未启用 Agent 推送。")
            }
            let allowed = try await UNUserNotificationCenter.current().requestAuthorization(options: [.alert, .sound])
            guard allowed, account.session?.tag == session.tag else {
                throw AgentError.unavailable("请在 iOS 设置中允许通知。")
            }
            UserDefaults.standard.set(session.tag, forKey: Self.preference)
            UIApplication.shared.registerForRemoteNotifications()
        } else {
            if let token { try await api.pushDevice(session, token: token, mode: Self.mode, action: "remove") }
            // APNs may not have supplied a token in this launch. The server can remove
            // every device bound to this session through the same opt-out endpoint.
            else { try await api.removeSessionPushDevices(session) }
            UserDefaults.standard.removeObject(forKey: Self.preference)
            registeredTag = nil
            registeredToken = nil
            registeredAt = nil
            error = nil
        }
    }

    func sync(_ account: Account, enabled: String) async {
        guard let api = account.api, let session = account.session, enabled == session.tag else { return }
        let auth = await UNUserNotificationCenter.current().notificationSettings().authorizationStatus
        guard !Task.isCancelled, account.session?.tag == session.tag else { return }
        guard auth == .authorized || auth == .provisional else {
            try? await setEnabled(false, account: account)
            return
        }
        if token == nil { UIApplication.shared.registerForRemoteNotifications() }
        guard let token else { return }
        if registeredTag == session.tag && registeredToken == token,
           let registeredAt, Date.now.timeIntervalSince(registeredAt) < 3600 { return }
        do {
            try await api.pushDevice(session, token: token, mode: Self.mode, action: "register")
            guard !Task.isCancelled, account.session?.tag == session.tag else { return }
            registeredTag = session.tag
            registeredToken = token
            registeredAt = .now
            error = nil
        } catch {
            if !Task.isCancelled, account.session?.tag == session.tag { self.error = error.localizedDescription }
        }
    }
}

final class AgentAppDelegate: NSObject, UIApplicationDelegate {
    func application(_ application: UIApplication, didRegisterForRemoteNotificationsWithDeviceToken deviceToken: Data) {
        AgentPush.shared.receiveToken(deviceToken)
    }

    func application(_ application: UIApplication, didFailToRegisterForRemoteNotificationsWithError error: Error) {
        AgentPush.shared.registrationFailed()
    }
}
