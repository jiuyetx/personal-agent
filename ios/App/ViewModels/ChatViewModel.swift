import Foundation
import Observation
import UIKit

@Observable @MainActor
final class ChatViewModel {
    let api: Webchat?
    let session: CloudSession?
    private(set) var items: [TimelineItem] = []
    private(set) var dayHeaders: Set<String> = []
    private(set) var revision = 0
    private(set) var focusID: String?
    private(set) var focusVersion = 0
    private(set) var awayFromLatest = false
    private(set) var pendingDelivery = false
    private(set) var paging = false
    private(set) var timelineProblem: String?
    private(set) var hasLoaded = false
    private var before: String?
    private var after: String?
    private var syncing = false
    private var sendVersion = 0
    private var pendingChoice: SuggestionChoice?
    private var pendingFollowup: FollowupChoice?
    private var selections: [String: Set<Int>] = [:]

    // A choice is stored on the next turn, which may be separated from its
    // source by work notifications. Revisions are unique only within a thread.
    func selectedOptions(for item: TimelineItem) -> Set<Int> {
        if let update = item.followup {
            let index = pendingFollowup?.id == item.target ? pendingFollowup?.option : update.selected
            return index.map { $0 > 0 ? [$0] : [] } ?? []
        }
        if let pendingChoice, item.target == conversationID, item.turn?.revision == pendingChoice.revision {
            return Set(pendingChoice.options ?? [])
        }
        return selections[item.id] ?? []
    }

    private var uncertain: (message: String, revision: Int)?
    var hasEarlier: Bool { before != nil }
    private(set) var conversationID: String?
    private(set) var generating = false
    private(set) var loading = false
    private(set) var question = ""
    private(set) var partial = ""
    private(set) var progress: ChatProgress?
    private(set) var expired = false
    private(set) var needsRefresh = false
    private(set) var healthPreview: String?
    private(set) var connectionRequest: ChatStream.ConnectionRequest?
    struct PendingImageAttachment: Equatable {
        let id = UUID()
        let ocrText: String
        let jpegData: Data?
        let previewImage: UIImage?
        var includeCompressedImage = false

        static func == (lhs: Self, rhs: Self) -> Bool {
            lhs.id == rhs.id &&
            lhs.ocrText == rhs.ocrText &&
            lhs.jpegData == rhs.jpegData &&
            lhs.includeCompressedImage == rhs.includeCompressedImage
        }

        var compressedKB: Int? {
            guard let jpegData else { return nil }
            return max(1, (jpegData.count + 512) / 1024)
        }
    }

    private var interruptedMessage: String?
    private var resumeCount = 0
    private(set) var recognizingImage = false
    var imageAttachment: PendingImageAttachment?
    var draft = ""
    var problem: String?
    var busy: Bool { generating || loading }
    var canSend: Bool {
        !busy && !recognizingImage && !needsRefresh && (
            !draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ||
            !(imageAttachment?.ocrText.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ?? true)
        )
    }

    @ObservationIgnored private var task: Task<Void, Never>?
    @ObservationIgnored private lazy var device = DeviceConnections()
    @ObservationIgnored private var healthDecision: AsyncStream<Bool>.Continuation?

