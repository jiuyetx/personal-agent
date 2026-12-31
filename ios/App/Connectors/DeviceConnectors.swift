import EventKit
import HealthKit
import SwiftUI

struct DeviceItem: Identifiable, Sendable {
    let id: String
    let title: String
    let date: Date?
    let detail: String
    let editable: Bool
}

struct ActivityMetric: Identifiable, Sendable {
    let id: String
    let title: String
    let value: Double?
    let unit: String
    let symbol: String
}

@Observable @MainActor
final class DeviceConnections {
    private let store = EKEventStore()
    private let defaults: UserDefaults
    private(set) var enabled: Set<ConnectorKind> = []
    private(set) var blocked: Set<ConnectorKind> = []

    init(defaults: UserDefaults = .standard) {
        self.defaults = defaults
        refreshPermissions()
    }

    private func key(_ kind: ConnectorKind) -> String { "connectors.enabled." + kind.rawValue }

    func refreshPermissions() {
        for kind in [ConnectorKind.events, .reminders, .health] {
            let allowed: Bool
            if kind == .health {
                // HealthKit never discloses which read permissions a person denied.
                allowed = HKHealthStore.isHealthDataAvailable()
                if allowed { blocked.remove(kind) } else { blocked.insert(kind) }
            } else {
                let status = EKEventStore.authorizationStatus(for: kind == .events ? .event : .reminder)
                allowed = status == .fullAccess
                if status == .restricted || status == .denied { blocked.insert(kind) } else { blocked.remove(kind) }
            }
            if allowed && defaults.bool(forKey: key(kind)) { enabled.insert(kind) }
            else { enabled.remove(kind) }
        }
    }

    func connect(_ kind: ConnectorKind) async throws {
        switch kind {
        case .events: _ = try await store.requestFullAccessToEvents()
        case .reminders: _ = try await store.requestFullAccessToReminders()
        case .health:
            guard HKHealthStore.isHealthDataAvailable() else { throw AgentError.unavailable("这台设备不支持健康数据。") }
            let types = Set(Self.metrics.compactMap { HKObjectType.quantityType(forIdentifier: $0.0) })
            try await HKHealthStore().requestAuthorization(toShare: [], read: types)
        default: throw AgentError.invalidResponse
        }
        defaults.set(true, forKey: key(kind))
        refreshPermissions()
        if !enabled.contains(kind) {
            defaults.removeObject(forKey: key(kind))
            throw AgentError.unavailable("尚未获得完整访问权限。可在系统设置中更改。")
        }
    }

    func disconnect(_ kind: ConnectorKind) {
        defaults.removeObject(forKey: key(kind))
        enabled.remove(kind)
        store.reset()
    }

    private func requireAccess(_ kind: ConnectorKind) throws {
        refreshPermissions()
        guard enabled.contains(kind) else { throw AgentError.unavailable("请先连接\(kind.title)。") }
    }

    func upcoming(includeSubscribed: Bool = true) throws -> [DeviceItem] {
        try requireAccess(.events)
        let range = AgendaWindow.week()
        let calendars = store.calendars(for: .event).filter {
            includeSubscribed || ($0.type != .subscription && $0.type != .birthday && !$0.isSubscribed)
        }
        guard !calendars.isEmpty else { return [] }
        let predicate = store.predicateForEvents(withStart: range.start, end: range.end, calendars: calendars)
        let events = store.events(matching: predicate).filter { $0.status != .canceled }
        return events.sorted { $0.startDate < $1.startDate }.map {
            DeviceItem(id: "\($0.calendarItemIdentifier)-\($0.startDate.timeIntervalSince1970)",
                       title: $0.title ?? "未命名日程", date: $0.startDate,
                       detail: ($0.isAllDay ? "全天 · " : "") + ($0.calendar?.title ?? "系统日历"),
                       editable: false)
        }
    }

