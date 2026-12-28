import SwiftUI

struct ChatView: View {
    @Environment(Account.self) private var account
    @Environment(\.colorScheme) private var scheme
    let model: ChatViewModel
    let signIn: () -> Void
    let history: () -> Void
    let actions: [PendingAction]
    let review: (String) -> Void
    let connect: () -> Void
    @State private var atBottom = true
    @FocusState private var focused: Bool

    private var empty: Bool { model.turns.isEmpty && !model.busy }

    var body: some View {
        Group {
            if empty {
                introduction
            } else {
                transcript
            }
        }
        .safeAreaInset(edge: .bottom, spacing: 0) { composer }
        .background {
            Color(uiColor: .systemGroupedBackground).ignoresSafeArea()
            if empty {
                RadialGradient(colors: [Color.agentGreen.opacity(scheme == .dark ? 0.14 : 0.09), .clear],
                               center: .init(x: 0.5, y: 0.34), startRadius: 0, endRadius: 300)
                    .ignoresSafeArea()
            }
        }
        .onChange(of: model.expired) {
            if model.expired && account.session?.tag == model.session?.tag { account.expire() }
        }
        .alert("为这次回答分享健康数据？", isPresented: Binding(
            get: { model.healthPreview != nil },
            set: { if !$0 { model.respondToHealthRequest(allow: false) } }
        ), presenting: model.healthPreview) { _ in
            Button("仅本次发送") { model.respondToHealthRequest(allow: true) }
            Button("不发送", role: .cancel) { model.respondToHealthRequest(allow: false) }
        } message: { summary in
            Text("今日活动\n\(summary)\n\n以上数据将发送给云端模型，回复会保存在对话历史中。")
        }
    }

    private var needsConnection: Bool {
        guard !model.generating, let answer = model.turns.last?.answer.lowercased() else { return false }
        return ["连接 gmail", "连接邮箱", "连接 google", "连接日历", "connect gmail", "connect your"].contains {
            answer.contains($0)
        }
    }

    private var introduction: some View {
        GeometryReader { bounds in
            ScrollView {
                VStack(spacing: 0) {
                    Spacer(minLength: 12)
                    if bounds.size.height > 365 { AgentAvatar().padding(.bottom, 26) }
                    Text("有什么可以交给我？")
                        .font(.system(.title, design: .rounded, weight: .semibold))
                        .multilineTextAlignment(.center)
                    if model.draft.isEmpty {
                        VStack(alignment: .leading, spacing: 10) {
                            suggestion("帮我安排今天的工作", symbol: "calendar", tint: .agentGreen)
                            suggestion("把一段文字整理成要点", symbol: "text.alignleft", tint: .indigo)
                            suggestion("和我一起梳理一个想法", symbol: "lightbulb", tint: .orange)
                        }
                        .padding(.top, 30)
                    }
                    Spacer(minLength: 20)
                }
                .padding(.horizontal, 24)
                .frame(maxWidth: .infinity, minHeight: bounds.size.height)
                .background {
                    Color.clear.contentShape(Rectangle()).onTapGesture { focused = false }
                }
            }
            .scrollBounceBehavior(.basedOnSize)
            .scrollDismissesKeyboard(.interactively)
        }
    }

