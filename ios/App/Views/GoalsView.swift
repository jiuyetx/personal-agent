import SwiftUI

// Long-term goals (V1.4). Goals are decomposed into steps by the server;
// each active goal gets a weekly review prompt in its own conversation.
struct GoalsView: View {
    @Environment(\.dismiss) private var dismiss
    @Environment(Account.self) private var account
    @State private var goals: [Goal]?
    @State private var problem: String?
    @State private var creating = false
    @State private var detail: Goal?
    @State private var busyID: String?
    let api: Webchat
    let session: CloudSession

    private var open: [Goal] { (goals ?? []).filter { $0.status == "active" || $0.status == "paused" } }
    private var rest: [Goal] { (goals ?? []).filter { !["active", "paused"].contains($0.status) } }

    var body: some View {
        NavigationStack {
            Group {
                if let problem {
                    ContentUnavailableView {
                        Label("暂时无法载入", systemImage: "wifi.exclamationmark")
                    } description: { Text(problem) } actions: {
                        Button("重试") { Task { await reload() } }
                    }
                } else if let goals {
                    if goals.isEmpty {
                        ContentUnavailableView("还没有长期目标", systemImage: "target",
                                               description: Text("新建一个目标后，Agent 会拆解步骤，并每周日晚上复盘进展。"))
                    } else {
                        List {
                            if !open.isEmpty {
                                Section("进行中") { ForEach(open) { row($0) } }
                            }
                            if !rest.isEmpty {
                                Section("已结束") { ForEach(rest) { row($0) } }
                            }
                        }
                        .refreshable { await reload() }
                    }
                } else { ProgressView() }
            }
            .navigationTitle("长期目标")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button("完成") { dismiss() } }
                ToolbarItem(placement: .primaryAction) {
                    Button("新建", systemImage: "plus") { creating = true }
                }
            }
            .task { await reload() }
            .sheet(isPresented: $creating) {
                GoalEditor(api: api, session: session) { Task { await reload() } }
            }
            .sheet(item: $detail) { goal in
                GoalDetail(api: api, session: session, goal: goal) {
                    Task { await reload() }
                }
            }
        }
    }

    private func row(_ goal: Goal) -> some View {
        Button { detail = goal } label: {
            VStack(alignment: .leading, spacing: 6) {
                HStack {
                    Text(goal.title).font(.body.weight(.medium)).foregroundStyle(.primary).lineLimit(2)
                    Spacer()
                    statusBadge(goal)
                }
                let steps = goal.steps ?? []
                let pending = steps.filter { $0.status == "pending" }.count
                let done = steps.filter { $0.status == "done" }.count
                HStack(spacing: 8) {
                    if !steps.isEmpty {
                        Text("\(done)/\(steps.count) 步完成").font(.caption).foregroundStyle(.secondary)
                        if let next = steps.first(where: { $0.status == "pending" && $0.due != nil })?.due {
                            Text("下步 \(next)").font(.caption).foregroundStyle(.secondary)
                        }
                    } else {
                        Text("未拆解步骤，可让 Agent 在对话里规划").font(.caption).foregroundStyle(.secondary)
                    }
                    if pending == 0 && !steps.isEmpty {
                        Text("全部完成").font(.caption.weight(.semibold)).foregroundStyle(Color.agentGreen)
                    }
                    if let target = goal.targetDate {
                        Text("目标 \(target)").font(.caption).foregroundStyle(.secondary)
                    }
                    if busyID == goal.id { ProgressView() }
                }
                if let note = goal.note, !note.isEmpty {
                    Text(note).font(.caption).foregroundStyle(.secondary).lineLimit(2)
                }
            }
            .padding(.vertical, 4)
        }
        .buttonStyle(.plain)
        .swipeActions(edge: .trailing, allowsFullSwipe: false) {
            switch goal.status {
            case "active":
                Button("暂停") { Task { await update(goal, ["action": "pause"]) } }.tint(.orange)
                Button("完成", role: .destructive) { Task { await update(goal, ["action": "done"]) } }
            case "paused":
                Button("恢复") { Task { await update(goal, ["action": "resume"]) } }.tint(Color.agentGreen)
                Button("完成", role: .destructive) { Task { await update(goal, ["action": "done"]) } }
            default:
                Button("重开") { Task { await update(goal, ["action": "reopen"]) } }.tint(Color.agentGreen)
            }
        }
    }

    private func statusBadge(_ goal: Goal) -> some View {
        Text(statusTitle(goal.status))
            .font(.caption2.weight(.semibold))
            .padding(.horizontal, 6).padding(.vertical, 2)
            .background(goal.status == "active" ? Color.agentGreen.opacity(0.15) : Color.secondary.opacity(0.12), in: Capsule())
            .foregroundStyle(goal.status == "active" ? Color.agentGreen : Color.secondary)
    }

    private func statusTitle(_ status: String) -> String {
        switch status {
        case "active": "进行中"
        case "paused": "已暂停"
        case "done": "已完成"
        case "archived": "已归档"
        default: status
        }
    }

    private func reload() async {
        problem = nil
        do { goals = try await api.goals(session) }
        catch AgentError.http(401) { dismiss(); account.expire() }
        catch { if !Task.isCancelled { problem = error.localizedDescription } }
    }

    private func update(_ goal: Goal, _ fields: [String: String]) async {
        guard busyID == nil else { return }
        busyID = goal.id
        defer { busyID = nil }
        do {
            _ = try await api.updateGoal(session, id: goal.id, fields: fields)
            await reload()
        } catch { problem = error.localizedDescription }
    }
}

