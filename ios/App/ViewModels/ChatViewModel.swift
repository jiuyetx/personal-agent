import Foundation
import Observation

@Observable @MainActor
final class ChatViewModel {
    let api: Webchat?
    let session: CloudSession?
    private(set) var turns: [Turn] = []
    private(set) var conversationID: String?
    private(set) var generating = false
    private(set) var loading = false
    private(set) var question = ""
    private(set) var partial = ""
    private(set) var expired = false
    private(set) var needsRefresh = false
    private(set) var healthPreview: String?
    private(set) var connectionRequest: ChatStream.ConnectionRequest?
    private var interruptedMessage: String?
    private var resumeCount = 0
    @ObservationIgnored private var historyCache: [(id: String, turns: [Turn])] = []
    var draft = ""
    var problem: String?
    var busy: Bool { generating || loading }
    var canSend: Bool { !busy && !needsRefresh && !draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty }

    @ObservationIgnored private var task: Task<Void, Never>?
    @ObservationIgnored private lazy var device = DeviceConnections()
    @ObservationIgnored private var healthDecision: AsyncStream<Bool>.Continuation?

    init(api: Webchat? = nil, session: CloudSession? = nil) {
        self.api = api
        self.session = session
    }

    func approveHealth(_ preview: String) async -> Bool {
        guard !Task.isCancelled, healthDecision == nil else { return false }
        let (decisions, responder) = AsyncStream<Bool>.makeStream()
        healthDecision = responder
        healthPreview = preview
        // Leave enough time to send a decline before Webchat's 30s timeout.
        let timeout = Task {
            try? await Task.sleep(for: .seconds(23))
            responder.finish()
        }
        defer {
            timeout.cancel()
            responder.finish()
            healthDecision = nil
            healthPreview = nil
        }
        for await decision in decisions { return decision && !Task.isCancelled }
        return false
    }

    func respondToHealthRequest(allow: Bool) {
        healthDecision?.yield(allow)
        healthDecision?.finish()
    }

    func resumeAfterConnection(_ link: GoogleLink) -> Bool {
        guard let request = connectionRequest, request.kind == link.kind.rawValue else { return false }
        if let account = request.account, account != link.id { return false }
        guard request.mode == link.mode else { return false }
        connectionRequest = nil
        if request.resume, !busy, draft.isEmpty, resumeCount < 2, let interruptedMessage {
            draft = interruptedMessage
            self.interruptedMessage = nil
            resumeCount += 1
            send(resuming: true)
        } else {
            interruptedMessage = nil
        }
        return true
    }

    func send(resuming: Bool = false) {
        guard canSend, let api, let session else { return }
        if !resuming { resumeCount = 0 }
        connectionRequest = nil
        interruptedMessage = nil
        let message = draft.trimmingCharacters(in: .whitespacesAndNewlines)
        draft = ""
        question = message
        partial = ""
        problem = nil
        generating = true
        let device = self.device
        task = Task { [self] in
            defer {
                generating = false
                question = ""
                partial = ""
                task = nil
            }
            do {
                try Task.checkCancellation()
                var healthResult: String?
                var request: ChatStream.ConnectionRequest?
                let receipt = try await api.chat(session, id: conversationID, message: message,
                    device: { [self] call in
                        if call.tool == "device_activity", let healthResult { return healthResult }
                        let result = await device.deviceTool(call.tool, question: message, approveHealth: approveHealth)
                        if call.tool == "device_activity" { healthResult = result }
                        return result
                    }, connection: { request = $0 }) { [weak self] text in
                    self?.partial += text
                }
                try Task.checkCancellation()
                conversationID = receipt.conversationId
                let revision = receipt.revision
                guard revision == (turns.last?.revision ?? 0) + 1 else {
                    needsRefresh = true
                    problem = "云端已保存回复，其他设备也更新了对话。请从历史记录重新打开。"
                    return
                }
                turns.append(Turn(revision: revision, question: message, answer: partial))
                cache(receipt.conversationId)
                connectionRequest = request
                if request?.resume == true { interruptedMessage = message }
            } catch {
                draft = message
                if Task.isCancelled {
                    problem = "已停止接收。再次发送前，请先查看云端历史。"
                } else if let failure = error as? AgentError {
                    expired = failure == .http(401)
                    needsRefresh = failure == .http(409)
                    problem = failure.localizedDescription
                } else {
                    problem = AgentError.interrupted.localizedDescription
                }
            }
        }
    }

    func stop() { task?.cancel() }

    func clear() {
        guard !busy else { return }
        turns = []
        connectionRequest = nil
        interruptedMessage = nil
        conversationID = nil
        draft = ""
        problem = nil
        needsRefresh = false
    }

    func open(_ id: String, earlier: Bool = false) async {
        guard !busy, let api, let session else { return }
        loading = true
        problem = nil
        defer { loading = false }
        do {
            let before = earlier ? turns.first?.revision : nil
            let rows = try await api.history(session, id: id, before: before)
            try Task.checkCancellation()
            if earlier {
                turns.insert(contentsOf: rows, at: 0)
            } else {
                if conversationID != id {
                    draft = ""
                    connectionRequest = nil
                    interruptedMessage = nil
                }
                conversationID = id
                turns = rows
                needsRefresh = false
            }
            cache(id)
        } catch {
            if !Task.isCancelled {
                expired = (error as? AgentError) == .http(401)
                if !earlier, Self.allowsCachedHistory(error), let cached = historyCache.first(where: { $0.id == id }) {
                    if conversationID != id {
                        draft = ""
                        connectionRequest = nil
                        interruptedMessage = nil
                    }
                    conversationID = id
                    turns = cached.turns
                    needsRefresh = true
                    problem = "暂时无法联网。正在显示本次登录中已读取的历史，请刷新后再发送。"
                } else {
                    problem = error.localizedDescription
                }
            }
        }
    }

    private func cache(_ id: String) {
        historyCache.removeAll { $0.id == id }
        historyCache.insert((id, Array(turns.suffix(20))), at: 0)
        if historyCache.count > 8 { historyCache.removeLast() }
    }

    private static func allowsCachedHistory(_ error: Error) -> Bool {
        if error is URLError { return true }
        if case .http(let status) = error as? AgentError { return (500...599).contains(status) }
        return false
    }
}
