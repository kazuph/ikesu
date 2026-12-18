import AppKit
import UniformTypeIdentifiers

/// Copy and download for the file a browser tab shows (an image, video,
/// audio file or PDF), from the right-click menu.
enum BrowserFileActions {
    static let copyMenuItemIdentifier = NSUserInterfaceItemIdentifier("ikesu.copyShownFile")
    static let downloadMenuItemIdentifier = NSUserInterfaceItemIdentifier("ikesu.downloadShownFile")

    /// Whether a page of this MIME type is itself a file worth copying.
    static func isFileMIMEType(_ mimeType: String) -> Bool {
        let type = mimeType.lowercased()
        return type.hasPrefix("image/") || type.hasPrefix("video/") || type.hasPrefix("audio/") || type == "application/pdf"
    }

    /// The two menu items, first in the menu, then a separator.
    static func insertItems(into menu: NSMenu, target: AnyObject, copy: Selector, download: Selector) {
        guard !menu.items.contains(where: { $0.identifier == copyMenuItemIdentifier }) else { return }
        let copyItem = NSMenuItem(title: "ファイルをコピー", action: copy, keyEquivalent: "")
        copyItem.identifier = copyMenuItemIdentifier
        copyItem.target = target
        let downloadItem = NSMenuItem(title: "ダウンロード", action: download, keyEquivalent: "")
        downloadItem.identifier = downloadMenuItemIdentifier
        downloadItem.target = target
        menu.insertItem(NSMenuItem.separator(), at: 0)
        menu.insertItem(downloadItem, at: 0)
        menu.insertItem(copyItem, at: 0)
    }

    /// Puts the file on the pasteboard the way Finder's Copy does, so it can be
    /// pasted into Finder, Slack or a mail. An image also carries its picture,
    /// for apps that only take images.
    static func writeToPasteboard(_ fileURL: URL, pasteboard: NSPasteboard = .general) -> Bool {
        let item = NSPasteboardItem()
        item.setString(fileURL.absoluteString, forType: .fileURL)
        if let type = UTType(filenameExtension: fileURL.pathExtension), type.conforms(to: .image),
           let image = NSImage(contentsOf: fileURL), let tiff = image.tiffRepresentation {
            item.setData(tiff, forType: .tiff)
            if let png = NSBitmapImageRep(data: tiff)?.representation(using: .png, properties: [:]) {
                item.setData(png, forType: .png)
            }
        }
        pasteboard.clearContents()
        return pasteboard.writeObjects([item])
    }

    /// Copies a local file into `directory` under a name that is not taken.
    static func saveCopy(of fileURL: URL, into directory: URL, fileManager: FileManager = .default) throws -> URL {
        let destination = BrowserDownloadPolicy.uniqueDestinationURL(in: directory, suggestedFilename: fileURL.lastPathComponent, fileManager: fileManager)
        try fileManager.copyItem(at: fileURL, to: destination)
        return destination
    }

    /// A local copy of the shown file: the file itself, or a remote file
    /// fetched into a temporary folder.
    static func localFile(for url: URL, completion: @escaping (Result<URL, Error>) -> Void) {
        if url.isFileURL {
            completion(.success(url))
            return
        }
        let task = URLSession.shared.downloadTask(with: url) { temporary, response, error in
            let result: Result<URL, Error>
            if let temporary {
                do {
                    let folder = FileManager.default.temporaryDirectory.appendingPathComponent("ikesu-browser-files", isDirectory: true)
                        .appendingPathComponent(UUID().uuidString, isDirectory: true)
                    try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
                    let name = response?.suggestedFilename ?? url.lastPathComponent
                    let destination = BrowserDownloadPolicy.uniqueDestinationURL(in: folder, suggestedFilename: name)
                    try FileManager.default.moveItem(at: temporary, to: destination)
                    result = .success(destination)
                } catch {
                    result = .failure(error)
                }
            } else {
                result = .failure(error ?? URLError(.unknown))
            }
            DispatchQueue.main.async { completion(result) }
        }
        task.resume()
    }
}
