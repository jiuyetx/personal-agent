import CryptoKit
import Foundation
import Security

enum AgentError: LocalizedError, Equatable {
    case noService, invalidResponse, interrupted, oversized, keychain
    case http(Int), unavailable(String)

    var errorDescription: String? {
        switch self {
        case .noService: "请在 Config/Local.xcconfig 中设置 AGENT_HOST 为云端服务域名，然后重新构建应用。"
        case .oversized: "内容太长，请缩短后再发送。"
        case .keychain: "无法访问钥匙串，请解锁设备后重试。"
        case .invalidResponse: "服务返回了无法识别的数据，请稍后再试。"
        case .interrupted: "回复中断，请先检查历史记录，避免重复发送。"
        case .unavailable(let message): message
        case .http(400): "消息格式有误，请缩短后再试。"
        case .http(401): "登录已过期，请重新登录。"
        case .http(403): "服务无法验证请求来源，请检查服务配置。"
        case .http(404): "找不到这段对话，请重新打开历史记录。"
        case .http(409): "对话已更新，请重新打开后再发言。"
        case .http(429): "服务繁忙或用量已达上限，请稍后再试。"
        case .http(502): "暂时无法连接云端模型。"
        case .http(504): "回复超时，请先查看历史记录。"
        case .http(let code): "服务暂时不可用（HTTP \(code)）。"
        }
    }
}

struct Conversation: Decodable, Identifiable, Sendable {
    let conversationId: String
    let title: String
    let revision: Int
    let updatedAt: String
    var id: String { conversationId }
}

struct Turn: Codable, Identifiable, Sendable, Equatable {
    let revision: Int
    let question: String
    let answer: String
    var id: Int { revision }
}

struct ChatSuggestion: Codable, Equatable, Sendable, Identifiable {
    let kind: String
    let title: String
    let reason: String?
    var id: String { title }
}

struct SuggestionChoice: Codable, Equatable, Sendable {
    let revision: Int
    var options: [Int]? = nil
    var refresh: Bool? = nil
}

struct TimelineFollowup: Codable, Equatable, Sendable {
    struct Option: Codable, Equatable, Sendable {
        let label: String
    }
    let title: String?
    let detail: String?
    let targetKind: String?
    let target: String?
    let options: [Option]?
    var selected: Int?
    var outcome: String? = nil

    var icon: String {
        switch outcome {
        case "completed", "executed": "checkmark.circle"
        case "failed", "uncertain", "expired": "exclamationmark.circle"
        default: "bubble.left"
        }
    }
}

struct FollowupChoice: Encodable, Sendable {
    let id: String
    let option: Int
}

struct FollowupSettings: Decodable, Sendable {
    let gmail, calendar: String
    let quietStart, quietEnd: Int
}

struct PushStatus: Decodable, Sendable {
    let available: Bool
    var bark: Bool? = nil
}

struct TimelineItem: Codable, Equatable, Sendable, Identifiable {
    struct Message: Codable, Equatable, Sendable {
        let revision: Int
        let question, answer: String
        var automatic: Bool? = nil
        var suggestions: [ChatSuggestion]? = nil
        var suggestionsDismissed: Bool? = nil
        var choice: SuggestionChoice? = nil
    }

    let kind, target: String
    let at: Int64
    var legacyTime: Bool? = nil
    var turn: Message? = nil
    var title: String? = nil
    var state: String? = nil
    var followup: TimelineFollowup? = nil
    var isWorkDelivery: Bool { turn?.automatic == true || followup?.outcome != nil }
    var id: String { Self.key(kind, target, turn?.revision ?? 0) }
    var date: Date { Date(timeIntervalSince1970: Double(at) / 1_000_000) }

    static func key(_ kind: String, _ target: String, _ revision: Int = 0) -> String {
        "\(kind)-\(target)-\(revision)"
    }

    static func chronological(_ a: Self, _ b: Self) -> Bool {
        (a.at, a.target, a.turn?.revision ?? 0, a.kind) < (b.at, b.target, b.turn?.revision ?? 0, b.kind)
    }
}

struct TimelineSearchPage: Decodable, Sendable {
    let hits: [ConversationMatch]
    let before: String?
}

struct TimelinePage: Codable, Equatable, Sendable {
    let conversationId: String
    let items: [TimelineItem]
    let before, after: String?
    let more: Bool
    let revision: Int
    let focusRevision: Int?
}

struct CloudSession: Sendable {
    let cookie: String
    let tag: String
}

struct ScheduledTask: Decodable, Identifiable, Sendable {
    let id: String
    let kind: String
    let spec: String
    let text: String
    let status: String
    let nextRunAt: Int64?
    let lastRunAt: Int64?
    let runs: Int
    let conversationId: String
    let checkedAt: Int64?
    let problem: Bool?
    let skipReasons: [String: Int]?

    var isActive: Bool { status == "active" }
}

