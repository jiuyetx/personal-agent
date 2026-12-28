import SwiftUI
import WidgetKit

struct HomeView: View {
    @Environment(Account.self) private var account
    @Environment(\.scenePhase) private var phase
    @AppStorage(OpenDelegationIntent.requestKey) private var shortcutRequested = false
    @State private var model = ChatViewModel()
    @State private var tab: Tab = .today
    @State private var sheet: Panel?
    @State private var confirmClear = false
    @State private var historyAfterLogin = false
    @State private var pendingConversation: String?
    @State private var pendingPrompt: String?
    @State private var pendingReview: String?
    @State private var reloadID = 0
    @State private var chatActions: [PendingAction] = []
    @State private var pendingLibraryDraft: LibraryDraft?

    private enum Tab { case today, chat, progress }
    private enum Panel: Identifiable {
        case login, settings, history, tasks, actions, goals, connectors, memory, library, saveArtifact
        case connect(ChatStream.ConnectionRequest), restartDigest(String)
        case review(String), workflow(String)

        var id: String {
            switch self {
            case .login: "login"
            case .settings: "settings"
            case .history: "history"
            case .tasks: "tasks"
            case .actions: "actions"
            case .goals: "goals"
            case .connectors: "connectors"
            case .memory: "memory"
            case .library: "library"
            case .saveArtifact: "saveArtifact"
            case .connect(let request): "connect-" + request.kind
            case .restartDigest(let id): "restart-digest-" + id
            case .review(let id): "review-" + id
            case .workflow(let id): "workflow-" + id
            }
        }
    }

    private var signedIn: Bool { account.session != nil }

