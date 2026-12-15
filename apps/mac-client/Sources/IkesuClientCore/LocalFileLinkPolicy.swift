import Foundation

public enum LocalFileLinkPolicy {
    public static func localFilePath(from rawURL: String) -> String? {
        let trimmed = rawURL.trimmingCharacters(in: .whitespacesAndNewlines)
        let path: String
        if trimmed.hasPrefix("file://") {
            if let url = URL(string: trimmed), url.isFileURL, !url.path.isEmpty {
                path = url.path
            } else {
                let pathWithoutSuffix = withoutQueryOrFragment(String(trimmed.dropFirst("file://".count)))
                path = pathWithoutSuffix.removingPercentEncoding ?? pathWithoutSuffix
            }
        } else if trimmed.hasPrefix("~/") {
            path = NSString(string: trimmed).expandingTildeInPath
        } else if trimmed.hasPrefix("/") {
            path = trimmed
        } else {
            return nil
        }

        let cleanPath = withoutQueryOrFragment(path)
        return cleanPath.isEmpty ? nil : cleanPath
    }

    private static func withoutQueryOrFragment(_ path: String) -> String {
        guard let suffix = path.firstIndex(where: { $0 == "#" || $0 == "?" }) else { return path }
        return String(path[..<suffix])
    }
}