struct InterestPreview: Decodable, Sendable {
    let text: String
    let failed: Int
    let reasons: [String: Int]
}

struct ActionReceipt: Decodable, Sendable {
    let ok: Bool
    let detail: String?
    let error: String?
    let conflicts: [String]?
    let clientClaimToken: String?
}

struct PendingAction: Decodable, Identifiable, Sendable {
    let id: String
    let kind: String
    let status: String
    let summary: String
    let source: String
    let tainted: Bool?
    let createdAt: Int64
    let decidedAt: Int64?
    let receipt: ActionReceipt?
    let preview: ActionPreview?

    var isPending: Bool { status == "pending" }
}

struct ActionPreview: Decodable, Sendable {
    let account: String?
    let to, subject, body, eventId, title, start, end, reminderList, dueAt, notes, messageId, mailAction: String?
}

struct FeedItem: Decodable, Identifiable, Sendable {
    let id, kind, title, target: String
    let detail: String?
    let reason: String?
    let at: Int64
    let read: Bool
}

enum MemoryKind: String, Codable, CaseIterable, Identifiable, Sendable {
    case note, profile, preference, episode
    var id: Self { self }
    var title: String {
        switch self {
        case .note: "笔记"
        case .profile: "个人资料"
        case .preference: "偏好"
        case .episode: "进展记录"
        }
    }
}

struct AgentMemory: Decodable, Identifiable, Sendable {
    let id, content: String
    let kind: MemoryKind?
    let conversationId: String?
}

struct KnowledgeFile: Decodable, Identifiable, Sendable {
    let id, title: String
    let text: String?
    let createdAt: String
}

struct ConversationMatch: Decodable, Identifiable, Sendable {
    let conversationId, title, field, snippet: String
    let revision: Int
    var id: String { "\(conversationId)-\(revision)-\(field)" }
}

struct WorkflowRun: Decodable, Identifiable, Sendable {
    let id, kind, status, createdAt: String
    let taskTitle: String?

    private enum CodingKeys: String, CodingKey {
        case id, kind, status, createdAt
        case taskTitle = "title"
    }

    var title: String {
        switch kind {
        case "personal_task": taskTitle ?? "个人任务"
        case "inbox_agenda": "邮件与日历简报"
        case "goal_review": "目标与资料复盘"
        default: "网页与资料简报"
        }
    }

    var statusTitle: String {
        switch status {
        case "active": "进行中"
        case "paused": "已暂停"
        case "completed": "已完成"
        case "failed": "执行失败"
        case "expired": "已过期"
        case "cancelled": "已取消"
        default: status
        }
    }
}

struct WorkflowDetail: Decodable, Sendable {
    struct Step: Decodable, Identifiable, Sendable {
        let name: String
        let code: String?
        let attempts: Int
        let running, done: Bool
        var id: String { name }

        var title: String {
            switch name {
            case "plan": "拆解任务"
            case "deliver": "准备交付"
            case "previous": "读取上次成果"
            case "web": "读取网页"
            case "knowledge": "查找相关资料"
            case "gmail": "查看邮件"
            case "calendar": "查看日历"
            case "goal": "查看目标"
            case "report": "整理报告"
            case "summary": "提炼要点"
            default: name
            }
        }
    }
    struct Artifact: Decodable, Sendable {
        let title, text: String
        let source: String?
    }

    let run: WorkflowRun
    let steps: [Step]?
    let artifacts: [Artifact]?
    let summary: Artifact?
    let deadline: String
    let connection: ChatStream.ConnectionRequest?

    enum CodingKeys: String, CodingKey { case steps, artifacts, summary, deadline, connection }

    init(from decoder: Decoder) throws {
        run = try WorkflowRun(from: decoder)
        let values = try decoder.container(keyedBy: CodingKeys.self)
        steps = try values.decodeIfPresent([Step].self, forKey: .steps)
        artifacts = try values.decodeIfPresent([Artifact].self, forKey: .artifacts)
        summary = try values.decodeIfPresent(Artifact.self, forKey: .summary)
        deadline = try values.decode(String.self, forKey: .deadline)
        connection = try values.decodeIfPresent(ChatStream.ConnectionRequest.self, forKey: .connection)
    }
}

// Thrown when approving a calendar action is refused for overlapping events;
// the action stays pending and can be approved again with force.
struct ActionConflict: Error {
    let conflicts: [String]
}

struct MailRule: Decodable, Identifiable, Sendable {
    let id: String
    let match: String
    let value: String
    let category: String
    let createdAt: Int64
}

struct GoalStep: Decodable, Identifiable, Sendable {
    let id: String
    let title: String
    let due: String?
    let status: String
}

struct Goal: Decodable, Identifiable, Sendable {
    let id: String
    let title: String
    let status: String
    let targetDate: String?
    let detail: String?
    let steps: [GoalStep]?
    let note: String?
    let createdAt: Int64
    let updatedAt: Int64
}

