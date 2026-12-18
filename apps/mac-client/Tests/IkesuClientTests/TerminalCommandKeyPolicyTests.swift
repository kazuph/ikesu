import XCTest
@testable import IkesuClientCore

final class TerminalCommandKeyPolicyTests: XCTestCase {
    // ⌘Z goes to ikesu from the terminal; ⌘⇧Z (Redo) and other ⌘ keys keep
    // their menus.
    func testTerminalTakesOnlyPlainCommandZ() {
        XCTAssertTrue(TerminalCommandKeyPolicy.terminalTakes(charactersIgnoringModifiers: "z", hasCommand: true, hasShift: false, hasControl: false, hasOption: false))
        XCTAssertTrue(TerminalCommandKeyPolicy.terminalTakes(charactersIgnoringModifiers: "Z", hasCommand: true, hasShift: false, hasControl: false, hasOption: false))
        XCTAssertFalse(TerminalCommandKeyPolicy.terminalTakes(charactersIgnoringModifiers: "z", hasCommand: true, hasShift: true, hasControl: false, hasOption: false))
        XCTAssertFalse(TerminalCommandKeyPolicy.terminalTakes(charactersIgnoringModifiers: "z", hasCommand: false, hasShift: false, hasControl: false, hasOption: false))
        XCTAssertFalse(TerminalCommandKeyPolicy.terminalTakes(charactersIgnoringModifiers: "z", hasCommand: true, hasShift: false, hasControl: false, hasOption: true))
        XCTAssertFalse(TerminalCommandKeyPolicy.terminalTakes(charactersIgnoringModifiers: "c", hasCommand: true, hasShift: false, hasControl: false, hasOption: false))
    }
}
