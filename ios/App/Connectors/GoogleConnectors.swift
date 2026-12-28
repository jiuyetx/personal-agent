import Foundation
import Observation

struct GoogleLink: Decodable, Identifiable, Sendable, Equatable {
    let id: String
    let kind: ConnectorKind
    let email: String
    let mode: String
    var canManage: Bool { mode == "manage" }
}

struct GoogleAuthLink: Decodable, Sendable {
    let url: URL
    let flow: String
    static let scheme = "personalagent-connectors"

    func validate(endpoint: Endpoint) throws {
        let redirect = endpoint.origin.appending(path: "auth/google/connectors/callback")
        guard Webchat.isToken(flow), url.fragment == nil,
              url.absoluteString.hasPrefix("https://accounts.google.com/o/oauth2/auth?") ||
              url.absoluteString.hasPrefix("https://accounts.google.com/o/oauth2/v2/auth?"),
              let items = URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems,
              items.filter({ $0.name == "state" }).map(\.value) == [flow],
              items.filter({ $0.name == "redirect_uri" }).map(\.value) == [redirect.absoluteString] else {
            throw AgentError.invalidResponse
        }
    }

    func ticket(from callback: URL) throws -> String {
        guard callback.absoluteString.hasPrefix("\(Self.scheme)://oauth/complete?"),
              let parts = URLComponents(url: callback, resolvingAgainstBaseURL: false),
              (parts.percentEncodedFragment ?? "").isEmpty,
              let items = parts.queryItems, items.count == 1, let result = items.first else {
            throw AgentError.invalidResponse
        }
        if result.name == "cancelled", result.value == "1" { throw CancellationError() }
        guard result.name == "ticket", let value = result.value, Webchat.isToken(value) else {
            throw AgentError.invalidResponse
        }
        return value
    }
}

struct ConnectorPage<Item: Decodable & Sendable>: Decodable, Sendable {
    let items: [Item]
    let next: String
}

struct ConnectorResult: Decodable, Sendable { let id: String }
struct DisconnectResult: Decodable, Sendable { let revoked: Bool }

enum ConnectorRoute: String, Sendable {
    case accounts, connect, finish, disconnect, list, alerts, digest, get, modify, prepare, send, events, createEvent
}

extension Webchat {
    func connector<T: Decodable & Sendable>(_ route: ConnectorRoute, session: CloudSession,
                                            fields: [String: String] = [:]) async throws -> T {
        var req = try request("v1/connectors/" + route.rawValue, method: route == .accounts ? "GET" : "POST",
                              cookie: session.cookie, tag: session.tag)
        // These lookups do not contact Google. Mail watches and the token exchange can take longer.
        if route == .accounts || route == .connect || route == .digest { req.timeoutInterval = 15 }
        if route != .accounts {
            req.setValue("application/json", forHTTPHeaderField: "Content-Type")
            let data = try JSONEncoder().encode(fields)
            guard data.count <= 32 * 1024 else { throw AgentError.oversized }
            req.httpBody = data
        }
        return try await read(req)
    }
}

@Observable @MainActor
final class GoogleConnections {
    private(set) var accounts: [GoogleLink] = []
    private var accountRead: Task<[GoogleLink], Error>?
    var loading: Bool { accountRead != nil }
    private var authorizingTag: String?
    private var ownerTag: String?
    private var updateID = UUID()
    var problem: String?

    func refresh(_ account: Account) async {
        let tag = account.session?.tag
        if ownerTag != tag { accounts = []; problem = nil; ownerTag = tag; accountRead = nil }
        guard let session = account.session, let api = account.api else { return }
        guard !loading, authorizingTag != tag else { return }
        let current = UUID()
        updateID = current
        defer { if updateID == current { accountRead = nil } }
        do {
            // A detail screen can appear before the catalog finishes loading.
            // Keep the same read alive across that transition.
            let read = Task<[GoogleLink], Error> { try await api.connector(.accounts, session: session) }
            accountRead = read
            let links = try await read.value
            guard updateID == current, tag == account.session?.tag else { return }
            accounts = links
            problem = nil
        } catch {
            if updateID == current && tag == account.session?.tag {
                problem = Self.explain(error, checkingService: true)
                if error as? AgentError == .http(401) { account.expire() }
            }
        }
    }

