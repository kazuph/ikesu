import AppKit
import WebKit
import XCTest
@testable import IkesuClientCore
@testable import IkesuClientUI

final class BrowserCommentScreenshotTests: XCTestCase {
    private func selection(_ url: String = "https://example.com/", heading: String? = nil) -> BrowserSelectionContext {
        BrowserSelectionContext(quote: "", pageURL: url, pageTitle: "Example", heading: heading, pageX: 10, pageY: 20)
    }

    // MARK: - Formatter

    func testSingleCommentCarriesScreenshotLineOnlyWhenPresent() {
        let shot = URL(fileURLWithPath: "/tmp/ikesu-review-x/screenshot.png")
        let with = BrowserCommentPromptFormatter.format(comments: [
            BrowserReviewComment(selection: selection(), comment: "ここを直して", screenshot: shot)
        ])
        XCTAssertTrue(with.hasPrefix("[ブラウザレビューコメント]"))
        XCTAssertTrue(with.contains("\nスクショ: /tmp/ikesu-review-x/screenshot.png\nコメント:\nここを直して"))

        let without = BrowserCommentPromptFormatter.format(comments: [
            BrowserReviewComment(selection: selection(), comment: "ここを直して")
        ])
        XCTAssertFalse(without.contains("スクショ"))
        // Dropping a missing screenshot keeps the comment's identity and the rest of the message.
        let dropped = BrowserReviewComment(selection: selection(), comment: "ここを直して", screenshot: shot).droppingScreenshot()
        XCTAssertNil(dropped.screenshot)
        XCTAssertEqual(BrowserCommentPromptFormatter.format(comments: [dropped]), without)
    }

    func testBatchGivesEachCommentItsOwnScreenshot() {
        let a = URL(fileURLWithPath: "/tmp/ikesu-review-a/screenshot.png")
        let b = URL(fileURLWithPath: "/tmp/ikesu-review-b/screenshot.png")
        let text = BrowserCommentPromptFormatter.format(comments: [
            BrowserReviewComment(selection: selection(heading: "一"), comment: "c1", screenshot: a),
            BrowserReviewComment(selection: selection(heading: "二"), comment: "c2"),
            BrowserReviewComment(selection: selection(heading: "三"), comment: "c3", screenshot: b)
        ])
        XCTAssertTrue(text.hasPrefix("[ブラウザレビューコメント (3件)]"))
        let sections = text.components(separatedBy: "\n### ")
        XCTAssertEqual(sections.count, 4)
        XCTAssertTrue(sections[1].contains("スクショ: \(a.path)"))
        XCTAssertFalse(sections[2].contains("スクショ"))
        XCTAssertTrue(sections[3].contains("スクショ: \(b.path)"))
        XCTAssertFalse(sections[3].contains(a.path))
    }

    func testScreenshotIsStoredPrivatelyAndFailureYieldsNil() throws {
        XCTAssertNil(ReviewImage.saveScreenshot(nil))
        XCTAssertNil(ReviewImage.saveScreenshot(Data()))
        let url = try XCTUnwrap(ReviewImage.saveScreenshot(Data([0x89, 0x50, 0x4e, 0x47])))
        defer { try? FileManager.default.removeItem(at: url.deletingLastPathComponent()) }
        XCTAssertEqual(url.lastPathComponent, "screenshot.png")
        let attrs = try FileManager.default.attributesOfItem(atPath: url.deletingLastPathComponent().path)
        XCTAssertEqual((attrs[.posixPermissions] as? NSNumber)?.intValue, 0o700)
    }

    // MARK: - Paste decision

    func testPasteResolverPrefersTextAndAttachesImages() {
        let png = URL(fileURLWithPath: "/tmp/shot.png")
        let jpg = URL(fileURLWithPath: "/tmp/photo.JPG")
        let txt = URL(fileURLWithPath: "/tmp/notes.txt")
        XCTAssertEqual(CommentPasteResolver.resolve(fileURLs: [], hasPlainText: false, hasImageData: true), .imageData)
        XCTAssertEqual(CommentPasteResolver.resolve(fileURLs: [], hasPlainText: true, hasImageData: true), .text)
        XCTAssertEqual(CommentPasteResolver.resolve(fileURLs: [], hasPlainText: true, hasImageData: false), .text)
        XCTAssertEqual(CommentPasteResolver.resolve(fileURLs: [], hasPlainText: false, hasImageData: false), .text)
        // Finder copies carry the file name and an icon image; image files attach, others paste text.
        XCTAssertEqual(CommentPasteResolver.resolve(fileURLs: [png, jpg], hasPlainText: true, hasImageData: true), .imageFiles([png, jpg]))
        XCTAssertEqual(CommentPasteResolver.resolve(fileURLs: [png, txt], hasPlainText: true, hasImageData: true), .text)
        XCTAssertEqual(CommentPasteResolver.resolve(fileURLs: [URL(string: "https://example.com/a.png")!],
                                                    hasPlainText: false, hasImageData: true), .imageData)
    }

