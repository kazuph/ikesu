import Darwin
import XCTest
@testable import IkesuClientUI

/// The app sends a person's choice over its own connection: the server takes
/// a command approval only from the signed app itself.
final class DecisionAnswerTests: XCTestCase {
    private var root = ""
    private var oldState: String?

    override func setUpWithError() throws {
        root = "/tmp/ikesu-answer-\(UUID().uuidString.prefix(8))"
        try FileManager.default.createDirectory(atPath: root + "/t", withIntermediateDirectories: true)
        oldState = getenv("IKESU_STATE_DIR").map { String(cString: $0) }
        setenv("IKESU_STATE_DIR", root, 1)
    }

    override func tearDown() {
        if let oldState { setenv("IKESU_STATE_DIR", oldState, 1) } else { unsetenv("IKESU_STATE_DIR") }
        try? FileManager.default.removeItem(atPath: root)
    }

    /// A stand-in server for one connection that gives `replies` in turn.
    /// Returns the requests it got, after `body` calls its completion.
    private func serve(_ replies: [String], _ body: (@escaping (Bool, String) -> Void) -> Void) throws -> (requests: [[String: Any]], ok: Bool, message: String) {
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
        var lines: [Data] = []
        let served = expectation(description: "served"), answered = expectation(description: "answered")
        DispatchQueue.global().async {
            let client = accept(server, nil, nil)
            var buffer = [UInt8](repeating: 0, count: 4096)
            for reply in replies {
                var line = Data()
                while !line.contains(0x0A) {
                    let n = recv(client, &buffer, buffer.count, 0)
                    if n <= 0 { break }
                    line.append(contentsOf: buffer[0..<n])
                }
                lines.append(line)
                if !reply.isEmpty { _ = Array((reply + "\n").utf8).withUnsafeBytes { send(client, $0.baseAddress!, $0.count, 0) } }
            }
            close(client)
            served.fulfill()
        }
        var outcome = (false, "")
        body { ok, message in
            outcome = (ok, message)
            answered.fulfill()
        }
        wait(for: [served, answered], timeout: 10)
        let requests = try lines.map { try XCTUnwrap(JSONSerialization.jsonObject(with: $0) as? [String: Any]) }
        return (requests, outcome.0, outcome.1)
    }

    private static let hello = #"{"id":"x","result":{"type":"guard_approver","proof":"P1"}}"#

    func testApprovalCarriesTheProofOnOneConnection() throws {
        // A CLI that does not exist: nothing may go through it.
        let bridge = IkesuBridge(explicitBin: "/nonexistent/ikesu", sessionName: "t")
        let sent = try serve([Self.hello, #"{"id":"x","result":{"type":"decision"}}"#]) {
            bridge.answerDecision(decisionID: "dec-1", machineID: "local", optionIDs: ["approve"], text: "はい \"ok\"\n", completion: $0)
        }
        XCTAssertTrue(sent.ok)
        XCTAssertEqual(sent.requests.map { $0["method"] as? String }, ["guard.approver", "decision.answer"])
        XCTAssertEqual((sent.requests[0]["params"] as? [String: Any])?["op"] as? String, "hello")
        XCTAssertNil(sent.requests[0]["proof"])
        XCTAssertEqual(sent.requests[1]["proof"] as? String, "P1")
        let params = try XCTUnwrap(sent.requests[1]["params"] as? [String: Any])
        XCTAssertEqual(params["decision_id"] as? String, "dec-1")
        XCTAssertEqual(params["option_id"] as? String, "approve")
        XCTAssertNil(params["option_ids"])
        XCTAssertEqual(params["text"] as? String, "はい \"ok\"\n")
        XCTAssertEqual(params["responder"] as? String, "mac-client")
    }

    // An older server knows no hello; it still takes a rejection or a choice.
    func testOlderServerSeveralOptionsAndARefusal() throws {
        let bridge = IkesuBridge(explicitBin: "/nonexistent/ikesu", sessionName: "t")
        let sent = try serve([#"{"id":"x","error":{"code":"invalid_request","message":"unknown"}}"#, #"{"id":"x","error":{"code":"permission_denied","message":"no"}}"#]) {
            bridge.answerDecision(decisionID: "dec-1", machineID: nil, optionIDs: ["a", "b"], text: "  ", completion: $0)
        }
        XCTAssertFalse(sent.ok)
        XCTAssertEqual(sent.message, "no")
        XCTAssertNil(sent.requests[1]["proof"])
        let params = try XCTUnwrap(sent.requests[1]["params"] as? [String: Any])
        XCTAssertEqual(params["option_ids"] as? [String], ["a", "b"])
        XCTAssertNil(params["text"])
    }

    func testNoReplyIsAFailure() throws {
        let bridge = IkesuBridge(explicitBin: "/nonexistent/ikesu", sessionName: "t")
        let sent = try serve([Self.hello, ""]) {
            bridge.answerDecision(decisionID: "dec-1", machineID: "local", optionIDs: ["approve"], text: nil, completion: $0)
        }
        XCTAssertFalse(sent.ok)
        XCTAssertFalse(sent.message.isEmpty)
        // No reply to the hello: the answer is not sent on that connection.
        try? FileManager.default.removeItem(atPath: root + "/t/ikesu.sock")
        let silent = try serve([""]) {
            bridge.answerDecision(decisionID: "dec-1", machineID: "local", optionIDs: ["approve"], text: nil, completion: $0)
        }
        XCTAssertFalse(silent.ok)
        XCTAssertEqual(silent.requests.map { $0["method"] as? String }, ["guard.approver"])
    }

    // Another machine: the app gets a ticket for this answer and hands it to
    // the CLI in the environment.
    func testAnotherMachineGetsATicket() throws {
        let cli = root + "/ikesu"
        try Data("#!/bin/sh\necho \"$IKESU_APPROVAL_TICKET $*\"\n".utf8).write(to: URL(fileURLWithPath: cli))
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: cli)
        let bridge = IkesuBridge(explicitBin: cli, sessionName: "t")
        let sent = try serve([Self.hello, #"{"id":"x","result":{"type":"guard_approver","ticket":"T1"}}"#]) {
            bridge.answerDecision(decisionID: "dec-1", machineID: "mini", optionIDs: ["approve"], text: "だめ", completion: $0)
        }
        XCTAssertTrue(sent.ok)
        XCTAssertTrue(sent.message.hasPrefix("T1 --session t decision answer dec-1 approve --machine mini --text "), sent.message)
        XCTAssertEqual(sent.requests[1]["proof"] as? String, "P1")
        XCTAssertEqual(sent.requests[1]["params"] as? [String: String], ["op": "ticket", "decision": "dec-1", "option": "approve", "text": "だめ"])
    }
}
