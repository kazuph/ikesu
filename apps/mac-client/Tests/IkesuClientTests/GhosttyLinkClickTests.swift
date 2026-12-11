import AppKit
import XCTest
import GhosttyKit
@testable import IkesuClientCore
@testable import IkesuClientUI

/// Reproduces Cmd+hover / Cmd+click on terminal links while the program in
/// the surface (ikesu) has mouse reporting enabled, as in Ikesu.app.
final class GhosttyLinkClickTests: XCTestCase {
    func testHoveredLinkDisplayDecodesFileLinks() {
        XCTAssertEqual(
            HoveredLinkDisplay.text(for: "file:///Users/a/ISUCON13%E7%AC%AC3%E5%BC%BE.html"),
            "/Users/a/ISUCON13第3弾.html"
        )
        XCTAssertEqual(HoveredLinkDisplay.text(for: "https://example.com/a%20b"), "https://example.com/a b")
        XCTAssertEqual(HoveredLinkDisplay.text(for: "/plain/path"), "/plain/path")
    }

    @MainActor
    private func spin(_ seconds: TimeInterval) {
        let end = Date().addingTimeInterval(seconds)
        while Date() < end {
            RunLoop.main.run(until: Date().addingTimeInterval(0.02))
        }
    }

    @MainActor
    private func mouse(_ type: NSEvent.EventType, _ p: NSPoint, _ flags: NSEvent.ModifierFlags, _ window: NSWindow) -> NSEvent {
        NSEvent.mouseEvent(with: type, location: p, modifierFlags: flags, timestamp: ProcessInfo.processInfo.systemUptime,
                           windowNumber: window.windowNumber, context: nil, eventNumber: 0,
                           clickCount: type == .mouseMoved ? 0 : 1, pressure: type == .leftMouseDown ? 1 : 0)!
    }

    @MainActor
    func testCommandHoverAndClickOpensPathWhileMouseReportingIsOn() throws {
        // Runs a real libghostty surface and a login shell (~20s), so it is opt-in.
        guard ProcessInfo.processInfo.environment["IKESU_GHOSTTY_SURFACE_TESTS"] == "1" else {
            throw XCTSkip("set IKESU_GHOSTTY_SURFACE_TESTS=1 to run libghostty surface tests")
        }
        let line = ProcessInfo.processInfo.environment["IKESU_LINKTEST_LINE"] ?? "  /Users/me/Downloads/ISUCON13第3弾の宣伝ショート4本の確認資料.html"
        let reporting = ProcessInfo.processInfo.environment["IKESU_LINKTEST_NOREPORT"] == nil
        let view = GhosttyTerminalView(theme: IkesuThemeLoader.palette(named: "tokyo-night"))
        view.frame = NSRect(x: 0, y: 0, width: 900, height: 300)
        let window = IkesuWindow(contentRect: NSRect(x: -3000, y: -3000, width: 900, height: 300), styleMask: [.titled], backing: .buffered, defer: false)
        window.contentView = view
        window.makeFirstResponder(view)

        var opened: [(String, Bool)] = []
        GhosttyRuntime.shared.onOpenURL = { raw, external, _ in opened.append((raw, external)) }

        let enable = reporting ? "printf '\\033[?1000h\\033[?1002h\\033[?1003h\\033[?1006h'; " : ""
        let osc = ProcessInfo.processInfo.environment["IKESU_LINKTEST_OSC8"]
        let script: String
        if let osc {
            script = enable + "printf '\\033]8;;%s\\007%s\\033]8;;\\007\\n' \"$IKESU_OSC\" \"$IKESU_LINE\"; sleep 30"
        } else {
            script = enable + "printf '%s\\n' \"$IKESU_LINE\"; sleep 30"
        }
        view.configureAndStart(executable: "/bin/sh", args: ["-c", script], environment: ["IKESU_LINE=" + line, "IKESU_OSC=" + (osc ?? "")], currentDirectory: "/tmp")
        spin(2.0)
        if let s = view.surface {
            let size = ghostty_surface_size(s)
            print("LINKTEST size cols=\(size.columns) rows=\(size.rows) cell=\(size.cell_width_px)x\(size.cell_height_px) px=\(size.width_px)x\(size.height_px) bounds=\(view.bounds) scale=\(window.backingScaleFactor)")
            let sel = ghostty_selection_s(
                top_left: ghostty_point_s(tag: GHOSTTY_POINT_VIEWPORT, coord: GHOSTTY_POINT_COORD_TOP_LEFT, x: 0, y: 0),
                bottom_right: ghostty_point_s(tag: GHOSTTY_POINT_VIEWPORT, coord: GHOSTTY_POINT_COORD_BOTTOM_RIGHT, x: UInt32(size.columns) - 1, y: 4),
                rectangle: false)
            var text = ghostty_text_s()
            if ghostty_surface_read_text(s, sel, &text), let t = text.text {
                print("LINKTEST screen=[\(String(cString: t).replacingOccurrences(of: "\n", with: " ⏎ "))]")
                ghostty_surface_free_text(s, &text)
            }
        } else {
            print("LINKTEST surface=nil")
        }

        // Sweep the first row (y measured from the top) with Command held.
        var hovered: String?
        var hitX: CGFloat = 0
        var hitY: CGFloat = 0
        outer: for row in 0..<5 {
            let yTop = CGFloat(row) * 24 + 12
            for x in stride(from: CGFloat(30), to: 600, by: 20) {
                let p = NSPoint(x: x, y: view.bounds.height - yTop)
                view.mouseMoved(with: mouse(.mouseMoved, p, [.command], window))
                spin(0.02)
                if let url = view.hoveredLinkURL { hovered = url; hitX = x; hitY = p.y; break outer }
            }
        }
        print("LINKTEST hovered=\(hovered ?? "nil") x=\(hitX)")
        XCTAssertNotNil(hovered, "Command hover did not report a link")
        guard hovered != nil else { return }

        let p = NSPoint(x: hitX, y: hitY)
        view.mouseDown(with: mouse(.leftMouseDown, p, [.command], window))
        view.mouseUp(with: mouse(.leftMouseUp, p, [.command], window))
        spin(0.5)
        print("LINKTEST opened=\(opened)")
        XCTAssertEqual(opened.first?.0, line.trimmingCharacters(in: .whitespaces))
        view.terminateSurface()
    }

