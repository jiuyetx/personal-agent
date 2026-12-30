import SwiftUI

// Task center for server-side scheduled work. Rows come from
// GET /v1/scheduled; deliveries land in each task's conversation.
struct TasksView: View {
    @Environment(\.dismiss) private var dismiss
    @Environment(Account.self) private var account
    @State private var tasks: [ScheduledTask]?
    @State private var problem: String?
    @State private var creating = false
    @State private var busyID: String?
    let api: Webchat
    let session: CloudSession
    let select: (String) -> Void
    var focusID: String? = nil

    private var active: [ScheduledTask] { (tasks ?? []).filter(\.isActive) }
    private var rest: [ScheduledTask] { (tasks ?? []).filter { !$0.isActive } }

    var body: some View {
        NavigationStack {
            Group {
                if let problem {
                    ContentUnavailableView {
                        Label("暂时无法载入", systemImage: "wifi.exclamationmark")
                    } description: { Text(problem) } actions: {
                        Button("重试") { Task { await reload() } }
                    }
                } else if let tasks {
                    if tasks.isEmpty {
                        EmptyState(image: "IlluSchedule", title: "还没有定时任务",
                                   message: "在对话里说「每天早上八点提醒我…」或点右上角新建。")
                    } else {
                        List {
                            if !active.isEmpty {
                                Section("进行中") { ForEach(active) { row($0) } }
                            }
                            if !rest.isEmpty {
                                Section("历史") { ForEach(rest) { row($0) } }
                            }
                        }
                        .refreshable { await reload() }
                    }
                } else { ProgressView() }
            }
            .navigationTitle("定时任务")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button("完成") { dismiss() } }
                ToolbarItem(placement: .primaryAction) {
                    if focusID == nil { Button("新建", systemImage: "plus") { creating = true } }
                }
            }
            .task { await reload() }
            .sheet(isPresented: $creating) {
                ScheduleEditor(api: api, session: session) { Task { await reload() } }
            }
        }
    }

    private func row(_ task: ScheduledTask) -> some View {
        Button {
            dismiss()
            select(task.conversationId)
        } label: {
            HStack(alignment: .top, spacing: 12) {
                Image(systemName: task.kind == "gmail_brief" ? "envelope.fill" : (task.kind == "prompt" ? "sparkles" : "bell.fill"))
                    .foregroundStyle(task.isActive ? Color.agentGreen : Color.secondary)
                    .frame(width: 22)
                VStack(alignment: .leading, spacing: 5) {
                    Text(task.text).font(.body.weight(.medium)).foregroundStyle(.primary).lineLimit(3)
                    HStack(spacing: 8) {
                        Text(statusTitle(task.status)).font(.caption.weight(.semibold))
                            .foregroundStyle(task.isActive ? Color.agentGreen : Color.secondary)
                        if let next = task.nextRunAt, task.isActive {
                            Text("下次 \(Date(timeIntervalSince1970: TimeInterval(next)), format: .dateTime.month().day().hour().minute())")
                                .font(.caption).foregroundStyle(.secondary)
                                .environment(\.timeZone, TimeZone(secondsFromGMT: 8 * 3600)!)
                        }
                        Text("已执行 \(task.runs) 次").font(.caption).foregroundStyle(.secondary)
                    }
                    Text(task.spec == "0 9,18 * * *" ? "每天 09:00、18:00 · 北京时间" : task.spec).font(.caption2).foregroundStyle(.secondary)
                }
                Spacer(minLength: 0)
                if busyID == task.id { ProgressView() }
            }
            .padding(.vertical, 4)
        }
        .buttonStyle(.plain)
        .swipeActions(edge: .trailing, allowsFullSwipe: false) {
            if task.isActive {
                Button("取消", role: .destructive) { Task { await update(task, "cancel") } }
                Button("暂停") { Task { await update(task, "pause") } }
                    .tint(.orange)
            } else if task.status == "paused" {
                Button("恢复") { Task { await update(task, "resume") } }
                    .tint(Color.agentGreen)
                Button("取消", role: .destructive) { Task { await update(task, "cancel") } }
            }
        }
    }

    private func statusTitle(_ status: String) -> String {
        switch status {
        case "active": "进行中"
        case "paused": "已暂停"
        case "done": "已完成"
        case "cancelled": "已取消"
        case "failed": "失败"
        default: status
        }
    }

    private func reload() async {
        problem = nil
        do { let rows = try await api.scheduled(session)
            tasks = rows.filter { focusID == nil || $0.id == focusID } }
        catch AgentError.http(401) { dismiss(); account.expire() }
        catch { if !Task.isCancelled { problem = error.localizedDescription } }
    }

    private func update(_ task: ScheduledTask, _ action: String) async {
        guard busyID == nil else { return }
        busyID = task.id
        defer { busyID = nil }
        do {
            _ = try await api.updateSchedule(session, id: task.id, action: action)
            await reload()
        } catch { problem = error.localizedDescription }
    }
}

