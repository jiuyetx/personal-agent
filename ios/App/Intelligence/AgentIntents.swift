import AppIntents

struct SummarizeIntent: AppIntent {
    static let title: LocalizedStringResource = "在本机整理文本"
    static let description = IntentDescription("使用 Apple 智能提取摘要和待办事项。")
    static let authenticationPolicy: IntentAuthenticationPolicy = .requiresLocalDeviceAuthentication

    @Parameter(title: "原文", requestValueDialog: "要整理哪段文字？")
    var text: String

    func perform() async throws -> some IntentResult & ReturnsValue<String> & ProvidesDialog {
        let summary = try await DeviceModel.summarize(text)
        return .result(value: summary, dialog: "\(summary)")
    }
}

struct AgentShortcuts: AppShortcutsProvider {
    static var appShortcuts: [AppShortcut] {
        AppShortcut(intent: SummarizeIntent(), phrases: [
            "用\(.applicationName)整理文本"
        ], shortTitle: "本机摘要", systemImageName: "text.badge.star")
    }
}
