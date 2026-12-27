import AuthenticationServices
import UIKit

/// The session belongs to the system browser. We never import its cookies.
@MainActor
final class AuthBrowser: NSObject, ASWebAuthenticationPresentationContextProviding {
    private let window: UIWindow
    private var session: ASWebAuthenticationSession?
    private var continuation: CheckedContinuation<URL, Error>?

    init(window: UIWindow) { self.window = window }

    static func login(_ url: URL) async throws -> URL {
        try await present(url, scheme: "personalagent-login")
    }

    static func connectGoogle(_ url: URL) async throws -> URL {
        try await present(url, scheme: GoogleAuthLink.scheme)
    }

    private static func present(_ url: URL, scheme: String) async throws -> URL {
        guard let window = UIApplication.shared.connectedScenes.compactMap({ $0 as? UIWindowScene })
            .first(where: { $0.activationState == .foregroundActive })?.keyWindow else {
            throw AgentError.unavailable("请返回应用后重试。")
        }
        return try await AuthBrowser(window: window).open(url, scheme: scheme)
    }

    func presentationAnchor(for session: ASWebAuthenticationSession) -> ASPresentationAnchor { window }

    private func open(_ url: URL, scheme: String) async throws -> URL {
        try Task.checkCancellation()
        guard session == nil else { throw AgentError.unavailable("请先完成当前授权。") }
        // The system's presentation context provider and completion references are weak.
        defer { withExtendedLifetime(self) {} }
        return try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { continuation in
                self.continuation = continuation
                let browser = ASWebAuthenticationSession(url: url, callbackURLScheme: scheme) { @Sendable [weak self] callback, error in
                    Task { @MainActor in
                        if let callback { self?.finish(.success(callback)) }
                        else if (error as? ASWebAuthenticationSessionError)?.code == .canceledLogin {
                            self?.finish(.failure(CancellationError()))
                        } else {
                            self?.finish(.failure(error ?? AgentError.invalidResponse))
                        }
                    }
                }
                self.session = browser
                browser.presentationContextProvider = self
                // Allow the account chooser to offer an existing Apple or Google session.
                browser.prefersEphemeralWebBrowserSession = false
                if !browser.start() { finish(.failure(AgentError.unavailable("无法打开系统授权页。"))) }
            }
        } onCancel: {
            Task { @MainActor [weak self] in
                self?.session?.cancel()
                self?.finish(.failure(CancellationError()))
            }
        }
    }

    private func finish(_ result: Result<URL, Error>) {
        let waiting = continuation
        continuation = nil
        session = nil
        waiting?.resume(with: result)
    }
}