    func pending() async throws -> [DeviceItem] {
        try requireAccess(.reminders)
        let predicate = store.predicateForIncompleteReminders(withDueDateStarting: nil, ending: nil, calendars: nil)
        let items: [DeviceItem]? = await withCheckedContinuation { continuation in
            // EventKit invokes this callback off the main actor. Copy only values
            // while on its queue, and never send EKReminder objects between actors.
            store.fetchReminders(matching: predicate) { @Sendable reminders in
                let rows = reminders?.map { reminder in
                    DeviceItem(id: reminder.calendarItemIdentifier, title: reminder.title ?? "提醒事项",
                               date: reminder.dueDateComponents.flatMap { Calendar.current.date(from: $0) },
                               detail: reminder.calendar?.title ?? "提醒事项",
                               editable: reminder.calendar?.allowsContentModifications == true)
                }
                continuation.resume(returning: rows)
            }
        }
        guard let items else { throw AgentError.unavailable("暂时无法读取提醒事项，请重试。") }
        return items.sorted { ($0.date ?? .distantFuture) < ($1.date ?? .distantFuture) }
    }

    func complete(_ item: DeviceItem) throws {
        try requireAccess(.reminders)
        guard let reminder = store.calendarItem(withIdentifier: item.id) as? EKReminder,
              reminder.calendar.allowsContentModifications, reminder.title == item.title, !reminder.isCompleted else {
            throw AgentError.unavailable("提醒已更新或不可编辑，请刷新。")
        }
        reminder.isCompleted = true
        do { try store.save(reminder, commit: true) }
        catch { store.reset(); throw error }
    }

    func create(_ kind: ConnectorKind, title: String, start: Date, end: Date) throws {
        try requireAccess(kind)
        if kind == .events {
            guard let calendar = store.defaultCalendarForNewEvents, calendar.allowsContentModifications else {
                throw AgentError.unavailable("请在系统日历中设置可写的默认日历。")
            }
            let event = EKEvent(eventStore: store)
            event.title = title
            event.calendar = calendar
            event.startDate = start
            event.endDate = end
            try store.save(event, span: .thisEvent, commit: true)
        } else if kind == .reminders {
            guard let calendar = store.defaultCalendarForNewReminders(), calendar.allowsContentModifications else {
                throw AgentError.unavailable("请在系统提醒事项中设置默认列表。")
            }
            let reminder = EKReminder(eventStore: store)
            reminder.title = title
            reminder.calendar = calendar
            reminder.dueDateComponents = Calendar.current.dateComponents([.year, .month, .day, .hour, .minute], from: start)
            reminder.addAlarm(EKAlarm(absoluteDate: start))
            try store.save(reminder, commit: true)
        }
    }

    private static let metrics: [(HKQuantityTypeIdentifier, String, HKUnit, String, String)] = [
        (.stepCount, "步数", .count(), "步", "figure.walk"),
        (.distanceWalkingRunning, "步行和跑步距离", .meterUnit(with: .kilo), "公里", "map"),
        (.activeEnergyBurned, "活动能量", .kilocalorie(), "千卡", "flame.fill"),
        (.appleExerciseTime, "锻炼时间", .minute(), "分钟", "figure.run")
    ]

    static func activityTypes(for question: String) -> Set<HKQuantityTypeIdentifier> {
        let text = question.lowercased()
        var types: Set<HKQuantityTypeIdentifier> = []
        if ["步数", "步數", "多少步", "几步", "幾步", "steps", "step count"].contains(where: text.contains) {
            types.insert(.stepCount)
        }
        if ["距离", "多远", "公里", "千米", "distance", "miles", "kilometer"].contains(where: text.contains) {
            types.insert(.distanceWalkingRunning)
        }
        if ["能量", "热量", "卡路里", "大卡", "千卡", "calories", "kcal", "energy"].contains(where: text.contains) {
            types.insert(.activeEnergyBurned)
        }
        if ["锻炼", "运动时间", "运动时长", "exercise"].contains(where: text.contains) {
            types.insert(.appleExerciseTime)
        }
        return types.isEmpty ? Set(metrics.map { $0.0 }) : types
    }

