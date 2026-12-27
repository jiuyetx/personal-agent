import SwiftUI

struct HistoryView: View {
    @Environment(\.dismiss) private var dismiss
    @Environment(Account.self) private var account
    @State private var conversations: [Conversation]?
    @State private var problem: String?
    let api: Webchat
    let session: CloudSession
    let select: (String) -> Void

    var body: some View {
        NavigationStack {
            Group {
                if let problem {
                    ContentUnavailableView {
                        Label("暂时无法载入", systemImage: "wifi.exclamationmark")
                    } description: { Text(problem) } actions: {
                        Button("重试") { Task { await reload() } }
                    }
                } else if let conversations {
                    if conversations.isEmpty {
                        ContentUnavailableView("还没有云端对话", systemImage: "bubble.left.and.bubble.right")
                    } else {
                        List(conversations) { item in
                            Button {
                                dismiss()
                                select(item.id)
                            } label: {
                                VStack(alignment: .leading, spacing: 7) {
                                    Text(item.title).font(.headline).foregroundStyle(.primary).lineLimit(2)
                                    HStack {
                                        Text("\(item.revision) 轮")
                                        if let date = (try? Date(item.updatedAt, strategy: .iso8601.time(includingFractionalSeconds: true)))
                                            ?? (try? Date(item.updatedAt, strategy: .iso8601)) {
                                            Text(date, format: .dateTime.month().day().hour().minute())
                                        }
                                    }.font(.caption).foregroundStyle(.secondary)
                                }
                            }
                            .buttonStyle(.plain)
                        }
                        .refreshable { await reload() }
                    }
                } else { ProgressView() }
            }
            .navigationTitle("云端历史")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { Button("完成") { dismiss() } }
            .task { await reload() }
        }
    }

    private func reload() async {
        problem = nil
        do { conversations = try await api.conversations(session) }
        catch AgentError.http(401) { dismiss(); account.expire() }
        catch { if !Task.isCancelled { problem = error.localizedDescription } }
    }
}
