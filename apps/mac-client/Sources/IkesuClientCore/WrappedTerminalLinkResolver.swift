import Foundation

/// Reassembles URLs and local file paths that wrap across multiple visual rows
/// inside a bordered ikesu pane in Ghostty.
///
/// Because ikesu's TUI renders bordered panes using cursor positioning, Ghostty
/// treats each visual row as an independent non-wrapped line and truncates
/// Cmd+Clicked / hovered links at the pane's right border. This resolver reads
/// the surrounding viewport rows inside the same pane column span and stitches
/// wrapped link continuations back together.
public enum WrappedTerminalLinkResolver {
    private static let verticalBorderScalars: Set<UnicodeScalar> = [
        "│", "┃", "║", "▌", "▎", "▏", "▕", "├", "┤", "┼", "╠", "╣", "╬"
    ]

    private static let horizontalDividerScalars: Set<UnicodeScalar> = [
        "─", "━", "═", "╭", "╮", "╰", "╯", "┌", "┐", "└", "┘", "┬", "┴", "┼"
    ]

    private static let trailingTrimScalars: Set<UnicodeScalar> = [
        ".", ",", ";", ":", "!", "?", "'", "\"", "`", ">", "」", "』", "）", "】", "》", "。", "、"
    ]

    private static let urlAllowedScalars: CharacterSet = {
        var set = CharacterSet.alphanumerics
        set.insert(charactersIn: "-._~:/?#[]@!$&'()*+,;=%")
        return set
    }()

