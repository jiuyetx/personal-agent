import SwiftUI
import UniformTypeIdentifiers

struct LibraryDraft: Identifiable {
    var id = UUID()
    let title: String
    let text: String
}

struct LibraryView: View {
    @Environment(Account.self) private var account
    @Environment(\.dismiss) private var dismiss
    @State private var files: [KnowledgeFile] = []
    @State private var reports: [WorkflowRun] = []
    @State private var scheduled: [ScheduledTask] = []
    @State private var goals: [Goal] = []
    @State private var selectedTask: ScheduledTask?
    @State private var selectedGoal: Goal?
    @State private var hits: [ConversationMatch] = []
    @State private var query = ""
    @State private var refreshID = 0
    @State private var loaded = false
    @State private var loadedTerm = ""
    @State private var problem: String?
    @State private var importing = false
    @State private var editor: LibraryDraft?
    @State private var reportID: String?
    let api: Webchat
    let session: CloudSession
    let openConversation: (String) -> Void

    private var term: String { query.trimmingCharacters(in: .whitespacesAndNewlines) }
    private struct Search: Equatable { let text: String; let refresh: Int }

    var body: some View {
        NavigationStack {
            List {
                if let problem {
                    Text(problem).foregroundStyle(.secondary)
                    Button("重试") { refreshID += 1 }
                }
                if !loaded && problem == nil { ProgressView() }
                if !files.isEmpty {
                    Section("资料") {
                        ForEach(files) { file in
                            NavigationLink {
                                KnowledgeDetail(api: api, session: session, id: file.id) { refreshID += 1 }
                            } label: {
                                VStack(alignment: .leading, spacing: 4) {
                                    Text(file.title)
                                    if let text = file.text {
                                        Text(text).font(.caption).foregroundStyle(.secondary).lineLimit(2)
                                    }
                                }
                            }
                        }
                    }
                }
                if !reports.isEmpty {
                    Section("后台报告") {
                        ForEach(reports) { report in
                            Button { reportID = report.id } label: {
                                VStack(alignment: .leading, spacing: 4) {
                                    Text(report.title)
                                    if let date = (try? Date(report.createdAt, strategy: .iso8601.time(includingFractionalSeconds: true))) ??
                                        (try? Date(report.createdAt, strategy: .iso8601)) {
                                        Text(date, style: .date).font(.caption).foregroundStyle(.secondary)
                                    }
                                }
                            }
                        }
                    }
                }
                if !scheduled.isEmpty || !goals.isEmpty {
                    Section("定时任务与目标") {
                        ForEach(scheduled) { task in
                            Button(task.text) { selectedTask = task }.buttonStyle(.plain)
                        }
                        ForEach(goals) { goal in
                            Button(goal.title) { selectedGoal = goal }.buttonStyle(.plain)
                        }
                    }
                }
                if !hits.isEmpty {
                    Section("对话与交付") {
                        ForEach(hits) { hit in
                            Button { openConversation(hit.conversationId) } label: {
                                VStack(alignment: .leading, spacing: 4) {
                                    Text(hit.title).font(.headline)
                                    Text(hit.snippet).font(.caption).foregroundStyle(.secondary).lineLimit(2)
                                }
                            }.buttonStyle(.plain)
                        }
                    }
                }
                if loaded && problem == nil && files.isEmpty && reports.isEmpty && hits.isEmpty && scheduled.isEmpty && goals.isEmpty {
                    EmptyState(image: "IlluFiles",
                               title: term.isEmpty ? "暂无资料与报告" : "没有匹配结果",
                               message: term.isEmpty ? "导入 TXT 或 Markdown，或让 Agent 把成果存到这里。" : nil)
                }
            }
            .searchable(text: $query, prompt: "搜索资料、报告或对话")
            .navigationTitle("资料库")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button("完成") { dismiss() } }
                ToolbarItem(placement: .primaryAction) {
                    Menu("添加资料", systemImage: "plus") {
                        Button("导入 TXT 或 Markdown", systemImage: "doc.badge.plus") { importing = true }
                        Button("新建文本", systemImage: "square.and.pencil") { editor = LibraryDraft(title: "", text: "") }
                    }
                }
            }
            .fileImporter(isPresented: $importing, allowedContentTypes: [.plainText, UTType(filenameExtension: "md") ?? .text]) { result in
                do {
                    let url = try result.get()
                    let scoped = url.startAccessingSecurityScopedResource()
                    defer { if scoped { url.stopAccessingSecurityScopedResource() } }
                    let input = try FileHandle(forReadingFrom: url)
                    defer { try? input.close() }
                    let bytes = try input.read(upToCount: 24 * 1024 + 1) ?? Data()
                    guard bytes.count <= 24 * 1024, let text = String(data: bytes, encoding: .utf8) else {
                        throw AgentError.oversized
                    }
                    editor = LibraryDraft(title: url.lastPathComponent, text: text)
                } catch {
                    problem = "无法导入。请选择 24 KiB 以内的 UTF-8 文本文件。"
                }
            }
            .sheet(item: $selectedTask, onDismiss: { refreshID += 1 }) { task in
                TasksView(api: api, session: session, select: openConversation, focusID: task.id)
            }
            .sheet(item: $selectedGoal, onDismiss: { refreshID += 1 }) { goal in
                GoalDetail(api: api, session: session, goal: goal)
            }
            .sheet(isPresented: Binding(get: { reportID != nil }, set: { if !$0 { reportID = nil } })) {
                if let reportID { WorkflowDetailView(api: api, session: session, id: reportID) }
            }
            .sheet(item: $editor, onDismiss: { refreshID += 1 }) { draft in
                KnowledgeEditor(api: api, session: session, source: draft)
            }
            .task(id: Search(text: term, refresh: refreshID)) {
                do { if !term.isEmpty { try await Task.sleep(for: .milliseconds(300)) } }
                catch { return }
                await reload(term)
            }
            .refreshable { await reload(term) }
        }
    }

    private func reload(_ search: String) async {
        problem = nil
        if loadedTerm != search {
            loaded = false
            files = []
            reports = []
            scheduled = []
            goals = []
            hits = []
            loadedTerm = search
        }
        async let readFiles = api.knowledge(session, query: search)
        async let readReports = api.workflows(session, query: search)
        async let readSchedules: [ScheduledTask] = search.isEmpty ? [] : api.scheduled(session)
        async let readGoals: [Goal] = search.isEmpty ? [] : api.goals(session)
        async let searchResults: [ConversationMatch] = search.isEmpty ? [] : api.searchConversations(session, query: search)
        do {
            let (newFiles, runs, matches, schedules, objectives) = try await (readFiles, readReports, searchResults, readSchedules, readGoals)
            guard !Task.isCancelled, search == term, account.session?.tag == session.tag else { return }
            files = newFiles
            reports = search.isEmpty ? runs.filter { $0.status == "completed" } : runs
            scheduled = schedules.filter { $0.text.localizedCaseInsensitiveContains(search) }
            goals = objectives.filter { $0.title.localizedCaseInsensitiveContains(search) ||
                ($0.note?.localizedCaseInsensitiveContains(search) ?? false) }
            hits = matches
            loaded = true
        } catch AgentError.http(401) {
            if !Task.isCancelled, account.session?.tag == session.tag { account.expire() }
        } catch {
            if !Task.isCancelled, search == term { problem = "暂时无法载入资料或搜索结果。" }
        }
    }
}

