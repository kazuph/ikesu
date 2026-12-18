import XCTest
@testable import IkesuClientCore

/// The link-open log lines are emitted with `.public`, so they must never
/// leak credentials, queries, fragments, raw file paths, or raw CLI error text,
/// and must always remain single-line `key=value` records.
final class LinkOpenLogTests: XCTestCase {
    func testSecretsAndRawPathsNeverAppearInFormattedLines() {
        let secretURL = "https://user:PASS123@tenant-7f3a.example.invalid/share/SECRET_DIR/invite.482951?token=TOK_XYZ#FRAG_ABC"
        let wrappedCredFragment = "https://u123456"
        let secretReport = "/tmp/report.482951"
        let unencodedSecretURL = "https://alice:TOPSECRET@example.invalid/日本語/PRIVATE_NAME.pdf?key=KEY999#SEC"
        let secretPath = "/Users/sample/private_repo/SECRET_FILE.md?foo=BAR#BAZ"
        let secretFileURL = "file:///Users/sample/private_repo/SECRET_FILE.md"
        let rawStderr = Data(#"{"error":"target_required","url":"https://u:PW@h.invalid/S?t=T"}"#.utf8)

        let lines = [
            LinkOpenLog.format("ghostty.open_url", [
                "raw": .link(wrappedCredFragment), "resolved": .link(secretURL),
                "pane": .id("p7"), "external": .bool(false), "view": .bool(true), "handler": .bool(true),
            ], salt: 42),
            LinkOpenLog.format("ghostty.open_url", [
                "raw": .link(secretReport), "resolved": .link(unencodedSecretURL),
                "pane": .id("p7"),
            ], salt: 42),
            LinkOpenLog.format("app.open_url", [
                "branch": .id("yunomi_markdown"), "url": .link(secretFileURL), "path": .link(secretPath),
                "pane": .id("p7"), "target_pane": .id("p7"),
            ], salt: 42),
            LinkOpenLog.format("bridge.browser_command", [
                "sub": .id("open"), "side": .id("right"), "ws": .id("s169"), "url": .link(secretURL),
                "exit_code": .int(Int32(1)),
                "stderr_class": .id(LinkOpenLog.stderrClass(rawStderr)),
                "stderr_bytes": .int(rawStderr.count),
            ], salt: 42),
            LinkOpenLog.format("split.open_url", [
                "result": .id("normalize_failed"), "raw": .link("not a url :// tenant-7f3a/SECRET.482951?token=TOK_XYZ"),
            ], salt: 42),
        ]

        let forbidden = [
            "user", "pass123", "tenant-7f3a", "example.invalid", "482951", "u123456", "report", "invite",
            "alice", "topsecret", "secret_dir", "tok_xyz", "frag_abc",
            "private_name", "key999", "private_repo", "secret_file", "kazuph", "pw", "foo", "bar", "baz",
            "\n", "\r",
        ]
        for line in lines {
            let lowered = line.lowercased()
            for needle in forbidden {
                XCTAssertFalse(lowered.contains(needle), "secret \(needle) leaked in: \(line)")
            }
        }
    }

    func testLoopbackPortsProduceDistinctHashesAndSafeHostClass() {
        let a = LinkOpenLog.format("a", ["url": .link("http://localhost:3000/doc.html")], salt: 7)
        let b = LinkOpenLog.format("a", ["url": .link("http://localhost:4000/doc.html")], salt: 7)
        let remote = LinkOpenLog.format("a", ["url": .link("https://secret.example.com/doc.html")], salt: 7)

        XCTAssertTrue(a.hasPrefix("a url=http:loopback/html/"))
        XCTAssertTrue(b.hasPrefix("a url=http:loopback/html/"))
        XCTAssertNotEqual(a, b)
        XCTAssertTrue(remote.hasPrefix("a url=https:other/html/"))
        XCTAssertFalse(remote.contains("secret"))
        XCTAssertFalse(remote.contains("example"))
    }

    func testFilePathAndFileURLShareIdentityHash() {
        let bare = LinkOpenLog.format("a", ["url": .link("/Users/me/slides/report.html")], salt: 99)
        let fileURL = LinkOpenLog.format("a", ["url": .link("file:///Users/me/slides/report.html")], salt: 99)
        let other = LinkOpenLog.format("a", ["url": .link("file:///Users/me/slides/other.html")], salt: 99)

        XCTAssertEqual(bare, fileURL)
        XCTAssertTrue(bare.hasPrefix("a url=file/html/"))
        XCTAssertNotEqual(bare, other)
    }

    func testIdentifiersRejectCRLFWhitespaceAndRawText() {
        XCTAssertEqual(LinkOpenLog.format("bad\r\nstep", ["k": .id("val\r\nue")]), "? k=?")
        XCTAssertEqual(LinkOpenLog.format("ok.step", ["k": .id("has space"), "nil": .id(nil)]), "ok.step k=? nil=-")
        XCTAssertEqual(LinkOpenLog.format("ok.step", ["k": .id("s169|t838"), "b": .bool(true), "n": .int(3)]), "ok.step k=s169|t838 b=true n=3")
    }

    func testStderrClassMapsKnownErrorsToSafeIdentifiers() {
        XCTAssertEqual(LinkOpenLog.stderrClass(Data()), "none")
        XCTAssertEqual(LinkOpenLog.stderrClass(Data("ikesu: target_required\n".utf8)), "target_required")
        XCTAssertEqual(LinkOpenLog.stderrClass(Data("dial unix: connection refused".utf8)), "connection_refused")
        XCTAssertEqual(LinkOpenLog.stderrClass(Data("open /secret: no such file or directory".utf8)), "no_such_file")
        XCTAssertEqual(LinkOpenLog.stderrClass(Data("unexpected secret output".utf8)), "other")
        for cls in ["none", "target_required", "connection_refused", "no_such_file", "other"] {
            XCTAssertEqual(LinkOpenLog.format("x", ["stderr_class": .id(cls)]), "x stderr_class=\(cls)")
        }
    }

    func testParseBrowserCommandArgsExtractsOnlyStructuredFields() {
        let parsed = LinkOpenLog.parseBrowserCommandArgs([
            "https://user:PASS@example.invalid/s?t=1", "--side", "right", "--workspace", "s169", "--focus",
        ])
        XCTAssertEqual(parsed.url, "https://user:PASS@example.invalid/s?t=1")
        XCTAssertEqual(parsed.side, "right")
        XCTAssertEqual(parsed.workspace, "s169")
    }

    func testLogIsReadableUnderTheDocumentedPredicate() {
        XCTAssertEqual(LinkOpenLog.subsystem, "dev.ikesu.client")
        XCTAssertEqual(LinkOpenLog.category, "link")
        LinkOpenLog.log("test.step", ["ok": .bool(true)])
    }
}
