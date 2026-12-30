import SwiftUI

/// Renders inline Markdown (bold, italic, code, links) into an `AttributedString`.
/// Block-level syntax is handled by `MarkdownParser`/`MarkdownContent` instead,
/// because `AttributedString(markdown:)` drops headings, lists and line breaks.
enum MarkdownRenderer {

    static func render(_ text: String) -> AttributedString {
        let options = AttributedString.MarkdownParsingOptions(
            interpretedSyntax: .full,
            failurePolicy: .returnPartiallyParsedIfPossible
        )
        return (try? AttributedString(markdown: text, options: options)) ?? AttributedString(text)
    }
}

enum MarkdownBlock {
    case heading(Int, String)
    case paragraph([String])
    case bullets([String])
    case numbers([String])
    case code(String)
    case quote([String])
    case rule
}

enum MarkdownParser {

    static func parse(_ source: String) -> [MarkdownBlock] {
        var blocks: [MarkdownBlock] = []
        var paragraph: [String] = []
        var bullets: [String] = []
        var numbers: [String] = []
        var quotes: [String] = []
        var code: [String] = []
        var inCode = false

        func flushInline() {
            if !paragraph.isEmpty { blocks.append(.paragraph(paragraph)); paragraph = [] }
            if !bullets.isEmpty { blocks.append(.bullets(bullets)); bullets = [] }
            if !numbers.isEmpty { blocks.append(.numbers(numbers)); numbers = [] }
            if !quotes.isEmpty { blocks.append(.quote(quotes)); quotes = [] }
        }
        func flushCode() {
            if !code.isEmpty { blocks.append(.code(code.joined(separator: "\n"))); code = [] }
        }

        for raw in source.components(separatedBy: .newlines) {
            let line = raw.hasSuffix("\r") ? String(raw.dropLast()) : raw
            let t = line.trimmingCharacters(in: .whitespaces)

            if inCode {
                if t.hasPrefix("```") { inCode = false; flushCode() }
                else { code.append(line) }
                continue
            }
            if t.hasPrefix("```") { flushInline(); inCode = true; continue }
            if t.isEmpty { flushInline(); continue }
            if isRule(t) { flushInline(); blocks.append(.rule); continue }
            if let level = headingLevel(of: t) {
                flushInline()
                blocks.append(.heading(level, String(t.dropFirst(level).drop(while: { $0 == " " }))))
                continue
            }
            if let item = bulletItem(t) {
                if bullets.isEmpty { flushInline() }
                bullets.append(item)
                continue
            }
            if let item = numberItem(t) {
                if numbers.isEmpty { flushInline() }
                numbers.append(item)
                continue
            }
            if t.hasPrefix(">") {
                if quotes.isEmpty { flushInline() }
                quotes.append(String(t.dropFirst().drop(while: { $0 == " " })))
                continue
            }
            if paragraph.isEmpty { flushInline() }
            paragraph.append(t)
        }
        flushInline()
        if inCode { flushCode() }
        return blocks
    }

    private static func isRule(_ t: String) -> Bool {
        let compact = t.filter { $0 != " " }
        guard compact.count >= 3, let first = compact.first, "-*_".contains(first) else { return false }
        return compact.allSatisfy { $0 == first }
    }

    private static func headingLevel(of t: String) -> Int? {
        var i = t.startIndex, n = 0
        while i < t.endIndex, t[i] == "#", n <= 6 { i = t.index(after: i); n += 1 }
        guard n >= 1, n <= 6 else { return nil }
        if i == t.endIndex { return n }
        return t[i] == " " ? n : nil
    }

    private static func bulletItem(_ t: String) -> String? {
        for marker in ["- ", "* ", "+ "] where t.hasPrefix(marker) {
            return String(t.dropFirst(marker.count))
        }
        return nil
    }

    private static func numberItem(_ t: String) -> String? {
        var i = t.startIndex, digits = 0
        while i < t.endIndex, t[i].isNumber, digits < 10 { i = t.index(after: i); digits += 1 }
        guard digits > 0, i < t.endIndex, t[i] == "." || t[i] == ")" else { return nil }
        let j = t.index(after: i)
        guard j < t.endIndex, t[j] == " " else { return nil }
        return String(t[t.index(after: j)...])
    }
}

/// Block-level Markdown renderer for chat answers and long-form text.
struct MarkdownContent: View {
    let text: String

    var body: some View {
        let blocks = MarkdownParser.parse(text)
        VStack(alignment: .leading, spacing: 10) {
            ForEach(Array(blocks.enumerated()), id: \.offset) { _, block in
                blockView(block)
            }
        }
    }

    @ViewBuilder private func blockView(_ block: MarkdownBlock) -> some View {
        switch block {
        case .heading(let level, let t):
            inlineText(t)
                .font(level <= 1 ? .title3 : level == 2 ? .headline : .subheadline.weight(.semibold))
                .textSelection(.enabled)
        case .paragraph(let lines):
            inlineText(lines.joined(separator: "\n"))
                .lineSpacing(4)
                .textSelection(.enabled)
        case .bullets(let items):
            VStack(alignment: .leading, spacing: 6) {
                ForEach(items.indices, id: \.self) { i in
                    HStack(alignment: .firstTextBaseline, spacing: 8) {
                        Text("•").foregroundStyle(.secondary)
                        inlineText(items[i]).lineSpacing(3).textSelection(.enabled)
                    }
                }
            }
        case .numbers(let items):
            VStack(alignment: .leading, spacing: 6) {
                ForEach(items.indices, id: \.self) { i in
                    HStack(alignment: .firstTextBaseline, spacing: 8) {
                        Text("\(i + 1).")
                            .foregroundStyle(.secondary)
                            .frame(minWidth: 20, alignment: .trailing)
                        inlineText(items[i]).lineSpacing(3).textSelection(.enabled)
                    }
                }
            }
        case .code(let code):
            ScrollView(.horizontal, showsIndicators: false) {
                Text(code)
                    .font(.system(.footnote, design: .monospaced))
                    .textSelection(.enabled)
                    .padding(.horizontal, 12).padding(.vertical, 10)
            }
            .background(Color.secondary.opacity(0.08), in: .rect(cornerRadius: 10, style: .continuous))
        case .quote(let lines):
            HStack(alignment: .top, spacing: 10) {
                RoundedRectangle(cornerRadius: 1.5)
                    .fill(Color.agentGreen.opacity(0.55))
                    .frame(width: 3)
                inlineText(lines.joined(separator: "\n"))
                    .foregroundStyle(.secondary)
                    .lineSpacing(3)
                    .textSelection(.enabled)
            }
        case .rule:
            Divider()
        }
    }

    /// Renders each line separately so soft line breaks survive; block markers
    /// were already consumed by the parser.
    private func inlineText(_ s: String) -> Text {
        var result = Text("")
        for (i, line) in s.components(separatedBy: "\n").enumerated() {
            if i > 0 { result = result + Text("\n") }
            result = result + Text(MarkdownRenderer.render(line))
        }
        return result
    }
}
