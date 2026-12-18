import AppKit
import XCTest
@testable import IkesuClientUI
import IkesuClientCore

final class BrowserFileActionsTests: XCTestCase {
    private func tempDir() throws -> URL {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("ikesu-file-actions-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        return dir
    }

    func testFileMIMETypes() {
        for type in ["image/png", "IMAGE/JPEG", "video/mp4", "audio/mpeg", "application/pdf"] {
            XCTAssertTrue(BrowserFileActions.isFileMIMEType(type), type)
        }
        for type in ["text/html", "application/json", ""] {
            XCTAssertFalse(BrowserFileActions.isFileMIMEType(type), type)
        }
    }

    func testMenuItemsComeFirstOnce() {
        let menu = NSMenu()
        menu.addItem(NSMenuItem(title: "Reload", action: nil, keyEquivalent: ""))
        let target = NSObject()
        for _ in 0..<2 {
            BrowserFileActions.insertItems(into: menu, target: target, copy: #selector(NSObject.copy), download: #selector(NSObject.copy))
        }
        XCTAssertEqual(menu.items.map(\.title), ["ファイルをコピー", "ダウンロード", "", "Reload"])
        XCTAssertTrue(menu.items[2].isSeparatorItem)
    }

    // Pasted into Finder or Slack as the file itself; an image also pastes
    // as a picture in apps that only take images.
    func testPasteboardCarriesFileAndImage() throws {
        let dir = try tempDir()
        let image = dir.appendingPathComponent("shot.png")
        let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: 2, pixelsHigh: 2, bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
        try XCTUnwrap(rep.representation(using: .png, properties: [:])).write(to: image)
        let video = dir.appendingPathComponent("clip.mp4")
        try Data("not really a video".utf8).write(to: video)

        let board = NSPasteboard(name: NSPasteboard.Name("ikesu-test-\(UUID().uuidString)"))
        defer { board.releaseGlobally() }
        XCTAssertTrue(BrowserFileActions.writeToPasteboard(image, pasteboard: board))
        let urls = board.readObjects(forClasses: [NSURL.self], options: [.urlReadingFileURLsOnly: true]) as? [URL]
        XCTAssertEqual(urls?.map(\.standardizedFileURL), [image.standardizedFileURL])
        XCTAssertNotNil(board.data(forType: .png))
        XCTAssertEqual(board.pasteboardItems?.count, 1)

        XCTAssertTrue(BrowserFileActions.writeToPasteboard(video, pasteboard: board))
        let videoURLs = board.readObjects(forClasses: [NSURL.self], options: [.urlReadingFileURLsOnly: true]) as? [URL]
        XCTAssertEqual(videoURLs?.map(\.standardizedFileURL), [video.standardizedFileURL])
        XCTAssertNil(board.data(forType: .png))
    }

    func testSaveCopyKeepsTheOriginalAndAvoidsNames() throws {
        let source = try tempDir()
        let downloads = try tempDir()
        let pdf = source.appendingPathComponent("report.pdf")
        try Data("%PDF-1.4".utf8).write(to: pdf)
        let first = try BrowserFileActions.saveCopy(of: pdf, into: downloads)
        let second = try BrowserFileActions.saveCopy(of: pdf, into: downloads)
        XCTAssertEqual(first.lastPathComponent, "report.pdf")
        XCTAssertEqual(second.lastPathComponent, "report (1).pdf")
        XCTAssertTrue(FileManager.default.fileExists(atPath: pdf.path))
        XCTAssertEqual(try Data(contentsOf: second), try Data(contentsOf: pdf))
    }
}

final class BrowserFileMenuTests: XCTestCase {
    // The web view (video, audio, a page showing a file) offers the items only
    // while it shows a file.
    func testWebViewMenuOffersFileItemsOnlyForAFile() {
        let webView = IkesuBrowserWebView(frame: .zero)
        var shown: URL?
        webView.shownFileProvider = { shown }
        let event = NSEvent.mouseEvent(with: .rightMouseDown, location: .zero, modifierFlags: [], timestamp: 0, windowNumber: 0, context: nil, eventNumber: 0, clickCount: 1, pressure: 1)!

        let page = NSMenu()
        webView.willOpenMenu(page, with: event)
        XCTAssertFalse(page.items.contains { $0.identifier == BrowserFileActions.copyMenuItemIdentifier })

        shown = URL(fileURLWithPath: "/tmp/clip.mp4")
        var copied = 0, downloaded = 0
        webView.onCopyShownFile = { copied += 1 }
        webView.onDownloadShownFile = { downloaded += 1 }
        let file = NSMenu()
        webView.willOpenMenu(file, with: event)
        let copy = file.items.first { $0.identifier == BrowserFileActions.copyMenuItemIdentifier }
        let download = file.items.first { $0.identifier == BrowserFileActions.downloadMenuItemIdentifier }
        XCTAssertNotNil(copy?.action)
        XCTAssertNotNil(download?.action)
        _ = (copy?.target as AnyObject?)?.perform(copy!.action, with: copy)
        _ = (download?.target as AnyObject?)?.perform(download!.action, with: download)
        XCTAssertEqual(copied, 1)
        XCTAssertEqual(downloaded, 1)
    }

    // Images and PDFs are shown in the red-pen view on top of the web view;
    // its right click gives the same menu.
    func testMarkupViewRightClickGivesFileMenu() throws {
        let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: 4, pixelsHigh: 4, bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
        let png = try XCTUnwrap(rep.representation(using: .png, properties: [:]))
        let doc = try XCTUnwrap(ReviewDocument(url: URL(fileURLWithPath: "/tmp/shot.png"), data: png))
        let viewer = BrowserMarkupView(document: doc)
        let event = NSEvent.mouseEvent(with: .rightMouseDown, location: .zero, modifierFlags: [], timestamp: 0, windowNumber: 0, context: nil, eventNumber: 0, clickCount: 1, pressure: 1)!
        let menu = NSMenu()
        BrowserFileActions.insertItems(into: menu, target: NSObject(), copy: #selector(NSObject.copy), download: #selector(NSObject.copy))
        viewer.fileMenu = { menu }
        XCTAssertTrue(viewer.menu(for: event) === menu)
    }
}