private struct GoalDetail: View {
    let api: Webchat
    let session: CloudSession
    @State var goal: Goal
    let changed: () -> Void
    @Environment(\.dismiss) private var dismiss
    @State private var busy = false
    @State private var problem: String?

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    Text(goal.title).font(.headline)
                    if let target = goal.targetDate {
                        LabeledContent("目标日期", value: target)
                    }
                    if let detail = goal.detail, !detail.isEmpty {
                        Text(detail).font(.subheadline).foregroundStyle(.secondary)
                    }
                    if let note = goal.note, !note.isEmpty {
                        VStack(alignment: .leading, spacing: 4) {
                            Text("最近进展").font(.caption.weight(.semibold)).foregroundStyle(.secondary)
                            Text(note).font(.subheadline)
                        }
                    }
                }
                if let steps = goal.steps, !steps.isEmpty {
                    Section("步骤（\(steps.filter { $0.status == "done" }.count)/\(steps.count)）") {
                        ForEach(steps) { step in
                            HStack(alignment: .top, spacing: 10) {
                                Image(systemName: step.status == "done" ? "checkmark.circle.fill" : (step.status == "skipped" ? "minus.circle" : "circle"))
                                    .foregroundStyle(step.status == "done" ? Color.agentGreen : Color.secondary)
                                VStack(alignment: .leading, spacing: 3) {
                                    Text(step.title)
                                        .font(.subheadline)
                                        .strikethrough(step.status != "pending")
                                        .foregroundStyle(step.status == "skipped" ? .secondary : .primary)
                                    if let due = step.due {
                                        Text("截止 \(due)").font(.caption2).foregroundStyle(.secondary)
                                    }
                                }
                                Spacer()
                                if goal.status == "active" || goal.status == "paused" {
                                    Menu {
                                        if step.status != "done" {
                                            Button("标记完成") { Task { await setStep(step, "done") } }
                                        }
                                        if step.status == "done" {
                                            Button("恢复未完成") { Task { await setStep(step, "pending") } }
                                        }
                                        if step.status == "pending" {
                                            Button("跳过", role: .destructive) { Task { await setStep(step, "skipped") } }
                                        }
                                    } label: {
                                        Image(systemName: "ellipsis.circle")
                                    }
                                    .disabled(busy)
                                }
                            }
                        }
                    }
                } else {
                    Section {
                        Text("这个目标还没有拆解步骤。在对话里告诉 Agent「帮我规划这个目标的步骤」即可生成。")
                            .font(.footnote).foregroundStyle(.secondary)
                    }
                }
                if let problem { Text(problem).foregroundStyle(.secondary) }
                if busy { ProgressView() }
            }
            .navigationTitle("目标详情")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { Button("完成") { dismiss() } }
        }
    }

    private func setStep(_ step: GoalStep, _ status: String) async {
        guard !busy else { return }
        busy = true
        problem = nil
        defer { busy = false }
        do {
            goal = try await api.updateGoal(session, id: goal.id,
                                             fields: ["step_id": step.id, "step_status": status])
            changed()
        } catch { problem = error.localizedDescription }
    }
}

private struct GoalEditor: View {
    let api: Webchat
    let session: CloudSession
    let saved: () -> Void
    @Environment(\.dismiss) private var dismiss
    @State private var title = ""
    @State private var detail = ""
    @State private var target = Date.now.addingTimeInterval(90 * 24 * 3600)
    @State private var hasTarget = false
    @State private var plan = true
    @State private var busy = false
    @State private var problem: String?

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    TextField("目标标题，如「三个月内跑完半程马拉松」", text: $title)
                    TextField("背景与成功标准（可选）", text: $detail, axis: .vertical)
                        .lineLimit(3...8)
                }
                Section {
                    Toggle("让 Agent 拆解步骤", isOn: $plan)
                    Toggle("设置目标日期", isOn: $hasTarget)
                    if hasTarget {
                        DatePicker("目标日期", selection: $target, displayedComponents: .date)
                    }
                } footer: {
                    Text("开启拆解后，服务器用模型生成不超过 12 个步骤；每个进行中的目标每周日晚 20:00 在自己的对话里复盘一次。")
                }
                if let problem { Text(problem).foregroundStyle(.secondary) }
            }
            .navigationTitle("新建长期目标")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button("取消") { dismiss() }.disabled(busy) }
                ToolbarItem(placement: .confirmationAction) {
                    Button("创建") { Task { await create() } }
                        .disabled(busy || title.trimmingCharacters(in: .whitespaces).isEmpty)
                }
            }
            .interactiveDismissDisabled(busy)
        }
    }

    private func create() async {
        busy = true
        problem = nil
        defer { busy = false }
        let formatter = DateFormatter()
        formatter.dateFormat = "yyyy-MM-dd"
        formatter.locale = Locale(identifier: "en_US_POSIX")
        do {
            _ = try await api.createGoal(session,
                                         title: title.trimmingCharacters(in: .whitespacesAndNewlines),
                                         detail: detail.trimmingCharacters(in: .whitespacesAndNewlines),
                                         targetDate: hasTarget ? formatter.string(from: target) : "",
                                         plan: plan)
            saved()
            dismiss()
        } catch { problem = error.localizedDescription }
    }
}