    /// Resolves a potentially wrapped URL or local file path around `(clickRow, clickCol)`.
    ///
    /// - Parameters:
    ///   - lines: Viewport text lines covering a window around `clickRow`.
    ///   - clickRow: 0-based index into `lines` of the clicked/hovered row.
    ///   - clickCol: 0-based terminal display column on `lines[clickRow]`.
    ///   - ghosttyURL: Optional raw URL reported by Ghostty (`GHOSTTY_ACTION_OPEN_URL` / `MOUSE_OVER_LINK`).
    ///   - fileExists: Predicate to verify whether a candidate local file path exists on disk.
    /// - Returns: The reassembled URL/path, or `ghosttyURL` unchanged if it is not a wrapped plain-text fragment.
    public static func resolve(
        lines: [String],
        clickRow: Int,
        clickCol: Int,
        ghosttyURL: String? = nil,
        fileExists: (String) -> Bool = { FileManager.default.fileExists(atPath: $0) }
    ) -> String? {
        guard clickRow >= 0, clickRow < lines.count else { return ghosttyURL }

        // The path belongs to another machine, so files here say nothing about it.
        if let raw = ghosttyURL, LocalFileLinkPolicy.namesOtherHost(raw) { return raw }

        let clickedLine = lines[clickRow]
        let (paneLeft, paneRight) = findPaneBounds(in: clickedLine, aroundCol: max(0, clickCol))
        let paneWidth = max(1, paneRight - paneLeft)
        let localCol = max(0, clickCol - paneLeft)

        // Extract pane-local slices for the contiguous block around clickRow.
        let clickedSlice = sliceByDisplayColumns(clickedLine, from: paneLeft, to: paneRight)
        if isHorizontalDivider(clickedSlice) {
            return ghosttyURL
        }

        var topRow = clickRow
        while topRow > 0 {
            let prev = sliceByDisplayColumns(lines[topRow - 1], from: paneLeft, to: paneRight)
            if isHorizontalDivider(prev) || prev.trimmingCharacters(in: .whitespaces).isEmpty {
                break
            }
            topRow -= 1
        }

        var bottomRow = clickRow
        while bottomRow + 1 < lines.count {
            let next = sliceByDisplayColumns(lines[bottomRow + 1], from: paneLeft, to: paneRight)
            if isHorizontalDivider(next) || next.trimmingCharacters(in: .whitespaces).isEmpty {
                break
            }
            bottomRow += 1
        }

        let block = (topRow...bottomRow).map {
            sliceByDisplayColumns(lines[$0], from: paneLeft, to: paneRight)
        }
        let relRow = clickRow - topRow

        // If Ghostty gave us a URL that doesn't appear on screen (e.g. an OSC 8
        // link with custom anchor text like "[Open PR]"), preserve it untouched
        // (except trimming over-eager trailing annotation on non-existent file:// paths).
        if let raw = ghosttyURL, !raw.isEmpty {
            let displayForm = displayComparable(raw)
            let rowTrimmed = block[relRow].trimmingCharacters(in: .whitespaces)
            let onScreen = rowTrimmed.contains(displayForm)
                || rowTrimmed.contains(raw)
                || (displayForm.count >= 8 && rowTrimmed.contains(String(displayForm.prefix(16))))
            if !onScreen {
                return trimGhosttyOverEagerFilePath(raw, fileExists: fileExists)
            }
        }

        // Extract the token at (relRow, localCol) or matching ghosttyURL.
        guard let stitched = stitchLinkAround(
            block: block,
            row: relRow,
            col: localCol,
            paneWidth: paneWidth,
            ghosttyURL: ghosttyURL,
            fileExists: fileExists
        ) else {
            return ghosttyURL
        }

        if let raw = ghosttyURL, !raw.isEmpty {
            let rawDisplay = displayComparable(raw)
            let stitchedDisplay = displayComparable(stitched)
            // If Ghostty/OSC8 handed us a non-existent file path with trailing
            // annotation garbage (e.g. "...foo.html（15,924"), prefer the trimmed
            // existing file path even when it is shorter than `raw`.
            if !isValidExistingPath(rawDisplay, fileExists: fileExists),
               isValidExistingPath(stitchedDisplay, fileExists: fileExists) {
                return normalizeResult(stitched, preferFileURL: raw.hasPrefix("file://"))
            }
            if stitchedDisplay.count > rawDisplay.count && stitchedDisplay.contains(rawDisplay) {
                return normalizeResult(stitched, preferFileURL: raw.hasPrefix("file://"))
            }
            if stitchedDisplay.count > rawDisplay.count && isValidExistingPath(stitchedDisplay, fileExists: fileExists) {
                return normalizeResult(stitched, preferFileURL: true)
            }
            return trimGhosttyOverEagerFilePath(raw, fileExists: fileExists)
        }

        return normalizeResult(stitched, preferFileURL: false)
    }

    private static func trimGhosttyOverEagerFilePath(_ raw: String, fileExists: (String) -> Bool) -> String {
        let display = displayComparable(raw)
        guard isFilePathLike(display), !isValidExistingPath(display, fileExists: fileExists) else {
            return raw
        }
        if let idx = display.firstIndex(where: { $0 == "(" || $0 == "（" || $0 == "[" || $0 == "【" || $0 == "「" || $0 == "、" || $0 == "。" }) {
            let prefix = String(display[..<idx])
            if !prefix.isEmpty && isValidExistingPath(prefix, fileExists: fileExists) {
                return normalizeResult(prefix, preferFileURL: raw.hasPrefix("file://"))
            }
        }
        return raw
    }

    // MARK: - Stitching

    private struct RowInfo {
        let raw: String
        let trimmedLeft: String
        let trimmed: String
        let leadingSpaces: Int
        let rightEndCol: Int
        let reachesWrapEdge: Bool
    }

    private static func analyzeRow(_ slice: String, paneWidth: Int) -> RowInfo {
        let trimmedRight = trimTrailingSpaces(slice)
        let rightEndCol = displayWidth(trimmedRight)
        var leadingSpaces = 0
        var idx = trimmedRight.startIndex
        while idx < trimmedRight.endIndex && trimmedRight[idx] == " " {
            leadingSpaces += 1
            idx = trimmedRight.index(after: idx)
        }
        let trimmed = String(trimmedRight[idx...])
        // Allow up to 2 columns of slack for wide CJK characters + 1-col right padding.
        let reachesEdge = rightEndCol >= max(1, paneWidth - 3)
        return RowInfo(
            raw: slice,
            trimmedLeft: trimmed,
            trimmed: trimmed,
            leadingSpaces: leadingSpaces,
            rightEndCol: rightEndCol,
            reachesWrapEdge: reachesEdge
        )
    }