    @discardableResult
    func authorize(_ kind: ConnectorKind, manage: Bool, account: Account,
                   open: @MainActor (URL) async throws -> URL = AuthBrowser.connectGoogle) async throws -> GoogleLink {
        guard let session = account.session, let api = account.api, kind.google else { throw AgentError.http(401) }
        guard authorizingTag != session.tag else { throw AgentError.unavailable("请先完成当前授权。") }
        authorizingTag = session.tag
        defer { if authorizingTag == session.tag { authorizingTag = nil } }
        // The server accepts one interactive operation per user. Queue a tap during the catalog read.
        if ownerTag == session.tag { _ = await accountRead?.result }
        try Task.checkCancellation()
        guard account.session?.tag == session.tag else { throw CancellationError() }
        let start: GoogleAuthLink = try await api.connector(.connect, session: session,
            fields: ["kind": kind.rawValue, "mode": manage ? "manage" : "read"])
        try Task.checkCancellation()
        guard account.session?.tag == session.tag else { throw CancellationError() }
        try start.validate(endpoint: api.endpoint)
        let callback = try await open(start.url)
        try Task.checkCancellation()
        guard session.tag == account.session?.tag else { throw CancellationError() }
        let link: GoogleLink = try await api.connector(.finish, session: session,
            fields: ["flow": start.flow, "ticket": try start.ticket(from: callback)])
        guard session.tag == account.session?.tag else { throw CancellationError() }
        guard link.kind == kind, link.mode == (manage ? "manage" : "read") else { throw AgentError.invalidResponse }
        updateID = UUID()
        accountRead = nil
        if ownerTag != session.tag { accounts = []; ownerTag = session.tag }
        accounts.removeAll { $0.id == link.id }
        accounts.append(link)
        problem = nil
        return link
    }

    func disconnect(_ link: GoogleLink, account: Account) async throws {
        guard let session = account.session, let api = account.api else { throw AgentError.http(401) }
        let _: DisconnectResult = try await api.connector(.disconnect, session: session, fields: ["account": link.id])
        if session.tag == account.session?.tag {
            account.mailAlerts.disable(link.id)
            updateID = UUID()
            accountRead = nil
            accounts.removeAll { $0.id == link.id }
        }
    }

    static func authorizationError(_ error: Error) -> String {
        if (error as? URLError)?.code == .timedOut {
            return "连接请求超时，请检查网络并刷新账号列表后重试。"
        }
        switch error as? AgentError {
        case .invalidResponse: return "无法验证 Google 授权信息，请重新连接。"
        case .http(429): return "另一个请求正在处理中，请稍后重新连接。"
        case .http(403): return "授权已过期或权限不完整，请重新选择账号并确认所需权限。"
        default: return explain(error, checkingService: true)
        }
    }

    static func explain(_ error: Error, checkingService: Bool = false) -> String {
        switch error as? AgentError {
        case .http(404) where !checkingService: "账号或内容已不存在，请刷新后重试。"
        case .http(404), .http(501): "服务器尚未启用 Gmail 和 Google 日历连接器。请在服务端配置连接器的 Google OAuth 凭据和回调地址。"
        case .http(428): "Google 授权已失效或不完整，请重新连接对应账号。"
        case .http(403): "授权不足，或登录账号已变化。请核对当前连接。"
        case .http(409): "操作已处理或失效，请刷新后核对结果。"
        case .http(400): "请检查请求内容和日期范围。"
        case .http(502): "暂时无法访问 Google 服务。"
        case .http(504): "操作结果未确认，请先核对邮箱或日历。"
        default: error.localizedDescription
        }
    }
}

@MainActor
struct LinkedGoogleAPI {
    let link: GoogleLink
    let account: Account
    let tag: String

    func call<T: Decodable & Sendable>(_ route: ConnectorRoute, _ fields: [String: String] = [:]) async throws -> T {
        guard let api = account.api, let session = account.session, tag == session.tag else { throw AgentError.http(401) }
        var payload = fields
        payload["account"] = link.id
        do {
            let value: T = try await api.connector(route, session: session, fields: payload)
            guard tag == account.session?.tag else { throw CancellationError() }
            return value
        } catch AgentError.http(401) {
            if account.session?.tag == tag { account.expire() }
            throw AgentError.http(401)
        }
    }
}