enum LoginProvider: String, Sendable {
    case apple, google

    var displayName: String { self == .apple ? "Apple" : "Google" }

    fileprivate var authorizationEndpoint: String {
        switch self {
        case .apple: "https://appleid.apple.com/auth/authorize"
        case .google: "https://accounts.google.com/o/oauth2/v2/auth"
        }
    }
}

struct LoginChallenge: Sendable {
    let verifier: String
    let challenge: String

    init() throws {
        var bytes = [UInt8](repeating: 0, count: 32)
        guard SecRandomCopyBytes(kSecRandomDefault, bytes.count, &bytes) == errSecSuccess else {
            throw AgentError.unavailable("无法创建登录请求，请重试。")
        }
        verifier = Self.base64URL(Data(bytes))
        challenge = Self.base64URL(Data(SHA256.hash(data: Data(verifier.utf8))))
    }

    private static func base64URL(_ data: Data) -> String {
        data.base64EncodedString().replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_").replacingOccurrences(of: "=", with: "")
    }
}

struct LoginStart: Decodable, Sendable {
    let url: URL
    let state: String

    fileprivate func validate(_ provider: LoginProvider, endpoint: Endpoint) throws {
        let redirect = endpoint.origin.appending(path: "auth/\(provider.rawValue)/login/callback")
        guard Webchat.isToken(state), url.absoluteString.hasPrefix(provider.authorizationEndpoint + "?"),
              url.fragment == nil,
              let items = URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems,
              items.filter({ $0.name == "state" }).map(\.value) == [state],
              items.filter({ $0.name == "redirect_uri" }).map(\.value) == [redirect.absoluteString] else {
            throw AgentError.invalidResponse
        }
    }

    func ticket(from callback: URL) throws -> String {
        // The system browser can preserve a trailing "#" after Google redirects.
        // All callback data must still come from the query, never the fragment.
        guard callback.absoluteString.hasPrefix("personalagent-login://oauth/complete?"),
              let parts = URLComponents(url: callback, resolvingAgainstBaseURL: false),
              (parts.percentEncodedFragment ?? "").isEmpty, Webchat.isToken(state),
              let items = parts.queryItems,
              items.count == 2, items.contains(URLQueryItem(name: "state", value: state)),
              let result = items.first(where: { $0.name != "state" }) else {
            throw AgentError.invalidResponse
        }
        if result.name == "cancelled", result.value == "1" { throw CancellationError() }
        if result.name == "failed", result.value == "1" {
            throw AgentError.unavailable("授权服务暂时无法完成登录，请稍后重试。")
        }
        guard result.name == "ticket", let ticket = result.value, Webchat.isToken(ticket) else {
            throw AgentError.invalidResponse
        }
        return ticket
    }
}

private struct SessionInfo: Decodable, Sendable {
    let sessionId: String
}

struct Endpoint: Sendable, Equatable {
    let origin: URL
    var loginURL: URL { origin.appending(path: "auth/github") }

    init?(host: String) {
        let labels = host.split(separator: ".", omittingEmptySubsequences: false)
        guard labels.count > 1, host.utf8.count <= 253,
              labels.allSatisfy({ label in
                  (1...63).contains(label.count) && label.first != "-" && label.last != "-" &&
                  label.allSatisfy { $0.isASCII && ($0.isLetter || $0.isNumber || $0 == "-") }
              }), let url = URL(string: "https://" + host.lowercased()) else { return nil }
        origin = url
    }

    static var configured: Endpoint? {
        #if DEBUG && targetEnvironment(simulator)
        if ProcessInfo.processInfo.arguments.contains("-NoCloudService") { return nil }
        #endif
        return Endpoint(host: Bundle.main.object(forInfoDictionaryKey: "AgentHost") as? String ?? "")
    }

    func owns(_ url: URL) -> Bool {
        url.scheme == "https" && url.host() == origin.host() && url.port == nil &&
        url.user == nil && url.password == nil
    }
}

private final class NoRedirect: NSObject, URLSessionTaskDelegate {
    func urlSession(_ session: URLSession, task: URLSessionTask,
                    willPerformHTTPRedirection response: HTTPURLResponse,
                    newRequest request: URLRequest) async -> URLRequest? { nil }
}

struct Webchat: Sendable {
    static let cookieName = "__Host-pa_session"
    let endpoint: Endpoint
    private let network: URLSession

    init(endpoint: Endpoint, configuration: URLSessionConfiguration = .ephemeral) {
        self.endpoint = endpoint
        configuration.httpShouldSetCookies = false
        configuration.httpCookieStorage = nil
        configuration.urlCredentialStorage = nil
        configuration.urlCache = nil
        configuration.timeoutIntervalForRequest = 105
        configuration.timeoutIntervalForResource = 115
        network = URLSession(configuration: configuration, delegate: NoRedirect(), delegateQueue: nil)
    }

