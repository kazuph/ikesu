import AppKit

/// One row of the ⌘ cheat sheet: the keys to press and what they do.
struct CommandShortcut: Equatable {
    let keys: String
    let label: String
}

/// What `ikesu config keys --json` gave.
struct IkesuKeys: Equatable {
    /// The ⌘ rows of actions ikesu does not draw in place.
    let rows: [CommandShortcut]
    let configError: String?
    /// Actions this ikesu draws in place while ⌘ is held (its sidebar shows
    /// ⌘1…⌘9 and ⌘J/⌘K). Empty for an ikesu that does not.
    var inlineHints: [String] = []
    /// The ⌘ rows of those actions: shown in the sheet when they cannot be
    /// shown in place.
    var inlineRows: [CommandShortcut] = []
}

/// Builds the rows shown while ⌘ is held: the ⌘ keys ikesu itself handles
/// (read from `ikesu config keys --json`, so they follow the user's config)
/// and the ⌘ keys of the app's own menus.
enum CommandShortcutCatalog {
    /// Japanese names for ikesu actions. An action missing here shows its
    /// config name, so a new action is still listed.
    static let actionLabels: [String: String] = [
        "switch_workspace": "スペースへ移動",
        "next_workspace": "次のスペース・見出し",
        "previous_workspace": "前のスペース・見出し",
        "focus_history_back": "前に見ていた所へ戻る",
        "focus_history_forward": "戻る前の所へ進む",
        "workspace_search": "スペースを検索",
        "switch_tab": "タブへ移動",
        "next_tab": "次のタブ",
        "previous_tab": "前のタブ",
        "new_tab": "新しいタブ",
        "close_tab": "タブを閉じる",
        "rename_tab": "タブの名前を変える",
        "new_workspace": "新しいスペース",
        "close_workspace": "スペースを閉じる",
        "rename_workspace": "スペースの名前を変える",
        "workspace_picker": "スペースを選ぶ",
        "goto": "セッションを選ぶ",
        "main_menu": "メインメニュー",
        "help": "キーの一覧",
        "settings": "設定",
        "focus_agent": "エージェントへ移動",
        "next_agent": "次のエージェント",
        "previous_agent": "前のエージェント",
        "split_vertical": "左右に分割",
        "split_horizontal": "上下に分割",
        "close_pane": "ペインを閉じる",
        "rename_pane": "ペインの名前を変える",
        "zoom": "ペインを最大化",
        "last_pane": "直前のペイン",
        "focus_pane_left": "左のペイン",
        "focus_pane_right": "右のペイン",
        "focus_pane_up": "上のペイン",
        "focus_pane_down": "下のペイン",
        "toggle_sidebar": "左サイドバーの開閉",
        "toggle_sidebar_visible": "左サイドバーの開閉",
        "toggle_right_sidebar": "右サイドバーの表示を切り替え",
        "toggle_right_sidebar_visible": "右サイドバーの開閉",
        "zoom_focus_cycle": "ズーム→フォーカス→戻す",
        "copy_mode": "コピーモード",
        "edit_scrollback": "履歴をエディタで開く",
        "open_notification_target": "通知の場所を開く",
        "open_guard_approval": "承認画面を開く",
    ]

    /// Actions listed first, in this order; the rest follow by name.
    static let actionOrder = [
        "switch_workspace", "next_workspace", "previous_workspace",
        "focus_history_back", "focus_history_forward", "workspace_search",
    ]

    private struct KeysJSON: Decodable {
        struct Action: Decodable { let action: String; let keys: [String] }
        struct Command: Decodable { let key: String; let description: String?; let command: String? }
        let actions: [Action]
        let commands: [Command]?
        let error: String?
        // swiftlint:disable:next identifier_name
        let inline_hints: [String]?
    }

    /// The ⌘ rows from `ikesu config keys --json`, or nil when the output is
    /// not that JSON. `configError` is set when ikesu could not read the
    /// config and listed its defaults, as the screen then uses them.
    static func ikesuKeys(json: Data) -> IkesuKeys? {
        guard let decoded = try? JSONDecoder().decode(KeysJSON.self, from: json) else { return nil }
        let inline = Set(decoded.inline_hints ?? [])
        return IkesuKeys(
            rows: rows(decoded) { !inline.contains($0) },
            configError: decoded.error.flatMap { $0.isEmpty ? nil : $0 },
            inlineHints: decoded.inline_hints ?? [],
            inlineRows: rows(decoded, commands: false) { inline.contains($0) }
        )
    }