private struct ScheduleEditor: View {
    let api: Webchat
    let session: CloudSession
    let saved: () -> Void
    @Environment(\.dismiss) private var dismiss
    @Environment(Account.self) private var account
    @State private var google = GoogleConnections()
    @State private var selected = Set<String>()
    @State private var kind = "reminder"
    private var isBrief: Bool { kind == "gmail_brief" }
    private var inboxes: [GoogleLink] { google.accounts.filter { $0.kind == .gmail } }
    private var canSave: Bool {
        isBrief ? !selected.isEmpty : !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }
    @State private var frequency = "once"
    @State private var time = Date.now.addingTimeInterval(3600)
    private let beijing = TimeZone(secondsFromGMT: 8 * 3600)!

    private var expression: String {
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.timeZone = beijing
        formatter.dateFormat = frequency == "once" ? "yyyy-MM-dd HH:mm" : "HH:mm"
        return frequency + " " + formatter.string(from: time)
    }
    @State private var text = ""
    @State private var busy = false
    @State private var problem: String?

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    Picker("类型", selection: $kind) {
                        Text("提醒（原样发送）").tag("reminder")
                        Text("执行（AI 处理后回复）").tag("prompt")
                        Text("Gmail 早晚报").tag("gmail_brief")
                    }
                    if isBrief {
                        LabeledContent("每天", value: "09:00、18:00 北京时间")
                    } else {
                        Picker("重复", selection: $frequency) {
                            Text("仅一次").tag("once")
                            Text("每天").tag("@daily")
                            Text("工作日").tag("@weekdays")
                        }
                        if frequency == "once" {
                            DatePicker("执行时间", selection: $time, in: Date.now...)
                                .environment(\.timeZone, beijing)
                        } else {
                            DatePicker("执行时间", selection: $time, displayedComponents: .hourAndMinute)
                                .environment(\.timeZone, beijing)
                        }
                        TextField(kind == "prompt" ? "要执行的指令" : "提醒内容", text: $text, axis: .vertical)
                            .lineLimit(3...6)
                    }
                } footer: {
                    if isBrief {
                        Text("服务器会在后台读取所选收件箱。新增和更新的邮件会合并为一条纯文字摘要，分类只显示在对话中。")
                    } else {
                        Text("执行时间按北京时间显示。也可以在对话中委托更复杂的周期任务。")
                    }
                }
                if isBrief {
                    Section("选择 Gmail 邮箱") {
                        if google.loading {
                            ProgressView()
                        } else if let issue = google.problem {
                            Text(issue)
                            Button("重试") { Task { await google.refresh(account) } }
                        } else if inboxes.isEmpty {
                            Text("请先在连接器中添加 Gmail 账号。")
                        } else {
                            ForEach(inboxes) { link in
                                Toggle(link.email, isOn: Binding(
                                    get: { selected.contains(link.id) },
                                    set: { if $0 { selected.insert(link.id) } else { selected.remove(link.id) } }
                                ))
                            }
                        }
                    }
                    .task { await google.refresh(account) }
                }
                if let problem { Text(problem).foregroundStyle(.secondary) }
            }
            .navigationTitle("新建定时任务")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button("取消") { dismiss() }.disabled(busy) }
                ToolbarItem(placement: .confirmationAction) {
                    Button("创建") { Task { await create() } }
                        .disabled(busy || !canSave)
                }
            }
            .interactiveDismissDisabled(busy)
        }
    }

    private func create() async {
        busy = true
        problem = nil
        defer { busy = false }
        do {
            if isBrief {
                _ = try await api.createGmailBrief(session, accounts: selected)
            } else {
                _ = try await api.createSchedule(session, kind: kind, when: expression,
                                                 text: text.trimmingCharacters(in: .whitespacesAndNewlines))
            }
            saved()
            dismiss()
        } catch AgentError.http(409) where isBrief {
            problem = "已有一份早晚报。请先恢复或取消原任务，再更换邮箱。"
        } catch { problem = error.localizedDescription }
    }
}
