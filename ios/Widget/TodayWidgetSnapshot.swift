import Foundation

/// Only opt-in counts and their timestamp cross the App Group boundary.
struct TodayWidgetSnapshot: Codable {
    static let group = "group.com.jiuyetx.PersonalAgent"
    static let preference = "today-widget-enabled"
    static let widget = "PersonalAgentToday"
    private static let key = "today-widget-summary-v1"

    let pending: Int
    let deliveries: Int
    let recordedAt: Date

    static func read(now: Date = .now) -> TodayWidgetSnapshot? {
        guard let data = UserDefaults(suiteName: group)?.data(forKey: key),
              let snapshot = try? JSONDecoder().decode(Self.self, from: data),
              now >= snapshot.recordedAt, now.timeIntervalSince(snapshot.recordedAt) < 6 * 3600,
              Calendar.current.isDate(now, inSameDayAs: snapshot.recordedAt) else { return nil }
        return snapshot
    }

    static func write(_ snapshot: TodayWidgetSnapshot?) {
        guard let defaults = UserDefaults(suiteName: group) else { return }
        if let snapshot, let data = try? JSONEncoder().encode(snapshot) { defaults.set(data, forKey: key) }
        else { defaults.removeObject(forKey: key) }
    }
}
