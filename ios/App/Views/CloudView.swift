import SwiftUI

struct ConversationSearchView: View {
    @Environment(\.dismiss) private var dismiss
    @Environment(Account.self) private var account
    @State private var query = ""
    @State private var hits: [ConversationMatch] = []
    @State private var before: String?
    @State private var problem: String?
    @State private var searching = false
    let api: Webchat
    let session: CloudSession
    let select: (ConversationMatch) -> Void

    private var term: String { query.trimmingCharacters(in: .whitespacesAndNewlines) }

    var body: some View {
        NavigationStack {
            List {
                if let problem { Text(problem).foregroundStyle(.secondary) }
                else if searching { ProgressView() }
                else if hits.isEmpty && !term.isEmpty && before == nil { Text("没有匹配的消息").foregroundStyle(.secondary) }
                ForEach(hits) { hit in
                    Button {
                        select(hit)
                    } label: {
                        VStack(alignment: .leading, spacing: 4) {
                            Text(hit.title).font(.headline).foregroundStyle(.primary)
                            Text(hit.snippet).font(.subheadline).foregroundStyle(.secondary).lineLimit(3)
                        }
                    }
                    .buttonStyle(.plain)
                }
                if let before, !searching {
                    Button("继续搜索更早的消息") { Task { await search(term, before: before) } }
                }
            }
            .searchable(text: $query, prompt: "搜索聊天内容")
            .navigationTitle("搜索对话")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { Button("完成") { dismiss() } }
            .task(id: term) { await search(term) }
        }
    }

    private func search(_ term: String, before cursor: String? = nil) async {
        problem = nil
        if cursor == nil { hits = []; before = nil }
        searching = !term.isEmpty
        guard !term.isEmpty else { return }
        defer { if !Task.isCancelled { searching = false } }
        do {
            if cursor == nil { try await Task.sleep(for: .milliseconds(300)) }
            let results = try await api.searchTimeline(session, query: term, before: cursor)
            try Task.checkCancellation()
            guard self.term == term else { return }
            hits.append(contentsOf: results.hits)
            before = results.before
        } catch AgentError.http(401) {
            if !Task.isCancelled { account.expire() }
        } catch {
            if !Task.isCancelled { problem = error.localizedDescription }
        }
    }
}
