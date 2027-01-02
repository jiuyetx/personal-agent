import EventKit
import SwiftUI

struct ActionReviewView: View {
    @Environment(\.dismiss) private var dismiss
    let api: Webchat
    let session: CloudSession
    let id: String

    var body: some View {
        NavigationStack {
            ActionReviewContent(api: api, session: session, id: id)
                .toolbar { Button("完成") { dismiss() } }
        }
    }
}

private struct ActionReviewContent: View {
    @Environment(Account.self) private var account
    @State private var action: PendingAction?
    @State private var problem: String?
    @State private var busy = false
    @State private var conflicts: [String]?
    let api: Webchat
    let session: CloudSession
    let id: String

    var body: some View {
        List {
            if let problem {
                Text(problem).foregroundStyle(.secondary)
                Button("刷新状态") { Task { await load() } }.disabled(busy)
            }
            if let action {
                Section {
                    Text(action.summary).font(.headline)
                    LabeledContent("状态", value: action.statusTitle)
                    if action.tainted == true {
                        Label("风险提示：此操作提案来自包含外部网页或邮件的上下文，请仔细核对参数后再批准。", systemImage: "exclamationmark.triangle.fill")
                            .font(.footnote)
                            .foregroundStyle(.orange)
                    }
                    if let error = action.receipt?.error { Text(error).foregroundStyle(.secondary) }
                }
                if let preview = action.preview {
                    Section("操作详情") {
                        if let acct = preview.account, !acct.isEmpty { LabeledContent("账号", value: acct) }
                        if let to = preview.to { LabeledContent("收件人", value: to) }
                        if let subject = preview.subject { LabeledContent("主题", value: subject) }
                        if let body = preview.body { Text(body).textSelection(.enabled) }
                        if let eventId = preview.eventId { LabeledContent("日程编号", value: eventId) }
                        if let title = preview.title {
                            LabeledContent(action.kind == "ios_reminder_create" ? "提醒" : "日程", value: title)
                        }
                        if let start = preview.start { dateRow("开始", start) }
                        if let end = preview.end { dateRow("结束", end) }
                        if let list = preview.reminderList { LabeledContent("提醒列表", value: list) }
                        if let dueAt = preview.dueAt { dateRow("截止时间", dueAt) }
                        if let notes = preview.notes { LabeledContent("备注", value: notes) }
                        if let change = preview.mailAction { LabeledContent("邮件操作", value: mailActionTitle(change)) }
                        if let message = preview.messageId { LabeledContent("邮件编号", value: message) }
                    }
                }
                if action.isPending {
                    Section {
                        if action.preview == nil {
                            Text("暂时无法预览。请检查连接的账号是否仍有管理权限。")
                                .foregroundStyle(.secondary)
                        }
                        Button(approveTitle(action.kind)) {
                            if action.kind == "ios_reminder_create" {
                                approveLocalReminder(action)
                            } else {
                                decide("approve")
                            }
                        }
                        .disabled(action.preview == nil || problem != nil)
                        .accessibilityIdentifier("approveAction")
                        Button("拒绝", role: .destructive) { decide("cancel") }
                    }.disabled(busy)
                }
            } else if problem == nil {
                ProgressView()
            }
        }
        .navigationTitle("操作详情")
        .navigationBarTitleDisplayMode(.inline)
        .task { await load() }
        .refreshable { await load() }
        .alert("与已有日程冲突", isPresented: Binding(get: { conflicts != nil }, set: { if !$0 { conflicts = nil } })) {
            Button("仍然创建", role: .destructive) { decide("approve", force: true) }
            Button("返回", role: .cancel) {}
        } message: {
            Text((conflicts ?? []).joined(separator: "\n"))
        }
    }

    @ViewBuilder
    private func dateRow(_ title: String, _ value: String) -> some View {
        if let date = try? Date(value, strategy: .iso8601) {
            LabeledContent(title) { Text(date, format: .dateTime.month().day().hour().minute()) }
        } else {
            LabeledContent(title, value: value)
        }
    }

    private func approveTitle(_ kind: String) -> String {
        switch kind {
        case "gmail_send", "gmail_reply": "确认发送"
        case "calendar_event": "确认创建"
        case "calendar_update": "确认改期"
        case "calendar_cancel": "确认取消日程"
        case "ios_reminder_create": "确认写入提醒事项"
        default: "确认修改"
        }
    }

