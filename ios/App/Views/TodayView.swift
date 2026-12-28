import SwiftUI

// Today aggregates server-side progress (mail digests, scheduled tasks) with
// on-device agenda so the app opens on results instead of a blank chat.
struct TodayView: View {
    @Environment(\.dismiss) private var dismiss
    @Environment(Account.self) private var account
    @State private var info: TodayInfo?
    @State private var problem: String?
    @State private var events: [DeviceItem] = []
    @State private var reminders: [DeviceItem] = []
    @State private var deviceReady = false
    let api: Webchat
    let session: CloudSession
    let select: (String) -> Void
    let openTasks: () -> Void
    var openActions: (() -> Void)? = nil

    private var beijing: TimeZone { TimeZone(secondsFromGMT: 8 * 3600)! }

    private var todayEvents: [DeviceItem] {
        let calendar = Calendar.current
        return events.filter { item in
            guard let date = item.date else { return false }
            return calendar.isDate(date, inSameDayAs: .now)
        }
    }

    var body: some View {
        NavigationStack {
            Group {
                if let problem {
                    ContentUnavailableView {
                        Label("暂时无法载入", systemImage: "wifi.exclamationmark")
                    } description: { Text(problem) } actions: {
                        Button("重试") { Task { await reload() } }
                    }
                } else if let info {
                    List {
                        digestSection(info)
                        scheduleSection(info)
                        agendaSection
                        if info.tasks > 0 {
                            Section {
                                Button(action: openTasks) {
                                    Label("全部定时任务（\(info.tasks)）", systemImage: "calendar.badge.clock")
                                }
                            }
                        }
                        if let openActions {
                            Section {
                                Button(action: openActions) {
                                    Label("待确认的 Agent 操作", systemImage: "checkmark.shield")
                                }
                            }
                        }
                    }
                    .refreshable { await reload() }
                } else { ProgressView() }
            }
            .navigationTitle("今日")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { Button("完成") { dismiss() } }
            .task { await reload() }
        }
    }

    @ViewBuilder
    private func digestSection(_ info: TodayInfo) -> some View {
        let enabled = info.digests.filter(\.enabled)
        if !enabled.isEmpty {
            Section("邮件日报") {
                ForEach(enabled, id: \.account) { digest in
                    VStack(alignment: .leading, spacing: 5) {
                        HStack {
                            Text(digest.email).font(.subheadline.weight(.medium)).lineLimit(1)
                            Spacer()
                            if let latest = digest.latest, Webchat.isID(latest) {
                                Button("打开日报") { dismiss(); select(latest) }
                                    .font(.caption.weight(.semibold))
                            }
                        }
                        if let cutoff = digest.cutoff {
                            let time = Date(timeIntervalSince1970: TimeInterval(cutoff))
                            Text(time <= .now ? "本期日报待生成" : "下次北京时间 \(time, format: .dateTime.month().day().hour().minute())")
                                .font(.caption).foregroundStyle(.secondary)
                                .environment(\.timeZone, beijing)
                        }
                        if digest.problem == "reconnect" {
                            Text("Google 授权已失效，请在连接器中重新连接邮箱").font(.caption).foregroundStyle(.orange)
                        } else if digest.problem == "retry" {
                            Text("暂时无法生成，服务器会自动重试").font(.caption).foregroundStyle(.secondary)
                        }
                    }
                    .padding(.vertical, 2)
                }
            }
        }
    }

    @ViewBuilder
    private func scheduleSection(_ info: TodayInfo) -> some View {
        if !info.scheduled.isEmpty {
            Section("接下来 24 小时") {
                ForEach(info.scheduled) { task in
                    Button {
                        dismiss()
                        select(task.conversationId)
                    } label: {
                        HStack(alignment: .top, spacing: 10) {
                            Image(systemName: task.kind == "prompt" ? "sparkles" : "bell.fill")
                                .foregroundStyle(Color.agentGreen).frame(width: 20)
                            VStack(alignment: .leading, spacing: 4) {
                                Text(task.text).font(.subheadline).foregroundStyle(.primary).lineLimit(2)
                                if let next = task.nextRunAt {
                                    Text(Date(timeIntervalSince1970: TimeInterval(next)), format: .dateTime.month().day().hour().minute())
                                        .font(.caption).foregroundStyle(.secondary)
                                        .environment(\.timeZone, beijing)
                                }
                            }
                        }
                        .padding(.vertical, 2)
                    }
                    .buttonStyle(.plain)
                }
            }
        }
    }

    @ViewBuilder
    private var agendaSection: some View {
        if deviceReady {
            if !todayEvents.isEmpty {
                Section("今日日程") {
                    ForEach(todayEvents) { event in
                        HStack {
                            if let date = event.date {
                                Text(date, format: .dateTime.hour().minute())
                                    .font(.caption.monospacedDigit()).foregroundStyle(.secondary)
                                    .frame(width: 48, alignment: .leading)
                            }
                            VStack(alignment: .leading, spacing: 2) {
                                Text(event.title).font(.subheadline)
                                Text(event.detail).font(.caption).foregroundStyle(.secondary)
                            }
                        }
                    }
                }
            }
            if !reminders.isEmpty {
                Section("待办提醒") {
                    ForEach(reminders.prefix(5)) { item in
                        HStack {
                            Image(systemName: "checklist").foregroundStyle(Color.agentGreen).frame(width: 20)
                            VStack(alignment: .leading, spacing: 2) {
                                Text(item.title).font(.subheadline).lineLimit(2)
                                if let date = item.date {
                                    Text(date, format: .dateTime.month().day().hour().minute())
                                        .font(.caption).foregroundStyle(.secondary)
                                }
                            }
                        }
                    }
                    if reminders.count > 5 {
                        Text("另有 \(reminders.count - 5) 条").font(.caption).foregroundStyle(.secondary)
                    }
                }
            }
        }
    }

    private func reload() async {
        problem = nil
        do {
            info = try await api.today(session)
        } catch AgentError.http(401) {
            dismiss()
            account.expire()
            return
        } catch {
            if !Task.isCancelled { problem = error.localizedDescription }
        }
        // Device sections are best-effort: permissions may be off.
        let device = DeviceConnections()
        deviceReady = device.enabled.contains(.events) || device.enabled.contains(.reminders)
        if device.enabled.contains(.events) {
            events = (try? device.upcoming()) ?? []
        }
        if device.enabled.contains(.reminders) {
            reminders = (try? await device.pending()) ?? []
        }
    }
}