    init(api: Webchat? = nil, session: CloudSession? = nil) {
        self.api = api
        self.session = session
        if let api, let session, let page = TimelineCache(endpoint: api.endpoint).page(for: session) {
            accept(page, replaces: true)
            hasLoaded = true
            needsRefresh = true
        }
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

    func attachImageData(_ data: Data) async {
        guard !recognizingImage else { return }
        recognizingImage = true
        problem = nil
        defer { recognizingImage = false }
        do {
            async let ocrTask = DeviceModel.recognizeText(from: data)
            async let jpegTask = DeviceModel.prepareCompressedJPEG(from: data)
            let ocrText = try await ocrTask.trimmingCharacters(in: .whitespacesAndNewlines)
            let jpegData = await jpegTask
            let previewImage = await Task.detached(priority: .userInitiated) { () -> UIImage? in
                guard let jpegData else { return nil }
                return UIImage(data: jpegData)?.preparingThumbnail(of: CGSize(width: 96, height: 96))
                    ?? UIImage(data: jpegData)
            }.value
            guard !Task.isCancelled else { return }
            imageAttachment = PendingImageAttachment(
                ocrText: ocrText,
                jpegData: jpegData,
                previewImage: previewImage,
                includeCompressedImage: ocrText.isEmpty && jpegData != nil
            )
            if ocrText.isEmpty {
                problem = "未在图片中识别到文字，可补充说明后发送。"
            }
        } catch {
            if !Task.isCancelled {
                problem = (error as? AgentError)?.localizedDescription ?? "图片文字识别失败，请重新选择。"
            }
        }
    }

    func clearImageAttachment() {
        imageAttachment = nil
    }

    func insertImageOCRIntoDraft() {
        guard let text = imageAttachment?.ocrText, !text.isEmpty else { return }
        let trimmed = draft.trimmingCharacters(in: .whitespacesAndNewlines)
        let merged = trimmed.isEmpty ? text : trimmed + "\n" + text
        draft = Self.clipUTF8Bytes(merged, maxBytes: 7800)
        imageAttachment = nil
    }

    private func composedOutboundMessage(trimmedDraft: String, attachment: PendingImageAttachment?) -> String {
        guard let attachment else { return trimmedDraft }
        let ocr = attachment.ocrText.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !ocr.isEmpty else { return trimmedDraft }
        let combined: String
        if trimmedDraft.isEmpty {
            combined = "请帮我分析以下截图内容：\n\n\(ocr)"
        } else {
            combined = "\(trimmedDraft)\n\n【截图文字（端侧 OCR）】\n\(ocr)"
        }
        return Self.clipUTF8Bytes(combined, maxBytes: 7800)
    }

    private static func clipUTF8Bytes(_ text: String, maxBytes: Int) -> String {
        guard text.utf8.count > maxBytes else { return text }
        var bytes = 0
        var end = text.startIndex
        for idx in text.indices {
            let charBytes = String(text[idx]).utf8.count
            if bytes + charBytes > maxBytes { break }
            bytes += charBytes
            end = text.index(after: idx)
        }
        return String(text[..<end])
    }

    func send(resuming: Bool = false, choice: SuggestionChoice? = nil, followup: FollowupChoice? = nil,
              selection: String? = nil) {
        let isChoice = choice != nil || followup != nil
        guard !busy, !needsRefresh, let api, let session, (isChoice && selection != nil || canSend) else { return }
        if !resuming { resumeCount = 0 }
        connectionRequest = nil
        interruptedMessage = nil
        let previousDraft = draft
        let previousAttachment = isChoice ? nil : imageAttachment
        let trimmedDraft = draft.trimmingCharacters(in: .whitespacesAndNewlines)
        let message = selection ?? composedOutboundMessage(trimmedDraft: trimmedDraft, attachment: previousAttachment)
        let baseRevision = revision
        if !isChoice {
            draft = ""
            imageAttachment = nil
        }
        uncertain = nil
        question = message
        pendingChoice = choice
        pendingFollowup = followup
        partial = ""
        progress = ChatProgress()
        problem = nil
        generating = true
        sendVersion += 1
        let device = self.device
        task = Task { [self] in
            defer {
                generating = false
                pendingChoice = nil
                pendingFollowup = nil
                question = ""
                partial = ""
                progress = nil
                task = nil
            }
            do {
                try Task.checkCancellation()
                var healthResult: String?
                var request: ChatStream.ConnectionRequest?
                let receipt = try await api.chat(session, id: nil, message: message, timeline: true, choice: choice, followup: followup,
                    device: { [self] call in
                        if call.tool == "device_activity", let healthResult { return healthResult }
                        let result = await device.deviceTool(call.tool, question: message, approveHealth: approveHealth)
                        if call.tool == "device_activity" { healthResult = result }
                        return result
                    }, connection: { request = $0 }, status: { [weak self] update in
                        guard !Task.isCancelled else { return }
                        self?.progress?.advance(update)
                    }) { [weak self] text in
                    guard let self, !Task.isCancelled else { return }
                    if self.progress != nil && !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                        self.progress = nil
                    }
                    self.partial += text
                }
                try Task.checkCancellation()
                conversationID = receipt.conversationId
                revision = max(revision, receipt.revision)
                if !awayFromLatest {
                    let row = TimelineItem(kind: "turn", target: receipt.conversationId,
                                           at: Int64(Date.now.timeIntervalSince1970 * 1_000_000),
                                           turn: .init(revision: receipt.revision, question: message, answer: partial,
                                                       suggestions: receipt.suggestions, choice: receipt.choice ?? choice))
                    // A sync already holding the committed item may include its suggestions.
                    if !items.contains(where: { $0.id == row.id }) { merge([row]) }
                }
                if let followup, let row = items.firstIndex(where: { $0.kind == "followup" && $0.target == followup.id }) {
                    items[row].followup?.selected = followup.option
                }
                connectionRequest = request
                if request?.resume == true { interruptedMessage = message }
            } catch {
                if !isChoice {
                    draft = previousDraft
                    imageAttachment = previousAttachment
                }
                if Task.isCancelled {
                    needsRefresh = true
                    if !isChoice { uncertain = (message, baseRevision) }
                    problem = "已停止接收。刷新后可核对发送结果。"
                } else if let failure = error as? AgentError {
                    expired = failure == .http(401)
                    needsRefresh = failure == .http(409) || failure == .interrupted ||
                        failure == .http(504) || failure == .invalidResponse
                    if needsRefresh, !isChoice, failure != .http(409) { uncertain = (message, baseRevision) }
                    problem = failure.localizedDescription
                } else {
                    needsRefresh = true
                    if !isChoice { uncertain = (message, baseRevision) }
                    problem = "连接中断。刷新后可核对发送结果。"
                }
            }
        }
    }

