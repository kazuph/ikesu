import AppKit
import IkesuClientCore

/// One scroll/zoom transform for the source, ink, and comment views.
final class BrowserMarkupView: NSView {
    let document: ReviewDocument
    let scroll: NSScrollView = {
        let scroll = NSScrollView()
        scroll.contentView = CenteringClipView()
        return scroll
    }()
    let canvas: ReviewCanvas
    private let tools = NSStackView()
    private let picker = NSPopUpButton()
    private let color = NSColorWell()
    private let thickness = NSPopUpButton()
    private let undoButton = NSButton()
    private let redoButton = NSButton()
    private let comment = NSButton()
    private var fittedSize = CGSize.zero
    /// Whether the page keeps filling the pane as it is resized. Zooming by
    /// hand stops it; returning to the fitted size starts it again.
    private var followsPane = true
    private var lastZoom: CGFloat = 0
    var onZoom: (() -> Void)?
    /// The right-click menu for the shown file (copy, download).
    var fileMenu: (() -> NSMenu?)?
    var isDrawing = false {
        didSet {
            tools.isHidden = !isDrawing
            canvas.tool = isDrawing ? ReviewStroke.Tool(rawValue: picker.indexOfSelectedItem) : nil
        }
    }
    var zoom: CGFloat { scroll.magnification }
    var fit: CGFloat {
        let scroller = scroll.scrollerStyle == .legacy ? NSScroller.scrollerWidth(for: .regular, scrollerStyle: .legacy) : 0
        let width = (scroll.frame.width - scroller - 2) / document.size.width
        guard document.isImage else { return min(1, max(scroll.minMagnification, width)) }
        // A picture shows whole, larger than life if the pane is. A very tall
        // one (a full-page screenshot) fills the width and scrolls.
        let tall = document.size.height > document.size.width * 3
        let whole = min((scroll.frame.width - 2) / document.size.width, (scroll.frame.height - 2) / document.size.height)
        return min(scroll.maxMagnification, max(scroll.minMagnification, tall ? width : whole))
    }

    override func menu(for event: NSEvent) -> NSMenu? {
        fileMenu?() ?? super.menu(for: event)
    }

