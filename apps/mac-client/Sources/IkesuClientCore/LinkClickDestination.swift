import Foundation

public enum LinkClickDestination: Equatable {
    case external(URL)
    case yunomi(String)
    case browser(String)

    /// Resolves a terminal link click. An invalid Shift-click URL has no destination.
    public static func resolve(
        _ rawURL: String,
        openExternally: Bool,
        openMarkdownWithYunomi: Bool,
        openFileLinksExternally: Bool,
        fileExists: (String) -> Bool
    ) -> Self? {
        if openExternally {
            let url = URLNormalizer.normalize(rawURL).flatMap(URL.init(string:))
                ?? URL(string: rawURL)
                ?? rawURL.addingPercentEncoding(withAllowedCharacters: .urlFragmentAllowed).flatMap(URL.init(string:))
            return url.map(Self.external)
        }

        guard openMarkdownWithYunomi || openFileLinksExternally,
              let path = LocalFileLinkPolicy.localFilePath(from: rawURL) else {
            return .browser(rawURL)
        }
        let useYunomi = openMarkdownWithYunomi && YunomiMarkdownPolicy.isMarkdownFile(atPath: path)
        guard useYunomi || openFileLinksExternally, fileExists(path) else {
            return .browser(rawURL)
        }
        if useYunomi {
            return .yunomi(path)
        }
        return .external(URL(fileURLWithPath: path))
    }
}