    static func isID(_ value: String) -> Bool {
        value.utf8.count == 32 && value.utf8.allSatisfy { (48...57).contains($0) || (97...102).contains($0) }
    }

    static func isToken(_ token: String) -> Bool {
        token.count == 43 && token.allSatisfy { $0.isASCII && ($0.isLetter || $0.isNumber || $0 == "-" || $0 == "_") }
    }

    func request(_ path: String, method: String = "GET", cookie: String, tag: String? = nil) throws -> URLRequest {
        guard Self.isToken(cookie) else { throw AgentError.http(401) }
        var request = URLRequest(url: endpoint.origin.appending(path: path))
        request.httpMethod = method
        request.setValue("\(Self.cookieName)=\(cookie)", forHTTPHeaderField: "Cookie")
        request.setValue(tag, forHTTPHeaderField: "X-Webchat-Session")
        request.setValue("application/json", forHTTPHeaderField: "Accept")
        if method != "GET" {
            request.setValue(endpoint.origin.absoluteString, forHTTPHeaderField: "Origin")
        }
        return request
    }

    private func check(_ response: URLResponse, type: String? = "application/json") throws {
        guard let http = response as? HTTPURLResponse, let url = http.url, endpoint.owns(url) else {
            throw AgentError.invalidResponse
        }
        guard (200...299).contains(http.statusCode) else { throw AgentError.http(http.statusCode) }
        if let type, http.mimeType != type { throw AgentError.invalidResponse }
    }

    func read<T: Decodable & Sendable>(_ request: URLRequest) async throws -> T {
        let (data, response) = try await network.data(for: request)
        try check(response)
        return try decode(data)
    }

    private func decode<T: Decodable>(_ data: Data) throws -> T {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        do { return try decoder.decode(T.self, from: data) }
        catch { throw AgentError.invalidResponse }
    }

    private func login<T: Decodable & Sendable>(_ path: String, fields: [String: String]) async throws -> (T, HTTPURLResponse) {
        var req = URLRequest(url: endpoint.origin.appending(path: path))
        req.httpMethod = "POST"
        // Starting a login is a short lookup. Finishing can exchange a code for up to 25s.
        req.timeoutInterval = path == "v1/auth/start" ? 15 : 35
        req.httpShouldHandleCookies = false
        req.setValue(endpoint.origin.absoluteString, forHTTPHeaderField: "Origin")
        req.setValue("application/json", forHTTPHeaderField: "Accept")
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        req.httpBody = try JSONEncoder().encode(fields)
        let (data, response) = try await network.data(for: req)
        try check(response)
        guard let http = response as? HTTPURLResponse, http.url == req.url, http.statusCode == 200 else {
            throw AgentError.invalidResponse
        }
        return (try decode(data), http)
    }

    func startLogin(_ provider: LoginProvider, challenge: LoginChallenge) async throws -> LoginStart {
        let (start, _): (LoginStart, HTTPURLResponse) = try await login("v1/auth/start", fields: [
            "provider": provider.rawValue, "challenge": challenge.challenge
        ])
        try start.validate(provider, endpoint: endpoint)
        return start
    }

    func finishLogin(state: String, ticket: String, challenge: LoginChallenge) async throws -> CloudSession {
        guard Self.isToken(state), Self.isToken(ticket) else { throw AgentError.invalidResponse }
        let (info, response): (SessionInfo, HTTPURLResponse) = try await login("v1/auth/finish", fields: [
            "state": state, "ticket": ticket, "verifier": challenge.verifier
        ])
        guard Self.isID(info.sessionId), let url = response.url,
              let field = response.value(forHTTPHeaderField: "Set-Cookie") else { throw AgentError.invalidResponse }
        // A __Host- cookie must explicitly cover "/" and omit Domain, even for the current host.
        let attributes = field.split(separator: ";").dropFirst().map {
            $0.prefix(while: { $0 != "=" }).trimmingCharacters(in: .whitespaces).lowercased()
        }
        let cookies = HTTPCookie.cookies(withResponseHeaderFields: ["Set-Cookie": field], for: url)
        guard attributes.filter({ $0 == "path" }).count == 1, !attributes.contains("domain"),
              cookies.count == 1, let cookie = cookies.first, cookie.name == Self.cookieName,
              cookie.domain == url.host, cookie.path == "/", cookie.isSecure, cookie.isHTTPOnly,
              cookie.expiresDate.map({ $0 > .now }) ?? true, Self.isToken(cookie.value) else {
            throw AgentError.invalidResponse
        }
        return CloudSession(cookie: cookie.value, tag: info.sessionId)
    }

