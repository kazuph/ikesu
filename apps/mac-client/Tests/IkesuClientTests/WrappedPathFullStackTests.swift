import AppKit
import XCTest
import GhosttyKit
@testable import IkesuClientCore
@testable import IkesuClientUI

/// Full stack: the real ikesu TUI inside the Ikesu.app terminal view, with a
/// pane that prints file paths its program broke over several lines (as
/// agy, Codex and Claude Code do). Every cell of every row of such a path
/// must hover and Cmd+click as the whole path.
final class WrappedPathFullStackTests: XCTestCase {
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

    private struct Case {
        let name: String
        let path: String
        let rows: [String] // the text the pane prints, one entry per line
        let fragments: [String] // the part of each line that belongs to the path
    }

    private static func plainPath(_ url: String) -> String {
        if url.hasPrefix("file://"), let u = URL(string: url) { return u.path }
        return url
    }

    @MainActor
    func testEveryCellOfAWrappedPathOpensTheWholePath() throws {
        let env = ProcessInfo.processInfo.environment
        // Runs a real libghostty surface and the ikesu TUI and hovers every
        // cell of four paths one by one (about 90s on the mini), so it is opt-in.
        guard env["IKESU_GHOSTTY_SURFACE_TESTS"] == "1", let ikesu = env["IKESU_LINKTEST_BIN"] else {
            throw XCTSkip("set IKESU_GHOSTTY_SURFACE_TESTS=1 and IKESU_LINKTEST_BIN (ikesu build)")
        }
        // A short root without spaces: the paths are printed as plain text.
        let root = "/tmp/ikwl-" + UUID().uuidString.prefix(8).lowercased()
        try FileManager.default.createDirectory(atPath: root, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(atPath: root) }
        func make(_ rel: String) -> String {
            let p = root + "/" + rel
            try? FileManager.default.createDirectory(atPath: (p as NSString).deletingLastPathComponent, withIntermediateDirectories: true)
            FileManager.default.createFile(atPath: p, contents: Data("x".utf8))
            return p
        }
        let a = make("channels/samplech/long/2026-12-16-sample-spinoff/out/video.mp4")
        let b = make("channels/samplech/long/2026-12-16-sample-spinoff/thumb/thumb_A.png")
        let c = make("work/very/deep/directory/structure/for/a/three/line/path/report-final.html")
        let d = make("動画/見本キャラ/2026-12-16/確認用の資料.html")
        func split(_ p: String, _ cuts: [Int]) -> [String] {
            var out: [String] = []
            var rest = Substring(p)
            for n in cuts { out.append(String(rest.prefix(n))); rest = rest.dropFirst(n) }
            out.append(String(rest))
            return out
        }
        let aParts = split(a, [a.count - 34])
        let bParts = split(b, [b.count - 38])
        let cParts = split(c, [c.count - 50, 25])
        let dParts = split(d, [d.count - 12])
        let cases = [
            Case(name: "indented (agy, Claude Code)", path: a, rows: ["  " + aParts[0], "  " + aParts[1]], fragments: aParts),
            Case(name: "flush (Codex, agy lists)", path: b, rows: [bParts[0], bParts[1]], fragments: bParts),
            Case(name: "three lines", path: c, rows: ["  " + cParts[0], "  " + cParts[1], "  " + cParts[2]], fragments: cParts),
            Case(name: "Japanese, prose after", path: d, rows: ["  " + dParts[0], "  " + dParts[1] + " を開きました"], fragments: dParts),
        ]
        var script = "#!/bin/sh\nprintf '\\033[H\\033[2J'\n"
        for k in cases {
            script += "printf '%s\\n' '\(k.name):'\n"
            for r in k.rows { script += "printf '%s\\n' '\(r)'\n" }
            script += "printf '\\n'\n"
        }
        script += "exec sleep 600\n"
        let shell = root + "/pane.sh"
        try script.write(toFile: shell, atomically: true, encoding: .utf8)
        chmod(shell, 0o755)

        let view = GhosttyTerminalView(theme: IkesuThemeLoader.palette(named: "tokyo-night"))
        view.frame = NSRect(x: 0, y: 0, width: 1400, height: 600)
        let window = IkesuWindow(contentRect: NSRect(x: -4000, y: -4000, width: 1400, height: 600), styleMask: [.titled], backing: .buffered, defer: false)
        window.contentView = view
        window.makeFirstResponder(view)
        var opened: [String] = []
        GhosttyRuntime.shared.onOpenURL = { raw, _, _ in opened.append(raw) }
        // Through env: the surface's login wrapper resets SHELL to the user's.
        view.configureAndStart(executable: "/usr/bin/env", args: ["SHELL=" + shell, "IKESU_DESKTOP_APP=1", ikesu, "--no-session"],
                               environment: ["IKESU_DESKTOP_APP=1"], currentDirectory: root)
        spin(8.0)
        guard let s = view.surface else { return XCTFail("no surface") }
        let size = ghostty_surface_size(s)
        var screen: [String] = []
        let sel = ghostty_selection_s(
            top_left: ghostty_point_s(tag: GHOSTTY_POINT_VIEWPORT, coord: GHOSTTY_POINT_COORD_TOP_LEFT, x: 0, y: 0),
            bottom_right: ghostty_point_s(tag: GHOSTTY_POINT_VIEWPORT, coord: GHOSTTY_POINT_COORD_BOTTOM_RIGHT, x: UInt32(size.columns) - 1, y: UInt32(size.rows) - 1),
            rectangle: false)
        var text = ghostty_text_s()
        if ghostty_surface_read_text(s, sel, &text), let t = text.text {
            screen = String(cString: t).split(separator: "\n", omittingEmptySubsequences: false).map(String.init)
            ghostty_surface_free_text(s, &text)
        }
        for (r, line) in screen.enumerated() { print("WRAPTEST row\(r): \(line)") }
        let cellW = CGFloat(size.cell_width_px) / window.backingScaleFactor
        let cellH = CGFloat(size.cell_height_px) / window.backingScaleFactor
        func point(_ row: Int, _ col: Int) -> NSPoint {
            NSPoint(x: (CGFloat(col) + 0.5) * cellW, y: view.bounds.height - (CGFloat(row) + 0.5) * cellH)
        }
        var failures: [String] = []
        for k in cases {
            // Find the rows: the label row, then one row per fragment.
            guard let label = screen.firstIndex(where: { $0.contains(k.name + ":") }) else {
                failures.append("\(k.name): label not on screen"); continue
            }
            for (i, frag) in k.fragments.enumerated() {
                let row = label + 1 + i
                guard row < screen.count, let range = screen[row].range(of: frag) else {
                    failures.append("\(k.name): fragment \(i) not on row \(row)"); continue
                }
                let startCol = WrappedTerminalLinkResolver.displayWidth(String(screen[row][..<range.lowerBound]))
                let width = WrappedTerminalLinkResolver.displayWidth(frag)
                var misses: [Int] = []
                for col in startCol..<(startCol + width) {
                    view.mouseMoved(with: mouse(.mouseMoved, point(row, col), [.command], window))
                    spin(0.01)
                    if Self.plainPath(view.hoveredLinkURL ?? "") != k.path { misses.append(col - startCol) }
                }
                if !misses.isEmpty {
                    failures.append("\(k.name): row \(i) hover missed \(misses.count)/\(width) cells (first at \(misses[0]), got \(view.hoveredLinkURL ?? "nil"))")
                }
                for col in [startCol, startCol + width - 1] {
                    opened.removeAll()
                    let p = point(row, col)
                    view.mouseMoved(with: mouse(.mouseMoved, p, [.command], window))
                    spin(0.05)
                    view.mouseDown(with: mouse(.leftMouseDown, p, [.command], window))
                    view.mouseUp(with: mouse(.leftMouseUp, p, [.command], window))
                    spin(0.3)
                    if opened.map(Self.plainPath) != [k.path] {
                        failures.append("\(k.name): row \(i) col \(col - startCol) opened \(opened)")
                    }
                }
            }
        }
        view.mouseMoved(with: mouse(.mouseMoved, point(0, 0), [], window))
        view.terminateSurface()
        spin(0.5)
        XCTAssertEqual(failures, [], failures.joined(separator: "\n"))
    }
}
