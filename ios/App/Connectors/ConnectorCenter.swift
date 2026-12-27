import SwiftUI

enum ConnectorKind: String, CaseIterable, Identifiable, Codable, Sendable {
    case gmail, calendar, events, health, reminders
    var id: String { rawValue }
    var google: Bool { self == .gmail || self == .calendar }
    var title: String {
        switch self {
        case .gmail: "Gmail"
        case .calendar: "Google 日历"
        case .events: "日历"
        case .health: "健康"
        case .reminders: "提醒事项"
        }
    }
    var subtitle: String {
        switch self {
        case .gmail: "搜索、阅读、总结和发送邮件"
        case .calendar: "查看和安排 Google 日程"
        case .events: "查看和添加系统日程"
        case .health: "查看今日步数、距离与活动"
        case .reminders: "新建和完成提醒事项"
        }
    }
    func matches(_ search: String) -> Bool {
        let text = search.trimmingCharacters(in: .whitespacesAndNewlines)
        let aliases = switch self {
        case .gmail: "Google 谷歌 邮箱 mail"
        case .calendar: "谷歌 calendar"
        case .events: "Apple iPhone calendar"
        case .health: "Apple iPhone HealthKit"
        case .reminders: "Apple iPhone reminders 待办"
        }
        return text.isEmpty || "\(title) \(subtitle) \(aliases)".localizedCaseInsensitiveContains(text)
    }
}

struct ConnectorIcon: View {
    let kind: ConnectorKind
    var size: CGFloat = 46

    var body: some View {
        ZStack {
            RoundedRectangle(cornerRadius: size * 0.24, style: .continuous)
                .fill(.white)
                .shadow(color: .black.opacity(0.075), radius: 5, y: 2)
            switch kind {
            case .gmail, .calendar:
                Image(kind == .gmail ? "Gmail" : "GoogleCalendar")
                    .resizable().scaledToFit().padding(size * 0.11)
            case .events:
                VStack(spacing: 0) {
                    Text("今天").foregroundStyle(.red).font(.system(size: size * 0.21, weight: .semibold))
                    Text(String(Calendar.current.component(.day, from: .now)))
                        .font(.system(size: size * 0.48, weight: .medium, design: .rounded)).foregroundStyle(.black)
                }
            case .health:
                Image(systemName: "heart.fill").font(.system(size: size * 0.51))
                    .foregroundStyle(LinearGradient(colors: [.pink, .red], startPoint: .top, endPoint: .bottom))
            case .reminders:
                VStack(spacing: size * 0.07) {
                    ForEach([Color.blue, Color.orange, Color.red], id: \.self) { color in
                        HStack(spacing: size * 0.07) {
                            Image(systemName: "circle.inset.filled").font(.system(size: size * 0.16)).foregroundStyle(color)
                            Capsule().fill(Color.gray.opacity(0.36)).frame(width: size * 0.43, height: 1.5)
                        }
                    }
                }
            }
        }
        .frame(width: size, height: size)
        .accessibilityHidden(true)
    }
}

struct ConnectorCenter: View {
    @Environment(Account.self) private var account
    @Environment(\.scenePhase) private var phase
    @State private var device = DeviceConnections()
    @State private var google = GoogleConnections()
    @State private var search = ""
    @State private var linked = false
    @State private var selected: ConnectorKind?
    @FocusState private var searching: Bool

    private func visible(_ kind: ConnectorKind) -> Bool {
        let connected = kind.google ? google.accounts.contains { $0.kind == kind } : device.enabled.contains(kind)
        return kind.matches(search) && connected == linked
    }

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 20) {
                HStack(spacing: 9) {
                    Image(systemName: "magnifyingglass").foregroundStyle(.secondary)
                    TextField("搜索连接器", text: $search)
                        .focused($searching).autocorrectionDisabled().textInputAutocapitalization(.never)
                        .accessibilityIdentifier("connectorSearch")
                    if !search.isEmpty {
                        Button("清除", systemImage: "xmark.circle.fill") { search = "" }
                            .labelStyle(.iconOnly).foregroundStyle(.secondary)
                    }
                }
                .padding(.horizontal, 16).frame(minHeight: 48)
                .background(Color(uiColor: .secondarySystemGroupedBackground), in: Capsule())
                Picker("连接状态", selection: $linked) {
                    Text("可连接").tag(false)
                    Text("已连接").tag(true)
                }.pickerStyle(.segmented)
                let kinds = ConnectorKind.allCases.filter(visible)
                let services = kinds.filter(\.google)
                let devices = kinds.filter { !$0.google }
                if !services.isEmpty { section("Google 服务", kinds: services) }
                if !devices.isEmpty { section("你的设备", kinds: devices) }
                if kinds.isEmpty && !google.loading {
                    ContentUnavailableView(
                        search.isEmpty ? (linked ? "还没有连接器" : "所有连接器已启用") : "没有匹配的连接器",
                        systemImage: search.isEmpty ? "puzzlepiece.extension" : "magnifyingglass",
                        description: Text(search.isEmpty ? (linked ? "在「可连接」中选择需要的服务。" : "在「已连接」中管理账号和权限。") : "试试「日历」或「邮件」。"))
                }
                if google.loading { ProgressView().frame(maxWidth: .infinity) }
                if let problem = google.problem {
                    Text(problem).font(.footnote).foregroundStyle(.secondary)
                }
            }
            .frame(maxWidth: 640)
            .padding(.horizontal, 20).padding(.vertical, 14)
            .frame(maxWidth: .infinity)
        }
        .scrollDismissesKeyboard(.immediately)
        .background(Color(uiColor: .systemGroupedBackground))
        .navigationTitle("连接器")
        .navigationBarTitleDisplayMode(.large)
        .navigationDestination(item: $selected) { kind in
            if kind.google {
                GoogleConnectorView(kind: kind, google: google, device: device)
            } else {
                DeviceConnectorView(kind: kind, device: device)
            }
        }
        .task(id: account.session?.tag) { await google.refresh(account) }
        .onAppear { device.refreshPermissions() }
        .onChange(of: phase) { if phase == .active { device.refreshPermissions() } }
        .refreshable { device.refreshPermissions(); await google.refresh(account) }
    }

    private func section(_ title: String, kinds: [ConnectorKind]) -> some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(title).font(.headline).padding(.horizontal, 6)
            VStack(spacing: 0) {
                ForEach(kinds) { kind in
                    Button {
                        searching = false
                        selected = kind
                    } label: {
                        HStack(spacing: 13) {
                            ConnectorIcon(kind: kind)
                            VStack(alignment: .leading, spacing: 5) {
                                Text(kind.title).font(.body.weight(.medium))
                                Text(kind.subtitle).font(.footnote).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                            }
                            Spacer(minLength: 0)
                            if linked {
                                if kind.google {
                                    Text("\(google.accounts.filter { $0.kind == kind }.count) 个账号")
                                        .font(.caption).foregroundStyle(.secondary)
                                }
                                Image(systemName: "chevron.right").font(.caption.bold()).foregroundStyle(.tertiary)
                            } else {
                                Text("连接").font(.subheadline.weight(.semibold)).foregroundStyle(.blue)
                            }
                        }
                        .padding(.horizontal, 16).padding(.vertical, 17).contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("connector-\(kind.rawValue)")
                    if kind != kinds.last { Divider().padding(.leading, 75) }
                }
            }.background(Color(uiColor: .secondarySystemGroupedBackground), in: .rect(cornerRadius: 23))
        }
    }
}