    /// Full stack: the real ikesu TUI (dev build, no session) inside the
    /// Ikesu.app terminal view, with a pane that prints a path and a URL.
    @MainActor
    func testCommandHoverThroughIkesuTUI() throws {
        let env = ProcessInfo.processInfo.environment
        guard env["IKESU_GHOSTTY_SURFACE_TESTS"] == "1", let ikesu = env["IKESU_LINKTEST_BIN"], let shell = env["IKESU_LINKTEST_SHELL"] else {
            throw XCTSkip("set IKESU_GHOSTTY_SURFACE_TESTS=1, IKESU_LINKTEST_BIN (ikesu build) and IKESU_LINKTEST_SHELL (pane shell that prints links)")
        }
        let view = GhosttyTerminalView(theme: IkesuThemeLoader.palette(named: "tokyo-night"))
        view.frame = NSRect(x: 0, y: 0, width: 1400, height: 500)
        let window = IkesuWindow(contentRect: NSRect(x: -4000, y: -4000, width: 1400, height: 500), styleMask: [.titled], backing: .buffered, defer: false)
        window.contentView = view
        window.makeFirstResponder(view)
        var opened: [(String, Bool)] = []
        GhosttyRuntime.shared.onOpenURL = { raw, external, _ in opened.append((raw, external)) }
        view.configureAndStart(executable: ikesu, args: ["--no-session"], environment: ["SHELL=" + shell, "IKESU_DESKTOP_APP=" + (env["IKESU_LINKTEST_DESKTOP"] ?? "")], currentDirectory: "/tmp")
        spin(6.0)
        guard let s = view.surface else { return XCTFail("no surface") }
        let size = ghostty_surface_size(s)
        let sel = ghostty_selection_s(
            top_left: ghostty_point_s(tag: GHOSTTY_POINT_VIEWPORT, coord: GHOSTTY_POINT_COORD_TOP_LEFT, x: 0, y: 0),
            bottom_right: ghostty_point_s(tag: GHOSTTY_POINT_VIEWPORT, coord: GHOSTTY_POINT_COORD_BOTTOM_RIGHT, x: UInt32(size.columns) - 1, y: UInt32(size.rows) - 1),
            rectangle: false)
        var text = ghostty_text_s()
        if ghostty_surface_read_text(s, sel, &text), let t = text.text {
            for (i, l) in String(cString: t).split(separator: "\n", omittingEmptySubsequences: false).enumerated() { print("LINKTEST2 row\(i): \(l)") }
            ghostty_surface_free_text(s, &text)
        }
        let cellW = CGFloat(size.cell_width_px) / window.backingScaleFactor
        let cellH = CGFloat(size.cell_height_px) / window.backingScaleFactor
        var found: [String: NSPoint] = [:]
        for row in 0..<Int(size.rows) {
            for col in stride(from: 0, to: Int(size.columns), by: 2) {
                let p = NSPoint(x: (CGFloat(col) + 0.5) * cellW, y: view.bounds.height - (CGFloat(row) + 0.5) * cellH)
                view.mouseMoved(with: mouse(.mouseMoved, p, [.command], window))
                spin(0.01)
                if let url = view.hoveredLinkURL, found[url] == nil { found[url] = p; print("LINKTEST2 hover row=\(row) col=\(col) url=\(url)") }
            }
        }
        for (url, p) in found where url.hasPrefix("file://") {
            view.mouseDown(with: mouse(.leftMouseDown, p, [.command], window))
            view.mouseUp(with: mouse(.leftMouseUp, p, [.command], window))
            spin(0.5)
        }
        print("LINKTEST2 opened=\(opened)")
        // The pane shell prints IKESU_LINKTEST_PATH; ikesu must hand over the whole path.
        let path = env["IKESU_LINKTEST_PATH"] ?? "/Users/me/Downloads/ISUCON13第3弾の宣伝ショート4本の確認資料.html"
        let expected = "file://" + (path.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? path)
        XCTAssertNotNil(found[expected], "whole path not hoverable through ikesu: \(found.keys)")
        XCTAssertTrue(opened.contains { $0.0 == expected }, "whole path not opened through ikesu: \(opened)")
        // Quit the no-session ikesu cleanly.
        view.terminateSurface()
        spin(0.5)
    }
}
