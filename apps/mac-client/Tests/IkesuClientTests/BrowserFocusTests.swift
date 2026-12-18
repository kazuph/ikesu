import AppKit
import WebKit
import XCTest
@testable import IkesuClientCore
@testable import IkesuClientUI

final class BrowserFocusTests: XCTestCase {
    @MainActor
    private final class Harness {
        let folder: URL
        let browser: BrowserPaneViewController
        let terminal: GhosttyTerminalSurface
        let terminalView: GhosttyTerminalView
        let split: MainSplitViewController
        let window: IkesuWindow
        var terminalActions = [GhosttyControlTabAction]()
        let context = BrowserTabContext(workspaceID: "w1", workspaceLabel: "one", tabID: "t1")

        init() throws {
            folder = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
            try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: false)
            browser = BrowserPaneViewController(urlStore: WorkspaceURLStore(fileURL: folder.appendingPathComponent("urls.json")),
                                                initialURLString: nil)
            terminal = GhosttyTerminalSurface()
            terminalView = try XCTUnwrap(terminal.view as? GhosttyTerminalView)
            split = MainSplitViewController(terminalSurface: terminal, browserPane: browser)
            window = IkesuWindow(contentRect: .zero, styleMask: [.titled, .resizable], backing: .buffered, defer: false)
            window.contentViewController = split
            window.setContentSize(NSSize(width: 1400, height: 600))
            window.layoutIfNeeded()
            terminalView.onControlTabAction = { [unowned self] in terminalActions.append($0) }
            split.switchBrowserContext(context)
        }

        deinit { try? FileManager.default.removeItem(at: folder) }

        func page(_ name: String) throws -> String {
            let file = folder.appendingPathComponent(name + ".html")
            try "<title>\(name)</title><h1>\(name)</h1>".write(to: file, atomically: true, encoding: .utf8)
            return file.absoluteString
        }

        func image(_ name: String) throws -> String {
            let file = folder.appendingPathComponent(name + ".png")
            try XCTUnwrap(Data(base64Encoded: "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC")).write(to: file)
            return file.absoluteString
        }

        func settle() async throws {
            for _ in 0..<200 {
                let tab: WKWebView = browser.webView
                if !tab.isLoading, (tab.url?.pathExtension != "png" || browser.markup != nil) { break }
                try await Task.sleep(nanoseconds: 10_000_000)
            }
        }

        /// What a click on the page does: the page (or image viewer) takes the keys.
        func focusPage() {
            XCTAssertTrue(window.makeFirstResponder(browser.markup?.canvas ?? browser.webView))
        }

        var focusIsInBrowser: Bool {
            (window.firstResponder as? NSView)?.isDescendant(of: browser.view) == true
        }

        func controlTab(shift: Bool = false) throws {
            let event = try XCTUnwrap(NSEvent.keyEvent(
                with: .keyDown, location: .zero, modifierFlags: shift ? [.control, .shift] : .control,
                timestamp: 0, windowNumber: window.windowNumber, context: nil,
                characters: shift ? "\u{19}" : "\t", charactersIgnoringModifiers: "\t",
                isARepeat: false, keyCode: GhosttyControlTabPolicy.tabKeyCode))
            window.sendEvent(event)
        }