    private static func stitchLinkAround(
        block: [String],
        row: Int,
        col: Int,
        paneWidth: Int,
        ghosttyURL: String?,
        fileExists: (String) -> Bool
    ) -> String? {
        let rows = block.map { analyzeRow($0, paneWidth: paneWidth) }
        let current = rows[row]
        guard !current.trimmed.isEmpty else { return nil }

        // Find the token on `row` covering `col` (or matching `ghosttyURL`).
        let tokenRange: (start: String.Index, end: String.Index)?
        if let raw = ghosttyURL, !raw.isEmpty {
            let needle = displayComparable(raw)
            if let r = current.raw.range(of: needle) ?? current.raw.range(of: raw) {
                tokenRange = expandToken(in: current.raw, around: r.lowerBound, seedEnd: r.upperBound)
            } else {
                tokenRange = tokenAtDisplayCol(in: current.raw, col: col)
            }
        } else {
            tokenRange = tokenAtDisplayCol(in: current.raw, col: col)
        }
        guard let range = tokenRange else { return nil }

        var headRow = row
        var tailRow = row
        var pieces: [String] = [String(current.raw[range.start..<range.end])]

        // Check if token starts at the beginning of row's non-whitespace content
        // (so it might be a continuation from the row above).
        let startsAtRowBegin = current.raw[..<range.start].allSatisfy { $0 == " " }
        if startsAtRowBegin && !startsNewLink(pieces[0]) {
            var r = row - 1
            while r >= 0 {
                let prev = rows[r]
                guard let lastTok = lastWhitespaceDelimitedToken(in: prev.trimmed) else { break }
                let prevCouldWrap = prev.reachesWrapEdge
                    || startsNewLink(lastTok)
                    || isLinkContinuationFragment(lastTok)
                guard prevCouldWrap else { break }
                pieces.insert(lastTok, at: 0)
                headRow = r
                if startsNewLink(lastTok) {
                    break
                }
                let prevStartsAtBegin = prev.trimmed == lastTok
                if !prevStartsAtBegin {
                    break
                }
                r -= 1
            }
        }

        // Check if the token on `tailRow` reaches the end of that row's trimmed text
        // (so it might continue onto the next row).
        let endsAtRowEnd = current.raw[range.end...].allSatisfy { $0 == " " }
        let combinedSoFar = pieces.joined()
        if endsAtRowEnd && (startsNewLink(combinedSoFar) || (ghosttyURL != nil && !ghosttyURL!.isEmpty)) {
            let isPath = isFilePathLike(combinedSoFar)
            // If the path already resolves to an existing file on disk, do not
            // glue a following wrapped line (e.g. "(15,924 bytes)") onto it.
            let alreadyCompletePath = isPath && isValidExistingPath(cleanLinkEnd(combinedSoFar), fileExists: fileExists)
            var r = alreadyCompletePath ? rows.count : row + 1
            while r < rows.count {
                let prev = rows[r - 1]
                let next = rows[r]
                guard !next.trimmed.isEmpty else { break }
                if startsNewBlockOrPrompt(next.trimmed) { break }
                guard let firstTok = firstWhitespaceDelimitedToken(in: next.trimmed) else { break }
                if startsNewLink(firstTok) || startsAnnotationToken(firstTok) { break }

                let candidateJoined = pieces.joined() + firstTok
                let prevLooksWrapped: Bool
                if isPath {
                    // For file paths, allow joining if the previous row reached near the
                    // wrap edge OR if joining yields a real existing file on disk.
                    prevLooksWrapped = prev.reachesWrapEdge
                        || prev.rightEndCol >= max(1, (paneWidth * 6) / 10)
                        || isValidExistingPath(cleanLinkEnd(candidateJoined), fileExists: fileExists)
                } else {
                    // For HTTP(S) URLs, require the previous row to reach near the wrap edge
                    // (or end with a URL continuation char and occupy most of the pane)
                    // and the continuation token to consist of valid URL characters.
                    prevLooksWrapped = (prev.reachesWrapEdge || prev.rightEndCol >= max(1, (paneWidth * 7) / 10))
                        && isURLContinuationToken(firstTok)
                }
                guard prevLooksWrapped else { break }

                pieces.append(firstTok)
                tailRow = r

                // If this was a file path and we now hit an existing file, stop cleanly.
                if isPath && isValidExistingPath(cleanLinkEnd(pieces.joined()), fileExists: fileExists) {
                    break
                }
                // Stop if `firstTok` did not reach the end of `next` (there was trailing text after space).
                if firstTok != next.trimmed {
                    break
                }
                r += 1
            }
        }

        _ = headRow
        _ = tailRow

        var joined = cleanLinkEnd(pieces.joined())
        guard !joined.isEmpty else { return nil }

        // If a file path token had a parenthetical annotation attached without a
        // space (e.g. "foo.html(15,924"), trim from the opening paren if that
        // yields an existing file.
        if isFilePathLike(joined) && !isValidExistingPath(joined, fileExists: fileExists) {
            if let parenIdx = joined.firstIndex(where: { $0 == "(" || $0 == "（" }) {
                let prefix = String(joined[..<parenIdx])
                if !prefix.isEmpty && isValidExistingPath(prefix, fileExists: fileExists) {
                    joined = prefix
                }
            }
        }

        if isHTTPURL(joined) {
            return joined
        }
        if isFilePathLike(joined) {
            if isValidExistingPath(joined, fileExists: fileExists) || ghosttyURL != nil {
                return joined
            }
        }
        return nil
    }

