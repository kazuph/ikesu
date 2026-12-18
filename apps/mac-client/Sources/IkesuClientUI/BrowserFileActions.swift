import AppKit
import ImageIO
import UniformTypeIdentifiers
import WebKit

/// Copy and download for the file a browser tab shows (an image, video,
/// audio file or PDF), from the right-click menu.
enum BrowserFileActions {
    static let copyMenuItemIdentifier = NSUserInterfaceItemIdentifier("ikesu.copyShownFile")
    static let downloadMenuItemIdentifier = NSUserInterfaceItemIdentifier("ikesu.downloadShownFile")

    enum Failure: LocalizedError {
        case unreadable(String)
        case badResponse(String)

        var errorDescription: String? {
            switch self {
            case .unreadable(let name): return "\(name) を読めません"
            case .badResponse(let reason): return reason
            }
        }
    }

    /// Whether a page of this MIME type is itself a file worth copying.
    static func isFileMIMEType(_ mimeType: String) -> Bool {
        let type = mimeType.lowercased()
        return type.hasPrefix("image/") || type.hasPrefix("video/") || type.hasPrefix("audio/") || type == "application/pdf"
    }

    /// The two menu items, first in the menu, then a separator.
    static func insertItems(into menu: NSMenu, target: AnyObject, copy: Selector, download: Selector, representedObject: Any? = nil) {
        guard !menu.items.contains(where: { $0.identifier == copyMenuItemIdentifier }) else { return }
        let copyItem = NSMenuItem(title: "ファイルをコピー", action: copy, keyEquivalent: "")
        copyItem.identifier = copyMenuItemIdentifier
        copyItem.target = target
        copyItem.representedObject = representedObject
        let downloadItem = NSMenuItem(title: "ダウンロード", action: download, keyEquivalent: "")
        downloadItem.identifier = downloadMenuItemIdentifier
        downloadItem.target = target
        downloadItem.representedObject = representedObject
        menu.insertItem(NSMenuItem.separator(), at: 0)
        menu.insertItem(downloadItem, at: 0)
        menu.insertItem(copyItem, at: 0)
    }

    /// What goes on the pasteboard, prepared away from the main thread.
    struct PreparedCopy {
        let fileURL: URL
        let png: Data?
        let tiff: Data?
        /// The page showed an image but no picture could be made from it.
        let pictureMissing: Bool
    }

    /// Checks the file is there and readable and, for a picture, encodes it.
    /// `isImage` comes from the shown page's MIME type, so a name without an
    /// image extension still copies as a picture.
    static func prepareCopy(of fileURL: URL, isImage: Bool, fileManager: FileManager = .default) throws -> PreparedCopy {
        var directory: ObjCBool = false
        guard fileManager.fileExists(atPath: fileURL.path, isDirectory: &directory), !directory.boolValue,
              fileManager.isReadableFile(atPath: fileURL.path) else {
            throw Failure.unreadable(fileURL.lastPathComponent)
        }
        let looksLikeImage = isImage || UTType(filenameExtension: fileURL.pathExtension)?.conforms(to: .image) == true
        guard looksLikeImage else { return PreparedCopy(fileURL: fileURL, png: nil, tiff: nil, pictureMissing: false) }
        // The same EXIF orientation the red-pen view applies.
        guard let data = try? Data(contentsOf: fileURL, options: .mappedIfSafe),
              let image = ReviewImage.orientedImage(data) else {
            return PreparedCopy(fileURL: fileURL, png: nil, tiff: nil, pictureMissing: true)
        }
        let png = encode(image, as: .png)
        let tiff = encode(image, as: .tiff)
        return PreparedCopy(fileURL: fileURL, png: png, tiff: tiff, pictureMissing: png == nil && tiff == nil)
    }

    private static func encode(_ image: CGImage, as type: UTType) -> Data? {
        let data = NSMutableData()
        guard let destination = CGImageDestinationCreateWithData(data, type.identifier as CFString, 1, nil) else { return nil }
        CGImageDestinationAddImage(destination, image, nil)
        return CGImageDestinationFinalize(destination) ? data as Data : nil
    }

    /// Puts the file on the pasteboard the way Finder's Copy does, so it can be
    /// pasted into Finder, Slack or a mail. A picture also goes on as an image.
    @discardableResult
    static func write(_ prepared: PreparedCopy, to pasteboard: NSPasteboard = .general) -> Bool {
        let item = NSPasteboardItem()
        item.setString(prepared.fileURL.absoluteString, forType: .fileURL)
        if let tiff = prepared.tiff { item.setData(tiff, forType: .tiff) }
        if let png = prepared.png { item.setData(png, forType: .png) }
        pasteboard.clearContents()
        return pasteboard.writeObjects([item])
    }

    /// Copies a local file into `directory` under a name that is not taken.
    static func saveCopy(of fileURL: URL, into directory: URL, fileManager: FileManager = .default) throws -> URL {
        let destination = BrowserDownloadPolicy.uniqueDestinationURL(in: directory, suggestedFilename: fileURL.lastPathComponent, fileManager: fileManager)
        try fileManager.copyItem(at: fileURL, to: destination)
        return destination
    }

