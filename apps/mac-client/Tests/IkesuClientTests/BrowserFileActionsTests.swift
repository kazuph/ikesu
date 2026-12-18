import AppKit
import ImageIO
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

    private func png(_ url: URL) throws {
        let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: 2, pixelsHigh: 2, bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
        try XCTUnwrap(rep.representation(using: .png, properties: [:])).write(to: url)
    }

    // Pasted into Finder or Slack as the file itself; an image also pastes
    // as a picture in apps that only take images.
    func testPasteboardCarriesFileAndImage() throws {
        let dir = try tempDir()
        let image = dir.appendingPathComponent("shot.png")
        try png(image)
        let video = dir.appendingPathComponent("clip.mp4")
        try Data("not really a video".utf8).write(to: video)

        let board = NSPasteboard(name: NSPasteboard.Name("ikesu-test-\(UUID().uuidString)"))
        defer { board.releaseGlobally() }
        let picture = try BrowserFileActions.prepareCopy(of: image, isImage: true)
        XCTAssertFalse(picture.pictureMissing)
        XCTAssertTrue(BrowserFileActions.write(picture, to: board))
        let urls = board.readObjects(forClasses: [NSURL.self], options: [.urlReadingFileURLsOnly: true]) as? [URL]
        XCTAssertEqual(urls?.map(\.standardizedFileURL), [image.standardizedFileURL])
        XCTAssertNotNil(board.data(forType: .png))
        XCTAssertNotNil(board.data(forType: .tiff))
        XCTAssertEqual(board.pasteboardItems?.count, 1)

        XCTAssertTrue(BrowserFileActions.write(try BrowserFileActions.prepareCopy(of: video, isImage: false), to: board))
        let videoURLs = board.readObjects(forClasses: [NSURL.self], options: [.urlReadingFileURLsOnly: true]) as? [URL]
        XCTAssertEqual(videoURLs?.map(\.standardizedFileURL), [video.standardizedFileURL])
        XCTAssertNil(board.data(forType: .png))
    }

    // The page said image/*, so a name without an image extension still gets
    // the picture; bytes that are no picture say so instead of passing.
    func testPictureFollowsTheShownTypeNotTheName() throws {
        let dir = try tempDir()
        let noExtension = dir.appendingPathComponent("download")
        try png(noExtension)
        XCTAssertNotNil(try BrowserFileActions.prepareCopy(of: noExtension, isImage: true).png)
        let broken = dir.appendingPathComponent("broken.png")
        try Data("<html>login</html>".utf8).write(to: broken)
        let copy = try BrowserFileActions.prepareCopy(of: broken, isImage: true)
        XCTAssertTrue(copy.pictureMissing)
        XCTAssertNil(copy.png)
    }

    // A file that is gone is not copied, and the pasteboard is left alone.
    func testMissingFileIsRefused() throws {
        let dir = try tempDir()
        XCTAssertThrowsError(try BrowserFileActions.prepareCopy(of: dir.appendingPathComponent("gone.mp4"), isImage: false))
        XCTAssertThrowsError(try BrowserFileActions.prepareCopy(of: dir, isImage: false))
    }

    // A refetch must match what the page showed: no error status, no login page.
    func testRefetchRefusesErrorsAndOtherKinds() {
        let url = URL(string: "https://example.com/a.mp4")!
        func response(_ status: Int, _ type: String) -> URLResponse {
            HTTPURLResponse(url: url, statusCode: status, httpVersion: nil, headerFields: ["Content-Type": type])!
        }
        XCTAssertNil(BrowserFileActions.refusal(for: response(200, "video/mp4"), expectedMIMEType: "video/mp4"))
        XCTAssertNil(BrowserFileActions.refusal(for: response(200, "image/jpeg; charset=binary"), expectedMIMEType: "image/jpg"))
        XCTAssertNil(BrowserFileActions.refusal(for: response(200, "application/pdf"), expectedMIMEType: "application/pdf"))
        XCTAssertNil(BrowserFileActions.refusal(for: response(200, "video/quicktime"), expectedMIMEType: "video/*"))
        XCTAssertNotNil(BrowserFileActions.refusal(for: response(200, "video/mp4"), expectedMIMEType: "video/quicktime"))
        XCTAssertNotNil(BrowserFileActions.refusal(for: response(206, "video/mp4"), expectedMIMEType: "video/mp4"))
        let ranged = HTTPURLResponse(url: url, statusCode: 200, httpVersion: nil, headerFields: ["Content-Type": "video/mp4", "Content-Range": "bytes 0-99/1000"])!
        XCTAssertNotNil(BrowserFileActions.refusal(for: ranged, expectedMIMEType: "video/mp4"))
        XCTAssertNotNil(BrowserFileActions.refusal(for: response(403, "video/mp4"), expectedMIMEType: "video/mp4"))
        XCTAssertNotNil(BrowserFileActions.refusal(for: response(200, "text/html"), expectedMIMEType: "video/mp4"))
        XCTAssertNotNil(BrowserFileActions.refusal(for: response(200, "image/png"), expectedMIMEType: "video/mp4"))
    }

    // A refused fetch reports once, even if WebKit calls back again.
    func testFetchFinishesOnce() {
        var results = 0
        let fetch = BrowserShownFileFetch(folder: FileManager.default.temporaryDirectory, expectedMIMEType: "video/mp4") { _ in results += 1 }
        fetch.finish(.failure(BrowserFileActions.Failure.badResponse("403")))
        fetch.finish(.failure(BrowserFileActions.Failure.badResponse("late")))
        XCTAssertEqual(results, 1)
    }

    // Copying the file of an earlier remote copy keeps that copy's folder.
    func testFetchFolderOfAFile() throws {
        let folder = try BrowserFileActions.makeFetchFolder()
        defer { try? FileManager.default.removeItem(at: folder) }
        let file = folder.appendingPathComponent("clip.mp4")
        XCTAssertEqual(BrowserFileActions.fetchFolder(containing: file)?.lastPathComponent, folder.lastPathComponent)
        XCTAssertNil(BrowserFileActions.fetchFolder(containing: URL(fileURLWithPath: "/tmp/clip.mp4")))
        XCTAssertNil(BrowserFileActions.fetchFolder(containing: BrowserFileActions.fetchRoot))
    }

    // A photo turned by EXIF pastes the way it is shown (orientation 6:
    // stored 4x2, shown 2x4).
    func testPictureKeepsExifOrientation() throws {
        let dir = try tempDir()
        let photo = dir.appendingPathComponent("photo.jpg")
        let context = CGContext(data: nil, width: 4, height: 2, bitsPerComponent: 8, bytesPerRow: 0, space: CGColorSpaceCreateDeviceRGB(), bitmapInfo: CGImageAlphaInfo.noneSkipLast.rawValue)!
        context.setFillColor(CGColor(red: 1, green: 0, blue: 0, alpha: 1))
        context.fill(CGRect(x: 0, y: 0, width: 4, height: 2))
        let destination = CGImageDestinationCreateWithURL(photo as CFURL, "public.jpeg" as CFString, 1, nil)!
        CGImageDestinationAddImage(destination, context.makeImage()!, [kCGImagePropertyOrientation: 6] as CFDictionary)
        XCTAssertTrue(CGImageDestinationFinalize(destination))
        let copy = try BrowserFileActions.prepareCopy(of: photo, isImage: true)
        let png = try XCTUnwrap(copy.png)
        let rep = try XCTUnwrap(NSBitmapImageRep(data: png))
        XCTAssertEqual(rep.pixelsWide, 2)
        XCTAssertEqual(rep.pixelsHigh, 4)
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

final class BrowserShownFileTests: XCTestCase {
    @MainActor
    private func load(_ browser: BrowserPaneViewController, _ url: URL, until done: () -> Bool) async throws {
        browser.loadURLString(url.absoluteString)
        try await wait(done)
    }

    @MainActor
    private func wait(_ done: () -> Bool, file: StaticString = #filePath, line: UInt = #line) async throws {
        for _ in 0..<250 where !done() { try await Task.sleep(nanoseconds: 20_000_000) }
        XCTAssertTrue(done(), "timed out", file: file, line: line)
    }

    // After the video viewer, a normal page in the same tab shows no file,
    // and an image shows itself, not the earlier video; going back to the
    // page still shows no file.
    @MainActor
    func testShownFileFollowsTheCurrentPage() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("ikesu-shown-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let video = dir.appendingPathComponent("clip.mp4")
        try Data(repeating: 0, count: 64).write(to: video)
        let page = dir.appendingPathComponent("page.html")
        try Data("<html><body>hello</body></html>".utf8).write(to: page)
        let image = dir.appendingPathComponent("shot.png")
        let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: 2, pixelsHigh: 2, bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
        try XCTUnwrap(rep.representation(using: .png, properties: [:])).write(to: image)

        let browser = BrowserPaneViewController(urlStore: WorkspaceURLStore(), initialURLString: nil)
        let window = NSWindow(contentRect: CGRect(x: 0, y: 0, width: 800, height: 600), styleMask: [.titled], backing: .buffered, defer: false)
        window.contentViewController = browser
        let webView = { browser.webView! }

        try await load(browser, video) { browser.shownFileURL(in: webView()) != nil }
        XCTAssertEqual(browser.shownFileURL(in: webView())?.standardizedFileURL, video.standardizedFileURL)

        try await load(browser, page) { webView().url?.lastPathComponent == "page.html" && !webView().isLoading }
        XCTAssertNil(browser.shownFileURL(in: webView()), "a normal page must not offer the earlier video")

        try await load(browser, image) { browser.shownFileURL(in: webView()) != nil }
        XCTAssertEqual(browser.shownFileURL(in: webView())?.standardizedFileURL, image.standardizedFileURL)

        webView().goBack()
        try await wait { webView().url?.lastPathComponent == "page.html" && !webView().isLoading }
        try await Task.sleep(nanoseconds: 100_000_000)
        XCTAssertNil(browser.shownFileURL(in: webView()))
    }
}
