import SwiftUI

struct GoalDetail: View {
    let api: Webchat
    let session: CloudSession
    @State var goal: Goal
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
        } catch { problem = error.localizedDescription }
    }
}
