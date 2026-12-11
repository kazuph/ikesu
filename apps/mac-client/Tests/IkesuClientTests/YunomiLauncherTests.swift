import XCTest
@testable import IkesuClientCore

final class YunomiLauncherTests: XCTestCase {
    func testLocalMarkdownFilePathDetection() {
        XCTAssertEqual(
            YunomiMarkdownPolicy.localMarkdownFilePath(from: "file:///Users/kazuph/docs/REPORT.md"),
            "/Users/kazuph/docs/REPORT.md"
        )
        XCTAssertEqual(
            YunomiMarkdownPolicy.localMarkdownFilePath(from: "file:///Users/kazuph/docs/%E8%A8%AD%E8%A8%88.markdown#sec1"),
            "/Users/kazuph/docs/設計.markdown"
        )
        XCTAssertEqual(
            YunomiMarkdownPolicy.localMarkdownFilePath(from: "/tmp/notes.MD"),
            "/tmp/notes.MD"
        )
        XCTAssertNil(YunomiMarkdownPolicy.localMarkdownFilePath(from: "https://github.com/kazuph/ikesu/blob/main/README.md"))
        XCTAssertNil(YunomiMarkdownPolicy.localMarkdownFilePath(from: "file:///Users/kazuph/Downloads/report.html"))
    }

    func testBuildArgumentsWithAndWithoutPaneID() {
        XCTAssertEqual(
            YunomiMarkdownPolicy.buildArguments(filePath: "/tmp/REPORT.md", paneID: "p13"),
            ["/tmp/REPORT.md", "--loop", "--notify-ikesu-pane", "p13", "--no-open"]
        )
        XCTAssertEqual(
            YunomiMarkdownPolicy.buildArguments(filePath: "/tmp/REPORT.md", paneID: nil),
            ["share", "/tmp/REPORT.md", "--no-open"]
        )
    }

    func testExtractServingURLFromYunomiOutput() {
        let out = "Port 4989 locked, trying 4990...\nyunomi serving REPORT.md at http://127.0.0.1:4990\n"
        XCTAssertEqual(YunomiMarkdownPolicy.extractServingURL(from: out), "http://127.0.0.1:4990")
        XCTAssertNil(YunomiMarkdownPolicy.extractServingURL(from: "mise ERROR No version is set"))
    }

    func testExtractPaneIDFromViewportFindsClickedPaneNotSiblingPane() {
        let lines = [
            " spaces │├─ %10 claude ──────────────┤├─ %13 pi ────────────────────┤",
            "        │  left pane text            │  see /tmp/REPORT.md          │",
            "        │  more text                 │  click here                  │",
        ]
        // Clicking inside right pane (%13) -> p13
        XCTAssertEqual(
            YunomiMarkdownPolicy.extractPaneIDFromViewport(lines: lines, clickRow: 1, clickCol: 45),
            "p13"
        )
        // Clicking inside left pane (%10) -> p10
        XCTAssertEqual(
            YunomiMarkdownPolicy.extractPaneIDFromViewport(lines: lines, clickRow: 2, clickCol: 15),
            "p10"
        )
    }

    func testClientPreferencesDefaultsOpenMarkdownWithYunomiToTrue() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("yunomi-pref-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let file = dir.appendingPathComponent("prefs.json")
        // Legacy JSON without openMarkdownWithYunomi must default to true.
        try #"{"browserOpen":false,"browserOnLeft":false}"#.write(to: file, atomically: true, encoding: .utf8)

        let store = ClientPreferencesStore(fileURL: file)
        XCTAssertTrue(store.snapshot().openMarkdownWithYunomi)

        store.setOpenMarkdownWithYunomi(false)
        XCTAssertFalse(store.snapshot().openMarkdownWithYunomi)

        let reloaded = ClientPreferencesStore(fileURL: file)
        XCTAssertFalse(reloaded.snapshot().openMarkdownWithYunomi)
    }
}
