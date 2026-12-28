import SwiftUI

struct GmailItem: Decodable, Identifiable, Sendable {
    let id: String
    let from: String
    let subject: String
    let preview: String
    let body: String?
    let replyTo: String?
    let received: Int64
    let starred: Bool
    let unread: Bool
    let inbox: Bool
    var category: String? = nil
    var priority: String? = nil
    var date: Date { Date(timeIntervalSince1970: TimeInterval(received) / 1000) }
    var title: String { subject.isEmpty ? "无主题" : subject }
}

struct GmailPreview: Decodable, Identifiable, Sendable {
    let from: String
    let to: String
    let subject: String
    let body: String
    let ticket: String
    var id: String { ticket }
}

enum MailDigest {
    static func query(now: Date = .now, calendar: Calendar = .current) -> String {
        let beginning = Int(calendar.startOfDay(for: now).timeIntervalSince1970)
        return "in:inbox after:\(beginning - 1) before:\(Int(now.timeIntervalSince1970) + 1)"
    }

    static func input(_ items: [GmailItem]) -> String {
        items.prefix(15).map {
            "\($0.from.prefix(42)) · \($0.title.prefix(60)) · \($0.preview.prefix(80))"
        }.joined(separator: "\n")
    }
}

struct MailDigestStatus: Decodable, Sendable {
    let enabled: Bool
    let cutoff: Int64?
    let latest: String?
    let problem: String?
}

extension EnvironmentValues {
    @Entry var mailDigestTarget: Binding<String?>?
}

struct GoogleMailbox: View {
    let api: LinkedGoogleAPI
    let device: DeviceConnections
    @Environment(\.mailDigestTarget) private var mailDigestTarget
    @State private var schedule: MailDigestStatus?
    @State private var updatingSchedule = false
    @State private var scheduleProblem: String?
    @State private var digest: String?
    @State private var items: [GmailItem] = []
    @State private var search = ""
    @State private var query = "in:inbox"
    @State private var next = ""
    @State private var busy = false
    @State private var writing = false
    @State private var reviewingRules = false
    @State private var problem: String?
    @State private var notice: String?
    @State private var category: String?
    @State private var highOnly = false

    private var alerts: MailAlerts { api.account.mailAlerts }
    private var visible: [GmailItem] {
        items.filter { (category == nil || $0.category == category) && (!highOnly || $0.priority == "高") }
    }

