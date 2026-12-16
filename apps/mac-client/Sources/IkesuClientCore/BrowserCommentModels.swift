import Foundation
import UniformTypeIdentifiers

public struct PaneListEnvelope: Codable, Equatable {
    public let id: String?
    public let result: PaneListResult

    public init(id: String? = nil, result: PaneListResult) {
        self.id = id
        self.result = result
    }
}

public struct PaneListResult: Codable, Equatable {
    public let type: String?
    public let panes: [PaneItem]

    public init(type: String? = nil, panes: [PaneItem]) {
        self.type = type
        self.panes = panes
    }
}

public struct PaneItem: Codable, Equatable {
    public let paneID: String
    public let workspaceID: String
    public let tabID: String
    public let focused: Bool
    public let agent: String?
    public let displayAgent: String?
    public let agentStatus: String?
    public let label: String?
    public let title: String?
    public let terminalTitleStripped: String?
    public let cwd: String?

    enum CodingKeys: String, CodingKey {
        case paneID = "pane_id"
        case workspaceID = "workspace_id"
        case tabID = "tab_id"
        case focused
        case agent
        case displayAgent = "display_agent"
        case agentStatus = "agent_status"
        case label
        case title
        case terminalTitleStripped = "terminal_title_stripped"
        case cwd
    }

    public init(
        paneID: String,
        workspaceID: String,
        tabID: String,
        focused: Bool,
        agent: String? = nil,
        displayAgent: String? = nil,
        agentStatus: String? = nil,
        label: String? = nil,
        title: String? = nil,
        terminalTitleStripped: String? = nil,
        cwd: String? = nil
    ) {
        self.paneID = paneID
        self.workspaceID = workspaceID
        self.tabID = tabID
        self.focused = focused
        self.agent = agent
        self.displayAgent = displayAgent
        self.agentStatus = agentStatus
        self.label = label
        self.title = title
        self.terminalTitleStripped = terminalTitleStripped
        self.cwd = cwd
    }
}

public struct TabPaneTarget: Equatable, Hashable {
    public let paneID: String
    public let workspaceID: String
    public let tabID: String
    public let focused: Bool
    public let agent: String?
    public let agentStatus: String?
    public let label: String?
    public let displayLabel: String

    public init(
        paneID: String,
        workspaceID: String,
        tabID: String,
        focused: Bool,
        agent: String? = nil,
        agentStatus: String? = nil,
        label: String? = nil,
        displayLabel: String? = nil
    ) {
        self.paneID = paneID
        self.workspaceID = workspaceID
        self.tabID = tabID
        self.focused = focused
        self.agent = agent
        self.agentStatus = agentStatus
        self.label = label
        self.displayLabel = displayLabel ?? Self.makeDisplayLabel(
            paneID: paneID,
            focused: focused,
            agent: agent,
            displayAgent: nil,
            agentStatus: agentStatus,
            label: label,
            title: nil,
            terminalTitleStripped: nil
        )
    }

    public static func makeDisplayLabel(
        paneID: String,
        focused: Bool,
        agent: String?,
        displayAgent: String?,
        agentStatus: String?,
        label: String?,
        title: String?,
        terminalTitleStripped: String?
    ) -> String {
        let role: String = {
            for candidate in [label, displayAgent, agent] {
                if let trimmed = candidate?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty {
                    return trimmed
                }
            }
            for titleCandidate in [title, terminalTitleStripped] {
                if let trimmed = titleCandidate?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty {
                    if trimmed.count > 24 {
                        return String(trimmed.prefix(23)) + "…"
                    }
                    return trimmed
                }
            }
            return "shell"
        }()

        var out = "\(paneID) · \(role)"
        if let status = agentStatus?.trimmingCharacters(in: .whitespacesAndNewlines),
           !status.isEmpty,
           status != "unknown" {
            out += " (\(status))"
        }
        if focused {
            out += " ★"
        }
        return out
    }

    public static func filterActiveTabPanes(
        panes: [PaneItem],
        focusedWorkspace: WorkspaceItem
    ) -> [TabPaneTarget] {
        let activeTabID = focusedWorkspace.activeTabID?.trimmingCharacters(in: .whitespacesAndNewlines)
        return panes.compactMap { pane in
            guard pane.workspaceID == focusedWorkspace.workspaceID else { return nil }
            if let activeTabID, !activeTabID.isEmpty, pane.tabID != activeTabID {
                return nil
            }
            let display = makeDisplayLabel(
                paneID: pane.paneID,
                focused: pane.focused,
                agent: pane.agent,
                displayAgent: pane.displayAgent,
                agentStatus: pane.agentStatus,
                label: pane.label,
                title: pane.title,
                terminalTitleStripped: pane.terminalTitleStripped
            )
            return TabPaneTarget(
                paneID: pane.paneID,
                workspaceID: pane.workspaceID,
                tabID: pane.tabID,
                focused: pane.focused,
                agent: pane.agent,
                agentStatus: pane.agentStatus,
                label: pane.label,
                displayLabel: display
            )
        }
    }