    /// The ⌘ rows only (empty when the output is not that JSON).
    static func ikesuShortcuts(json: Data) -> [CommandShortcut] {
        ikesuKeys(json: json)?.rows ?? []
    }

    /// Chords that start with the prefix are left out: they are typed after
    /// the prefix, not with ⌘ held.
    /// The rows of the actions `include` accepts (and of the commands).
    private static func rows(_ decoded: KeysJSON, commands: Bool = true, include: (String) -> Bool = { _ in true }) -> [CommandShortcut] {
        let rank = Dictionary(uniqueKeysWithValues: actionOrder.enumerated().map { ($1, $0) })
        let actions = decoded.actions.sorted {
            let l = rank[$0.action] ?? actionOrder.count, r = rank[$1.action] ?? actionOrder.count
            return l != r ? l < r : $0.action < $1.action
        }
        var rows: [CommandShortcut] = []
        for action in actions where include(action.action) {
            let label = actionLabels[action.action] ?? action.action.replacingOccurrences(of: "_", with: " ")
            for spec in action.keys {
                if let keys = commandKeys(spec) { rows.append(CommandShortcut(keys: keys, label: label)) }
            }
        }
        for command in commands ? decoded.commands ?? [] : [] {
            let description = (command.description ?? "").trimmingCharacters(in: .whitespaces)
            let label = description.isEmpty ? commandName(command.command ?? "") : description
            // A range that only partly applies comes as several keys.
            for spec in command.key.split(separator: " ") {
                if let keys = commandKeys(String(spec)) { rows.append(CommandShortcut(keys: keys, label: label)) }
            }
        }
        return rows
    }

    /// "cmd+shift+1..9" → "⇧⌘1…9". Nil for a chord without ⌘ or after the prefix.
    static func commandKeys(_ spec: String) -> String? {
        let raw = spec.trimmingCharacters(in: .whitespaces).split(separator: "+", omittingEmptySubsequences: false).map(String.init)
        guard raw.count >= 2, let rawKey = raw.last?.trimmingCharacters(in: .whitespaces), !rawKey.isEmpty else { return nil }
        let key = rawKey.lowercased()
        let mods = Set(raw.dropLast().map { $0.lowercased().trimmingCharacters(in: .whitespaces) })
        guard !mods.contains("prefix"), !mods.isDisjoint(with: ["cmd", "super", "command"]) else { return nil }
        // An upper-case letter means Shift, as it does to the screen.
        let upper = rawKey.count == 1 && rawKey != key
        var out = mods.contains("hyper") ? "Hyper+" : ""
        if mods.contains("ctrl") || mods.contains("control") { out += "⌃" }
        if !mods.isDisjoint(with: ["alt", "option", "opt", "meta"]) { out += "⌥" }
        if mods.contains("shift") || upper { out += "⇧" }
        out += "⌘"
        return out + keyName(key)
    }

    private static func keyName(_ key: String) -> String {
        switch key {
        case "minus": return "-"
        case "slash": return "/"
        case "plus": return "+"
        case "equal": return "="
        case "space": return "Space"
        case "enter", "return": return "↩"
        case "tab": return "⇥"
        case "backspace": return "⌫"
        case "up": return "↑"
        case "down": return "↓"
        case "left": return "←"
        case "right": return "→"
        default:
            if key.hasSuffix("..9"), let first = key.first { return "\(first)…9" }
            return key.count == 1 ? key.uppercased() : key
        }
    }

    /// A command without a description is shown by its program name only, so
    /// a long line or a value in its arguments does not reach the screen.
    /// Anything that is not plainly a program path (an assignment such as
    /// TOKEN=value, quotes, shell syntax, a line break) is shown as コマンド.
    static func commandName(_ command: String) -> String {
        let first = command.trimmingCharacters(in: .whitespaces).split(whereSeparator: { $0 == " " || $0 == "\t" }).first.map(String.init) ?? ""
        let plain = CharacterSet(charactersIn: "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-/~+@")
        guard !first.isEmpty, first.unicodeScalars.allSatisfy(plain.contains), !command.contains("\n") else { return "コマンド" }
        let name = (first as NSString).lastPathComponent
        return name.isEmpty ? "コマンド" : name
    }

