import CryptoKit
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
            @Bindable var handoff = IngestHandoff.shared
            HomeView()
                .environment(account)
                .onOpenURL { url in
                    _ = handoff.receive(url)
                }
                .sheet(item: $alerts.target) { target in
                    MailNotificationView(target: target).environment(account)
                }
                .sheet(item: $handoff.pending) { draft in
                    IngestHandoffSheet(draft: draft) {
                        handoff.clear()
                    }
                    .environment(account)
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

/// Validates and stages `personalagent-ingest://handoff?...` URLs used by the
/// Share Extension in Free-Team signing mode (and optional HMAC verification
/// when an App Group shared secret is available). Never auto-uploads without
/// explicit user confirmation in `IngestHandoffSheet`.
struct IngestHandoffDraft: Identifiable, Equatable, Sendable {
    static let scheme = "personalagent-ingest"
    static let host = "handoff"
    static let maxURLBytes = 16_384
    static let maxTitleChars = 200
    static let maxSourceURLBytes = 4096
    static let maxTextChars = 8000
    static let maxClockSkewSeconds: TimeInterval = 300
    static let sharedGroup = "group.com.jiuyetx.PersonalAgent"
    static let sharedKeyDefaultsKey = "ingest-handoff-hmac-key-v1"

    let id = UUID()
    let sourceKind: String
    let sourceURL: String?
    let title: String?
    let text: String?
    let ocrText: String?
    let verifiedSignature: Bool

    init?(handoffURL url: URL, now: Date = .now) {
        let rawString = url.absoluteString
        guard rawString.utf8.count <= Self.maxURLBytes else { return nil }
        guard url.scheme?.lowercased() == Self.scheme,
              url.host?.lowercased() == Self.host,
              url.path.isEmpty || url.path == "/" else { return nil }
        guard let components = URLComponents(url: url, resolvingAgainstBaseURL: false),
              let items = components.queryItems, !items.isEmpty else { return nil }

        var params: [String: String] = [:]
        for item in items {
            if params[item.name] == nil, let value = item.value {
                params[item.name] = value
            }
        }

        let rawKind = (params["kind"] ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let allowedKinds = Set(["url", "text", "ocr"])
        if !rawKind.isEmpty && !allowedKinds.contains(rawKind) {
            return nil
        }
        let rawSourceURL = params["url"]?.trimmingCharacters(in: .whitespacesAndNewlines)
        let cleanTitle = Self.cleanSingleLine(params["title"], maxChars: Self.maxTitleChars)
        let cleanText = Self.cleanMultiline(params["text"], maxChars: Self.maxTextChars)
        let cleanOCR = Self.cleanMultiline(params["ocr_text"], maxChars: Self.maxTextChars)

        let resolvedKind: String
        if !rawKind.isEmpty {
            resolvedKind = rawKind
        } else if rawSourceURL?.isEmpty == false {
            resolvedKind = "url"
        } else if cleanOCR != nil {
            resolvedKind = "ocr"
        } else {
            resolvedKind = "text"
        }

        // Converge fields strictly per kind so the confirmation sheet is 100%
        // WYSIWYG and no hidden secondary field can ever be posted to /v1/ingest.
        var finalURL: String?
        var finalText: String?
        var finalOCR: String?
        switch resolvedKind {
        case "url":
            guard let rawSourceURL, !rawSourceURL.isEmpty, Self.isSafePublicHTTPS(rawSourceURL) else { return nil }
            guard cleanText == nil || cleanOCR == nil else { return nil }
            finalURL = rawSourceURL
            finalText = cleanText ?? cleanOCR
        case "ocr":
            guard rawSourceURL == nil || rawSourceURL?.isEmpty == true else { return nil }
            guard cleanText == nil || cleanOCR == nil else { return nil }
            guard let ocr = cleanOCR ?? cleanText else { return nil }
            finalOCR = ocr
        case "text":
            guard rawSourceURL == nil || rawSourceURL?.isEmpty == true, cleanOCR == nil else { return nil }
            guard let text = cleanText else { return nil }
            finalText = text
        default:
            return nil
        }

        let verified = Self.verifyOptionalSignature(
            kind: resolvedKind,
            url: finalURL ?? "",
            title: cleanTitle ?? "",
            text: finalText ?? "",
            ocrText: finalOCR ?? "",
            timestamp: params["ts"],
            signatureHex: params["sig"],
            now: now
        )

        self.sourceKind = resolvedKind
        self.sourceURL = finalURL
        self.title = cleanTitle
        self.text = finalText
        self.ocrText = finalOCR
        self.verifiedSignature = verified
    }

    static func ensureSharedHandoffKey() -> Data? {
        guard let defaults = UserDefaults(suiteName: sharedGroup) else { return nil }
        if let existing = defaults.data(forKey: sharedKeyDefaultsKey), existing.count == 32 {
            return existing
        }
        var bytes = [UInt8](repeating: 0, count: 32)
        guard SecRandomCopyBytes(kSecRandomDefault, bytes.count, &bytes) == errSecSuccess else {
            return nil
        }
        let keyData = Data(bytes)
        defaults.set(keyData, forKey: sharedKeyDefaultsKey)
        return keyData
    }

    private static func verifyOptionalSignature(kind: String, url: String, title: String,
                                                text: String, ocrText: String,
                                                timestamp: String?, signatureHex: String?,
                                                now: Date) -> Bool {
        guard let tsStr = timestamp, let ts = TimeInterval(tsStr),
              abs(now.timeIntervalSince1970 - ts) <= maxClockSkewSeconds,
              let sigHex = signatureHex, sigHex.count == 64,
              let sigData = decodeHex(sigHex),
              let keyData = UserDefaults(suiteName: sharedGroup)?.data(forKey: sharedKeyDefaultsKey),
              keyData.count == 32 else {
            return false
        }
        let canonical = [kind, url, title, text, ocrText, String(Int64(ts))].joined(separator: "\0")
        let mac = HMAC<SHA256>.authenticationCode(for: Data(canonical.utf8), using: SymmetricKey(data: keyData))
        let expected = Data(mac)
        guard expected.count == sigData.count else { return false }
        var diff: UInt8 = 0
        for (a, b) in zip(expected, sigData) { diff |= (a ^ b) }
        return diff == 0
    }

    private static func decodeHex(_ hex: String) -> Data? {
        guard hex.count % 2 == 0 else { return nil }
        var data = Data(capacity: hex.count / 2)
        var idx = hex.startIndex
        while idx < hex.endIndex {
            let next = hex.index(idx, offsetBy: 2)
            guard let byte = UInt8(hex[idx..<next], radix: 16) else { return nil }
            data.append(byte)
            idx = next
        }
        return data
    }

    private static func isSafePublicHTTPS(_ raw: String) -> Bool {
        guard raw.utf8.count <= maxSourceURLBytes,
              let parsed = URL(string: raw),
              parsed.scheme?.lowercased() == "https",
              parsed.user == nil, parsed.password == nil,
              let rawHost = parsed.host?.lowercased(), !rawHost.isEmpty else {
            return false
        }
        var host = rawHost
        while host.hasSuffix(".") { host.removeLast() }
        guard !host.isEmpty else { return false }
        if let port = parsed.port, port != 443 { return false }
        if host == "localhost" || host.hasSuffix(".localhost") ||
            host.hasSuffix(".local") || host.hasSuffix(".internal") {
            return false
        }
        return true
    }

    private static func cleanSingleLine(_ raw: String?, maxChars: Int) -> String? {
        guard let raw else { return nil }
        let scalars = raw.unicodeScalars.filter { !CharacterSet.controlCharacters.contains($0) && $0.value != 0 }
        let collapsed = String(String.UnicodeScalarView(scalars))
            .split(whereSeparator: \.isWhitespace)
            .joined(separator: " ")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        guard !collapsed.isEmpty else { return nil }
        return String(collapsed.prefix(maxChars))
    }

    private static func cleanMultiline(_ raw: String?, maxChars: Int) -> String? {
        guard let raw else { return nil }
        let trimmed = raw.replacingOccurrences(of: "\0", with: "")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return nil }
        return String(trimmed.prefix(maxChars))
    }
}

@MainActor @Observable
final class IngestHandoff {
    static let shared = IngestHandoff()
    var pending: IngestHandoffDraft?

    func receive(_ url: URL) -> Bool {
        guard let draft = IngestHandoffDraft(handoffURL: url) else { return false }
        pending = draft
        return true
    }

    func clear() {
        pending = nil
    }
}

private struct IngestHandoffPayload: Encodable {
    let sourceKind: String
    let url: String?
    let title: String?
    let text: String?
    let ocrText: String?
    let saveKnowledge: Bool

    enum CodingKeys: String, CodingKey {
        case sourceKind = "source_kind"
        case url, title, text
        case ocrText = "ocr_text"
        case saveKnowledge = "save_knowledge"
    }
}

private struct IngestHandoffResult: Decodable, Sendable {
    let id: String
    let title: String
    let duplicate: Bool?
}

private struct IngestHandoffSheet: View {
    @Environment(Account.self) private var account
    let draft: IngestHandoffDraft
    let dismiss: () -> Void
    @State private var submitting = false
    @State private var problem: String?
    @State private var savedNotice: String?

    var body: some View {
        NavigationStack {
            Form {
                Section("分享投喂确认") {
                    LabeledContent("来源类型", value: kindLabel)
                    if let title = draft.title {
                        LabeledContent("标题", value: title)
                    }
                    if let url = draft.sourceURL {
                        VStack(alignment: .leading, spacing: 4) {
                            Text("链接").font(.caption).foregroundStyle(.secondary)
                            Text(url).font(.footnote).textSelection(.enabled)
                        }
                    }
                    if let preview = draft.ocrText ?? draft.text {
                        VStack(alignment: .leading, spacing: 4) {
                            Text(draft.ocrText != nil ? "识别文字" : "内容预览")
                                .font(.caption).foregroundStyle(.secondary)
                            Text(preview).font(.footnote).textSelection(.enabled)
                        }
                    }
                    if !draft.verifiedSignature {
                        Label("通过本地链接唤起，请核对内容无误后再入库", systemImage: "exclamationmark.shield")
                            .font(.caption)
                            .foregroundStyle(.orange)
                    }
                }
                if let problem {
                    Section {
                        Text(problem).font(.footnote).foregroundStyle(.red)
                    }
                }
                if let savedNotice {
                    Section {
                        Label(savedNotice, systemImage: "checkmark.circle.fill")
                            .font(.footnote)
                            .foregroundStyle(Color.agentGreen)
                    }
                }
            }
            .navigationTitle("随手投喂")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("取消", action: dismiss).disabled(submitting)
                }
                ToolbarItem(placement: .confirmationAction) {
                    if submitting {
                        ProgressView()
                    } else if savedNotice != nil {
                        Button("完成", action: dismiss)
                    } else {
                        Button("确认入库") {
                            Task { await submit() }
                        }
                        .disabled(account.session == nil || account.api == nil)
                    }
                }
            }
            .onAppear {
                if account.session == nil {
                    problem = "请先在主应用登录后再确认投喂入库。"
                }
            }
        }
    }

    private var kindLabel: String {
        switch draft.sourceKind {
        case "url": "网页链接"
        case "ocr": "截图文字"
        default: "文本摘录"
        }
    }

    private func submit() async {
        guard let api = account.api, let session = account.session, !submitting else { return }
        submitting = true
        problem = nil
        defer { submitting = false }
        do {
            let payload = IngestHandoffPayload(
                sourceKind: draft.sourceKind,
                url: draft.sourceURL,
                title: draft.title,
                text: draft.text,
                ocrText: draft.ocrText,
                saveKnowledge: true
            )
            let body = try JSONEncoder().encode(payload)
            var req = try api.request("v1/ingest", method: "POST", cookie: session.cookie, tag: session.tag)
            req.timeoutInterval = 45
            req.setValue("application/json", forHTTPHeaderField: "Content-Type")
            req.setValue("\(body.count)", forHTTPHeaderField: "Content-Length")
            req.httpBody = body
            let result: IngestHandoffResult = try await api.read(req)
            savedNotice = result.duplicate == true ? "24 小时内已投喂过相同内容（已自动去重）。" : "已安全保存到投喂收件箱与资料库。"
        } catch {
            problem = (error as? AgentError)?.localizedDescription ?? "投喂失败，请稍后重试。"
        }
    }
}
