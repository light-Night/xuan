import Foundation
import XCTest
@testable import XuanCore

final class CoreTests: XCTestCase {
    func testKeychainContract() throws {
        XCTAssertEqual(Credential.service, "app.xuan.providers")
        XCTAssertEqual(try Credential.account(for: "https://EXAMPLE.com:443/API/v1///"),
                       "https://EXAMPLE.com:443/API/v1")
        for url in ["http://example.com", "https://a@b.com", "https://example.com?x", "https://a/#key"] {
            XCTAssertThrowsError(try Credential.account(for: url))
        }
        XCTAssertEqual(try Credential.data(for: "example-test_key"), Data("example-test_key".utf8))
        for value in ["", "Bearer example", "example\n", "exam ple"] {
            XCTAssertThrowsError(try Credential.data(for: value))
        }
    }

    func testLocalOnlyByDefault() throws {
        let dir = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
        let daemon = Daemon(binary: dir.appendingPathComponent("xuand"), directory: dir)
        let command = try daemon.service(Listener())
        XCTAssertEqual(command.arguments, ["-data", dir.path, "-listen", "127.0.0.1:8787"])
        XCTAssertEqual(Set(command.environment!.keys), ["HOME", "PATH", "TMPDIR"])
        var tls = Listener()
        tls.origin = "https://example.com"
        XCTAssertThrowsError(try tls.arguments())
        tls.keyPath = "/path to/key.pem"
        tls.certificate = "/full.pem"
        XCTAssertEqual(try tls.arguments(), ["-tls-listen", "127.0.0.1:8443", "-origin", tls.origin,
                                             "-cert", tls.certificate, "-key", tls.keyPath])
        tls.origin += "/path"
        XCTAssertThrowsError(try tls.arguments())
    }

    func testConfigurationRoundTrip() throws {
        let data = Data("""
            {"models":[{"id":"local","name":"本地","provider":"ollama","model":"qwen3.5:9b-mlx",
            "url":"http://127.0.0.1:11434","capabilities":{"streaming":true,"tools":false,
            "contextTokens":512,"cancellation":true}}],"roots":null,
            "commands":[{"name":"sample","path":"/usr/bin/example","args":["{text}"]}],
            "mcp":[{"name":"sample","url":"https://example.org","tools":["lookup"]}],"searchURL":""}
            """.utf8)
        var config = try Daemon.decode(Configuration.self, data)
        XCTAssertTrue(config.roots.isEmpty)
        config.roots.append(Root(directory: URL(fileURLWithPath: "/tmp")))
        XCTAssertFalse(config.roots[0].writable)
        let encoded = try JSONEncoder().encode(config)
        XCTAssertEqual(try Daemon.decode(Configuration.self, encoded), config)
        XCTAssertEqual(config.models.first?.capabilities?.contextTokens, 512)
        XCTAssertEqual(config.commands.first?.args, ["{text}"])
        XCTAssertEqual(config.mcp.first?.tools, ["lookup"])
        XCTAssertNoThrow(try config.validate())
        config.searchURL = "https://example.org/search?q=term"
        XCTAssertThrowsError(try config.validate())
        config.searchURL = ""
        config.mcp[0].url = "https://user@example.org"
        XCTAssertThrowsError(try config.validate())
    }

    func testPairingCodeCopyWritesOnlyTheCodeAndReportsFailure() {
        let now = Date()
        let invitation = Invitation(code: "AB23CDEFGH", expiresAt: now.addingTimeInterval(1))
        var writes = [String]()
        let result = invitation.copyCode(ifCurrent: invitation, now: now) {
            writes.append($0)
            return true
        }
        XCTAssertEqual(writes, [invitation.code])
        XCTAssertEqual(result, .copied)
        XCTAssertEqual(invitation.copyCode(ifCurrent: invitation, now: now) { _ in false }, .failed)
    }

    func testPairingCodeCopySkipsExpiredConsumedOrReplacedInvitations() {
        let expiry = Date()
        let old = Invitation(code: "AB23CDEFGH", expiresAt: expiry)
        let replacement = Invitation(code: "XY45ZABCDE", expiresAt: expiry.addingTimeInterval(10))
        let beforeExpiry = expiry.addingTimeInterval(-1)
        func unexpectedWrite(_: String) -> Bool {
            XCTFail("A stale copy must not touch the clipboard")
            return false
        }
        XCTAssertEqual(old.copyCode(ifCurrent: old, now: expiry, write: unexpectedWrite), .unavailable)
        XCTAssertEqual(old.copyCode(ifCurrent: nil, now: beforeExpiry, write: unexpectedWrite), .unavailable)
        XCTAssertEqual(old.copyCode(ifCurrent: replacement, now: beforeExpiry, write: unexpectedWrite), .unavailable)
    }

    func testGoTimestamps() throws {
        for date in ["2026-03-01T00:00:00Z", "2026-03-01T00:00:00.123456789Z"] {
            let data = Data("{\"code\":\"example\",\"expiresAt\":\"\(date)\"}".utf8)
            XCTAssertEqual(try Daemon.decode(Invitation.self, data).code, "example")
        }
    }
}
