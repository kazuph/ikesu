import AppKit
import XCTest
@testable import IkesuClientCore
@testable import IkesuClientUI

/// Verifies that Ghostty delivers raw escape sequences (such as the ⌘-hold APC
/// `\x1b_ikesu;command-hints=1\x1b\\`) verbatim to the PTY even when bracketed
/// paste mode (`\x1b[?2004h`, enabled by ikesu) is active.
final class CommandHintsEscapeTests: XCTestCase {
    func testGhosttyBindingTextActionEscapesControlBytesAndBackslashes() {
        XCTAssertEqual(
            GhosttyTerminalView.ghosttyBindingTextAction(for: CommandPressRelay.press),
            #"text:\x1b_ikesu;command-hints=1\x1b\\"#
        )
        XCTAssertEqual(
            GhosttyTerminalView.ghosttyBindingTextAction(for: CommandPressRelay.release),
            #"text:\x1b_ikesu;command-hints=0\x1b\\"#
        )
    }

    @MainActor
    private func spin(_ seconds: TimeInterval) {
        let end = Date().addingTimeInterval(seconds)
        while Date() < end { RunLoop.main.run(until: Date().addingTimeInterval(0.02)) }
    }

    @MainActor
    func testSendEscapeSequenceDeliversVerbatimBytesUnderBracketedPaste() throws {
        guard ProcessInfo.processInfo.environment["IKESU_GHOSTTY_SURFACE_TESTS"] == "1" else {
            throw XCTSkip("set IKESU_GHOSTTY_SURFACE_TESTS=1 to run libghostty surface tests")
        }
        let root = "/tmp/ikch-" + UUID().uuidString.prefix(8).lowercased()
        try FileManager.default.createDirectory(atPath: root, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(atPath: root) }
        let log = root + "/bytes.log"
        // Enable bracketed paste just as ikesu does, and capture every byte received.
        let script = "#!/bin/sh\nstty raw -echo\nprintf '\\033[?2004h'\nexec cat > \(log)\n"
        let shell = root + "/pane.sh"
        try script.write(toFile: shell, atomically: true, encoding: .utf8)
        chmod(shell, 0o755)

        let view = GhosttyTerminalView(theme: IkesuThemeLoader.palette(named: "tokyo-night"))
        view.frame = NSRect(x: 0, y: 0, width: 800, height: 400)
        let window = IkesuWindow(contentRect: NSRect(x: -4000, y: -4000, width: 800, height: 400), styleMask: [.titled], backing: .buffered, defer: false)
        window.contentView = view
        window.makeFirstResponder(view)
        view.configureAndStart(executable: "/usr/bin/env", args: ["SHELL=" + shell, shell], environment: nil, currentDirectory: root)
        spin(1.5)

        XCTAssertTrue(view.sendEscapeSequence(CommandPressRelay.press))
        XCTAssertTrue(view.sendEscapeSequence(CommandPressRelay.release))
        spin(0.3)
        let received = (try? Data(contentsOf: URL(fileURLWithPath: log))) ?? Data()

        view.terminateSurface()
        XCTAssertEqual(
            String(decoding: received, as: UTF8.self),
            CommandPressRelay.press + CommandPressRelay.release
        )
    }
}
