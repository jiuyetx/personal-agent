import Foundation
import HealthKit
import Speech
import UserNotifications
import Testing
@testable import PersonalAgent

@Test @MainActor func speechAuthorizationAcceptsBackgroundReplies() async {
    for expected in [SFSpeechRecognizerAuthorizationStatus.authorized, .denied, .restricted, .notDetermined] {
        let status = await VoiceDraft.speechAuthorization { reply in
            DispatchQueue.global().async { reply(expected) }
        }
        MainActor.assertIsolated()
        #expect(status == expected)
    }
}

@Test func catalogContainsFiveIndependentConnectors() {
    #expect(ConnectorKind.allCases.filter(\.google) == [.gmail, .calendar])
    #expect(ConnectorKind.allCases.filter { $0.matches("日历") } == [.calendar, .events])
    #expect(ConnectorKind.allCases.filter { $0.matches("gmail") } == [.gmail])
    #expect(ConnectorKind.allCases.filter { $0.matches("待办") } == [.reminders])
    #expect(ConnectorKind.allCases.filter { $0.matches("步数") } == [.health])
}

@Test func googleAuthorizationCallbackIsBoundToExpectedOriginAndState() throws {
    let flow = String(repeating: "s", count: 43)
    let endpoint = try #require(Endpoint(host: "chat.example.org"))
    let base = "https://accounts.google.com/o/oauth2/auth?"
    let redirect = "https://chat.example.org/auth/google/connectors/callback"
    let address = base + "state=\(flow)&redirect_uri=\(redirect)"
    let link = GoogleAuthLink(url: try #require(URL(string: address)), flow: flow)
    try link.validate(endpoint: endpoint)
    for address in [address.replacingOccurrences(of: ".com/", with: ".com.invalid/"),
                    address.replacingOccurrences(of: flow, with: "wrong"),
                    address.replacingOccurrences(of: "connectors", with: "login"),
                    address.replacingOccurrences(of: "https://accounts", with: "http://accounts"),
                    address + "&state=" + flow, address + "&redirect_uri=" + redirect] {
        let wrong = GoogleAuthLink(url: try #require(URL(string: address)), flow: flow)
        #expect(throws: AgentError.invalidResponse) { try wrong.validate(endpoint: endpoint) }
    }
    let ticket = String(repeating: "t", count: 43)
    let prefix = "personalagent-connectors://oauth/complete?"
    #expect(try link.ticket(from: #require(URL(string: prefix + "ticket=" + ticket))) == ticket)
    #expect(try link.ticket(from: #require(URL(string: prefix + "ticket=" + ticket + "#"))) == ticket)
    let denied = try #require(URL(string: prefix + "cancelled=1"))
    #expect(throws: CancellationError.self) { try link.ticket(from: denied) }
    for input in [prefix + "ticket=123", prefix + "ticket=\(ticket)&ticket=\(ticket)",
                  "personalagent-connectors://other/complete?ticket=" + ticket, prefix + "ticket=\(ticket)#extra"] {
        let url = try #require(URL(string: input))
        #expect(throws: AgentError.invalidResponse) { try link.ticket(from: url) }
    }
}

@Test func calendarWindowUsesLocalMidnights() throws {
    var calendar = Calendar(identifier: .gregorian)
    calendar.timeZone = try #require(TimeZone(identifier: "America/New_York"))
    let time = try #require(calendar.date(from: DateComponents(year: 2026, month: 3, day: 7, hour: 11)))
    let week = AgendaWindow.week(now: time, calendar: calendar)
    #expect(calendar.component(.hour, from: week.start) == 0)
    #expect(calendar.component(.hour, from: week.end) == 0)
    #expect(calendar.dateComponents([.day], from: week.start, to: week.end).day == 7)
    #expect(week.end.timeIntervalSince(week.start) == 167 * 3600)
}

private final class GoogleFixture: URLProtocol, @unchecked Sendable {
    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
    override func stopLoading() {}
    private func fields() -> [String: String]? {
        var data = request.httpBody ?? Data()
        if let stream = request.httpBodyStream {
            stream.open()
            defer { stream.close() }
            var buffer = [UInt8](repeating: 0, count: 1024)
            let count = stream.read(&buffer, maxLength: 1024)
            if count > 0 { data = Data(buffer.prefix(count)) }
        }
        return try? JSONDecoder().decode([String: String].self, from: data)
    }

    override func startLoading() {
        let url = request.url!
        let host = url.host ?? ""
        var code = 200
        var json = ""
        let tag = String(repeating: host.hasPrefix("auth-") ? "d" : "b", count: 32)
        if url.path == "/v1/session" {
            json = #"{"session_id":"\#(tag)"}"#
        } else if request.value(forHTTPHeaderField: "X-Webchat-Session") != tag ||
            request.value(forHTTPHeaderField: "Cookie") != "__Host-pa_session=" + String(repeating: "t", count: 43) {
            code = 401
        } else if request.httpMethod == "POST" && request.value(forHTTPHeaderField: "Origin") != "https://" + (url.host ?? "") {
            code = 403
        } else if host.hasPrefix("auth-disabled-") {
            code = 501
        } else {
            switch url.path {
            case "/v1/connectors/accounts":
                json = """
                [{"kind":"gmail","email":"a@example.test","mode":"manage","id":"a"},
                 {"kind":"gmail","email":"b@example.test","mode":"read","id":"b"},
                 {"kind":"calendar","email":"a@example.test","mode":"read","id":"c"}]
                """
            case "/v1/connectors/connect":
                let input = fields()
                guard request.httpMethod == "POST", request.timeoutInterval <= 15, input?["kind"] == "gmail",
                      let mode = input?["mode"], ["read", "manage"].contains(mode) else { code = 400; break }
                let flow = String(repeating: mode == "read" ? "r" : "m", count: 43)
                let redirect = "https%3A%2F%2F\(host)%2Fauth%2Fgoogle%2Fconnectors%2Fcallback"
                json = #"{"flow":"\#(flow)","url":"https://accounts.google.com/o/oauth2/auth?state=\#(flow)&redirect_uri=\#(redirect)"}"#
            case "/v1/connectors/get":
                json = """
                {"id":"abc","from":"Unit","subject":"Hello","preview":"demo","body":"Demo body","reply_to":"a@example.test",
                "received":1000,"starred":false,"unread":true,"inbox":true}
                """
            case "/v1/connectors/digest":
                let input = fields()
                guard request.httpMethod == "POST", input?["account"] == "b" else { code = 403; break }
                switch input?["action"] {
                case "on", "status":
                    json = #"{"enabled":true,"cutoff":1800000000,"latest":"0123456789abcdef0123456789abcdef"}"#
                case "off": json = #"{"enabled":false}"#
                default: code = 400
                }
            case "/v1/connectors/alerts":
                let input = fields()
                if input?["account"] != String(repeating: "a", count: 32) { code = 403 }
                else if input?["cursor"] == nil { json = #"{"cursor":"100","ids":[],"reset":false}"# }
                else { json = #"{"cursor":"102","ids":["abc","abc","def"],"reset":false}"# }
            case "/v1/connectors/events":
                json = """
                {"items":[{"id":"evt","title":"日程","start":"2026-08-10","end":"2026-08-11","location":"","all_day":true}],"next":""}
                """
            case "/v1/connectors/finish":
                let input = fields()
                guard input?["ticket"] == String(repeating: "k", count: 43), let flow = input?["flow"] else {
                    code = 428; break
                }
                let mode = flow == String(repeating: "r", count: 43) ? "read" : "manage"
                json = #"{"kind":"gmail","email":"new@example.test","mode":"\#(mode)","id":"new"}"#
            default: code = 404
            }
        }
        let response = HTTPURLResponse(url: url, statusCode: code, httpVersion: nil, headerFields: ["Content-Type": "application/json"])!
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: Data(json.utf8))
        client?.urlProtocolDidFinishLoading(self)
    }
}

@Test @MainActor func gmailAuthorizationQueuesTapsAndHandlesDisabledService() async throws {
    for disabled in [true, false] {
        let cfg = URLSessionConfiguration.ephemeral
        cfg.protocolClasses = [GoogleFixture.self]
        let host = (disabled ? "auth-disabled-" : "auth-") + UUID().uuidString.lowercased() + ".example.org"
        let api = Webchat(endpoint: try #require(Endpoint(host: host)), configuration: cfg)
        defer { try? Keychain(endpoint: api.endpoint).clear() }
        let account = Account(api: api)
        await account.verify(cookie: String(repeating: "t", count: 43))
        try #require(account.session != nil)
        let google = GoogleConnections()
        let read = Task { await google.refresh(account) }
        await Task.yield()
        for manage in [false, true] {
            var opened = false
            do {
                try await google.authorize(.gmail, manage: manage, account: account) { url in
                    opened = true
                    let flow = String(repeating: manage ? "m" : "r", count: 43)
                    #expect(url.host == "accounts.google.com")
                    #expect(url.query?.contains("state=" + flow) == true)
                    let ticket = String(repeating: "k", count: 43)
                    return try #require(URL(string: "personalagent-connectors://oauth/complete?ticket=" + ticket))
                }
                #expect(!disabled)
                let added = google.accounts.filter { $0.id == "new" }
                #expect(added.count == 1)
                #expect(added.first?.canManage == manage)
            } catch {
                #expect(disabled)
                #expect(error as? AgentError == .http(501))
                #expect(GoogleConnections.authorizationError(error).contains("尚未启用"))
            }
            #expect(opened == !disabled)
        }
        await read.value
        #expect(!google.loading)
        #expect(account.session != nil)
        if !disabled {
            await #expect(throws: CancellationError.self) {
                try await google.authorize(.gmail, manage: false, account: account) { _ in
                    account.expire()
                    return try #require(URL(string: "personalagent-connectors://oauth/complete?ticket=" + String(repeating: "k", count: 43)))
                }
            }
            #expect(google.accounts.first(where: { $0.id == "new" })?.canManage == true)
        }
    }
    #expect(GoogleConnections.authorizationError(URLError(.timedOut)).contains("超时"))
    #expect(GoogleConnections.authorizationError(AgentError.invalidResponse).contains("无法验证"))
}

@Test func connectorAPISeparatesAccountsAndMapsPayloads() async throws {
    let cfg = URLSessionConfiguration.ephemeral
    cfg.protocolClasses = [GoogleFixture.self]
    let api = Webchat(endpoint: try #require(Endpoint(host: "chat.example.org")), configuration: cfg)
    let session = CloudSession(cookie: String(repeating: "t", count: 43), tag: String(repeating: "b", count: 32))
    let links: [GoogleLink] = try await api.connector(.accounts, session: session)
    #expect(links.map(\.canManage) == [true, false, false])
    #expect(links.filter { $0.kind == .gmail }.count == 2)
    let item: GmailItem = try await api.connector(.get, session: session, fields: ["account": "b", "id": "abc"])
    #expect(item.replyTo == "a@example.test")
    #expect(item.date.timeIntervalSince1970 == 1)
    for action in ["on", "status", "off"] {
        let result: MailDigestStatus = try await api.connector(.digest, session: session, fields: ["account": "b", "action": action])
        #expect(result.enabled == (action != "off"))
        #expect(result.cutoff == (result.enabled ? 1800000000 : nil))
        #expect(Webchat.isID(result.latest ?? "") == result.enabled)
    }
    let page: ConnectorPage<GoogleEvent> = try await api.connector(.events, session: session, fields: ["account": "c"])
    #expect(page.items.first?.period == "2026-08-10 · 全天")
    await #expect(throws: AgentError.http(428)) {
        let _: GoogleLink = try await api.connector(.finish, session: session)
    }
}

@Test @MainActor func deviceConnectionsNeverAssumeFirstRunAccess() throws {
    let suite = UUID().uuidString
    let local = try #require(UserDefaults(suiteName: suite))
    defer { local.removePersistentDomain(forName: suite) }
    let device = DeviceConnections(defaults: local)
    #expect(device.enabled.isEmpty)
    #expect(throws: AgentError.self) { try device.upcoming() }
    device.disconnect(.health)
    #expect(!device.enabled.contains(.health))
}

@Test @MainActor func deviceHealthOnlySharesRequestedAndApprovedMetrics() async throws {
    #expect(DeviceConnections.activityTypes(for: "我今天走了多少步") == [.stepCount])
    #expect(DeviceConnections.activityTypes(for: "How many steps today?") == [.stepCount])
    #expect(DeviceConnections.activityTypes(for: "今天的步数和活动能量") == [.stepCount, .activeEnergyBurned])
    #expect(DeviceConnections.activityTypes(for: "走了多远") == [.distanceWalkingRunning])
    func steps(_ value: Double?) -> ActivityMetric {
        ActivityMetric(id: "steps", title: "步数", value: value, unit: "步", symbol: "figure.walk")
    }
    let missing = await DeviceConnections.activityResult([steps(nil)]) { _ in
        Issue.record("No health data to share")
        return true
    }
    #expect(missing.contains("暂无数据") && !missing.contains("0 步"))
    let zero = await DeviceConnections.activityResult([steps(0)]) { _ in true }
    #expect(zero.contains("0 步"))
    let declined = await DeviceConnections.activityResult([steps(4321)]) { _ in false }
    #expect(!declined.contains("4321"))
    let model = ChatViewModel()
    for allow in [true, false] {
        let pending = Task { @MainActor in
            await DeviceConnections.activityResult([steps(4321)], approve: model.approveHealth)
        }
        for _ in 0..<100 where model.healthPreview == nil { try await Task.sleep(for: .milliseconds(10)) }
        #expect(model.healthPreview == "步数：4321 步")
        model.respondToHealthRequest(allow: allow)
        let result = await pending.value
        #expect(result.contains("4321") == allow)
        #expect(model.healthPreview == nil)
    }
    let cancelled = Task { await model.approveHealth("test") }
    for _ in 0..<100 where model.healthPreview == nil { try await Task.sleep(for: .milliseconds(10)) }
    cancelled.cancel()
    #expect(await cancelled.value == false)
    #expect(model.healthPreview == nil)
}

@Test func dailyDigestUsesLocalDayAndBoundedPreviewsOnly() throws {
    var local = Calendar(identifier: .gregorian)
    local.timeZone = try #require(TimeZone(identifier: "Asia/Shanghai"))
    let time = Date(timeIntervalSince1970: 1_704_067_200)
    #expect(MailDigest.query(now: time, calendar: local) == "in:inbox after:1704038399 before:1704067201")
    let rows = (1...16).map {
        GmailItem(id: "\($0)", from: "Sender", subject: "Mail \($0)", preview: "Summary", body: "PRIVATE BODY",
                  replyTo: nil, received: 100, starred: false, unread: true, inbox: true)
    }
    let input = MailDigest.input(rows)
    #expect(input.contains("Mail 15"))
    #expect(!input.contains("Mail 16"))
    #expect(!input.contains("PRIVATE BODY"))
}

@Test func mailCheckpointDeduplicatesAndRecoversExpiredHistory() throws {
    var checkpoint = MailCheckpoint(cursor: "9007199254740993")
    let next = MailAlertBatch(cursor: "9007199254740995", ids: ["abc", "abc", "d"], reset: false)
    #expect(try checkpoint.consume(next) == ["abc", "d"])
    let saved = try JSONEncoder().encode(checkpoint)
    checkpoint = try JSONDecoder().decode(MailCheckpoint.self, from: saved)
    #expect(try checkpoint.consume(next).isEmpty)
    #expect(throws: AgentError.invalidResponse) {
        try checkpoint.consume(MailAlertBatch(cursor: "1", ids: [], reset: false))
    }
    #expect(checkpoint.cursor == next.cursor)
    #expect(try checkpoint.consume(MailAlertBatch(cursor: "5", ids: [], reset: true)).isEmpty)
    #expect(checkpoint.reset)
    #expect(checkpoint.cursor == "5")
    let ids = (0..<200).map(String.init)
    #expect(try checkpoint.consume(MailAlertBatch(cursor: "8", ids: ids, reset: false)) == ids)
    #expect(checkpoint.recent.count == 128)
}

@Test func mailNotificationRoutingRejectsMalformedIDs() throws {
    let tag = String(repeating: "a", count: 32)
    let account = String(repeating: "b", count: 32)
    let target = MailTarget(tag: tag, account: account, message: "1af2")
    #expect(MailTarget(identifier: target.id) == target)
    for invalid in [target.id + ".suffix", "mail.aa.bb.cc", "mail.\(tag).\(account).../", target.id + "x"] {
        #expect(MailTarget(identifier: invalid) == nil)
    }
}

@Test func mailClassificationSupportsOldAndNewServers() throws {
    let json = """
    {"id":"abc","from":"Unit","subject":"面试","preview":"demo",
     "received":1000,"starred":false,"unread":true,"inbox":true,"category":"求职","priority":"高"}
    """
    let item = try JSONDecoder().decode(GmailItem.self, from: Data(json.utf8))
    #expect(item.category == "求职")
    #expect(item.priority == "高")
}

@MainActor private final class MockMailNotices: MailNotificationSink {
    var permitted = false
    var sent: [UNNotificationRequest] = []
    var failSecond = true
    var removed: [String] = []
    func remove(_ ids: [String]) { removed += ids }

    func allowed(request: Bool) async throws -> Bool { permitted }
    func post(_ notice: UNNotificationRequest) async throws {
        if sent.count == 1 && failSecond { throw AgentError.interrupted }
        sent.append(notice)
    }
}

@Test @MainActor func alertsRespectPermissionResumeAfterFailureAndIsolateLogins() async throws {
    let cfg = URLSessionConfiguration.ephemeral
    cfg.protocolClasses = [GoogleFixture.self]
    let api = Webchat(endpoint: try #require(Endpoint(host: UUID().uuidString.lowercased() + ".example.org")), configuration: cfg)
    defer { try? Keychain(endpoint: api.endpoint).clear() }
    let sink = MockMailNotices()
    let alerts = MailAlerts(notifications: sink)
    let account = Account(api: api, mailAlerts: alerts)
    await account.verify(cookie: String(repeating: "t", count: 43))
    let tag = try #require(account.session?.tag)
    defer { alerts.bind(nil) }
    let id = String(repeating: "a", count: 32)
    let link = GoogleLink(id: id, kind: .gmail, email: "test@example.org", mode: "read")
    let service = LinkedGoogleAPI(link: link, account: account, tag: tag)
    await alerts.enable(service)
    #expect(!alerts.enabled(id))
    sink.permitted = true
    await alerts.enable(service)
    #expect(alerts.enabled(id))
    #expect(sink.sent.isEmpty)
    await alerts.run(account, foreground: false)
    #expect(sink.sent.count == 1)
    #expect(alerts.problems[id] != nil)
    sink.failSecond = false
    let restored = MailAlerts(notifications: sink)
    restored.bind(tag)
    await restored.run(account, foreground: false)
    await restored.run(account, foreground: false)
    #expect(restored.problems[id] == nil)
    #expect(sink.sent.compactMap { MailTarget(identifier: $0.identifier)?.message } == ["abc", "def"])
    let notice = try #require(sink.sent.first)
    #expect(!notice.content.body.contains(link.email))
    restored.target = MailTarget(identifier: notice.identifier)
    #expect(restored.target?.account == id)
    restored.bind(String(repeating: "c", count: 32))
    #expect(sink.removed == sink.sent.map(\.identifier))
    restored.target = MailTarget(identifier: notice.identifier)
    #expect(restored.target == nil)
    #expect(!restored.enabled(id))
}
