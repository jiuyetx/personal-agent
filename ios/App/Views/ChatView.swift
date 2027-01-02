import PhotosUI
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
    @State private var pickedPhoto: PhotosPickerItem?
    @State private var showPhotoPicker = false

    private var empty: Bool {
        model.items.isEmpty && activity.isEmpty && !model.busy &&
            (model.session == nil || model.hasLoaded)
    }

    var body: some View {
        VStack(spacing: 0) {
            if empty {
                emptyState
            } else {
                GeometryReader { bounds in
                    transcript(minHeight: bounds.size.height)
                }
            }
            composer
        }
        .background {
            Color(uiColor: empty ? .systemGroupedBackground : .systemBackground).ignoresSafeArea()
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
        .onChange(of: phase) { if phase == .background || (phase == .inactive && voice.recording) { voice.stop() } }
        .onChange(of: model.conversationID) { voice.stop() }
        .onDisappear { voice.stop() }
        .photosPicker(isPresented: $showPhotoPicker, selection: $pickedPhoto, matching: .images)
        .onChange(of: pickedPhoto) { _, item in
            guard let item else { return }
            pickedPhoto = nil
            Task {
                if let data = try? await item.loadTransferable(type: Data.self) {
                    await model.attachImageData(data)
                } else {
                    model.problem = "无法读取所选图片，请重试。"
                }
            }
        }
        .alert("语音输入", isPresented: Binding(
            get: { voice.problem != nil },
            set: { if !$0 { voice.dismissProblem() } }
        ), presenting: voice.problem) { _ in
            Button("好", role: .cancel) {}
        } message: { problem in Text(problem) }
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

    private var emptyState: some View {
        GeometryReader { bounds in
            ScrollView {
                EmptyState(image: "IlluChat",
                           title: model.session == nil ? "登录后开始对话" : "有什么可以交给我？",
                           message: model.session == nil ? "登录后即可发送消息，在不同设备上继续对话。" : nil)
                    .frame(maxWidth: .infinity, minHeight: bounds.size.height)
            }
            .scrollBounceBehavior(.basedOnSize)
        }
    }

    private func transcript(minHeight: CGFloat) -> some View {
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
                .frame(maxWidth: 760, minHeight: minHeight, alignment: .top)
                .frame(maxWidth: .infinity)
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
            .onChange(of: model.progress) {
                if atBottom && !model.awayFromLatest { proxy.scrollTo("end", anchor: .bottom) }
            }
            .onChange(of: model.items.last?.id) { old, new in
                guard !model.awayFromLatest, let new else { return }
                if atBottom || old == nil { proxy.scrollTo("end", anchor: .bottom) }
                else if unreadID == nil { unreadID = new }
            }
            .onChange(of: model.revision) { clearSelection() }
            .onChange(of: model.items.last?.turn?.suggestions) { _, options in
                if options != nil && atBottom && !model.awayFromLatest { proxy.scrollTo("end", anchor: .bottom) }
            }
            .onChange(of: model.focusVersion) {
                guard let id = model.focusID else { return }
                proxy.scrollTo(id, anchor: id == "end" || model.awayFromLatest ? .bottom : .top)
            }
            .overlay(alignment: .bottomTrailing) {
                if model.awayFromLatest || !atBottom {
                    Button(model.pendingDelivery ? "有新成果" : (unreadID != nil ? "新消息" : "回到最新"), systemImage: "arrow.down") {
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
                exchange(turn.question, turn.answer, item: item)
                if item.legacyTime != true {
                    Text(item.date, format: .dateTime.hour().minute())
                        .font(.caption2).foregroundStyle(.secondary).padding(.leading, 5)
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
            HStack {
                Label(update.title ?? "Agent 的新进展", systemImage: update.icon)
                    .font(.subheadline.weight(.semibold))
                if update.outcome != nil {
                    Spacer()
                    Text(item.date, style: .time).font(.caption).foregroundStyle(.secondary)
                }
            }
            if let detail = update.detail {
                Text(detail).font(.subheadline).textSelection(.enabled)
            }
            if update.targetKind == "schedule" {
                Button("查看定时任务", action: openTasks).buttonStyle(.bordered)
            } else if update.targetKind == "workflow", let id = update.target {
                Button("查看任务详情") { workflow(id) }.buttonStyle(.bordered)
            } else if update.targetKind == "action", let id = update.target {
                Button("查看操作详情") { review(id) }.buttonStyle(.bordered)
            }
            if let options = update.options, !options.isEmpty {
                let choices = model.selectedOptions(for: item)
                let active = choices.isEmpty && (update.selected ?? 0) == 0 && Date.now.timeIntervalSince(item.date) < 7 * 86400
                ForEach(Array(options.enumerated()), id: \.offset) { index, option in
                    ReplyOption(title: option.label, selected: choices.contains(index + 1), active: active,
                                identifier: "followup-option-\(index + 1)") {
                        focused = false
                        Task {
                            if model.awayFromLatest { await model.sync(reset: true) }
                            if !model.awayFromLatest {
                                model.send(followup: .init(id: item.target, option: index + 1), selection: option.label)
                            }
                        }
                    }
                }
                if active {
                    Button("暂时不用") { Task { await model.dismissFollowup(item.target) } }
                        .font(.footnote).foregroundStyle(.secondary)
                } else if update.selected == -1 {
                    Text("已跳过").font(.caption).foregroundStyle(.secondary)
                }
            }
        }
        .disabled(model.busy || model.needsRefresh)
        .modifier(AgentBubble())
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
            .background(.background, in: .rect(cornerRadius: 16, style: .continuous))
            .overlay(RoundedRectangle(cornerRadius: 16, style: .continuous).stroke(Color.hairline, lineWidth: 0.5))
        }
        .buttonStyle(.plain)
    }

    private func choices(_ item: TimelineItem, turn: TimelineItem.Message, options: [ChatSuggestion]) -> some View {
        let saved = model.selectedOptions(for: item)
        let active = saved.isEmpty && item.target == model.conversationID && turn.revision == model.revision &&
            turn.suggestionsDismissed != true && !model.awayFromLatest && Date.now.timeIntervalSince(item.date) < 7 * 86400
        let multiple = active && multiSelect
        return VStack(alignment: .leading, spacing: 9) {
            ForEach(Array(options.enumerated()), id: \.offset) { index, option in
                let number = index + 1
                ReplyOption(title: option.title, selected: (multiple ? selected : saved).contains(number),
                            active: active, multiple: multiple, identifier: "suggestion-\(number)") {
                    if multiple {
                        if !selected.insert(number).inserted { selected.remove(number) }
                    } else {
                        submit(options, selected: [number], revision: turn.revision)
                    }
                }
            }
            if multiple {
                HStack(spacing: 20) {
                    Button("发送所选") { submit(options, selected: selected.sorted(), revision: turn.revision) }
                        .disabled(selected.isEmpty)
                    Button("取消多选", action: clearSelection)
                }
                .font(.subheadline)
            } else if active {
                HStack(spacing: 8) {
                    if let reason = options.first?.reason, !reason.isEmpty {
                        Text("推荐第一项，" + reason).font(.caption).foregroundStyle(.secondary)
                    }
                    Spacer(minLength: 0)
                    Menu {
                        Button("多选", systemImage: "checklist") { multiSelect = true }
                        Button("换一批", systemImage: "arrow.clockwise") {
                            model.send(choice: .init(revision: turn.revision, refresh: true), selection: "换一批建议")
                        }
                        Button("暂时不用", systemImage: "xmark") {
                            dismissalPending = true
                            Task {
                                await model.dismiss(turn.revision)
                                dismissalPending = false
                            }
                        }
                    } label: {
                        Image(systemName: "ellipsis").frame(width: 34, height: 24).contentShape(Rectangle())
                    }
                    .foregroundStyle(.secondary)
                    .accessibilityLabel("更多建议操作")
                    .accessibilityIdentifier("suggestion-options")
                }
            } else if turn.suggestionsDismissed == true {
                Text("已跳过").font(.caption).foregroundStyle(.secondary)
            }
        }
        .disabled(model.busy || model.needsRefresh || dismissalPending)
    }

    private func clearSelection() {
        multiSelect = false
        selected = []
    }

    private func submit(_ options: [ChatSuggestion], selected: [Int], revision: Int) {
        guard !selected.isEmpty, selected.allSatisfy({ options.indices.contains($0 - 1) }) else { return }
        let titles = selected.map { options[$0 - 1].title }.joined(separator: "、")
        focused = false
        model.send(choice: .init(revision: revision, options: selected), selection: titles)
        clearSelection()
    }

    private func quote(_ answer: String) {
        let excerpt = answer.count > 200 ? String(answer.prefix(200)) + "…" : answer
        model.draft = "「" + excerpt + "」\n"
        focused = true
    }

    private func exchange(_ question: String, _ answer: String, item: TimelineItem? = nil) -> some View {
        let automatic = item?.turn?.automatic == true
        return VStack(alignment: .leading, spacing: 13) {
            if !automatic {
                Text(question)
                    .textSelection(.enabled)
                    .padding(.horizontal, 16).padding(.vertical, 12)
                    .background(Color.agentGreen.opacity(scheme == .dark ? 0.30 : 0.13),
                                in: .rect(cornerRadius: 20, style: .continuous))
                    .frame(maxWidth: .infinity, alignment: .trailing).padding(.leading, 42)
            }
            VStack(alignment: .leading, spacing: 12) {
                if automatic { Text(question).font(.headline) }
                if item == nil, let progress = model.progress {
                    waiting(progress)
                } else if !answer.isEmpty {
                    MarkdownContent(text: answer)
                }
                if let item, let turn = item.turn, let options = turn.suggestions, !options.isEmpty {
                    choices(item, turn: turn, options: options)
                }
            }
            .modifier(AgentBubble())
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func waiting(_ progress: ChatProgress) -> some View {
        // The schedule disappears with the pending view, including on the
        // first non-blank delta, cancellation or navigation to history.
        TimelineView(.periodic(from: progress.started, by: 1)) { tick in
            let seconds = progress.seconds(at: tick.date)
            VStack(alignment: .leading, spacing: 6) {
                HStack(spacing: 8) {
                    ProgressView().controlSize(.small)
                    if let ps = progress.current?.planStep, let pt = progress.current?.planTotal {
                        Text("步骤 \(ps)/\(pt)")
                            .font(.caption2)
                            .monospacedDigit()
                            .padding(.horizontal, 6)
                            .padding(.vertical, 2)
                            .background(.quaternary, in: Capsule())
                    }
                    Text(progress.current?.label ?? "等待回复")
                    Text("\(seconds) 秒").monospacedDigit().fixedSize()
                }
                .font(.subheadline)
                if !progress.completed.isEmpty {
                    Text("已完成步骤 · " + progress.completed.joined(separator: "、"))
                }
                if seconds > 15 { Text("仍在处理中") }
            }
            .font(.caption)
            .foregroundStyle(.secondary)
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("chatProgress")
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
            if model.recognizingImage {
                HStack(spacing: 8) {
                    ProgressView().controlSize(.small)
                    Text("正在端侧识别图片文字…").font(.caption).foregroundStyle(.secondary)
                    Spacer()
                }
                .padding(.horizontal, 12).padding(.vertical, 8)
                .background(Color(uiColor: .secondarySystemBackground), in: .rect(cornerRadius: 14, style: .continuous))
            } else if let attachment = model.imageAttachment {
                imageAttachmentCard(attachment)
            }
            HStack(alignment: .bottom, spacing: 5) {
                Menu {
                    Button("识图 / 截图文字", systemImage: "text.viewfinder") { showPhotoPicker = true }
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
                    Button {
                        model.stop()
                    } label: {
                        Image(systemName: "stop.fill")
                            .font(.system(size: 12, weight: .bold))
                            .foregroundStyle(.secondary)
                            .frame(width: 36, height: 36)
                            .background(Color.secondary.opacity(0.16), in: Circle())
                            .contentShape(Circle())
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel("停止")
                } else {
                    Button {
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
                    } label: {
                        Image(systemName: "arrow.up")
                            .font(.system(size: 15, weight: .bold))
                            .foregroundStyle(.white)
                            .frame(width: 36, height: 36)
                            .background(model.canSend && !account.busy && !voice.recording && !voice.starting
                                        ? Color.agentGreen : Color.secondary.opacity(0.3), in: Circle())
                            .contentShape(Circle())
                    }
                    .buttonStyle(.plain)
                    .disabled(!model.canSend || account.busy || voice.recording || voice.starting).accessibilityIdentifier("sendMessage")
                }
            }
            .padding(6)
            .background(.background, in: .rect(cornerRadius: 28, style: .continuous))
            .overlay(RoundedRectangle(cornerRadius: 28, style: .continuous).stroke(Color.hairline, lineWidth: 0.5))
            .shadow(color: .black.opacity(0.05), radius: 12, y: 4)
            if empty && !focused {
                Label(model.session == nil ? "登录后发送，草稿仅保留在当前窗口" : "对话保存在当前云端账号", systemImage: "cloud")
                    .font(.caption).foregroundStyle(.secondary)
            }
        }
        .padding(.horizontal, 16).padding(.vertical, 10)
        .frame(maxWidth: 800).frame(maxWidth: .infinity)
    }

    private func imageAttachmentCard(_ attachment: ChatViewModel.PendingImageAttachment) -> some View {
        HStack(alignment: .top, spacing: 10) {
            if let uiImage = attachment.previewImage {
                Image(uiImage: uiImage)
                    .resizable()
                    .scaledToFill()
                    .frame(width: 48, height: 48)
                    .clipShape(RoundedRectangle(cornerRadius: 8, style: .continuous))
            }
            VStack(alignment: .leading, spacing: 4) {
                HStack(spacing: 6) {
                    Label("端侧 OCR · 零流量", systemImage: "text.viewfinder")
                        .font(.caption.weight(.semibold))
                        .foregroundStyle(Color.agentGreen)
                    if let kb = attachment.compressedKB {
                        Text("\(kb) KB").font(.caption2).foregroundStyle(.secondary)
                    }
                }
                if attachment.ocrText.isEmpty {
                    Text("未识别到文字，可补充说明后发送")
                        .font(.caption).foregroundStyle(.secondary)
                } else {
                    Text(attachment.ocrText)
                        .font(.caption).foregroundStyle(.primary)
                        .lineLimit(2)
                    Button("填入输入框编辑") { model.insertImageOCRIntoDraft() }
                        .font(.caption2.weight(.medium))
                }
            }
            Spacer(minLength: 4)
            Button("移除图片", systemImage: "xmark.circle.fill") {
                model.clearImageAttachment()
            }
            .labelStyle(.iconOnly)
            .foregroundStyle(.secondary)
        }
        .padding(10)
        .background(Color(uiColor: .secondarySystemBackground), in: .rect(cornerRadius: 14, style: .continuous))
        .accessibilityIdentifier("ocrAttachmentCard")
    }
}

private struct AgentBubble: ViewModifier {
    func body(content: Content) -> some View {
        content
            .padding(.horizontal, 16).padding(.vertical, 14)
            .background(Color(uiColor: .secondarySystemBackground), in: .rect(cornerRadius: 20, style: .continuous))
            .padding(.trailing, 22)
            .frame(maxWidth: .infinity, alignment: .leading)
    }
}

private struct ReplyOption: View {
    let title: String
    let selected: Bool
    let active: Bool
    var multiple = false
    let identifier: String
    let choose: () -> Void

    var body: some View {
        if active {
            Button(action: choose) { label }
                .buttonStyle(.plain)
                .accessibilityIdentifier(identifier)
                .accessibilityAddTraits(selected ? .isSelected : [])
                .accessibilityHint(multiple ? "切换选择" : "发送这条回复")
        } else {
            label
                .accessibilityElement(children: .combine)
                .accessibilityLabel(title)
                .accessibilityAddTraits(selected ? .isSelected : [])
                .accessibilityIdentifier(identifier + (selected ? "-selected" : "-inactive"))
        }
    }

    private var label: some View {
        HStack(spacing: 10) {
            Text(title)
                .font(.subheadline)
                .multilineTextAlignment(.leading)
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)
            if selected || multiple {
                Image(systemName: selected ? "checkmark.circle.fill" : "circle")
                    .font(.title3).accessibilityHidden(true)
            }
        }
        .foregroundStyle(selected || active ? Color.primary : Color.secondary)
        .padding(.horizontal, 11).padding(.vertical, 10)
        .frame(minHeight: 44)
        .overlay {
            RoundedRectangle(cornerRadius: 8, style: .continuous)
                .strokeBorder(selected ? Color.primary : Color.secondary.opacity(active ? 0.65 : 0.45),
                              style: StrokeStyle(lineWidth: selected ? 1.25 : 1, dash: selected || active ? [] : [3, 3]))
        }
        .contentShape(Rectangle())
    }
}
