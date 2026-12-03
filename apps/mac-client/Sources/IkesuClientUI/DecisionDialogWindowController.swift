import AppKit
import Foundation
import IkesuClientCore

/// Presents pending decisions using the exact same canonical AppKit `DialogController`
/// implementation as `apps/mac-dialog-decisions/dialog.swift`.
final class DecisionDialogWindowController {
    var onSubmitAnswer: ((_ decisionID: String, _ optionIDs: [String], _ text: String?) -> Void)?
    var onFetchSpec: ((_ decisionID: String, _ queueRemaining: Int, _ completion: @escaping (Data?) -> Void) -> Void)?
    var onOpenURL: ((String) -> Void)?

    private var state = DecisionDialogState()
    private var openControllers: [String: DialogController] = [:]
    private var loadingIDs: Set<String> = []
    private var draftsByDecisionID: [String: [String: Any]] = [:]
    private var cascadePoint = NSPoint.zero

    init(theme: IkesuTheme = IkesuThemeLoader.palette(named: "tokyo-night")) {
        _ = theme
    }

    var pendingCount: Int { state.count }

    func present(relativeTo parentWindow: NSWindow?) {
        _ = parentWindow
        let pending = state.decisions
        guard !pending.isEmpty else { return }

        // Bring any already-open panels to the front first.
        var broughtAny = false
        for decision in pending {
            if let existing = openControllers[decision.decisionID], !existing.closed {
                existing.respond(["status": "front"])
                broughtAny = true
            }
        }

        // Open canonical mac-dialog panels for any pending decisions not yet shown.
        let remaining = max(0, pending.count - 1)
        for decision in pending {
            let id = decision.decisionID
            if openControllers[id] != nil || loadingIDs.contains(id) {
                continue
            }
            openPanel(for: decision, queueRemaining: remaining)
            broughtAny = true
        }

        if broughtAny {
            NSApp.activate(ignoringOtherApps: true)
        }
    }

    func applyEvent(_ event: DecisionWatchEvent) {
        state.applyEvent(event)
        if event.event == "machine_down" {
            draftsByDecisionID.removeAll()
            loadingIDs.removeAll()
            for controller in Array(openControllers.values) {
                controller.close()
            }
            openControllers.removeAll()
            return
        }
        if let d = event.decision,
           event.event == "resolved" || event.event == "decision_resolved" || event.event == "cancelled" || event.event == "expired" || d.status != "pending" {
            let id = d.decisionID
            draftsByDecisionID.removeValue(forKey: id)
            loadingIDs.remove(id)
            if let controller = openControllers.removeValue(forKey: id) {
                controller.close()
            }
        }
        refreshOpenWindowCounts()
    }

    func setSubmissionResult(success: Bool, message: String, decisionID: String) {
        if success {
            state.removeDecision(id: decisionID)
            draftsByDecisionID.removeValue(forKey: decisionID)
            loadingIDs.remove(decisionID)
            if let controller = openControllers.removeValue(forKey: decisionID) {
                controller.close()
            }
            refreshOpenWindowCounts()
        } else {
            let text = message.isEmpty ? "回答の送信に失敗しました。" : message
            openControllers[decisionID]?.respond(["status": "error", "message": text])
        }
    }