    func stop() {
        progress = nil
        task?.cancel()
    }

    func sync(reset: Bool = false) async {
        guard !syncing, !loading, !paging, !generating, let api, let session else { return }
        syncing = true
        if !hasLoaded || reset { loading = true }
        defer { syncing = false; loading = false; hasLoaded = true }
        do {
            let version = sendVersion
            let latest = try await api.timeline(session)
            try Task.checkCancellation()
            guard version == sendVersion else { return }
            let latestIDs = Set(latest.items.map(\.id))
            if let uncertain {
                let currentOutbound = composedOutboundMessage(
                    trimmedDraft: draft.trimmingCharacters(in: .whitespacesAndNewlines),
                    attachment: imageAttachment
                )
                if (draft == uncertain.message || currentOutbound == uncertain.message) &&
                    latest.items.contains(where: { item in
                        item.target == latest.conversationId && item.turn?.revision == uncertain.revision + 1 &&
                            item.turn?.question == uncertain.message
                    }) {
                    draft = ""
                    imageAttachment = nil
                }
                self.uncertain = nil
                problem = nil
            }
            let wasAway = awayFromLatest
            if reset || !wasAway {
                if !reset, let after, !items.isEmpty, !latest.items.contains(where: { $0.id == items.last?.id }) {
                    var cursor = after
                    while true {
                        let next = try await api.timeline(session, after: cursor)
                        try Task.checkCancellation()
                        guard version == sendVersion else { return }
                        merge(next.items)
                        guard next.more, let nextCursor = next.after, nextCursor != cursor else { break }
                        cursor = nextCursor
                    }
                }
                if after != nil && !generating {
                    // Drop remotely deleted rows within the refreshed window.
                    if let first = latest.items.first {
                        updateItems(items.filter { TimelineItem.chronological($0, first) || latestIDs.contains($0.id) })
                    } else {
                        updateItems([])
                    }
                }
                accept(latest, replaces: reset || after == nil)
                awayFromLatest = false
                pendingDelivery = false
                if reset { focus("end") }
            } else {
                conversationID = latest.conversationId
                revision = latest.revision
                let displayed = Set(items.map(\.id))
                if let last = items.last {
                    pendingDelivery = latest.items.contains {
                        $0.isWorkDelivery && !displayed.contains($0.id) && TimelineItem.chronological(last, $0)
                    }
                }
                merge(latest.items.filter { displayed.contains($0.id) })
            }
            TimelineCache(endpoint: api.endpoint).save(latest, session: session)
            needsRefresh = false
            timelineProblem = nil
        } catch {
            if !Task.isCancelled { reportTimeline(error) }
        }
    }

