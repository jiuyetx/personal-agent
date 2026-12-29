import SwiftUI
import WidgetKit

struct HomeView: View {
    @Environment(Account.self) private var account
    @Environment(\.scenePhase) private var phase
    @AppStorage(OpenDelegationIntent.requestKey) private var shortcutRequested = false
    @AppStorage(TodayWidgetSnapshot.preference) private var widgetEnabled = false
    @State private var model = ChatViewModel()
    @State private var sheet: Panel?
    @State private var panelAfterSettings: Panel?
    @State private var pendingConversation: String?
    @State private var pendingReview: String?
    @State private var activity: [FeedItem] = []
    @State private var reloadID = 0

    private enum Panel: Identifiable {
        case login, settings, search, tasks, memory, library
        case saveArtifact(LibraryDraft)
        case connect(ChatStream.ConnectionRequest)
        case review(String), workflow(String)

        var id: String {
            switch self {
            case .login: "login"
            case .settings: "settings"
            case .search: "search"
            case .tasks: "tasks"
            case .memory: "memory"
            case .library: "library"
            case .saveArtifact: "saveArtifact"
            case .connect(let request): "connect-" + request.kind
            case .review(let id): "review-" + id
            case .workflow(let id): "workflow-" + id
            }
        }
    }

    private struct Refresh: Equatable {
        let active: Bool
        let tag: String?
        let revision: Int
    }

