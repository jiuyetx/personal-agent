import SwiftUI

// Confirm queue for agent-proposed external writes (V1.3). Pending rows can
// be approved or cancelled; a calendar approval refused for overlap shows
// the conflicting events and offers a forced retry.
struct ActionsView: View {
    @Environment(\.dismiss) private var dismiss
    @Environment(Account.self) private var account
    @State private var actions: [PendingAction]?
    @State private var problem: String?
    @State private var busyID: String?
    @State private var conflicts: [String]?
    @State private var conflictID: String?
    let api: Webchat
    let session: CloudSession

    private var pending: [PendingAction] { (actions ?? []).filter(\.isPending) }
    private var decided: [PendingAction] { (actions ?? []).filter { !$0.isPending } }

    var body: some View {
        NavigationStack {
            Group {
                if let problem {
                    ContentUnavailableView {
                        Label("暂时无法载入", systemImage: "wifi.exclamationmark")
                    } description: { Text(problem) } actions: {
                        Button("重试") { Task { await reload() } }
                    }
                } else if let actions {
                    if actions.isEmpty {
                        ContentUnavailableView("没有需要确认的操作", systemImage: "checkmark.shield",
                                               description: Text("Agent 提议发送邮件或新建日程时，会先出现在这里等你确认。"))
                    } else {
                        List {
                            if !pending.isEmpty {
                                Section("待确认（\(pending.count)）") { ForEach(pending) { row($0) } }
                            }
                            if !decided.isEmpty {
                                Section("已处理") { ForEach(decided) { row($0) } }
                            }
                        }
                        .refreshable { await reload() }
                    }
                } else { ProgressView() }
            }
            .navigationTitle("待确认操作")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { Button("完成") { dismiss() } }
            .task { await reload() }
            .alert("与已有日程冲突", isPresented: Binding(get: { conflicts != nil }, set: { if !$0 { conflicts = nil; conflictID = nil } })) {
                Button("仍然创建") {
                    if let id = conflictID { Task { await decide(id, "approve", force: true) } }
                }
                Button("取消", role: .cancel) { conflicts = nil; conflictID = nil }
            } message: {
                Text((conflicts ?? []).joined(separator: "\n"))
            }
        }
    }

    private func row(_ action: PendingAction) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(spacing: 8) {
                Image(systemName: icon(action.kind))
                    .foregroundStyle(action.isPending ? Color.orange : (action.status == "executed" ? Color.agentGreen : Color.secondary))
                    .frame(width: 20)
                Text(kindTitle(action.kind)).font(.caption.weight(.semibold)).foregroundStyle(.secondary)
                Spacer()
                if busyID == action.id { ProgressView() }
            }
            Text(action.summary).font(.body.weight(.medium)).foregroundStyle(.primary)
            HStack(spacing: 8) {
                Text(action.source == "agent" ? "对话提议" : "应用")
                    .font(.caption2.weight(.semibold))
                    .padding(.horizontal, 6).padding(.vertical, 2)
                    .background(.quaternary, in: Capsule())
                Text(Date(timeIntervalSince1970: TimeInterval(action.createdAt)), format: .dateTime.month().day().hour().minute())
                    .font(.caption2).foregroundStyle(.secondary)
                    .environment(\.timeZone, TimeZone(secondsFromGMT: 8 * 3600)!)
                if !action.isPending {
                    Text(statusTitle(action)).font(.caption2.weight(.semibold))
                        .foregroundStyle(action.status == "executed" ? Color.agentGreen : Color.secondary)
                }
            }
            if let receipt = action.receipt, !action.isPending {
                if receipt.ok {
                    Text("已执行" + (receipt.detail.map { " · \($0.prefix(60))" } ?? ""))
                        .font(.caption).foregroundStyle(Color.agentGreen)
                } else if let error = receipt.error {
                    Text(error).font(.caption).foregroundStyle(.secondary)
                }
            }
            if action.isPending {
                HStack(spacing: 10) {
                    Button("批准") { Task { await decide(action.id, "approve") } }
                        .buttonStyle(.borderedProminent).tint(Color.agentGreen)
                    Button("拒绝", role: .destructive) { Task { await decide(action.id, "cancel") } }
                        .buttonStyle(.bordered)
                }
                .font(.subheadline)
                .disabled(busyID != nil)
            }
        }
        .padding(.vertical, 4)
    }

    private func icon(_ kind: String) -> String {
        switch kind {
        case "gmail_send", "gmail_reply": "paperplane.fill"
        case "gmail_modify": "envelope.badge"
        case "calendar_event": "calendar.badge.plus"
        default: "questionmark.circle"
        }
    }

    private func kindTitle(_ kind: String) -> String {
        switch kind {
        case "gmail_send": "发送邮件"
        case "gmail_reply": "回复邮件"
        case "gmail_modify": "修改邮件"
        case "calendar_event": "新建日程"
        default: kind
        }
    }

    private func statusTitle(_ action: PendingAction) -> String {
        switch action.status {
        case "executed": "已执行"
        case "failed": "执行失败"
        case "cancelled": "已拒绝"
        default: action.status
        }
    }

    private func reload() async {
        problem = nil
        do { actions = try await api.actions(session) }
        catch AgentError.http(401) { dismiss(); account.expire() }
        catch { if !Task.isCancelled { problem = error.localizedDescription } }
    }

    private func decide(_ id: String, _ action: String, force: Bool = false) async {
        guard busyID == nil else { return }
        busyID = id
        defer { busyID = nil }
        do {
            _ = try await api.decideAction(session, id: id, action: action, force: force)
            await reload()
        } catch let conflict as ActionConflict {
            conflicts = conflict.conflicts
            conflictID = id
        } catch { problem = error.localizedDescription }
    }
}
