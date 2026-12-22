import AppKit
import XCTest
@testable import IkesuClientCore
@testable import IkesuClientUI

/// The terminal reports focus to the program inside it (ikesu) with ESC [ I / ESC [ O. ikesu takes ESC [ O as "the
/// user left this screen" and lets a pending question's dialog open. Ikesu.app's own browser or comment box taking
/// the keys is not leaving: no ESC [ O. Another terminal taking the keys still is.
final class TerminalFocusReportTests: XCTestCase {
    func testOnlyAnotherTerminalTakingTheKeysIsABlur() {
        XCTAssertFalse(TerminalFocusPolicy.reportsBlur(stillFirstResponder: false, anotherTerminalTookKeys: false))
        XCTAssertTrue(TerminalFocusPolicy.reportsBlur(stillFirstResponder: false, anotherTerminalTookKeys: true))
        XCTAssertFalse(TerminalFocusPolicy.reportsBlur(stillFirstResponder: true, anotherTerminalTookKeys: false))
    }

    @MainActor
    private func spin(_ seconds: TimeInterval) {
        let end = Date().addingTimeInterval(seconds)
        while Date() < end { RunLoop.main.run(until: Date().addingTimeInterval(0.02)) }
    }

    @MainActor
    func testTheBrowserTakingTheKeysSendsNoFocusOut() throws {
        // Runs a real libghostty surface and a shell (~10s), so it is opt-in.
        guard ProcessInfo.processInfo.environment["IKESU_GHOSTTY_SURFACE_TESTS"] == "1" else {
            throw XCTSkip("set IKESU_GHOSTTY_SURFACE_TESTS=1 to run libghostty surface tests")
        }
        let root = "/tmp/ikfo-" + UUID().uuidString.prefix(8).lowercased()
        try FileManager.default.createDirectory(atPath: root, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(atPath: root) }
        let log = root + "/focus.log"
        // The pane program asks for focus reports (as ikesu does) and records every byte it gets.
        let script = "#!/bin/sh\nstty raw -echo\nprintf '\\033[?1004h'\nexec cat > \(log)\n"
        let shell = root + "/pane.sh"
        try script.write(toFile: shell, atomically: true, encoding: .utf8)
        chmod(shell, 0o755)

        let container = NSView(frame: NSRect(x: 0, y: 0, width: 900, height: 500))
        let view = GhosttyTerminalView(theme: IkesuThemeLoader.palette(named: "tokyo-night"))
        view.frame = NSRect(x: 0, y: 0, width: 600, height: 500)
        let browserField = NSTextView(frame: NSRect(x: 600, y: 0, width: 300, height: 250)) // stands in for the browser
        let otherTerminal = GhosttyTerminalView(theme: IkesuThemeLoader.palette(named: "tokyo-night"))
        otherTerminal.frame = NSRect(x: 600, y: 250, width: 300, height: 250)
        container.addSubview(view)
        container.addSubview(browserField)
        container.addSubview(otherTerminal)
        let window = IkesuWindow(contentRect: NSRect(x: -4000, y: -4000, width: 900, height: 500), styleMask: [.titled], backing: .buffered, defer: false)
        window.contentView = container
        window.makeFirstResponder(view)
        view.configureAndStart(executable: "/usr/bin/env", args: ["SHELL=" + shell, shell], environment: nil, currentDirectory: root)
        spin(5.0)
        func received() -> String { (try? String(contentsOfFile: log, encoding: .utf8)) ?? "" }
        let focusOut = "\u{1b}[O"
        let before = received().components(separatedBy: focusOut).count

        XCTAssertTrue(window.makeFirstResponder(browserField))
        spin(1.0)
        XCTAssertEqual(received().components(separatedBy: focusOut).count, before, "the browser taking the keys sent ESC [ O: \(received().debugDescription)")

        XCTAssertTrue(window.makeFirstResponder(view))
        spin(0.5)
        XCTAssertTrue(window.makeFirstResponder(otherTerminal))
        spin(1.0)
        XCTAssertGreaterThan(received().components(separatedBy: focusOut).count, before, "another terminal taking the keys sent no ESC [ O: \(received().debugDescription)")
    }
}