    /// The ⌘ items of the app's menus, as AppKit will dispatch them.
    static func menuShortcuts(_ menu: NSMenu?) -> [CommandShortcut] {
        guard let menu else { return [] }
        var rows: [CommandShortcut] = []
        for item in menu.items where !item.isHidden && !universalActions.contains(item.action ?? Selector(("none"))) {
            if let submenu = item.submenu {
                rows += menuShortcuts(submenu)
                continue
            }
            let mods = item.keyEquivalentModifierMask
            guard !item.keyEquivalent.isEmpty, mods.contains(.command) else { continue }
            var keys = ""
            if mods.contains(.control) { keys += "⌃" }
            if mods.contains(.option) { keys += "⌥" }
            // An upper-case key equivalent means Shift without the mask bit.
            let equivalent = item.keyEquivalent
            let shifted = mods.contains(.shift) || (equivalent != equivalent.lowercased())
            if shifted { keys += "⇧" }
            keys += "⌘" + menuKeyName(equivalent)
            rows.append(CommandShortcut(keys: keys, label: item.title))
        }
        return rows
    }

    /// Edit and window commands every Mac app has; listing them only buries
    /// the ones particular to Ikesu.app.
    static let universalActions: Set<Selector> = [
        Selector(("undo:")), Selector(("redo:")), #selector(NSText.cut(_:)), #selector(NSText.copy(_:)),
        #selector(NSText.paste(_:)), #selector(NSText.selectAll(_:)), #selector(NSWindow.performMiniaturize(_:)),
    ]

    private static func menuKeyName(_ equivalent: String) -> String {
        switch equivalent {
        case "\r": return "↩"
        case "\t": return "⇥"
        case " ": return "Space"
        default: return equivalent.uppercased()
        }
    }
}

/// Shows the ⌘ cheat sheet while ⌘ alone is held, and hides it as soon as
/// another key or modifier is pressed, ⌘ is released, the app goes to the
/// background, or the window stops being the key window, closes, shrinks to
/// the Dock or changes full screen. It never takes focus or mouse events, so
/// it cannot change where typed keys go.
/// Tells ikesu that ⌘ alone is held, so it draws ⌘1…⌘9 and ⌘J/⌘K in place:
/// kitty's LeftSuper press when the sheet shows, its release when the sheet
/// goes. An ikesu that does not report inline_hints gets nothing.
struct CommandPressRelay {
    /// An APC string no keyboard sends, so a physical ⌘ (which a pane asking
    /// for every key makes the terminal report) is never taken for it.
    static let press = "\u{1b}_ikesu;command-hints=1\u{1b}\\"
    static let release = "\u{1b}_ikesu;command-hints=0\u{1b}\\"
    private(set) var sent = false

    /// The press to send as ⌘ is held long enough, or nil.
    mutating func held(_ state: CommandKeyOverlayController.State) -> String? {
        guard !sent, case let .loaded(keys) = state, !keys.inlineHints.isEmpty else { return nil }
        sent = true
        return Self.press
    }

    /// The request to send when the keys arrive during a hold (sheetShown:
    /// the hold has begun): only if ⌘ alone is still held, and once.
    mutating func loaded(_ state: CommandKeyOverlayController.State, sheetShown: Bool, commandAlone: Bool) -> String? {
        guard sheetShown, commandAlone else { return nil }
        return held(state)
    }

    /// The release to send as the hold ends: only after a press was sent.
    mutating func ended() -> String? {
        guard sent else { return nil }
        sent = false
        return Self.release
    }
}

/// Two things around ⌘:
/// - ⌘ held alone for `holdDelay` tells ikesu (CommandPressRelay), which
///   draws ⌘1…⌘9 and ⌘J/⌘K in place in its sidebar. Another key or
///   modifier, a click, releasing ⌘, the app going to the background or a
///   window change ends it. Nothing is drawn here for it.
/// - The key list (⌘/, from the menu) is a sheet over the window with every
///   ⌘ key of ikesu and of the app. ⌘/ again, Esc (which then does not reach
///   the terminal) or a window change closes it. It takes no focus and no
///   mouse events: other keys and clicks go where they always do.
final class CommandKeyOverlayController {
    static let holdDelay: TimeInterval = 0.7
    /// Rows per column; the rest is summed up in one line.
    static let maxRows = 22
    static let maxLabel = 40

    enum State: Equatable {
        case loading
        case failed
        case loaded(IkesuKeys)
    }

