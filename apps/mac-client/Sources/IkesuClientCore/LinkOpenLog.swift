import Foundation
import os

/// One line per step of opening a terminal link in the browser pane, so a link
/// that "does nothing" can be traced from the unified log alone:
///
///     log show --last 10m --predicate 'subsystem == "dev.ikesu.client" AND category == "link"'
///
/// The lines are public, so they never hold a URL, a path, command output or an
/// error text. A link appears only as its shape — scheme, host for web links,
/// extension and length — and a short hash that is the same at every step for
/// the same link, so one click can be followed through the log. Credentials,
/// queries and fragments never reach the line; the hash is salted per process.
public enum LinkOpenLog {
    public static let subsystem = "dev.ikesu.client"
    public static let category = "link"

    private static let logger = Logger(subsystem: subsystem, category: category)
    private static let processSalt = UInt64.random(in: 1...UInt64.max)

    /// A field value. Only fixed identifiers, numbers and link shapes exist;
    /// there is no way to put free text into a line.
    public enum Value {
        case id(String?)
        case bool(Bool?)
        case number(Int?)
        case link(String?)

        public static func int<T: BinaryInteger>(_ value: T?) -> Value { .number(value.map { Int(clamping: $0) }) }
    }

    public static func format(_ step: String, _ fields: KeyValuePairs<String, Value> = [:], salt: UInt64 = 0) -> String {
        var line = identifier(step)
        for (key, value) in fields {
            line += " " + identifier(key) + "=" + render(value, salt: salt)
        }
        return line
    }

    public static func log(_ step: String, _ fields: KeyValuePairs<String, Value> = [:]) {
        let line = format(step, fields, salt: processSalt)
        logger.log("\(line, privacy: .public)")
    }

    static let maxIdentifierLength = 64

    /// Ids are step names, branch names and the ids ikesu hands out (s169,
    /// p7, s169::t838, client ids). Anything else becomes `?`.
    static func identifier(_ raw: String) -> String {
        guard !raw.isEmpty, raw.count <= maxIdentifierLength,
              raw.unicodeScalars.allSatisfy({ allowedIDScalars.contains($0) }) else { return "?" }
        return raw
    }

    private static let allowedIDScalars = CharacterSet(charactersIn: "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.:-|")

    private static func render(_ value: Value, salt: UInt64) -> String {
        switch value {
        case let .id(raw):
            return raw.map(identifier) ?? "-"
        case let .bool(raw):
            return raw.map { $0 ? "true" : "false" } ?? "-"
        case let .number(raw):
            return raw.map(String.init) ?? "-"
        case let .link(raw):
            return raw.map { linkShape($0, salt: salt) } ?? "-"
        }
    }

    /// `kind/ext/len#hash`, e.g. `file/html/71#3fa2c81d` or `https:loopback/-/9#…`.
    /// Never includes raw hostnames, userinfo, queries, fragments, or unknown
    /// extensions (which could carry secrets like `invite.482951`).
    static func linkShape(_ raw: String, salt: UInt64) -> String {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.isEmpty { return "empty" }
        let parts = linkParts(trimmed)
        let ext = parts.path.split(separator: "/").last.map { name -> String in
            guard let dot = name.lastIndex(of: "."), dot != name.startIndex else { return "-" }
            let ext = String(name[name.index(after: dot)...]).lowercased()
            return knownExtensions.contains(ext) ? ext : "-"
        } ?? "-"
        var kind = parts.scheme
        if let hostClass = parts.hostClass {
            kind += ":" + hostClass
        }
        let hash = String(fnv1a(parts.identity, salt: salt) & 0xffff_ffff, radix: 16)
        return "\(kind)/\(ext)/\(parts.path.count)#\(hash)"
    }

    private static let knownExtensions: Set<String> = [
        "html", "htm", "md", "markdown", "txt", "pdf",
        "png", "jpg", "jpeg", "gif", "webp", "svg", "bmp", "ico",
        "mp4", "mov", "webm", "m4a", "mp3", "wav", "ogg",
        "json", "yaml", "yml", "toml", "xml", "csv", "log",
        "go", "swift", "rs", "ts", "tsx", "js", "jsx", "py", "sh", "zsh",
    ]

    private static func classifyScheme(_ raw: String) -> String {
        switch raw.lowercased() {
        case "http": return "http"
        case "https": return "https"
        case "file": return "file"
        default: return "other"
        }
    }

    private static func classifyHost(_ host: String?) -> String? {
        guard let host, !host.isEmpty else { return nil }
        let lower = host.lowercased()
        if lower == "localhost" || lower == "127.0.0.1" || lower == "::1" || lower == "[::1]" {
            return "loopback"
        }
        return "other"
    }

