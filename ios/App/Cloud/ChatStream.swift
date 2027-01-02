import Foundation

struct Receipt: Decodable, Sendable, Equatable {
    let conversationId: String
    let traceId: String
    let revision: Int
    var suggestions: [ChatSuggestion]? = nil
    var choice: SuggestionChoice? = nil
}

/// Parse bytes before decoding UTF-8 so that a packet boundary never splits a character.
struct ChatStream {
    struct Status: Equatable, Decodable, Sendable {
        enum Stage: String, Decodable, Sendable { case received, thinking, tool, answering }
        let stage: Stage
        let label: String
        let step: Int
        var planStep: Int? = nil
        var planTotal: Int? = nil

        var summary: String {
            if stage == .received { return "接收请求" }
            if label == "正在创建定时任务" { return "尝试创建定时任务" }
            return String(label.dropFirst(2))
        }

        // Reject unrecognized text even for a known stage. Nothing supplied
        // by a model, a tool or an old proxy should become progress UI.
        var isValid: Bool {
            guard (1...64).contains(step), (stage == .received) == (step == 1),
                  label.utf8.count <= 96 else { return false }
            if planStep != nil || planTotal != nil {
                guard let ps = planStep, let pt = planTotal,
                      (1...6).contains(pt), (1...pt).contains(ps) else { return false }
            }
            switch stage {
            case .received: return label == "已收到，正在准备处理…"
            case .thinking: return label == "正在思考"
            case .answering: return label == "正在生成回答"
            case .tool:
                return ["正在搜索邮件", "正在读取邮件内容", "正在汇总邮件", "正在查看定时任务",
                        "正在创建定时任务", "正在回忆相关信息", "正在查找历史对话",
                        "正在读取本机信息", "正在处理相关数据",
                        "正在搜索公开网页", "正在阅读网页正文", "正在查询天气预报",
                        "正在查询节假日信息", "正在查看日历空闲", "正在检索可用工具",
                        "正在执行精算"].contains(label)
            }
        }
    }

    struct DeviceCall: Equatable, Sendable {
        let requestID: String
        let tool: String
    }

    struct ConnectionRequest: Decodable, Equatable, Sendable {
        let kind: String
        let mode: String
        let account: String?
        let reason: String
        let resume: Bool
    }

    enum Event: Equatable {
        case status(Status)
        case text(String)
        case device(DeviceCall)
        case connection(ConnectionRequest)
        case done(Receipt)
    }

    private struct Meta: Decodable { let conversationId, traceId: String }
    private struct Delta: Decodable { let text: String }
    private struct DeviceRequest: Decodable { let requestId, tool: String }
    private struct Failure: Decodable { let status: Int }

    private let expectedID: String?
    private var meta: Meta?
    private var line = [UInt8]()
    private var size = 0
    private var event = ""
    private var data = [String]()
    private var previousCR = false
    private var receivedConnection = false
    private var discardStatus = false
    private var lastStep = 0
    private var progressEnded = false

    init(expectedID: String? = nil) { self.expectedID = expectedID }

    mutating func push(_ byte: UInt8) throws -> Event? {
        defer { previousCR = byte == 13 }
        if previousCR && byte == 10 { return nil }
        size += 1
        if event == "status" && size > 1024 { discardStatus = true }
        guard discardStatus || size <= 256 * 1024 else { throw AgentError.invalidResponse }
        guard byte == 10 || byte == 13 else {
            // A discarded frame needs only the distinction between an
            // empty line and a non-empty one, even for very large payloads.
            if !discardStatus || line.isEmpty { line.append(byte) }
            return nil
        }
        if line.isEmpty {
            defer { size = 0; event = ""; discardStatus = false; data.removeAll(keepingCapacity: true) }
            return discardStatus ? nil : try dispatch()
        }
        defer { line.removeAll(keepingCapacity: true) }
        if discardStatus { return nil }
        guard let string = String(bytes: line, encoding: .utf8) else {
            if event == "status" { discardStatus = true; return nil }
            throw AgentError.invalidResponse
        }
        if string.hasPrefix("event:") { event = string.dropFirst(6).trimmingCharacters(in: .whitespaces) }
        if string.hasPrefix("data:") { data.append(String(string.dropFirst(5))) }
        return nil
    }

    private mutating func dispatch() throws -> Event? {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        let body = Data(data.joined(separator: "\n").utf8)
        func decode<T: Decodable>(_ type: T.Type) throws -> T {
            guard let value = try? decoder.decode(type, from: body) else { throw AgentError.invalidResponse }
            return value
        }
        switch event {
        case "meta":
            let header = try decode(Meta.self)
            guard meta == nil, Webchat.isID(header.conversationId), Webchat.isID(header.traceId),
                  expectedID == nil || header.conversationId == expectedID else { throw AgentError.invalidResponse }
            meta = header
        case "status":
            guard meta != nil, !progressEnded, body.count <= 512,
                  let status = try? decoder.decode(Status.self, from: body), status.isValid,
                  status.step > lastStep else { return nil }
            lastStep = status.step
            progressEnded = status.stage == .answering
            return .status(status)
        case "delta":
            guard meta != nil else { throw AgentError.invalidResponse }
            let text = try decode(Delta.self).text
            if !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { progressEnded = true }
            return .text(text)
        case "device_request":
            guard meta != nil else { throw AgentError.invalidResponse }
            let request = try decode(DeviceRequest.self)
            guard Webchat.isID(request.requestId),
                  request.tool.utf8.count <= 64,
                  request.tool.first?.isASCII == true,
                  request.tool.allSatisfy({ $0.isASCII && ($0.isLetter || $0.isNumber || $0 == "_") }) else {
                throw AgentError.invalidResponse
            }
            return .device(DeviceCall(requestID: request.requestId, tool: request.tool))
        case "connection_required":
            guard meta != nil, !receivedConnection else { throw AgentError.invalidResponse }
            let request = try decode(ConnectionRequest.self)
            guard ["gmail", "calendar"].contains(request.kind),
                  ["read", "manage"].contains(request.mode),
                  ["missing", "expired", "upgrade"].contains(request.reason),
                  request.account.map(Webchat.isID) ?? true else { throw AgentError.invalidResponse }
            receivedConnection = true
            return .connection(request)
        case "done":
            let result = try decode(Receipt.self)
            guard result.traceId == meta?.traceId, result.conversationId == meta?.conversationId,
                  result.revision > 0 else { throw AgentError.invalidResponse }
            return .done(result)
        case "error":
            throw AgentError.http(try decode(Failure.self).status)
        default: break // Heartbeats and future extension events carry no chat content.
        }
        return nil
    }
}

/// Transient state for the pending answer only. A new, consecutive status
/// ends the previous step. It does not imply that a tool succeeded.
struct ChatProgress: Equatable, Sendable {
    let started: Date
    private(set) var current: ChatStream.Status?
    private(set) var completed: [String] = []

    init(started: Date = .now) { self.started = started }

    mutating func advance(_ status: ChatStream.Status) {
        if let previous = current, status.step == previous.step + 1 {
            completed.append(previous.summary)
            if completed.count > 3 { completed.removeFirst() }
        }
        current = status
    }

    func seconds(at date: Date) -> Int { max(0, Int(date.timeIntervalSince(started))) }
}
