import SwiftUI
import WidgetKit

// Today aggregates server-side progress (mail digests, scheduled tasks) with
// on-device agenda so the app opens on results instead of a blank chat.
struct TodayView: View {
    @Environment(Account.self) private var account
    @AppStorage(TodayWidgetSnapshot.preference) private var widgetEnabled = false
    @State private var info: TodayInfo?
    @State private var feed: [FeedItem]?
    @State private var read = Set<String>()
    @State private var problem: String?
    @State private var events: [DeviceItem] = []
    @State private var reminders: [DeviceItem] = []
    @State private var deviceReady = false
    let api: Webchat
    let session: CloudSession
    let reloadID: Int
    let select: (String) -> Void
    let review: (String) -> Void
    let workflow: (String) -> Void
    let openTasks: () -> Void
    let suggest: (String) -> Void
    let reconnect: (String) -> Void

    private var beijing: TimeZone { TimeZone(secondsFromGMT: 8 * 3600)! }

    private var todayEvents: [DeviceItem] {
        let calendar = Calendar.current
        return events.filter { item in
            guard let date = item.date else { return false }
            return calendar.isDate(date, inSameDayAs: .now)
        }
    }

    var body: some View {
        List {
            if let problem {
                Section {
                    Text(problem).foregroundStyle(.secondary)
                    Button("重试") { Task { await reload() } }
                }
            }
            if let feed {
                let decisions = feed.filter { ["approval", "attention", "workflow_issue", "schedule_issue", "action_running"].contains($0.kind) }
                let results = feed.filter { ["digest", "workflow", "delivery"].contains($0.kind) }
                let suggestions = feed.filter { $0.kind == "suggestion" && !$0.read && !read.contains($0.id) }
                feedSection("需要关注", items: decisions)
                feedSection("最近交付", items: results)
                feedSection("建议", items: suggestions)
                if decisions.isEmpty && results.isEmpty && suggestions.isEmpty && problem == nil {
                    Section {
                        VStack(alignment: .leading, spacing: 8) {
                            Text("今天暂无新的交付").font(.headline)
                            Button("帮我整理重要邮件") { suggest("帮我整理今天的重要邮件。") }
                            Button("交给 Agent 一件事") { suggest("") }
                        }.padding(.vertical, 4)
                    }
                }
            } else if problem == nil {
                ProgressView().frame(maxWidth: .infinity)
            }
            if let info {
                digestSection(info)
                scheduleSection(info)
            }
            agendaSection
        }
        .refreshable { await reload() }
        .task(id: reloadID) { await reload() }
        .onChange(of: widgetEnabled) { publishWidget() }
        .onChange(of: read) { publishWidget() }
    }

    @ViewBuilder
    private func feedSection(_ title: String, items: [FeedItem]) -> some View {
        if !items.isEmpty {
            Section(title) {
                ForEach(items) { item in
                    Button { open(item) } label: {
                        HStack(alignment: .top, spacing: 12) {
                            Image(systemName: symbol(item.kind))
                                .foregroundStyle(item.kind == "approval" ? Color.orange : Color.agentGreen)
                                .frame(width: 22)
                            VStack(alignment: .leading, spacing: 4) {
                                Text(item.title).font(.headline)
                                if let detail = item.detail {
                                    Text(detail).font(.subheadline).foregroundStyle(.secondary).lineLimit(3)
                                }
                                if let reason = item.reason {
                                    Text(reason).font(.caption).foregroundStyle(.secondary)
                                } else {
                                    Text(Date(timeIntervalSince1970: TimeInterval(item.at)), format: .dateTime.month().day().hour().minute())
                                        .font(.caption).foregroundStyle(.secondary)
                                }
                            }
                            Spacer(minLength: 4)
                            if !item.read && !read.contains(item.id) {
                                Circle().fill(Color.agentGreen).frame(width: 7, height: 7)
                                    .accessibilityLabel("未读")
                            }
                        }.padding(.vertical, 4)
                    }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("feed-" + item.kind)
                    .swipeActions {
                        if item.kind == "suggestion" {
                            Button("暂时不用") { Task { await markRead(item, disposition: "dismissed") } }.tint(.gray)
                        }
                    }
                }
            }
        }
    }

    private func symbol(_ kind: String) -> String {
        switch kind {
        case "approval": "checkmark.shield"
        case "attention", "workflow_issue", "schedule_issue": "exclamationmark.circle"
        case "digest": "envelope"
        case "suggestion": "lightbulb"
        case "action_running": "hourglass"
        default: "doc.text"
        }
    }

    private func open(_ item: FeedItem) {
        switch item.kind {
        case "approval", "attention", "action_running": review(item.target)
        case "workflow", "workflow_issue": workflow(item.target)
        case "schedule_issue": openTasks()
        case "suggestion": suggest("帮我复盘目标「\(item.detail ?? "")」，根据已记录的进度给出下一步。")
        default: select(item.target)
        }
        if item.kind != "approval" { Task { await markRead(item, disposition: item.kind == "suggestion" ? "accepted" : nil) } }
    }

