import SwiftUI
import WidgetKit

private struct TodayEntry: TimelineEntry {
    let date: Date
    let snapshot: TodayWidgetSnapshot?
}

private struct TodayProvider: TimelineProvider {
    func placeholder(in context: Context) -> TodayEntry {
        TodayEntry(date: .now, snapshot: .init(pending: 1, deliveries: 2, recordedAt: .now))
    }

    func getSnapshot(in context: Context, completion: @escaping (TodayEntry) -> Void) {
        completion(context.isPreview ? placeholder(in: context) : TodayEntry(date: .now, snapshot: .read()))
    }

    func getTimeline(in context: Context, completion: @escaping (Timeline<TodayEntry>) -> Void) {
        let now = Date.now
        let snapshot = TodayWidgetSnapshot.read(now: now)
        var entries = [TodayEntry(date: now, snapshot: snapshot)]
        if let snapshot {
            let until = snapshot.recordedAt.addingTimeInterval(6 * 3600)
            let midnight = Calendar.current.dateInterval(of: .day, for: now)?.end ?? until
            entries.append(TodayEntry(date: min(until, midnight), snapshot: nil))
        }
        completion(Timeline(entries: entries, policy: .after(now.addingTimeInterval(30 * 60))))
    }
}

@main
struct PersonalAgentTodayWidget: Widget {
    var body: some WidgetConfiguration {
        StaticConfiguration(kind: TodayWidgetSnapshot.widget, provider: TodayProvider()) { entry in
            VStack(alignment: .leading, spacing: 8) {
                Label("今日", systemImage: "sun.max").font(.headline)
                if let snapshot = entry.snapshot {
                    Group {
                        Label("\(snapshot.pending) 项待确认", systemImage: "checkmark.shield")
                        Label("\(snapshot.deliveries) 项新交付", systemImage: "doc.text")
                        Text(snapshot.recordedAt, style: .time).font(.caption2).foregroundStyle(.secondary)
                    }.privacySensitive()
                } else {
                    Text("打开 Agent 查看").font(.subheadline).foregroundStyle(.secondary)
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .leading)
            .widgetURL(URL(string: "personalagent://today"))
            .containerBackground(for: .widget) { Color(uiColor: .secondarySystemBackground) }
        }
        .configurationDisplayName("Personal Agent 今日")
        .description("查看待确认与新交付数量。可在 App 设置中开启。")
        .supportedFamilies([.systemSmall, .systemMedium])
    }
}