    var body: some View {
        List {
            Section {
                Text(api.link.email).font(.footnote).foregroundStyle(.secondary)
                HStack {
                    filter("收件箱", "in:inbox")
                    filter("未读", "in:inbox is:unread")
                    filter("重要", "is:important")
                    filter("星标", "is:starred")
                    filter("已发送", "in:sent")
                }.buttonStyle(.borderless).font(.subheadline).disabled(busy)
                Button { Task { await summarizeToday() } } label: {
                    Label("生成今日摘要", systemImage: "sparkles")
                }.disabled(busy)
                if let digest { Text(digest).font(.subheadline).textSelection(.enabled) }
            } footer: {
                Text("在本机整理该账号今天收件箱中最近 15 封邮件的主题和预览。")
            }
            dailyDigest
            Section {
                Toggle(isOn: Binding(get: { alerts.enabled(api.link.id) }, set: { on in
                    if on { Task { await alerts.enable(api) } } else { alerts.disable(api.link.id) }
                })) {
                    Label("重要未读邮件提醒", systemImage: "bell.badge")
                }.disabled(alerts.checking.contains(api.link.id))
                if alerts.checking.contains(api.link.id) { ProgressView("正在开启提醒") }
                if let problem = alerts.problems[api.link.id] { Text(problem).foregroundStyle(.secondary) }
                if alerts.enabled(api.link.id), let problem = alerts.scheduleProblem {
                    Text(problem).foregroundStyle(.secondary)
                }
                if alerts.missedHistory(api.link.id) {
                    Text("上次同步记录已过期，已从现在重新检查。请手动核对之前的未读邮件。")
                }
            } footer: {
                Text("仅提醒开启后新收到的高优先级未读邮件。后台刷新由系统安排，回到应用会补查。通知隐藏发件人和内容。")
            }
            if let notice { Text(notice).foregroundStyle(Color.agentGreen) }
            if let problem { Text(problem).foregroundStyle(.secondary) }
            Section {
                if items.contains(where: { $0.priority != nil }) {
                    HStack {
                        Menu {
                            Button("全部分类") { category = nil }
                            ForEach(Set(items.compactMap(\.category)).sorted(), id: \.self) { value in
                                Button(value) { category = value }
                            }
                        } label: { Label(category ?? "全部分类", systemImage: "line.3.horizontal.decrease.circle") }
                        Spacer()
                        Toggle("只看高优先级", isOn: $highOnly).fixedSize()
                    }.font(.subheadline).buttonStyle(.borderless)
                    if highOnly || category != nil {
                        Text("已加载 \(items.count) 封，匹配 \(visible.count) 封").font(.caption).foregroundStyle(.secondary)
                    }
                }
                if visible.isEmpty && !busy && problem == nil { Text("没有匹配的邮件").foregroundStyle(.secondary) }
                ForEach(visible) { item in
                    NavigationLink {
                        GmailDetail(api: api, device: device, message: item)
                    } label: {
                        VStack(alignment: .leading, spacing: 6) {
                            HStack {
                                if item.unread { Circle().fill(.blue).frame(width: 8, height: 8) }
                                Text(item.from).lineLimit(1).font(.subheadline.weight(item.unread ? .bold : .medium))
                                Spacer()
                                if item.starred { Image(systemName: "star.fill").foregroundStyle(.yellow) }
                                Text(item.date, format: .dateTime.month().day()).font(.caption).foregroundStyle(.secondary)
                            }
                            MailLabel(item: item)
                            Text(item.title).lineLimit(2).font(.body.weight(item.unread ? .semibold : .regular))
                            if !item.preview.isEmpty {
                                Text(item.preview).font(.footnote).foregroundStyle(.secondary).lineLimit(2)
                            }
                        }.padding(.vertical, 6)
                    }
                }
                if busy { ProgressView() }
                else if !next.isEmpty { Button("加载更多") { Task { await load(more: true) } } }
            }
        }
        .navigationTitle("Gmail")
        .navigationBarTitleDisplayMode(.inline)
        .searchable(text: $search, prompt: "搜索邮件或输入 Gmail 搜索条件")
        .onSubmit(of: .search) { setQuery(search) }
        .onChange(of: search) { if search.isEmpty && !busy && !Self.filters.contains(query) { setQuery("in:inbox") } }
        .toolbar {
            ToolbarItem(placement: .topBarTrailing) {
                Menu("Gmail 设置", systemImage: "ellipsis.circle") {
                    Button("分类规则", systemImage: "line.3.horizontal.decrease.circle") { reviewingRules = true }
                }
            }
            if api.link.canManage {
                ToolbarItem(placement: .topBarTrailing) {
                    Button("写邮件", systemImage: "square.and.pencil") { writing = true }
                }
            }
        }
        .sheet(isPresented: $reviewingRules, onDismiss: { Task { await refreshMailbox() } }) {
            if let webchat = api.account.api, let session = api.account.session {
                MailRulesView(api: webchat, session: session)
            }
        }
        .sheet(isPresented: $writing) {
            GmailComposer(api: api, reply: nil) { notice = "Gmail 已确认发送。" }
        }
        .task { await refreshMailbox() }
        .refreshable { await refreshMailbox() }
    }

    private var dailyDigest: some View {
        Section {
            Toggle(isOn: Binding(get: { schedule?.enabled == true }, set: { on in
                Task { await updateSchedule(on ? "on" : "off") }
            })) {
                Label("每日自动分类与总结", systemImage: "calendar.badge.clock")
            }.disabled(schedule == nil || updatingSchedule || busy)
            if updatingSchedule { ProgressView("正在同步日报设置") }
            if let scheduleProblem {
                Text(scheduleProblem).font(.footnote).foregroundStyle(.secondary)
                Button("刷新日报设置") { Task { await updateSchedule("status") } }
                    .disabled(updatingSchedule || busy)
            }
            if let schedule, schedule.enabled {
                if schedule.problem == "reconnect" {
                    Text("Google 授权已失效，请重新连接邮箱并再次开启日报。")
                } else if schedule.problem == "retry" {
                    Text("暂时无法生成日报，服务器会自动重试。")
                } else if let cutoff = schedule.cutoff {
                    let time = Date(timeIntervalSince1970: TimeInterval(cutoff))
                    if time <= .now {
                        Text("本期日报待生成，下拉刷新查看进度。")
                    } else {
                        Text("下次汇总 · 北京时间 \(time, format: .dateTime.month().day()) 08:30")
                            .environment(\.timeZone, TimeZone(secondsFromGMT: 8 * 3600)!)
                    }
                }
                if let id = schedule.latest, Webchat.isID(id), let mailDigestTarget {
                    Button("打开最近一期日报") { mailDigestTarget.wrappedValue = id }
                }
            }
        } footer: {
            Text("每天北京时间 08:30，服务器按类别整理过去 24 小时的收件箱邮件，用主题和预览生成重点摘要，保存到「历史记录」。无需打开 App，不修改邮箱，不另发通知。")
        }
    }