    /// The root of the folders remote files are fetched into.
    static var fetchRoot: URL {
        FileManager.default.temporaryDirectory.appendingPathComponent("ikesu-browser-files", isDirectory: true)
    }

    /// The fetch folder a file lives in, when it is one of ours.
    static func fetchFolder(containing file: URL) -> URL? {
        let root = fetchRoot.standardizedFileURL.resolvingSymlinksInPath().pathComponents
        let parts = file.standardizedFileURL.resolvingSymlinksInPath().pathComponents
        guard parts.count > root.count + 1, Array(parts.prefix(root.count)) == root else { return nil }
        return fetchRoot.appendingPathComponent(parts[root.count], isDirectory: true)
    }

    /// A fresh folder for one remote file.
    static func makeFetchFolder() throws -> URL {
        let folder = fetchRoot.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        return folder
    }

    /// Whether a response really carries the kind of file the page showed:
    /// a 2xx status and the same kind (image, video, audio or PDF). A login
    /// page or an error body is refused. Returns the reason to refuse.
    static func refusal(for response: URLResponse, expectedMIMEType: String) -> String? {
        if let http = response as? HTTPURLResponse {
            // Only a whole file: a 206 or a Content-Range is a piece of it.
            if http.statusCode != 200 || http.value(forHTTPHeaderField: "Content-Range") != nil {
                return "サーバーが \(http.statusCode) を返しました"
            }
        }
        let got = canonicalMIMEType(response.mimeType ?? "")
        let want = canonicalMIMEType(expectedMIMEType)
        let matches = want.hasSuffix("/*") ? got.hasPrefix(String(want.dropLast())) : got == want
        guard isFileMIMEType(got), matches else {
            return "表示していたものと違う形式（\(got.isEmpty ? "不明" : got)）が返りました"
        }
        return nil
    }

    /// One name for MIME types servers spell more than one way.
    static func canonicalMIMEType(_ mimeType: String) -> String {
        let type = mimeType.lowercased().split(separator: ";").first.map { $0.trimmingCharacters(in: .whitespaces) } ?? ""
        let aliases = [
            "image/jpg": "image/jpeg", "image/pjpeg": "image/jpeg", "image/x-png": "image/png",
            "audio/mp3": "audio/mpeg", "audio/x-mp3": "audio/mpeg", "audio/x-m4a": "audio/mp4", "audio/m4a": "audio/mp4",
            "audio/x-wav": "audio/wav", "audio/wave": "audio/wav", "audio/vnd.wave": "audio/wav",
            "video/x-m4v": "video/mp4", "application/x-pdf": "application/pdf",
        ]
        return aliases[type] ?? type
    }
}

/// Fetches a remote file with the web view's own session (its cookies and
/// sign-ins), and keeps it only when the response matches the page.
final class BrowserShownFileFetch: NSObject, WKDownloadDelegate {
    private let folder: URL
    private let expectedMIMEType: String
    private var destination: URL?
    private var refusal: String?
    private var completion: ((Result<URL, Error>) -> Void)?

    init(folder: URL, expectedMIMEType: String, completion: @escaping (Result<URL, Error>) -> Void) {
        self.folder = folder
        self.expectedMIMEType = expectedMIMEType
        self.completion = completion
    }

    func download(_ download: WKDownload, decideDestinationUsing response: URLResponse, suggestedFilename: String, completionHandler: @escaping (URL?) -> Void) {
        if let reason = BrowserFileActions.refusal(for: response, expectedMIMEType: expectedMIMEType) {
            // WebKit may send nothing more after a refused destination, so
            // finish here; a later callback finds the completion spent.
            refusal = reason
            completionHandler(nil)
            download.cancel { _ in }
            finish(.failure(BrowserFileActions.Failure.badResponse(reason)))
            return
        }
        let name = suggestedFilename.isEmpty ? (response.url?.lastPathComponent ?? "download") : suggestedFilename
        let target = BrowserDownloadPolicy.uniqueDestinationURL(in: folder, suggestedFilename: name)
        destination = target
        completionHandler(target)
    }

    func downloadDidFinish(_ download: WKDownload) {
        let size = destination.flatMap { try? $0.resourceValues(forKeys: [.fileSizeKey]).fileSize } ?? 0
        if let destination, refusal == nil, size > 0 {
            finish(.success(destination))
        } else {
            finish(.failure(BrowserFileActions.Failure.badResponse(refusal ?? "取得できませんでした")))
        }
    }

    func download(_ download: WKDownload, didFailWithError error: Error, resumeData: Data?) {
        finish(.failure(refusal.map { BrowserFileActions.Failure.badResponse($0) } ?? error))
    }

    func finish(_ result: Result<URL, Error>) {
        let done = completion
        completion = nil
        done?(result)
    }
}
