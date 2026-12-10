// usage: check <work dir> [screenshot.png]
// Images get tabs like videos (zoom, full screen, ← →), no tab is made for
// links alone, and local file paths in the text open as `open` does.
import AppKit
import Foundation

let app = NSApplication.shared
app.setActivationPolicy(.accessory)
app.finishLaunching()
app.appearance = NSAppearance(named: .darkAqua)
let root = CommandLine.arguments[1]
let shot = CommandLine.arguments.count > 2 ? CommandLine.arguments[2] : nil
func pump(_ seconds: TimeInterval) { RunLoop.current.run(until: Date(timeIntervalSinceNow: seconds)) }
func check(_ ok: Bool, _ message: String) { if !ok { fputs("FAIL: \(message)\n", stderr); exit(1) } }
func waitFor(_ seconds: TimeInterval, _ done: () -> Bool) -> Bool {
  let end = Date(timeIntervalSinceNow: seconds)
  while Date() < end { if done() { return true }; pump(0.05) }
  return done()
}
func png(_ path: String, width: Int, height: Int, color: NSColor) {
  let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: width, pixelsHigh: height, bitsPerSample: 8, samplesPerPixel: 4,
    hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
  NSGraphicsContext.saveGraphicsState()
  NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
  color.setFill(); NSRect(x: 0, y: 0, width: width, height: height).fill()
  NSColor.white.setFill(); NSRect(x: width / 4, y: height / 4, width: width / 2, height: height / 2).fill()
  NSGraphicsContext.restoreGraphicsState()
  try! rep.representation(using: .png, properties: [:])!.write(to: URL(fileURLWithPath: path))
}
func key(_ controller: DialogController, _ code: UInt16, _ chars: String, _ mods: NSEvent.ModifierFlags = []) -> NSEvent? {
  let event = NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: mods, timestamp: 0, windowNumber: controller.panel.windowNumber,
    context: nil, characters: chars, charactersIgnoringModifiers: chars, isARepeat: false, keyCode: code)!
  return controller.handleKey(event)
}
func spec(_ fields: [String: Any]) -> DialogSpec {
  var input: [String: Any] = ["window_title": "画像の試験", "title": "この画像でよいですか", "multi_select": false, "allow_text": true,
    "options": [["id": "ok", "label": "これでよい", "description": "このまま進めます"], ["id": "fix", "label": "直す", "description": "直します"]]]
  input.merge(fields) { _, new in new }
  return try! JSONDecoder().decode(DialogSpec.self, from: JSONSerialization.data(withJSONObject: input))
}
// The icons over a view's top-right corner: there, icon-only, and the
// topmost view where they are, so a click reaches them and not the media.
func iconsOnCorner(_ buttons: [NSButton], of target: NSView, in content: NSView) -> Bool {
  let corner = target.convert(target.bounds, to: nil)
  return buttons.allSatisfy { button in
    let rect = button.convert(button.bounds, to: nil)
    let mid = content.convert(NSPoint(x: rect.midX, y: rect.midY), from: nil)
    var hit = content.hitTest(mid)
    while let view = hit, view !== button { hit = view.superview }
    return button.title.isEmpty && button.image != nil && corner.contains(rect)
      && corner.maxX - rect.maxX < 60 && corner.maxY - rect.maxY < 40 && hit === button
  }
}
func snapshot(_ view: NSView, _ name: String) {
  guard let dir = ProcessInfo.processInfo.environment["IKESU_DIALOG_SNAPSHOT"], let rep = view.bitmapImageRepForCachingDisplay(in: view.bounds) else { return }
  view.cacheDisplay(in: view.bounds, to: rep)
  try? rep.representation(using: .png, properties: [:])?.write(to: URL(fileURLWithPath: dir + "/" + name + ".png"))
}
func links(_ view: NSView) -> [String] {
  var out: [String] = []
  if let field = view as? RichTextLabel, let storage = field.textStorage {
    storage.enumerateAttribute(.link, in: NSRange(location: 0, length: storage.length)) { value, range, _ in
      if let value = value as? String { out.append(value) }
    }
  }
  return out + view.subviews.flatMap(links)
}