    private func refreshMailbox() async {
        await updateSchedule("status")
        await load()
    }

    private func updateSchedule(_ action: String) async {
        guard !updatingSchedule else { return }
        updatingSchedule = true
        scheduleProblem = nil
        defer { updatingSchedule = false }
        do {
            let result: MailDigestStatus = try await api.call(.digest, ["action": action])
            schedule = result
        } catch {
            if !Task.isCancelled {
                schedule = nil
                scheduleProblem = (error as? AgentError) == .http(404)
                    ? "请确认服务端已更新邮件日报接口，且邮箱仍已连接。"
                    : GoogleConnections.explain(error)
            }
        }
    }

    private static let filters = ["in:inbox", "in:inbox is:unread", "is:important", "is:starred", "in:sent"]

    private func filter(_ title: String, _ value: String) -> some View {
        Button(title) { search = ""; setQuery(value) }
            .fontWeight(query == value ? .bold : .regular)
            .frame(maxWidth: .infinity)
            .foregroundStyle(query == value ? Color.agentGreen : Color.secondary)
    }

    private func setQuery(_ value: String) {
        guard !busy else { return }
        let clean = value.trimmingCharacters(in: .whitespacesAndNewlines)
        category = nil
        highOnly = false
        query = clean.isEmpty ? "in:inbox" : clean
        Task { await load() }
    }

    private func summarizeToday() async {
        guard !busy else { return }
        if let reason = DeviceModel.unavailableReason { problem = reason; return }
        busy = true
        problem = nil
        digest = nil
        defer { busy = false }
        do {
            let page: ConnectorPage<GmailItem> = try await api.call(.list, ["query": MailDigest.query()])
            guard !page.items.isEmpty else { digest = "今天还没有收件箱邮件。"; return }
            let result = try await DeviceModel.summarize(MailDigest.input(page.items))
            digest = "今日摘要 · \(page.items.count) 封\n" + result
        } catch { problem = GoogleConnections.explain(error) }
    }

    private func load(more: Bool = false) async {
        guard !busy else { return }
        busy = true
        defer { busy = false }
        problem = nil
        if !more { next = ""; items = [] }
        do {
            let page: ConnectorPage<GmailItem> = try await api.call(.list, ["query": query, "page": next])
            let existing = Set(items.map(\.id))
            items += page.items.filter { !existing.contains($0.id) }
            next = page.next
        } catch { if !Task.isCancelled { problem = GoogleConnections.explain(error) } }
    }
}

