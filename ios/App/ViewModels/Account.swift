import Foundation
import Observation

@MainActor @Observable
final class Account {
    let api: Webchat?
    let mailAlerts: MailAlerts
    private(set) var session: CloudSession? {
        didSet {
            if oldValue?.tag != session?.tag { mailAlerts.bind(session?.tag) }
        }
    }
    private(set) var busy = false
    var problem: String?

    init(api: Webchat? = Endpoint.configured.map({ Webchat(endpoint: $0) }), mailAlerts: MailAlerts = MailAlerts()) {
        self.api = api
        self.mailAlerts = mailAlerts
    }

    func verify(cookie: String? = nil) async {
        guard let api, !busy else { return }
        busy = true
        defer { busy = false }
        problem = nil
        let store = Keychain(endpoint: api.endpoint)
        do {
            guard let token = try cookie ?? store.read() else { session = nil; return }
            let verified = try await api.authenticate(cookie: token)
            try Task.checkCancellation()
            if cookie != nil { try store.save(token) }
            session = verified
        } catch AgentError.http(401) {
            expire()
        } catch is URLError {
            guard !Task.isCancelled else { return }
            if let saved = try? store.read(), cookie == nil {
                session = TimelineCache(endpoint: api.endpoint).session(for: saved)
            }
            problem = "暂时无法联网。"
        } catch {
            if !Task.isCancelled { session = nil; problem = error.localizedDescription }
        }
    }

    func signIn(_ provider: LoginProvider,
                authorize: @MainActor (URL) async throws -> URL = AuthBrowser.login) async {
        guard !busy, session == nil else { return }
        guard let api else { problem = AgentError.noService.localizedDescription; return }
        busy = true
        defer { busy = false }
        problem = nil
        do {
            let challenge = try LoginChallenge()
            let start = try await api.startLogin(provider, challenge: challenge)
            try Task.checkCancellation()
            let callback = try await authorize(start.url)
            try Task.checkCancellation()
            let result = try await api.finishLogin(state: start.state, ticket: start.ticket(from: callback), challenge: challenge)
            let verified = try await api.authenticate(cookie: result.cookie)
            try Task.checkCancellation()
            guard result.tag == verified.tag else { throw AgentError.invalidResponse }
            try Keychain(endpoint: api.endpoint).save(verified.cookie)
            session = verified
        } catch is CancellationError {
            // Closing the account chooser is not a failed login.
        } catch {
            if !Task.isCancelled { problem = Self.loginError(error, provider: provider) }
        }
    }

    static func loginError(_ error: Error, provider: LoginProvider) -> String {
        let name = provider.displayName
        if let networkError = error as? URLError, networkError.code == .timedOut {
            return "\(name) 登录请求超时，请检查网络后重试。"
        }
        switch error as? AgentError {
        case .http(404), .http(405), .http(501):
            return "当前服务器尚未启用 \(name) 登录。可以先使用 GitHub 登录。"
        case .http(403):
            return "服务器拒绝了 \(name) 登录请求，请检查云端服务域名和请求来源配置。"
        case .http(400), .http(401), .invalidResponse:
            return "未能验证这次登录，请重新授权。"
        case .http(502), .http(503), .http(504):
            return "暂时无法通过 \(name) 登录，请稍后重试。"
        default: return error.localizedDescription
        }
    }

    func expire() {
        session = nil
        problem = AgentError.http(401).localizedDescription
        if let api {
            TimelineCache(endpoint: api.endpoint).clear()
            do { try Keychain(endpoint: api.endpoint).clear() }
            catch { problem = error.localizedDescription }
        }
    }

    func logout() async {
        guard let api, let session, !busy else { return }
        busy = true
        defer { busy = false }
        problem = nil
        self.session = nil
        TimelineCache(endpoint: api.endpoint).clear()
        do { try Keychain(endpoint: api.endpoint).clear() }
        catch { problem = error.localizedDescription }
        do { try await api.logout(session) }
        catch AgentError.http(401) { }
        catch { problem = "无法确认云端会话已注销，服务端会话可能仍有效。" }
    }
}