    // MARK: - Popover

    private static func pngData() -> Data {
        let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: 4, pixelsHigh: 3, bitsPerSample: 8,
                                   samplesPerPixel: 4, hasAlpha: true, isPlanar: false,
                                   colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
        return rep.representation(using: .png, properties: [:])!
    }

    private static func keyEvent(_ chars: String, keyCode: UInt16) -> NSEvent {
        NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: [.command], timestamp: 0,
                         windowNumber: 0, context: nil, characters: chars,
                         charactersIgnoringModifiers: chars, isARepeat: false, keyCode: keyCode)!
    }

    @MainActor
    func testPopoverPastesClipboardImageWithCommandVAndCommandPButTextStaysText() {
        // A private pasteboard: the user's clipboard is never touched.
        let board = NSPasteboard(name: NSPasteboard.Name("ikesu-test-\(UUID().uuidString)"))
        defer { board.releaseGlobally() }
        let vc = BrowserCommentPopoverViewController(selection: selection(), tabPanes: [], selectedPaneID: nil)
        _ = vc.view
        let input = vc.commentTextView
        input.pasteboard = board
        let pasteItem = NSMenuItem(title: "Paste", action: #selector(NSText.paste(_:)), keyEquivalent: "v")

        board.clearContents()
        board.setData(Self.pngData(), forType: .png)
        XCTAssertEqual(input.pasteAction, .imageData)
        XCTAssertTrue(input.validateUserInterfaceItem(pasteItem), "⌘V must stay enabled for an image-only clipboard")
        input.paste(nil)
        XCTAssertEqual(vc.images.count, 1)
        XCTAssertTrue(vc.addButton.isEnabled)

        input.keyDown(with: Self.keyEvent("p", keyCode: 35))
        XCTAssertEqual(vc.images.count, 2)
        XCTAssertEqual(input.string, "")

        board.clearContents()
        board.setString("貼り付けた文", forType: .string)
        XCTAssertEqual(input.pasteAction, .text)
        input.paste(nil)
        XCTAssertEqual(input.string, "貼り付けた文")
        input.keyDown(with: Self.keyEvent("p", keyCode: 35))
        XCTAssertEqual(input.string, "貼り付けた文貼り付けた文")
        XCTAssertEqual(vc.images.count, 2)
    }

    @MainActor
    func testAttachButtonHasIconAndScreenshotToggleFollowsCapture() {
        let vc = BrowserCommentPopoverViewController(selection: selection(), tabPanes: [], selectedPaneID: nil)
        _ = vc.view
        XCTAssertNotNil(vc.attachButton.image)
        XCTAssertEqual(vc.attachButton.accessibilityLabel(), "画像を追加")
        XCTAssertNotNil(vc.attachButton.toolTip)

        XCTAssertTrue(vc.includeScreenshot.isHidden)
        XCTAssertNil(vc.screenshotPNG)
        vc.setScreenshot(nil)
        XCTAssertTrue(vc.includeScreenshot.isHidden)
        XCTAssertNil(vc.screenshotPNG)

        let png = Self.pngData()
        vc.setScreenshot(png)
        XCTAssertFalse(vc.includeScreenshot.isHidden)
        XCTAssertEqual(vc.screenshotPNG, png)
        vc.includeScreenshot.state = .off
        XCTAssertNil(vc.screenshotPNG)
        // A screenshot alone is not a comment.
        XCTAssertFalse(vc.addButton.isEnabled)
    }

    // MARK: - Badge

    func testBadgeCountsCommentsOfTheCurrentPage() {
        let here = "https://example.com/"
        let comments = [
            BrowserReviewComment(selection: selection(here), comment: "a"),
            BrowserReviewComment(selection: selection(here), comment: "b"),
            BrowserReviewComment(selection: selection("https://example.com/other"), comment: "c")
        ]
        XCTAssertEqual(BrowserCommentBadge.remaining(comments, onPage: here), 2)
        XCTAssertEqual(BrowserCommentBadge.remaining(comments, onPage: "https://example.com/other"), 1)
        XCTAssertEqual(BrowserCommentBadge.remaining(comments, onPage: nil), 0)
        XCTAssertEqual(BrowserCommentBadge.remaining([], onPage: here), 0)
        XCTAssertNil(BrowserCommentBadge.label(for: 0))
        XCTAssertEqual(BrowserCommentBadge.label(for: 3), "3")
        XCTAssertEqual(BrowserCommentBadge.label(for: 120), "99+")
    }

    @MainActor
    func testPageCardDoneButtonAndToolbarBadge() async throws {
        let tempDir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempDir) }
        let browser = BrowserPaneViewController(urlStore: WorkspaceURLStore(fileURL: tempDir.appendingPathComponent("urls.json")),
                                                initialURLString: "about:blank")
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 900, height: 600),
                              styleMask: [.titled, .resizable], backing: .buffered, defer: false)
        window.contentViewController = browser
        window.setContentSize(NSSize(width: 900, height: 600))
        window.layoutIfNeeded()
        let buttonSize = browser.commentModeButton.frame.size

        let page = "https://example.com/review"
        browser.webView.loadHTMLString("<html><body style='height:3000px'><p>本文</p></body></html>",
                                       baseURL: URL(string: page))
        for _ in 0..<250 {
            let ready = try? await browser.webView.evaluateJavaScript(
                "location.href === '\(page)' && typeof window.__ikesuUpsertCommentPin === 'function'") as? Bool
            if ready == true { break }
            try await Task.sleep(nanoseconds: 20_000_000)
        }
        XCTAssertEqual(browser.webView.url?.absoluteString, page)
        XCTAssertTrue(browser.commentCountBadge.isHidden)

        // Starting a comment captures the visible page as PNG for the popover.
        let popover = BrowserCommentPopoverViewController(selection: selection(page), tabPanes: [], selectedPaneID: nil)
        _ = popover.view
        window.layoutIfNeeded()
        browser.captureVisibleBrowser(into: popover)
        for _ in 0..<150 where popover.screenshotPNG == nil { try await Task.sleep(nanoseconds: 20_000_000) }
        let shot = try XCTUnwrap(popover.screenshotPNG.flatMap { NSBitmapImageRep(data: $0) })
        XCTAssertGreaterThan(shot.pixelsWide, 100)
        XCTAssertFalse(popover.includeScreenshot.isHidden)

        let item = BrowserReviewComment(selection: selection(page), comment: "見出しを短く")
        browser.addQueuedComment(item)
        browser.addQueuedComment(BrowserReviewComment(selection: selection("https://example.com/other"), comment: "別ページ"))
        XCTAssertFalse(browser.commentCountBadge.isHidden)
        XCTAssertEqual(browser.commentCountBadge.label.stringValue, "1")
        window.layoutIfNeeded()
        XCTAssertEqual(browser.commentModeButton.frame.size, buttonSize, "the badge must not resize the button")

        // The card's remove button is a ✔ labelled 完了 (− stays as is).
        var buttons: [String]?
        for _ in 0..<100 {
            buttons = try? await browser.webView.evaluateJavaScript("""
                Array.from(document.querySelectorAll('[data-ikesu-pin-id="\(item.id.uuidString)"] .__ikesu-bubble-icon-btn'))
                  .map(b => b.textContent + '|' + b.title + '|' + (b.getAttribute('aria-label') || ''))
                """) as? [String]
            if buttons?.count == 2 { break }
            try await Task.sleep(nanoseconds: 20_000_000)
        }
        XCTAssertEqual(buttons, ["−|吹き出しを閉じる|", "✔|完了|完了"])

        // ✔ posts delete_pin; the comment leaves and the badge hides.
        browser.handleBridgeMessage(type: "delete_pin", body: ["type": "delete_pin", "commentId": item.id.uuidString])
        XCTAssertTrue(browser.commentCountBadge.isHidden)
        XCTAssertEqual(browser.queuedComments.count, 1)
    }

    func testRichHTMLPromptIncludesFilePathXPathElementAndRegion() {
        let sel = BrowserSelectionContext(
            quote: "",
            pageURL: "file:///Users/sample/slides/report.html",
            pageTitle: "レポート",
            sourceFilePath: "/Users/sample/slides/report.html",
            heading: "第2章 まとめ",
            selector: "main > section:nth-of-type(2) > h2#summary",
            xpath: "/html/body/main/section[2]/h2[1]",
            elementTag: "h2#summary.slide-title",
            elementText: "結果まとめと今後の課題",
            elementAttributes: #"data-slide="2""#,
            elementHTML: #"<h2 id="summary" class="slide-title" data-slide="2"></h2>"#,
            elementRect: CGRect(x: 100, y: 80, width: 420, height: 40),
            viewportPoint: CGPoint(x: 900, y: 120),
            viewportSize: CGSize(width: 1200, height: 800),
            scrollOffset: CGPoint(x: 0, y: 400),
            pageX: 900,
            pageY: 520
        )
        let shot = URL(fileURLWithPath: "/tmp/ikesu-review-rich/screenshot.png")
        let formatted = BrowserCommentPromptFormatter.format(comments: [
            BrowserReviewComment(selection: sel, comment: "文字を大きくして", screenshot: shot)
        ])
        XCTAssertTrue(formatted.contains("対象ファイル: /Users/sample/slides/report.html"))
        XCTAssertTrue(formatted.contains("XPath: /html/body/main/section[2]/h2[1]"))
        XCTAssertTrue(formatted.contains(#"要素: <h2#summary.slide-title> [data-slide="2"] テキスト: "結果まとめと今後の課題""#))
        XCTAssertTrue(formatted.contains(#"HTML抜粋: <h2 id="summary" class="slide-title" data-slide="2"></h2>"#))
        XCTAssertTrue(formatted.contains("位置: 画面の右上付近 (ビューポート 75%, 15% (900, 120) / 1200×800 / ページ座標 (900, 520) / 要素範囲 x=100, y=80, w=420, h=40)"))
        XCTAssertTrue(formatted.contains("スクショ: /tmp/ikesu-review-rich/screenshot.png"))
        XCTAssertTrue(formatted.contains("コメント:\n文字を大きくして"))
    }

    func testAnnotateScreenshotDrawsPinAndCalloutOntoBaseImage() throws {
        // Create a solid white 400x300 PNG base image.
        let rep = try XCTUnwrap(NSBitmapImageRep(
            bitmapDataPlanes: nil, pixelsWide: 400, pixelsHigh: 300, bitsPerSample: 8,
            samplesPerPixel: 4, hasAlpha: true, isPlanar: false,
            colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0
        ))
        NSGraphicsContext.saveGraphicsState()
        NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
        NSColor.white.setFill()
        NSRect(x: 0, y: 0, width: 400, height: 300).fill()
        NSGraphicsContext.restoreGraphicsState()
        let basePNG = try XCTUnwrap(rep.representation(using: .png, properties: [:]))

        let annotated = ReviewImage.annotateScreenshot(
            basePNG: basePNG,
            pinNumber: 2,
            commentText: "ここの余白を詰めてほしい",
            viewportPoint: CGPoint(x: 120, y: 90),
            viewportSize: CGSize(width: 400, height: 300),
            elementRect: CGRect(x: 80, y: 70, width: 160, height: 40)
        )
        XCTAssertNotEqual(annotated, basePNG)
        let outRep = try XCTUnwrap(NSBitmapImageRep(data: annotated))
        XCTAssertEqual(outRep.pixelsWide, 400)
        XCTAssertEqual(outRep.pixelsHigh, 300)
        // The red pin ring around (120, 90) must be painted (center may hold the white numeral).
        let pinColor = try XCTUnwrap(outRep.colorAt(x: 120 + 8, y: 90)?.usingColorSpace(.sRGB))
        XCTAssertTrue(pinColor.redComponent > 0.7 && pinColor.greenComponent < 0.4, "expected red pin badge near (120, 90), got \(pinColor)")
        // Verify the callout card is placed below the highlighted element so it does not cover it.
        let bubbleColor = try XCTUnwrap(outRep.colorAt(x: 120 + 40, y: 140)?.usingColorSpace(.sRGB))
        XCTAssertTrue(bubbleColor.redComponent < 0.3 && bubbleColor.blueComponent < 0.4, "expected dark callout card below element, got \(bubbleColor)")
    }
}
