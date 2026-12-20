import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif
import XCTest
@testable import XuanCore

final class DaemonTests: XCTestCase {
    func testLocalAdminRoundTrip() async throws {
        guard let path = ProcessInfo.processInfo.environment["XUAN_TEST_DAEMON"] else {
            throw XCTSkip("Set XUAN_TEST_DAEMON to a local xuand binary for the integration test.")
        }
        let temp = URL(fileURLWithPath: NSTemporaryDirectory())
            .appendingPathComponent("xuan-" + UUID().uuidString.prefix(8))
        defer { try? FileManager.default.removeItem(at: temp) }
        let daemon = Daemon(binary: URL(fileURLWithPath: path), directory: temp.appendingPathComponent("state"))
        let service = try daemon.service(Listener())
        service.arguments = ["-data", daemon.directory.path, "-listen", "127.0.0.1:0"]
        try service.run()
        defer {
            if service.isRunning { service.terminate() }
            service.waitUntilExit()
        }

        var reply: Status?
        for _ in 0..<50 where reply == nil && service.isRunning {
            reply = try? await daemon.status()
            if reply == nil { try await Task.sleep(nanoseconds: 100_000_000) }
        }
        let status = try XCTUnwrap(reply)
        XCTAssertFalse(status.remote)
        let initial = try await daemon.configuration()
        var draft = initial
        let dir = temp.appendingPathComponent("documents")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        draft.roots = [Root(directory: dir)]
        var command = Command()
        command.name = "system"
        command.path = "/usr/bin/uname"
        command.args = ["-a"]
        draft.commands = [command]
        var server = Server()
        server.name = "sample"
        server.url = "https://example.org/mcp"
        server.tools = ["lookup"]
        draft.mcp = [server]
        try await daemon.save(draft, replacing: initial)
        let saved = try await daemon.configuration()
        XCTAssertEqual(saved, draft)
        do {
            try await daemon.save(initial, replacing: initial)
            XCTFail("Unexpectedly replaced a newer configuration")
        } catch is HostError {}
        try await daemon.reindex()
        try await daemon.save(initial, replacing: saved)

        guard status.url.hasPrefix("http://127.0.0.1:") else { return XCTFail("Expected loopback") }
        let session = URLSession(configuration: .ephemeral)
        defer { session.invalidateAndCancel() }
        func pair(_ action: String, _ body: [String: String]) async throws -> [String: String] {
            var request = URLRequest(url: URL(string: status.url + "/api/pair/" + action)!)
            request.httpMethod = "POST"
            request.setValue(status.url, forHTTPHeaderField: "Origin")
            request.setValue("application/json", forHTTPHeaderField: "Content-Type")
            request.httpBody = try JSONEncoder().encode(body)
            let (data, response) = try await session.data(for: request)
            XCTAssertEqual((response as? HTTPURLResponse)?.statusCode, 200)
            return try JSONDecoder().decode([String: String].self, from: data)
        }
        for allow in [false, true] {
            let invitation = try await daemon.invite()
            let start = try await pair("start", ["code": invitation.code, "name": "Swift test"])
            let pending = try await daemon.pending()
            let request = try XCTUnwrap(pending.first)
            XCTAssertEqual(request.phrase, start["phrase"])
            try await daemon.confirm(request, allow: allow, permissions: ["read"])
            let poll = try await pair("poll", ["id": request.id])
            XCTAssertEqual(poll["status"], allow ? "approved" : "denied")
        }
        let devices = try await daemon.devices()
        let device = try XCTUnwrap(devices.first)
        XCTAssertEqual(device.permissions, ["chat", "read"])
        struct Session: Decodable { let csrf: String }
        let (data, _) = try await session.data(from: URL(string: status.url + "/api/session")!)
        let csrf = try JSONDecoder().decode(Session.self, from: data).csrf
        var add = URLRequest(url: URL(string: status.url + "/api/folder-requests")!)
        add.httpMethod = "POST"
        add.setValue(status.url, forHTTPHeaderField: "Origin")
        add.setValue(csrf, forHTTPHeaderField: "X-CSRF-Token")
        add.setValue("application/json", forHTTPHeaderField: "Content-Type")
        add.httpBody = Data(#"{"action":"add"}"#.utf8)
        let (_, response) = try await session.data(for: add)
        XCTAssertEqual((response as? HTTPURLResponse)?.statusCode, 200)
        let pending = try await daemon.folderRequest(wait: false)
        let folder = try XCTUnwrap(pending)
        XCTAssertEqual(folder.action, .add)
        XCTAssertFalse(folder.remote)
        XCTAssertEqual(folder.device, device.name)
        try await daemon.confirmFolder(folder, allow: true, directory: dir)
        let updated = try await daemon.configuration()
        XCTAssertEqual(updated.roots.first?.path, draft.roots.first?.path)
        XCTAssertEqual(updated.roots.first?.writable, false)
        try await daemon.revoke(device)
        let remaining = try await daemon.devices()
        XCTAssertTrue(remaining.isEmpty)
        try await daemon.remote(false)
        service.terminate()
        service.waitUntilExit()
        XCTAssertEqual(service.terminationStatus, 0)
    }
}