let wide = root + "/横長の画像.png", tall = root + "/tall.png", memo = root + "/メモ 1.txt"
png(wide, width: 2400, height: 1200, color: .systemBlue)
png(tall, width: 300, height: 600, color: .systemPink)
try! "memo".write(toFile: memo, atomically: true, encoding: .utf8)
let missing = root + "/無い.txt"

// Pure helper: existing local paths only, trailing punctuation and quotes trimmed.
let sample = "見て \(memo.replacingOccurrences(of: " ", with: "_"))、 「\(wide)」と \(missing) と https://example.com/x/y"
let found = fileLinkRanges(sample).map(\.path)
check(found == [wide], "file links: \(found)")
let bang = root + "/report!", plainReport = root + "/report", other = root + "/other"
for path in [bang, plainReport, other] { try! "x".write(toFile: path, atomically: true, encoding: .utf8) }
check(fileLinkRanges("見て \(bang)").map(\.path) == [bang], "a real name ending in ! is kept whole, even when the shorter name exists")
check(fileLinkRanges("見て \(other)!").map(\.path) == [other], "a sentence's ! is not part of the path")
check(isImageSource("/a/b.PNG") && isImageSource("https://x.test/a.webp?x=1") && !isImageSource("/a/b.mp4"), "image sources")

let body = "差し替えた画像です。\n画像: \(wide)\n縦長: \(tall)\nメモは「\(memo)」、無いのは \(missing)\n参考 https://example.com/reference"
let controller = DialogController(spec: spec(["body": body, "media_sources": [wide, tall, "https://example.com/reference"]]), specPath: root + "/image.json")
var opened: [URL] = []
controller.openLink = { opened.append($0); return true }
controller.build()
controller.show()
let panel = controller.panel!, content = panel.contentView!
controller.respond(["status": "rich_image", "source": wide, "path": wide])
controller.respond(["status": "rich_image", "source": tall, "path": tall])
controller.respond(["status": "rich_card", "title": "参考ページ", "url": "https://example.com/reference", "site": "example.com", "source": "https://example.com/reference"])
check(waitFor(5) { controller.imageViewsBySource.count == 2 }, "both images load: \(controller.imageViewsBySource.keys)")
content.layoutSubtreeIfNeeded(); pump(0.3)

// Tabs: the two images and nothing for the link.
check(controller.tabKeys == [wide, tall], "tabs are the images only: \(controller.tabKeys)")
check(!controller.tabBar.isHidden && controller.tabBar.items.count == 2, "tab bar shows both images: \(controller.tabBar.items.map(\.titleLabel.stringValue))")
check(!controller.mediaFooter.isHidden && controller.mediaToolRows[wide].map { $0.arrangedSubviews.compactMap { $0 as? NSButton }.count } == 3, "tools row under the image: zoom out, fit, zoom in")
check(controller.imageFullscreenButtons[wide]?.isEnabled == true, "full screen button enabled once loaded")
check(iconsOnCorner([controller.openButtons[wide]!, controller.imageFullscreenButtons[wide]!], of: controller.imageViewsBySource[wide]!, in: content), "open and full screen are icons over the image's top-right corner")
snapshot(content, "image")
check(controller.mediaCards["https://example.com/reference"]?.isHidden == true, "link card is not shown beside image tabs")
check(content.bounds.width > Look.width, "images widen the window like a video: \(content.bounds.width)")
let zoom = controller.imageViewsBySource[wide]!
check(controller.currentTab == wide, "first image selected")
check(zoom.fitting && zoom.magnification < 1, "a large image starts fitted: \(zoom.magnification)")
let shown = zoom.document.convert(zoom.document.bounds, to: zoom)
check(zoom.bounds.insetBy(dx: -1, dy: -1).contains(shown), "fitted image is all in view: \(shown) in \(zoom.bounds)")
check(zoom.frame.height > 200, "image fills the column: \(zoom.frame)")

