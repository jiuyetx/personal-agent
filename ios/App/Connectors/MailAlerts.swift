import BackgroundTasks
import Foundation
import Observation
import UserNotifications

struct MailAlertBatch: Decodable, Sendable {
    let cursor: String
    let ids: [String]
    let reset: Bool
}

// Persist only synchronization metadata. A new login must explicitly opt in.
struct MailCheckpoint: Codable, Equatable, Sendable {
    var cursor: String
    var recent: [String] = []
    var reset = false

    mutating func consume(_ batch: MailAlertBatch) throws -> [String] {
        guard let next = UInt64(batch.cursor), next > 0,
              batch.reset || next >= (UInt64(cursor) ?? 0) else { throw AgentError.invalidResponse }
        var seen = Set(recent)
        let fresh = batch.ids.filter { seen.insert($0).inserted }
        recent = Array((recent + fresh).suffix(128))
        cursor = batch.cursor
        reset = reset || batch.reset
        return fresh
    }
}

struct MailTarget: Identifiable, Sendable, Equatable {
    let tag: String
    let account: String
    let message: String
    var id: String { "mail.\(tag).\(account).\(message)" }

    init(tag: String, account: String, message: String) {
        self.tag = tag
        self.account = account
        self.message = message
    }

    init?(identifier: String) {
        let parts = identifier.split(separator: ".").map(String.init)
        guard parts.count == 4, parts[0] == "mail", Webchat.isID(parts[1]), Webchat.isID(parts[2]),
              parts[3].count <= 64, parts[3].allSatisfy(\.isHexDigit) else { return nil }
        self.init(tag: parts[1], account: parts[2], message: parts[3])
    }
}

@MainActor
protocol MailNotificationSink {
    func allowed(request: Bool) async throws -> Bool
    func post(_ notice: UNNotificationRequest) async throws
    func remove(_ ids: [String])
}

struct SystemMailNotifications: MailNotificationSink {
    func allowed(request: Bool) async throws -> Bool {
        let center = UNUserNotificationCenter.current()
        if request { return try await center.requestAuthorization(options: [.alert, .sound]) }
        let status = await center.notificationSettings().authorizationStatus
        return status == .authorized || status == .provisional || status == .ephemeral
    }

    func post(_ notice: UNNotificationRequest) async throws {
        try await UNUserNotificationCenter.current().add(notice)
    }

    func remove(_ ids: [String]) {
        guard !ids.isEmpty else { return }
        DispatchQueue.global(qos: .utility).async {
            let center = UNUserNotificationCenter.current()
            center.removePendingNotificationRequests(withIdentifiers: ids)
            center.removeDeliveredNotifications(withIdentifiers: ids)
        }
    }
}

@Observable @MainActor
final class MailAlerts: NSObject, UNUserNotificationCenterDelegate {
    nonisolated static let refreshID = (Bundle.main.bundleIdentifier ?? "PersonalAgent") + ".mail-refresh"
    private let notifications: any MailNotificationSink

    init(notifications: any MailNotificationSink = SystemMailNotifications()) {
        self.notifications = notifications
    }

    private var tag: String?
    private var checkpoints: [String: MailCheckpoint] = [:]
    private(set) var problems: [String: String] = [:]
    private(set) var checking = Set<String>()
    private(set) var scheduleProblem: String?
    private var pending: MailTarget?
    var target: MailTarget? {
        get {
            guard let pending, pending.tag == tag, enabled(pending.account) else { return nil }
            return pending
        }
        set { pending = newValue }
    }
    var accounts: [String] { checkpoints.keys.sorted() }
    func enabled(_ id: String) -> Bool { checkpoints[id] != nil }
    func missedHistory(_ id: String) -> Bool { checkpoints[id]?.reset == true }

    private var storageKey: String { "mail.alerts." + (tag ?? "") }

    func bind(_ value: String?) {
        if let tag, tag != value {
            for id in accounts { clearNotices(id) }
            UserDefaults.standard.removeObject(forKey: storageKey)
            pending = nil
        }
        tag = value
        problems = [:]
        checking = []
        checkpoints = [:]
        if value != nil, let data = UserDefaults.standard.data(forKey: storageKey),
           let saved = try? JSONDecoder().decode([String: MailCheckpoint].self, from: data) {
            checkpoints = saved
        }
        schedule()
    }

    private func save() {
        if let data = try? JSONEncoder().encode(checkpoints) {
            UserDefaults.standard.set(data, forKey: storageKey)
        }
    }

    private func clearNotices(_ id: String) {
        guard let tag, let checkpoint = checkpoints[id] else { return }
        let ids = checkpoint.recent.map { MailTarget(tag: tag, account: id, message: $0).id }
        notifications.remove(ids)
    }

    func disable(_ id: String) {
        clearNotices(id)
        checkpoints[id] = nil
        problems[id] = nil
        if pending?.account == id { pending = nil }
        save()
        schedule()
    }