    func authenticate(cookie: String) async throws -> CloudSession {
        var req = try request("v1/session", cookie: cookie)
        req.timeoutInterval = 10
        // A deploy can briefly interrupt the origin. Only retry this read,
        // never a login ticket exchange, chat or other write.
        var delays = [Duration.seconds(1), .seconds(2)].makeIterator()
        while true {
            do {
                let info: SessionInfo = try await read(req)
                guard Self.isID(info.sessionId) else { throw AgentError.invalidResponse }
                return CloudSession(cookie: cookie, tag: info.sessionId)
            } catch {
                guard Self.canRetryVerification(error), let delay = delays.next() else { throw error }
                try await Task.sleep(for: delay)
            }
        }
    }

    private static func canRetryVerification(_ error: Error) -> Bool {
        if let error = error as? URLError {
            return [.networkConnectionLost, .cannotConnectToHost, .timedOut].contains(error.code)
        }
        switch error as? AgentError {
        case .http(502), .http(503), .http(504): return true
        default: return false
        }
    }

    private func list<T: Decodable & Identifiable & Sendable>(_ path: String, _ session: CloudSession) async throws -> [T] where T.ID == String {
        let rows: [T] = try await read(request(path, cookie: session.cookie, tag: session.tag))
        guard rows.allSatisfy({ Self.isID($0.id) }) else { throw AgentError.invalidResponse }
        return rows
    }

    func conversations(_ session: CloudSession) async throws -> [Conversation] {
        try await list("v1/conversations", session)
    }

    func history(_ session: CloudSession, id: String, before: Int? = nil) async throws -> [Turn] {
        guard Self.isID(id) else { throw AgentError.invalidResponse }
        var req = try request("v1/conversations/" + id, cookie: session.cookie, tag: session.tag)
        if let before { req.url?.append(queryItems: [URLQueryItem(name: "before", value: String(before))]) }
        let turns: [Turn] = try await read(req)
        guard let first = turns.first, first.revision > 0,
              zip(turns, turns.dropFirst()).allSatisfy({ $0.revision < $1.revision }),
              before.map({ value in turns.allSatisfy { $0.revision < value } }) ?? true else {
            throw AgentError.invalidResponse
        }
        return turns
    }

    private func jsonRequest(_ path: String, _ session: CloudSession, _ payload: [String: Any]) throws -> URLRequest {
        var req = try request(path, method: "POST", cookie: session.cookie, tag: session.tag)
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        req.httpBody = try JSONSerialization.data(withJSONObject: payload)
        return req
    }

    private func post<T: Decodable & Sendable>(_ path: String, _ session: CloudSession,
                                               _ payload: [String: Any]) async throws -> T {
        try await read(jsonRequest(path, session, payload))
    }

    func scheduled(_ session: CloudSession) async throws -> [ScheduledTask] {
        let tasks: [ScheduledTask] = try await list("v1/scheduled", session)
        guard tasks.allSatisfy({ Self.isID($0.conversationId) }) else {
            throw AgentError.invalidResponse
        }
        return tasks
    }

    func createSchedule(_ session: CloudSession, kind: String, when: String, text: String) async throws -> ScheduledTask {
        try await post("v1/scheduled", session, ["kind": kind, "when": when, "text": text])
    }

    func createGmailBrief(_ session: CloudSession, accounts: Set<String>) async throws -> ScheduledTask {
        guard !accounts.isEmpty, accounts.allSatisfy(Self.isID) else { throw AgentError.invalidResponse }
        return try await post("v1/scheduled", session,
                              ["kind": "gmail_brief", "when": "0 9,18 * * *", "accounts": accounts.sorted()])
    }

    func previewInterest(_ session: CloudSession, includeJobs: Bool) async throws -> InterestPreview {
        try await post("v1/interest-preview", session, ["days": 0, "include_jobs": includeJobs])
    }

    func createInterestBrief(_ session: CloudSession, when: String, includeJobs: Bool) async throws -> ScheduledTask {
        try await post("v1/scheduled", session, ["kind": "interest_brief", "when": when, "include_jobs": includeJobs])
    }

    func rescheduleInterest(_ session: CloudSession, id: String, when: String) async throws -> ScheduledTask {
        guard Self.isID(id) else { throw AgentError.invalidResponse }
        return try await post("v1/scheduled/" + id, session, ["action": "reschedule", "when": when])
    }

    func updateSchedule(_ session: CloudSession, id: String, action: String) async throws -> ScheduledTask {
        guard Self.isID(id) else { throw AgentError.invalidResponse }
        return try await post("v1/scheduled/" + id, session, ["action": action])
    }