    private func markRead(_ item: FeedItem, disposition: String?) async {
        guard !item.read, read.insert(item.id).inserted else { return }
        do { try await api.markFeedRead(session, id: item.id, disposition: disposition) }
        catch {
            read.remove(item.id)
            if (error as? AgentError) == .http(401), account.session?.tag == session.tag { account.expire() }
            else if !Task.isCancelled { problem = "未能同步已读状态，请重试。" }
        }
    }

    @ViewBuilder
    private func digestSection(_ info: TodayInfo) -> some View {
        let enabled = info.digests.filter(\.enabled)
        if !enabled.isEmpty {
            Section("邮件日报") {
                ForEach(enabled, id: \.account) { digest in
                    VStack(alignment: .leading, spacing: 5) {
                        HStack {
                            Text(digest.email).font(.subheadline.weight(.medium)).lineLimit(1)
                            Spacer()
                            if let latest = digest.latest, Webchat.isID(latest),
                               feed?.contains(where: { $0.target == latest }) != true {
                                Button("打开日报") { select(latest) }
                                    .font(.caption.weight(.semibold))
                            }
                        }
                        if let cutoff = digest.cutoff {
                            let time = Date(timeIntervalSince1970: TimeInterval(cutoff))
                            Text(time <= .now ? "本期日报待生成" : "下次北京时间 \(time, format: .dateTime.month().day().hour().minute())")
                                .font(.caption).foregroundStyle(.secondary)
                                .environment(\.timeZone, beijing)
                        }
                        if digest.problem == "reconnect" {
                            Button("重新连接 Gmail") { reconnect(digest.account) }.font(.caption).foregroundStyle(.orange)
                        } else if digest.problem == "retry" {
                            Text("暂时无法生成，服务器会自动重试").font(.caption).foregroundStyle(.secondary)
                        }
                    }
                    .padding(.vertical, 2)
                }
            }
        }
    }

    @ViewBuilder
    private func scheduleSection(_ info: TodayInfo) -> some View {
        if !info.scheduled.isEmpty {
            Section("接下来 24 小时") {
                ForEach(info.scheduled) { task in
                    Button {
                        select(task.conversationId)
                    } label: {
                        HStack(alignment: .top, spacing: 10) {
                            Image(systemName: task.kind == "prompt" ? "sparkles" : "bell.fill")
                                .foregroundStyle(Color.agentGreen).frame(width: 20)
                            VStack(alignment: .leading, spacing: 4) {
                                Text(task.text).font(.subheadline).foregroundStyle(.primary).lineLimit(2)
                                if let next = task.nextRunAt {
                                    Text(Date(timeIntervalSince1970: TimeInterval(next)), format: .dateTime.month().day().hour().minute())
                                        .font(.caption).foregroundStyle(.secondary)
                                        .environment(\.timeZone, beijing)
                                }
                            }
                        }
                        .padding(.vertical, 2)
                    }
                    .buttonStyle(.plain)
                }
            }
        }
    }

    @ViewBuilder
    private var agendaSection: some View {
        if deviceReady {
            if !todayEvents.isEmpty {
                Section("今日日程") {
                    ForEach(todayEvents) { event in
                        HStack {
                            if let date = event.date {
                                Text(date, format: .dateTime.hour().minute())
                                    .font(.caption.monospacedDigit()).foregroundStyle(.secondary)
                                    .frame(width: 48, alignment: .leading)
                            }
                            VStack(alignment: .leading, spacing: 2) {
                                Text(event.title).font(.subheadline)
                                Text(event.detail).font(.caption).foregroundStyle(.secondary)
                            }
                        }
                    }
                }
            }
            if !reminders.isEmpty {
                Section("待办提醒") {
                    ForEach(reminders.prefix(5)) { item in
                        HStack {
                            Image(systemName: "checklist").foregroundStyle(Color.agentGreen).frame(width: 20)
                            VStack(alignment: .leading, spacing: 2) {
                                Text(item.title).font(.subheadline).lineLimit(2)
                                if let date = item.date {
                                    Text(date, format: .dateTime.month().day().hour().minute())
                                        .font(.caption).foregroundStyle(.secondary)
                                }
                            }
                        }
                    }
                    if reminders.count > 5 {
                        Text("另有 \(reminders.count - 5) 条").font(.caption).foregroundStyle(.secondary)
                    }
                }
            }
        }
    }

    private func publishWidget() {
        guard account.session?.tag == session.tag else { return }
        if widgetEnabled, let feed {
            let pending = feed.filter { $0.kind == "approval" }.count
            let deliveries = feed.filter {
                ["digest", "workflow", "delivery"].contains($0.kind) && !$0.read && !read.contains($0.id) &&
                    Calendar.current.isDateInToday(Date(timeIntervalSince1970: TimeInterval($0.at)))
            }.count
            TodayWidgetSnapshot.write(.init(pending: pending, deliveries: deliveries, recordedAt: .now))
        } else {
            TodayWidgetSnapshot.write(nil)
        }
        WidgetCenter.shared.reloadTimelines(ofKind: TodayWidgetSnapshot.widget)
    }