    var body: some View {
        TabView(selection: $tab) {
            NavigationStack {
                Group {
                    if let api = account.api, let session = account.session {
                        TodayView(api: api, session: session, reloadID: reloadID, select: openConversation,
                                  review: { sheet = .review($0) }, workflow: { sheet = .workflow($0) },
                                  openTasks: { sheet = .tasks }, suggest: startDelegation,
                                  reconnect: { sheet = .restartDigest($0) })
                            .id(session.tag)
                    } else {
                        ContentUnavailableView {
                            Label("有什么想持续交给 Agent？", systemImage: "sun.max")
                        } description: {
                            Text("可以从整理重要邮件、追踪一件事，或准备明天的日程开始。")
                        } actions: {
                            Button("开始对话") { tab = .chat }.buttonStyle(.borderedProminent)
                        }
                    }
                }
                .navigationTitle("今日")
                .toolbar { commonToolbar }
            }
            .tabItem { Label("今日", systemImage: "sun.max") }
            .tag(Tab.today)

            NavigationStack {
                ChatView(model: model, signIn: showLogin, history: showHistory,
                         actions: chatActions, review: { sheet = .review($0) },
                         connect: { sheet = .connect($0) },
                         saveArtifact: signedIn ? { draft in
                             pendingLibraryDraft = draft
                             sheet = .saveArtifact
                         } : nil)
                    .navigationTitle("Personal Agent")
                    .navigationBarTitleDisplayMode(.inline)
                    .toolbar {
                        commonToolbar
                        ToolbarItem(placement: .topBarTrailing) {
                            if signedIn {
                                Button("新建对话", systemImage: "square.and.pencil", action: newChat)
                                    .disabled(model.busy).accessibilityIdentifier("newChat")
                            }
                        }
                    }
            }
            .tabItem { Label("对话", systemImage: "bubble") }
            .tag(Tab.chat)

            NavigationStack {
                Group {
                    if let api = account.api, let session = account.session {
                        ProgressViewPage(api: api, session: session, reloadID: reloadID,
                                         openWorkflow: { sheet = .workflow($0) }, openTasks: { sheet = .tasks },
                                         openGoals: { sheet = .goals }, openActions: { sheet = .actions },
                                         delegate: startDelegation)
                            .id(session.tag)
                    } else {
                        ContentUnavailableView {
                            Label("还没有委托", systemImage: "list.bullet.rectangle")
                        } description: {
                            Text("交给 Agent 的工作会在这里更新进度。")
                        } actions: {
                            Button("开始对话") { tab = .chat }.buttonStyle(.borderedProminent)
                        }
                    }
                }
                .navigationTitle("进展")
                .toolbar { commonToolbar }
            }
            .tabItem { Label("进展", systemImage: "list.bullet.rectangle") }
            .tag(Tab.progress)
        }
        .tint(Color.agentGreen)
        .onOpenURL { url in
            if url.scheme == "personalagent", url.path.isEmpty {
                if url.host == "today" { tab = .today }
                if url.host == "chat" { tab = .chat }
            }
            if let id = Self.targetID(from: url, host: "conversation") { pendingConversation = id }
            if let id = Self.targetID(from: url, host: "action") {
                pendingReview = id
                if signedIn { openPendingReview() }
                else { showLogin() }
            }
        }
        .onChange(of: shortcutRequested, initial: true) { _, requested in
            if requested {
                shortcutRequested = false
                tab = .chat
            }
        }
        .onChange(of: pendingConversation) { _, id in
            if id != nil { openPendingConversation() }
        }
        .onChange(of: account.session?.tag, initial: true) { previous, current in
            model.stop()
            TodayWidgetSnapshot.write(nil)
            WidgetCenter.shared.reloadTimelines(ofKind: TodayWidgetSnapshot.widget)
            let draft = previous == nil ? model.draft : ""
            model = ChatViewModel(api: account.api, session: account.session)
            model.draft = draft
            chatActions = []
            if previous != nil {
                sheet = nil
                pendingPrompt = nil
                pendingConversation = nil
                pendingReview = nil
                pendingLibraryDraft = nil
            }
            if sheet?.id == "login" && current != nil { sheet = nil }
            openPendingConversation()
            reloadID += 1
        }
        .onChange(of: model.busy) { _, busy in
            if !busy {
                reloadID += 1
                openPendingConversation()
            }
        }
        .onChange(of: tab) { reloadID += 1 }
        .onChange(of: phase) { if phase == .active { reloadID += 1 } }
        .task(id: reloadID) { await loadChatActions() }
        .confirmationDialog("放弃当前草稿并新建对话？", isPresented: $confirmClear, titleVisibility: .visible) {
            Button("新建对话", role: .destructive) { clearChat() }
            Button("保留草稿", role: .cancel) { pendingPrompt = nil }
        }
        .sheet(item: $sheet, onDismiss: {
            if historyAfterLogin && signedIn { sheet = .history }
            historyAfterLogin = false
            if signedIn { openPendingReview() }
            reloadID += 1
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
            case .connectors:
                NavigationStack {
                    ConnectorCenter().toolbar { Button("完成") { sheet = nil } }
                }
            default:
                if let api = account.api, let session = account.session {
                    switch panel {
                    case .history: HistoryView(api: api, session: session, select: openConversation)
                    case .tasks: TasksView(api: api, session: session, select: openConversation)
                    case .actions: ActionsView(api: api, session: session)
                    case .goals: GoalsView(api: api, session: session)
                    case .review(let id): ActionReviewView(api: api, session: session, id: id)
                    case .workflow(let id): WorkflowDetailView(api: api, session: session, id: id)
                    case .memory: MemoryView(api: api, session: session, openSource: openConversation)
                    case .library: LibraryView(api: api, session: session, openConversation: openConversation)
                    case .saveArtifact:
                        if let pendingLibraryDraft { KnowledgeEditor(api: api, session: session, source: pendingLibraryDraft) }
                    case .restartDigest(let id):
                        ConnectionPromptView(request: .init(kind: "gmail", mode: "read", account: id,
                                                           reason: "expired", resume: true), restoresDigest: true) { link in
                            guard account.session?.tag == session.tag, link.id == id else { return false }
                            let digest: MailDigestStatus = try await api.connector(.digest, session: session,
                                fields: ["account": link.id, "action": "on"])
                            guard digest.enabled else { throw AgentError.unavailable("暂未能开启日报，请重试。") }
                            return true
                        }
                    case .connect(let request):
                        ConnectionPromptView(request: request) { link in
                            if model.connectionRequest == request {
                                return model.resumeAfterConnection(link)
                            }
                            return request.account == nil || request.account == link.id
                        }
                    default: EmptyView()
                    }
                }
            }
        }
        .environment(\.mailDigestTarget, $pendingConversation)
    }

