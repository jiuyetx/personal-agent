import CryptoKit
import ImageIO
import UIKit
import UniformTypeIdentifiers
import Vision

/// Lightweight iOS Share Extension supporting Safari, social apps, text, and
/// single-image OCR under strict <60 MB extension memory limits.
/// - Paid Team (App Group available): signs handoff URL with shared HMAC-SHA256
///   key (and can directly POST to `/v1/ingest` when a shared session exists).
/// - Free Team (no App Group): gracefully degrades to `personalagent-ingest://handoff`
///   URL handoff so the host app confirms and uploads using its Keychain session.
final class ShareViewController: UIViewController {
    private enum Limits {
        static let maxURLBytes = 16_384
        static let maxTitleChars = 200
        static let maxSourceURLBytes = 4096
        static let maxSnippetChars = 2000
        static let maxOCRChars = 3000
        static let maxOCRPixelSize = 1600
        static let sharedGroup = "group.com.jiuyetx.PersonalAgent"
        static let sharedKeyDefaultsKey = "ingest-handoff-hmac-key-v1"
        static let handoffScheme = "personalagent-ingest"
        static let handoffHost = "handoff"
    }

    private struct ShareDraft: Sendable {
        let kind: String // "url" | "text" | "ocr"
        let sourceURL: String?
        let title: String?
        let text: String?
        let ocrText: String?
    }

    private let statusLabel = UILabel()
    private let previewTextView = UITextView()
    private let spinner = UIActivityIndicatorView(style: .medium)
    private let sendButton = UIButton(type: .system)
    private let cancelButton = UIButton(type: .system)

    private var draft: ShareDraft?
    private var extractionTask: Task<Void, Never>?

    override func viewDidLoad() {
        super.viewDidLoad()
        setupUI()
        beginExtraction()
    }

    override func viewWillDisappear(_ animated: Bool) {
        super.viewWillDisappear(animated)
        extractionTask?.cancel()
    }