    private func openPanel(for decision: DecisionPayload, queueRemaining: Int) {
        let id = decision.decisionID
        loadingIDs.insert(id)

        let finishWithSpecData: (Data?) -> Void = { [weak self] data in
            guard let self else { return }
            self.loadingIDs.remove(id)
            // Ensure decision is still pending and not already open.
            guard self.state.decisions.contains(where: { $0.decisionID == id }),
                  self.openControllers[id] == nil else {
                return
            }

            let mergedData = self.injectDraft(into: data, decisionID: id)
            let spec: DialogSpec
            if let mergedData, let decoded = try? JSONDecoder().decode(DialogSpec.self, from: mergedData) {
                spec = decoded
            } else if let fallbackData = self.fallbackSpecData(for: decision, queueRemaining: queueRemaining),
                      let decoded = try? JSONDecoder().decode(DialogSpec.self, from: fallbackData) {
                spec = decoded
            } else {
                return
            }

            let controller = DialogController(spec: spec, specPath: "/tmp/ikesu-client-\(id).json")
            controller.onEmit = { [weak self, weak controller] event in
                guard let self else { return }
                if let eventName = event["event"] as? String, eventName == "draft",
                   let draft = event["draft"] as? [String: Any] {
                    self.draftsByDecisionID[id] = draft
                    return
                }
                guard let result = event["result"] as? String else { return }
                if result == "answer" {
                    let optionIDs = event["option_ids"] as? [String] ?? []
                    var text = (event["text"] as? String ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
                    if let attachments = event["attachments"] as? [[String: Any]] {
                        let paths = attachments.compactMap { $0["path"] as? String }.filter { !$0.isEmpty }
                        if !paths.isEmpty {
                            let lines = paths.map { "添付画像: \($0)" }.joined(separator: "\n")
                            text = text.isEmpty ? lines : "\(text)\n\(lines)"
                        }
                    }
                    self.onSubmitAnswer?(id, optionIDs, text.isEmpty ? nil : text)
                } else if result == "later" {
                    controller?.close()
                }
            }
            controller.onClose = { [weak self] closedController in
                if self?.openControllers[id] === closedController {
                    self?.openControllers.removeValue(forKey: id)
                }
                self?.refreshOpenWindowCounts()
            }
            controller.build()
            controller.panel.isReleasedWhenClosed = false
            if self.openControllers.isEmpty {
                self.cascadePoint = NSPoint(x: controller.panel.frame.minX, y: controller.panel.frame.maxY)
            }
            self.cascadePoint = controller.panel.cascadeTopLeft(from: self.cascadePoint)
            self.openControllers[id] = controller
            controller.show()
            self.refreshOpenWindowCounts()
        }

        if let onFetchSpec {
            onFetchSpec(id, queueRemaining, finishWithSpecData)
        } else {
            finishWithSpecData(nil)
        }
    }

    private func refreshOpenWindowCounts() {
        let count = max(0, state.count - 1)
        for controller in openControllers.values where !controller.closed {
            controller.respond(["status": "windows", "queue_remaining": count])
        }
    }

    private func injectDraft(into data: Data?, decisionID: String) -> Data? {
        guard let data, let draft = draftsByDecisionID[decisionID],
              var obj = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any] else {
            return data
        }
        obj["draft"] = draft
        return try? JSONSerialization.data(withJSONObject: obj)
    }

    private func fallbackSpecData(for decision: DecisionPayload, queueRemaining: Int) -> Data? {
        let options: [[String: Any]] = decision.options.map { opt in
            var dict: [String: Any] = ["id": opt.id, "label": opt.label]
            if let desc = opt.description, !desc.isEmpty {
                dict["description"] = desc
            }
            return dict
        }
        let project = decision.origin?.workspaceLabel ?? ""
        let locationParts = [decision.origin?.workspaceLabel, decision.origin?.tabLabel, decision.origin?.paneID]
            .compactMap { $0 }
            .filter { !$0.isEmpty }
        var obj: [String: Any] = [
            "kind": decision.kind ?? "",
            "window_title": project.isEmpty ? "判断待ち" : "判断待ち — \(project)",
            "source": decision.origin?.agent.map { "🤖 \($0)" } ?? "",
            "location": locationParts.joined(separator: " › "),
            "title": decision.title,
            "body": decision.body ?? "",
            "options": options,
            "multi_select": decision.multiSelect,
            "allow_text": decision.allowText,
            "queue_remaining": queueRemaining,
            "later_label": "あとで"
        ]
        if let draft = draftsByDecisionID[decision.decisionID] {
            obj["draft"] = draft
        }
        return try? JSONSerialization.data(withJSONObject: obj)
    }
}
