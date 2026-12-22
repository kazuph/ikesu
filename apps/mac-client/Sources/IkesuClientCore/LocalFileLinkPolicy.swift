import Foundation

public enum LocalFileLinkPolicy {
    /// The path of a link to a file on this Mac. A `file://` URL that names
    /// another host is not one, even if the same path exists here.
    public static func localFilePath(from rawURL: String) -> String? {
        localFilePath(from: rawURL, localHost: currentHost())
    }

    static func localFilePath(from rawURL: String, localHost: String) -> String? {
        let trimmed = rawURL.trimmingCharacters(in: .whitespacesAndNewlines)
        let path: String
        if trimmed.hasPrefix("file://") {
            guard !namesOtherHost(trimmed, localHost: localHost) else { return nil }
            if let url = URL(string: trimmed), url.isFileURL, !url.path.isEmpty {
                // The URL already separated its query and fragment; an encoded
                // # or ? left in the path belongs to the file name.
                return url.path
            } else {
                let rest = trimmed.dropFirst("file://".count)
                guard let slash = rest.firstIndex(of: "/") else { return nil }
                let pathWithoutSuffix = withoutQueryOrFragment(String(rest[slash...]))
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

    /// Whether a `file://` URL names a host other than this Mac. Reads the
    /// text, so it also answers for a URL that does not parse.
    static func namesOtherHost(_ rawURL: String) -> Bool {
        namesOtherHost(rawURL, localHost: currentHost())
    }

    private static func namesOtherHost(_ rawURL: String, localHost: String) -> Bool {
        guard rawURL.hasPrefix("file://") else { return false }
        let host = rawURL.dropFirst("file://".count).prefix { $0 != "/" && $0 != "?" && $0 != "#" }.lowercased()
        if host.isEmpty || host == "localhost" || host == "127.0.0.1" { return false }
        return localHost.isEmpty || shortName(host) != shortName(localHost)
    }

    private static func shortName(_ host: String) -> String {
        let name = host.lowercased()
        return name.hasSuffix(".local") ? String(name.dropLast(".local".count)) : name
    }

    /// `gethostname` answers at once; `ProcessInfo.hostName` may wait for DNS.
    private static func currentHost() -> String {
        var buffer = [CChar](repeating: 0, count: 256)
        guard gethostname(&buffer, buffer.count - 1) == 0 else { return "" }
        return String(cString: buffer)
    }

    private static func withoutQueryOrFragment(_ path: String) -> String {
        guard let suffix = path.firstIndex(where: { $0 == "#" || $0 == "?" }) else { return path }
        return String(path[..<suffix])
    }
}
