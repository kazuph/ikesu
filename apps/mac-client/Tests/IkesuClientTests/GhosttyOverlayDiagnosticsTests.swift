import Foundation
import GhosttyKit
import XCTest
@testable import IkesuClientCore

final class GhosttyOverlayDiagnosticsTests: XCTestCase {
    // Every line the app adds to Ghostty's config is one Ghostty accepts
    // (a misspelled key name in an unbind would leave the default binding).
    func testOverlayHasNoGhosttyDiagnostics() throws {
        let text = GhosttyConfigOverlayBuilder.build(theme: IkesuThemeLoader.palette(named: "tokyo-night"), executable: "", args: [])
        let url = FileManager.default.temporaryDirectory.appendingPathComponent("ikesu-overlay-\(UUID().uuidString).conf")
        try text.write(to: url, atomically: true, encoding: .utf8)
        defer { try? FileManager.default.removeItem(at: url) }
        XCTAssertEqual(ghostty_init(UInt(CommandLine.argc), CommandLine.unsafeArgv), GHOSTTY_SUCCESS)
        guard let cfg = ghostty_config_new() else { return XCTFail("no config") }
        defer { ghostty_config_free(cfg) }
        url.path.withCString { ghostty_config_load_file(cfg, $0) }
        ghostty_config_finalize(cfg)
        var messages: [String] = []
        for i in 0..<ghostty_config_diagnostics_count(cfg) {
            if let message = ghostty_config_get_diagnostic(cfg, i).message {
                messages.append(String(cString: message))
            }
        }
        XCTAssertEqual(messages, [])
    }
}