private struct GmailDetail: View {
    let api: LinkedGoogleAPI
    let device: DeviceConnections
    @State var message: GmailItem
    @State private var addingReminder = false
    @State private var reminderSaved = false
    @State private var busy = false
    @State private var replying = false
    @State private var confirmArchive = false
    @State private var problem: String?
    @State private var summary: String?
    @State private var sent = false
    @State private var correcting = false

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 15) {
                MailLabel(item: message)
                Text(message.title).font(.title2.bold())
                Text(message.from).font(.subheadline)
                Text(message.date.formatted()).font(.caption).foregroundStyle(.secondary)
                Divider()
                if busy { ProgressView() }
                if let problem { Text(problem).font(.footnote).foregroundStyle(.secondary) }
                if sent { Text("Gmail 已确认发送回复。").foregroundStyle(Color.agentGreen) }
                if let content = message.body {
                    Button { summarize(content) } label: { Label("在本机提取要点和待办", systemImage: "sparkles") }
                        .disabled(busy || content.isEmpty)
                    if device.enabled.contains(.reminders) {
                        Button { addingReminder = true } label: {
                            Label("添加到系统提醒事项", systemImage: "checklist")
                        }
                        if reminderSaved { Text("已保存提醒。").foregroundStyle(Color.agentGreen) }
                    }
                    if let summary {
                        Text(MarkdownRenderer.render(summary)).padding().background(Color.agentGreen.opacity(0.09), in: .rect(cornerRadius: 16))
                    }
                    Text(MarkdownRenderer.render(content.isEmpty ? "没有可显示的正文。" : content)).lineSpacing(5).textSelection(.enabled)
                    Text("显示纯文本节选，不加载外部图片或附件。").font(.footnote).foregroundStyle(.secondary)
                } else if !busy { Button("重新载入") { Task { await update() } } }
            }.padding(20).frame(maxWidth: 720, alignment: .leading)
        }
        .navigationTitle(api.link.email).navigationBarTitleDisplayMode(.inline)
        .toolbar {
            if api.account.api != nil && api.account.session != nil {
                ToolbarItem(placement: .primaryAction) {
                    Button("纠正分类", systemImage: "tag") { correcting = true }
                }
            }
        }
        .task { if message.body == nil { await update() } }
        .sheet(isPresented: $correcting) {
            if let web = api.account.api, let session = api.account.session {
                MailRuleEditor(api: web, session: session,
                               categories: MailRulesView.categories,
                               saved: {}, presetMatch: "sender", presetValue: message.from,
                               presetCategory: message.category ?? "")
            }
        }
        .toolbar {
            if api.link.canManage {
                ToolbarItemGroup(placement: .bottomBar) {
                    Button(message.starred ? "取消星标" : "标星", systemImage: message.starred ? "star.fill" : "star") {
                        Task { await update(message.starred ? "unstar" : "star") }
                    }.disabled(busy)
                    Spacer()
                    Button(message.unread ? "设为已读" : "设为未读", systemImage: message.unread ? "envelope.open" : "envelope") {
                        Task { await update(message.unread ? "read" : "unread") }
                    }.disabled(busy)
                    Spacer()
                    Button(message.inbox ? "归档" : "移回收件箱", systemImage: message.inbox ? "archivebox" : "tray") {
                        confirmArchive = true
                    }.disabled(busy)
                    Spacer()
                    Button("回复", systemImage: "arrowshape.turn.up.left") { replying = true }
                        .disabled(message.replyTo == nil || busy)
                }
            }
        }
        .confirmationDialog("确定修改这封邮件？", isPresented: $confirmArchive, titleVisibility: .visible) {
            Button(message.inbox ? "归档" : "移回收件箱") { Task { await update(message.inbox ? "archive" : "unarchive") } }
        }
        .sheet(isPresented: $addingReminder) {
            AgendaEditor(reminder: true, destination: "系统默认提醒列表", title: message.title) { title, start, end, _ in
                try device.create(.reminders, title: title, start: start, end: end)
                reminderSaved = true
            }
        }
        .sheet(isPresented: $replying) { GmailComposer(api: api, reply: message) { sent = true } }
    }

    private func update(_ action: String? = nil) async {
        guard !busy else { return }
        busy = true
        problem = nil
        defer { busy = false }
        do {
            var payload = ["id": message.id]
            payload["action"] = action
            message = try await api.call(action == nil ? .get : .modify, payload)
        } catch { if !Task.isCancelled { problem = GoogleConnections.explain(error) } }
    }

    private func summarize(_ content: String) {
        busy = true
        problem = nil
        Task {
            defer { busy = false }
            do { summary = try await DeviceModel.summarize(message.title + "\n" + content) }
            catch { problem = error.localizedDescription }
        }
    }
}

