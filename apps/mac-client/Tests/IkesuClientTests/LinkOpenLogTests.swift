import XCTest
@testable import IkesuClientCore

/// The link-open log lines are read by people from `log show`; each step must
/// stay one line of `key=value` tokens whatever the values hold.
final class LinkOpenLogTests: XCTestCase {
    func testEachStepFormatsAsKeyValueTokens() {
        let pane: String? = "p7"
        let missing: String? = nil
        let path = "file:///Users/sample/demo_image_lab/slides/DEMO%E6%94%B9%E9%80%A0_8%E6%97%A5%E9%96%93%E3%81%AE%E7%B7%8F%E6%8B%AC_1218.html"

        XCTAssertEqual(
            LinkOpenLog.format("ghostty.open_url", ["raw": path, "resolved": path, "pane": pane, "external": false, "view": true, "handler": true]),
            "ghostty.open_url raw=\(path) resolved=\(path) pane=p7 external=false view=true handler=true"
        )
        XCTAssertEqual(
            LinkOpenLog.format("cmd_click.fallback", ["result": "no_link", "resolved": missing, "pane": missing, "cell": "12,48"]),
            "cmd_click.fallback result=no_link resolved=- pane=- cell=12,48"
        )
        XCTAssertEqual(
            LinkOpenLog.format("app.open_url", ["branch": "browser", "url": "/Users/me/日本語.html", "pane": pane, "split": true]),
            "app.open_url branch=browser url=/Users/me/日本語.html pane=p7 split=true"
        )
        XCTAssertEqual(
            LinkOpenLog.format("split.open_url", ["url": path, "was_collapsed": true, "ws": "s169", "key": missing, "new_tab": true]),
            "split.open_url url=\(path) was_collapsed=true ws=s169 key=- new_tab=true"
        )
        XCTAssertEqual(
            LinkOpenLog.format("browser.open_url", ["result": "reuse_tab", "bucket": "s169|t838", "index": 2, "tabs": 3]),
            "browser.open_url result=reuse_tab bucket=s169|t838 index=2 tabs=3"
        )
        XCTAssertEqual(
            LinkOpenLog.format("bridge.browser_command", ["sub": "open", "args": [path, "--side", "right", "--workspace", "s169"], "status": Int32(0), "stderr": missing]),
            "bridge.browser_command sub=open args=[\(path),--side,right,--workspace,s169] status=0 stderr=-"
        )
        XCTAssertEqual(
            LinkOpenLog.format("server.browser_event", ["event": "updated", "action": "close", "ws": "s199", "open": false, "rev": UInt64(47)]),
            "server.browser_event event=updated action=close ws=s199 open=false rev=47"
        )
        XCTAssertEqual(LinkOpenLog.format("user.toggle_browser", ["source": "titlebar"]), "user.toggle_browser source=titlebar")
        XCTAssertEqual(LinkOpenLog.format("split.collapse"), "split.collapse")
    }

    func testValuesThatWouldSplitTheLineAreQuoted() {
        XCTAssertEqual(
            LinkOpenLog.format("bridge.browser_command", ["stderr": "ikesu: target_required\nuse --workspace", "empty": "", "eq": "a=b"]),
            #"bridge.browser_command stderr="ikesu: target_required\nuse --workspace" empty="" eq="a=b""#
        )
        XCTAssertEqual(LinkOpenLog.format("x", ["q": #"say "hi""#]), #"x q="say \"hi\"""#)
    }

    func testLongValuesAreCut() {
        let long = String(repeating: "a", count: LinkOpenLog.maxValueLength + 50)
        let line = LinkOpenLog.format("x", ["url": long])
        XCTAssertEqual(line, "x url=" + String(repeating: "a", count: LinkOpenLog.maxValueLength) + "…")
    }

    func testLogIsReadableUnderTheDocumentedPredicate() {
        XCTAssertEqual(LinkOpenLog.subsystem, "dev.ikesu.client")
        XCTAssertEqual(LinkOpenLog.category, "link")
        LinkOpenLog.log("test.step", ["ok": true])
    }
}