    static func activityResult(_ rows: [ActivityMetric], approve: (String) async -> Bool) async -> String {
        guard rows.contains(where: { $0.value != nil }) else {
            let names = rows.map(\.title).joined(separator: "、")
            return "今天的\(names)暂无数据。可能没有记录或未允许读取，请在「健康」App 中检查对应权限。"
        }
        let summary = rows.map { metric in
            guard let value = metric.value else { return "\(metric.title)：暂无数据" }
            let number = value.formatted(.number.grouping(.never).precision(.fractionLength(0...2)))
            return "\(metric.title)：\(number) \(metric.unit)"
        }.joined(separator: "\n")
        guard await approve(summary), !Task.isCancelled else {
            return "用户本次没有分享健康数据，请勿推测数值或重复请求。"
        }
        return "iPhone 健康（今天）\n" + summary
    }

    /// Only approved values leave the device. Unavailable data is never zero.
    func deviceTool(_ tool: String, question: String, approveHealth: (String) async -> Bool) async -> String {
        refreshPermissions()
        do {
            switch tool {
            case "device_activity":
                let rows = try await today(types: Self.activityTypes(for: question))
                return await Self.activityResult(rows, approve: approveHealth)
            case "device_events":
                try requireAccess(.events)
                let rows = try upcoming(includeSubscribed: false)
                guard !rows.isEmpty else { return "iPhone calendar: no events in the next seven days." }
                var lines = ["iPhone calendar, next seven days:"]
                for item in rows.prefix(15) {
                    let when = item.date.map { $0.formatted(date: .abbreviated, time: .shortened) } ?? "no time"
                    lines.append("- \(when) \(item.title) (\(item.detail))")
                }
                if rows.count > 15 { lines.append("- … and \(rows.count - 15) more") }
                return lines.joined(separator: "\n")
            case "device_reminders":
                try requireAccess(.reminders)
                let rows = try await pending()
                guard !rows.isEmpty else { return "iPhone reminders: nothing incomplete." }
                var lines = ["iPhone reminders, incomplete:"]
                for item in rows.prefix(15) {
                    let when = item.date.map { $0.formatted(date: .abbreviated, time: .shortened) } ?? "no due date"
                    lines.append("- \(item.title) — \(when) (\(item.detail))")
                }
                if rows.count > 15 { lines.append("- … and \(rows.count - 15) more") }
                return lines.joined(separator: "\n")
            default:
                return "error: unknown device tool"
            }
        } catch {
            let message = (error as? LocalizedError)?.errorDescription ?? error.localizedDescription
            return "Device data unavailable: \(message)"
        }
    }

    func today(types: Set<HKQuantityTypeIdentifier>? = nil) async throws -> [ActivityMetric] {
        try requireAccess(.health)
        let health = HKHealthStore()
        let now = Date.now
        let range = HKQuery.predicateForSamples(withStart: Calendar.current.startOfDay(for: now), end: now,
                                                 options: .strictStartDate)
        var results: [ActivityMetric] = []
        for (id, title, unit, label, symbol) in Self.metrics {
            if let types, !types.contains(id) { continue }
            guard let type = HKObjectType.quantityType(forIdentifier: id) else { continue }
            try Task.checkCancellation()
            let query = HKStatisticsQueryDescriptor(predicate: .quantitySample(type: type, predicate: range),
                                                    options: .cumulativeSum)
            let result = try? await query.result(for: health)
            results.append(ActivityMetric(id: id.rawValue, title: title,
                value: result?.sumQuantity()?.doubleValue(for: unit), unit: label, symbol: symbol))
        }
        return results
    }
}

struct AgendaWindow {
    let start: Date
    let end: Date

