import SwiftUI
import WebKit

/// The existing deployment finishes OAuth on the web origin. Keep the entire
/// sign-in in a temporary store with no script bridge or persistent GitHub data.
struct GitHubLogin: UIViewRepresentable {
    let endpoint: Endpoint
    let complete: (Result<String, Error>) -> Void

    static func sessionToken(in cookies: [HTTPCookie], for endpoint: Endpoint) -> String? {
        cookies.first {
            $0.name == Webchat.cookieName && $0.domain == endpoint.origin.host() && $0.path == "/" &&
            $0.isSecure && $0.isHTTPOnly && Webchat.isToken($0.value)
        }?.value
    }

    func makeCoordinator() -> Coordinator { Coordinator(login: self) }

    func makeUIView(context: Context) -> WKWebView {
        let config = WKWebViewConfiguration()
        config.websiteDataStore = .nonPersistent()
        let view = WKWebView(frame: .zero, configuration: config)
        view.navigationDelegate = context.coordinator
        view.load(URLRequest(url: endpoint.loginURL))
        return view
    }

    func updateUIView(_ view: WKWebView, context: Context) {}

    static func dismantleUIView(_ view: WKWebView, coordinator: Coordinator) {
        coordinator.finished = true
        view.navigationDelegate = nil
        view.stopLoading()
    }

    @MainActor
    final class Coordinator: NSObject, WKNavigationDelegate {
        let login: GitHubLogin
        var finished = false

        init(login: GitHubLogin) { self.login = login }

        private func finish(_ result: Result<String, Error>) {
            guard !finished else { return }
            finished = true
            login.complete(result)
        }

        func webView(_ view: WKWebView, decidePolicyFor action: WKNavigationAction) async -> WKNavigationActionPolicy {
            guard let url = action.request.url, url.scheme == "https", url.port == nil,
                  url.user == nil, url.password == nil else { return .cancel }
            if action.targetFrame?.isMainFrame == false { return .allow }
            if url.host() == "github.com" { return .allow }
            guard login.endpoint.owns(url) else { return .cancel }
            let paths = ["/auth/github", "/auth/github/callback", "/", "/chat", "/chat/"]
            return paths.contains(url.path) ? .allow : .cancel
        }

        func webView(_ view: WKWebView, decidePolicyFor response: WKNavigationResponse) async -> WKNavigationResponsePolicy {
            guard response.isForMainFrame, let http = response.response as? HTTPURLResponse,
                  let url = http.url, login.endpoint.owns(url) else { return .allow }
            if http.statusCode >= 400 {
                finish(.failure(AgentError.http(http.statusCode)))
                return .cancel
            }
            // The callback sets the cookie on a 303. Inspect the final response,
            // even when WebKit follows that redirect without another action.
            guard ["/", "/chat", "/chat/"].contains(url.path) else { return .allow }
            let cookies = await view.configuration.websiteDataStore.httpCookieStore.allCookies()
            if let value = GitHubLogin.sessionToken(in: cookies, for: login.endpoint) {
                finish(.success(value))
            } else {
                finish(.failure(AgentError.http(401)))
            }
            return .cancel
        }

        func webView(_ view: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
            if (error as? URLError)?.code != .cancelled { finish(.failure(error)) }
        }

        func webView(_ view: WKWebView, didFail navigation: WKNavigation!, withError error: Error) {
            if (error as? URLError)?.code != .cancelled { finish(.failure(error)) }
        }
    }
}