check(!controller.videoInView, "video keys do not act on an image tab")
// Zoom with the keys, back to fit with ⌘0.
let fit = zoom.magnification
check(key(controller, 24, "=", [.command]) == nil && zoom.magnification > fit * 1.2 && !zoom.fitting, "⌘+ zooms in: \(zoom.magnification)")
check(key(controller, 27, "-", [.command]) == nil && key(controller, 27, "-", [.command]) == nil && zoom.magnification < fit, "⌘- zooms out: \(zoom.magnification)")
check(key(controller, 29, "0", [.command]) == nil && zoom.fitting && abs(zoom.magnification - fit) < 0.001, "⌘0 fits again")
// JIS: + is ⇧ and the ; key (key code 41).
check(key(controller, 41, "+", [.command, .shift]) == nil && zoom.magnification > fit * 1.2, "⌘+ on a JIS keyboard zooms in: \(zoom.magnification)")
zoom.fitToView()

// ← → move between the image tabs.
check(key(controller, 124, "→") == nil && controller.currentTab == tall, "→ goes to the next image")
let small = controller.imageViewsBySource[tall]!
content.layoutSubtreeIfNeeded(); pump(0.2)
check(small.magnification <= 1, "a small image is not blown up: \(small.magnification)")
check(key(controller, 123, "←") == nil && controller.currentTab == wide, "← goes back")

// Full screen: same keys, Esc ends it.
controller.openImageFullscreen(source: wide)
pump(0.3)
let session = controller.fullscreenImageSession
check(session != nil && session!.window.isVisible, "full screen opens")
let full = session!.view
check(full.frame.width >= (session!.window.screen?.frame.width ?? 1) - 1, "full screen covers the screen")
check(controller.handleImageFullscreenKey(NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: [], timestamp: 0, windowNumber: session!.window.windowNumber, context: nil, characters: "+", charactersIgnoringModifiers: "+", isARepeat: false, keyCode: 24)!, session: session!) && !full.fitting, "+ zooms in full screen")
check(controller.handleImageFullscreenKey(NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: [], timestamp: 0, windowNumber: session!.window.windowNumber, context: nil, characters: "→", charactersIgnoringModifiers: "→", isARepeat: false, keyCode: 124)!, session: session!), "→ in full screen")
check(session!.source == tall && controller.currentTab == tall && full.fitting, "→ shows the next image fitted and follows in the panel")
check(controller.handleImageFullscreenKey(NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: [], timestamp: 0, windowNumber: session!.window.windowNumber, context: nil, characters: "\u{1b}", charactersIgnoringModifiers: "\u{1b}", isARepeat: false, keyCode: 53)!, session: session!), "Esc")
pump(0.2)
check(controller.fullscreenImageSession == nil && !session!.window.isVisible, "Esc ends full screen")

// A local media path is linked only when its file is there.
let gone = root + "/無くなった.png"
let missingMedia = DialogController(spec: spec(["body": "参照 \(gone) を確認", "media_sources": [gone]]), specPath: root + "/gone.json")
missingMedia.build()
check(waitFor(5) { missingMedia.pendingFileLinks == 0 }, "missing media looked up")
check(!links(missingMedia.panel.contentView!).contains(gone), "a missing local media path is not a link")
missingMedia.close()
// The default app is found for a PNG copy (the extension the copies keep).
check(NSWorkspace.shared.urlForApplication(toOpen: URL(fileURLWithPath: wide)) != nil, "a .png opens with a default app")

// Local file paths in the text are links that open with the default app
// (looked up off the main thread, so wait for them).
check(waitFor(5) { controller.pendingFileLinks == 0 }, "file links resolved")
let found2 = links(content)
check(found2.contains(memo) && found2.contains(wide) && !found2.contains(missing), "body file links: \(found2)")
let label = content.subviewsDeep.compactMap { $0 as? RichTextLabel }.first { $0.string.contains(memo) }!
check(controller.textView(label, clickedOnLink: memo, at: 0), "file link click handled")
check(opened.last == URL(fileURLWithPath: memo), "file link opens with the default app: \(opened)")

