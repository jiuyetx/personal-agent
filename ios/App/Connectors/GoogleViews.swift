import SwiftUI

struct GoogleConnectorView: View {
    let kind: ConnectorKind
    let google: GoogleConnections
    let device: DeviceConnections
    @Environment(Account.self) private var account
    private enum Action { case read, manage, disconnect }
    @State private var action: Action?
    @State private var failure: (title: String, message: String)?
    @State private var remove: GoogleLink?
    @State private var authTask: Task<Void, Never>?

    private var links: [GoogleLink] { google.accounts.filter { $0.kind == kind } }

    var body: some View {
        Group {
            if let tag = account.session?.tag {
                List {
                    Section {
                        HStack(spacing: 14) {
                            ConnectorIcon(kind: kind)
                            VStack(alignment: .leading, spacing: 5) {
                                Text(kind.title).font(.headline)
                                Text(kind.subtitle).font(.subheadline).foregroundStyle(.secondary)
                            }
                        }.padding(.vertical, 8)
                    } footer: {
                        Text("服务端加密保存授权凭据。默认只按请求读取内容。单独开启 Gmail 邮件日报后，服务端会定时读取收件箱并将摘要存入历史对话。")
                    }
                    if !links.isEmpty {
                        Section("已连接的账号") {
                            ForEach(links) { link in
                                let client = LinkedGoogleAPI(link: link, account: account, tag: tag)
                                NavigationLink {
                                    if kind == .gmail {
                                        GoogleMailbox(api: client, device: device)
                                    } else {
                                        GoogleAgenda(api: client)
                                    }
                                } label: {
                                    VStack(alignment: .leading, spacing: 5) {
                                        Text(link.email)
                                        Text(link.canManage ? "可管理" : "只读").font(.caption).foregroundStyle(.secondary)
                                    }
                                }
                                .swipeActions {
                                    Button("断开", role: .destructive) { remove = link }
                                }
                                .contextMenu {
                                    Button("断开连接", role: .destructive) { remove = link }
                                }
                            }
                        }
                    }
                    Section {
                        connectButton(manage: false)
                        connectButton(manage: true)
                    } header: { Text(links.isEmpty ? "选择权限" : "添加账号或重新授权") } footer: {
                        Text(kind == .gmail
                             ? "只读允许搜索和阅读。管理权限可修改邮件和发信。应用提供标星、已读状态和归档操作，每封邮件发送前都需预览确认。"
                             : "只读允许查看你拥有的日历中的活动。管理权限还允许修改活动，当前应用只提供主日历的查看和新建。")
                    }.disabled(action != nil)
                    if action == .disconnect {
                        ProgressView("正在断开账号…")
                    } else if action == nil && google.loading {
                        ProgressView("正在加载账号…")
                    } else if action == nil, let message = google.problem {
                        Section {
                            Text(message).font(.footnote)
                            Button("重新加载") { Task { await google.refresh(account) } }
                        }
                    }
                    if !links.isEmpty {
                        Section {
                            Menu("断开账号") {
                                ForEach(links) { link in
                                    Button(link.email, role: .destructive) { remove = link }
                                }
                            }
                            Link("管理 Google 已授权的服务", destination: URL(string: "https://myaccount.google.com/connections")!)
                        } footer: {
                            Text("断开会删除该连接的服务端凭据。在 Google 侧撤销访问可能同时影响同一账号的其他 Google 连接。")
                        }
                    }
                }
                .id(tag)
                .refreshable { if action == nil { await google.refresh(account) } }
                .navigationTitle(kind.title)
                .navigationBarTitleDisplayMode(.inline)
            } else {
                LoginView(forConnectors: true)
            }
        }
        .task(id: account.session?.tag) { await google.refresh(account) }
        .onDisappear { authTask?.cancel() }
        .alert(failure?.title ?? "", isPresented: Binding(
            get: { failure != nil }, set: { if !$0 { failure = nil } }
        )) { Button("好", role: .cancel) {} } message: {
            Text(failure?.message ?? "")
        }
        .confirmationDialog("断开 \(remove?.email ?? "") 的\(kind.title)？",
            isPresented: Binding(get: { remove != nil }, set: { if !$0 { remove = nil } }),
            titleVisibility: .visible, presenting: remove) { link in
            Button("断开连接", role: .destructive) {
                perform(.disconnect) { try await google.disconnect(link, account: account) }
            }
        }
    }