    private func suggestion(_ title: String, symbol: String, tint: Color) -> some View {
        Button {
            model.draft = title
            focused = true
        } label: {
            HStack(spacing: 10) {
                Image(systemName: symbol).foregroundStyle(tint).frame(width: 22)
                Text(title).multilineTextAlignment(.leading)
                Spacer(minLength: 8)
                Image(systemName: "arrow.up.left").font(.footnote).foregroundStyle(.secondary)
            }
            .font(.subheadline.weight(.medium))
            .padding(.horizontal, 16).padding(.vertical, 14)
            .frame(maxWidth: 314)
            .background(.background.opacity(0.82), in: .rect(cornerRadius: 18))
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
    }

    private var transcript: some View {
        ScrollViewReader { proxy in
            ScrollView {
                LazyVStack(spacing: 22) {
                    if model.loading { ProgressView() }
                    if let id = model.conversationID, let first = model.turns.first, first.revision > 1 {
                        Button("加载更早的对话") {
                            Task {
                                await model.open(id, earlier: true)
                                proxy.scrollTo(first.id, anchor: .top)
                            }
                        }.disabled(model.busy)
                    }
                    ForEach(model.turns) { turn in
                        exchange(turn.question, turn.answer).id(turn.id)
                    }
                    if model.generating { exchange(model.question, model.partial) }
                    ForEach(actions) { action in
                        Button { review(action.id) } label: {
                            VStack(alignment: .leading, spacing: 5) {
                                Label("查看待确认操作", systemImage: "checkmark.shield").font(.headline)
                                Text(action.summary).font(.subheadline).foregroundStyle(.secondary)
                            }.frame(maxWidth: .infinity, alignment: .leading)
                        }.buttonStyle(.bordered)
                    }
                    if needsConnection {
                        Button("连接所需应用", systemImage: "link", action: connect)
                            .buttonStyle(.bordered)
                    }
                    Color.clear.frame(height: 1).id("end")
                        .onAppear { atBottom = true }
                        .onDisappear { atBottom = false }
                }
                .padding(.horizontal, 18).padding(.top, 16)
                .frame(maxWidth: 760).frame(maxWidth: .infinity)
            }
            .scrollDismissesKeyboard(.interactively)
            .onChange(of: model.generating) { proxy.scrollTo("end", anchor: .bottom) }
            .onChange(of: model.partial) { if atBottom { proxy.scrollTo("end", anchor: .bottom) } }
            .onChange(of: model.conversationID) { proxy.scrollTo("end", anchor: .bottom) }
        }
    }

    private func exchange(_ question: String, _ answer: String) -> some View {
        VStack(alignment: .leading, spacing: 18) {
            Text(question)
                .textSelection(.enabled)
                .padding(.horizontal, 16).padding(.vertical, 12)
                .background(Color.agentGreen.opacity(0.12), in: .rect(cornerRadius: 18))
                .frame(maxWidth: .infinity, alignment: .trailing).padding(.leading, 34)
            HStack(alignment: .top, spacing: 10) {
                Image("Brand").resizable().frame(width: 26, height: 26)
                if answer.isEmpty { ProgressView().padding(.top, 3) }
                else { Text(MarkdownRenderer.render(answer)).lineSpacing(5).textSelection(.enabled) }
            }
        }
    }

    private var composer: some View {
        @Bindable var model = model
        return VStack(spacing: 10) {
            if let problem = model.problem {
                HStack {
                    Text(problem).font(.footnote)
                    Spacer()
                    if model.needsRefresh {
                        Button("查看历史", action: history).fixedSize()
                    } else {
                        Button("关闭", systemImage: "xmark.circle") { model.problem = nil }.labelStyle(.iconOnly)
                    }
                }
            }
            HStack(alignment: .bottom, spacing: 5) {
                TextField("交给 Agent…", text: $model.draft, axis: .vertical)
                    .lineLimit(1...6).padding(.vertical, 12)
                    .focused($focused).disabled(model.busy)
                    .accessibilityIdentifier("messageInput")
                if model.generating {
                    Button("停止", systemImage: "stop.circle.fill") { model.stop() }
                        .font(.system(size: 34)).labelStyle(.iconOnly).frame(width: 46, height: 46)
                } else {
                    Button("发送", systemImage: "arrow.up.circle.fill") {
                        focused = false
                        if model.session == nil { signIn() }
                        else if model.session?.tag == account.session?.tag { model.send() }
                    }
                    .font(.system(size: 35)).labelStyle(.iconOnly).frame(width: 46, height: 46)
                    .disabled(!model.canSend || account.busy).accessibilityIdentifier("sendMessage")
                }
            }
            .padding(6)
            .background(.background, in: .rect(cornerRadius: 29))
            .shadow(color: .black.opacity(0.06), radius: 10, y: 3)
            if empty && !focused {
                Label(model.session == nil ? "登录后发送，草稿仅保留在当前窗口" : "对话保存在当前云端账号", systemImage: "cloud")
                    .font(.caption).foregroundStyle(.secondary)
            }
        }
        .padding(.horizontal, 16).padding(.vertical, 10)
        .frame(maxWidth: 800).frame(maxWidth: .infinity)
    }
}