    func earlier() async {
        guard !paging, !loading, !syncing, let before, let api, let session,
              let previousFirst = items.first?.id else { return }
        paging = true
        defer { paging = false }
        do {
            let page = try await api.timeline(session, before: before)
            try Task.checkCancellation()
            merge(page.items)
            self.before = page.more ? page.before : nil
            timelineProblem = nil
            focus(previousFirst)
        } catch {
            if !Task.isCancelled { reportTimeline(error) }
        }
    }

    func newer() async {
        guard awayFromLatest, !paging, !loading, !syncing, let after, let api, let session else { return }
        paging = true
        defer { paging = false }
        do {
            let page = try await api.timeline(session, after: after)
            try Task.checkCancellation()
            merge(page.items)
            if let cursor = page.after { self.after = cursor }
            revision = page.revision
            awayFromLatest = page.more
            if !page.more { pendingDelivery = false }
            timelineProblem = nil
        } catch {
            if !Task.isCancelled { reportTimeline(error) }
        }
    }

    func locate(_ id: String, revision: Int? = nil) async {
        guard let api, let session else { return }
        while loading || syncing || paging {
            do { try await Task.sleep(for: .milliseconds(50)) }
            catch { return }
        }
        guard !Task.isCancelled else { return }
        loading = true
        defer { loading = false; hasLoaded = true }
        do {
            let page = try await api.timeline(session, anchor: id, revision: revision)
            try Task.checkCancellation()
            accept(page, replaces: true)
            awayFromLatest = true
            pendingDelivery = false
            timelineProblem = nil
            if let item = page.items.last(where: { $0.target == id &&
                (page.focusRevision == nil || $0.turn?.revision == page.focusRevision) }) {
                focus(item.id)
            }
        } catch {
            if !Task.isCancelled { reportTimeline(error) }
        }
    }

    func dismiss(_ revision: Int) async {
        guard let api, let session, !busy else { return }
        do {
            try await api.dismissSuggestions(session, revision: revision)
            if let index = items.firstIndex(where: { $0.target == conversationID && $0.turn?.revision == revision }) {
                items[index].turn?.suggestionsDismissed = true
            }
            await sync()
        } catch {
            if !Task.isCancelled {
                if (error as? AgentError) == .http(409) { await sync() }
                reportTimeline(error)
            }
        }
    }

    func dismissFollowup(_ id: String) async {
        guard let api, let session, !busy else { return }
        do {
            try await api.dismissFollowup(session, id: id)
            if let row = items.firstIndex(where: { $0.kind == "followup" && $0.target == id }) {
                items[row].followup?.selected = -1
            }
        } catch {
            await sync()
            if !Task.isCancelled { reportTimeline(error) }
        }
    }

    private func accept(_ page: TimelinePage, replaces: Bool) {
        conversationID = page.conversationId
        revision = page.revision
        if replaces || items.isEmpty {
            updateItems(page.items)
            before = page.more ? page.before : nil
        } else {
            merge(page.items)
        }
        after = page.after
    }

    private func merge(_ new: [TimelineItem]) {
        var byID = Dictionary(uniqueKeysWithValues: items.map { ($0.id, $0) })
        for item in new { byID[item.id] = item }
        updateItems(byID.values.sorted(by: TimelineItem.chronological))
    }

    private func updateItems(_ updated: [TimelineItem]) {
        guard updated != items else { return }
        var selected: [String: Set<Int>] = [:]
        for item in updated {
            guard let turn = item.turn, let choice = turn.choice, let options = choice.options,
                  choice.revision == turn.revision - 1 else { continue }
            selected[TimelineItem.key("turn", item.target, choice.revision)] = Set(options)
        }
        selections = selected
        var headers: Set<String> = []
        if let first = updated.first { headers.insert(first.id) }
        for (previous, item) in zip(updated, updated.dropFirst()) {
            if !Calendar.current.isDate(previous.date, inSameDayAs: item.date) ||
                (item.legacyTime == true && previous.legacyTime != true) {
                headers.insert(item.id)
            }
        }
        dayHeaders = headers
        items = updated
    }

    private func focus(_ id: String) {
        focusID = id
        focusVersion += 1
    }

    private func reportTimeline(_ error: Error) {
        if (error as? AgentError) == .http(401) {
            expired = true
        } else {
            timelineProblem = error.localizedDescription
        }
    }
}