    private func connectButton(manage: Bool) -> some View {
        let mode: Action = manage ? .manage : .read
        return Button {
            perform(mode) { try await google.authorize(kind, manage: manage, account: account) }
        } label: {
            if action == mode {
                HStack {
                    ProgressView()
                    Text(google.loading ? "正在等待账号加载…" : "正在连接 \(kind.title)…")
                }
            } else {
                Label(manage ? "连接可管理账号" : "连接只读账号",
                      systemImage: manage ? "person.crop.circle.badge.plus" : "eye")
            }
        }
        .accessibilityIdentifier(manage ? "googleConnectManage" : "googleConnectRead")
    }

    private func perform(_ next: Action, _ operation: @escaping @MainActor () async throws -> Void) {
        guard action == nil, let tag = account.session?.tag else { return }
        action = next
        failure = nil
        authTask = Task {
            defer { action = nil; authTask = nil }
            do { try await operation() }
            catch is CancellationError {}
            catch {
                guard !Task.isCancelled, tag == account.session?.tag else { return }
                if error as? AgentError == .http(401) { account.expire(); return }
                if next == .disconnect {
                    failure = ("无法断开 \(kind.title)", GoogleConnections.explain(error))
                } else {
                    failure = ("无法连接 \(kind.title)", GoogleConnections.authorizationError(error))
                }
            }
        }
    }
}

struct GoogleEvent: Decodable, Identifiable, Sendable {
    let id: String
    let title: String
    let start: String
    let end: String
    let location: String
    let allDay: Bool

    var period: String {
        if allDay { return "\(start) · 全天" }
        let parser = ISO8601DateFormatter()
        guard let from = parser.date(from: start), let until = parser.date(from: end), from <= until else { return start }
        return (from..<until).formatted(.interval.month().day().hour().minute())
    }
}

struct GoogleAgenda: View {
    let api: LinkedGoogleAPI
    @State private var events: [GoogleEvent] = []
    @State private var adding = false
    @State private var loading = false
    @State private var notice: String?
    @State private var problem: String?
    @State private var window = AgendaWindow.week()
    @State private var next = ""

    var body: some View {
        List {
            Section {
                Text(api.link.email).font(.footnote).foregroundStyle(.secondary)
                if api.link.canManage {
                    Button { adding = true } label: { Label("新建日程", systemImage: "plus.circle") }
                }
            }
            if let notice { Text(notice).foregroundStyle(Color.agentGreen) }
            if let problem { Text(problem).foregroundStyle(.secondary) }
            Section("主日历 · 未来七天") {
                if events.isEmpty && !loading && problem == nil { Text("暂无活动").foregroundStyle(.secondary) }
                ForEach(events) { event in
                    VStack(alignment: .leading, spacing: 7) {
                        Text(event.title.isEmpty ? "未命名日程" : event.title).font(.headline)
                        Text(event.period).font(.subheadline)
                        if !event.location.isEmpty { Text(event.location).font(.caption).foregroundStyle(.secondary) }
                    }.padding(.vertical, 5)
                }
                if loading { ProgressView() }
                else if !next.isEmpty { Button("加载更多") { Task { await load(more: true) } } }
            }
        }
        .navigationTitle("Google 日历").navigationBarTitleDisplayMode(.inline)
        .task { await load() }
        .refreshable { await load() }
        .sheet(isPresented: $adding, onDismiss: { Task { await load() } }) {
            AgendaEditor(reminder: false, destination: " \(api.link.email) 的 Google 主日历") { title, start, end, id in
                do {
                    let result: ConnectorResult = try await api.call(.createEvent, [
                        "subject": title, "start": start.ISO8601Format(), "end": end.ISO8601Format(), "id": id
                    ])
                    guard result.id == id else { throw AgentError.invalidResponse }
                    notice = "日程已保存到 Google 主日历。"
                } catch {
                    throw AgentError.unavailable(GoogleConnections.explain(error))
                }
            }
        }
    }

