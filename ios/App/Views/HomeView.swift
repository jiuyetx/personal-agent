import SwiftUI

struct HomeView: View {
    @Environment(Account.self) private var account
    @State private var model = ChatViewModel()
    @State private var sheet: Panel?
    @State private var showConnectors = false
    @State private var confirmClear = false
    @State private var historyAfterLogin = false
    @State private var pendingConversation: String?

    private enum Panel: String, Identifiable {
        case login, settings, history, today, tasks, actions, goals, rules
        var id: String { rawValue }
    }

    private var signedIn: Bool { account.session != nil }

    var body: some View {
        NavigationStack {
            ChatView(model: model, signIn: { showLogin() }, history: { showHistory() },
                     connectors: { showConnectors = true })
                .safeAreaInset(edge: .top, spacing: 0) { header }
                .toolbar(.hidden, for: .navigationBar)
                .navigationDestination(isPresented: $showConnectors) { ConnectorCenter() }
                .confirmationDialog("放弃当前草稿并新建对话？", isPresented: $confirmClear, titleVisibility: .visible) {
                    Button("新建对话", role: .destructive) { model.clear() }
                }
        }
        .onOpenURL { url in
            if let id = Self.conversationID(from: url) { pendingConversation = id }
        }
        .onChange(of: pendingConversation) { _, id in
            if id != nil { openPendingConversation() }
        }
        .onChange(of: account.session?.tag, initial: true) { previous, current in
            model.stop()
            // Keep only the unsigned draft. A previous account's data never carries over.
            let draft = previous == nil ? model.draft : ""
            model = ChatViewModel(api: account.api, session: account.session)
            model.draft = draft
            if sheet == .login && current != nil { sheet = nil }
            if sheet == .history && current == nil { sheet = nil }
            openPendingConversation()
        }
        .onChange(of: model.busy) { _, busy in
            if !busy { openPendingConversation() }
        }
        .sheet(item: $sheet, onDismiss: {
            if historyAfterLogin && signedIn { sheet = .history }
            historyAfterLogin = false
        }) { panel in
            switch panel {
            case .login:
                NavigationStack {
                    LoginView()
                        .toolbar {
                            ToolbarItem(placement: .cancellationAction) {
                                Button("关闭", systemImage: "xmark") { sheet = nil }
                                    .accessibilityIdentifier("closeLogin")
                            }
                        }
                }.presentationDetents([.height(500), .large]).presentationDragIndicator(.visible)
            case .settings: SettingsView()
            case .history:
                if let api = account.api, let session = account.session {
                    HistoryView(api: api, session: session) { id in
                        let current = model
                        Task { await current.open(id) }
                    }
                }
            case .today:
                if let api = account.api, let session = account.session {
                    TodayView(api: api, session: session, select: { id in
                        let current = model
                        Task { await current.open(id) }
                    }, openTasks: { sheet = .tasks }, openActions: { sheet = .actions })
                }
            case .tasks:
                if let api = account.api, let session = account.session {
                    TasksView(api: api, session: session) { id in
                        let current = model
                        Task { await current.open(id) }
                    }
                }
            case .actions:
                if let api = account.api, let session = account.session {
                    ActionsView(api: api, session: session)
                }
            case .goals:
                if let api = account.api, let session = account.session {
                    GoalsView(api: api, session: session)
                }
            case .rules:
                if let api = account.api, let session = account.session {
                    MailRulesView(api: api, session: session)
                }
            }
        }
        .environment(\.mailDigestTarget, $pendingConversation)
    }