    static func week(now: Date = .now, calendar: Calendar = .current) -> Self {
        let today = calendar.startOfDay(for: now)
        return Self(start: today, end: calendar.date(byAdding: .day, value: 7, to: today) ?? today.addingTimeInterval(604800))
    }
}

struct AgendaEditor: View {
    let reminder: Bool
    let destination: String
    let save: (String, Date, Date, String) async throws -> Void
    @Environment(\.dismiss) private var dismiss
    @State private var title: String

    init(reminder: Bool, destination: String, title: String = "",
         save: @escaping (String, Date, Date, String) async throws -> Void) {
        self.reminder = reminder
        self.destination = destination
        self._title = State(initialValue: title)
        self.save = save
    }

    @State private var start = Date.now.addingTimeInterval(3600)
    @State private var end = Date.now.addingTimeInterval(7200)
    @State private var eventID = UUID().uuidString.lowercased().replacingOccurrences(of: "-", with: "")
    @State private var busy = false
    @State private var errorMessage: String?

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    TextField("标题", text: $title)
                    DatePicker(reminder ? "到期提醒" : "开始", selection: $start)
                        .onChange(of: start) { if start >= end { end = start.addingTimeInterval(3600) } }
                    if !reminder { DatePicker("结束", selection: $end) }
                } footer: { Text("将保存到\(destination)。") }
                if let errorMessage { Text(errorMessage).foregroundStyle(.red) }
            }
            .disabled(busy)
            .interactiveDismissDisabled(busy || !title.isEmpty)
            .navigationTitle(reminder ? "新建提醒" : "新建日程")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button("取消") { dismiss() }.disabled(busy) }
                ToolbarItem(placement: .confirmationAction) {
                    Button("保存") {
                        busy = true
                        Task {
                            defer { busy = false }
                            do {
                                try await save(title.trimmingCharacters(in: .whitespacesAndNewlines), start, end, eventID)
                                dismiss()
                            } catch { errorMessage = error.localizedDescription }
                        }
                    }
                    .disabled(title.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || (!reminder && start >= end) || busy)
                }
            }
        }
    }
}

struct DeviceConnectorView: View {
    let kind: ConnectorKind
    let device: DeviceConnections
    @Environment(\.scenePhase) private var phase
    @State private var items: [DeviceItem] = []
    @State private var metrics: [ActivityMetric] = []
    @State private var busy = false
    @State private var problem: String?
    @State private var adding = false
    @State private var confirming = false
    @State private var completing: DeviceItem?
    @Environment(\.openURL) private var openURL

    private var connected: Bool { device.enabled.contains(kind) }
    private var explanation: String {
        switch kind {
        case .events: "查看今天起七天内的活动。手动新建的日程会保存到系统默认日历。"
        case .reminders: "查看未完成的提醒，添加到系统默认列表，或确认完成一条提醒。"
        default: "只读今天的步数、步行和跑步距离、活动能量、锻炼时间。你可以分别选择允许读取的项目。"
        }
    }

