import SwiftUI

struct MemoryView: View {
    @Environment(Account.self) private var account
    @Environment(\.dismiss) private var dismiss
    @State private var memories: [AgentMemory]?
    @State private var editing: AgentMemory?
    @State private var adding = false
    @State private var problem: String?
    let api: Webchat
    let session: CloudSession
    let openSource: (String) -> Void

    var body: some View {
        NavigationStack {
            List {
                if let problem {
                    Text(problem).foregroundStyle(.secondary)
                    Button("重试") { Task { await reload() } }
                }
                if let memories {
                    if memories.isEmpty {
                        ContentUnavailableView("还没有记忆", systemImage: "brain",
                                               description: Text("在对话中说「记住我喜欢简短汇报」，或在这里添加。"))
                    }
                    ForEach(MemoryKind.allCases) { kind in
                        let entries = memories.filter { ($0.kind ?? .note) == kind }
                        if !entries.isEmpty {
                            Section(kind.title) {
                                ForEach(entries) { memory in
                                    Button {
                                        editing = memory
                                    } label: {
                                        Text(memory.content).lineLimit(5)
                                    }.buttonStyle(.plain)
                                    .contextMenu {
                                        if let id = memory.conversationId {
                                            Button("查看来源对话", systemImage: "bubble") { openSource(id) }
                                        }
                                    }
                                }
                            }
                        }
                    }
                } else if problem == nil {
                    ProgressView()
                }
                Section {
                    Text("Agent 会在后续对话中使用符合上下文的已保存记忆。删除记忆会停止从记忆中引用这条内容，来源对话仍可在历史中查看。")
                        .font(.footnote).foregroundStyle(.secondary)
                }
            }
            .navigationTitle("记忆与隐私")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button("完成") { dismiss() } }
                ToolbarItem(placement: .primaryAction) {
                    Button("添加记忆", systemImage: "plus") { adding = true }
                }
            }
            .sheet(item: $editing, onDismiss: refresh) { entry in
                MemoryEditor(api: api, session: session, entry: entry)
            }
            .sheet(isPresented: $adding, onDismiss: refresh) {
                MemoryEditor(api: api, session: session, entry: nil)
            }
            .task { await reload() }
            .refreshable { await reload() }
        }
    }

    private func refresh() { Task { await reload() } }

    private func reload() async {
        problem = nil
        do {
            let rows = try await api.memories(session)
            if !Task.isCancelled, account.session?.tag == session.tag { memories = rows }
        } catch AgentError.http(401) {
            if !Task.isCancelled, account.session?.tag == session.tag { account.expire() }
        } catch {
            if !Task.isCancelled { problem = "暂时无法载入记忆。" }
        }
    }
}

private struct MemoryEditor: View {
    @Environment(Account.self) private var account
    @Environment(\.dismiss) private var dismiss
    @State private var kind: MemoryKind
    @State private var content: String
    @State private var deleting = false
    @State private var busy = false
    @State private var problem: String?
    let api: Webchat
    let session: CloudSession
    let entry: AgentMemory?

    init(api: Webchat, session: CloudSession, entry: AgentMemory?) {
        self.api = api
        self.session = session
        self.entry = entry
        _kind = State(initialValue: entry?.kind ?? .note)
        _content = State(initialValue: entry?.content ?? "")
    }

    var body: some View {
        NavigationStack {
            Form {
                Picker("分类", selection: $kind) {
                    ForEach(MemoryKind.allCases) { Text($0.title).tag($0) }
                }
                TextField("希望 Agent 记住的内容", text: $content, axis: .vertical).lineLimit(5...10)
                if let problem { Text(problem).foregroundStyle(.secondary) }
                if entry != nil {
                    Button("删除这条记忆", role: .destructive) { deleting = true }
                }
            }
            .navigationTitle(entry == nil ? "添加记忆" : "编辑记忆")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button("取消") { dismiss() }.disabled(busy) }
                ToolbarItem(placement: .confirmationAction) {
                    Button("保存") { update() }.disabled(busy || !(1...2000).contains(clean.unicodeScalars.count))
                }
            }
            .interactiveDismissDisabled(busy)
            .disabled(busy)
            .confirmationDialog("删除这条记忆？", isPresented: $deleting) {
                Button("删除", role: .destructive) { update(remove: true) }
            }
        }
    }

    private var clean: String { content.trimmingCharacters(in: .whitespacesAndNewlines) }

    private func update(remove: Bool = false) {
        guard !busy else { return }
        busy = true
        Task {
            defer { busy = false }
            do {
                if remove, let id = entry?.id { try await api.removeMemory(session, id: id) }
                else { _ = try await api.saveMemory(session, id: entry?.id, kind: kind, content: clean) }
                if account.session?.tag == session.tag { dismiss() }
            } catch AgentError.http(401) {
                if account.session?.tag == session.tag { account.expire() }
            } catch {
                problem = "无法更新这条记忆。"
            }
        }
    }
}
