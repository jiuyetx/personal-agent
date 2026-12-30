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

    init(expectedID: String? = nil) { self.expectedID = expectedID }

    mutating func push(_ byte: UInt8) throws -> Event? {
        defer { previousCR = byte == 13 }
        if previousCR && byte == 10 { return nil }
        size += 1
        guard size <= 256 * 1024 else { throw AgentError.invalidResponse }
        guard byte == 10 || byte == 13 else {
            line.append(byte)
            return nil
        }
        if line.isEmpty {
            defer { size = 0; event = ""; data.removeAll(keepingCapacity: true) }
            return try dispatch()
        }
        defer { line.removeAll(keepingCapacity: true) }
        guard let string = String(bytes: line, encoding: .utf8) else { throw AgentError.invalidResponse }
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
        case "delta":
            guard meta != nil else { throw AgentError.invalidResponse }
            return .text(try decode(Delta.self).text)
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
