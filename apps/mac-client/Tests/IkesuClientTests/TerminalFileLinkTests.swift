import XCTest
@testable import IkesuClientCore

final class TerminalFileLinkTests: XCTestCase {
    func testOpenFileLinksExternallyDefaultsToFalseAndPersists() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let file = dir.appendingPathComponent("ui-preferences.json")
        XCTAssertFalse(ClientPreferencesStore(fileURL: file).snapshot().openFileLinksExternally)
        try #"{"openMarkdownWithYunomi":false}"#.write(to: file, atomically: true, encoding: .utf8)

        let store = ClientPreferencesStore(fileURL: file)
        XCTAssertFalse(store.snapshot().openFileLinksExternally)
        XCTAssertFalse(store.snapshot().openMarkdownWithYunomi)

        store.setOpenFileLinksExternally(true)
        let reloaded = ClientPreferencesStore(fileURL: file)
        XCTAssertTrue(reloaded.snapshot().openFileLinksExternally)
        XCTAssertFalse(reloaded.snapshot().openMarkdownWithYunomi)

        reloaded.setOpenFileLinksExternally(false)
        XCTAssertFalse(ClientPreferencesStore(fileURL: file).snapshot().openFileLinksExternally)
    }

    func testLocalFilePaths() {
        let home = NSHomeDirectory()
        let cases = [
            ("file:///tmp/%E8%A8%AD%E8%A8%88%20%E6%9B%B8.pdf?download=1#page=2", "/tmp/設計 書.pdf"),
            ("/tmp/report.html", "/tmp/report.html"),
            ("  /tmp/report.html#section?query  ", "/tmp/report.html"),
            ("~/report.pdf?page=2", "\(home)/report.pdf"),
            ("file:///tmp/report%23final%3F.pdf#page=2", "/tmp/report#final?.pdf"),
            ("file://localhost/tmp/report.pdf", "/tmp/report.pdf"),
        ]
        for (link, path) in cases {
            XCTAssertEqual(LocalFileLinkPolicy.localFilePath(from: link), path, link)
        }
    }

    func testFileURLHostMustBeThisMac() {
        for host in ["my-mac", "My-Mac.local"] {
            XCTAssertEqual(LocalFileLinkPolicy.localFilePath(from: "file://\(host)/tmp/report.pdf", localHost: "my-mac.local"), "/tmp/report.pdf", host)
        }
        for link in [
            "file://other-host/tmp/report.pdf", "file://localhost.local/tmp/report.pdf",
            "file://127.0.0.1.local/tmp/report.pdf", "file://other-host", "file://",
        ] {
            XCTAssertNil(LocalFileLinkPolicy.localFilePath(from: link, localHost: "my-mac.local"), link)
        }
        // Trimming an annotation off the link must not drop the host.
        let annotated = "file://other-host/tmp/report.pdf(notes)"
        let resolved = WrappedTerminalLinkResolver.resolve(
            lines: ["report"], clickRow: 0, clickCol: 2, ghosttyURL: annotated,
            fileExists: { $0 == "/tmp/report.pdf" }
        )
        XCTAssertEqual(resolved, annotated)
        let link = "file://other-host/tmp/report.pdf"
        XCTAssertEqual(destination(link), .browser(link))
    }

    func testNonLocalLinksHaveNoFilePath() {
        for link in ["http://localhost/report.pdf", "https://example.com/report.md", "docs/report.md", ""] {
            XCTAssertNil(LocalFileLinkPolicy.localFilePath(from: link), link)
        }
    }

    func testShiftClickOpensExternallyBeforeCheckingFilePreferences() {
        let path = "/tmp/report.md"
        XCTAssertEqual(
            destination(path, openExternally: true) { _ in
                XCTFail("Shift-click should bypass the file existence check")
                return true
            },
            .external(URL(fileURLWithPath: path))
        )
        let webURL = "https://example.com/report.md"
        XCTAssertEqual(destination(webURL, openExternally: true), .external(URL(string: webURL)!))
    }

    func testYunomiTakesPriorityForExistingMarkdown() {
        let path = "/tmp/report.MD"
        let link = "file:///tmp/report.MD?download=1#section"
        XCTAssertEqual(destination(link) { $0 == path }, .yunomi(path))
        XCTAssertEqual(destination(link, openFileLinksExternally: false) { $0 == path }, .yunomi(path))
        XCTAssertEqual(
            destination(link, openMarkdownWithYunomi: false) { $0 == path },
            .external(URL(fileURLWithPath: path))
        )
    }

    func testExistingFileOpensInDefaultAppOnlyWhenEnabled() {
        let path = "/tmp/設計 書.pdf"
        let link = "file:///tmp/%E8%A8%AD%E8%A8%88%20%E6%9B%B8.pdf#page=2"
        XCTAssertEqual(destination(link) { $0 == path }, .external(URL(fileURLWithPath: path)))
        XCTAssertEqual(destination(link, openFileLinksExternally: false) { $0 == path }, .browser(link))
    }

    func testMissingFilesAndWebLinksGoToBrowser() {
        for link in ["/tmp/missing.pdf#page=2", "file:///tmp/missing.md"] {
            XCTAssertEqual(destination(link) { _ in false }, .browser(link))
        }
        for link in ["http://localhost/report.pdf", "https://example.com/report.md"] {
            XCTAssertEqual(destination(link) { _ in
                XCTFail("Web links should bypass the file existence check")
                return false
            }, .browser(link))
        }
    }

    private func destination(
        _ link: String,
        openExternally: Bool = false,
        openMarkdownWithYunomi: Bool = true,
        openFileLinksExternally: Bool = true,
        fileExists: (String) -> Bool = { _ in true }
    ) -> LinkClickDestination? {
        LinkClickDestination.resolve(
            link,
            openExternally: openExternally,
            openMarkdownWithYunomi: openMarkdownWithYunomi,
            openFileLinksExternally: openFileLinksExternally,
            fileExists: fileExists
        )
    }
}