    /// The fixed scheme class, host class (`loopback`/`other`) and decoded path
    /// of a link, without user info, query or fragment. Identity includes port
    /// so distinct localhost servers hash differently.
    private static func linkParts(_ raw: String) -> (scheme: String, hostClass: String?, path: String, identity: String) {
        if raw.hasPrefix("/") || raw.hasPrefix("~/") {
            let path = stripQueryAndFragment(raw)
            return ("file", nil, path, "file:" + path)
        }
        if let components = URLComponents(string: raw), let rawScheme = components.scheme, !rawScheme.isEmpty {
            let scheme = classifyScheme(rawScheme)
            let path = components.path.removingPercentEncoding ?? components.path
            if scheme == "file" {
                return ("file", nil, path, "file:" + path)
            }
            let host = components.host?.isEmpty == false ? components.host : nil
            let port = components.port.map { ":\($0)" } ?? ""
            return (scheme, classifyHost(host), path, rawScheme.lowercased() + "://" + (host ?? "") + port + path)
        }
        // Not a URL Foundation can parse (e.g. unencoded characters): never
        // emit raw substrings; only classify fixed scheme and hash the prefix
        // before query/fragment.
        if let range = raw.range(of: "://") {
            let rawScheme = String(raw[..<range.lowerBound]).lowercased()
            let scheme = classifyScheme(rawScheme)
            var rest = stripQueryAndFragment(String(raw[range.upperBound...]))
            if scheme == "file" {
                return ("file", nil, rest, "file:" + rest)
            }
            var hostPort: String?
            if let slash = rest.firstIndex(of: "/") {
                hostPort = String(rest[..<slash])
                rest = String(rest[slash...])
            } else {
                hostPort = rest
                rest = ""
            }
            if let at = hostPort?.lastIndex(of: "@") {
                hostPort = String(hostPort![hostPort!.index(after: at)...])
            }
            let hostOnly = hostPort.map { hp -> String in
                if let colon = hp.lastIndex(of: ":"), !hp.hasPrefix("[") {
                    return String(hp[..<colon])
                }
                return hp
            }
            return (scheme, classifyHost(hostOnly), rest, rawScheme + "://" + (hostPort ?? "") + rest)
        }
        let path = stripQueryAndFragment(raw)
        return ("other", nil, "", "other:" + path)
    }

    private static func stripQueryAndFragment(_ text: String) -> String {
        if let cut = text.firstIndex(where: { $0 == "?" || $0 == "#" }) {
            return String(text[..<cut])
        }
        return text
    }

    private static func fnv1a(_ text: String, salt: UInt64) -> UInt64 {
        var hash: UInt64 = 0xcbf2_9ce4_8422_2325 ^ salt
        for byte in text.utf8 {
            hash ^= UInt64(byte)
            hash = hash &* 0x0000_0100_0000_01b3
        }
        return hash
    }

    /// A fixed class for an ikesu CLI's stderr, from the error codes ikesu
    /// prints; the text itself is never logged.
    public static func stderrClass(_ data: Data) -> String {
        if data.isEmpty { return "none" }
        let text = String(decoding: data.prefix(4096), as: UTF8.self)
        for entry in knownErrorCodes where text.contains(entry.needle) {
            return entry.label
        }
        return "other"
    }

    /// Extracts only safe structured fields from `ikesu browser <subcommand>` args.
    /// Raw arguments are never logged.
    public static func parseBrowserCommandArgs(_ args: [String]) -> (url: String?, side: String?, workspace: String?) {
        var url: String?
        var side: String?
        var workspace: String?
        var idx = 0
        while idx < args.count {
            let arg = args[idx]
            if arg == "--side", idx + 1 < args.count {
                side = args[idx + 1]
                idx += 2
            } else if arg == "--workspace", idx + 1 < args.count {
                workspace = args[idx + 1]
                idx += 2
            } else if arg.hasPrefix("--") {
                idx += 1
            } else {
                if url == nil { url = arg }
                idx += 1
            }
        }
        return (url, side, workspace)
    }

    static let knownErrorCodes: [(needle: String, label: String)] = [
        ("target_required", "target_required"),
        ("invalid_request", "invalid_request"),
        ("not_found", "not_found"),
        ("unknown_method", "unknown_method"),
        ("unavailable", "unavailable"),
        ("permission_denied", "permission_denied"),
        ("connection refused", "connection_refused"),
        ("no such file", "no_such_file"),
    ]
}