    private func reload() async {
        problem = nil
        async let items = api.feed(session)
        async let overview = api.today(session)
        do {
            let loaded = try await items
            guard !Task.isCancelled else { return }
            feed = loaded
            read.formIntersection(Set(loaded.map(\.id)))
            publishWidget()
        } catch AgentError.http(401) {
            if !Task.isCancelled, account.session?.tag == session.tag { account.expire() }
            return
        } catch AgentError.http(404) {
            feed = []
        } catch {
            if !Task.isCancelled { problem = "暂时无法载入交付记录。" }
        }
        do {
            let loaded = try await overview
            guard !Task.isCancelled else { return }
            info = loaded
        } catch AgentError.http(401) {
            if !Task.isCancelled, account.session?.tag == session.tag { account.expire() }
            return
        } catch {
            if !Task.isCancelled { problem = "暂时无法载入日程与订阅。" }
        }
        // Device sections are best-effort: permissions may be off.
        let device = DeviceConnections()
        deviceReady = device.enabled.contains(.events) || device.enabled.contains(.reminders)
        if device.enabled.contains(.events) {
            events = (try? device.upcoming()) ?? []
        }
        if device.enabled.contains(.reminders) {
            reminders = (try? await device.pending()) ?? []
        }
    }
}

struct ProgressViewPage: View {
    @Environment(Account.self) private var account
    @State private var runs: [WorkflowRun]?
    @State private var tasks: [ScheduledTask]?
    @State private var goals: [Goal]?
    @State private var failed = false
    let api: Webchat
    let session: CloudSession
    let reloadID: Int
    let openWorkflow: (String) -> Void
    let openTasks: () -> Void
    let openGoals: () -> Void
    let openActions: () -> Void
    let delegate: (String) -> Void

    var body: some View {
        List {
            if failed {
                Button("部分进展加载失败，点此重试") { Task { await reload() } }
            }
            if let runs {
                let active = runs.filter { ["active", "paused", "failed"].contains($0.status) }
                let past = runs.filter { !["active", "paused", "failed"].contains($0.status) }
                workflowSection("正在处理", runs: active)
                workflowSection("最近结束", runs: past)
            } else if !failed {
                ProgressView().frame(maxWidth: .infinity)
            }
            Section("持续委托") {
                Button(action: openTasks) {
                    Label(countTitle("定时任务", count: tasks?.filter {
                        ["active", "paused"].contains($0.status)
                    }.count), systemImage: "clock")
                }
                Button(action: openGoals) {
                    Label(countTitle("长期目标", count: goals?.filter {
                        ["active", "paused"].contains($0.status)
                    }.count), systemImage: "target")
                }
                Button(action: openActions) {
                    Label("外部操作记录", systemImage: "checkmark.shield")
                }
            }
            Section {
                Button("委托新任务", systemImage: "square.and.pencil") { delegate("") }
            }
        }
        .refreshable { await reload() }
        .task(id: reloadID) { await reload() }
    }

    private func countTitle(_ title: String, count: Int?) -> String {
        count.map { "\(title)（\($0)）" } ?? title
    }

    @ViewBuilder
    private func workflowSection(_ title: String, runs: [WorkflowRun]) -> some View {
        if !runs.isEmpty {
            Section(title) {
                ForEach(runs) { run in
                    Button { openWorkflow(run.id) } label: {
                        HStack {
                            Text(run.title)
                            Spacer()
                            Text(run.statusTitle).font(.caption).foregroundStyle(.secondary)
                        }
                    }.buttonStyle(.plain)
                }
            }
        }
    }

    private func reload() async {
        failed = false
        async let workflows = api.workflows(session)
        async let schedules = api.scheduled(session)
        async let targets = api.goals(session)
        do { let value = try await workflows; if !Task.isCancelled { runs = value } }
        catch { handle(error) }
        do { let value = try await schedules; if !Task.isCancelled { tasks = value } }
        catch { handle(error) }
        do { let value = try await targets; if !Task.isCancelled { goals = value } }
        catch { handle(error) }
    }

    private func handle(_ error: Error) {
        guard !Task.isCancelled else { return }
        if (error as? AgentError) == .http(401), account.session?.tag == session.tag { account.expire() }
        else { failed = true }
    }
}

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
                                        Text(stepFailure(code)).font(.caption).foregroundStyle(.secondary)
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

    private func stepFailure(_ code: String) -> String {
        switch code {
        case "denied": "访问权限不足，请检查连接。"
        case "timeout": "此步骤超时。"
        case "unavailable", "transient": "来源暂时不可用。"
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
