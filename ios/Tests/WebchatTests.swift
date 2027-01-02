import CryptoKit
import Foundation
import os
import Testing
@testable import PersonalAgent

private let id = String(repeating: "a", count: 32)
private let trace = String(repeating: "b", count: 32)
private let token = String(repeating: "t", count: 43)
private let header = #"{"conversation_id":"\#(id)","trace_id":"\#(trace)"}"#
private let meta = "event: meta\ndata: \(header)\n\n"
private let done = "event: done\ndata: {\"conversation_id\":\"\(id)\",\"trace_id\":\"\(trace)\",\"revision\":1}\n\n"
private let chunk = "event: delta\ndata: {\"text\":\"中文🌱\\n\"}\n\n"
private func statusFrame(_ json: String) -> String { "event: status\ndata: \(json)\n\n" }
private let received = statusFrame(#"{"stage":"received","label":"已收到，正在准备处理…","step":1}"#)
private let thinking = statusFrame(#"{"stage":"thinking","label":"正在思考","step":2}"#)
private let tool = statusFrame(#"{"stage":"tool","label":"正在搜索邮件","step":3}"#)
private let progressFrames = received + thinking + tool
private let fixture = CloudSession(cookie: token, tag: trace)

private func parse(_ input: String, expectedID: String? = nil) throws -> [ChatStream.Event] {
    var parser = ChatStream(expectedID: expectedID)
    return try input.utf8.compactMap { try parser.push($0) }
}

@Test func streamBoundariesAndHeartbeats() throws {
    for newline in ["\n", "\r\n", "\r"] {
        let input = meta + ": keep-alive\n\nevent: future\ndata: 123\n\n" + chunk + done
        let events = try parse(input.replacingOccurrences(of: "\n", with: newline))
        #expect(events == [.text("中文🌱\n"), .done(Receipt(conversationId: id, traceId: trace, revision: 1))])
    }
}

@Test func progressIsBoundedAndOnlyFollowsValidMeta() throws {
    let bad = [
        "broken", "null", "[]", #"{"stage":"other","label":"正在思考","step":2}"#,
        #"{"stage":"thinking","label":"secret","step":2}"#,
        #"{"stage":"thinking","label":false,"step":2}"#,
        #"{"stage":"tool","label":"正在搜索邮件","step":"3"}"#,
        #"{"stage":"tool","label":"正在搜索邮件","step":1.5}"#,
        #"{"stage":"tool","label":"正在搜索邮件","step":0}"#,
        #"{"stage":"tool","label":"正在搜索邮件","step":65}"#,
        #"{"stage":"received","label":"已收到，正在准备处理…","step":2}"#,
        #"{"stage":"tool","label":"\#(String(repeating: "字", count: 100))","step":3}"#,
        String(repeating: "x", count: 257 * 1024),
    ].map(statusFrame).joined()
    let stream = received + meta + bad + progressFrames + tool + thinking + chunk +
        statusFrame(#"{"stage":"thinking","label":"正在思考","step":4}"#) + done
    let events = try parse(stream.replacingOccurrences(of: "\n", with: "\r\n"))
    #expect(events == [
        .status(.init(stage: .received, label: "已收到，正在准备处理…", step: 1)),
        .status(.init(stage: .thinking, label: "正在思考", step: 2)),
        .status(.init(stage: .tool, label: "正在搜索邮件", step: 3)),
        .text("中文🌱\n"), .done(.init(conversationId: id, traceId: trace, revision: 1)),
    ])
    #expect(throws: AgentError.invalidResponse) { try parse(meta + progressFrames, expectedID: trace) }
}

@Test func planStepProgressAndNewToolLabelsAreValidated() throws {
    let valid1 = statusFrame(#"{"stage":"received","label":"已收到，正在准备处理…","step":1,"plan_step":1,"plan_total":3}"#)
    let bad = [
        #"{"stage":"tool","label":"正在查询天气预报","step":2,"plan_step":0,"plan_total":3}"#,
        #"{"stage":"tool","label":"正在查询天气预报","step":2,"plan_step":4,"plan_total":3}"#,
        #"{"stage":"tool","label":"正在查询天气预报","step":2,"plan_step":1,"plan_total":7}"#,
        #"{"stage":"tool","label":"正在查询天气预报","step":2,"plan_step":1}"#,
    ].map(statusFrame).joined()
    let valid2 = statusFrame(#"{"stage":"tool","label":"正在查询天气预报","step":2,"plan_step":2,"plan_total":3}"#)
    let valid3 = statusFrame(#"{"stage":"tool","label":"正在查看日历空闲","step":3,"plan_step":3,"plan_total":3}"#)
    let events = try parse(meta + valid1 + bad + valid2 + valid3 + chunk + done)
    #expect(events == [
        .status(.init(stage: .received, label: "已收到，正在准备处理…", step: 1, planStep: 1, planTotal: 3)),
        .status(.init(stage: .tool, label: "正在查询天气预报", step: 2, planStep: 2, planTotal: 3)),
        .status(.init(stage: .tool, label: "正在查看日历空闲", step: 3, planStep: 3, planTotal: 3)),
        .text("中文🌱\n"), .done(.init(conversationId: id, traceId: trace, revision: 1)),
    ])
}

@Test func progressSummaryOnlyCountsObservedTransitions() throws {
    let start = Date.now
    var state = ChatProgress(started: start)
    #expect(state.current == nil && state.completed.isEmpty)
    let next = statusFrame(#"{"stage":"thinking","label":"正在思考","step":4}"#)
    let final = statusFrame(#"{"stage":"answering","label":"正在生成回答","step":5}"#)
    let late = statusFrame(#"{"stage":"thinking","label":"正在思考","step":6}"#)
    for event in try parse(meta + progressFrames + next + final + late) {
        if case .status(let update) = event { state.advance(update) }
    }
    #expect(state.completed == ["思考", "搜索邮件", "思考"])
    #expect(state.current?.stage == .answering)
    #expect(state.seconds(at: start.addingTimeInterval(16.5)) == 16)
    #expect(state.seconds(at: start.addingTimeInterval(-1)) == 0)
    var gap = ChatProgress()
    for event in try parse(meta + received + tool) {
        if case .status(let update) = event { gap.advance(update) }
    }
    #expect(gap.completed.isEmpty)
    let create = ChatStream.Status(stage: .tool, label: "正在创建定时任务", step: 3)
    #expect(create.summary == "尝试创建定时任务")
}

@Test func multipleDataLinesAndIncompleteFrames() throws {
    let events = try parse(meta + "event: delta\ndata: {\ndata: \"text\":\"hi\"}\n\n" + done.dropLast())
    #expect(events == [.text("hi")])
}

@Test func badSequenceAndIDsAreRejected() {
    for bad in [chunk, done, meta + meta, meta + done.replacingOccurrences(of: trace, with: id),
                meta + done.replacingOccurrences(of: id, with: trace),
                meta + done.replacingOccurrences(of: ":1", with: ":0"),
                meta.replacingOccurrences(of: id, with: "invalid"),
                meta + "event: delta\ndata: {}\n\n",
                String(repeating: "x", count: 256 * 1024 + 1)] {
        #expect(throws: AgentError.invalidResponse) { try parse(bad) }
    }
    #expect(throws: AgentError.invalidResponse) { try parse(meta, expectedID: trace) }
}

@Test func deviceRequestEvent() throws {
    let request = "event: device_request\ndata: {\"request_id\":\"\(id)\",\"tool\":\"device_activity\"}\n\n"
    let events = try parse(meta + request + chunk + done)
    #expect(events == [.device(ChatStream.DeviceCall(requestID: id, tool: "device_activity")),
                       .text("中文🌱\n"),
                       .done(Receipt(conversationId: id, traceId: trace, revision: 1))])
    // The event requires meta first and a well-formed tool name.
    #expect(throws: AgentError.invalidResponse) { try parse(request + done) }
    for bad in [#"{"request_id":"bad","tool":"device_activity"}"#,
                #"{"request_id":"\#(id)","tool":"Bad Name!"}"#,
                #"{"request_id":"\#(id)"}"#] {
        #expect(throws: AgentError.invalidResponse) {
            try parse(meta + "event: device_request\ndata: \(bad)\n\n")
        }
    }
}

@Test func serverErrorAfterPartialReply() {
    #expect(throws: AgentError.http(429)) {
        try parse(meta + chunk + "event: error\ndata: {\"status\":429,\"trace_id\":\"\(trace)\"}\n\n")
    }
}

@Test func originAndCookiesAreRestricted() throws {
    for host in ["", "https://site.example", "site.example/a", "site.example?x", "user@site.example", "a..b",
                 "site.example:123", "site.example#x", "-site.example", "site.example\n", "another.example/.."] {
        #expect(Endpoint(host: host) == nil)
    }
    let endpoint = try #require(Endpoint(host: "chat.example.org"))
    #expect(endpoint.owns(endpoint.loginURL))
    for url in ["http://chat.example.org", "https://chat.example.org.evil.invalid", "https://chat.example.org:444"] {
        #expect(!endpoint.owns(try #require(URL(string: url))))
    }
    #expect(!Webchat.isToken(String(repeating: "x", count: 42) + "\n"))
    #expect(!Webchat.isID(String(repeating: "x", count: 32)))
}

@Test func chatMatchesGoContract() throws {
    let api = Webchat(endpoint: try #require(Endpoint(host: "chat.example.org")))
    let request = try api.chatRequest(fixture, id: nil, message: "你好")
    #expect(request.url?.absoluteString == "https://chat.example.org/v1/chat")
    #expect(request.httpMethod == "POST")
    #expect(request.value(forHTTPHeaderField: "Origin") == "https://chat.example.org")
    #expect(request.value(forHTTPHeaderField: "X-Webchat-Session") == trace)
    #expect(request.value(forHTTPHeaderField: "Cookie") == "__Host-pa_session=" + token)
    #expect(request.value(forHTTPHeaderField: "Accept") == "text/event-stream")
    #expect(request.value(forHTTPHeaderField: "X-Webchat-Device") == "ios")
    let newBody = try JSONDecoder().decode([String: String].self, from: #require(request.httpBody))
    #expect(newBody == ["message": "你好"])
    let next = try api.chatRequest(fixture, id: id, message: "继续")
    let body = try JSONDecoder().decode([String: String].self, from: #require(next.httpBody))
    #expect(body == ["message": "继续", "conversation_id": id])
}

@Test func limitsUseEncodedBytes() throws {
    let api = Webchat(endpoint: try #require(Endpoint(host: "chat.example.org")))
    _ = try api.chatRequest(fixture, id: nil, message: String(repeating: "a", count: 8192))
    #expect(throws: AgentError.oversized) {
        try api.chatRequest(fixture, id: nil, message: String(repeating: "你", count: 2731))
    }
    #expect(throws: AgentError.oversized) {
        try api.chatRequest(fixture, id: nil, message: String(repeating: "\u{01}", count: 6100))
    }
    #expect(throws: AgentError.http(400)) { try api.chatRequest(fixture, id: nil, message: " \n") }
    #expect(throws: AgentError.invalidResponse) { try api.chatRequest(fixture, id: "../auth", message: "hi") }
}

// Each case uses its own ephemeral session. No test contacts a live account.
private final class FixtureProtocol: URLProtocol, @unchecked Sendable {
    private static let attempts = OSAllocatedUnfairLock(initialState: [String: Int]())

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
    override func stopLoading() {}

    private static func requestData(_ request: URLRequest) -> Data {
        if let body = request.httpBody { return body }
        guard let stream = request.httpBodyStream else { return Data() }
        stream.open()
        defer { stream.close() }
        var body = Data()
        var buffer = [UInt8](repeating: 0, count: 4096)
        while body.count < 32768 {
            let count = stream.read(&buffer, maxLength: buffer.count)
            if count <= 0 { break }
            body.append(contentsOf: buffer.prefix(count))
        }
        return body
    }

    override func startLoading() {
        let url = request.url!
        var code = 200
        var type = "application/json"
        var body = ""
        switch url.path {
        case "/v1/session":
            if let host = url.host, host.hasPrefix("restart-") || host.hasPrefix("revoked-") {
                let first = Self.attempts.withLock { counts in
                    counts[host, default: 0] += 1
                    return counts[host] == 1
                }
                if first { code = host.hasPrefix("restart-") ? 503 : 401 }
            }
            if url.host?.hasPrefix("outage-") == true { code = 502 }
            body = #"{"session_id":"\#(trace)","operator":false}"#
        case "/v1/interest-preview":
            let fields = (try? JSONSerialization.jsonObject(with: Self.requestData(request))) as? [String: Any]
            if request.httpMethod != "POST" || fields?["days"] as? Int != 0 || fields?["include_jobs"] as? Bool != true { code = 400 }
            body = #"{"text":"合成简报","failed":0,"reasons":{}}"#
        case "/v1/scheduled":
            let fields = (try? JSONSerialization.jsonObject(with: Self.requestData(request))) as? [String: Any]
            if fields?["kind"] as? String == "interest_brief" {
                if request.httpMethod != "POST" || fields?["when"] as? String != "@daily 08:00" || fields?["include_jobs"] as? Bool != true { code = 400 }
                body = #"{"id":"\#(trace)","kind":"interest_brief","spec":"0 8 * * *","text":"个人兴趣简报","status":"active","runs":0,"checked_at":100,"problem":false,"conversation_id":"\#(id)"}"#
            } else {
                if request.httpMethod != "POST" || fields?["kind"] as? String != "gmail_brief" ||
                    fields?["accounts"] as? [String] != [id, trace] || fields?["when"] as? String != "0 9,18 * * *" { code = 400 }
                body = #"{"id":"\#(trace)","kind":"gmail_brief","spec":"0 9,18 * * *","text":"Gmail 早晚报","status":"active","runs":0,"conversation_id":"\#(id)"}"#
            }
        case "/v1/scheduled/" + trace:
            let fields = (try? JSONSerialization.jsonObject(with: Self.requestData(request))) as? [String: Any]
            if request.httpMethod != "POST" || fields?["action"] as? String != "reschedule" || fields?["when"] as? String != "@daily 09:30" { code = 400 }
            body = #"{"id":"\#(trace)","kind":"interest_brief","spec":"30 9 * * *","text":"个人兴趣简报","status":"paused","runs":1,"conversation_id":"\#(id)"}"#
        case "/v1/conversations":
            body = #"[{"conversation_id":"\#(id)","title":"计划","revision":3,"updated_at":"2026-08-01T10:00:00Z"}]"#
        case "/v1/conversations/" + id:
            body = url.query == "before=2" ? #"[{"revision":1,"question":"a","answer":"b"}]"# : "[]"
        case "/v1/memories":
            body = #"[{"id":"\#(id)","kind":"preference","content":"先给结论","conversation_id":"\#(id)"}]"#
        case "/v1/memories/" + id:
            if request.httpMethod == "DELETE" { code = 204 }
            else { body = #"{"id":"\#(id)","kind":"episode","content":"等待审批","conversation_id":"\#(id)"}"# }
        case "/v1/knowledge":
            let q = URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems?.first?.value
            body = #"[{"id":"\#(id)","title":"项目备忘","created_at":"2026-08-01T10:00:00Z","text":"\#(q ?? "")"}]"#
        case "/v1/conversations/search":
            body = #"[{"conversation_id":"\#(id)","title":"项目","field":"answer","snippet":"审批","revision":1}]"#
        case "/v1/timeline":
            let params = URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems ?? []
            let item = #"""
                { "kind":"turn","target":"\#(id)","at":1785578400000000,
                "turn":{"revision":2,"question":"准备面试","answer":"先整理你的项目","suggestions":[
                {"kind":"plan","title":"制定计划","reason":"确定顺序"},{"kind":"practice","title":"模拟面试"}]}}
                """#
            if request.httpMethod == "POST" {
                body = "{}"
            } else if url.host == "inline.example.org", Self.attempts.withLock({ $0["inline"] == 1 }) {
                body = #"""
                    {"conversation_id":"\#(id)","revision":3,"items":[\#(item),
                     {"kind":"followup","target":"\#(trace)","at":1785578450000000,"followup":{"title":"工作完成"}},
                     {"kind":"turn","target":"\#(trace)","at":1785578470000000,
                      "turn":{"revision":2,"question":"旧会话","answer":"另一条消息"}},
                     {"kind":"turn","target":"\#(id)","at":1785578600000000,
                      "turn":{"revision":3,"question":"模拟面试","answer":"好的","choice":{"revision":2,"options":[2]}}}],
                     "more":false,"after":"latest"}
                    """#
            } else if url.host == "delivery.example.org" && !params.contains(where: { $0.name == "anchor" }) {
                body = #"""
                    {"conversation_id":"\#(id)","revision":2,"items":[\#(item),
                    {"kind":"followup","target":"\#(trace)","at":1785578600000000,
                     "followup":{"title":"已完成","detail":"测试成果","outcome":"completed","target_kind":"workflow",
                     "target":"\#(id)","options":[{"label":"提炼重点"}]}}],"more":false,"after":"latest"}
                    """#
            } else if params.contains(where: { $0.name == "q" }) {
                body = #"{"hits":[{"conversation_id":"\#(id)","title":"项目","field":"answer","snippet":"审批","revision":1}],"before":"search-cursor"}"#
            } else if params.contains(where: { $0.name == "before" }) {
                body = #"{"conversation_id":"\#(id)","revision":2,"items":[{"kind":"turn","target":"\#(id)","at":1785578300000000,"legacy_time":true,"turn":{"revision":1,"question":"a","answer":"b"}}],"more":false}"#
            } else {
                body = #"{"conversation_id":"\#(id)","revision":2,"items":[\#(item)],"before":"old","after":"new","more":true}"#
            }
        case "/v1/followups":
            body = #"{"gmail":"\#(id)","calendar":"","quiet_start":1320,"quiet_end":480}"#
        case "/v1/push":
            body = #"{"available":true}"#
        case "/v1/feed":
            body = request.httpMethod == "POST" ? "{}" : #"[{"id":"action:\#(id)","kind":"approval","title":"需要确认","target":"\#(id)","at":1785578400,"read":false}]"#
        case "/v1/actions/" + id:
            if request.httpMethod == "POST" {
                code = 409
                body = #"{"error":"conflict","conflicts":["已有会议"]}"#
            } else {
                body = #"{"id":"\#(id)","kind":"calendar_event","status":"pending","summary":"安排会议","source":"\#(id)","created_at":1785578400,"preview":{"account":"owner@example.org","title":"会议"}}"#
            }
        case "/v1/workflows":
            body = #"[{"id":"\#(id)","kind":"inbox_agenda","status":"active","created_at":"2026-08-01T10:00:00Z"}]"#
        case "/v1/workflows/" + id:
            body = #"{"id":"\#(id)","kind":"inbox_agenda","status":"\#(request.httpMethod == "POST" ? "paused" : "active")","created_at":"2026-08-01T10:00:00Z","deadline":"2026-08-08T10:00:00Z","steps":[{"name":"calendar","attempts":1,"running":true,"done":false}],"artifacts":null}"#
        case "/auth/logout": code = 204
        case "/v1/chat":
            type = "text/event-stream; charset=utf-8"
            switch url.host {
            case "inline.example.org":
                Self.attempts.withLock { $0["inline", default: 0] += 1 }
                let data = Self.requestData(request)
                let requestBody = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any]
                let choice = requestBody?["choice"] as? [String: Any]
                if requestBody?["message"] as? String != "模拟面试" || choice?["options"] as? [Int] != [2] { code = 400 }
                let receipt = #"{"conversation_id":"\#(id)","trace_id":"\#(trace)","revision":3,"choice":{"revision":2,"options":[2]},"suggestions":[{"kind":"decision","title":"先问项目"},{"kind":"decision","title":"先问技术"}]}"#
                body = meta + chunk + "event: done\ndata: \(receipt)\n\n"
            case "resume.example.org":
                let number = Self.attempts.withLock { counts in
                    let host = url.host ?? ""
                    counts[host, default: 0] += 1
                    return counts[host]!
                }
                if number > 1 {
                    body = meta + chunk + done.replacingOccurrences(of: ":1", with: ":2")
                } else {
                    body = meta + connectionEvent + chunk + done
                }
            case "denied.example.org": code = 401
            case "offline.example.org", "slow.example.org": body = meta + chunk
            case "progress.example.org": body = meta + progressFrames + chunk + done
            case "waiting.example.org": body = meta + progressFrames + "event: delta\ndata: {\"text\":\"  \"}\n\n"
            case "partial.example.org": body = meta + progressFrames + chunk
            case "progress-error.example.org": body = meta + progressFrames + "event: error\ndata: {\"status\":429}\n\n"
            case "device.example.org":
                body = meta + "event: device_request\ndata: {\"request_id\":\"\(id)\",\"tool\":\"device_activity\"}\n\n" + chunk + done
            case "changed.example.org": body = meta + "event: error\ndata: {\"status\":409}\n\n"
            case "busy.example.org", "choice-busy.example.org":
                body = meta + chunk + "event: error\ndata: {\"status\":429}\n\n"
            case "html.example.org": type = "text/html"
            default: body = meta + chunk + done
            }
        case "/v1/device/tool-result": body = #"{"ok":true}"#
        default: code = 404
        }
        if request.value(forHTTPHeaderField: "Cookie") != "__Host-pa_session=" + token ||
            (url.path != "/v1/session" && request.value(forHTTPHeaderField: "X-Webchat-Session") != trace) {
            code = 401
        }
        let http = HTTPURLResponse(url: url, statusCode: code, httpVersion: nil, headerFields: ["Content-Type": type])!
        client?.urlProtocol(self, didReceive: http, cacheStoragePolicy: .notAllowed)
        for byte in body.utf8 { client?.urlProtocol(self, didLoad: Data([byte])) }
        if !["slow.example.org", "waiting.example.org", "partial.example.org"].contains(url.host) {
            client?.urlProtocolDidFinishLoading(self)
        }
    }
}

private func client(_ name: String = "chat") -> Webchat {
    let config = URLSessionConfiguration.ephemeral
    config.protocolClasses = [FixtureProtocol.self]
    return Webchat(endpoint: Endpoint(host: name + ".example.org")!, configuration: config)
}

@Test func sessionListHistoryAndLogout() async throws {
    let api = client()
    let verified = try await api.authenticate(cookie: token)
    #expect(verified.tag == trace)
    let list = try await api.conversations(verified)
    #expect(list.first?.title == "计划")
    let rows = try await api.history(verified, id: id, before: 2)
    #expect(rows == [Turn(revision: 1, question: "a", answer: "b")])
    try await api.logout(verified)
}

@Test func interruptedVerificationRetriesOnlyTemporaryFailures() async throws {
    let name = UUID().uuidString.lowercased()
    let restored = try await client("restart-" + name).authenticate(cookie: token)
    #expect(restored.tag == trace && restored.cookie == token)
    await #expect(throws: AgentError.http(401)) {
        try await client("revoked-" + name).authenticate(cookie: token)
    }
}

#if !SWIFT_PACKAGE
@Test @MainActor func restorationKeepsKeychainDuringOutageAndClearsRevokedCookie() async throws {
    for scenario in ["outage-", "revoked-"] {
        let api = client(scenario + UUID().uuidString.lowercased())
        let keychain = Keychain(endpoint: api.endpoint)
        defer { try? keychain.clear() }
        try keychain.save(token)
        let account = Account(api: api)
        await account.verify()
        #expect(account.session == nil && !account.busy && account.problem != nil)
        #expect(try keychain.read() == (scenario == "outage-" ? token : nil))
    }
}
#endif

@Test @MainActor func urlSessionStreaming() async throws {
    var answer = ""
    let receipt = try await client().chat(fixture, id: nil, message: "hello") { answer += $0 }
    #expect(answer == "中文🌱\n")
    #expect(receipt.conversationId == id)
}

@Test @MainActor func progressReachesClientBeforeText() async throws {
    var steps: [Int] = []
    var answer = ""
    _ = try await client("progress").chat(fixture, id: id, message: "hello", status: {
        #expect(answer.isEmpty)
        steps.append($0.step)
    }) { answer += $0 }
    #expect(steps == [1, 2, 3])
    #expect(answer == "中文🌱\n")
}

@Test @MainActor func deviceRoundTrip() async throws {
    var calls: [ChatStream.DeviceCall] = []
    var answer = ""
    let receipt = try await client("device").chat(fixture, id: nil, message: "steps",
        device: { call in calls.append(call); return "steps today: 4321" }) { answer += $0 }
    #expect(calls == [ChatStream.DeviceCall(requestID: id, tool: "device_activity")])
    #expect(answer == "中文🌱\n")
    #expect(receipt.conversationId == id)
}

@Test func failureBeforeAndAfterStreamStarts() async {
    for (host, expected) in [("denied", AgentError.http(401)), ("busy", .http(429)),
                             ("html", .invalidResponse), ("offline", .interrupted)] {
        await #expect(throws: expected) {
            try await client(host).chat(fixture, id: nil, message: "hello") { _ in }
        }
    }
}

#if !SWIFT_PACKAGE
@MainActor
private func waitUntil(_ condition: () -> Bool) async throws {
    for _ in 0..<200 {
        if condition() { return }
        try await Task.sleep(for: .milliseconds(10))
    }
    Issue.record("View model failed to reach the expected state")
}

@Test @MainActor func pendingProgressClearsOnStopTextErrorCompletionAndRetry() async throws {
    let waiting = ChatViewModel(api: client("waiting"), session: fixture)
    waiting.draft = "hello"
    waiting.send()
    #expect(waiting.progress?.current == nil)
    try await waitUntil { waiting.partial == "  " }
    #expect(waiting.progress?.current?.label == "正在搜索邮件")
    #expect(waiting.progress?.completed == ["接收请求", "思考"])
    waiting.stop()
    #expect(waiting.progress == nil)
    try await waitUntil { !waiting.busy }
    #expect(waiting.items.isEmpty)

    let partial = ChatViewModel(api: client("partial"), session: fixture)
    partial.draft = "hello"
    partial.send()
    try await waitUntil { !partial.partial.isEmpty }
    #expect(partial.progress == nil && partial.generating)
    partial.stop()
    try await waitUntil { !partial.busy }

    for host in ["progress-error", "progress"] {
        let model = ChatViewModel(api: client(host), session: fixture)
        model.draft = "hello"
        model.send()
        try await waitUntil { !model.busy }
        #expect(model.progress == nil)
        if host == "progress-error" {
            #expect(model.items.isEmpty && model.problem != nil)
            model.send()
            #expect(model.progress?.current == nil && model.progress?.completed == [])
            try await waitUntil { !model.busy }
            #expect(model.progress == nil)
        } else {
            #expect(model.items.first?.turn?.answer == "中文🌱\n")
        }
    }
}

@Test @MainActor func cancellationDoesNotCommitAPartialResponse() async throws {
    let model = ChatViewModel(api: client("slow"), session: fixture)
    model.draft = "hello"
    model.send()
    try await waitUntil { !model.partial.isEmpty }
    #expect(model.items.isEmpty)
    model.stop()
    try await waitUntil { !model.busy }
    #expect(model.items.isEmpty)
    #expect(model.conversationID == nil)
    #expect(model.draft == "hello")
    #expect(model.partial.isEmpty)
}

@Test @MainActor func onlyCommittedTurnsAreVisibleAsHistory() async throws {
    let model = ChatViewModel(api: client(), session: fixture)
    model.draft = "hello"
    model.send()
    model.send()
    try await waitUntil { !model.busy }
    #expect(model.items.map(\.turn) == [.init(revision: 1, question: "hello", answer: "中文🌱\n")])
    #expect(model.conversationID == id)
}

@Test @MainActor func expiredSessionAndChangedRevisionAreDistinct() async throws {
    for host in ["denied", "changed", "busy"] {
        let api = client(host)
        TimelineCache(endpoint: api.endpoint).clear()
        let model = ChatViewModel(api: api, session: fixture)
        model.draft = "hello"
        model.send()
        try await waitUntil { !model.busy }
        #expect(model.expired == (host == "denied"))
        #expect(model.progress == nil)
        #expect(model.needsRefresh == (host == "changed"))
        #expect(model.items.isEmpty)
        #expect(model.problem != nil)
        if host == "changed" {
            model.draft = "next"
            #expect(!model.canSend)
        }
    }
}
#endif

private func proofDigest(_ verifier: String) -> String {
    Data(SHA256.hash(data: Data(verifier.utf8))).base64EncodedString()
        .replacingOccurrences(of: "+", with: "-").replacingOccurrences(of: "/", with: "_")
        .replacingOccurrences(of: "=", with: "")
}

private final class LoginFixture: URLProtocol, @unchecked Sendable {
    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
    override func stopLoading() {}

    private func fields() -> [String: String] {
        var data = request.httpBody ?? Data()
        if data.isEmpty, let stream = request.httpBodyStream {
            stream.open()
            defer { stream.close() }
            var chunk = [UInt8](repeating: 0, count: 512)
            while true {
                let n = stream.read(&chunk, maxLength: chunk.count)
                if n <= 0 { break }
                data.append(contentsOf: chunk.prefix(n))
            }
        }
        return (try? JSONDecoder().decode([String: String].self, from: data)) ?? [:]
    }

    override func startLoading() {
        let url = request.url!
        let host = url.host!
        let origin = "https://" + host
        let body = fields()
        var headers = ["Content-Type": "application/json"]
        var responseURL = url
        var status = 200
        var payload: [String: String] = [:]
        if url.path == "/v1/session", request.httpMethod == "GET",
           request.value(forHTTPHeaderField: "Cookie") == "__Host-pa_session=" + token {
            payload = ["session_id": host.hasPrefix("disagree-") ? id : trace]
        } else if url.path == "/auth/logout", request.httpMethod == "POST",
                  request.value(forHTTPHeaderField: "Origin") == origin,
                  request.value(forHTTPHeaderField: "X-Webchat-Session") == trace,
                  request.value(forHTTPHeaderField: "Cookie") == "__Host-pa_session=" + token {
            status = 204
        } else if request.httpMethod != "POST" || request.value(forHTTPHeaderField: "Origin") != origin ||
            request.value(forHTTPHeaderField: "Content-Type") != "application/json" ||
            request.value(forHTTPHeaderField: "Cookie") != nil || request.value(forHTTPHeaderField: "X-Webchat-Session") != nil {
            status = 403
        } else if url.path == "/v1/auth/start", let provider = body["provider"], let state = body["challenge"], body.count == 2 {
            var base = provider == "apple" ? "https://appleid.apple.com/auth/authorize" : "https://accounts.google.com/o/oauth2/v2/auth"
            var redirect = origin + "/auth/" + provider + "/login/callback"
            var query = "?state=" + state
            switch host {
            case "spoof.example.org": base = "https://accounts.google.com.invalid/o/oauth2/v2/auth"
            case "mismatch.example.org": base = "https://appleid.apple.com/auth/authorize"
            case "path.example.org": base += "/other"
            case "redirect.example.org": redirect = "https://other.example.org/auth/google/login/callback"
            case "repeated.example.org": query += "&state=" + state
            case "wrong.example.org": query = "?state=" + token
            case "disabled.example.org": status = 501
            default: break
            }
            payload = ["url": base + query + "&redirect_uri=" + redirect, "state": state]
        } else if url.path == "/v1/auth/finish", body.count == 3, body["ticket"] == token,
                  let verifier = body["verifier"], body["state"] == proofDigest(verifier) {
            // Test responses mirror Webchat's host-only development-session cookie.
            payload = ["session_id": trace]
            let pair = "__Host-pa_session=" + token
            let cookie = pair + "; Path=/; Max-Age=43200; HttpOnly; Secure; SameSite=Lax"
            headers["Set-Cookie"] = cookie
            switch host {
            case "missing.example.org": headers["Set-Cookie"] = nil
            case "secure.example.org": headers["Set-Cookie"] = pair + "; Path=/; HttpOnly"
            case "httponly.example.org": headers["Set-Cookie"] = pair + "; Path=/; Secure"
            case "scoped.example.org": headers["Set-Cookie"] = pair + "; Path=/v1; Secure; HttpOnly"
            case "domain.example.org": headers["Set-Cookie"] = cookie + "; Domain=" + host
            case "expired.example.org": headers["Set-Cookie"] = pair + "; Path=/; Secure; HttpOnly; Max-Age=-1"
            case "duplicate.example.org": headers["Set-Cookie"] = cookie + ", " + cookie
            case "badcookie.example.org": headers["Set-Cookie"] = cookie.replacingOccurrences(of: token, with: "bad")
            case "badtag.example.org": payload = ["session_id": "invalid"]
            case "cross.example.org": responseURL = URL(string: "https://other.example.org/v1/auth/finish")!
            case "wrongpath.example.org": responseURL = URL(string: origin + "/v1/session")!
            case "redirected.example.org": status = 303
            default: break
            }
        } else {
            status = 400
        }
        let response = HTTPURLResponse(url: responseURL, statusCode: status, httpVersion: nil, headerFields: headers)!
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: try! JSONEncoder().encode(payload))
        client?.urlProtocolDidFinishLoading(self)
    }
}

func loginClient(_ name: String = "chat") -> Webchat {
    let config = URLSessionConfiguration.ephemeral
    config.protocolClasses = [LoginFixture.self]
    return Webchat(endpoint: Endpoint(host: name + ".example.org")!, configuration: config)
}

@Test func appleAndGoogleUseFreshLoginChallengesAndBoundCookies() async throws {
    for provider in [LoginProvider.apple, .google] {
        let challenge = try LoginChallenge()
        #expect(Webchat.isToken(challenge.verifier))
        #expect(Webchat.isToken(challenge.challenge))
        #expect(challenge.challenge == proofDigest(challenge.verifier))
        #expect(try LoginChallenge().verifier != challenge.verifier)
        let api = loginClient()
        let start = try await api.startLogin(provider, challenge: challenge)
        #expect(start.state == challenge.challenge)
        #expect(start.url.host == (provider == .apple ? "appleid.apple.com" : "accounts.google.com"))
        let callback = try #require(URL(string: "personalagent-login://oauth/complete?ticket=\(token)&state=\(start.state)"))
        let ticket = try start.ticket(from: callback)
        let session = try await api.finishLogin(state: start.state, ticket: ticket, challenge: challenge)
        #expect(session.tag == trace)
        #expect(session.cookie == token)
    }
}

@Test func loginRejectsUntrustedAuthorizationURLsAndMissingProviders() async throws {
    let challenge = try LoginChallenge()
    for name in ["spoof", "mismatch", "path", "redirect", "repeated", "wrong"] {
        await #expect(throws: AgentError.invalidResponse) {
            try await loginClient(name).startLogin(.google, challenge: challenge)
        }
    }
    await #expect(throws: AgentError.http(501)) {
        try await loginClient("disabled").startLogin(.apple, challenge: challenge)
    }
}

@Test func loginCallbackRejectsWrongStateExtraFieldsAndInvalidURLs() throws {
    let start = LoginStart(url: URL(string: "https://appleid.apple.com/auth/authorize")!, state: token)
    let base = "personalagent-login://oauth/complete"
    let query = "?state=\(token)&ticket=\(token)"
    let cancel = try #require(URL(string: base + "?state=\(token)&cancelled=1"))
    #expect(throws: CancellationError.self) { try start.ticket(from: cancel) }
    let failed = try #require(URL(string: base + "?state=\(token)&failed=1"))
    #expect(throws: AgentError.unavailable("授权服务暂时无法完成登录，请稍后重试。")) {
        try start.ticket(from: failed)
    }
    for text in [
        base + "?state=wrong&cancelled=1", base + "?state=wrong&ticket=" + token,
        base + "?state=\(token)&state=\(token)", base + query + "&code=secret",
        base + query + "&ticket=" + token, base + query + "#unexpected", base + "?state=\(token)&ticket=bad",
        base + query + "#ticket=" + token, base + query + "&code=secret#", base + "?state=wrong&ticket=\(token)#",
        base + "/other" + query, "personalagent-login://oauth:443/complete" + query,
        "personalagent-login://other/complete" + query, "personalagent-connectors://oauth/complete" + query,
    ] {
        let callback = try #require(URL(string: text))
        #expect(throws: AgentError.invalidResponse) { try start.ticket(from: callback) }
    }
}

@Test func googleCallbackAcceptsEmptyFragmentAfterBrowserRedirect() throws {
    let state = String(repeating: "s", count: 43)
    let start = LoginStart(url: URL(string: "https://accounts.google.com/o/oauth2/v2/auth")!, state: state)
    let base = "personalagent-login://oauth/complete?state=\(state)"
    let callback = try #require(URL(string: base + "&ticket=\(token)#"))
    #expect(try start.ticket(from: callback) == token)
    let cancel = try #require(URL(string: base + "&cancelled=1#"))
    #expect(throws: CancellationError.self) { try start.ticket(from: cancel) }
}

@Test func loginFinishRejectsInvalidCookiesTagsAndRedirects() async throws {
    let c = try LoginChallenge()
    for name in ["missing", "secure", "httponly", "scoped", "domain", "expired", "duplicate",
                 "badcookie", "badtag", "cross", "wrongpath"] {
        await #expect(throws: AgentError.invalidResponse) {
            try await loginClient(name).finishLogin(state: c.challenge, ticket: token, challenge: c)
        }
    }
    await #expect(throws: AgentError.http(303)) {
        try await loginClient("redirected").finishLogin(state: c.challenge, ticket: token, challenge: c)
    }
    await #expect(throws: AgentError.invalidResponse) {
        try await loginClient().finishLogin(state: "bad", ticket: token, challenge: c)
    }
}


@Test func agentFeedPreviewAndWorkflowContract() async throws {
    let api = client()
    let feed = try await api.feed(fixture)
    let item = try #require(feed.first)
    #expect(item.kind == "approval" && item.target == id && !item.read)
    try await api.markFeedRead(fixture, id: item.id)
    let preview = try await api.action(fixture, id: item.target)
    #expect(preview.isPending && preview.preview?.title == "会议")
    do {
        _ = try await api.decideAction(fixture, id: item.target, action: "approve")
        Issue.record("Expected calendar conflict")
    } catch let conflict as ActionConflict {
        #expect(conflict.conflicts == ["已有会议"])
    }
    let runs = try await api.workflows(fixture)
    #expect(runs.first?.id == id)
    let detail = try await api.workflow(fixture, id: id)
    #expect(detail.steps?.first?.running == true)
    let paused = try await api.controlWorkflow(fixture, id: id, action: "pause")
    #expect(paused.run.status == "paused")
}


private let connectionEvent = "event: connection_required\ndata: {\"kind\":\"gmail\",\"mode\":\"read\",\"account\":\"\(id)\",\"reason\":\"expired\",\"resume\":true}\n\n"

@Test func verifiedConnectionEventUsesKnownConnectorAndFollowsMeta() throws {
    let events = try parse(meta + connectionEvent + done)
    #expect(events.first == .connection(.init(kind: "gmail", mode: "read", account: id, reason: "expired", resume: true)))
    for bad in [connectionEvent, meta + connectionEvent + connectionEvent,
                meta + connectionEvent.replacingOccurrences(of: "gmail", with: "unknown"),
                meta + connectionEvent.replacingOccurrences(of: id, with: "invalid")] {
        #expect(throws: AgentError.invalidResponse) { try parse(bad) }
    }
}

@Test func personalMemoryAndLibraryProtocol() async throws {
    let api = client()
    let memory = try #require(try await api.memories(fixture).first)
    #expect(memory.kind == .preference)
    let amended = try await api.saveMemory(fixture, id: memory.id, kind: .episode, content: "等待审批")
    #expect(amended.kind == .episode && amended.conversationId == id)
    try await api.removeMemory(fixture, id: memory.id)
    let files = try await api.knowledge(fixture, query: "计划 & 进展")
    #expect(files.first?.text == "计划 & 进展")
    let hits = try await api.searchConversations(fixture, query: "审批")
    #expect(hits.first?.title == "项目")
}

#if os(iOS)
@Test @MainActor func reconnectResumesOriginalRequestOnlyForTheSameAccount() async throws {
    let model = ChatViewModel(api: client("resume"), session: fixture)
    model.draft = "整理邮件"
    model.send()
    for _ in 0..<200 where model.busy { try await Task.sleep(for: .milliseconds(10)) }
    #expect(model.connectionRequest?.account == id)
    let wrong = GoogleLink(id: trace, kind: .gmail, email: "other@example.org", mode: "read")
    #expect(!model.resumeAfterConnection(wrong))
    #expect(model.items.count == 1)
    let correct = GoogleLink(id: id, kind: .gmail, email: "owner@example.org", mode: "read")
    #expect(model.resumeAfterConnection(correct))
    for _ in 0..<200 where model.busy { try await Task.sleep(for: .milliseconds(10)) }
    #expect(model.items.count == 2)
    #expect(model.items.last?.turn?.question == "整理邮件")
    #expect(model.connectionRequest == nil)
}
#endif


@Test func timelineDecodesSuggestionsAndBuildsChoiceRequest() async throws {
    let api = client("timeline")
    let page = try await api.timeline(fixture)
    #expect(page.more && page.before == "old" && page.revision == 2)
    #expect(page.items.first?.turn?.suggestions?.map(\.title) == ["制定计划", "模拟面试"])
    let earlier = try await api.timeline(fixture, before: try #require(page.before))
    #expect(earlier.items.first?.legacyTime == true)
    #expect(earlier.items.first?.turn?.revision == 1)
    let search = try await api.searchTimeline(fixture, query: "审批 & 计划")
    #expect(search.hits.first?.revision == 1 && search.before == "search-cursor")
    let request = try api.chatRequest(fixture, id: nil, message: "制定计划、模拟面试", timeline: true,
                                      choice: .init(revision: 2, options: [1, 2]))
    let data = try #require(request.httpBody)
    let payload = try #require(JSONSerialization.jsonObject(with: data) as? [String: Any])
    #expect(payload["conversation_id"] == nil && payload["timeline"] as? Bool == true)
    #expect(payload["autonomy"] as? Bool == true)
    let choice = try #require(payload["choice"] as? [String: Any])
    #expect(choice["revision"] as? Int == 2 && choice["options"] as? [Int] == [1, 2])
    try await api.dismissSuggestions(fixture, revision: 2)
}

#if os(iOS)
@Test @MainActor func inlineChoiceSendsOnceAndReopensOnTheCorrectMessage() async throws {
    let api = client("inline")
    let cache = TimelineCache(endpoint: api.endpoint)
    cache.clear()
    defer { cache.clear() }
    let model = ChatViewModel(api: api, session: fixture)
    await model.sync()
    let source = try #require(model.items.first)
    model.draft = "还没写完的草稿"
    let choice = SuggestionChoice(revision: 2, options: [2])
    model.send(choice: choice, selection: "模拟面试")
    model.send(choice: choice, selection: "模拟面试")
    #expect(model.selectedOptions(for: source) == [2])
    #expect(model.question == "模拟面试")
    try await waitUntil { !model.busy }
    #expect(model.draft == "还没写完的草稿")
    #expect(model.items.count == 2 && model.items.last?.turn?.question == "模拟面试")
    #expect(model.items.last?.turn?.suggestions?.map(\.title) == ["先问项目", "先问技术"])
    #expect(model.selectedOptions(for: source) == [2])
    await model.sync()
    let reopened = ChatViewModel(api: api, session: fixture)
    #expect(reopened.items.count == 4)
    #expect(reopened.selectedOptions(for: source) == [2])
    let other = try #require(reopened.items.first { $0.target == trace && $0.kind == "turn" })
    #expect(reopened.selectedOptions(for: other).isEmpty)
}

@Test @MainActor func failedChoiceClearsPendingCheckmarkAndKeepsDraft() async throws {
    // This fixture persists a page. Keep it isolated from the empty-history
    // 429 case across repeated simulator runs.
    let api = client("choice-busy")
    defer { TimelineCache(endpoint: api.endpoint).clear() }
    let model = ChatViewModel(api: api, session: fixture)
    await model.sync()
    let source = try #require(model.items.first)
    model.draft = "接着写"
    model.send(choice: .init(revision: 2, options: [1]), selection: "制定计划")
    #expect(model.selectedOptions(for: source) == [1])
    try await waitUntil { !model.busy }
    #expect(model.problem != nil && model.selectedOptions(for: source).isEmpty)
    #expect(model.progress == nil)
    #expect(model.draft == "接着写")
}

@Test @MainActor func deliverySurvivesReopeningWithoutDuplicatesOrLosingHistoryPosition() async throws {
    let api = client("delivery")
    let cache = TimelineCache(endpoint: api.endpoint)
    defer { cache.clear() }
    let model = ChatViewModel(api: api, session: fixture)
    await model.sync()
    let delivery = try #require(model.items.last)
    #expect(delivery.isWorkDelivery && delivery.followup?.detail == "测试成果")
    #expect(delivery.followup?.targetKind == "workflow" && delivery.followup?.options?.count == 1)
    let reopened = ChatViewModel(api: api, session: fixture)
    #expect(reopened.items.last == delivery)
    await reopened.sync()
    #expect(reopened.items.count == 2)
    await reopened.locate(id)
    await reopened.sync()
    #expect(reopened.pendingDelivery && reopened.items.count == 1)
    await reopened.sync(reset: true)
    #expect(!reopened.pendingDelivery && reopened.items.last == delivery)
}

@Test @MainActor func historyPrependsWithoutReplacingLatestSuggestions() async throws {
    let api = client("timeline-history")
    let cache = TimelineCache(endpoint: api.endpoint)
    defer { cache.clear() }
    let model = ChatViewModel(api: api, session: fixture)
    await model.sync()
    #expect(model.items.count == 1 && model.hasEarlier)
    let latest = try #require(model.items.last)
    await model.earlier()
    #expect(model.items.count == 2 && !model.hasEarlier)
    #expect(model.focusID == latest.id)
    #expect(model.items.last?.turn?.suggestions?.count == 2)
    let cached = ChatViewModel(api: api, session: fixture)
    #expect(cached.items.first?.id == latest.id && cached.needsRefresh)
    let other = CloudSession(cookie: String(repeating: "z", count: 43), tag: trace)
    #expect(ChatViewModel(api: api, session: other).items.isEmpty)
}
#endif


@Test func proactiveSettingsAndChoiceUseBoundSession() async throws {
    let api = client("followups")
    let preferences = try await api.followups(fixture)
    #expect(preferences.gmail == id && preferences.calendar.isEmpty && preferences.quietEnd == 480)
    let push = try await api.pushStatus(fixture)
    #expect(push.available)
    try await api.dismissFollowup(fixture, id: id)
    try await api.removeSessionPushDevices(fixture)
    let request = try api.chatRequest(fixture, id: nil, message: "帮我拟回复", timeline: true, followup: .init(id: id, option: 1))
    let data = try #require(request.httpBody)
    let payload = try #require(JSONSerialization.jsonObject(with: data) as? [String: Any])
    let choice = try #require(payload["followup"] as? [String: Any])
    #expect(choice["id"] as? String == id && choice["option"] as? Int == 1)
}

#if os(iOS)
@Test func pushRoutesOnlyToAnAllowedTimelineLocation() {
    let url = URL(string: "personalagent://conversation/\(id)?revision=7")!
    #expect(PushLocation(deliveryURL: url)?.revision == 7)
    #expect(PushLocation(deliveryURL: URL(string: "personalagent://conversation/\(id)?revision=-1")!) == nil)
    #expect(PushLocation(payload: ["pa_kind": "turn", "pa_target": id, "pa_revision": 2])?.revision == 2)
    #expect(PushLocation(payload: ["pa_kind": "followup", "pa_target": id])?.target == id)
    #expect(PushLocation(payload: ["pa_kind": "turn", "pa_target": id]) == nil)
    #expect(PushLocation(payload: ["pa_kind": "action", "pa_target": id]) == nil)
    #expect(PushLocation(payload: ["pa_kind": "followup", "pa_target": "../other"]) == nil)
}
#endif

@Test func gmailBriefSendsOnlySelectedConnections() async throws {
    let api = client()
    let task = try await api.createGmailBrief(fixture, accounts: [trace, id])
    #expect(task.isActive && task.kind == "gmail_brief" && task.conversationId == id)
    await #expect(throws: AgentError.invalidResponse) {
        try await api.createGmailBrief(fixture, accounts: [])
    }
}

@Test func interestPreviewCreateAndRescheduleContracts() async throws {
    let api = client()
    let preview = try await api.previewInterest(fixture, includeJobs: true)
    #expect(preview.text == "合成简报" && preview.failed == 0)
    let task = try await api.createInterestBrief(fixture, when: "@daily 08:00", includeJobs: true)
    #expect(task.kind == "interest_brief" && task.checkedAt == 100 && task.problem == false)
    let moved = try await api.rescheduleInterest(fixture, id: trace, when: "@daily 09:30")
    #expect(moved.status == "paused" && moved.spec == "30 9 * * *")
}