    @ToolbarContentBuilder
    private var commonToolbar: some ToolbarContent {
        ToolbarItem(placement: .topBarLeading) {
            Menu {
                Button("历史记录", systemImage: "clock.arrow.circlepath", action: showHistory)
                    .disabled(model.busy)
                if signedIn {
                    Button("资料库", systemImage: "tray") { sheet = .library }
                    Button("记忆与隐私", systemImage: "brain") { sheet = .memory }
                }
                Button("设置", systemImage: "gearshape") { sheet = .settings }
            } label: {
                Label("菜单", systemImage: "line.3.horizontal").labelStyle(.iconOnly)
            }.accessibilityIdentifier("chatMenu")
        }
        if !signedIn {
            ToolbarItem(placement: .topBarTrailing) {
                if account.busy { ProgressView() }
                else { Button("登录", action: showLogin).accessibilityIdentifier("login") }
            }
        }
    }

    private func showLogin() { sheet = .login }

    private func showHistory() {
        if signedIn { sheet = .history }
        else { historyAfterLogin = true; showLogin() }
    }

    private func startDelegation(_ prompt: String) {
        tab = .chat
        guard !model.busy else { return }
        pendingPrompt = prompt
        newChat()
    }

    private func newChat() {
        if model.draft.isEmpty { clearChat() }
        else { confirmClear = true }
    }

    private func clearChat() {
        model.clear()
        if let pendingPrompt { model.draft = pendingPrompt }
        pendingPrompt = nil
        chatActions = []
    }

    private func openConversation(_ id: String) {
        guard Webchat.isID(id) else { return }
        if pendingConversation == id { openPendingConversation() }
        else { pendingConversation = id }
    }

    private static func targetID(from url: URL, host: String) -> String? {
        guard url.scheme == "personalagent",
              let parts = URLComponents(url: url, resolvingAgainstBaseURL: false),
              parts.host == host else { return nil }
        let id = parts.path.split(separator: "/").first.map(String.init) ?? ""
        return Webchat.isID(id) ? id : nil
    }

    private func openPendingConversation() {
        guard let id = pendingConversation, signedIn, !model.busy, account.api != nil else { return }
        pendingConversation = nil
        historyAfterLogin = false
        sheet = nil
        tab = .chat
        chatActions = []
        let current = model
        Task { await current.open(id) }
    }

    private func openPendingReview() {
        guard signedIn, let id = pendingReview else { return }
        pendingReview = nil
        tab = .today
        sheet = .review(id)
    }

    private func loadChatActions() async {
        guard signedIn, let id = model.conversationID, let api = account.api, let session = account.session else { return }
        do {
            let actions = try await api.actions(session)
            guard !Task.isCancelled, model.conversationID == id, account.session?.tag == session.tag else { return }
            chatActions = actions.filter { $0.source == id && $0.isPending }
        } catch AgentError.http(401) {
            if !Task.isCancelled, account.session?.tag == session.tag { account.expire() }
        } catch {}
    }
}

private struct SettingsView: View {
    @Environment(Account.self) private var account
    @Environment(\.dismiss) private var dismiss
    @State private var confirmLogout = false
    @AppStorage(TodayWidgetSnapshot.preference) private var widgetEnabled = false

    var body: some View {
        NavigationStack {
            Form {
                Section("账号") {
                    if account.session != nil {
                        Button("退出登录", role: .destructive) { confirmLogout = true }.disabled(account.busy)
                    } else {
                        NavigationLink("登录 Personal Agent") { LoginView() }
                    }
                    if let problem = account.problem { Text(problem).font(.footnote).foregroundStyle(.secondary) }
                }
                Section {
                    NavigationLink { ConnectorCenter() } label: {
                        Label("已连接的应用", systemImage: "puzzlepiece.extension")
                            .accessibilityIdentifier("connectors")
                    }
                }
                Section("通知与隐私") {
                    Toggle("在小组件中显示数量", isOn: $widgetEnabled)
                        .onChange(of: widgetEnabled) {
                            if !widgetEnabled {
                                TodayWidgetSnapshot.write(nil)
                                WidgetCenter.shared.reloadTimelines(ofKind: TodayWidgetSnapshot.widget)
                            }
                        }
                    Text("开启后，小组件只显示今日交付和待确认数量。数量在打开 App 刷新后更新。")
                        .font(.footnote).foregroundStyle(.secondary)
                    if let url = URL(string: UIApplication.openSettingsURLString) {
                        Link("iOS 通知与权限", destination: url)
                    }
                    Text("对话保存在当前云端账号。连接权限可在对应应用中撤销。")
                        .font(.footnote).foregroundStyle(.secondary)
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