    func timeline(_ session: CloudSession, before: String? = nil, after: String? = nil,
                  anchor: String? = nil, revision: Int? = nil) async throws -> TimelinePage {
        var req = try request("v1/timeline", cookie: session.cookie, tag: session.tag)
        let params = ["before": before, "after": after, "anchor": anchor, "revision": revision.map(String.init), "include": "followups"]
        req.url?.append(queryItems: params.compactMap { entry in
            entry.value.map { URLQueryItem(name: entry.key, value: $0) }
        })
        let page: TimelinePage = try await read(req)
        guard Self.isID(page.conversationId), page.revision >= 0, page.items.count <= 30,
              page.items.allSatisfy({ item in
                  Self.isID(item.target) && item.at > 0 &&
                  (item.kind == "turn" ? (item.turn?.revision ?? 0) > 0 :
                      ["workflow", "action", "followup"].contains(item.kind) && item.turn == nil &&
                          (item.kind != "followup" || item.followup != nil))
              }), zip(page.items, page.items.dropFirst()).allSatisfy(TimelineItem.chronological) else {
            throw AgentError.invalidResponse
        }
        return page
    }

    func searchTimeline(_ session: CloudSession, query: String, before: String? = nil) async throws -> TimelineSearchPage {
        var req = try queryRequest("v1/timeline", session: session, name: "q", value: query, limit: 512)
        if let before { req.url?.append(queryItems: [URLQueryItem(name: "before", value: before)]) }
        return try await read(req)
    }

    func followups(_ session: CloudSession) async throws -> FollowupSettings {
        try await read(request("v1/followups", cookie: session.cookie, tag: session.tag))
    }

    func followupSource(_ session: CloudSession, kind: String, account: String) async throws -> FollowupSettings {
        try await post("v1/followups", session, ["kind": kind, "account": account])
    }

    func dismissFollowup(_ session: CloudSession, id: String) async throws {
        let _: FollowupSettings = try await post("v1/followups", session, ["kind": "dismiss", "event": id])
    }

    func pushStatus(_ session: CloudSession) async throws -> PushStatus {
        try await read(request("v1/push", cookie: session.cookie, tag: session.tag))
    }

    func removeSessionPushDevices(_ session: CloudSession) async throws {
        let _: PushStatus = try await post("v1/push", session, ["action": "remove"])
    }

    func pushDevice(_ session: CloudSession, token: String, mode: String, action: String) async throws {
        let _: PushStatus = try await post("v1/push", session, ["token": token, "mode": mode, "action": action])
    }

    private struct Acknowledgement: Decodable {}

    func dismissSuggestions(_ session: CloudSession, revision: Int) async throws {
        let _: Acknowledgement = try await post("v1/timeline", session, ["revision": revision])
    }

    func feed(_ session: CloudSession) async throws -> [FeedItem] {
        try await read(request("v1/feed", cookie: session.cookie, tag: session.tag))
    }

    func markFeedRead(_ session: CloudSession, id: String, disposition: String? = nil) async throws {
        var fields = ["id": id]
        fields["disposition"] = disposition
        let _: Acknowledgement = try await post("v1/feed", session, fields)
    }

    func memories(_ session: CloudSession) async throws -> [AgentMemory] {
        try await read(request("v1/memories", cookie: session.cookie, tag: session.tag))
    }

    func saveMemory(_ session: CloudSession, id: String?, kind: MemoryKind, content: String) async throws -> AgentMemory {
        if let id, !Self.isID(id) { throw AgentError.invalidResponse }
        guard (1...2000).contains(content.unicodeScalars.count) else { throw AgentError.oversized }
        return try await post("v1/memories" + (id.map { "/" + $0 } ?? ""), session,
                                  ["kind": kind.rawValue, "content": content])
    }

    func removeMemory(_ session: CloudSession, id: String) async throws {
        try await remove("v1/memories", session: session, id: id)
    }

    func searchConversations(_ session: CloudSession, query: String) async throws -> [ConversationMatch] {
        try await read(queryRequest("v1/conversations/search", session: session, name: "q", value: query, limit: 512))
    }

    func knowledge(_ session: CloudSession, query: String = "") async throws -> [KnowledgeFile] {
        try await read(queryRequest("v1/knowledge", session: session, name: "q", value: query, limit: 240))
    }

    func knowledgeFile(_ session: CloudSession, id: String) async throws -> KnowledgeFile {
        guard Self.isID(id) else { throw AgentError.invalidResponse }
        return try await read(request("v1/knowledge/" + id, cookie: session.cookie, tag: session.tag))
    }

    static func validatesKnowledge(title: String, text: String) -> Bool {
        (1...240).contains(title.unicodeScalars.count) &&
        (1...(24 * 1024)).contains(text.utf8.count) &&
        !text.contains("\0") && !title.contains(where: \.isNewline)
    }

    func addKnowledge(_ session: CloudSession, title: String, text: String) async throws -> KnowledgeFile {
        guard Self.validatesKnowledge(title: title, text: text) else { throw AgentError.oversized }
        return try await post("v1/knowledge", session, ["title": title, "text": text])
    }

    func removeKnowledge(_ session: CloudSession, id: String) async throws {
        try await remove("v1/knowledge", session: session, id: id)
    }

