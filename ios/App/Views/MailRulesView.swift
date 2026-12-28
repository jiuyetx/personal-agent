import SwiftUI

// Mail triage corrections (V1.3). Sender rules pin a From address; keyword
// rules match subject/sender/snippet text. Newest matching rule wins, and
// rules override the built-in classifier and digest promotions.
struct MailRulesView: View {
    @Environment(\.dismiss) private var dismiss
    @Environment(Account.self) private var account
    @State private var rules: [MailRule]?
    @State private var problem: String?
    @State private var adding = false
    @State private var busyID: String?
    let api: Webchat
    let session: CloudSession

    static let categories = ["求职", "工作", "财务", "出行", "安全", "个人", "资讯", "社交", "论坛", "推广", "其他"]

    var body: some View {
        NavigationStack {
            Group {
                if let problem {
                    ContentUnavailableView {
                        Label("暂时无法载入", systemImage: "wifi.exclamationmark")
                    } description: { Text(problem) } actions: {
                        Button("重试") { Task { await reload() } }
                    }
                } else if let rules {
                    if rules.isEmpty {
                        ContentUnavailableView("还没有分类规则", systemImage: "line.3.horizontal.decrease.circle",
                                               description: Text("在邮件详情里纠正分类，或点右上角新建规则。规则会覆盖自动分类结果。"))
                    } else {
                        List {
                            ForEach(rules.reversed()) { rule in
                                HStack(spacing: 10) {
                                    Image(systemName: rule.match == "sender" ? "person.fill" : "text.magnifyingglass")
                                        .foregroundStyle(Color.agentGreen).frame(width: 20)
                                    VStack(alignment: .leading, spacing: 3) {
                                        Text(rule.match == "sender" ? "发件人" : "关键词")
                                            .font(.caption.weight(.semibold)).foregroundStyle(.secondary)
                                        Text(rule.value).font(.subheadline).lineLimit(1)
                                    }
                                    Spacer()
                                    Text(rule.category)
                                        .font(.caption.weight(.semibold))
                                        .padding(.horizontal, 8).padding(.vertical, 3)
                                        .background(Color.agentGreen.opacity(0.12), in: Capsule())
                                        .foregroundStyle(Color.agentGreen)
                                    if busyID == rule.id { ProgressView() }
                                }
                                .padding(.vertical, 2)
                                .swipeActions(edge: .trailing) {
                                    Button("删除", role: .destructive) { Task { await remove(rule) } }
                                }
                            }
                        }
                        .refreshable { await reload() }
                    }
                } else { ProgressView() }
            }
            .navigationTitle("邮件分类规则")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button("完成") { dismiss() } }
                ToolbarItem(placement: .primaryAction) {
                    Button("新建", systemImage: "plus") { adding = true }
                }
            }
            .task { await reload() }
            .sheet(isPresented: $adding) {
                MailRuleEditor(api: api, session: session, categories: Self.categories) { Task { await reload() } }
            }
        }
    }

    private func reload() async {
        problem = nil
        do { rules = try await api.mailRules(session) }
        catch AgentError.http(401) { dismiss(); account.expire() }
        catch { if !Task.isCancelled { problem = error.localizedDescription } }
    }

    private func remove(_ rule: MailRule) async {
        guard busyID == nil else { return }
        busyID = rule.id
        defer { busyID = nil }
        do {
            try await api.removeMailRule(session, id: rule.id)
            await reload()
        } catch { problem = error.localizedDescription }
    }
}

struct MailRuleEditor: View {
    let api: Webchat
    let session: CloudSession
    let categories: [String]
    let saved: () -> Void
    var presetMatch: String = "sender"
    var presetValue: String = ""
    var presetCategory: String = ""
    @Environment(\.dismiss) private var dismiss
    @State private var match: String
    @State private var value: String
    @State private var category: String
    @State private var busy = false
    @State private var problem: String?

    init(api: Webchat, session: CloudSession, categories: [String], saved: @escaping () -> Void,
         presetMatch: String = "sender", presetValue: String = "", presetCategory: String = "") {
        self.api = api
        self.session = session
        self.categories = categories
        self.saved = saved
        _match = State(initialValue: presetMatch)
        _value = State(initialValue: presetValue)
        _category = State(initialValue: presetCategory.isEmpty ? categories.first ?? "其他" : presetCategory)
    }

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    Picker("匹配方式", selection: $match) {
                        Text("发件人地址").tag("sender")
                        Text("关键词").tag("keyword")
                    }
                    TextField(match == "sender" ? "name@example.com" : "主题或正文里的关键词", text: $value)
                        .autocorrectionDisabled()
                        .textInputAutocapitalization(.never)
                    Picker("归入分类", selection: $category) {
                        ForEach(categories, id: \.self) { Text($0).tag($0) }
                    }
                } footer: {
                    Text(match == "sender"
                         ? "该发件人的所有邮件都会归入所选分类。"
                         : "主题、发件人或预览中包含该词的邮件都会归入所选分类。")
                }
                if let problem { Text(problem).foregroundStyle(.secondary) }
            }
            .navigationTitle("新建分类规则")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button("取消") { dismiss() }.disabled(busy) }
                ToolbarItem(placement: .confirmationAction) {
                    Button("创建") { Task { await create() } }
                        .disabled(busy || value.trimmingCharacters(in: .whitespaces).isEmpty)
                }
            }
            .interactiveDismissDisabled(busy)
        }
    }

    private func create() async {
        busy = true
        problem = nil
        defer { busy = false }
        do {
            _ = try await api.addMailRule(session, match: match,
                                          value: value.trimmingCharacters(in: .whitespacesAndNewlines),
                                          category: category)
            saved()
            dismiss()
        } catch { problem = error.localizedDescription }
    }
}
