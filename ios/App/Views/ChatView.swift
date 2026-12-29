import SwiftUI
import UIKit

struct ChatView: View {
    @Environment(Account.self) private var account
    @Environment(\.colorScheme) private var scheme
    let model: ChatViewModel
    let signIn: () -> Void
    let search: () -> Void
    let library: () -> Void
    let activity: [FeedItem]
    let openTasks: () -> Void
    let review: (String) -> Void
    let workflow: (String) -> Void
    let connect: (ChatStream.ConnectionRequest) -> Void
    let saveArtifact: ((LibraryDraft) -> Void)?
    @State private var atBottom = true
    @State private var unreadID: String?
    @State private var settled = false
    @State private var selected: Set<Int> = []
    @State private var multiSelect = false
    @State private var dismissalPending = false
    @FocusState private var focused: Bool
    @Environment(\.scenePhase) private var phase
    @State private var voice = VoiceDraft()
    @State private var voicePrefix = ""
    @State private var showVoiceError = false

    private var empty: Bool {
        model.items.isEmpty && activity.isEmpty && !model.busy &&
            (model.session == nil || model.hasLoaded)
    }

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
        .onChange(of: voice.transcript) { _, text in
            if !text.isEmpty {
                model.draft = voicePrefix.isEmpty ? text : voicePrefix + " " + text
            }
        }
        .onChange(of: voice.problem) { _, problem in
            if problem != nil { showVoiceError = true }
        }
        .onChange(of: phase) { if phase == .background || (phase == .inactive && voice.recording) { voice.stop() } }
        .onChange(of: model.conversationID) { voice.stop() }
        .onDisappear { voice.stop() }
        .alert("语音输入", isPresented: $showVoiceError) {
            Button("好", role: .cancel) {}
        } message: { Text(voice.problem ?? "") }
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
                            suggestion("帮我整理重要邮件", symbol: "envelope", tint: .indigo)
                            suggestion("帮我跟进一个目标", symbol: "target", tint: .orange)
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
                LazyVStack(spacing: 18) {
                    if model.hasEarlier {
                        Button("加载更早的消息") { Task { await model.earlier() } }
                            .font(.footnote)
                            .disabled(model.paging)
                            .onAppear {
                                if settled && !model.awayFromLatest { Task { await model.earlier() } }
                            }
                    }
                    if model.loading || model.paging || !model.hasLoaded && model.items.isEmpty {
                        ProgressView()
                    }
                    ForEach(model.items) { item in
                        VStack(spacing: 12) {
                            if model.dayHeaders.contains(item.id) { dateHeading(item) }
                            if unreadID == item.id {
                                Text("新消息").font(.caption).foregroundStyle(Color.agentGreen)
                                    .accessibilityAddTraits(.isHeader)
                            }
                            row(item)
                        }
                        .id(item.id)
                    }
                    if model.generating && !model.awayFromLatest { exchange(model.question, model.partial) }
                    if model.awayFromLatest {
                        Button("加载更新的消息") { Task { await model.newer() } }
                            .font(.footnote)
                            .disabled(model.paging)
                    } else {
                        ForEach(Array(activity.prefix(4))) { item in
                            activityCard(item)
                        }
                        if let request = model.connectionRequest, !model.generating {
                            Button(request.kind == "gmail" ? "连接 Gmail 并继续" : "连接 Google 日历并继续",
                                   systemImage: "link") { connect(request) }
                                .buttonStyle(.bordered)
                                .accessibilityIdentifier("connectForTask")
                        }
                    }
                    Color.clear.frame(height: 1).id("end")
                        .onAppear { atBottom = true; unreadID = nil }
                        .onDisappear { atBottom = false }
                }
                .padding(.horizontal, 18).padding(.vertical, 16)
                .frame(maxWidth: 760).frame(maxWidth: .infinity)
            }
            .defaultScrollAnchor(.bottom)
            .scrollDismissesKeyboard(.interactively)
            .refreshable { await model.sync() }
            .onAppear {
                if !model.awayFromLatest { proxy.scrollTo("end", anchor: .bottom) }
                settled = true
            }
            .onChange(of: model.generating) { _, generating in
                if generating && !model.awayFromLatest { proxy.scrollTo("end", anchor: .bottom) }
            }
            .onChange(of: model.partial) {
                if atBottom && !model.awayFromLatest { proxy.scrollTo("end", anchor: .bottom) }
            }
            .onChange(of: model.items.last?.id) { old, new in
                guard !model.awayFromLatest, let new else { return }
                if atBottom || old == nil { proxy.scrollTo("end", anchor: .bottom) }
                else if unreadID == nil { unreadID = new }
            }
            .onChange(of: model.focusVersion) {
                guard let id = model.focusID else { return }
                proxy.scrollTo(id, anchor: id == "end" || model.awayFromLatest ? .bottom : .top)
            }
            .overlay(alignment: .bottomTrailing) {
                if model.awayFromLatest || !atBottom {
                    Button(unreadID != nil ? "新消息" : "回到最新", systemImage: "arrow.down") {
                        if model.awayFromLatest { Task { await model.sync(reset: true) } }
                        else { proxy.scrollTo("end", anchor: .bottom) }
                    }
                    .buttonStyle(.bordered)
                    .background(.regularMaterial, in: .capsule)
                    .padding(12)
                }
            }
        }
    }

    private func dateHeading(_ item: TimelineItem) -> some View {
        HStack(spacing: 6) {
            Text(item.date, format: .dateTime.year().month().day())
            if item.legacyTime == true { Text("历史对话") }
        }
        .font(.caption).foregroundStyle(.secondary)
        .frame(maxWidth: .infinity)
        .accessibilityAddTraits(.isHeader)
    }

    @ViewBuilder private func row(_ item: TimelineItem) -> some View {
        if let turn = item.turn {
            VStack(alignment: .leading, spacing: 10) {
                exchange(turn.question, turn.answer, automatic: turn.automatic == true)
                if let options = turn.suggestions, !options.isEmpty {
                    choices(turn, options: options, target: item.target, date: item.date)
                }
                if item.legacyTime != true {
                    Text(item.date, format: .dateTime.hour().minute())
                        .font(.caption2).foregroundStyle(.secondary)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .contextMenu {
                if !turn.answer.isEmpty {
                    Button("复制回复", systemImage: "doc.on.doc") {
                        UIPasteboard.general.string = turn.answer
                    }
                    Button("引用回复", systemImage: "text.quote") { quote(turn.answer) }
                }
                if !turn.question.isEmpty {
                    Button("引用问题", systemImage: "questionmark.bubble") {
                        model.draft = turn.question
                        focused = true
                    }
                }
                if let saveArtifact, !turn.answer.isEmpty {
                    Button("保存回复到资料库", systemImage: "tray.and.arrow.down") {
                        let title = turn.question.split(whereSeparator: \.isNewline).first.map(String.init) ?? "对话回复"
                        saveArtifact(LibraryDraft(title: String(title.prefix(100)), text: turn.answer))
                    }
                }
            }
        } else if let followup = item.followup {
            followupCard(item, followup)
        } else if item.kind == "workflow" {
            card(item.title ?? "后台报告", status: statusText(item.state), icon: "doc.text") { workflow(item.target) }
        } else if item.kind == "action" {
            card(item.title ?? "查看操作", status: statusText(item.state), icon: "checkmark.shield") { review(item.target) }
        }
    }

    private func followupCard(_ item: TimelineItem, _ update: TimelineFollowup) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            Label(update.title ?? "Agent 的新进展", systemImage: "bubble.left")
                .font(.subheadline.weight(.semibold))
            if let detail = update.detail {
                Text(detail).font(.subheadline).textSelection(.enabled)
            }
            if update.targetKind == "schedule" {
                Button("查看定时任务", action: openTasks).buttonStyle(.bordered)
            } else if update.targetKind == "workflow", let id = update.target {
                Button("查看任务详情") { workflow(id) }.buttonStyle(.bordered)
            }
            if let options = update.options, !options.isEmpty {
                if (update.selected ?? 0) == 0 && Date.now.timeIntervalSince(item.date) < 7 * 86400 {
                    ForEach(Array(options.enumerated()), id: \.offset) { index, option in
                        Button(option.label) {
                            focused = false
                            Task {
                                if model.awayFromLatest { await model.sync(reset: true) }
                                if !model.awayFromLatest {
                                    model.send(followup: .init(id: item.target, option: index + 1), selection: option.label)
                                }
                            }
                        }
                        .buttonStyle(.bordered)
                        .accessibilityIdentifier("followup-option-\(index + 1)")
                    }
                    Button("暂时不用") { Task { await model.dismissFollowup(item.target) } }
                        .font(.footnote)
                        .foregroundStyle(.secondary)
                } else if let selected = update.selected, selected > 0, options.indices.contains(selected - 1) {
                    Text("已选择 · " + options[selected - 1].label)
                        .font(.caption).foregroundStyle(.secondary)
                } else if update.selected == -1 {
                    Text("已跳过").font(.caption).foregroundStyle(.secondary)
                }
            }
        }
        .disabled(model.busy || model.needsRefresh)
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(.background, in: .rect(cornerRadius: 14))
    }

    private func statusText(_ state: String?) -> String {
        switch state {
        case "pending": "需要你确认"
        case "executing", "active": "进行中"
        case "executed", "completed": "已完成"
        case "uncertain": "请核对执行结果"
        case "failed": "执行失败"
        case "paused": "已暂停"
        case "cancelled": "已取消"
        case "expired": "已过期"
        default: "查看详情"
        }
    }

    private func activityCard(_ item: FeedItem) -> some View {
        card(item.detail ?? item.title, status: item.reason ?? item.title,
             icon: item.kind == "suggestion" ? "lightbulb" : "clock.badge.exclamationmark") {
            if item.kind == "suggestion" {
                if model.draft.isEmpty {
                    model.draft = "帮我检查目标「" + (item.detail ?? "") + "」的进展，给我下一步建议。"
                }
                focused = true
            } else { openTasks() }
        }
    }

    private func card(_ title: String, status: String, icon: String, open: @escaping () -> Void) -> some View {
        Button(action: open) {
            HStack(alignment: .top, spacing: 10) {
                Image(systemName: icon).foregroundStyle(Color.agentGreen).padding(.top, 2)
                VStack(alignment: .leading, spacing: 4) {
                    Text(title).font(.subheadline.weight(.semibold)).foregroundStyle(.primary)
                    Text(status).font(.caption).foregroundStyle(.secondary)
                }
                Spacer()
                Image(systemName: "chevron.right").font(.caption).foregroundStyle(.secondary).padding(.top, 3)
            }
            .padding(12)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(.background, in: .rect(cornerRadius: 14))
        }
        .buttonStyle(.plain)
    }

    private func choices(_ turn: TimelineItem.Message, options: [ChatSuggestion], target: String, date: Date) -> some View {
        let active = target == model.conversationID && turn.revision == model.revision &&
            turn.suggestionsDismissed != true && !model.awayFromLatest && Date.now.timeIntervalSince(date) < 7 * 86400
        return VStack(alignment: .leading, spacing: 7) {
            ForEach(Array(options.enumerated()), id: \.element.id) { index, option in
                if active {
                    Button {
                        if multiSelect {
                            if !selected.insert(index + 1).inserted { selected.remove(index + 1) }
                        } else {
                            submit(options, selected: [index + 1], revision: turn.revision)
                        }
                    } label: {
                        HStack(spacing: 9) {
                            if multiSelect {
                                Image(systemName: selected.contains(index + 1) ? "checkmark.circle.fill" : "circle")
                            }
                            optionLabel(option, index: index)
                        }
                    }
                    .disabled(model.busy || model.needsRefresh || dismissalPending)
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("suggestion-\(index + 1)")
                } else {
                    optionLabel(option, index: index)
                }
            }
            if active {
                ViewThatFits(in: .horizontal) {
                    HStack(spacing: 16) { choiceControls(turn, options: options) }
                    VStack(alignment: .leading) { choiceControls(turn, options: options) }
                }
                .font(.subheadline)
                .disabled(model.busy || model.needsRefresh || dismissalPending)
            } else {
                Text(turn.suggestionsDismissed == true ? "已跳过" : "历史建议")
                    .font(.caption).foregroundStyle(.secondary)
            }
        }
        .padding(.leading, 34)
        .onChange(of: model.revision) { clearSelection() }
    }

    @ViewBuilder private func choiceControls(_ turn: TimelineItem.Message, options: [ChatSuggestion]) -> some View {
        if multiSelect {
            Button("执行所选") { submit(options, selected: selected.sorted(), revision: turn.revision) }
                .disabled(selected.isEmpty)
            Button("取消多选", action: clearSelection)
        } else {
            Button("多选") { multiSelect = true }
            Button("换一批") {
                model.send(choice: .init(revision: turn.revision, refresh: true), selection: "换一批建议")
            }
            Button("暂时不用") {
                dismissalPending = true
                Task {
                    await model.dismiss(turn.revision)
                    dismissalPending = false
                }
            }
        }
    }

    private func clearSelection() {
        multiSelect = false
        selected = []
    }

    private func submit(_ options: [ChatSuggestion], selected: [Int], revision: Int) {
        let titles = selected.map { options[$0 - 1].title }.joined(separator: "、")
        focused = false
        model.send(choice: .init(revision: revision, options: selected), selection: titles)
        clearSelection()
    }

    private func optionLabel(_ option: ChatSuggestion, index: Int) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text("\(index + 1). \(option.title)").font(.subheadline.weight(.medium))
            if index == 0, let reason = option.reason, !reason.isEmpty {
                Text(reason).font(.caption).foregroundStyle(.secondary)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(11)
        .background(.background, in: .rect(cornerRadius: 12))
    }

    private func quote(_ answer: String) {
        let excerpt = answer.count > 200 ? String(answer.prefix(200)) + "…" : answer
        model.draft = "「" + excerpt + "」\n"
        focused = true
    }

    private func exchange(_ question: String, _ answer: String, automatic: Bool = false) -> some View {
        VStack(alignment: .leading, spacing: 13) {
            if !automatic {
                Text(question)
                    .textSelection(.enabled)
                    .padding(.horizontal, 16).padding(.vertical, 12)
                    .background(Color.agentGreen.opacity(0.12), in: .rect(cornerRadius: 18))
                    .frame(maxWidth: .infinity, alignment: .trailing).padding(.leading, 34)
            }
            HStack(alignment: .top, spacing: 10) {
                Image("Brand").resizable().frame(width: 26, height: 26)
                VStack(alignment: .leading, spacing: 6) {
                    if automatic { Text(question).font(.headline) }
                    if answer.isEmpty { ProgressView().padding(.top, 3) }
                    else { Text(MarkdownRenderer.render(answer)).lineSpacing(5).textSelection(.enabled) }
                }
            }
        }
    }

    private var composer: some View {
        @Bindable var model = model
        return VStack(spacing: 10) {
            if let problem = model.problem ?? model.timelineProblem {
                HStack {
                    Text(problem).font(.footnote)
                    Spacer()
                    if model.needsRefresh || model.timelineProblem != nil {
                        Button("刷新") { Task { await model.sync() } }.fixedSize()
                    } else {
                        if model.canSend {
                            Button("重试") { model.send() }.fixedSize()
                        }
                        Button("关闭", systemImage: "xmark.circle") { model.problem = nil }.labelStyle(.iconOnly)
                    }
                }
            }
            HStack(alignment: .bottom, spacing: 5) {
                Menu {
                    Button("资料与附件", systemImage: "paperclip", action: library)
                    Button("搜索对话", systemImage: "magnifyingglass", action: search)
                } label: {
                    Label("更多对话操作", systemImage: "plus")
                        .labelStyle(.iconOnly).frame(width: 44, height: 44)
                }
                .accessibilityIdentifier("chatExtras")
                TextField("交给 Agent…", text: $model.draft, axis: .vertical)
                    .lineLimit(1...6).padding(.vertical, 12)
                    .focused($focused).disabled(model.busy || voice.recording || voice.starting)
                    .accessibilityIdentifier("messageInput")
                if !model.busy {
                    Button(voice.recording ? "停止听写" : "语音输入",
                           systemImage: voice.recording ? "waveform.circle.fill" : "mic") {
                        if voice.recording || voice.starting { voice.stop() }
                        else {
                            voicePrefix = model.draft
                            focused = false
                            Task { await voice.start() }
                        }
                    }
                    .labelStyle(.iconOnly).frame(width: 44, height: 44)
                    .accessibilityIdentifier("voiceDraft")
                }
                if model.generating {
                    Button("停止", systemImage: "stop.circle.fill") { model.stop() }
                        .font(.system(size: 34)).labelStyle(.iconOnly).frame(width: 46, height: 46)
                } else {
                    Button("发送", systemImage: "arrow.up.circle.fill") {
                        focused = false
                        if model.session == nil { signIn() }
                        else if model.session?.tag == account.session?.tag {
                            if model.awayFromLatest {
                                Task {
                                    await model.sync(reset: true)
                                    if !model.awayFromLatest { model.send() }
                                }
                            } else { model.send() }
                        }
                    }
                    .font(.system(size: 35)).labelStyle(.iconOnly).frame(width: 46, height: 46)
                    .disabled(!model.canSend || account.busy || voice.recording || voice.starting).accessibilityIdentifier("sendMessage")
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
