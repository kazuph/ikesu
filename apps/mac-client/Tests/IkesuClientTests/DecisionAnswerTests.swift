import Darwin
import XCTest
@testable import IkesuClientUI

/// The app answers this Mac's decisions over its own connection: the server
/// takes a command approval only from the signed app itself.
final class DecisionAnswerTests: XCTestCase {
    /// One request to a stand-in server, and what the app made of the reply.
    private func answer(options: [String], text: String?, reply: String) throws -> (request: [String: Any], ok: Bool, message: String) {
        let root = "/tmp/ikesu-answer-\(UUID().uuidString.prefix(8))"
        try FileManager.default.createDirectory(atPath: root + "/t", withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(atPath: root) }
        let old = getenv("IKESU_STATE_DIR").map { String(cString: $0) }
        setenv("IKESU_STATE_DIR", root, 1)
        defer { if let old { setenv("IKESU_STATE_DIR", old, 1) } else { unsetenv("IKESU_STATE_DIR") } }

        let server = socket(AF_UNIX, SOCK_STREAM, 0)
        defer { close(server) }
        var address = sockaddr_un()
        address.sun_family = sa_family_t(AF_UNIX)
        withUnsafeMutableBytes(of: &address.sun_path) { $0.copyBytes(from: Array((root + "/t/ikesu.sock").utf8)) }
        let bound = withUnsafePointer(to: &address) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { Darwin.bind(server, $0, socklen_t(MemoryLayout<sockaddr_un>.size)) }
        }
        XCTAssertEqual(bound, 0)
        XCTAssertEqual(listen(server, 1), 0)
        var request = Data()
        let served = expectation(description: "served"), answered = expectation(description: "answered")
        DispatchQueue.global().async {
            let client = accept(server, nil, nil)
            var buffer = [UInt8](repeating: 0, count: 4096)
            while !request.contains(0x0A) {
                let n = recv(client, &buffer, buffer.count, 0)
                if n <= 0 { break }
                request.append(contentsOf: buffer[0..<n])
            }
            _ = Array((reply + "\n").utf8).withUnsafeBytes { send(client, $0.baseAddress!, $0.count, 0) }
            close(client)
            served.fulfill()
        }
        // A CLI that does not exist: nothing may go through it.
        let bridge = IkesuBridge(explicitBin: "/nonexistent/ikesu", sessionName: "t")
        var outcome = (false, "")
        bridge.answerDecision(decisionID: "dec-1", machineID: "local", optionIDs: options, text: text) { ok, message in
            outcome = (ok, message)
            answered.fulfill()
        }
        wait(for: [served, answered], timeout: 5)
        return (try XCTUnwrap(JSONSerialization.jsonObject(with: request) as? [String: Any]), outcome.0, outcome.1)
    }

    func testApprovalGoesOverTheAppsOwnConnection() throws {
        let sent = try answer(options: ["approve"], text: "はい \"ok\"\n", reply: #"{"id":"x","result":{"type":"decision"}}"#)
        XCTAssertTrue(sent.ok)
        XCTAssertEqual(sent.request["method"] as? String, "decision.answer")
        let params = try XCTUnwrap(sent.request["params"] as? [String: Any])
        XCTAssertEqual(params["decision_id"] as? String, "dec-1")
        XCTAssertEqual(params["option_id"] as? String, "approve")
        XCTAssertNil(params["option_ids"])
        XCTAssertEqual(params["text"] as? String, "はい \"ok\"\n")
        XCTAssertEqual(params["responder"] as? String, "mac-client")
    }

    func testSeveralOptionsAndARefusal() throws {
        let sent = try answer(options: ["a", "b"], text: "  ", reply: #"{"id":"x","error":{"code":"permission_denied","message":"no"}}"#)
        XCTAssertFalse(sent.ok)
        XCTAssertEqual(sent.message, "no")
        let params = try XCTUnwrap(sent.request["params"] as? [String: Any])
        XCTAssertEqual(params["option_ids"] as? [String], ["a", "b"])
        XCTAssertNil(params["text"])
    }

    func testTicketReply() {
        XCTAssertEqual(IkesuBridge.ticket(in: Data(#"{"result":{"type":"guard_approver","ticket":"T1"}}"#.utf8)), "T1")
        XCTAssertNil(IkesuBridge.ticket(in: Data(#"{"error":{"code":"invalid_request"}}"#.utf8)))
        XCTAssertFalse(IkesuBridge.answerResult(nil).ok)
    }
}
