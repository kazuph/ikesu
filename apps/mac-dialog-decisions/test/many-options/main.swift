import AppKit
import Foundation

// Many options must not stretch the window below the screen: past four they
// wrap into rows of four, and the option area scrolls once it reaches its cap.
let app = NSApplication.shared
app.setActivationPolicy(.accessory)
app.finishLaunching()
let root = CommandLine.arguments[1]
let screen = NSScreen.main!.visibleFrame
var failures: [String] = []
var lines: [String] = []

for multi in [false, true] {
  for count in [5, 8, 12, 40] {
    let options = (0..<count).map { ["id": "c\($0)", "label": "選択肢 \($0 + 1)", "description": "説明が長くても全文を表示し、カードの外にはみ出さずに読めることを確認します。これは \($0 + 1) 番目の回答です。"] }
    let input: [String: Any] = ["window_title": "回答が多い試験", "title": "回答が多い場合", "body": "本文", "location": "試験", "options": options, "allow_text": true, "multi_select": multi]
    let spec = try JSONDecoder().decode(DialogSpec.self, from: JSONSerialization.data(withJSONObject: input))
    let controller = DialogController(spec: spec, specPath: root + "/spec.json")
    controller.build()
    let panel = controller.panel!
    panel.animationBehavior = .none
    panel.orderBack(nil)
    let content = panel.contentView!
    content.layoutSubtreeIfNeeded()
    let name = "count=\(count) multi=\(multi)"
    guard let scroll = controller.choiceScroll else {
      failures.append("\(name): options did not wrap into a scroll area")
      controller.close()
      continue
    }
    if !screen.contains(panel.frame) { failures.append("\(name): window \(panel.frame) leaves screen \(screen)") }
    if panel.minSize.height > screen.height { failures.append("\(name): minimum height \(panel.minSize.height) exceeds screen") }
    let submit = panel.convertToScreen(controller.submitButton.convert(controller.submitButton.bounds, to: nil))
    if !screen.contains(submit) { failures.append("\(name): submit button off screen") }
    let frames = controller.cards.map { $0.convert($0.bounds, to: scroll.documentView!) }
    let rows = Dictionary(grouping: frames, by: { Int($0.minY.rounded()) })
    if rows.values.contains(where: { $0.count > ChoiceLook.perRow }) { failures.append("\(name): a row holds more than \(ChoiceLook.perRow) cards") }
    if rows.count != (count + ChoiceLook.perRow - 1) / ChoiceLook.perRow { failures.append("\(name): \(rows.count) rows") }
    let widths = Set(frames.map { Int($0.width.rounded()) })
    if widths.count != 1 { failures.append("\(name): unequal card widths \(widths)") }
    let heights = Set(frames.map { Int($0.height.rounded()) })
    if heights.count != 1 { failures.append("\(name): unequal card heights \(heights)") }
    let docHeight = scroll.documentView!.frame.height
    let capped = scroll.frame.height + 0.5 < docHeight
    // The question stays readable above the options.
    let body = controller.bodyScroll!.frame.height
    if body < ChoiceLook.minBody - 1 && capped { failures.append("\(name): body region \(body) under \(ChoiceLook.minBody)") }
    // ⌘N or a click on a card scrolled away brings it into view.
    let last = controller.cards[count - 1]
    controller.cardClicked(last)
    content.layoutSubtreeIfNeeded()
    let visible = scroll.contentView.bounds
    let lastRect = last.convert(last.bounds, to: scroll.contentView)
    if !visible.insetBy(dx: -0.5, dy: -0.5).contains(lastRect) { failures.append("\(name): selected last card not scrolled into view") }
    if controller.checkedIds() != ["c\(count - 1)"] { failures.append("\(name): last selection failed") }
    lines.append("\(name) window=\(panel.frame) cards=\(frames.first!.size) rows=\(rows.count) area=\(scroll.frame.height)/\(docHeight) capped=\(capped)")
    if ProcessInfo.processInfo.environment["IKESU_MANY_OPTIONS_CAPTURE"] == "1" {
      panel.display()
      let process = Process()
      process.executableURL = URL(fileURLWithPath: "/usr/sbin/screencapture")
      process.arguments = ["-x", "-o", "-l", String(panel.windowNumber), root + "/many-\(count)-\(multi ? "multi" : "single").png"]
      try process.run(); process.waitUntilExit()
    }
    controller.close()
  }
}
for line in lines { print(line) }
for failure in failures { print("FAIL \(failure)") }
if !failures.isEmpty { exit(1) }
print("MANY_OPTIONS_PASS cases=\(lines.count)")