    private func remove(_ path: String, session: CloudSession, id: String) async throws {
        guard Self.isID(id) else { throw AgentError.invalidResponse }
        let req = try request(path + "/" + id, method: "DELETE", cookie: session.cookie, tag: session.tag)
        let (_, response) = try await network.data(for: req)
        try check(response, type: nil)
    }

    private func queryRequest(_ path: String, session: CloudSession, name: String, value: String, limit: Int) throws -> URLRequest {
        guard value.utf8.count <= limit else { throw AgentError.oversized }
        var req = try request(path, cookie: session.cookie, tag: session.tag)
        if !value.isEmpty, let url = req.url, var components = URLComponents(url: url, resolvingAgainstBaseURL: false) {
            components.queryItems = [URLQueryItem(name: name, value: value)]
            req.url = components.url
        }
        return req
    }

    func action(_ session: CloudSession, id: String) async throws -> PendingAction {
        guard Self.isID(id) else { throw AgentError.invalidResponse }
        return try await read(request("v1/actions/\(id)", cookie: session.cookie, tag: session.tag))
    }

    func workflows(_ session: CloudSession, query: String = "") async throws -> [WorkflowRun] {
        try await read(queryRequest("v1/workflows", session: session, name: "q", value: query, limit: 240))
    }

    func workflow(_ session: CloudSession, id: String) async throws -> WorkflowDetail {
        guard Self.isID(id) else { throw AgentError.invalidResponse }
        return try await read(request("v1/workflows/\(id)", cookie: session.cookie, tag: session.tag))
    }

    func controlWorkflow(_ session: CloudSession, id: String, action: String) async throws -> WorkflowDetail {
        guard Self.isID(id) else { throw AgentError.invalidResponse }
        return try await post("v1/workflows/\(id)", session, ["action": action])
    }

    // decideAction approves or cancels a pending action. Approving a calendar
    // event can be refused with 409 + the overlap list; that surfaces as
    // ActionConflict so the UI can offer a forced retry.
    func decideAction(_ session: CloudSession, id: String, action: String, force: Bool = false) async throws -> PendingAction {
        guard Self.isID(id), action == "approve" || action == "cancel" || action == "claim_client" else {
            throw AgentError.invalidResponse
        }
        let req = try jsonRequest("v1/actions/" + id, session, ["action": action, "force": force])
        let (data, response) = try await network.data(for: req)
        if let http = response as? HTTPURLResponse, http.statusCode == 409,
           let url = http.url, endpoint.owns(url) {
            struct ConflictBody: Decodable { let conflicts: [String]? }
            let body: ConflictBody? = try? decode(data)
            if let conflicts = body?.conflicts, !conflicts.isEmpty {
                throw ActionConflict(conflicts: conflicts)
            }
        }
        try check(response)
        let out: PendingAction = try decode(data)
        guard Self.isID(out.id) else { throw AgentError.invalidResponse }
        return out
    }

    func completeClientAction(
        _ session: CloudSession,
        id: String,
        claimToken: String,
        ok: Bool,
        detail: String? = nil,
        error: String? = nil
    ) async throws -> PendingAction {
        guard Self.isID(id), !claimToken.isEmpty else { throw AgentError.invalidResponse }
        var payload: [String: Any] = [
            "action": "complete_client",
            "claim_token": claimToken,
            "ok": ok,
        ]
        if let detail, !detail.isEmpty { payload["detail"] = detail }
        if let error, !error.isEmpty { payload["error"] = error }
        let req = try jsonRequest("v1/actions/" + id, session, payload)
        let (data, response) = try await network.data(for: req)
        try check(response)
        let out: PendingAction = try decode(data)
        guard Self.isID(out.id) else { throw AgentError.invalidResponse }
        return out
    }

    func mailRules(_ session: CloudSession) async throws -> [MailRule] {
        try await list("v1/mail-rules", session)
    }

    func addMailRule(_ session: CloudSession, match: String, value: String, category: String) async throws -> MailRule {
        try await post("v1/mail-rules", session, ["match": match, "value": value, "category": category])
    }

    func removeMailRule(_ session: CloudSession, id: String) async throws {
        try await remove("v1/mail-rules", session: session, id: id)
    }

    func goals(_ session: CloudSession) async throws -> [Goal] {
        try await list("v1/goals", session)
    }

    func updateGoal(_ session: CloudSession, id: String, fields: [String: String]) async throws -> Goal {
        guard Self.isID(id) else { throw AgentError.invalidResponse }
        return try await post("v1/goals/" + id, session, fields)
    }

    func logout(_ session: CloudSession) async throws {
        let req = try request("auth/logout", method: "POST", cookie: session.cookie, tag: session.tag)
        let (_, response) = try await network.data(for: req)
        try check(response, type: nil)
    }