    private weak var window: NSWindow?
    private let loader: IkesuKeysLoader
    private(set) var state: State = .loading
    private var timer: Timer?
    private var holding = false
    private var panel: NSPanel?
    private var monitor: Any?
    private var observers: [NSObjectProtocol] = []
    private var relay = CommandPressRelay()
    private let sendToTerminal: ((String) -> Void)?
    private weak var keyListItem: NSMenuItem?
    /// The Esc that closed the list: its repeats and release are taken too.
    private var swallowingEsc = false
    /// Tests drive it with a window that is neither key nor on screen (and
    /// so put nothing on the screen).
    var requiresKeyWindow = true

    private func usable(_ window: NSWindow) -> Bool {
        !requiresKeyWindow || window.isKeyWindow && window.isVisible && !window.isMiniaturized
    }

    var isSheetShown: Bool { panel != nil }

    init(window: NSWindow, loader: IkesuKeysLoader, sendToTerminal: ((String) -> Void)? = nil, monitorEvents: Bool = true, keyListItem: NSMenuItem? = nil) {
        self.keyListItem = keyListItem
        self.window = window
        self.loader = loader
        self.sendToTerminal = sendToTerminal
        refresh()
        if monitorEvents {
            monitor = NSEvent.addLocalMonitorForEvents(matching: [.flagsChanged, .keyDown, .keyUp, .leftMouseDown, .rightMouseDown, .scrollWheel]) { [weak self] event in
                self?.filter(event)
            }
        }
        let center = NotificationCenter.default
        observers.append(center.addObserver(forName: NSApplication.didResignActiveNotification, object: nil, queue: .main) { [weak self] _ in self?.endAll() })
        for name in [NSWindow.didResignKeyNotification, NSWindow.willCloseNotification, NSWindow.willMiniaturizeNotification,
                     NSWindow.willEnterFullScreenNotification, NSWindow.willExitFullScreenNotification] {
            observers.append(center.addObserver(forName: name, object: window, queue: .main) { [weak self] _ in self?.endAll() })
        }
    }

    deinit {
        if let monitor { NSEvent.removeMonitor(monitor) }
        observers.forEach { NotificationCenter.default.removeObserver($0) }
    }

    private static func commandAlone(_ flags: NSEvent.ModifierFlags) -> Bool {
        flags.intersection([.command, .shift, .control, .option, .function, .capsLock]) == [.command]
    }

    /// Sees every key, modifier change and click before the app does. It
    /// returns nil only for the Esc that closes the sheet.
    func filter(_ event: NSEvent) -> NSEvent? {
        if swallowingEsc, event.keyCode == 53, event.type == .keyDown || event.type == .keyUp {
            // The rest of the Esc that closed the list.
            if event.type == .keyUp {
                swallowingEsc = false
            }
            return nil
        }
        if event.type == .keyUp {
            // A release ends nothing; only a press does.
            return event
        }
        if event.type == .keyDown, panel != nil, event.keyCode == 53,
           event.modifierFlags.intersection([.command, .shift, .control, .option]).isEmpty {
            endHold()
            closeSheet()
            swallowingEsc = true
            return nil
        }
        guard event.type == .flagsChanged, Self.commandAlone(event.modifierFlags) else {
            endHold()
            return event
        }
        guard timer == nil, !holding else { return event }
        timer = Timer.scheduledTimer(withTimeInterval: Self.holdDelay, repeats: false) { [weak self] _ in
            self?.timer = nil
            // ⌘ may have been released while no event reached the monitor.
            guard Self.commandAlone(NSEvent.modifierFlags) else { return }
            self?.beginHold()
        }
        return event
    }

    /// ⌘ has been held alone long enough: ask ikesu for the in-place keys.
    func beginHold() {
        guard let window, usable(window) else { return }
        holding = true
        if let send = sendToTerminal, let press = relay.held(state) {
            send(press)
        }
        // Pick up config edits and an ikesu updated meanwhile.
        refresh()
    }

    private func endHold() {
        timer?.invalidate()
        timer = nil
        holding = false
        if let release = relay.ended() {
            sendToTerminal?(release)
        }
    }

    private func endAll() {
        endHold()
        closeSheet()
        swallowingEsc = false
    }

    /// The key of the menu's キーの一覧: ⌘/, unless ikesu uses ⌘/ itself (the
    /// user's key wins; the list stays in the menu without a key).
    static func keyListKeyEquivalent(_ state: State) -> String {
        guard case let .loaded(keys) = state else { return "/" }
        return (keys.rows + keys.inlineRows).contains { $0.keys == "⌘/" } ? "" : "/"
    }

    /// ⌘/ (the menu's キーの一覧): opens the key list, or closes it.
    func toggleSheet() {
        if panel != nil {
            closeSheet()
        } else {
            openSheet()
        }
    }