    var body: some View {
        NavigationStack {
            ChatView(model: model, signIn: showLogin,
                     search: { openSignedIn(.search) }, library: { openSignedIn(.library) },
                     activity: activity, openTasks: { openSignedIn(.tasks) },
                     review: { sheet = .review($0) }, workflow: { sheet = .workflow($0) },
                     connect: { sheet = .connect($0) },
                     saveArtifact: account.session != nil ? { sheet = .saveArtifact($0) } : nil)
                .id(account.session?.tag)
                .navigationTitle("Personal Agent")
                .navigationBarTitleDisplayMode(.inline)
                .toolbar {
                    ToolbarItem(placement: .topBarTrailing) {
                        Button("设置", systemImage: "gearshape") { sheet = .settings }
                            .accessibilityIdentifier("settings")
                    }
                    if account.session == nil {
                        ToolbarItem(placement: .topBarLeading) {
                            if account.busy { ProgressView() }
                            else { Button("登录", action: showLogin).accessibilityIdentifier("login") }
                        }
                    }
                }
        }
        .tint(Color.agentGreen)
        .onOpenURL(perform: route)
        .onChange(of: shortcutRequested, initial: true) { _, requested in
            if requested {
                shortcutRequested = false
                returnToChat()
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
            activity = []
            if previous != nil {
                sheet = nil
                pendingConversation = nil
                pendingReview = nil
                panelAfterSettings = nil
            }
            if sheet?.id == "login" && current != nil { sheet = nil }
            openPendingConversation()
        }
        .onChange(of: model.generating) { _, generating in
            if !generating { reloadID += 1 }
        }
        .onChange(of: widgetEnabled) { reloadID += 1 }
        .task(id: Refresh(active: phase == .active, tag: account.session?.tag, revision: reloadID)) {
            guard phase == .active, account.session != nil else { return }
            repeat {
                openPendingConversation()
                await model.sync()
                await updateActivity()
                do { try await Task.sleep(for: .seconds(15)) }
                catch { return }
            } while !Task.isCancelled
        }
        .sheet(item: $sheet, onDismiss: finishSheet) { panel in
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
                }
                .presentationDetents([.height(500), .large])
                .presentationDragIndicator(.visible)
            case .settings:
                SettingsView {
                    panelAfterSettings = .memory
                    sheet = nil
                }
            default:
                if let api = account.api, let session = account.session {
                    switch panel {
                    case .search: ConversationSearchView(api: api, session: session, select: openMatch)
                    case .tasks: TasksView(api: api, session: session, select: openConversation)
                    case .review(let id): ActionReviewView(api: api, session: session, id: id)
                    case .workflow(let id): WorkflowDetailView(api: api, session: session, id: id)
                    case .memory: MemoryView(api: api, session: session, openSource: openConversation)
                    case .library: LibraryView(api: api, session: session, openConversation: openConversation)
                    case .saveArtifact(let draft): KnowledgeEditor(api: api, session: session, source: draft)
                    case .connect(let request):
                        ConnectionPromptView(request: request) { link in
                            if model.connectionRequest == request { return model.resumeAfterConnection(link) }
                            return request.account == nil || request.account == link.id
                        }
                    default: EmptyView()
                    }
                }
            }
        }
        .environment(\.mailDigestTarget, $pendingConversation)
    }

    private func showLogin() { sheet = .login }

    private func openSignedIn(_ panel: Panel) {
        if account.session == nil { showLogin() }
        else { sheet = panel }
    }

    private func returnToChat() {
        if sheet?.id != "login" { sheet = nil }
        let current = model
        Task { await current.sync(reset: true) }
    }

    private func route(_ url: URL) {
        guard url.scheme == "personalagent" else { return }
        if url.path.isEmpty && ["chat", "today"].contains(url.host ?? "") {
            returnToChat()
        } else if let id = url.path.split(separator: "/").first.map(String.init), Webchat.isID(id) {
            if url.host == "conversation" {
                pendingConversation = id
                if account.session == nil { showLogin() }
            } else if url.host == "action" {
                if account.session == nil {
                    pendingReview = id
                    showLogin()
                } else {
                    sheet = .review(id)
                }
            }
        }
    }

    private func finishSheet() {
        if let panelAfterSettings {
            self.panelAfterSettings = nil
            sheet = panelAfterSettings
        } else if account.session != nil, let pendingReview {
            self.pendingReview = nil
            sheet = .review(pendingReview)
        }
        reloadID += 1
    }

    private func openConversation(_ id: String) {
        pendingConversation = id
    }

    private func openPendingConversation() {
        guard let id = pendingConversation, account.session != nil, !model.busy else { return }
        pendingConversation = nil
        sheet = nil
        let current = model
        Task { await current.locate(id) }
    }

    private func openMatch(_ hit: ConversationMatch) {
        sheet = nil
        let current = model
        Task { await current.locate(hit.conversationId, revision: hit.revision) }
    }

    private func updateActivity() async {
        guard let api = account.api, let session = account.session else { return }
        do {
            let feed = try await api.feed(session)
            guard !Task.isCancelled, account.session?.tag == session.tag else { return }
            activity = feed.filter { !$0.read && ["suggestion", "schedule_issue"].contains($0.kind) }
            if widgetEnabled {
                let pending = feed.filter { $0.kind == "approval" }.count
                let deliveries = feed.filter {
                    ["digest", "workflow", "delivery"].contains($0.kind) && !$0.read &&
                        Calendar.current.isDateInToday(Date(timeIntervalSince1970: TimeInterval($0.at)))
                }.count
                let snapshot = TodayWidgetSnapshot.read()
                if snapshot?.pending != pending || snapshot?.deliveries != deliveries ||
                    Date.now.timeIntervalSince(snapshot?.recordedAt ?? .distantPast) > 1800 {
                    TodayWidgetSnapshot.write(.init(pending: pending, deliveries: deliveries, recordedAt: .now))
                    WidgetCenter.shared.reloadTimelines(ofKind: TodayWidgetSnapshot.widget)
                }
            }
        } catch AgentError.http(401) {
            if !Task.isCancelled, account.session?.tag == session.tag { account.expire() }
        } catch {}
    }
}

struct SettingsView: View {
    let openMemory: () -> Void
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
                    if account.session != nil {
                        Button("记忆与隐私", systemImage: "brain", action: openMemory)
                    }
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
