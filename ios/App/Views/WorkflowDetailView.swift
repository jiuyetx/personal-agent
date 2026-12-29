import SwiftUI

struct WorkflowDetailView: View {
    @Environment(\.dismiss) private var dismiss
    @Environment(\.scenePhase) private var phase
    @Environment(Account.self) private var account
    @State private var detail: WorkflowDetail?
    @State private var problem: String?
    @State private var busy = false
    @State private var confirmCancel = false
    @State private var pollID = 0
    @State private var export: LibraryDraft?
    @State private var repair: ChatStream.ConnectionRequest?
    let api: Webchat
    let session: CloudSession
    let id: String

    var body: some View {
        NavigationStack {
            List {
                if let problem {
                    Text(problem).foregroundStyle(.secondary)
                    Button("刷新状态") { Task { await reload() } }
                }
                if let detail {
                    Section {
                        LabeledContent("状态", value: detail.run.statusTitle)
                        if detail.run.status == "active" {
                            Button("暂停") { control("pause") }.disabled(busy)
                        }
                        if detail.run.status == "paused" {
                            Button("继续") { control("resume") }.disabled(busy)
                        }
                        if detail.run.status == "failed" {
                            if let connection = detail.connection {
                                Button("重新授权并继续", systemImage: "link") {
                                    repair = .init(kind: connection.kind, mode: connection.mode, account: connection.account,
                                                   reason: connection.reason, resume: true)
                                }.disabled(busy)
                            } else {
                                Button("重试失败步骤") { control("retry") }.disabled(busy)
                            }
                        }
                        if ["active", "paused", "failed"].contains(detail.run.status) {
                            Button("取消任务", role: .destructive) { confirmCancel = true }.disabled(busy)
                        }
                    }
                    if let summary = detail.summary {
                        Section(summary.title) { artifact(summary) }
                    }
                    if let artifacts = detail.artifacts, !artifacts.isEmpty {
                        Section("交付与来源") {
                            ForEach(Array(artifacts.enumerated()), id: \.offset) { _, item in
                                DisclosureGroup(item.title) {
                                    artifact(item)
                                    if let source = item.source {
                                        if let url = URL(string: source), url.scheme == "https" {
                                            Link("查看来源", destination: url)
                                        } else {
                                            Text(source).font(.caption).foregroundStyle(.secondary)
                                        }
                                    }
                                }
                            }
                        }
                    }
                    if let steps = detail.steps {
                        Section("执行步骤") {
                            ForEach(steps) { step in
                                VStack(alignment: .leading) {
                                    LabeledContent(step.title, value: stepStatus(step))
                                    if let code = step.code, code != "ok", code != "success" {
                                        Text(stepFailure(code, step: step.name)).font(.caption).foregroundStyle(.secondary)
                                    }
                                }
                            }
                        }
                    }
                } else if problem == nil {
                    ProgressView().frame(maxWidth: .infinity)
                }
            }
            .navigationTitle(detail?.run.title ?? "委托详情")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { Button("完成") { dismiss() } }
            .refreshable { await reload() }
            .task(id: "\(phase)-\(pollID)") {
                guard phase == .active else { return }
                await reload()
                while detail?.run.status == "active", !Task.isCancelled {
                    do { try await Task.sleep(for: .seconds(5)) } catch { return }
                    await reload()
                }
            }
            .confirmationDialog("取消这项委托？", isPresented: $confirmCancel) {
                Button("取消任务", role: .destructive) { control("cancel") }
            }
        }
        .sheet(isPresented: Binding(get: { repair != nil }, set: { if !$0 { repair = nil } })) {
            if let repair {
                ConnectionPromptView(request: repair) { link in
                    guard repair.account == nil || repair.account == link.id else { return false }
                    control("retry")
                    return true
                }
            }
        }
        .sheet(item: $export) { draft in
            KnowledgeEditor(api: api, session: session, source: draft)
        }
    }

    private func artifact(_ item: WorkflowDetail.Artifact) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            Text(item.text).textSelection(.enabled)
            Button("存入资料库", systemImage: "tray.and.arrow.down") {
                let text = item.source.map { item.text + "\n\n来源 " + $0 } ?? item.text
                export = LibraryDraft(title: item.title, text: text)
            }
        }
    }

    private func stepStatus(_ step: WorkflowDetail.Step) -> String {
        if step.done { return step.code == nil || step.code == "ok" || step.code == "success" ? "已完成" : "已结束" }
        if step.running { return "正在执行" }
        if step.attempts > 0 { return "等待重试" }
        return "等待中"
    }

    private func stepFailure(_ code: String, step: String) -> String {
        switch code {
        case "denied": "访问权限不足，请检查连接。"
        case "timeout": "此步骤超时。"
        case "unavailable", "transient": step == "deliver" ? "后台模型暂时无法交付，可以重试。" : "来源暂时不可用。"
        case "budget": "本期模型用量已达上限。"
        default: "此步骤未能完成（\(code)）。"
        }
    }

    private func reload() async {
        guard !busy else { return }
        do {
            let value = try await api.workflow(session, id: id)
            if !Task.isCancelled && !busy && account.session?.tag == session.tag {
                detail = value
                problem = nil
            }
        } catch { handle(error) }
    }

    private func control(_ action: String) {
        guard !busy else { return }
        busy = true
        Task {
            defer { busy = false }
            do {
                detail = try await api.controlWorkflow(session, id: id, action: action)
                problem = nil
                pollID += 1
            } catch { handle(error) }
        }
    }

    private func handle(_ error: Error) {
        guard !Task.isCancelled else { return }
        if (error as? AgentError) == .http(401), account.session?.tag == session.tag { account.expire() }
        else if (error as? AgentError) == .http(409) { problem = "任务状态已变化，请刷新后查看。" }
        else { problem = "暂时无法更新任务进度。" }
    }
}
