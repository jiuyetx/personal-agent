import Foundation
import Testing
@testable import PersonalAgent

@Test @MainActor func offlineMessageValidationKeepsDraft() async throws {
    let endpoint = try #require(Endpoint(host: "chat.example.org"))
    let api = Webchat(endpoint: endpoint)
    let session = CloudSession(cookie: String(repeating: "a", count: 43), tag: String(repeating: "f", count: 32))
    let vm = ChatViewModel(api: api, session: session)
    vm.draft = " \n"
    #expect(!vm.canSend)
    let longText = String(repeating: "字", count: 3000)
    vm.draft = longText
    vm.send()
    #expect(vm.busy)
    #expect(!vm.canSend)
    for _ in 0..<100 where vm.busy { try await Task.sleep(for: .milliseconds(10)) }
    #expect(vm.draft == longText)
    #expect(vm.items.isEmpty)
    #expect(!vm.busy)
    #expect(vm.problem == AgentError.oversized.localizedDescription)
}

@Test func keychainIsScopedToEachService() throws {
    let name = UUID().uuidString.lowercased()
    let first = Keychain(endpoint: try #require(Endpoint(host: name + ".example.org")))
    let other = Keychain(endpoint: try #require(Endpoint(host: name + ".example.net")))
    defer { try? first.clear() }
    try first.save("temporary")
    #expect(try first.read() == "temporary")
    #expect(try other.read() == nil)
    try first.save("updated")
    #expect(try first.read() == "updated")
    try first.clear()
    #expect(try first.read() == nil)
}

@Test @MainActor func loginOnlyImportsTheServiceSession() throws {
    let endpoint = try #require(Endpoint(host: "chat.example.org"))
    let token = String(repeating: "T", count: 43)
    func makeCookie(_ host: String, name: String = Webchat.cookieName, httpOnly: Bool = true) throws -> HTTPCookie {
        var properties: [HTTPCookiePropertyKey: Any] = [
            .name: name, .value: token, .domain: host, .path: "/", .secure: "TRUE"
        ]
        if httpOnly { properties[.init(rawValue: "HttpOnly")] = "TRUE" }
        return try #require(HTTPCookie(properties: properties))
    }
    let unrelated = try [
        makeCookie("github.com"), makeCookie(".example.org"),
        makeCookie("chat.example.org", name: "__Host-pa_login"),
        makeCookie("chat.example.org", httpOnly: false)
    ]
    #expect(GitHubLogin.sessionToken(in: unrelated, for: endpoint) == nil)
    let expected = try makeCookie("chat.example.org")
    #expect(GitHubLogin.sessionToken(in: unrelated + [expected], for: endpoint) == token)
}

@Test @MainActor func unsignedDraftIsNeverSent() {
    let model = ChatViewModel()
    model.draft = "请先保留这句话"
    model.send()
    #expect(model.draft == "请先保留这句话")
    #expect(model.items.isEmpty && !model.busy)
}

@MainActor private func simulatedLogin(_ url: URL) throws -> URL {
    let query = URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems
    let state = try #require(query?.first(where: { $0.name == "state" })?.value)
    let ticket = String(repeating: "t", count: 43)
    return try #require(URL(string: "personalagent-login://oauth/complete?state=\(state)&ticket=\(ticket)"))
}

@Test @MainActor func socialLoginPersistsOnlyVerifiedSessionsAndLogsOut() async throws {
    for provider in [LoginProvider.apple, .google] {
        let api = loginClient(UUID().uuidString.lowercased())
        let keychain = Keychain(endpoint: api.endpoint)
        defer { try? keychain.clear() }
        let account = Account(api: api)
        await account.signIn(provider, authorize: simulatedLogin)
        let session = try #require(account.session)
        #expect(account.problem == nil && !account.busy)
        #expect(try keychain.read() == session.cookie)
        let restored = Account(api: api)
        await restored.verify()
        #expect(restored.session?.tag == session.tag)
        await restored.logout()
        #expect(restored.session == nil && restored.problem == nil)
        #expect(try keychain.read() == nil)
    }
}

@Test @MainActor func cancelledOrMismatchedLoginNeverReachesKeychain() async throws {
    let api = loginClient("disagree-" + UUID().uuidString.lowercased())
    let keychain = Keychain(endpoint: api.endpoint)
    defer { try? keychain.clear() }
    let account = Account(api: api)
    await account.signIn(.google) { _ in throw CancellationError() }
    #expect(account.session == nil && !account.busy && account.problem == nil)
    #expect(try keychain.read() == nil)
    await account.signIn(.apple, authorize: simulatedLogin)
    #expect(account.session == nil && !account.busy && account.problem != nil)
    #expect(try keychain.read() == nil)
}

@Test @MainActor func unavailableLoginExplainsWhyAndUnlocksBothButtons() async {
    let unconfigured = Account(api: nil)
    let disabled = Account(api: loginClient("disabled"))
    for provider in [LoginProvider.apple, .google] {
        for account in [unconfigured, disabled] {
            await account.signIn(provider) { _ in
                Issue.record("Authorization must not open without a valid login URL")
                throw CancellationError()
            }
            #expect(account.session == nil && !account.busy)
        }
        #expect(unconfigured.problem == AgentError.noService.localizedDescription)
        #expect(disabled.problem == "当前服务器尚未启用 \(provider.displayName) 登录。可以先使用 GitHub 登录。")
    }
}

@Test @MainActor func socialLoginCanRetryAfterFailureAndIgnoresConcurrentTaps() async throws {
    let account = Account(api: loginClient(UUID().uuidString.lowercased()))
    await account.signIn(.apple) { _ in
        #expect(account.busy)
        await account.signIn(.google) { _ in
            Issue.record("Another login is already in progress")
            throw CancellationError()
        }
        throw URLError(.timedOut)
    }
    #expect(account.problem?.contains("Apple 登录请求超时") == true)
    #expect(!account.busy && account.session == nil)
    await account.signIn(.google) { url in
        #expect(url.host == "accounts.google.com")
        #expect(account.problem == nil)
        throw CancellationError()
    }
    #expect(!account.busy && account.session == nil && account.problem == nil)
}