    // MARK: - Helpers

    private static func displayComparable(_ raw: String) -> String {
        if raw.hasPrefix("file://"), let url = URL(string: raw), url.isFileURL, !url.path.isEmpty {
            return url.path
        }
        if raw.hasPrefix("file://") {
            let dropped = String(raw.dropFirst("file://".count))
            return dropped.removingPercentEncoding ?? dropped
        }
        return raw
    }

    private static func normalizeResult(_ candidate: String, preferFileURL: Bool) -> String {
        if isHTTPURL(candidate) {
            return candidate
        }
        if candidate.hasPrefix("file://") {
            return candidate
        }
        if candidate.hasPrefix("~/") {
            let expanded = NSString(string: candidate).expandingTildeInPath
            return preferFileURL ? URL(fileURLWithPath: expanded).absoluteString : expanded
        }
        if candidate.hasPrefix("/") {
            return preferFileURL ? URL(fileURLWithPath: candidate).absoluteString : candidate
        }
        return candidate
    }

    private static func isHTTPURL(_ s: String) -> Bool {
        s.hasPrefix("http://") || s.hasPrefix("https://")
    }

    private static func isFilePathLike(_ s: String) -> Bool {
        s.hasPrefix("/") || s.hasPrefix("~/") || s.hasPrefix("file://")
    }

    private static func startsNewLink(_ s: String) -> Bool {
        isHTTPURL(s) || s.hasPrefix("file://") || s.hasPrefix("~/") || s.hasPrefix("/Users/") || s.hasPrefix("/tmp/") || s.hasPrefix("/var/") || s.hasPrefix("/private/") || s.hasPrefix("/opt/") || s.hasPrefix("/etc/") || s.hasPrefix("/Applications/")
    }

    private static func isLinkContinuationFragment(_ s: String) -> Bool {
        !s.isEmpty && !s.contains(" ")
    }

