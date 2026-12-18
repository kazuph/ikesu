import AppKit

/// One row of the ⌘ cheat sheet: the keys to press and what they do.
struct CommandShortcut: Equatable {
    let keys: String
    let label: String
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
        "toggle_sidebar": "サイドバーの開閉",
        "toggle_right_sidebar": "右サイドバーの開閉",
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
    }

    /// The ⌘ rows from `ikesu config keys --json`. Chords that start with the
    /// prefix are left out: they are typed after the prefix, not with ⌘ held.
    static func ikesuShortcuts(json: Data) -> [CommandShortcut] {
        guard let decoded = try? JSONDecoder().decode(KeysJSON.self, from: json) else { return [] }
        let rank = Dictionary(uniqueKeysWithValues: actionOrder.enumerated().map { ($1, $0) })
        let actions = decoded.actions.sorted {
            let l = rank[$0.action] ?? actionOrder.count, r = rank[$1.action] ?? actionOrder.count
            return l != r ? l < r : $0.action < $1.action
        }
        var rows: [CommandShortcut] = []
        for action in actions {
            let label = actionLabels[action.action] ?? action.action.replacingOccurrences(of: "_", with: " ")
            for spec in action.keys {
                if let keys = commandKeys(spec) { rows.append(CommandShortcut(keys: keys, label: label)) }
            }
        }
        for command in decoded.commands ?? [] {
            guard let keys = commandKeys(command.key) else { continue }
            let description = command.description ?? ""
            rows.append(CommandShortcut(keys: keys, label: description.isEmpty ? (command.command ?? "") : description))
        }
        return rows
    }

    /// "cmd+shift+1..9" → "⇧⌘1…9". Nil for a chord without ⌘ or after the prefix.
    static func commandKeys(_ spec: String) -> String? {
        let parts = spec.lowercased().split(separator: "+", omittingEmptySubsequences: false).map(String.init)
        guard parts.count >= 2, let key = parts.last, !key.isEmpty else { return nil }
        let mods = Set(parts.dropLast())
        guard !mods.contains("prefix"), !mods.isDisjoint(with: ["cmd", "super", "command"]) else { return nil }
        var out = ""
        if mods.contains("ctrl") || mods.contains("control") { out += "⌃" }
        if mods.contains("alt") || mods.contains("option") || mods.contains("opt") { out += "⌥" }
        if mods.contains("shift") { out += "⇧" }
        out += "⌘"
        return out + keyName(key)
    }

    private static func keyName(_ key: String) -> String {
        switch key {
        case "minus": return "-"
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
/// another key or modifier is pressed, ⌘ is released, or the app goes to the
/// background. It never takes focus or mouse events, so it cannot change
/// where typed keys go.
final class CommandKeyOverlayController {
    static let holdDelay: TimeInterval = 0.7

    private weak var window: NSWindow?
    private let loadIkesuShortcuts: () -> [CommandShortcut]?
    private var ikesuShortcuts: [CommandShortcut]?
    private var timer: Timer?
    private var panel: NSPanel?
    private var monitor: Any?
    private var resignObserver: NSObjectProtocol?

    init(window: NSWindow, loadIkesuShortcuts: @escaping () -> [CommandShortcut]?) {
        self.window = window
        self.loadIkesuShortcuts = loadIkesuShortcuts
        refreshIkesuShortcuts()
        monitor = NSEvent.addLocalMonitorForEvents(matching: [.flagsChanged, .keyDown, .leftMouseDown, .rightMouseDown, .scrollWheel]) { [weak self] event in
            self?.observe(event)
            return event
        }
        resignObserver = NotificationCenter.default.addObserver(
            forName: NSApplication.didResignActiveNotification, object: nil, queue: .main
        ) { [weak self] _ in self?.cancel() }
    }

    deinit {
        if let monitor { NSEvent.removeMonitor(monitor) }
        if let resignObserver { NotificationCenter.default.removeObserver(resignObserver) }
    }

    private func observe(_ event: NSEvent) {
        guard event.type == .flagsChanged else {
            cancel()
            return
        }
        let mods = event.modifierFlags.intersection([.command, .shift, .control, .option, .function, .capsLock])
        if mods == [.command] {
            guard timer == nil, panel == nil else { return }
            timer = Timer.scheduledTimer(withTimeInterval: Self.holdDelay, repeats: false) { [weak self] _ in
                self?.timer = nil
                self?.show()
            }
        } else {
            cancel()
        }
    }

    private func cancel() {
        timer?.invalidate()
        timer = nil
        if let panel {
            panel.parent?.removeChildWindow(panel)
            panel.orderOut(nil)
            self.panel = nil
        }
    }

    private func refreshIkesuShortcuts() {
        let load = loadIkesuShortcuts
        DispatchQueue.global(qos: .utility).async { [weak self] in
            let rows = load()
            DispatchQueue.main.async { self?.ikesuShortcuts = rows }
        }
    }

    private func show() {
        guard let window, window.isKeyWindow else { return }
        let content = Self.makeContent(ikesu: ikesuShortcuts, app: CommandShortcutCatalog.menuShortcuts(NSApp.mainMenu))
        let size = content.fittingSize
        let frame = window.frame
        let origin = NSPoint(x: frame.midX - size.width / 2, y: frame.midY - size.height / 2)
        let panel = NSPanel(contentRect: NSRect(origin: origin, size: size), styleMask: [.borderless, .nonactivatingPanel], backing: .buffered, defer: false)
        panel.isOpaque = false
        panel.backgroundColor = .clear
        panel.hasShadow = true
        panel.ignoresMouseEvents = true
        panel.contentView = content
        window.addChildWindow(panel, ordered: .above)
        panel.orderFront(nil)
        self.panel = panel
        // Pick up config edits for the next time.
        refreshIkesuShortcuts()
    }

    static func makeContent(ikesu: [CommandShortcut]?, app: [CommandShortcut]) -> NSView {
        let effect = NSVisualEffectView()
        effect.material = .hudWindow
        effect.blendingMode = .behindWindow
        effect.state = .active
        effect.wantsLayer = true
        effect.layer?.cornerRadius = 14
        effect.layer?.masksToBounds = true

        let columns = NSStackView(views: [
            column(title: "ikesu", rows: ikesuRows(ikesu)),
            column(title: "Ikesu.app", rows: app),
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

    private static func ikesuRows(_ rows: [CommandShortcut]?) -> [CommandShortcut] {
        guard let rows else { return [CommandShortcut(keys: "", label: "ikesu の設定を読めませんでした")] }
        return rows.isEmpty ? [CommandShortcut(keys: "", label: "⌘ を使う割り当てはありません")] : rows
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
