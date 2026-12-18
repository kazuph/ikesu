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
        XCTAssertNil(CommandShortcutCatalog.ikesuKeys(json: Data("usage: ikesu config".utf8)))
    }

    func testModifiersAreKeptAsTheScreenReadsThem() {
        XCTAssertEqual(CommandShortcutCatalog.commandKeys("shift+cmd+j"), "⇧⌘J")
        XCTAssertEqual(CommandShortcutCatalog.commandKeys("cmd+J"), "⇧⌘J")
        XCTAssertEqual(CommandShortcutCatalog.commandKeys("cmd+j"), "⌘J")
        XCTAssertEqual(CommandShortcutCatalog.commandKeys("cmd+meta+["), "⌥⌘[")
        XCTAssertEqual(CommandShortcutCatalog.commandKeys("cmd+hyper+k"), "Hyper+⌘K")
        XCTAssertEqual(CommandShortcutCatalog.commandKeys(" cmd + f "), "⌘F")
    }

    func testStatesAreTold() {
        XCTAssertEqual(CommandKeyOverlayController.ikesuRows(.loading).map(\.label), ["読み込み中…"])
        XCTAssertEqual(CommandKeyOverlayController.ikesuRows(.failed).map(\.label), ["ikesu から割り当てを読めませんでした"])
        XCTAssertEqual(CommandKeyOverlayController.ikesuRows(.loaded(IkesuKeys(rows: [], configError: nil))).map(\.label), ["⌘ を使う割り当てはありません"])
        let broken = CommandShortcutCatalog.ikesuKeys(json: Data(#"{"actions":[{"action":"next_tab","keys":["prefix+n"]}],"commands":[],"error":"bad toml"}"#.utf8))
        XCTAssertEqual(broken?.configError, "bad toml")
        XCTAssertEqual(CommandKeyOverlayController.ikesuRows(.loaded(broken!)).map(\.label), ["設定を読めないため、既定の割り当て", "⌘ を使う割り当てはありません"])
    }

    func testLongListsAndLabelsFit() {
        let rows = (0..<30).map { CommandShortcut(keys: "⌘\($0)", label: String(repeating: "あ", count: 60)) }
        let fitted = CommandKeyOverlayController.fitted(rows)
        XCTAssertEqual(fitted.count, CommandKeyOverlayController.maxRows + 1)
        XCTAssertEqual(fitted.last?.label, "ほか 8 件")
        XCTAssertEqual(fitted[0].label.count, CommandKeyOverlayController.maxLabel)
        XCTAssertEqual(CommandShortcutCatalog.commandName("/usr/local/bin/deploy --token=SECRET prod"), "deploy")
        XCTAssertEqual(CommandShortcutCatalog.commandName("TOKEN=example-value deploy"), "コマンド")
        XCTAssertEqual(CommandShortcutCatalog.commandName("'my tool' run"), "コマンド")
        XCTAssertEqual(CommandShortcutCatalog.commandName("deploy\nrm -rf x"), "コマンド")
        XCTAssertEqual(CommandShortcutCatalog.commandName("exec \"${SHELL:-/bin/zsh}\" -l"), "exec")
        let json = #"{"actions":[],"commands":[{"key":"cmd+g","description":"","command":"lazygit -p ~/x"}]}"#
        XCTAssertEqual(CommandShortcutCatalog.ikesuShortcuts(json: Data(json.utf8)), [CommandShortcut(keys: "⌘G", label: "lazygit")])
    }

    /// Calls while a run is going share one more run, and only the newest
    /// result is handed out.
    func testLoaderRunsOneAtATimeAndKeepsTheNewest() {
        let gate = DispatchSemaphore(value: 0)
        var runs = 0
        let lock = NSLock()
        let loader = IkesuKeysLoader {
            lock.lock(); runs += 1; let n = runs; lock.unlock()
            if n == 1 { gate.wait() }
            return IkesuKeys(rows: [CommandShortcut(keys: "⌘\(n)", label: "run \(n)")], configError: nil)
        }
        var got: [String] = []
        let all = expectation(description: "all callbacks")
        all.expectedFulfillmentCount = 3
        for _ in 0..<3 {
            loader.load { keys in
                got.append(keys?.rows.first?.label ?? "nil")
                all.fulfill()
            }
        }
        gate.signal()
        wait(for: [all], timeout: 5)
        XCTAssertEqual(runs, 2)
        XCTAssertEqual(got, ["run 2", "run 2", "run 2"])
    }

    func testRunIkesuStopsAHungChildAndReadsAGoodOne() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let hung = dir.appendingPathComponent("hung")
        try "#!/bin/sh\nexec sleep 30\n".write(to: hung, atomically: true, encoding: .utf8)
        let good = dir.appendingPathComponent("good")
        try "#!/bin/sh\necho '{\"actions\":[{\"action\":\"next_workspace\",\"keys\":[\"cmd+j\"]}],\"commands\":[]}'\n".write(to: good, atomically: true, encoding: .utf8)
        for f in [hung, good] { try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: f.path) }
        let start = Date()
        XCTAssertNil(IkesuKeysLoader.runIkesu(ikesuBin: hung.path, environment: [:], deadline: 0.5))
        XCTAssertLessThan(Date().timeIntervalSince(start), 3)
        // A child that ignores SIGTERM is killed, and is gone when the call returns.
        let stubborn = dir.appendingPathComponent("stubborn")
        let pidFile = dir.appendingPathComponent("pid")
        try "#!/bin/sh\necho $$ > \(pidFile.path)\ntrap '' TERM\nwhile :; do sleep 0.1; done\n".write(to: stubborn, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: stubborn.path)
        let t0 = Date()
        XCTAssertNil(IkesuKeysLoader.runIkesu(ikesuBin: stubborn.path, environment: [:], deadline: 0.5))
        XCTAssertLessThan(Date().timeIntervalSince(t0), 4)
        let pid = try XCTUnwrap(Int32(String(contentsOf: pidFile, encoding: .utf8).trimmingCharacters(in: .whitespacesAndNewlines)))
        XCTAssertEqual(kill(pid, 0), -1, "the stubborn child is still alive")
        // A grandchild holding stdout open does not keep the call waiting, and
        // what the child wrote is used.
        let forks = dir.appendingPathComponent("forks")
        try "#!/bin/sh\nsleep 5 &\necho '{\"actions\":[{\"action\":\"next_workspace\",\"keys\":[\"cmd+j\"]}],\"commands\":[]}'\n".write(to: forks, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: forks.path)
        let t1 = Date()
        XCTAssertEqual(IkesuKeysLoader.runIkesu(ikesuBin: forks.path, environment: [:])?.rows.map(\.keys), ["⌘J"])
        XCTAssertLessThan(Date().timeIntervalSince(t1), 3)
        XCTAssertEqual(IkesuKeysLoader.runIkesu(ikesuBin: good.path, environment: [:])?.rows, [CommandShortcut(keys: "⌘J", label: "次のスペース・見出し")])
        XCTAssertNil(IkesuKeysLoader.runIkesu(ikesuBin: dir.appendingPathComponent("missing").path, environment: [:]))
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


/// Writes the sheet as a PNG for a look, only when IKESU_OVERLAY_SNAPSHOT names the file.
final class CommandKeyOverlaySnapshot: XCTestCase {
    func testWriteSnapshot() throws {
        guard let out = ProcessInfo.processInfo.environment["IKESU_OVERLAY_SNAPSHOT"] else { throw XCTSkip("snapshot only on request") }
        let json = #"{"actions":[{"action":"switch_workspace","keys":["cmd+1..9"]},{"action":"next_workspace","keys":["cmd+j"]},{"action":"previous_workspace","keys":["cmd+k"]},{"action":"focus_history_back","keys":["cmd+["]},{"action":"focus_history_forward","keys":["cmd+]"]},{"action":"workspace_search","keys":["cmd+f","prefix+/"]}],"commands":[]}"#
        let keys = try XCTUnwrap(CommandShortcutCatalog.ikesuKeys(json: Data(json.utf8)))
        let menu = NSMenu()
        let view = NSMenuItem(title: "View", action: nil, keyEquivalent: "")
        let sub = NSMenu()
        for (t, k, m) in [("新しいブラウザタブ", "t", NSEvent.ModifierFlags.command), ("ブラウザのタブを閉じる", "w", .command), ("判断待ちの一覧を開く", "a", [.command, .shift])] {
            let item = NSMenuItem(title: t, action: #selector(NSApplication.terminate(_:)), keyEquivalent: k)
            item.keyEquivalentModifierMask = m
            sub.addItem(item)
        }
        view.submenu = sub
        menu.addItem(view)
        let content = CommandKeyOverlayController.makeContent(state: .loaded(keys), app: CommandShortcutCatalog.menuShortcuts(menu))
        let window = NSWindow(contentRect: NSRect(origin: .zero, size: content.fittingSize), styleMask: [.borderless], backing: .buffered, defer: false)
        window.appearance = NSAppearance(named: .darkAqua)
        window.contentView = content
        content.layoutSubtreeIfNeeded()
        let rep = try XCTUnwrap(content.bitmapImageRepForCachingDisplay(in: content.bounds))
        content.cacheDisplay(in: content.bounds, to: rep)
        try XCTUnwrap(rep.representation(using: .png, properties: [:])).write(to: URL(fileURLWithPath: out))
    }
}

final class CommandPressRelayTests: XCTestCase {
    private func keys(_ inline: [String]) -> CommandKeyOverlayController.State {
        .loaded(IkesuKeys(rows: [], configError: nil, inlineHints: inline))
    }

    /// The request is an APC string no keyboard sends (a physical ⌘ is not
    /// it): sent once for an ikesu that draws the keys in place, then its end.
    func testRequestThenEndForAnIkesuThatDrawsHints() {
        var relay = CommandPressRelay()
        XCTAssertEqual(relay.held(keys(["switch_workspace"])), "\u{1b}_ikesu;command-hints=1\u{1b}\\")
        XCTAssertNil(relay.held(keys(["switch_workspace"])), "a second request while held")
        XCTAssertEqual(relay.ended(), "\u{1b}_ikesu;command-hints=0\u{1b}\\")
        XCTAssertNil(relay.ended(), "an end without a request")
    }

    /// An older ikesu (no inline_hints), keys not read yet or unreadable: nothing is sent.
    func testNothingForAnIkesuWithoutHints() {
        var relay = CommandPressRelay()
        for state in [keys([]), .loading, .failed] as [CommandKeyOverlayController.State] {
            XCTAssertNil(relay.held(state))
            XCTAssertNil(relay.ended())
        }
    }

    /// Keys read while the sheet is up and ⌘ alone still held send the
    /// request then; after the hold ended, or with the sheet gone, nothing.
    func testRequestWhenKeysArriveDuringTheHold() {
        var relay = CommandPressRelay()
        XCTAssertNil(relay.loaded(keys(["switch_workspace"]), sheetShown: false, commandAlone: true))
        XCTAssertNil(relay.loaded(keys(["switch_workspace"]), sheetShown: true, commandAlone: false))
        XCTAssertNotNil(relay.loaded(keys(["switch_workspace"]), sheetShown: true, commandAlone: true))
        XCTAssertNil(relay.loaded(keys(["switch_workspace"]), sheetShown: true, commandAlone: true), "sent twice")
    }

    private let json = """
    {"prefix":"ctrl+t","actions":[
      {"action":"switch_workspace","keys":["cmd+1..9"]},
      {"action":"next_workspace","keys":["cmd+j"]},
      {"action":"focus_history_back","keys":["cmd+["]},
      {"action":"workspace_search","keys":["cmd+f"]}
    ],"commands":[],"inline_hints":["switch_workspace","next_workspace","previous_workspace"]}
    """

    /// The key list shows every ⌘ key, the in-place ones too (first).
    func testKeyListShowsEveryCommandKey() throws {
        let keys = try XCTUnwrap(CommandShortcutCatalog.ikesuKeys(json: Data(json.utf8)))
        XCTAssertEqual(keys.inlineHints, ["switch_workspace", "next_workspace", "previous_workspace"])
        XCTAssertEqual(CommandKeyOverlayController.ikesuRows(.loaded(keys)).map(\.keys), ["⌘1…9", "⌘J", "⌘[", "⌘F"])
        let old = try XCTUnwrap(CommandShortcutCatalog.ikesuKeys(json: Data(json.replacingOccurrences(of: #","inline_hints":["switch_workspace","next_workspace","previous_workspace"]"#, with: "").utf8)))
        XCTAssertEqual(CommandKeyOverlayController.ikesuRows(.loaded(old)).map(\.keys), ["⌘1…9", "⌘J", "⌘[", "⌘F"])
    }
}

final class KeyListSheetTests: XCTestCase {
    private func controller(sent: @escaping (String) -> Void) -> (CommandKeyOverlayController, NSWindow) {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 400, height: 300), styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        let loader = IkesuKeysLoader { IkesuKeys(rows: [CommandShortcut(keys: "⌘[", label: "back")], configError: nil, inlineHints: ["switch_workspace"]) }
        let c = CommandKeyOverlayController(window: window, loader: loader, sendToTerminal: sent, monitorEvents: false)
        c.requiresKeyWindow = false
        return (c, window)
    }

    private func key(_ chars: String, code: UInt16, mods: NSEvent.ModifierFlags = []) -> NSEvent {
        NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: mods, timestamp: 0, windowNumber: 0, context: nil,
                         characters: chars, charactersIgnoringModifiers: chars, isARepeat: false, keyCode: code)!
    }

    /// ⌘/ opens the list and ⌘/ again closes it.
    func testCommandSlashTogglesTheList() {
        let (c, window) = controller { _ in }
        defer { window.close() }
        XCTAssertFalse(c.isSheetShown)
        c.toggleSheet()
        XCTAssertTrue(c.isSheetShown)
        c.toggleSheet()
        XCTAssertFalse(c.isSheetShown)
    }

    /// Esc closes the list and does not reach the terminal; other keys and
    /// Esc with no list open go on as usual and leave the list as it is.
    func testEscClosesWithoutReachingTheTerminal() {
        let (c, window) = controller { _ in }
        defer { window.close() }
        c.toggleSheet()
        let letter = key("j", code: 38, mods: .command)
        XCTAssertTrue(c.filter(letter) === letter, "another key was held back")
        XCTAssertTrue(c.isSheetShown, "another key closed the list")
        XCTAssertNil(c.filter(key("\u{1b}", code: 53)), "Esc reached the terminal")
        XCTAssertFalse(c.isSheetShown)
        // Its release (taken with it), then a new Esc with no list open.
        _ = c.filter(NSEvent.keyEvent(with: .keyUp, location: .zero, modifierFlags: [], timestamp: 0, windowNumber: 0, context: nil,
                                      characters: "\u{1b}", charactersIgnoringModifiers: "\u{1b}", isARepeat: false, keyCode: 53)!)
        let esc = key("\u{1b}", code: 53)
        XCTAssertTrue(c.filter(esc) === esc, "Esc with no list open was taken")
    }

    /// Holding ⌘ alone no longer opens the list; it only asks ikesu for the
    /// in-place keys, and ends that when another key comes.
    func testHoldSendsTheRequestAndOpensNothing() {
        var sent: [String] = []
        let (c, window) = controller { sent.append($0) }
        defer { window.close() }
        let loaded = expectation(description: "keys read")
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.3) { loaded.fulfill() }
        wait(for: [loaded], timeout: 2)
        c.beginHold()
        XCTAssertFalse(c.isSheetShown)
        XCTAssertEqual(sent, [CommandPressRelay.press])
        _ = c.filter(key("j", code: 38, mods: .command))
        XCTAssertEqual(sent, [CommandPressRelay.press, CommandPressRelay.release])
    }
}

final class KeyListReviewTests: XCTestCase {
    private func controller(rows: [CommandShortcut], item: NSMenuItem? = nil, sent: @escaping (String) -> Void = { _ in }) -> (CommandKeyOverlayController, NSWindow) {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 400, height: 300), styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        let loader = IkesuKeysLoader { IkesuKeys(rows: rows, configError: nil, inlineHints: ["switch_workspace"]) }
        let c = CommandKeyOverlayController(window: window, loader: loader, sendToTerminal: sent, monitorEvents: false, keyListItem: item)
        c.requiresKeyWindow = false
        return (c, window)
    }

    private func key(_ type: NSEvent.EventType, _ chars: String, code: UInt16, mods: NSEvent.ModifierFlags = [], repeated: Bool = false) -> NSEvent {
        NSEvent.keyEvent(with: type, location: .zero, modifierFlags: mods, timestamp: 0, windowNumber: 0, context: nil,
                         characters: chars, charactersIgnoringModifiers: chars, isARepeat: repeated, keyCode: code)!
    }

    private func settle() {
        let done = expectation(description: "keys read")
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.3) { done.fulfill() }
        wait(for: [done], timeout: 2)
    }

    final class Target: NSObject {
        var opened = 0
        @objc func toggle(_ sender: Any?) { opened += 1 }
    }

    /// ⌘/ opens the list through the menu only while ikesu has no ⌘/ of its
    /// own; when the user gave ⌘/ to ikesu, ⌘/ goes there and the list stays
    /// in the menu without the key.
    func testCommandSlashYieldsToTheUsersKey() {
        for (rows, opens) in [([CommandShortcut(keys: "⌘[", label: "back")], true), ([CommandShortcut(keys: "⌘/", label: "次のスペース")], false)] {
            let target = Target()
            let menu = NSMenu()
            let item = NSMenuItem(title: "キーの一覧", action: #selector(Target.toggle(_:)), keyEquivalent: "/")
            item.target = target
            menu.addItem(item)
            let (c, window) = controller(rows: rows, item: item)
            settle()
            XCTAssertEqual(menu.performKeyEquivalent(with: key(.keyDown, "/", code: 44, mods: .command)), opens, "rows \(rows)")
            XCTAssertEqual(target.opened, opens ? 1 : 0)
            XCTAssertEqual(item.keyEquivalent, opens ? "/" : "", "the item stays in the menu")
            withExtendedLifetime(c) { window.close() }
        }
    }

    /// The Esc that closes the list is taken whole: its repeats and its
    /// release too. The next Esc goes to the terminal as usual.
    func testClosingEscIsTakenUntilReleased() {
        let (c, window) = controller(rows: [])
        defer { window.close() }
        c.toggleSheet()
        XCTAssertNil(c.filter(key(.keyDown, "\u{1b}", code: 53)))
        XCTAssertFalse(c.isSheetShown)
        XCTAssertNil(c.filter(key(.keyDown, "\u{1b}", code: 53, repeated: true)), "a repeat reached the terminal")
        XCTAssertNil(c.filter(key(.keyUp, "\u{1b}", code: 53)), "the release reached the terminal")
        let next = key(.keyDown, "\u{1b}", code: 53)
        XCTAssertTrue(c.filter(next) === next, "the next Esc was taken")
        let up = key(.keyUp, "\u{1b}", code: 53)
        XCTAssertTrue(c.filter(up) === up)
    }

    /// Releasing a key does not end a ⌘ hold (only pressing one does).
    func testKeyUpDoesNotEndTheHold() {
        var sent: [String] = []
        let (c, window) = controller(rows: []) { sent.append($0) }
        defer { window.close() }
        settle()
        c.beginHold()
        _ = c.filter(key(.keyUp, "j", code: 38, mods: .command))
        XCTAssertEqual(sent, [CommandPressRelay.press])
    }
}