        /// Ctrl+Tab and Ctrl+Shift+Tab move between browser tabs and never reach the terminal.
        func assertControlTabCyclesBrowser(_ label: String, file: StaticString = #filePath, line: UInt = #line) throws {
            XCTAssertTrue(focusIsInBrowser, "\(label): keys left the browser (first responder \(String(describing: window.firstResponder)))", file: file, line: line)
            let start = browser.webView
            let sent = terminalActions.count
            try controlTab()
            XCTAssertFalse(browser.webView === start, "\(label): Ctrl+Tab did not move to the next browser tab", file: file, line: line)
            try controlTab(shift: true)
            XCTAssertTrue(browser.webView === start, "\(label): Ctrl+Shift+Tab did not come back", file: file, line: line)
            XCTAssertEqual(terminalActions.count, sent, "\(label): the terminal received Ctrl+Tab", file: file, line: line)
            XCTAssertTrue(focusIsInBrowser, "\(label): keys left the browser after Ctrl+Tab", file: file, line: line)
        }
    }

    @MainActor
    func testBrowserKeepsTheKeysWhenItsShownPageChanges() async throws {
        let h = try Harness()
        h.split.openURLInBrowser(try h.page("A"), inNewTab: false)
        h.split.openURLInBrowser(try h.page("B"), inNewTab: true)
        try await h.settle()
        h.browser.selectBrowserTab(at: 0)
        h.focusPage()
        try h.assertControlTabCyclesBrowser("page clicked")

        // An agent opens a page (ikesu browser open) while the user reads the browser.
        h.split.openURLInBrowser(try h.page("C"), inNewTab: true)
        try await h.settle()
        try h.assertControlTabCyclesBrowser("after a page opened in a new tab")

        // The user closes the tab they are reading.
        h.focusPage()
        h.browser.closeBrowserTab(at: h.browser.browserTabCount - 1)
        try await h.settle()
        try h.assertControlTabCyclesBrowser("after closing the shown tab")

        // An image tab is focused when the space's state is applied again.
        h.split.openURLInBrowser(try h.image("I"), inNewTab: true)
        try await h.settle()
        XCTAssertNotNil(h.browser.markup)
        h.focusPage()
        XCTAssertTrue(h.window.firstResponder === h.browser.markup?.canvas)
        h.split.switchBrowserContext(h.context)
        try await h.settle()
        try h.assertControlTabCyclesBrowser("image viewer after the space was applied again")
    }

    @MainActor
    func testTerminalKeepsTheKeysWhenTheBrowserPageChanges() async throws {
        let h = try Harness()
        h.split.openURLInBrowser(try h.page("A"), inNewTab: false)
        h.split.openURLInBrowser(try h.page("B"), inNewTab: true)
        try await h.settle()
        h.terminal.focus()
        h.split.openURLInBrowser(try h.page("C"), inNewTab: true)
        try await h.settle()
        h.browser.closeBrowserTab(at: 2)
        h.split.switchBrowserContext(h.context)
        XCTAssertTrue(h.window.firstResponder === h.terminalView)
        try h.controlTab()
        XCTAssertEqual(h.terminalActions, [.nextTab])
    }

    func testFocusBorderPolicy() {
        for side in [PaneFocusSide.terminal, .browser, .none] {
            XCTAssertEqual(PaneFocusHighlightPolicy.highlighted(responderSide: side, browserVisible: true, windowIsKey: true), side)
            XCTAssertEqual(PaneFocusHighlightPolicy.highlighted(responderSide: side, browserVisible: false, windowIsKey: true), .none)
            XCTAssertEqual(PaneFocusHighlightPolicy.highlighted(responderSide: side, browserVisible: true, windowIsKey: false), .none)
        }
    }

    @MainActor
    func testFocusBorderMarksTheSideThatTakesTheKeys() async throws {
        let h = try Harness()
        h.split.openURLInBrowser(try h.page("A"), inNewTab: false)
        h.split.openURLInBrowser(try h.page("B"), inNewTab: true)
        try await h.settle()
        func border(in pane: NSView) -> PaneFocusBorderView? {
            pane.subviews.compactMap { $0 as? PaneFocusBorderView }.first { !$0.isHidden }
        }
        func assertShown(_ side: PaneFocusSide, _ label: String, line: UInt = #line) {
            h.split.refreshFocusHighlight(windowIsKey: true)
            XCTAssertEqual(h.split.highlightedSide, side, label, line: line)
            let browserBorder = border(in: h.browser.view)
            let terminalBorder = border(in: h.split.terminalContainerVC.view)
            XCTAssertEqual(browserBorder != nil, side == .browser, "\(label): browser border", line: line)
            XCTAssertEqual(terminalBorder != nil, side == .terminal, "\(label): terminal border", line: line)
            for shown in [browserBorder, terminalBorder].compactMap({ $0 }) {
                XCTAssertTrue(shown.superview?.subviews.last === shown, "\(label): border is under the pane content", line: line)
                XCTAssertEqual(shown.frame, shown.superview?.bounds, "\(label): border does not cover the pane", line: line)
                XCTAssertNil(shown.hitTest(NSPoint(x: 1, y: 1)), "\(label): border takes clicks", line: line)
            }
        }
        h.terminal.focus()
        assertShown(.terminal, "terminal focused")
        h.focusPage()
        assertShown(.browser, "page focused")
        if let path = ProcessInfo.processInfo.environment["IKESU_FOCUS_SCREENSHOT"] {
            h.window.displayIfNeeded()
            let root = h.split.view
            let rep = try XCTUnwrap(root.bitmapImageRepForCachingDisplay(in: root.bounds))
            root.cacheDisplay(in: root.bounds, to: rep)
            try rep.representation(using: .png, properties: [:])?.write(to: URL(fileURLWithPath: path))
        }
        h.browser.focusURLBar()
        assertShown(.browser, "URL bar focused")
        h.focusPage()
        h.browser.closeBrowserTab(at: 1)
        assertShown(.browser, "after closing the shown tab")
        h.split.refreshFocusHighlight(windowIsKey: false)
        XCTAssertEqual(h.split.highlightedSide, .none)
        XCTAssertNil(border(in: h.browser.view))
        h.split.collapseBrowserPane()
        assertShown(.none, "browser closed")
        XCTAssertTrue(h.window.firstResponder === h.terminalView)
    }
}