    private func closeSheet() {
        guard let panel else { return }
        panel.parent?.removeChildWindow(panel)
        panel.orderOut(nil)
        self.panel = nil
    }

    /// Reads the keys again; a result arriving while the sheet is up redraws
    /// it, and one arriving during a hold sends the request then.
    private func refresh() {
        loader.load { [weak self] result in
            guard let self else { return }
            self.state = result.map { .loaded($0) } ?? .failed
            self.keyListItem?.keyEquivalent = Self.keyListKeyEquivalent(self.state)
            if self.panel != nil { self.layOut() }
            if let send = self.sendToTerminal,
               let press = self.relay.loaded(self.state, sheetShown: self.holding, commandAlone: Self.commandAlone(NSEvent.modifierFlags)) {
                send(press)
            }
        }
    }

    private func openSheet() {
        guard let window, usable(window) else { return }
        let panel = NSPanel(contentRect: .zero, styleMask: [.borderless, .nonactivatingPanel], backing: .buffered, defer: false)
        panel.isOpaque = false
        panel.backgroundColor = .clear
        panel.hasShadow = true
        panel.ignoresMouseEvents = true
        self.panel = panel
        layOut()
        if window.isVisible {
            window.addChildWindow(panel, ordered: .above)
            panel.orderFront(nil)
        }
        // Pick up config edits; the sheet redraws if they change it.
        refresh()
    }

    private func layOut() {
        guard let panel, let window else { return }
        let content = Self.makeContent(state: state, app: CommandShortcutCatalog.menuShortcuts(NSApp.mainMenu))
        panel.contentView = content
        let visible = window.screen?.visibleFrame ?? window.frame
        var size = content.fittingSize
        size.width = min(size.width, visible.width - 40)
        size.height = min(size.height, visible.height - 40)
        let frame = window.frame
        var origin = NSPoint(x: frame.midX - size.width / 2, y: frame.midY - size.height / 2)
        origin.x = max(visible.minX + 20, min(origin.x, visible.maxX - 20 - size.width))
        origin.y = max(visible.minY + 20, min(origin.y, visible.maxY - 20 - size.height))
        panel.setFrame(NSRect(origin: origin, size: size), display: true)
    }

    /// The ikesu rows: every ⌘ key, the in-place ones (⌘1…⌘9, ⌘J/⌘K) first.
    static func ikesuRows(_ state: State) -> [CommandShortcut] {
        if case let .loaded(keys) = state, !keys.inlineRows.isEmpty {
            return ikesuRows(.loaded(IkesuKeys(rows: keys.inlineRows + keys.rows, configError: keys.configError)))
        }
        switch state {
        case .loading:
            return [CommandShortcut(keys: "", label: "読み込み中…")]
        case .failed:
            return [CommandShortcut(keys: "", label: "ikesu から割り当てを読めませんでした")]
        case let .loaded(keys):
            var rows = keys.rows.isEmpty ? [CommandShortcut(keys: "", label: "⌘ を使う割り当てはありません")] : keys.rows
            if keys.configError != nil {
                rows.insert(CommandShortcut(keys: "⚠︎", label: "設定を読めないため、既定の割り当て"), at: 0)
            }
            return rows
        }
    }

    /// Long labels are cut, and rows past maxRows are summed up in one line.
    static func fitted(_ rows: [CommandShortcut]) -> [CommandShortcut] {
        var out = rows.prefix(maxRows).map { row -> CommandShortcut in
            row.label.count > maxLabel ? CommandShortcut(keys: row.keys, label: String(row.label.prefix(maxLabel - 1)) + "…") : row
        }
        if rows.count > maxRows {
            out.append(CommandShortcut(keys: "", label: "ほか \(rows.count - maxRows) 件"))
        }
        return out
    }

    static func makeContent(state: State, app: [CommandShortcut]) -> NSView {
        let effect = NSVisualEffectView()
        effect.material = .hudWindow
        effect.blendingMode = .behindWindow
        effect.state = .active
        effect.wantsLayer = true
        effect.layer?.cornerRadius = 14
        effect.layer?.masksToBounds = true

        let columns = NSStackView(views: [
            column(title: "ikesu", rows: fitted(ikesuRows(state))),
            column(title: "Ikesu.app", rows: fitted(app)),
        ])
        columns.orientation = .horizontal
        columns.alignment = .top
        columns.spacing = 36
        columns.translatesAutoresizingMaskIntoConstraints = false
        effect.addSubview(columns)
        NSLayoutConstraint.activate([
            columns.leadingAnchor.constraint(equalTo: effect.leadingAnchor, constant: 28),
            columns.trailingAnchor.constraint(equalTo: effect.trailingAnchor, constant: -28),
            columns.topAnchor.constraint(equalTo: effect.topAnchor, constant: 22),
            columns.bottomAnchor.constraint(equalTo: effect.bottomAnchor, constant: -22),
        ])
        return effect
    }