    public static func resolveTargetPaneID(
        preferred: String?,
        candidates: [TabPaneTarget]
    ) -> String? {
        if let preferred, candidates.contains(where: { $0.paneID == preferred }) {
            return preferred
        }
        return candidates.first(where: { $0.focused })?.paneID ?? candidates.first?.paneID
    }
}

/// Upright crop-box points (PDF) or oriented source pixels (image), origin at top left.
public struct ReviewLocation: Codable, Equatable {
    public let page: Int?
    public let size: CGSize
    public let point: CGPoint
    public let detail: CGRect

    public init(page: Int?, size: CGSize, point: CGPoint, detail: CGRect) {
        self.page = page
        self.size = size
        self.point = point
        self.detail = detail
    }

    public var label: String {
        let name = page.map { "PDF \($0)ページ目" } ?? "画像"
        return "\(name) · 左上から (\(Int(point.x.rounded())), \(Int(point.y.rounded()))) / \(Int(size.width.rounded()))×\(Int(size.height.rounded())) \(page == nil ? "px" : "pt")"
    }
}

public struct ReviewAttachment: Equatable {
    public let label: String
    public let file: URL

    public init(label: String, file: URL) {
        self.label = label
        self.file = file
    }
}

public struct BrowserSelectionContext: Codable, Equatable {
    public let quote: String
    public let pageURL: String
    public let pageTitle: String
    public let heading: String?
    public let selector: String?
    public let contextBefore: String?
    public let contextAfter: String?
    public let pageX: Double?
    public let pageY: Double?
    public let location: ReviewLocation?

    public init(
        quote: String,
        pageURL: String,
        pageTitle: String,
        heading: String? = nil,
        selector: String? = nil,
        contextBefore: String? = nil,
        contextAfter: String? = nil,
        pageX: Double? = nil,
        pageY: Double? = nil,
        location: ReviewLocation? = nil
    ) {
        self.quote = quote
        self.pageURL = pageURL
        self.pageTitle = pageTitle
        self.heading = heading
        self.selector = selector
        self.contextBefore = contextBefore
        self.contextAfter = contextAfter
        self.pageX = pageX
        self.pageY = pageY
        self.location = location
    }
}

public struct BrowserReviewComment: Equatable, Identifiable {
    public let id: UUID
    public let createdAt: Date
    public let selection: BrowserSelectionContext
    public let comment: String
    public let attachments: [ReviewAttachment]
    /// PNG of what the browser showed when the comment was started. Unlike
    /// attachments it is optional context: a failed capture leaves it nil.
    public let screenshot: URL?

    public init(
        id: UUID = UUID(),
        createdAt: Date = Date(),
        selection: BrowserSelectionContext,
        comment: String,
        attachments: [ReviewAttachment] = [],
        screenshot: URL? = nil
    ) {
        self.id = id
        self.createdAt = createdAt
        self.selection = selection
        self.comment = comment
        self.attachments = attachments
        self.screenshot = screenshot
    }

    /// The same comment without its screenshot, for when the file is gone at send time.
    public func droppingScreenshot() -> BrowserReviewComment {
        BrowserReviewComment(id: id, createdAt: createdAt, selection: selection,
                             comment: comment, attachments: attachments)
    }
}

public enum BrowserCommentPromptFormatter {
    public static func format(comments: [BrowserReviewComment]) -> String {
        guard !comments.isEmpty else { return "" }
        if comments.count == 1 {
            return formatSingle(comments[0])
        }
        return formatBatch(comments)
    }

    private static func formatSingle(_ item: BrowserReviewComment) -> String {
        var lines: [String] = []
        lines.append("[ブラウザレビューコメント]")
        let pageHeader = formattedPageHeader(title: item.selection.pageTitle, url: item.selection.pageURL)
        if !pageHeader.isEmpty {
            lines.append("対象ページ: \(pageHeader)")
        }
        if let location = formattedLocation(heading: item.selection.heading, selector: item.selection.selector) {
            lines.append("箇所: \(location)")
        }
        lines += commentBody(item)
        return lines.joined(separator: "\n")
    }

    private static func formatBatch(_ items: [BrowserReviewComment]) -> String {
        var lines: [String] = []
        lines.append("[ブラウザレビューコメント (\(items.count)件)]")

        let uniqueURLs = Set(items.map { $0.selection.pageURL })
        let shareSinglePage = (uniqueURLs.count == 1)
        if shareSinglePage {
            let first = items[0].selection
            let pageHeader = formattedPageHeader(title: first.pageTitle, url: first.pageURL)
            if !pageHeader.isEmpty {
                lines.append("対象ページ: \(pageHeader)")
            }
        }

        for (index, item) in items.enumerated() {
            lines.append("")
            let sectionLabel = formattedLocation(heading: item.selection.heading, selector: item.selection.selector)
                ?? "コメント \(index + 1)"
            lines.append("### \(index + 1). \(sectionLabel)")
            if !shareSinglePage {
                let pageHeader = formattedPageHeader(title: item.selection.pageTitle, url: item.selection.pageURL)
                if !pageHeader.isEmpty {
                    lines.append("対象ページ: \(pageHeader)")
                }
            }
            lines += commentBody(item)
        }

        return lines.joined(separator: "\n")
    }

