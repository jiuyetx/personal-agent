import Foundation
import Observation
import UIKit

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

    func validate() throws {
        guard url.scheme == "https", url.host == "accounts.google.com", url.port == nil,
              url.user == nil, url.password == nil, Webchat.isToken(flow),
              URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems?.first(where: { $0.name == "state" })?.value == flow else {
            throw AgentError.invalidResponse
        }
    }

    func ticket(from callback: URL) throws -> String {
        guard callback.scheme == Self.scheme, callback.host == "oauth", callback.path == "/complete",
              callback.user == nil, callback.password == nil, callback.port == nil,
              let items = URLComponents(url: callback, resolvingAgainstBaseURL: false)?.queryItems,
              items.count == 1, items.first?.name == "ticket",
              let value = items.first?.value, Webchat.isToken(value) else { throw CancellationError() }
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
    case accounts, connect, finish, disconnect, list, alerts, get, modify, prepare, send, events, createEvent
}

extension Webchat {
    func connector<T: Decodable & Sendable>(_ route: ConnectorRoute, session: CloudSession,
                                            fields: [String: String] = [:]) async throws -> T {
        var req = try request("v1/connectors/" + route.rawValue, method: route == .accounts ? "GET" : "POST",
                              cookie: session.cookie, tag: session.tag)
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
    private(set) var loading = false
    private var ownerTag: String?
    private var updateID = UUID()
    var problem: String?

    func refresh(_ account: Account) async {
        let tag = account.session?.tag
        if ownerTag != tag { accounts = []; problem = nil; ownerTag = tag; loading = false }
        guard let session = account.session, let api = account.api else { return }
        guard !loading else { return }
        let current = UUID()
        updateID = current
        loading = true
        defer { if updateID == current { loading = false } }
        do {
            // A detail screen can appear before the catalog finishes loading.
            // Keep the same read alive across that transition.
            let read = Task<[GoogleLink], Error> { try await api.connector(.accounts, session: session) }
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

    func authorize(_ kind: ConnectorKind, manage: Bool, account: Account) async throws {
        guard let session = account.session, let api = account.api, kind.google else { throw AgentError.http(401) }
        guard let window = UIApplication.shared.connectedScenes.compactMap({ $0 as? UIWindowScene })
            .first(where: { $0.activationState == .foregroundActive })?.keyWindow else {
            throw AgentError.unavailable("请返回应用后重试。")
        }
        let start: GoogleAuthLink = try await api.connector(.connect, session: session,
            fields: ["kind": kind.rawValue, "mode": manage ? "manage" : "read"])
        try start.validate()
        let browser = AuthBrowser(window: window)
        let callback = try await browser.open(start.url, scheme: GoogleAuthLink.scheme)
        try Task.checkCancellation()
        guard session.tag == account.session?.tag else { throw CancellationError() }
        let link: GoogleLink = try await api.connector(.finish, session: session,
            fields: ["flow": start.flow, "ticket": try start.ticket(from: callback)])
        guard session.tag == account.session?.tag, link.kind == kind else { throw CancellationError() }
        updateID = UUID()
        loading = false
        accounts.removeAll { $0.id == link.id }
        accounts.append(link)
        problem = nil
    }

    func disconnect(_ link: GoogleLink, account: Account) async throws {
        guard let session = account.session, let api = account.api else { throw AgentError.http(401) }
        let _: DisconnectResult = try await api.connector(.disconnect, session: session, fields: ["account": link.id])
        if session.tag == account.session?.tag {
            account.mailAlerts.disable(link.id)
            updateID = UUID()
            loading = false
            accounts.removeAll { $0.id == link.id }
        }
    }

    static func explain(_ error: Error, checkingService: Bool = false) -> String {
        switch error as? AgentError {
        case .http(404) where !checkingService: "账号或内容已不存在，请刷新后重试。"
        case .http(404), .http(501): "云端尚未启用 Gmail 和 Google 日历。这不影响 iPhone 的健康、日历和提醒事项。"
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