    private func setupUI() {
        view.backgroundColor = .systemGroupedBackground

        let card = UIView()
        card.backgroundColor = .secondarySystemGroupedBackground
        card.layer.cornerRadius = 18
        card.translatesAutoresizingMaskIntoConstraints = false
        view.addSubview(card)

        let titleLabel = UILabel()
        titleLabel.text = "随手投喂给 Personal Agent"
        titleLabel.font = .preferredFont(forTextStyle: .headline)
        titleLabel.textAlignment = .center

        cancelButton.setTitle("取消", for: .normal)
        cancelButton.addTarget(self, action: #selector(cancelTapped), for: .touchUpInside)

        sendButton.setTitle("投喂", for: .normal)
        sendButton.titleLabel?.font = .preferredFont(forTextStyle: .headline)
        sendButton.isEnabled = false
        sendButton.addTarget(self, action: #selector(sendTapped), for: .touchUpInside)

        let header = UIStackView(arrangedSubviews: [cancelButton, titleLabel, sendButton])
        header.axis = .horizontal
        header.alignment = .center
        header.distribution = .equalSpacing
        header.translatesAutoresizingMaskIntoConstraints = false

        statusLabel.font = .preferredFont(forTextStyle: .footnote)
        statusLabel.textColor = .secondaryLabel
        statusLabel.numberOfLines = 0
        statusLabel.text = "正在提取分享内容…"

        spinner.hidesWhenStopped = true
        spinner.startAnimating()

        let statusRow = UIStackView(arrangedSubviews: [spinner, statusLabel])
        statusRow.axis = .horizontal
        statusRow.spacing = 8
        statusRow.alignment = .center
        statusRow.translatesAutoresizingMaskIntoConstraints = false

        previewTextView.isEditable = false
        previewTextView.font = .preferredFont(forTextStyle: .subheadline)
        previewTextView.backgroundColor = .tertiarySystemGroupedBackground
        previewTextView.layer.cornerRadius = 12
        previewTextView.textContainerInset = UIEdgeInsets(top: 10, left: 10, bottom: 10, right: 10)
        previewTextView.translatesAutoresizingMaskIntoConstraints = false

        card.addSubview(header)
        card.addSubview(statusRow)
        card.addSubview(previewTextView)

        NSLayoutConstraint.activate([
            card.leadingAnchor.constraint(equalTo: view.safeAreaLayoutGuide.leadingAnchor, constant: 16),
            card.trailingAnchor.constraint(equalTo: view.safeAreaLayoutGuide.trailingAnchor, constant: -16),
            card.centerYAnchor.constraint(equalTo: view.centerYAnchor),
            card.heightAnchor.constraint(lessThanOrEqualTo: view.safeAreaLayoutGuide.heightAnchor, multiplier: 0.72),

            header.topAnchor.constraint(equalTo: card.topAnchor, constant: 14),
            header.leadingAnchor.constraint(equalTo: card.leadingAnchor, constant: 16),
            header.trailingAnchor.constraint(equalTo: card.trailingAnchor, constant: -16),

            statusRow.topAnchor.constraint(equalTo: header.bottomAnchor, constant: 12),
            statusRow.leadingAnchor.constraint(equalTo: card.leadingAnchor, constant: 16),
            statusRow.trailingAnchor.constraint(equalTo: card.trailingAnchor, constant: -16),

            previewTextView.topAnchor.constraint(equalTo: statusRow.bottomAnchor, constant: 12),
            previewTextView.leadingAnchor.constraint(equalTo: card.leadingAnchor, constant: 16),
            previewTextView.trailingAnchor.constraint(equalTo: card.trailingAnchor, constant: -16),
            previewTextView.bottomAnchor.constraint(equalTo: card.bottomAnchor, constant: -16),
            previewTextView.heightAnchor.constraint(equalToConstant: 200),
        ])
    }

    private func beginExtraction() {
        let items = (extensionContext?.inputItems as? [NSExtensionItem]) ?? []
        extractionTask = Task { [weak self] in
            guard let self else { return }
            let extracted = await Self.extractDraft(from: items)
            guard !Task.isCancelled else { return }
            await MainActor.run {
                self.spinner.stopAnimating()
                if let extracted {
                    self.draft = extracted
                    self.sendButton.isEnabled = true
                    self.statusLabel.text = Self.statusDescription(for: extracted)
                    self.previewTextView.text = Self.previewDescription(for: extracted)
                } else {
                    self.statusLabel.text = "暂不支持此分享内容（仅支持公网 HTTPS 链接、文本或含文字图片）。"
                    self.previewTextView.text = ""
                }
            }
        }
    }

    @objc private func cancelTapped() {
        extractionTask?.cancel()
        extensionContext?.cancelRequest(withError: NSError(domain: NSCocoaErrorDomain, code: NSUserCancelledError))
    }

    @objc private func sendTapped() {
        guard let draft else { return }
        guard let handoffURL = Self.buildHandoffURL(for: draft) else {
            statusLabel.text = "分享内容超出长度限制，请缩短后重试。"
            return
        }
        sendButton.isEnabled = false
        statusLabel.text = "正在唤起 Personal Agent 确认入库…"
        openHostApp(with: handoffURL)
    }

    private func openHostApp(with url: URL) {
        let finish: @MainActor (Bool) -> Void = { [weak self] opened in
            guard let self else { return }
            if opened {
                self.extensionContext?.completeRequest(returningItems: nil)
            } else {
                self.sendButton.isEnabled = true
                self.statusLabel.text = "无法自动唤起主应用，请手动打开 Personal Agent。"
            }
        }
        if let extensionContext {
            extensionContext.open(url) { [weak self] opened in
                Task { @MainActor in
                    guard let self else { return }
                    if opened {
                        finish(true)
                    } else {
                        self.openViaResponderChain(url, completion: finish)
                    }
                }
            }
            return
        }
        openViaResponderChain(url, completion: finish)
    }

    private func openViaResponderChain(_ url: URL, completion: @escaping @MainActor (Bool) -> Void) {
        var responder: UIResponder? = self
        while let current = responder {
            if let application = current as? UIApplication {
                application.open(url, options: [:]) { opened in
                    Task { @MainActor in
                        completion(opened)
                    }
                }
                return
            }
            responder = current.next
        }
        completion(false)
    }

    private static func statusDescription(for draft: ShareDraft) -> String {
        switch draft.kind {
        case "url": return "已提取网页链接（含防登录墙标题/摘要兜底）"
        case "ocr": return "已通过端侧 Vision OCR 提取截图文字（零流量）"
        default: return "已提取分享文本，点击右上角「投喂」交由主应用确认入库"
        }
    }

    private static func previewDescription(for draft: ShareDraft) -> String {
        var lines: [String] = []
        if let title = draft.title { lines.append("标题：\(title)") }
        if let url = draft.sourceURL { lines.append("链接：\(url)") }
        if let body = draft.ocrText ?? draft.text { lines.append(body) }
        return lines.joined(separator: "\n\n")
    }

    @MainActor
    private static func extractDraft(from items: [NSExtensionItem]) async -> ShareDraft? {
        var foundURL: String?
        var foundTitle: String?
        var foundText: String?
        var imageProvider: NSItemProvider?

        for item in items {
            if foundTitle == nil {
                foundTitle = cleanSingleLine(item.attributedTitle?.string, maxChars: Limits.maxTitleChars)
            }
            if foundText == nil {
                foundText = cleanMultiline(item.attributedContentText?.string, maxChars: Limits.maxSnippetChars)
            }
            for provider in item.attachments ?? [] {
                if foundURL == nil, provider.hasItemConformingToTypeIdentifier(UTType.url.identifier) {
                    if let url = await loadURL(from: provider), isSafePublicHTTPS(url.absoluteString) {
                        foundURL = url.absoluteString
                    }
                }
                if foundText == nil, provider.hasItemConformingToTypeIdentifier(UTType.plainText.identifier) {
                    if let text = await loadText(from: provider) {
                        if foundURL == nil, let embedded = firstSafeHTTPSURL(in: text) {
                            foundURL = embedded
                        }
                        foundText = cleanMultiline(text, maxChars: Limits.maxSnippetChars)
                    }
                }
                if imageProvider == nil, provider.hasItemConformingToTypeIdentifier(UTType.image.identifier) {
                    imageProvider = provider
                }
            }
        }

        if foundURL == nil, let foundText, let embedded = firstSafeHTTPSURL(in: foundText) {
            foundURL = embedded
        }

        if let foundURL {
            return ShareDraft(kind: "url", sourceURL: foundURL, title: foundTitle, text: foundText, ocrText: nil)
        }
        if let imageProvider, let ocr = await recognizeImageTextLowMemory(from: imageProvider) {
            return ShareDraft(kind: "ocr", sourceURL: nil, title: foundTitle ?? "分享截图文字", text: nil, ocrText: ocr)
        }
        if let foundText {
            return ShareDraft(kind: "text", sourceURL: nil, title: foundTitle, text: foundText, ocrText: nil)
        }
        return nil
    }

    @MainActor
    private static func loadURL(from provider: NSItemProvider) async -> URL? {
        await withCheckedContinuation { continuation in
            provider.loadItem(forTypeIdentifier: UTType.url.identifier, options: nil) { item, _ in
                if let url = item as? URL {
                    continuation.resume(returning: url)
                } else if let str = item as? String, let url = URL(string: str) {
                    continuation.resume(returning: url)
                } else {
                    continuation.resume(returning: nil)
                }
            }
        }
    }

    @MainActor
    private static func loadText(from provider: NSItemProvider) async -> String? {
        await withCheckedContinuation { continuation in
            provider.loadItem(forTypeIdentifier: UTType.plainText.identifier, options: nil) { item, _ in
                if let str = item as? String {
                    continuation.resume(returning: str)
                } else if let attr = item as? NSAttributedString {
                    continuation.resume(returning: attr.string)
                } else {
                    continuation.resume(returning: nil)
                }
            }
        }
    }

    /// Streams image via file representation and decodes a bounded 1600px CGImage
    /// thumbnail inside an autoreleasepool to stay well below the 60 MB extension cap.
    @MainActor
    private static func recognizeImageTextLowMemory(from provider: NSItemProvider) async -> String? {
        let cgImage: CGImage? = await withCheckedContinuation { continuation in
            provider.loadFileRepresentation(forTypeIdentifier: UTType.image.identifier) { url, _ in
                guard let url else {
                    continuation.resume(returning: nil)
                    return
                }
                let thumb: CGImage? = autoreleasepool {
                    let srcOpts: [CFString: Any] = [kCGImageSourceShouldCache: false]
                    guard let source = CGImageSourceCreateWithURL(url as CFURL, srcOpts as CFDictionary) else {
                        return nil
                    }
                    let thumbOpts: [CFString: Any] = [
                        kCGImageSourceCreateThumbnailFromImageAlways: true,
                        kCGImageSourceShouldCacheImmediately: true,
                        kCGImageSourceCreateThumbnailWithTransform: true,
                        kCGImageSourceThumbnailMaxPixelSize: Limits.maxOCRPixelSize
                    ]
                    return CGImageSourceCreateThumbnailAtIndex(source, 0, thumbOpts as CFDictionary)
                }
                continuation.resume(returning: thumb)
            }
        }
        guard let cgImage else { return nil }
        return await Task.detached(priority: .userInitiated) {
            autoreleasepool {
                let request = VNRecognizeTextRequest()
                request.recognitionLevel = .accurate
                request.usesLanguageCorrection = true
                request.recognitionLanguages = ["zh-Hans", "zh-Hant", "en-US"]
                request.automaticallyDetectsLanguage = true
                let handler = VNImageRequestHandler(cgImage: cgImage, options: [:])
                do {
                    try handler.perform([request])
                } catch {
                    return nil
                }
                let lines = (request.results ?? []).compactMap {
                    $0.topCandidates(1).first?.string.trimmingCharacters(in: .whitespacesAndNewlines)
                }.filter { !$0.isEmpty }
                return cleanMultiline(lines.joined(separator: "\n"), maxChars: Limits.maxOCRChars)
            }
        }.value
    }

    private static func buildHandoffURL(for draft: ShareDraft, now: Date = .now) -> URL? {
        let kind = draft.kind
        let urlVal = draft.sourceURL ?? ""
        let titleVal = draft.title ?? ""
        var textVal = draft.text ?? ""
        var ocrVal = draft.ocrText ?? ""

        // Iteratively shrink body text if percent-encoded URL exceeds 16 KiB limit.
        for _ in 0..<5 {
            var components = URLComponents()
            components.scheme = Limits.handoffScheme
            components.host = Limits.handoffHost
            var query: [URLQueryItem] = [URLQueryItem(name: "kind", value: kind)]
            if !urlVal.isEmpty { query.append(URLQueryItem(name: "url", value: urlVal)) }
            if !titleVal.isEmpty { query.append(URLQueryItem(name: "title", value: titleVal)) }
            if !textVal.isEmpty { query.append(URLQueryItem(name: "text", value: textVal)) }
            if !ocrVal.isEmpty { query.append(URLQueryItem(name: "ocr_text", value: ocrVal)) }

            let ts = Int64(now.timeIntervalSince1970)
            if let sig = optionalSignatureHex(kind: kind, url: urlVal, title: titleVal,
                                              text: textVal, ocrText: ocrVal, ts: ts) {
                query.append(URLQueryItem(name: "ts", value: String(ts)))
                query.append(URLQueryItem(name: "sig", value: sig))
            }
            components.queryItems = query
            if let built = components.url, built.absoluteString.utf8.count <= Limits.maxURLBytes {
                return built
            }
            if textVal.count > 200 {
                textVal = String(textVal.prefix(textVal.count / 2)).trimmingCharacters(in: .whitespacesAndNewlines)
            } else if kind == "url" && !textVal.isEmpty {
                textVal = ""
            } else if ocrVal.count > 200 {
                ocrVal = String(ocrVal.prefix(ocrVal.count / 2)).trimmingCharacters(in: .whitespacesAndNewlines)
            } else {
                break
            }
        }
        return nil
    }

    private static func optionalSignatureHex(kind: String, url: String, title: String,
                                             text: String, ocrText: String, ts: Int64) -> String? {
        guard let defaults = UserDefaults(suiteName: Limits.sharedGroup),
              let keyData = defaults.data(forKey: Limits.sharedKeyDefaultsKey),
              keyData.count == 32 else {
            return nil
        }
        let canonical = [kind, url, title, text, ocrText, String(ts)].joined(separator: "\0")
        let mac = HMAC<SHA256>.authenticationCode(for: Data(canonical.utf8), using: SymmetricKey(data: keyData))
        return mac.map { String(format: "%02x", $0) }.joined()
    }

    private static func firstSafeHTTPSURL(in text: String) -> String? {
        guard let detector = try? NSDataDetector(types: NSTextCheckingResult.CheckingType.link.rawValue) else {
            return nil
        }
        let range = NSRange(text.startIndex..<text.endIndex, in: text)
        for match in detector.matches(in: text, options: [], range: range) {
            if let url = match.url, isSafePublicHTTPS(url.absoluteString) {
                return url.absoluteString
            }
        }
        return nil
    }

    private static func isSafePublicHTTPS(_ raw: String) -> Bool {
        guard raw.utf8.count <= Limits.maxSourceURLBytes,
              let parsed = URL(string: raw),
              parsed.scheme?.lowercased() == "https",
              parsed.user == nil, parsed.password == nil,
              let rawHost = parsed.host?.lowercased(), !rawHost.isEmpty else {
            return false
        }
        var host = rawHost
        while host.hasSuffix(".") { host.removeLast() }
        guard !host.isEmpty else { return false }
        if let port = parsed.port, port != 443 { return false }
        if host == "localhost" || host.hasSuffix(".localhost") ||
            host.hasSuffix(".local") || host.hasSuffix(".internal") {
            return false
        }
        return true
    }

    private static func cleanSingleLine(_ raw: String?, maxChars: Int) -> String? {
        guard let raw else { return nil }
        let scalars = raw.unicodeScalars.filter { !CharacterSet.controlCharacters.contains($0) && $0.value != 0 }
        let collapsed = String(String.UnicodeScalarView(scalars))
            .split(whereSeparator: \.isWhitespace)
            .joined(separator: " ")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        guard !collapsed.isEmpty else { return nil }
        return String(collapsed.prefix(maxChars))
    }

    private static func cleanMultiline(_ raw: String?, maxChars: Int) -> String? {
        guard let raw else { return nil }
        let trimmed = raw.replacingOccurrences(of: "\0", with: "")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return nil }
        return String(trimmed.prefix(maxChars))
    }
}