    private var header: some View {
        ZStack {
            HStack(spacing: 8) {
                Image("Brand").resizable().frame(width: 25, height: 25).accessibilityHidden(true)
                Text("Personal Agent").font(.system(.headline, design: .rounded)).lineLimit(1).minimumScaleFactor(0.72)
            }.padding(.horizontal, 72)
            HStack {
                Menu {
                    Button("新建对话", systemImage: "square.and.pencil") { newChat() }
                        .disabled(model.busy)
                    Button("今日", systemImage: "sun.max") { sheet = signedIn ? .today : .login }
                    Button("定时任务", systemImage: "calendar.badge.clock") { sheet = signedIn ? .tasks : .login }
                    Button("待确认操作", systemImage: "checkmark.shield") { sheet = signedIn ? .actions : .login }
                    Button("长期目标", systemImage: "target") { sheet = signedIn ? .goals : .login }
                    Button("邮件分类规则", systemImage: "line.3.horizontal.decrease.circle") { sheet = signedIn ? .rules : .login }
                    Button("历史记录", systemImage: "clock.arrow.circlepath") { showHistory() }
                        .disabled(model.busy)
                    Divider()
                    Button("连接器", systemImage: "puzzlepiece.extension") { showConnectors = true }
                    Button("设置", systemImage: "gearshape") { sheet = .settings }
                } label: {
                    Image(systemName: "line.3.horizontal").font(.system(size: 19, weight: .medium))
                        .frame(width: 44, height: 44).background(.background, in: Circle())
                }
                .foregroundStyle(.primary)
                .accessibilityLabel("菜单").accessibilityIdentifier("chatMenu")
                Spacer()
                if signedIn {
                    Button { newChat() } label: {
                        Image(systemName: "square.and.pencil").font(.system(size: 19, weight: .medium))
                            .frame(width: 44, height: 44).background(.background, in: Circle())
                    }.foregroundStyle(.primary).disabled(model.busy)
                        .accessibilityLabel("新建对话").accessibilityIdentifier("newChat")
                } else if account.busy {
                    ProgressView().frame(width: 56)
                } else {
                    Button("登录") { showLogin() }
                        .font(.subheadline.weight(.semibold))
                        .padding(.horizontal, 17).frame(height: 40)
                        .background(.background, in: Capsule()).accessibilityIdentifier("login")
                }
            }
        }
        .padding(.horizontal, 20).padding(.vertical, 9)
    }

    private func showLogin() { sheet = .login }

    private func showHistory() {
        if signedIn { sheet = .history }
        else { historyAfterLogin = true; showLogin() }
    }

    private func newChat() {
        if model.draft.isEmpty { model.clear() }
        else { confirmClear = true }
    }

    // personalagent://conversation/<id> — the route Bark notices link to.
    private static func conversationID(from url: URL) -> String? {
        guard url.scheme == "personalagent",
              let parts = URLComponents(url: url, resolvingAgainstBaseURL: false),
              parts.host == "conversation" else { return nil }
        let id = parts.path.split(separator: "/").first.map(String.init) ?? ""
        return Webchat.isID(id) ? id : nil
    }

    // A push may arrive before login finishes or while a reply is generating;
    // keep the target until the chat view can accept it.
    private func openPendingConversation() {
        guard let id = pendingConversation, signedIn, !model.busy, account.api != nil else { return }
        pendingConversation = nil
        showConnectors = false
        historyAfterLogin = false
        sheet = nil
        Task { await model.open(id) }
    }
}

private struct SettingsView: View {
    @Environment(Account.self) private var account
    @Environment(\.dismiss) private var dismiss
    @State private var confirmLogout = false

    var body: some View {
        NavigationStack {
            Form {
                Section("账号") {
                    LabeledContent("云端服务", value: account.api?.endpoint.origin.host() ?? "未配置")
                    if account.session != nil {
                        Button("退出登录", role: .destructive) { confirmLogout = true }.disabled(account.busy)
                    } else {
                        NavigationLink("登录 Personal Agent") { LoginView() }
                    }
                    if let problem = account.problem { Text(problem).font(.footnote).foregroundStyle(.secondary) }
                }
                Section {
                    NavigationLink { ConnectorCenter() } label: {
                        Label("连接器", systemImage: "puzzlepiece.extension")
                    }
                } footer: {
                    Text("发送的消息和回复保存在当前云端账号。登录不会自动授予邮箱、日历、提醒事项或健康数据的访问权限。")
                }
            }
            .navigationTitle("设置")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { Button("完成") { dismiss() } }
            .onChange(of: account.session?.tag) { if account.session != nil { dismiss() } }
            .confirmationDialog("退出登录并清空当前窗口？云端历史记录会保留。", isPresented: $confirmLogout, titleVisibility: .visible) {
                Button("退出登录", role: .destructive) { Task { await account.logout() } }
            }
        }
    }
}