    private static func startsNewBlockOrPrompt(_ trimmed: String) -> Bool {
        let prefixes = ["- ", "* ", "• ", "❯ ", "$ ", "% ", "# ", "⏺ ", "✻ ", "⎿ ", "> "]
        return prefixes.contains(where: { trimmed.hasPrefix($0) })
    }

    private static func startsAnnotationToken(_ token: String) -> Bool {
        guard let first = token.unicodeScalars.first else { return false }
        return ["(", "（", "[", "【", "「", "『", "<"].contains(first)
    }

    private static func isURLContinuationToken(_ token: String) -> Bool {
        let cleaned = cleanLinkEnd(token)
        guard !cleaned.isEmpty else { return false }
        // Reject tokens that contain non-ASCII prose punctuation (e.g. Japanese sentence).
        for scalar in cleaned.unicodeScalars {
            if !urlAllowedScalars.contains(scalar) {
                return false
            }
        }
        return true
    }

    private static func isValidExistingPath(_ candidate: String, fileExists: (String) -> Bool) -> Bool {
        let path: String
        if candidate.hasPrefix("file://"), let url = URL(string: candidate), url.isFileURL {
            path = url.path
        } else if candidate.hasPrefix("file://") {
            let dropped = String(candidate.dropFirst("file://".count))
            path = dropped.removingPercentEncoding ?? dropped
        } else if candidate.hasPrefix("~/") {
            path = NSString(string: candidate).expandingTildeInPath
        } else if candidate.hasPrefix("/") {
            path = candidate
        } else {
            return false
        }
        return !path.isEmpty && fileExists(path)
    }

    private static func cleanLinkEnd(_ raw: String) -> String {
        var s = raw
        // Strip leading wrapper brackets/quotes if any.
        while let first = s.unicodeScalars.first, ["(", "[", "<", "'", "\"", "`", "「", "（", "【"].contains(first) {
            s.removeFirst()
        }
        // Strip unbalanced trailing delimiters and sentence punctuation.
        while let last = s.unicodeScalars.last {
            if trailingTrimScalars.contains(last) {
                s.removeLast()
                continue
            }
            if last == ")" {
                let opens = s.filter { $0 == "(" }.count
                let closes = s.filter { $0 == ")" }.count
                if closes > opens {
                    s.removeLast()
                    continue
                }
            }
            if last == "]" {
                let opens = s.filter { $0 == "[" }.count
                let closes = s.filter { $0 == "]" }.count
                if closes > opens {
                    s.removeLast()
                    continue
                }
            }
            break
        }
        return s
    }

    private static func firstWhitespaceDelimitedToken(in s: String) -> String? {
        guard !s.isEmpty else { return nil }
        if let spaceIdx = s.firstIndex(where: { $0.isWhitespace }) {
            return String(s[..<spaceIdx])
        }
        return s
    }

    private static func lastWhitespaceDelimitedToken(in s: String) -> String? {
        guard !s.isEmpty else { return nil }
        if let spaceIdx = s.lastIndex(where: { $0.isWhitespace }) {
            let after = s.index(after: spaceIdx)
            return after < s.endIndex ? String(s[after...]) : nil
        }
        return s
    }

    private static func expandToken(in s: String, around start: String.Index, seedEnd: String.Index) -> (String.Index, String.Index) {
        var lo = start
        while lo > s.startIndex {
            let prev = s.index(before: lo)
            if s[prev].isWhitespace { break }
            lo = prev
        }
        var hi = seedEnd
        while hi < s.endIndex && !s[hi].isWhitespace {
            hi = s.index(after: hi)
        }
        return (lo, hi)
    }

    private static func tokenAtDisplayCol(in s: String, col: Int) -> (String.Index, String.Index)? {
        var curCol = 0
        var hitIdx: String.Index?
        var idx = s.startIndex
        while idx < s.endIndex {
            let ch = s[idx]
            let w = characterDisplayWidth(ch)
            if col >= curCol && col < curCol + max(1, w) {
                hitIdx = idx
                break
            }
            curCol += w
            idx = s.index(after: idx)
        }
        guard let hit = hitIdx, !s[hit].isWhitespace else { return nil }
        return expandToken(in: s, around: hit, seedEnd: s.index(after: hit))
    }