    func chatRequest(_ session: CloudSession, id: String?, message: String, timeline: Bool = false,
                     choice: SuggestionChoice? = nil, followup: FollowupChoice? = nil) throws -> URLRequest {
        if let id, !Self.isID(id) { throw AgentError.invalidResponse }
        guard !message.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { throw AgentError.http(400) }
        guard message.utf8.count <= 8192 else { throw AgentError.oversized }
        var req = try request("v1/chat", method: "POST", cookie: session.cookie, tag: session.tag)
        req.setValue("text/event-stream", forHTTPHeaderField: "Accept")
        // Opt in to client-executed device tools (HealthKit/EventKit).
        req.setValue("ios", forHTTPHeaderField: "X-Webchat-Device")
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        struct Payload: Encodable {
            let conversationId: String?
            let message: String
            let timeline: Bool?
            let autonomy: Bool?
            let choice: SuggestionChoice?
            let followup: FollowupChoice?
        }
        let encoder = JSONEncoder()
        encoder.keyEncodingStrategy = .convertToSnakeCase
        let data = try encoder.encode(Payload(conversationId: id, message: message, timeline: timeline ? true : nil, autonomy: timeline ? true : nil,
                                              choice: choice, followup: followup))
        guard data.count <= 32 * 1024 else { throw AgentError.oversized }
        req.httpBody = data
        return req
    }

    func deviceResult(_ session: CloudSession, requestID: String, result: String) async throws {
        guard Self.isID(requestID) else { throw AgentError.invalidResponse }
        var req = try request("v1/device/tool-result", method: "POST", cookie: session.cookie, tag: session.tag)
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        // The server accepts at most 16 KiB; stay well under it after encoding.
        let clipped = String(result.prefix(4000))
        req.httpBody = try JSONEncoder().encode(["request_id": requestID, "result": clipped])
        let (_, response) = try await network.data(for: req)
        try check(response)
    }

    func chat(_ session: CloudSession, id: String?, message: String, timeline: Bool = false,
              choice: SuggestionChoice? = nil, followup: FollowupChoice? = nil,
              device: (@MainActor @Sendable (ChatStream.DeviceCall) async -> String)? = nil,
              connection: (@MainActor @Sendable (ChatStream.ConnectionRequest) -> Void)? = nil,
              status: (@MainActor @Sendable (ChatStream.Status) -> Void)? = nil,
              delta: @MainActor @Sendable (String) -> Void) async throws -> Receipt {
        let req = try chatRequest(session, id: id, message: message, timeline: timeline, choice: choice, followup: followup)
        let (bytes, response) = try await network.bytes(for: req)
        defer { bytes.task.cancel() }
        try check(response, type: "text/event-stream")
        var parser = ChatStream(expectedID: id)
        for try await byte in bytes {
            guard let event = try parser.push(byte) else { continue }
            try Task.checkCancellation()
            switch event {
            case .status(let update): await status?(update)
            case .text(let text): await delta(text)
            case .device(let call):
                let result = await device?(call) ?? "error: device tools are not available on this client"
                // A failed post leaves the server waiting out its timeout;
                // never abort the chat over a device round trip.
                try? await deviceResult(session, requestID: call.requestID, result: result)
            case .connection(let request): await connection?(request)
            case .done(let receipt): return receipt
            }
        }
        throw AgentError.interrupted
    }
}

struct TimelineCache {
    private struct Snapshot: Codable {
        let fingerprint, tag: String
        let page: TimelinePage
        let saved: Date
    }

    let endpoint: Endpoint

    private var url: URL {
        URL.cachesDirectory.appending(path: "personal-agent-timeline-" + Self.fingerprint(endpoint.origin.absoluteString))
    }

    private static func fingerprint(_ value: String) -> String {
        SHA256.hash(data: Data(value.utf8)).map { String(format: "%02x", $0) }.joined()
    }

    private func load(_ cookie: String) -> Snapshot? {
        guard let bytes = try? Data(contentsOf: url),
              let cache = try? JSONDecoder().decode(Snapshot.self, from: bytes),
              cache.fingerprint == Self.fingerprint(cookie),
              Date.now.timeIntervalSince(cache.saved) < 12 * 3600 else { return nil }
        return cache
    }

    func session(for cookie: String) -> CloudSession? {
        load(cookie).map { CloudSession(cookie: cookie, tag: $0.tag) }
    }

    func page(for session: CloudSession) -> TimelinePage? {
        guard let cache = load(session.cookie), cache.tag == session.tag else { return nil }
        return cache.page
    }

    func save(_ page: TimelinePage, session: CloudSession) {
        let cache = Snapshot(fingerprint: Self.fingerprint(session.cookie), tag: session.tag, page: page, saved: .now)
        if let data = try? JSONEncoder().encode(cache) {
            try? data.write(to: url, options: [.atomic, .completeFileProtection])
        }
    }

    func clear() {
        try? FileManager.default.removeItem(at: url)
    }
}