    func enable(_ link: LinkedGoogleAPI) async {
        let id = link.link.id
        guard tag == link.tag, !enabled(id), checking.insert(id).inserted else { return }
        defer { if tag == link.tag { checking.remove(id) } }
        do {
            guard try await notifications.allowed(request: true) else {
                throw AgentError.unavailable("请在系统设置中允许 Personal Agent 发送通知。")
            }
            let baseline: MailAlertBatch = try await link.call(.alerts)
            guard tag == link.tag, !Task.isCancelled else { return }
            var checkpoint = MailCheckpoint(cursor: "0")
            _ = try checkpoint.consume(baseline)
            checkpoints[id] = checkpoint
            problems[id] = nil
            save()
            schedule()
        } catch {
            if tag == link.tag {
                problems[id] = error as? AgentError == .http(404)
                    ? "请确认服务器已更新邮件提醒接口，且邮箱仍已连接。"
                    : GoogleConnections.explain(error)
            }
        }
    }

    func backgroundRefresh(_ account: Account) async {
        // A cold launch may occur while the keychain is locked. Schedule the
        // next opportunity first and keep the saved login's protection intact.
        schedule(restoring: account.session == nil)
        if account.session == nil {
            await account.verify()
            if account.session == nil && account.problem == nil && !Task.isCancelled { schedule() }
        }
        await run(account, foreground: false)
    }

    private func schedule(restoring: Bool = false) {
        let scheduler = BGTaskScheduler.shared
        scheduleProblem = nil
        guard restoring || !checkpoints.isEmpty else {
            scheduler.cancel(taskRequestWithIdentifier: Self.refreshID)
            return
        }
        let request = BGAppRefreshTaskRequest(identifier: Self.refreshID)
        request.earliestBeginDate = Date(timeIntervalSinceNow: 15 * 60)
        do { try scheduler.submit(request) }
        catch { scheduleProblem = "后台刷新不可用，打开应用后会补查。" }
    }

    func run(_ account: Account, foreground: Bool) async {
        guard let session = account.session, let api = account.api, session.tag == tag, !accounts.isEmpty else { return }
        await withTaskGroup(of: Void.self) { group in
            for id in accounts {
                group.addTask { [weak self] in
                    await self?.watch(id, api: api, session: session, account: account, foreground: foreground)
                }
            }
        }
    }

    private func watch(_ id: String, api: Webchat, session: CloudSession, account: Account, foreground: Bool) async {
        var retry = 5
        while !Task.isCancelled, session.tag == tag, let before = checkpoints[id] {
            do {
                guard try await notifications.allowed(request: false) else {
                    if session.tag == tag && enabled(id) { problems[id] = "系统通知已关闭，请在设置中允许通知。" }
                    return
                }
                guard !Task.isCancelled, session.tag == tag, before == checkpoints[id] else { return }
                let batch: MailAlertBatch = try await api.connector(.alerts, session: session,
                    fields: ["account": id, "cursor": before.cursor, "action": foreground ? "watch" : ""])
                guard !Task.isCancelled, session.tag == tag, before == checkpoints[id] else { return }
                var after = before
                var delivered = before
                for message in try after.consume(batch) {
                    try Task.checkCancellation()
                    let target = MailTarget(tag: session.tag, account: id, message: message)
                    let content = UNMutableNotificationContent()
                    content.title = "Gmail · 重要未读邮件"
                    content.body = "打开 Personal Agent 查看详情。"
                    content.sound = .default
                    content.threadIdentifier = "gmail." + id
                    try await notifications.post(UNNotificationRequest(identifier: target.id, content: content, trigger: nil))
                    guard session.tag == tag, delivered == checkpoints[id] else {
                        notifications.remove([target.id])
                        return
                    }
                    // Keep the old cursor until all notifications succeed.
                    delivered.recent = Array((delivered.recent + [message]).suffix(128))
                    checkpoints[id] = delivered
                    save()
                }
                checkpoints[id] = after
                problems[id] = nil
                if after != before { save() }
                retry = 5
                if !foreground { return }
                try await Task.sleep(for: .seconds(1))
            } catch {
                guard !Task.isCancelled, session.tag == tag, enabled(id) else { return }
                if error as? AgentError == .http(401) { account.expire(); return }
                if error as? AgentError == .http(404) {
                    disable(id)
                    problems[id] = "邮箱或提醒接口已断开，请检查连接后重新开启。"
                    return
                }
                problems[id] = GoogleConnections.explain(error)
                if !foreground || error as? AgentError == .http(428) { return }
                try? await Task.sleep(for: .seconds(retry))
                retry = min(120, retry * 2)
            }
        }
    }

    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter,
        willPresent notification: UNNotification) async -> UNNotificationPresentationOptions {
        if PushLocation(payload: notification.request.content.userInfo) != nil {
            await MainActor.run { AgentPush.shared.deliveryVersion += 1 }
        }
        return [.banner, .list, .sound]
    }

    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter,
        didReceive response: UNNotificationResponse) async {
        if let push = PushLocation(payload: response.notification.request.content.userInfo) {
            await MainActor.run { AgentPush.shared.destination = push }
            return
        }
        guard let destination = MailTarget(identifier: response.notification.request.identifier) else { return }
        await MainActor.run { self.pending = destination }
    }
}