if let shot {
  controller.selectTab(wide); content.layoutSubtreeIfNeeded(); pump(0.5)
  // Drawn from the views, so no screen recording permission is needed; the
  // window's own background is not part of the views, so it is filled in.
  // The window server's copy needs the screen recording permission, which a
  // test over SSH does not have, so the frame view's layers are rendered.
  let frameView = content.superview ?? content
  frameView.wantsLayer = true
  frameView.layoutSubtreeIfNeeded(); frameView.displayIfNeeded(); pump(0.3)
  let size = frameView.bounds.size
  let out = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: Int(size.width), pixelsHigh: Int(size.height), bitsPerSample: 8, samplesPerPixel: 4,
    hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
  NSGraphicsContext.saveGraphicsState()
  let context = NSGraphicsContext(bitmapImageRep: out)!
  NSGraphicsContext.current = context
  NSColor(calibratedWhite: 0.16, alpha: 1).setFill()
  NSRect(origin: .zero, size: size).fill()
  frameView.layer!.render(in: context.cgContext)
  NSGraphicsContext.restoreGraphicsState()
  try! out.representation(using: .png, properties: [:])!.write(to: URL(fileURLWithPath: shot))
}
controller.close()

// Links alone: no tab, the link cards are listed as before.
let linksOnly = DialogController(spec: spec(["body": "参考 https://example.com/a", "media_sources": ["https://example.com/a"]]), specPath: root + "/links.json")
linksOnly.build()
linksOnly.respond(["status": "rich_card", "title": "参考", "url": "https://example.com/a", "site": "example.com", "source": "https://example.com/a"])
pump(0.2)
check(linksOnly.tabKeys.isEmpty && linksOnly.tabBar.isHidden, "links alone make no tab")
check(linksOnly.mediaCards["https://example.com/a"]?.isHidden == false, "link card listed")
check(linksOnly.panel.contentView!.bounds.width == Look.width, "links alone keep the usual window")
linksOnly.close()

// A saved machine: its paths are not this Mac's files, so no file links,
// and "open" waits for the copy brought here.
let remotePath = "/Users/someone/remote/写真.png"
let remote = DialogController(spec: spec(["body": "メモ \(memo)\n画像: \(remotePath)\n手元にもある \(tall)", "machine": "mini", "media_sources": [remotePath, tall]]), specPath: root + "/remote.json")
var remoteOpened: [URL] = []
remote.openLink = { remoteOpened.append($0); return true }
remote.build()
pump(0.5)
let remoteLinks = links(remote.panel.contentView!)
check(!remoteLinks.contains(memo) && !remoteLinks.contains(remotePath) && !remoteLinks.contains(tall), "a saved machine's paths stay plain: \(remoteLinks)")
check(remote.openButtons[tall]?.isEnabled == false && remote.openButtons[tall]?.source == nil, "open waits for the copy")
remote.respond(["status": "rich_image", "source": tall, "path": wide])
check(remote.openButtons[tall]?.source == URL(fileURLWithPath: wide), "open uses the copy on this Mac: \(String(describing: remote.openButtons[tall]?.source))")
remote.close()

// An image tab counts as seen only once its image is on screen.
let seen = DialogController(spec: spec(["body": "画像: \(wide)\n画像: \(tall)", "media_sources": [wide, tall]]), specPath: root + "/seen.json")
seen.build()
seen.selectTab(tall)
check(!seen.tabSeen.contains(tall), "a loading image is not seen yet")
seen.respond(["status": "rich_image", "source": tall, "path": tall])
check(waitFor(5) { seen.tabSeen.contains(tall) }, "seen once it is shown")
check(!seen.tabSeen.contains(wide), "the other image is still unseen")
seen.close()

// An image that cannot be shown leaves the tabs.
let broken = root + "/壊れた.png"
try! Data("not a png".utf8).write(to: URL(fileURLWithPath: broken))
let failing = DialogController(spec: spec(["body": "画像: \(broken)\n画像: \(tall)", "media_sources": [broken, tall]]), specPath: root + "/broken.json")
failing.build()
failing.respond(["status": "rich_image", "source": broken, "path": broken])
failing.respond(["status": "rich_image", "source": tall, "path": tall])
check(waitFor(5) { failing.tabKeys == [tall] }, "broken image leaves the tabs: \(failing.tabKeys)")
failing.close()
print("IMAGE_TABS_PASS")

extension NSView {
  var subviewsDeep: [NSView] { subviews + subviews.flatMap(\.subviewsDeep) }
}