    private func load(more: Bool = false) async {
        guard !loading else { return }
        loading = true
        defer { loading = false }
        if !more { window = .week(); next = "" }
        problem = nil
        do {
            let page: ConnectorPage<GoogleEvent> = try await api.call(.events, [
                "start": window.start.ISO8601Format(), "end": window.end.ISO8601Format(), "page": next
            ])
            events = (more ? events : []) + page.items
            next = page.next
        } catch { if !Task.isCancelled { problem = GoogleConnections.explain(error) } }
    }
}

struct ConnectionPromptView: View {
    @Environment(Account.self) private var account
    @Environment(\.dismiss) private var dismiss
    @State private var google = GoogleConnections()
    @State private var operation: Task<Void, Never>?
    @State private var problem: String?
    @State private var linked: GoogleLink?
    let request: ChatStream.ConnectionRequest
    var restoresDigest = false
    let completed: (GoogleLink) async throws -> Bool

    private var kind: ConnectorKind { request.kind == "gmail" ? .gmail : .calendar }
    private var manage: Bool { request.mode == "manage" }

    var body: some View {
        NavigationStack {
            ScrollView {
                VStack(spacing: 18) {
                    ConnectorIcon(kind: kind, size: 62)
                    Text(request.reason == "expired" ? "重新连接 \(kind.title)" : "连接 \(kind.title)")
                        .font(.title2.bold())
                    Text(explanation).foregroundStyle(.secondary).multilineTextAlignment(.center)
                    if let problem {
                        Text(problem).font(.subheadline).foregroundStyle(.secondary)
                    }
                    Button(buttonTitle, action: authorize)
                        .buttonStyle(.borderedProminent).disabled(operation != nil)
                        .accessibilityIdentifier("authorizeRequiredConnector")
                }.padding(24).frame(maxWidth: 420).frame(maxWidth: .infinity)
            }
            .toolbar { Button("稍后处理") { dismiss() } }
            .navigationBarTitleDisplayMode(.inline)
        }
        .presentationDetents([.medium, .large])
        .onDisappear { operation?.cancel() }
    }

    private var buttonTitle: String {
        if operation != nil { return linked == nil ? "正在等待 Google…" : "正在恢复任务…" }
        if restoresDigest { return linked == nil ? "授权并重新开启日报" : "重试开启日报" }
        return "使用 Google 授权"
    }

    private var explanation: String {
        if restoresDigest {
            return "重新授权并开启每日读取后，Agent 会在北京时间 08:30 整理该邮箱的收件箱。"
        }
        if manage {
            return "此任务需要管理权限才能准备操作。发送邮件或新建日程前，仍会请你查看并确认。"
        }
        return request.resume
            ? "只申请读取权限。授权成功后，Agent 将继续刚才的任务。"
            : "只申请读取权限。授权完成后可回到原任务查看状态。"
    }

    private func authorize() {
        guard operation == nil, let tag = account.session?.tag else { return }
        problem = nil
        operation = Task {
            defer { operation = nil }
            do {
                let link: GoogleLink
                if let linked { link = linked }
                else { link = try await google.authorize(kind, manage: manage, account: account) }
                try Task.checkCancellation()
                guard account.session?.tag == tag else { return }
                guard request.account == nil || request.account == link.id else {
                    problem = "已连接另一个账号。请选择原来的 Google 账号以继续。"
                    return
                }
                linked = link
                if try await completed(link) { dismiss() }
                else { problem = "连接成功，原任务状态已变化。请返回对话查看。" }
            } catch is CancellationError {
            } catch AgentError.http(401) {
                if account.session?.tag == tag { account.expire() }
            } catch {
                if !Task.isCancelled {
                    problem = linked != nil && restoresDigest ? "授权已完成。日报暂未恢复，可以重试。" : GoogleConnections.authorizationError(error)
                }
            }
        }
    }
}