    var body: some View {
        List {
            Section {
                HStack(spacing: 14) {
                    ConnectorIcon(kind: kind)
                    VStack(alignment: .leading, spacing: 5) {
                        Text(kind.title).font(.headline)
                        Text(explanation).font(.footnote).foregroundStyle(.secondary)
                    }
                }.padding(.vertical, 6)
                if !connected {
                    if device.blocked.contains(kind) {
                        if kind == .health { Text("此设备不支持健康数据。") }
                        else {
                            Button("前往系统设置") {
                                if let url = URL(string: UIApplication.openSettingsURLString) { openURL(url) }
                            }
                        }
                    } else {
                        Button("连接\(kind.title)") {
                            Task {
                                busy = true
                                do { try await device.connect(kind); problem = nil }
                                catch { problem = error.localizedDescription }
                                busy = false
                                if connected { await load() }
                            }
                        }
                        .disabled(busy).accessibilityIdentifier("requestDeviceAccess")
                    }
                }
            } footer: {
                Label(kind == .health
                      ? "在这里查看的数据仅保留在本机。对话中会先显示要发送的指标，确认后才发给云端模型。"
                      : "在这里查看的数据仅保留在本机。对话中按需读取的数据会发送给云端模型。",
                      systemImage: "iphone")
            }
            if let problem { Text(problem).foregroundStyle(.secondary) }
            if connected {
                if kind == .health {
                    Section {
                        ForEach(metrics) { metric in
                            HStack {
                                Label(metric.title, systemImage: metric.symbol)
                                Spacer()
                                if let value = metric.value {
                                    Text(value, format: .number.precision(.fractionLength(0...2)))
                                    Text(metric.unit).foregroundStyle(.secondary)
                                } else { Text("暂无数据").foregroundStyle(.secondary) }
                            }
                        }
                    } header: { Text("今日活动") } footer: {
                        Text("启用连接器不代表已授权全部指标。未授权或没有记录的项目会显示暂无数据。可在「健康」App 中管理权限。")
                    }
                } else {
                    Section(kind == .events ? "未来七天" : "未完成") {
                        Button { adding = true } label: {
                            Label(kind == .events ? "新建日程" : "新建提醒", systemImage: "plus.circle")
                        }
                        if items.isEmpty && !busy { Text("暂无记录").foregroundStyle(.secondary) }
                        ForEach(items) { item in
                            HStack {
                                if kind == .reminders && item.editable {
                                    Button("完成提醒", systemImage: "circle") { completing = item }
                                        .labelStyle(.iconOnly).buttonStyle(.borderless)
                                }
                                VStack(alignment: .leading, spacing: 4) {
                                    Text(item.title)
                                    if let date = item.date { Text(date, format: .dateTime.month().day().hour().minute()).font(.subheadline) }
                                    Text(item.detail).font(.footnote).foregroundStyle(.secondary)
                                }
                            }
                        }
                    }
                }
                Section {
                    Button("断开连接", role: .destructive) { confirming = true }
                }
            }
            if busy { ProgressView() }
        }
        .navigationTitle(kind.title).navigationBarTitleDisplayMode(.inline)
        .task { await load() }
        .refreshable { await load() }
        .onChange(of: phase) {
            if phase == .active {
                device.refreshPermissions()
                if connected { Task { await load() } }
                else { items = []; metrics = [] }
            }
        }
        .confirmationDialog("断开后应用将停止读取。系统权限可在设置中单独撤销。", isPresented: $confirming, titleVisibility: .visible) {
            Button("断开连接", role: .destructive) {
                device.disconnect(kind); items = []; metrics = []; problem = nil
            }
        }
        .confirmationDialog("完成「\(completing?.title ?? "")」？",
            isPresented: Binding(get: { completing != nil }, set: { if !$0 { completing = nil } }),
            titleVisibility: .visible, presenting: completing) { item in
                Button("标记为完成") {
                    do { try device.complete(item); Task { await load() } }
                    catch { problem = error.localizedDescription }
                }
            }
        .sheet(isPresented: $adding, onDismiss: { Task { await load() } }) {
            AgendaEditor(reminder: kind == .reminders, destination: kind == .events ? "系统默认日历" : "系统默认提醒列表") { title, start, end, _ in
                try device.create(kind, title: title, start: start, end: end)
            }
        }
    }

    private func load() async {
        guard connected, !busy else { return }
        busy = true
        defer { busy = false }
        problem = nil
        do {
            if kind == .health {
                let result = try await device.today()
                if connected { metrics = result }
            } else {
                let result = kind == .events ? try device.upcoming() : try await device.pending()
                if connected { items = result }
            }
        } catch { if !Task.isCancelled { problem = error.localizedDescription } }
    }
}
