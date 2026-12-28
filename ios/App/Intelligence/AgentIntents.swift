import AppIntents
import Foundation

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

struct OpenDelegationIntent: AppIntent {
    static let title: LocalizedStringResource = "打开 Agent 对话"
    static let description = IntentDescription("打开 Personal Agent，继续编辑或输入委托。")
    static let openAppWhenRun = true
    static let authenticationPolicy: IntentAuthenticationPolicy = .requiresLocalDeviceAuthentication
    static let requestKey = "personal-agent.open-delegation"

    @MainActor
    func perform() async throws -> some IntentResult {
        UserDefaults.standard.set(true, forKey: Self.requestKey)
        return .result()
    }
}

struct AgentShortcuts: AppShortcutsProvider {
    static var appShortcuts: [AppShortcut] {
        AppShortcut(intent: SummarizeIntent(), phrases: [
            "用\(.applicationName)整理文本"
        ], shortTitle: "本机摘要", systemImageName: "text.badge.star")
        AppShortcut(intent: OpenDelegationIntent(), phrases: [
            "打开\(.applicationName)对话",
            "用\(.applicationName)委托任务"
        ], shortTitle: "打开对话", systemImageName: "bubble")
    }
}