    private static func column(title: String, rows: [CommandShortcut]) -> NSView {
        let heading = NSTextField(labelWithString: title)
        heading.font = .boldSystemFont(ofSize: 15)
        heading.textColor = .secondaryLabelColor
        let grid = NSGridView(views: rows.map { row in
            let keys = NSTextField(labelWithString: row.keys)
            keys.font = .monospacedSystemFont(ofSize: 15, weight: .semibold)
            keys.alignment = .right
            let label = NSTextField(labelWithString: row.label)
            label.font = .systemFont(ofSize: 14)
            label.lineBreakMode = .byTruncatingTail
            return [keys, label]
        })
        grid.rowSpacing = 6
        grid.columnSpacing = 14
        if grid.numberOfColumns > 0 { grid.column(at: 0).xPlacement = .trailing }
        let stack = NSStackView(views: [heading, grid])
        stack.orientation = .vertical
        stack.alignment = .leading
        stack.spacing = 10
        return stack
    }
}

/// Runs `ikesu config keys --json` off the main thread: one run at a time
/// (callers while it runs share its result, and one more run follows for
/// them so a config edit is not missed), stopped after a deadline, and a
/// result never replaces a newer one.
final class IkesuKeysLoader {
    static let deadline: TimeInterval = 3

    private let run: () -> IkesuKeys?
    private var running = false
    private var again = false
    private var waiting: [(IkesuKeys?) -> Void] = []

    init(run: @escaping () -> IkesuKeys?) {
        self.run = run
    }

    /// Calls `done` on the main thread.
    func load(_ done: @escaping (IkesuKeys?) -> Void) {
        waiting.append(done)
        if running {
            again = true
            return
        }
        start()
    }

    private func start() {
        running = true
        again = false
        let run = self.run
        DispatchQueue.global(qos: .utility).async { [weak self] in
            let result = run()
            DispatchQueue.main.async {
                guard let self else { return }
                self.running = false
                if self.again {
                    self.start()
                    return
                }
                let callbacks = self.waiting
                self.waiting = []
                callbacks.forEach { $0(result) }
            }
        }
    }

    /// Runs the CLI and gives up after `deadline`. It returns only after its
    /// own child has exited: a child that ignores SIGTERM gets SIGKILL. The
    /// output is read as it comes, so a grandchild holding the pipe open
    /// cannot keep it waiting: once the child exits, what it wrote is used.
    static func runIkesu(ikesuBin: String, environment: [String: String], deadline: TimeInterval = deadline) -> IkesuKeys? {
        let proc = Process()
        proc.executableURL = URL(fileURLWithPath: ikesuBin)
        proc.arguments = ["config", "keys", "--json"]
        proc.environment = environment
        let out = Pipe()
        proc.standardOutput = out
        proc.standardError = FileHandle.nullDevice
        let exited = DispatchSemaphore(value: 0)
        let eof = DispatchSemaphore(value: 0)
        let lock = NSLock()
        var data = Data()
        proc.terminationHandler = { _ in exited.signal() }
        out.fileHandleForReading.readabilityHandler = { handle in
            let chunk = handle.availableData
            if chunk.isEmpty {
                handle.readabilityHandler = nil
                eof.signal()
                return
            }
            lock.lock(); data.append(chunk); lock.unlock()
        }
        defer {
            out.fileHandleForReading.readabilityHandler = nil
            try? out.fileHandleForReading.close()
        }
        do {
            try proc.run()
        } catch {
            return nil
        }
        if exited.wait(timeout: .now() + deadline) == .timedOut {
            proc.terminate()
            if exited.wait(timeout: .now() + 1) == .timedOut {
                kill(proc.processIdentifier, SIGKILL)
                exited.wait()
            }
            return nil
        }
        _ = eof.wait(timeout: .now() + 1)
        guard proc.terminationStatus == 0 else { return nil }
        lock.lock(); let output = data; lock.unlock()
        return CommandShortcutCatalog.ikesuKeys(json: output)
    }
}
