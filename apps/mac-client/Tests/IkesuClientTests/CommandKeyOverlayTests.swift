import AppKit
import XCTest
@testable import IkesuClientUI

final class CommandKeyOverlayTests: XCTestCase {
    func testIkesuShortcutsKeepOnlyCommandChordsInOrder() {
        let json = """
        {"prefix":"ctrl+t","actions":[
          {"action":"new_tab","keys":["prefix+c"]},
          {"action":"focus_history_back","keys":["cmd+["]},
          {"action":"workspace_search","keys":["cmd+f","prefix+/"]},
          {"action":"switch_workspace","keys":["cmd+1..9"]},
          {"action":"next_workspace","keys":["cmd+j"]},
          {"action":"some_new_action","keys":["cmd+shift+x"]}
        ],"commands":[
          {"key":"prefix+t","type":"popup","description":"scratch","command":"sh"},
          {"key":"cmd+g","type":"pane","description":"","command":"lazygit"}
        ]}
        """
        let rows = CommandShortcutCatalog.ikesuShortcuts(json: Data(json.utf8))
        XCTAssertEqual(rows, [
            CommandShortcut(keys: "⌘1…9", label: "スペースへ移動"),
            CommandShortcut(keys: "⌘J", label: "次のスペース・見出し"),
            CommandShortcut(keys: "⌘[", label: "前に見ていた所へ戻る"),
            CommandShortcut(keys: "⌘F", label: "スペースを検索"),
            CommandShortcut(keys: "⇧⌘X", label: "some new action"),
            CommandShortcut(keys: "⌘G", label: "lazygit"),
        ])
    }

    func testCommandKeysFormatsModifiersAndSkipsPrefixChords() {
        XCTAssertEqual(CommandShortcutCatalog.commandKeys("cmd+]"), "⌘]")
        XCTAssertEqual(CommandShortcutCatalog.commandKeys("super+minus"), "⌘-")
        XCTAssertEqual(CommandShortcutCatalog.commandKeys("ctrl+alt+shift+cmd+k"), "⌃⌥⇧⌘K")
        XCTAssertNil(CommandShortcutCatalog.commandKeys("prefix+cmd+k"))
        XCTAssertNil(CommandShortcutCatalog.commandKeys("ctrl+t"))
        XCTAssertNil(CommandShortcutCatalog.commandKeys("cmd"))
    }

    func testUnreadableKeysJSONGivesNoRows() {
        XCTAssertEqual(CommandShortcutCatalog.ikesuShortcuts(json: Data("usage: ikesu config".utf8)), [])
    }

    func testMenuShortcutsListCommandItemsAndSkipUniversalEditing() {
        let main = NSMenu()
        let file = NSMenuItem(title: "File", action: nil, keyEquivalent: "")
        let fileMenu = NSMenu(title: "File")
        fileMenu.addItem(NSMenuItem(title: "新しいブラウザタブ", action: #selector(NSApplication.terminate(_:)), keyEquivalent: "t"))
        let reopen = NSMenuItem(title: "閉じたタブをもう一度開く", action: #selector(NSApplication.terminate(_:)), keyEquivalent: "t")
        reopen.keyEquivalentModifierMask = [.command, .shift]
        fileMenu.addItem(reopen)
        fileMenu.addItem(NSMenuItem(title: "Redo", action: Selector(("redo:")), keyEquivalent: "Z"))
        fileMenu.addItem(NSMenuItem(title: "Copy", action: #selector(NSText.copy(_:)), keyEquivalent: "c"))
        fileMenu.addItem(NSMenuItem(title: "キー無し", action: #selector(NSApplication.terminate(_:)), keyEquivalent: ""))
        let fullScreen = NSMenuItem(title: "Enter Full Screen", action: #selector(NSWindow.toggleFullScreen(_:)), keyEquivalent: "f")
        fullScreen.keyEquivalentModifierMask = [.command, .control]
        fileMenu.addItem(fullScreen)
        file.submenu = fileMenu
        main.addItem(file)
        XCTAssertEqual(CommandShortcutCatalog.menuShortcuts(main), [
            CommandShortcut(keys: "⌘T", label: "新しいブラウザタブ"),
            CommandShortcut(keys: "⇧⌘T", label: "閉じたタブをもう一度開く"),
            CommandShortcut(keys: "⌃⌘F", label: "Enter Full Screen"),
        ])
    }
}

final class CommandKeyOverlaySnapshot: XCTestCase {
    func testWriteSnapshot() throws {
        guard let out = ProcessInfo.processInfo.environment["IKESU_OVERLAY_SNAPSHOT"] else { throw XCTSkip("snapshot only on request") }
        let json = try Data(contentsOf: URL(fileURLWithPath: "/private/tmp/claude-501/-Users-sample-src-github-com-kazuph-ikesu/00000000-0000-4000-8000-000000000002/scratchpad/keys.json"))
        let menu = NSMenu()
        let view = NSMenuItem(title: "View", action: nil, keyEquivalent: "")
        let sub = NSMenu()
        for (t, k, m) in [("新しいブラウザタブ", "t", NSEvent.ModifierFlags.command), ("ブラウザのタブを閉じる", "w", .command), ("ブラウザペインの開閉", "\\", .command), ("URL バーへ移動", "l", .command), ("判断待ちの一覧を開く", "a", [.command, .shift]), ("ページを再読み込み", "r", .command)] {
            let item = NSMenuItem(title: t, action: #selector(NSApplication.terminate(_:)), keyEquivalent: k)
            item.keyEquivalentModifierMask = m
            sub.addItem(item)
        }
        view.submenu = sub
        menu.addItem(view)
        let content = CommandKeyOverlayController.makeContent(ikesu: CommandShortcutCatalog.ikesuShortcuts(json: json), app: CommandShortcutCatalog.menuShortcuts(menu))
        let window = NSWindow(contentRect: NSRect(origin: .zero, size: content.fittingSize), styleMask: [.borderless], backing: .buffered, defer: false)
        window.appearance = NSAppearance(named: .darkAqua)
        window.backgroundColor = NSColor(calibratedRed: 0.1, green: 0.11, blue: 0.16, alpha: 1)
        window.contentView = content
        content.layoutSubtreeIfNeeded()
        let rep = try XCTUnwrap(content.bitmapImageRepForCachingDisplay(in: content.bounds))
        content.cacheDisplay(in: content.bounds, to: rep)
        try XCTUnwrap(rep.representation(using: .png, properties: [:])).write(to: URL(fileURLWithPath: out))
    }
}