struct KnowledgeEditor: View {
    @Environment(Account.self) private var account
    @Environment(\.dismiss) private var dismiss
    @State private var title: String
    @State private var text: String
    @State private var problem: String?
    @State private var busy = false
    let api: Webchat
    let session: CloudSession

    init(api: Webchat, session: CloudSession, source: LibraryDraft) {
        self.api = api
        self.session = session
        _title = State(initialValue: source.title)
        _text = State(initialValue: source.text)
    }

    private var cleanTitle: String { title.trimmingCharacters(in: .whitespacesAndNewlines) }
    private var cleanText: String { text.trimmingCharacters(in: .whitespacesAndNewlines) }

    var body: some View {
        NavigationStack {
            Form {
                TextField("标题", text: $title)
                TextField("正文", text: $text, axis: .vertical).lineLimit(8...18)
                if let problem { Text(problem).foregroundStyle(.secondary) }
                Text("正文最多 24 KiB。保存后可在对话中让 Agent 查找。")
                    .font(.footnote).foregroundStyle(.secondary)
            }
            .navigationTitle("保存到资料库")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button("取消") { dismiss() }.disabled(busy) }
                ToolbarItem(placement: .confirmationAction) {
                    Button("保存") { save() }
                        .disabled(busy || !Webchat.validatesKnowledge(title: cleanTitle, text: cleanText))
                }
            }
            .disabled(busy)
            .interactiveDismissDisabled(busy)
        }
    }

    private func save() {
        guard !busy else { return }
        busy = true
        Task {
            defer { busy = false }
            do {
                _ = try await api.addKnowledge(session, title: cleanTitle, text: cleanText)
                if account.session?.tag == session.tag { dismiss() }
            } catch AgentError.http(401) {
                if account.session?.tag == session.tag { account.expire() }
            } catch AgentError.http(409) {
                problem = "资料库已达到 50 份，请先移除不需要的资料。"
            } catch {
                problem = "保存失败，请检查网络和内容后重试。"
            }
        }
    }
}

private struct KnowledgeDetail: View {
    @Environment(Account.self) private var account
    @Environment(\.dismiss) private var dismiss
    @State private var file: KnowledgeFile?
    @State private var problem: String?
    @State private var confirm = false
    @State private var busy = false
    let api: Webchat
    let session: CloudSession
    let id: String
    let changed: () -> Void

    var body: some View {
        List {
            if let problem { Text(problem).foregroundStyle(.secondary) }
            if let file { Text(file.text ?? "").textSelection(.enabled) }
            else if problem == nil { ProgressView() }
        }
        .navigationTitle(file?.title ?? "资料")
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            if file != nil {
                Button("删除资料", systemImage: "trash", role: .destructive) { confirm = true }.disabled(busy)
            }
        }
        .confirmationDialog("从资料库删除这份资料？", isPresented: $confirm) {
            Button("删除", role: .destructive) { Task { await remove() } }
        }
        .task {
            do { file = try await api.knowledgeFile(session, id: id) }
            catch { handle(error) }
        }
    }

    private func remove() async {
        guard !busy else { return }
        busy = true
        defer { busy = false }
        do {
            try await api.removeKnowledge(session, id: id)
            changed()
            dismiss()
        } catch { handle(error) }
    }

    private func handle(_ error: Error) {
        guard !Task.isCancelled else { return }
        if (error as? AgentError) == .http(401), account.session?.tag == session.tag { account.expire() }
        else { problem = "暂时无法更新资料。" }
    }
}
