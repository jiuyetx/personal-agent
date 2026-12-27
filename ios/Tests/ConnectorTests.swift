import Foundation
import Testing
@testable import PersonalAgent

@Test func catalogContainsFiveIndependentConnectors() {
    #expect(ConnectorKind.allCases.filter(\.google) == [.gmail, .calendar])
    #expect(ConnectorKind.allCases.filter { $0.matches("日历") } == [.calendar, .events])
    #expect(ConnectorKind.allCases.filter { $0.matches("gmail") } == [.gmail])
    #expect(ConnectorKind.allCases.filter { $0.matches("待办") } == [.reminders])
    #expect(ConnectorKind.allCases.filter { $0.matches("步数") } == [.health])
}

@Test func googleAuthorizationCallbackIsBoundToExpectedOriginAndState() throws {
    let flow = String(repeating: "s", count: 43)
    let link = GoogleAuthLink(url: try #require(URL(string: "https://accounts.google.com/o/oauth2/auth?state=" + flow)), flow: flow)
    try link.validate()
    for address in ["https://accounts.google.com.invalid/?state=" + flow,
                    "https://accounts.google.com/?state=wrong",
                    "http://accounts.google.com/?state=" + flow] {
        let wrong = GoogleAuthLink(url: try #require(URL(string: address)), flow: flow)
        #expect(throws: AgentError.invalidResponse) { try wrong.validate() }
    }
    let ticket = String(repeating: "t", count: 43)
    let prefix = "personalagent-connectors://oauth/complete?"
    #expect(try link.ticket(from: #require(URL(string: prefix + "ticket=" + ticket))) == ticket)
    for input in [prefix + "ticket=123", prefix + "ticket=\(ticket)&ticket=\(ticket)",
                  "personalagent-connectors://other/complete?ticket=" + ticket, prefix + "cancelled=1"] {
        let url = try #require(URL(string: input))
        #expect(throws: CancellationError.self) { try link.ticket(from: url) }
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
    override func startLoading() {
        let url = request.url!
        var code = 200
        var json = ""
        let tag = String(repeating: "b", count: 32)
        if request.value(forHTTPHeaderField: "X-Webchat-Session") != tag ||
            request.value(forHTTPHeaderField: "Cookie") != "__Host-pa_session=" + String(repeating: "t", count: 43) {
            code = 401
        } else if request.httpMethod == "POST" && request.value(forHTTPHeaderField: "Origin") != "https://chat.example.org" {
            code = 403
        } else {
            switch url.path {
            case "/v1/connectors/accounts":
                json = """
                [{"kind":"gmail","email":"a@example.test","mode":"manage","id":"a"},
                 {"kind":"gmail","email":"b@example.test","mode":"read","id":"b"},
                 {"kind":"calendar","email":"a@example.test","mode":"read","id":"c"}]
                """
            case "/v1/connectors/get":
                json = """
                {"id":"abc","from":"Unit","subject":"Hello","preview":"demo","body":"Demo body","reply_to":"a@example.test",
                "received":1000,"starred":false,"unread":true,"inbox":true}
                """
            case "/v1/connectors/events":
                json = """
                {"items":[{"id":"evt","title":"日程","start":"2026-08-10","end":"2026-08-11","location":"","all_day":true}],"next":""}
                """
            case "/v1/connectors/finish": code = 428
            default: code = 404
            }
        }
        let response = HTTPURLResponse(url: url, statusCode: code, httpVersion: nil, headerFields: ["Content-Type": "application/json"])!
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: Data(json.utf8))
        client?.urlProtocolDidFinishLoading(self)
    }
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
