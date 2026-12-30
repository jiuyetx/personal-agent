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
        .onChange(of: AgentPush.shared.destination, initial: true) { _, destination in
            if destination != nil { openPushLocation() }
        }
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
            openPushLocation()
        }
        .onChange(of: model.generating) { _, generating in
            if !generating { reloadID += 1 }
        }
        .onChange(of: AgentPush.shared.deliveryVersion) { reloadID += 1 }
        .onChange(of: widgetEnabled) { reloadID += 1 }
        .task(id: Refresh(active: phase == .active, tag: account.session?.tag, revision: reloadID)) {
            guard phase == .active, account.session != nil else { return }
            repeat {
                openPendingConversation()
                openPushLocation()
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
                if let location = PushLocation(deliveryURL: url) {
                    AgentPush.shared.destination = location
                } else {
                    pendingConversation = id
                }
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

    private func openPushLocation() {
        guard let location = AgentPush.shared.destination, !model.busy else { return }
        if account.session == nil {
            if !account.busy { showLogin() }
            return
        }
        AgentPush.shared.destination = nil
        sheet = nil
        let current = model
        Task { await current.locate(location.target, revision: location.revision) }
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
            let deliveredIssues = Set(model.items.compactMap { $0.followup?.targetKind == "schedule" ? $0.followup?.target : nil })
            activity = feed.filter { !$0.read && $0.kind == "schedule_issue" && !deliveredIssues.contains($0.target) }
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
                        NavigationLink("主动跟进与通知") { FollowupSettingsView() }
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

struct FollowupSettingsView: View {
    @Environment(Account.self) private var account
    @AppStorage(AgentPush.preference) private var pushOptIn = ""
    @State private var settings: FollowupSettings?
    @State private var links: [GoogleLink] = []
    @State private var pushAvailable = false
    @State private var barkAvailable = false
    @State private var busy = false
    @State private var problem: String?

    var body: some View {
        Form {
            Section("主动跟进") {
                if let settings {
                    accountPicker("重要邮件", kind: "gmail", selected: settings.gmail)
                    accountPicker("面试准备与日程冲突", kind: "calendar", selected: settings.calendar)
                    Text("选中账号后，Agent 会在后台读取对应账号的未读重要邮件或近期日程，并把值得处理的事项发到对话。")
                        .font(.footnote).foregroundStyle(.secondary)
                } else if busy { ProgressView() }
            }
            Section("通知") {
                Button(pushOptIn == account.session?.tag ? "关闭 Agent 推送" : "开启 Agent 推送") {
                    let willEnable = pushOptIn != account.session?.tag
                    Task { await change { try await AgentPush.shared.setEnabled(willEnable, account: account) } }
                }
                .disabled(busy || !pushAvailable)
                .accessibilityIdentifier("toggleAgentPush")
                if !pushAvailable && !busy {
                    Text(barkAvailable ? "工作完成后，服务端会通过 Bark 提醒你。打开对话可查看成果。" : "服务端尚未启用 APNs。任务交付仍会出现在对话中。")
                        .font(.footnote).foregroundStyle(.secondary)
                }
                if let error = AgentPush.shared.error { Text(error).font(.footnote).foregroundStyle(.secondary) }
                if let settings, settings.quietStart >= 0, settings.quietEnd >= 0 {
                    Text("免打扰（北京时间） " + format(settings.quietStart) + "–" + format(settings.quietEnd))
                }
                Text("可在对话里说「22:00 到 08:00 免打扰」或「关闭免打扰」。锁屏通知只显示有新进展。")
                    .font(.footnote).foregroundStyle(.secondary)
            }
            if let problem {
                Section { Text(problem).font(.footnote).foregroundStyle(.secondary) }
            }
        }
        .navigationTitle("主动跟进与通知")
        .navigationBarTitleDisplayMode(.inline)
        .task { await change(load) }
        .refreshable { await change(load) }
    }

    private func accountPicker(_ label: String, kind: String, selected: String) -> some View {
        let matching = links.filter { $0.kind.rawValue == kind }
        return Picker(label, selection: Binding(get: { selected }, set: { id in
            guard let api = account.api, let session = account.session else { return }
            Task { await change { settings = try await api.followupSource(session, kind: kind, account: id) } }
        })) {
            Text("关闭").tag("")
            ForEach(matching) { link in Text(link.email).tag(link.id) }
            if !selected.isEmpty && !matching.contains(where: { $0.id == selected }) {
                Text("需重新授权").tag(selected)
            }
        }
        .disabled(busy)
    }

    private func format(_ minutes: Int) -> String {
        String(format: "%02d:%02d", minutes / 60, minutes % 60)
    }

    private func load() async throws {
        guard let api = account.api, let session = account.session else { return }
        async let saved = api.followups(session)
        async let connected: [GoogleLink] = api.connector(.accounts, session: session)
        async let push = api.pushStatus(session)
        settings = try await saved
        links = (try? await connected) ?? []
        let status = try? await push
        pushAvailable = status?.available == true
        barkAvailable = status?.bark == true
    }

    private func change(_ work: () async throws -> Void) async {
        guard !busy else { return }
        problem = nil
        busy = true
        defer { busy = false }
        do { try await work() }
        catch AgentError.http(401) { if !Task.isCancelled { account.expire() } }
        catch { if !Task.isCancelled { problem = error.localizedDescription } }
    }
}
