import Foundation

/// Pure policy helpers for wrapping Cmd+Clicked local Markdown files with `yunomi`
/// bound to the originating ikesu pane.
public enum YunomiMarkdownPolicy {
    /// Returns the local filesystem path if `rawURL` points to a local `.md` or `.markdown` file.
    public static func localMarkdownFilePath(from rawURL: String) -> String? {
        let trimmed = rawURL.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return nil }
        if trimmed.hasPrefix("http://") || trimmed.hasPrefix("https://") {
            return nil
        }

        let path: String
        if trimmed.hasPrefix("file://") {
            if let url = URL(string: trimmed), url.isFileURL, !url.path.isEmpty {
                path = url.path
            } else {
                var dropped = String(trimmed.dropFirst("file://".count))
                if let hashIdx = dropped.firstIndex(of: "#") {
                    dropped = String(dropped[..<hashIdx])
                }
                if let queryIdx = dropped.firstIndex(of: "?") {
                    dropped = String(dropped[..<queryIdx])
                }
                path = dropped.removingPercentEncoding ?? dropped
            }
        } else if trimmed.hasPrefix("~/") {
            path = NSString(string: trimmed).expandingTildeInPath
        } else if trimmed.hasPrefix("/") {
            path = trimmed
        } else {
            return nil
        }

        var cleanPath = path
        if let hashIdx = cleanPath.firstIndex(of: "#") {
            cleanPath = String(cleanPath[..<hashIdx])
        }
        if let queryIdx = cleanPath.firstIndex(of: "?") {
            cleanPath = String(cleanPath[..<queryIdx])
        }
        guard !cleanPath.isEmpty else { return nil }

        let ext = (cleanPath as NSString).pathExtension.lowercased()
        guard ext == "md" || ext == "markdown" else { return nil }
        return cleanPath
    }

    /// Builds `yunomi` CLI arguments for a local Markdown file and optional ikesu pane ID.
    ///
    /// When `paneID` is present, `--loop --notify-ikesu-pane <paneID>` enables live
    /// two-way interaction (comments, checkboxes, verdicts) back to that exact pane.
    public static func buildArguments(filePath: String, paneID: String?) -> [String] {
        let trimmedPane = paneID?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if !trimmedPane.isEmpty {
            return [filePath, "--loop", "--notify-ikesu-pane", trimmedPane, "--no-open"]
        }
        return ["share", filePath, "--no-open"]
    }

    /// Extracts the loopback serving URL (`http://127.0.0.1:<port>` or `http://localhost:<port>`)
    /// printed by `yunomi` on startup.
    public static func extractServingURL(from output: String) -> String? {
        guard let regex = try? NSRegularExpression(
            pattern: #"https?://(?:127\.0\.0\.1|localhost):\d+(?:/[^\s"'<>]*)?"#,
            options: []
        ) else {
            return nil
        }
        let range = NSRange(output.startIndex..<output.endIndex, in: output)
        guard let match = regex.firstMatch(in: output, options: [], range: range),
              let swiftRange = Range(match.range, in: output) else {
            return nil
        }
        return String(output[swiftRange])
    }

    /// Finds the ikesu pane ID (e.g. `"p13"`) owning `(clickRow, clickCol)` by
    /// scanning upward in the clicked pane's column span for ikesu's pane header
    /// marker `%<number>` (rendered as `├─ %13 ... ─┤`).
    public static func extractPaneIDFromViewport(
        lines: [String],
        clickRow: Int,
        clickCol: Int
    ) -> String? {
        guard clickRow >= 0, clickRow < lines.count else { return nil }
        let (paneLeft, paneRight) = WrappedTerminalLinkResolver.findPaneBounds(
            in: lines[clickRow],
            aroundCol: max(0, clickCol)
        )
        let sliceLeft = max(0, paneLeft - 2)
        let sliceRight = paneRight + 2

        guard let regex = try? NSRegularExpression(pattern: #"(?:─|━|═|├|┌|╭|\s)%(\d+)(?:\s|$)"#, options: []) else {
            return nil
        }

        for r in stride(from: clickRow, through: 0, by: -1) {
            let slice = WrappedTerminalLinkResolver.sliceByDisplayColumns(lines[r], from: sliceLeft, to: sliceRight)
            let range = NSRange(slice.startIndex..<slice.endIndex, in: slice)
            if let match = regex.firstMatch(in: slice, options: [], range: range),
               match.numberOfRanges >= 2,
               let numRange = Range(match.range(at: 1), in: slice) {
                let num = String(slice[numRange])
                if !num.isEmpty {
                    return "p" + num
                }
            }
        }
        return nil
    }
}