    init(document: ReviewDocument) {
        self.document = document
        canvas = ReviewCanvas(document: document)
        super.init(frame: .zero)
        scroll.hasVerticalScroller = true
        scroll.hasHorizontalScroller = true
        scroll.autohidesScrollers = true
        scroll.backgroundColor = .windowBackgroundColor
        scroll.documentView = canvas
        scroll.allowsMagnification = true
        scroll.minMagnification = 0.01
        scroll.maxMagnification = 12
        scroll.contentView.postsBoundsChangedNotifications = true
        NotificationCenter.default.addObserver(self, selector: #selector(clipChanged),
                                                name: NSView.boundsDidChangeNotification, object: scroll.contentView)
        scroll.postsFrameChangedNotifications = true
        NotificationCenter.default.addObserver(self, selector: #selector(paneResized),
                                                name: NSView.frameDidChangeNotification, object: scroll)
        tools.orientation = .horizontal
        tools.spacing = 5
        tools.isHidden = true
        picker.addItems(withTitles: ReviewStroke.Tool.allCases.map(\.title))
        picker.target = self
        picker.action = #selector(toolChanged)
        picker.toolTip = "描画ツール（⌥ドラッグで移動）"
        color.color = .systemRed
        color.colorWellStyle = .minimal
        color.toolTip = "インクの色"
        color.action = #selector(toolChanged)
        color.target = self
        color.widthAnchor.constraint(equalToConstant: 32).isActive = true
        thickness.addItems(withTitles: ["細", "中", "太"])
        thickness.selectItem(at: 1)
        thickness.toolTip = "線の太さ"
        thickness.target = self
        thickness.action = #selector(toolChanged)
        for (button, icon, title, action) in [
            (undoButton, "arrow.uturn.backward", "取り消す", #selector(undoInk)),
            (redoButton, "arrow.uturn.forward", "やり直す", #selector(redoInk)),
            (comment, "bubble.left", "赤入れにコメント", #selector(commentOnInk))
        ] {
            button.image = NSImage(systemSymbolName: icon, accessibilityDescription: title)
            button.toolTip = title
            button.bezelStyle = .rounded
            button.target = self
            button.action = action
        }
        comment.title = "コメント"
        comment.imagePosition = .imageLeading
        for control in [picker, color, thickness, undoButton, redoButton, comment] as [NSControl] {
            control.controlSize = .small
            tools.addArrangedSubview(control)
        }
        let stack = NSStackView(views: [tools, scroll])
        stack.orientation = .vertical
        stack.spacing = 3
        stack.translatesAutoresizingMaskIntoConstraints = false
        addSubview(stack)
        NSLayoutConstraint.activate([
            stack.topAnchor.constraint(equalTo: topAnchor), stack.bottomAnchor.constraint(equalTo: bottomAnchor),
            stack.leadingAnchor.constraint(equalTo: leadingAnchor), stack.trailingAnchor.constraint(equalTo: trailingAnchor),
            scroll.widthAnchor.constraint(equalTo: widthAnchor),
            tools.heightAnchor.constraint(equalToConstant: 30)
        ])
        canvas.changed = { [weak self] in self?.refreshActions() }
        refreshActions()
    }

    required init?(coder: NSCoder) { fatalError() }

    @objc private func paneResized() {
        guard scroll.frame.width > 2, scroll.frame.height > 2, scroll.frame.size != fittedSize else { return }
        let first = fittedSize == .zero
        fittedSize = scroll.frame.size
        guard followsPane else {
            onZoom?() // The badge compares with the fitted size.
            return
        }
        let top = first ? 0 : max(0, scroll.contentView.bounds.minY)
        setZoom(fit)
        let clip = scroll.contentView
        clip.scroll(to: clip.constrainBoundsRect(CGRect(origin: CGPoint(x: 0, y: top), size: clip.bounds.size)).origin)
        scroll.reflectScrolledClipView(clip)
    }

    func setZoom(_ scale: CGFloat) {
        scroll.magnification = min(scroll.maxMagnification, max(scroll.minMagnification, scale))
        clipChanged()
        followsPane = abs(zoom - fit) < fit * 0.005
    }

    @objc private func clipChanged() {
        // Scrolling already moves the canvas. Only zoom changes the badge size.
        guard lastZoom != zoom else { return }
        lastZoom = zoom
        followsPane = abs(zoom - fit) < fit * 0.005
        canvas.updatePins()
        onZoom?()
    }

    @objc private func toolChanged() {
        canvas.tool = ReviewStroke.Tool(rawValue: picker.indexOfSelectedItem)
        canvas.color = color.color
        canvas.weight = [0.5, 1, 2][thickness.indexOfSelectedItem]
    }
    @objc private func undoInk() { canvas.undoInk() }
    @objc private func redoInk() { canvas.redoInk() }
    @objc private func commentOnInk() { canvas.commentOnInk() }

    private func refreshActions() {
        undoButton.isEnabled = canvas.canUndo
        redoButton.isEnabled = canvas.canRedo
        comment.isEnabled = document.pages.contains { !$0.strokes.isEmpty }
    }
}

/// Keeps a page smaller than the pane in its middle.
private final class CenteringClipView: NSClipView {
    override func constrainBoundsRect(_ proposed: NSRect) -> NSRect {
        var rect = super.constrainBoundsRect(proposed)
        guard let page = documentView?.frame else { return rect }
        if rect.width > page.width { rect.origin.x = page.midX - rect.width / 2 }
        if rect.height > page.height { rect.origin.y = page.midY - rect.height / 2 }
        return rect
    }
}

final class ReviewCanvas: NSView {
    typealias Pin = BrowserPaneViewController.BrowserPinnedComment
    let document: ReviewDocument
    var changed: (() -> Void)?
    var onComment: ((ReviewPage, ReviewLocation, CGRect) -> Void)?
    var commenting = false
    var tool: ReviewStroke.Tool?
    var color: NSColor = .systemRed
    var weight: CGFloat = 1
    private var dragging: ReviewPage?
    private var panOrigin: CGPoint?
    private var click: CGPoint?
    private var lastInkPage: ReviewPage?
    private typealias Change = (page: ReviewPage, strokes: [ReviewStroke])
    private var history: [Change] = []
    private var redoHistory: [Change] = []
    var canUndo: Bool { !history.isEmpty }
    var canRedo: Bool { !redoHistory.isEmpty }
    private var pins: [UUID: (Pin, NSButton)] = [:]
    private let bubble = NSTextField(wrappingLabelWithString: "")
    private var expanded: UUID?
    override var isFlipped: Bool { true }
    override var acceptsFirstResponder: Bool { true }
    private var zoom: CGFloat { enclosingScrollView?.magnification ?? 1 }

    init(document: ReviewDocument) {
        self.document = document
        super.init(frame: CGRect(origin: .zero, size: document.size))
        bubble.font = .systemFont(ofSize: 13, weight: .medium)
        bubble.textColor = .white
        bubble.alignment = .center
        bubble.wantsLayer = true
        bubble.layer?.backgroundColor = NSColor(white: 0.13, alpha: 0.94).cgColor
        bubble.layer?.cornerRadius = 5
        bubble.isHidden = true
        addSubview(bubble)
    }
    required init?(coder: NSCoder) { fatalError() }

    override func draw(_ dirtyRect: NSRect) {
        guard let context = NSGraphicsContext.current?.cgContext else { return }
        for page in document.pages where page.frame.intersects(dirtyRect) {
            context.saveGState()
            context.translateBy(x: page.frame.minX, y: page.frame.minY)
            page.draw(in: context)
            context.restoreGState()
        }
    }

    private func refresh(_ page: ReviewPage) {
        setNeedsDisplay(page.frame)
        lastInkPage = page
        changed?()
    }

    func undoInk() {
        guard let state = history.popLast() else { return }
        redoHistory.append((state.page, state.page.strokes))
        state.page.strokes = state.strokes
        refresh(state.page)
    }

    func redoInk() {
        guard let state = redoHistory.popLast() else { return }
        history.append((state.page, state.page.strokes))
        state.page.strokes = state.strokes
        refresh(state.page)
    }

    private func local(_ p: CGPoint, in page: ReviewPage) -> CGPoint {
        CGPoint(x: p.x - page.frame.minX, y: p.y - page.frame.minY)
    }

    func beginInk(at point: CGPoint) {
        guard let tool, tool != .hand, let page = document.pages.first(where: { $0.frame.contains(point) }) else { return }
        dragging = page
        history.append((page, page.strokes))
        if history.count > 100 { history.removeFirst() }
        redoHistory.removeAll()
        if tool != .eraser {
            let width: CGFloat = tool == .marker ? 16 : tool == .pen ? 3 : 1.5
            page.strokes.append(ReviewStroke(tool: tool, color: color.cgColor, width: width * weight / zoom, points: []))
        }
        extendInk(to: point)
    }

    func extendInk(to point: CGPoint) {
        guard let page = dragging else { return }
        let p = local(point, in: page)
        if tool == .eraser {
            page.strokes.removeAll { $0.intersects(p, radius: 7 * weight / zoom) }
        } else if !page.strokes.isEmpty {
            page.strokes[page.strokes.count - 1].points.append(p)
        }
        setNeedsDisplay(page.frame)
    }

    func endInk() {
        if let dragging { refresh(dragging) }
        dragging = nil
    }

    override func mouseDown(with event: NSEvent) {
        window?.makeFirstResponder(self)
        let p = convert(event.locationInWindow, from: nil)
        if event.modifierFlags.contains(.option) || tool == .hand || (tool == nil && !commenting) {
            panOrigin = p
        } else if tool != nil {
            beginInk(at: p)
        } else {
            click = p
        }
    }

    override func mouseDragged(with event: NSEvent) {
        let p = convert(event.locationInWindow, from: nil)
        if let click, hypot(p.x - click.x, p.y - click.y) * zoom > 4 {
            panOrigin = click
            self.click = nil
        }
        if let origin = panOrigin {
            scroll(CGPoint(x: visibleRect.minX + origin.x - p.x, y: visibleRect.minY + origin.y - p.y))
        } else {
            extendInk(to: p)
        }
    }

    override func mouseUp(with event: NSEvent) {
        endInk()
        panOrigin = nil
        if let click { requestComment(at: click) }
        click = nil
    }

    func commentOnInk() {
        let recent = lastInkPage.flatMap { $0.strokes.isEmpty ? nil : $0 }
        guard let page = recent ?? document.pages.last(where: { !$0.strokes.isEmpty }),
              let stroke = page.strokes.last else { return }
        let box = stroke.path.boundingBoxOfPath.insetBy(dx: -0.5, dy: -0.5).intersection(page.bounds)
        guard !box.isNull else { return }
        let p = CGPoint(x: page.frame.minX + box.midX, y: page.frame.minY + box.midY)
        scrollToVisible(CGRect(origin: p, size: .zero).insetBy(dx: -20, dy: -20))
        requestComment(at: p)
    }

    func requestComment(at point: CGPoint) {
        guard let page = document.pages.first(where: { $0.frame.contains(point) }) else { return }
        let location = page.location(at: local(point, in: page), zoom: zoom)
        onComment?(page, location, CGRect(origin: point, size: .zero).insetBy(dx: -3/zoom, dy: -3/zoom))
    }

    func setPins(_ items: [Pin], open: UUID? = nil) {
        for (_, button) in pins.values { button.removeFromSuperview() }
        pins.removeAll()
        expanded = open
        bubble.isHidden = true
        for pin in items where pin.comment.selection.pageURL == document.url.absoluteString {
            guard let location = pin.comment.selection.location, document.page(for: location) != nil else { continue }
            let button = NSButton(title: "", target: self, action: #selector(togglePin))
            button.isBordered = false
            button.wantsLayer = true
            button.layer?.cornerRadius = 12
            button.layer?.borderColor = NSColor.white.cgColor
            button.layer?.borderWidth = 1.5
            button.layer?.backgroundColor = (pin.isSent ? NSColor.systemGreen : NSColor.systemBlue).cgColor
            button.attributedTitle = NSAttributedString(string: "\(pin.number)", attributes: [
                .foregroundColor: NSColor.white, .font: NSFont.systemFont(ofSize: 12, weight: .bold)
            ])
            button.toolTip = "\(location.label)\n\(pin.comment.comment)"
            addSubview(button)
            pins[pin.comment.id] = (pin, button)
        }
        updatePins()
    }

    @objc private func togglePin(_ sender: NSButton) {
        guard let id = pins.first(where: { $0.value.1 === sender })?.key else { return }
        expanded = id == expanded ? nil : id
        bubble.isHidden = expanded == nil
        updatePins()
    }

    func updatePins() {
        for (id, (pin, button)) in pins {
            guard let location = pin.comment.selection.location, let page = document.page(for: location) else { continue }
            let x = page.frame.minX + location.point.x, y = page.frame.minY + location.point.y
            let size = CGSize(width: max(24, button.attributedTitle.size().width + 10), height: 24)
            button.frame = CGRect(x: x - size.width / (2 * zoom), y: y - size.height / (2 * zoom),
                                  width: size.width / zoom, height: size.height / zoom)
            button.bounds = CGRect(origin: .zero, size: size)
            if expanded == id {
                bubble.stringValue = pin.comment.comment
                let w = min(260, max(1, bounds.width * zoom), ceil(bubble.attributedStringValue.size().width) + 24)
                let h = bubble.cell?.cellSize(forBounds: CGRect(x: 0, y: 0, width: w, height: 1000)).height ?? 24
                let left = min(bounds.width - w / zoom, max(0, x - w / (2 * zoom)))
                let gap = 4 / zoom
                let top = button.frame.maxY + gap + h / zoom < bounds.height
                    ? button.frame.maxY + gap : button.frame.minY - h / zoom - gap
                bubble.frame = CGRect(x: left, y: max(0, top), width: w / zoom, height: h / zoom)
                bubble.bounds = CGRect(x: 0, y: 0, width: w, height: h)
                bubble.isHidden = false
            }
        }
    }

    func reveal(_ id: UUID) {
        guard let (_, button) = pins[id] else { return }
        expanded = id
        updatePins()
        scrollToVisible(button.frame.insetBy(dx: -12/zoom, dy: -12/zoom))
    }
}