    private static func trimTrailingSpaces(_ s: String) -> String {
        var end = s.endIndex
        while end > s.startIndex {
            let prev = s.index(before: end)
            if s[prev] == " " || s[prev] == "\t" || s[prev] == "\r" || s[prev] == "\n" {
                end = prev
            } else {
                break
            }
        }
        return String(s[..<end])
    }

    private static func isHorizontalDivider(_ slice: String) -> Bool {
        let trimmed = slice.trimmingCharacters(in: .whitespaces)
        guard !trimmed.isEmpty else { return false }
        var dividerCount = 0
        var total = 0
        for scalar in trimmed.unicodeScalars {
            total += 1
            if horizontalDividerScalars.contains(scalar) {
                dividerCount += 1
            }
        }
        return dividerCount >= 3 && dividerCount * 2 >= total
    }

    // MARK: - Terminal Display Width & Pane Column Slicing

    static func findPaneBounds(in line: String, aroundCol clickCol: Int) -> (left: Int, right: Int) {
        var col = 0
        var left = 0
        var right = Int.max
        for ch in line {
            let w = characterDisplayWidth(ch)
            let isBorder = ch.unicodeScalars.count == 1 && verticalBorderScalars.contains(ch.unicodeScalars.first!)
            if isBorder {
                if col < clickCol {
                    left = col + w
                } else if col >= clickCol && right == Int.max {
                    right = col
                    break
                }
            }
            col += w
        }
        if right == Int.max {
            right = max(col, clickCol + 1)
        }
        if left > right {
            left = 0
        }
        return (left, right)
    }

    static func sliceByDisplayColumns(_ line: String, from startCol: Int, to endCol: Int) -> String {
        guard startCol < endCol else { return "" }
        var out = ""
        var col = 0
        for ch in line {
            let w = characterDisplayWidth(ch)
            let charEnd = col + w
            if charEnd > startCol && col < endCol {
                out.append(ch)
            }
            col = charEnd
            if col >= endCol { break }
        }
        return out
    }

    static func displayWidth(_ s: String) -> Int {
        var total = 0
        for ch in s {
            total += characterDisplayWidth(ch)
        }
        return total
    }

    static func characterDisplayWidth(_ ch: Character) -> Int {
        var width = 0
        for scalar in ch.unicodeScalars {
            let v = scalar.value
            if v < 0x20 || (v >= 0x7F && v < 0xA0) {
                continue
            }
            // Combining marks
            if (0x0300...0x036F).contains(v) || (0x1AB0...0x1AFF).contains(v)
                || (0x1DC0...0x1DFF).contains(v) || (0x20D0...0x20FF).contains(v)
                || (0xFE00...0xFE0F).contains(v) || (0xFE20...0xFE2F).contains(v)
                || v == 0x200D {
                continue
            }
            if isWideScalar(v) {
                width = max(width, 2)
            } else {
                width = max(width, 1)
            }
        }
        return width
    }

    private static func isWideScalar(_ v: UInt32) -> Bool {
        return (0x1100...0x115F).contains(v)
            || (0x2329...0x232A).contains(v)
            || (0x2E80...0x303E).contains(v)
            || (0x3040...0xA4CF).contains(v)
            || (0xAC00...0xD7A3).contains(v)
            || (0xF900...0xFAFF).contains(v)
            || (0xFE10...0xFE19).contains(v)
            || (0xFE30...0xFE6F).contains(v)
            || (0xFF00...0xFF60).contains(v)
            || (0xFFE0...0xFFE6).contains(v)
            || (0x1F300...0x1FAFF).contains(v)
            || (0x20000...0x3FFFD).contains(v)
    }
}
