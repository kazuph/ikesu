import XCTest
@testable import IkesuClientCore

final class WrappedTerminalLinkResolverTests: XCTestCase {
    func testStitchesWrappedHTTPSURLWhenClickingFirstLine() {
        let lines = [
            " spaces │   See https://github.com/kazuph/ikesu/pull/363/files#diff- │",
            "        │   1234567890abcdef1234567890abcdef                         │",
            "        │   Done.                                                    │",
        ]
        // Click inside the URL on line 0 (col 20 is inside the right pane).
        let got = WrappedTerminalLinkResolver.resolve(
            lines: lines,
            clickRow: 0,
            clickCol: 20,
            ghosttyURL: "https://github.com/kazuph/ikesu/pull/363/files#diff-"
        )
        XCTAssertEqual(
            got,
            "https://github.com/kazuph/ikesu/pull/363/files#diff-1234567890abcdef1234567890abcdef"
        )
    }

    func testStitchesWrappedHTTPSURLWhenClickingSecondLineWithNilGhosttyURL() {
        let lines = [
            " spaces │   https://example.com/very/long/path/that/wraps/across/two/ │",
            "        │   lines/and/continues/here?foo=bar&baz=1                    │",
        ]
        // Click on the continuation line (row 1, col 15) where Ghostty emits no URL.
        let got = WrappedTerminalLinkResolver.resolve(
            lines: lines,
            clickRow: 1,
            clickCol: 15,
            ghosttyURL: nil
        )
        XCTAssertEqual(
            got,
            "https://example.com/very/long/path/that/wraps/across/two/lines/and/continues/here?foo=bar&baz=1"
        )
    }

    func testStitchesWrappedJapaneseFilePathWithDoubleWidthColumns() {
        let fullPath = "/Users/kazuph/Downloads/元魔王はパンを焼く_とろけ顔_klein4B参照なし比較.html"
        let lines = [
            " spaces │ /Users/kazuph/Downloads/元魔王はパンを焼く_とろけ顔_klein4B参照な │",
            "        │ し比較.html                                                       │",
        ]
        let truncatedFileURL = URL(fileURLWithPath: "/Users/kazuph/Downloads/元魔王はパンを焼く_とろけ顔_klein4B参照な").absoluteString

        // Clicking line 0 with Ghostty's truncated file:// URL.
        let fromLine0 = WrappedTerminalLinkResolver.resolve(
            lines: lines,
            clickRow: 0,
            clickCol: 20,
            ghosttyURL: truncatedFileURL,
            fileExists: { $0 == fullPath }
        )
        XCTAssertEqual(fromLine0, URL(fileURLWithPath: fullPath).absoluteString)

        // Clicking line 1 with nil ghosttyURL.
        let fromLine1 = WrappedTerminalLinkResolver.resolve(
            lines: lines,
            clickRow: 1,
            clickCol: 12,
            ghosttyURL: nil,
            fileExists: { $0 == fullPath }
        )
        XCTAssertEqual(fromLine1, fullPath)
    }

    func testPreservesOSC8LinkWithCustomAnchorText() {
        let lines = [
            " spaces │   Click here to open the report                            │",
        ]
        let got = WrappedTerminalLinkResolver.resolve(
            lines: lines,
            clickRow: 0,
            clickCol: 14,
            ghosttyURL: "https://example.com/osc8-target"
        )
        XCTAssertEqual(got, "https://example.com/osc8-target")
    }

    func testDoesNotMergeUnrelatedNextLineSentence() {
        let lines = [
            " spaces │   https://example.com/short                                │",
            "        │   これは次の説明文です。                                   │",
        ]
        let got = WrappedTerminalLinkResolver.resolve(
            lines: lines,
            clickRow: 0,
            clickCol: 16,
            ghosttyURL: "https://example.com/short"
        )
        XCTAssertEqual(got, "https://example.com/short")
    }

    func testStopsAtHorizontalDivider() {
        let lines = [
            " spaces │   https://example.com/very/long/path/that/hits/the/border/ │",
            "        ├────────────────────────────────────────────────────────────┤",
            "        │   should-not-join                                          │",
        ]
        let got = WrappedTerminalLinkResolver.resolve(
            lines: lines,
            clickRow: 0,
            clickCol: 16,
            ghosttyURL: "https://example.com/very/long/path/that/hits/the/border/"
        )
        XCTAssertEqual(got, "https://example.com/very/long/path/that/hits/the/border/")
    }

    func testDoesNotAppendParentheticalSizeAnnotationAfterFilePath() {
        let fullPath = "/Users/kazuph/Downloads/MOSS-Image_2ヶ月の進化と参照生成の現在地.html"
        let lines = [
            " spaces │ : /Users/kazuph/Downloads/MOSS-Image_2ヶ月の進化と参照生成の現在地.html │",
            "        │ (15,924 bytes / 2026-12-11)                                             │",
        ]
        let fileURL = URL(fileURLWithPath: fullPath).absoluteString

        // Both when file exists on disk and when fileExists is false, "(15,924" must not be appended.
        let withExists = WrappedTerminalLinkResolver.resolve(
            lines: lines,
            clickRow: 0,
            clickCol: 20,
            ghosttyURL: fileURL,
            fileExists: { $0 == fullPath }
        )
        XCTAssertEqual(withExists, fileURL)

        let withoutExists = WrappedTerminalLinkResolver.resolve(
            lines: lines,
            clickRow: 0,
            clickCol: 20,
            ghosttyURL: fileURL,
            fileExists: { _ in false }
        )
        XCTAssertEqual(withoutExists, fileURL)
    }

    func testTrimsFullwidthParenGarbageFromGhosttyFileURLWhenPrefixExists() {
        let fullPath = "/Users/kazuph/Downloads/MOSS-Image_2ヶ月の進化と参照生成の現在地.html"
        let brokenGhosttyURL = "file:///Users/kazuph/Downloads/MOSS-Image_2%E3%83%B6%E6%9C%88%E3%81%AE%E9%80%B2%E5%8C%96%E3%81%A8%E5%8F%82%E7%85%A7%E7%94%9F%E6%88%90%E3%81%AE%E7%8F%BE%E5%9C%A8%E5%9C%B0.html%EF%BC%8815,924"
        let lines = [
            " spaces │ : /Users/kazuph/Downloads/MOSS-Image_2ヶ月の進化と参照生成の現在地.html（15,924 bytes） │",
        ]
        let got = WrappedTerminalLinkResolver.resolve(
            lines: lines,
            clickRow: 0,
            clickCol: 20,
            ghosttyURL: brokenGhosttyURL,
            fileExists: { $0 == fullPath }
        )
        XCTAssertEqual(got, URL(fileURLWithPath: fullPath).absoluteString)
    }
}