private struct GmailComposer: View {
    let api: LinkedGoogleAPI
    let reply: GmailItem?
    let sent: () -> Void
    @State private var to = ""
    @State private var subject = ""
    @State private var text = ""
    @State private var preview: GmailPreview?
    @State private var busy = false
    @State private var uncertain = false
    @State private var problem: String?
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        NavigationStack {
            Form {
                if let preview {
                    Section("发送前确认") {
                        LabeledContent("发件人", value: preview.from)
                        LabeledContent("收件人", value: preview.to)
                        Text(preview.subject).font(.headline)
                        Text(preview.body)
                    }
                    if !uncertain {
                        Button("确认发送") { send(preview) }.disabled(busy)
                        Button("返回编辑") { self.preview = nil }.disabled(busy)
                    }
                } else {
                    Section {
                        Text("发件人　" + api.link.email).font(.footnote)
                        if let reply {
                            Text("回复给　" + (reply.replyTo ?? ""))
                            Text(reply.title).font(.headline)
                        } else {
                            TextField("收件人", text: $to).keyboardType(.emailAddress)
                                .textInputAutocapitalization(.never).autocorrectionDisabled()
                            TextField("主题", text: $subject)
                        }
                    }
                    Section("正文") { TextEditor(text: $text).frame(minHeight: 170) }
                    Button("预览邮件") { prepare() }
                        .disabled(busy || (reply == nil && (to.isEmpty || subject.isEmpty)) || text.isEmpty)
                }
                if busy { ProgressView() }
                if let problem { Text(problem).foregroundStyle(.secondary) }
            }
            .disabled(busy)
            .interactiveDismissDisabled(busy || !text.isEmpty)
            .navigationTitle(reply == nil ? "写邮件" : "回复邮件").navigationBarTitleDisplayMode(.inline)
            .toolbar { ToolbarItem(placement: .cancellationAction) { Button("关闭") { dismiss() }.disabled(busy) } }
        }
    }

    private func prepare() {
        busy = true
        problem = nil
        let fields = ["id": reply?.id ?? "", "to": reply?.replyTo ?? to, "subject": subject, "body": text]
        Task {
            defer { busy = false }
            do {
                let result: GmailPreview = try await api.call(.prepare, fields)
                guard result.from == api.link.email, !result.ticket.isEmpty else { throw AgentError.invalidResponse }
                preview = result
            } catch { problem = GoogleConnections.explain(error) }
        }
    }

    private func send(_ preview: GmailPreview) {
        guard !busy, !uncertain else { return }
        busy = true
        problem = nil
        Task {
            defer { busy = false }
            do {
                let _: ConnectorResult = try await api.call(.send, ["ticket": preview.ticket])
                sent()
                dismiss()
            } catch {
                uncertain = true
                problem = "发送结果未确认。请先到「已发送」核对，避免重复发送。"
            }
        }
    }
}

private struct MailLabel: View {
    let item: GmailItem

    var body: some View {
        if let priority = item.priority, let category = item.category {
            HStack(spacing: 8) {
                Label("\(priority)优先级", systemImage: priority == "高" ? "flag.fill" : "flag")
                    .foregroundStyle(priority == "高" ? Color.red : Color.secondary)
                Text(category).foregroundStyle(Color.agentGreen)
            }.font(.caption.weight(.medium))
        }
    }
}

// Resolve a notice only through the currently authenticated account.
struct MailNotificationView: View {
    let target: MailTarget
    @Environment(Account.self) private var account
    @Environment(\.dismiss) private var dismiss
    @State private var device = DeviceConnections()
    @State private var link: GoogleLink?
    @State private var message: GmailItem?
    @State private var problem: String?

    var body: some View {
        NavigationStack {
            Group {
                if let link, let message, account.session?.tag == target.tag {
                    GmailDetail(api: LinkedGoogleAPI(link: link, account: account, tag: target.tag),
                                device: device, message: message)
                } else if let problem { Text(problem).padding() }
                else { ProgressView("正在读取邮件") }
            }
            .toolbar { ToolbarItem(placement: .cancellationAction) { Button("关闭") { dismiss() } } }
        }
        .task {
            guard let api = account.api, let session = account.session, session.tag == target.tag else { return }
            do {
                let accounts: [GoogleLink] = try await api.connector(.accounts, session: session)
                guard let mailbox = accounts.first(where: { $0.id == target.account && $0.kind == .gmail })
                else { throw AgentError.http(404) }
                let linked = LinkedGoogleAPI(link: mailbox, account: account, tag: target.tag)
                message = try await linked.call(.get, ["id": target.message])
                link = mailbox
            } catch { problem = GoogleConnections.explain(error) }
        }
    }
}
