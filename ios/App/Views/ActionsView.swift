import SwiftUI

struct ActionsView: View {
    @Environment(\.dismiss) private var dismiss
    @Environment(Account.self) private var account
    @State private var actions: [PendingAction]?
    @State private var problem: String?
    let api: Webchat
    let session: CloudSession

    var body: some View {
        NavigationStack {
            List {
                if let problem {
                    Text(problem).foregroundStyle(.secondary)
                    Button("重试") { Task { await reload() } }
                } else if let actions {
                    if actions.isEmpty { Text("暂无外部操作记录").foregroundStyle(.secondary) }
                    ForEach(actions) { action in
                        NavigationLink {
                            ActionReviewContent(api: api, session: session, id: action.id)
                        } label: {
                            VStack(alignment: .leading, spacing: 4) {
                                Text(action.summary)
                                Text(action.statusTitle).font(.caption).foregroundStyle(.secondary)
                            }
                        }
                    }
                } else {
                    ProgressView()
                }
            }
            .navigationTitle("外部操作记录")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { Button("完成") { dismiss() } }
            .task { await reload() }
            .refreshable { await reload() }
        }
    }

    private func reload() async {
        problem = nil
        do { actions = try await api.actions(session) }
        catch AgentError.http(401) {
            if !Task.isCancelled, account.session?.tag == session.tag { account.expire() }
        }
        catch { if !Task.isCancelled { problem = "暂时无法载入记录。" } }
    }
}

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
                    if let error = action.receipt?.error { Text(error).foregroundStyle(.secondary) }
                }
                if let preview = action.preview {
                    Section("操作详情") {
                        LabeledContent("账号", value: preview.account)
                        if let to = preview.to { LabeledContent("收件人", value: to) }
                        if let subject = preview.subject { LabeledContent("主题", value: subject) }
                        if let body = preview.body { Text(body).textSelection(.enabled) }
                        if let title = preview.title { LabeledContent("日程", value: title) }
                        if let start = preview.start { dateRow("开始", start) }
                        if let end = preview.end { dateRow("结束", end) }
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
                        Button(approveTitle(action.kind)) { decide("approve") }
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
        default: "确认修改"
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
