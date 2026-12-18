import Foundation
import os

/// One line per step of opening a terminal link in the browser pane, so a link
/// that "does nothing" can be traced from the unified log alone:
///
///     log show --last 10m --predicate 'subsystem == "dev.ikesu.client" AND category == "link"'
///
/// Only URLs, paths, space and pane ids and command results are logged, never
/// file contents. The volume is a few lines per click or browser event.
public enum LinkOpenLog {
    public static let subsystem = "dev.ikesu.client"
    public static let category = "link"

    private static let logger = Logger(subsystem: subsystem, category: category)

    /// `step key=value key=value`; a missing value is `-`, and a value with
    /// spaces, quotes or line breaks is quoted so each field stays one token.
    public static func format(_ step: String, _ fields: KeyValuePairs<String, Any?> = [:]) -> String {
        var line = step
        for (key, value) in fields {
            line += " " + key + "=" + render(value)
        }
        return line
    }

    public static func log(_ step: String, _ fields: KeyValuePairs<String, Any?> = [:]) {
        let line = format(step, fields)
        logger.log("\(line, privacy: .public)")
    }

    static let maxValueLength = 600

    private static func render(_ value: Any?) -> String {
        guard let value else { return "-" }
        var text: String
        switch value {
        case let optional as OptionalProtocol:
            guard let wrapped = optional.wrappedValue else { return "-" }
            return render(wrapped)
        case let bool as Bool:
            text = bool ? "true" : "false"
        case let strings as [String]:
            text = "[" + strings.map { render($0) }.joined(separator: ",") + "]"
            return text
        default:
            text = String(describing: value)
        }
        if text.count > maxValueLength {
            text = String(text.prefix(maxValueLength)) + "…"
        }
        if text.isEmpty {
            return "\"\""
        }
        if text.contains(where: { $0 == " " || $0 == "\"" || $0 == "\n" || $0 == "\r" || $0 == "\t" || $0 == "=" }) {
            let escaped = text
                .replacingOccurrences(of: "\\", with: "\\\\")
                .replacingOccurrences(of: "\"", with: "\\\"")
                .replacingOccurrences(of: "\n", with: "\\n")
                .replacingOccurrences(of: "\r", with: "\\r")
                .replacingOccurrences(of: "\t", with: "\\t")
            return "\"" + escaped + "\""
        }
        return text
    }
}

private protocol OptionalProtocol {
    var wrappedValue: Any? { get }
}

extension Optional: OptionalProtocol {
    fileprivate var wrappedValue: Any? {
        switch self {
        case let .some(value): return value
        case .none: return nil
        }
    }
}