    private func approveLocalReminder(_ item: PendingAction) {
        guard !busy, item.isPending, let preview = item.preview, let title = preview.title, !title.isEmpty else { return }
        busy = true
        Task {
            defer { busy = false }
            let store = EKEventStore()
            do {
                // 1) Pre-check EventKit permission before claiming on server.
                let granted = try await store.requestFullAccessToReminders()
                guard granted else {
                    problem = "未授予「提醒事项」权限，请在系统设置中开启后重试。"
                    return
                }
                // 2) Claim on server first; 409 aborts before touching EventKit.
                let claimed = try await api.decideAction(session, id: id, action: "claim_client", force: false)
                guard let claimToken = claimed.receipt?.clientClaimToken, !claimToken.isEmpty else {
                    throw AgentError.invalidResponse
                }
                // 3) Idempotent EventKit write tagged with [pa-action:<id>].
                let marker = "[pa-action:\(item.id)]"
                let predicate = store.predicateForIncompleteReminders(withDueDateStarting: nil, ending: nil, calendars: nil)
                let existingID: String? = await withCheckedContinuation { cont in
                    store.fetchReminders(matching: predicate) { items in
                        let match = (items ?? []).first { ($0.notes ?? "").contains(marker) }
                        cont.resume(returning: match?.calendarItemIdentifier)
                    }
                }
                let reminderID: String
                do {
                    if let existingID {
                        reminderID = existingID
                    } else {
                        let reminder = EKReminder(eventStore: store)
                        reminder.title = title
                        if let listName = preview.reminderList, !listName.isEmpty,
                           let targetCal = store.calendars(for: .reminder).first(where: { $0.title == listName }) {
                            reminder.calendar = targetCal
                        } else {
                            reminder.calendar = store.defaultCalendarForNewReminders()
                        }
                        if let dueAt = preview.dueAt, let dueDate = try? Date(dueAt, strategy: .iso8601) {
                            reminder.dueDateComponents = Calendar.current.dateComponents([.year, .month, .day, .hour, .minute], from: dueDate)
                        }
                        if let userNotes = preview.notes, !userNotes.isEmpty {
                            reminder.notes = "\(userNotes)\n\(marker)"
                        } else {
                            reminder.notes = marker
                        }
                        try store.save(reminder, commit: true)
                        reminderID = reminder.calendarItemIdentifier
                    }
                } catch {
                    action = try await api.completeClientAction(session, id: id, claimToken: claimToken, ok: false, error: "写入系统提醒失败")
                    problem = nil
                    return
                }
                // 4) Converge server state to executed with claim_token.
                action = try await api.completeClientAction(session, id: id, claimToken: claimToken, ok: true, detail: reminderID)
                problem = nil
            } catch {
                handle(error)
            }
        }
    }

    private func mailActionTitle(_ action: String) -> String {
        switch action {
        case "archive": "归档"
        case "read": "标为已读"
        case "unread": "标为未读"
        case "star": "标星"
        case "unstar": "取消标星"
        default: action
        }
    }

    private func load() async {
        guard !busy else { return }
        do {
            let result = try await api.action(session, id: id)
            guard !Task.isCancelled, !busy else { return }
            action = result
            problem = nil
        } catch { handle(error) }
    }

    private func decide(_ operation: String, force: Bool = false) {
        guard !busy, action?.isPending == true else { return }
        busy = true
        Task {
            defer { busy = false }
            do {
                action = try await api.decideAction(session, id: id, action: operation, force: force)
                problem = nil
            } catch let conflict as ActionConflict {
                conflicts = conflict.conflicts
            } catch { handle(error) }
        }
    }

    private func handle(_ error: Error) {
        if (error as? AgentError) == .http(401), account.session?.tag == session.tag { account.expire() }
        else if !Task.isCancelled { problem = "暂时无法确认状态。请刷新后查看。" }
    }
}

private extension PendingAction {
    var statusTitle: String {
        switch status {
        case "pending": "待确认"
        case "executing": "正在执行"
        case "executed": "已执行"
        case "failed": "执行失败"
        case "uncertain": "结果待核对"
        case "cancelled": "已拒绝"
        default: status
        }
    }
}