    private static func commentBody(_ item: BrowserReviewComment) -> [String] {
        var lines: [String] = []
        let trimmedQuote = item.selection.quote.trimmingCharacters(in: .whitespacesAndNewlines)
        if !trimmedQuote.isEmpty {
            lines.append("選択箇所:")
            lines.append(contentsOf: quotedLines(trimmedQuote))
        } else if let px = item.selection.pageX, let py = item.selection.pageY {
            lines.append("座標: (\(Int(px.rounded())), \(Int(py.rounded())))")
        } else if item.selection.location == nil {
            lines.append("選択箇所:")
            lines.append(contentsOf: quotedLines(item.selection.quote))
        }
        if let surrounding = formattedSurrounding(selection: item.selection) {
            lines.append("前後文脈: \(surrounding)")
        }
        lines.append(contentsOf: visualContext(item))
        lines.append("コメント:")
        lines.append(item.comment.trimmingCharacters(in: .whitespacesAndNewlines))
        return lines
    }

    private static func visualContext(_ item: BrowserReviewComment) -> [String] {
        var lines: [String] = []
        if let location = item.selection.location {
            lines.append("指摘位置: \(location.label)")
            let rect = location.detail
            lines.append("周辺範囲 (左, 上, 幅, 高さ): \([rect.minX, rect.minY, rect.width, rect.height].map { Int($0.rounded()) })")
        }
        if !item.attachments.isEmpty {
            lines.append("添付画像を開いて確認してください。")
            for attachment in item.attachments {
                lines.append("\(attachment.label): \(attachment.file.path)")
            }
        }
        if let screenshot = item.screenshot {
            lines.append("スクショ: \(screenshot.path)")
        }
        return lines
    }

    private static func formattedPageHeader(title: String, url: String) -> String {
        let cleanTitle = title.trimmingCharacters(in: .whitespacesAndNewlines)
        let cleanURL = url.trimmingCharacters(in: .whitespacesAndNewlines)
        switch (cleanTitle.isEmpty, cleanURL.isEmpty) {
        case (false, false):
            return "\(cleanTitle) (\(cleanURL))"
        case (false, true):
            return cleanTitle
        case (true, false):
            return cleanURL
        case (true, true):
            return ""
        }
    }

    private static func formattedLocation(heading: String?, selector: String?) -> String? {
        let h = heading?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let s = selector?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        switch (h.isEmpty, s.isEmpty) {
        case (false, false):
            return "\(h) (\(s))"
        case (false, true):
            return h
        case (true, false):
            return s
        case (true, true):
            return nil
        }
    }

    private static func quotedLines(_ quote: String) -> [String] {
        let trimmed = quote.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.isEmpty { return [">"] }
        return trimmed
            .components(separatedBy: .newlines)
            .map { "> \($0)" }
    }

    private static func formattedSurrounding(selection: BrowserSelectionContext) -> String? {
        let trimmedQuote = selection.quote.trimmingCharacters(in: .whitespacesAndNewlines)
        guard trimmedQuote.count < 40 else { return nil }
        let before = selection.contextBefore?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let after = selection.contextAfter?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        guard !before.isEmpty || !after.isEmpty else { return nil }
        let prefix = before.isEmpty ? "" : "...\(before) "
        let suffix = after.isEmpty ? "" : " \(after)..."
        return "\(prefix)【\(trimmedQuote)】\(suffix)"
    }
}

/// What ⌘V (or ⌘P) does in the browser comment input.
public enum CommentPasteAction: Equatable {
    /// Attach these image files (e.g. screenshots copied in Finder).
    case imageFiles([URL])
    /// Attach the raw image on the pasteboard (e.g. ⌃⇧⌘4 to the clipboard).
    case imageData
    /// Let the text view paste normally.
    case text
}

public enum CommentPasteResolver {
    /// Text wins over image data so copying from apps that add a picture of the
    /// text (Office, Finder's file icon) still pastes text.
    public static func resolve(fileURLs: [URL], hasPlainText: Bool, hasImageData: Bool) -> CommentPasteAction {
        let files = fileURLs.filter(\.isFileURL)
        if !files.isEmpty {
            return files.allSatisfy(isImageFile) ? .imageFiles(files) : .text
        }
        if hasPlainText { return .text }
        return hasImageData ? .imageData : .text
    }

    static func isImageFile(_ url: URL) -> Bool {
        UTType(filenameExtension: url.pathExtension)?.conforms(to: .image) ?? false
    }
}

/// Badge on the toolbar comment button: comments still on the page (not yet
/// dismissed with ✔), so they stay discoverable after their pins scroll away.
public enum BrowserCommentBadge {
    public static func remaining(_ comments: [BrowserReviewComment], onPage pageURL: String?) -> Int {
        guard let pageURL, !pageURL.isEmpty else { return 0 }
        return comments.filter { $0.selection.pageURL == pageURL }.count
    }

    /// nil hides the badge.
    public static func label(for count: Int) -> String? {
        guard count > 0 else { return nil }
        return count > 99 ? "99+" : String(count)
    }
}
