import AppKit
import WebKit
import XCTest
@testable import IkesuClientCore
@testable import IkesuClientUI

final class BrowserFindTests: XCTestCase {
    @MainActor
    private func makeBrowser() -> (NSWindow, BrowserPaneViewController) {
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        let browser = BrowserPaneViewController(
            urlStore: WorkspaceURLStore(fileURL: folder.appendingPathComponent("urls.json")),
            initialURLString: nil
        )
        let container = NSView(frame: NSRect(x: 0, y: 0, width: 900, height: 600))
        let window = IkesuWindow(
            contentRect: NSRect(x: -4000, y: -4000, width: 900, height: 600),
            styleMask: [.titled, .resizable], backing: .buffered, defer: false
        )
        window.contentView = container
        browser.view.frame = container.bounds
        browser.view.autoresizingMask = [.width, .height]
        container.addSubview(browser.view)
        window.orderFront(nil)
        window.layoutIfNeeded()
        browser.view.layoutSubtreeIfNeeded()
        return (window, browser)
    }

    private func commandF() throws -> NSEvent {
        try XCTUnwrap(NSEvent.keyEvent(
            with: .keyDown, location: .zero, modifierFlags: [.command], timestamp: 0,
            windowNumber: 0, context: nil, characters: "f", charactersIgnoringModifiers: "f",
            isARepeat: false, keyCode: 3
        ))
    }

    @MainActor
    private func wait(_ what: String, _ condition: @escaping @MainActor () async -> Bool) async throws {
        for _ in 0..<120 {
            if await condition() { return }
            try await Task.sleep(for: .milliseconds(25))
        }
        XCTFail("condition not met in time: \(what)")
    }

    @MainActor
    private func selectedParagraph(_ browser: BrowserPaneViewController) async -> String {
        let value = try? await browser.webView.evaluateJavaScript(
            "(() => { const s = window.getSelection(); return s && s.rangeCount ? s.getRangeAt(0).startContainer.parentElement.textContent : ''; })()"
        )
        return value as? String ?? ""
    }

    @MainActor
    func testCommandFOnlyOpensForBrowserFocusAndAddsOneRow() throws {
        let (window, browser) = makeBrowser()
        defer { window.orderOut(nil) }
        window.makeFirstResponder(browser.webView)
        let before = browser.webView.frame.height
        XCTAssertGreaterThan(before, 100)

        XCTAssertTrue(browser.view.performKeyEquivalent(with: try commandF()))
        window.layoutIfNeeded()
        XCTAssertTrue(browser.isFindBarVisible)
        XCTAssertEqual(browser.findBar.frame.height, 28, accuracy: 1)
        XCTAssertEqual(before - browser.webView.frame.height, 32, accuracy: 1)
        XCTAssertTrue(window.firstResponder === browser.findField || window.firstResponder === browser.findField.currentEditor())

        // A second ⌘F keeps the single row and selects its existing text.
        XCTAssertTrue(browser.view.performKeyEquivalent(with: try commandF()))
        window.layoutIfNeeded()
        XCTAssertEqual(before - browser.webView.frame.height, 32, accuracy: 1)

        XCTAssertTrue(browser.control(browser.findField, textView: NSTextView(),
                                      doCommandBy: #selector(NSResponder.cancelOperation(_:))))
        window.layoutIfNeeded()
        XCTAssertFalse(browser.isFindBarVisible)
        XCTAssertEqual(browser.findBar.frame.height, 0, accuracy: 0.5)
        XCTAssertEqual(browser.webView.frame.height, before, accuracy: 1)
        XCTAssertTrue(window.firstResponder === browser.webView)

        let outside = NSTextField(frame: NSRect(x: 0, y: 0, width: 80, height: 24))
        window.contentView?.addSubview(outside)
        XCTAssertTrue(window.makeFirstResponder(outside))
        XCTAssertFalse(browser.view.performKeyEquivalent(with: try commandF()))
        XCTAssertFalse(browser.isFindBarVisible)
        outside.removeFromSuperview()
    }

    @MainActor
    func testFindSelectsMatchesAndReportsMissingText() async throws {
        let (window, browser) = makeBrowser()
        defer { window.orderOut(nil) }
        browser.webView.loadHTMLString(
            "<html><body><p>first needle</p><p>second needle</p><p>other</p></body></html>",
            baseURL: nil
        )
        try await wait("page loads") {
            let value = try? await browser.webView.evaluateJavaScript("document.body && document.body.innerText.includes('second needle')")
            return value as? Bool == true
        }

        browser.showFindBar()
        browser.findField.stringValue = "missing"
        XCTAssertTrue(browser.findField.sendAction(browser.findField.action, to: browser.findField.target))
        try await wait("missing text") { browser.findResultLabel.stringValue == "見つかりません" }

        browser.findField.stringValue = "needle"
        XCTAssertTrue(browser.findField.sendAction(browser.findField.action, to: browser.findField.target))
        try await wait("first match") { (await self.selectedParagraph(browser)) == "first needle" }
        XCTAssertEqual(browser.findResultLabel.stringValue, "")

        XCTAssertTrue(browser.control(browser.findField, textView: NSTextView(),
                                      doCommandBy: #selector(NSResponder.insertNewline(_:))))
        try await wait("second match") { (await self.selectedParagraph(browser)) == "second needle" }
        XCTAssertTrue(browser.findPreviousButton.sendAction(browser.findPreviousButton.action, to: browser.findPreviousButton.target))
        try await wait("first match") { (await self.selectedParagraph(browser)) == "first needle" }
        XCTAssertTrue(browser.findNextButton.sendAction(browser.findNextButton.action, to: browser.findNextButton.target))
        try await wait("second match again") { (await self.selectedParagraph(browser)) == "second needle" }
        XCTAssertTrue(browser.findCloseButton.sendAction(browser.findCloseButton.action, to: browser.findCloseButton.target))
        XCTAssertFalse(browser.isFindBarVisible)
        browser.showFindBar()

        browser.closeFindBar()
        XCTAssertFalse(browser.isFindBarVisible)
        try await wait("cleared selection") { (await self.selectedParagraph(browser)).isEmpty }
    }
}
