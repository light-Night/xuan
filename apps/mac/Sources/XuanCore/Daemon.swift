import Foundation

package struct Status: Decodable {
    package let url: String
    package let origin: String?
    package let remote: Bool
}

package struct Invitation: Decodable {
    package let code: String
    package let expiresAt: Date
}

package struct Pending: Identifiable, Decodable {
    package let id, name, phrase: String
    package let expiresAt: Date
}

package struct Device: Identifiable, Decodable {
    package let id, name: String
    package let permissions: [String]
    package let expiresAt: Date
}

private struct Requests: Decodable { let pending: [Pending]? }
package struct FolderRequest: Decodable {
    package enum Action: String, Decodable { case add, read, write, revoke }
    package let id, device: String
    package let remote: Bool
    package let action: Action
    package let target: Root?
    package let expiresAt: Date
}
private struct FolderQueue: Decodable { let pending: FolderRequest? }
private struct FolderDecision: Encodable {
    let id: String
    let allow: Bool
    let path: String?
}
private struct Grants: Decodable { let devices: [Device]? }
private struct Decision: Encodable {
    let id: String
    let allow: Bool
    let permissions: [String]
}

/// Calls the bundled xuand directly. Only its admin subcommand talks to admin.sock.
package struct Daemon {
    package static let web = URL(string: "http://127.0.0.1:8787")!
    package let binary: URL
    package let directory: URL

    package init(binary: URL, directory: URL) {
        self.binary = binary
        self.directory = directory
    }

    private func process(_ arguments: [String]) -> Process {
        let command = Process()
        command.executableURL = binary
        command.arguments = ["-data", directory.path] + arguments
        // Never forward the host's full environment to xuand or its tools.
        command.environment = [
            "HOME": FileManager.default.homeDirectoryForCurrentUser.path,
            "PATH": "/usr/bin:/bin:/usr/sbin:/sbin",
            "TMPDIR": FileManager.default.temporaryDirectory.path,
        ]
        command.standardInput = FileHandle.nullDevice
        command.standardOutput = FileHandle.nullDevice
        command.standardError = FileHandle.nullDevice
        return command
    }

    package func service(_ tls: Listener) throws -> Process {
        try FileManager.default.createDirectory(
            at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700]
        )
        return try process(["-listen", "127.0.0.1:8787"] + tls.arguments())
    }

    private func admin(_ method: String, _ path: String, _ body: Data? = nil) async throws -> Data {
        try await Task.detached {
            let command = process(["admin", method, "/admin/" + path])
            let input = Pipe()
            let output = Pipe()
            if body != nil { command.standardInput = input }
            command.standardOutput = output
            try command.run()
            if let body {
                let writer = input.fileHandleForWriting
                defer { try? writer.close() }
                try writer.write(contentsOf: body)
            }
            let result = try output.fileHandleForReading.readToEnd() ?? Data()
            command.waitUntilExit()
            guard command.terminationStatus == 0 else {
                throw HostError("本机服务未响应或拒绝了操作（\(path)）。请刷新并检查设置。")
            }
            return result
        }.value
    }

    static func decode<T: Decodable>(_ type: T.Type, _ data: Data) throws -> T {
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .custom { decoder in
            let value = try decoder.singleValueContainer().decode(String.self)
            let formatter = ISO8601DateFormatter()
            formatter.formatOptions.insert(.withFractionalSeconds)
            if let date = formatter.date(from: value) { return date }
            formatter.formatOptions.remove(.withFractionalSeconds)
            guard let date = formatter.date(from: value) else { throw HostError("时间格式错误") }
            return date
        }
        return try decoder.decode(type, from: data)
    }

    package func status() async throws -> Status {
        try await Self.decode(Status.self, admin("GET", "status"))
    }

    package func configuration() async throws -> Configuration {
        try await Self.decode(Configuration.self, admin("GET", "config"))
    }

    package func save(_ config: Configuration, replacing original: Configuration) async throws {
        try config.validate()
        guard try await configuration() == original else {
            throw HostError("设置已在其他地方更改，请放弃未保存的更改，刷新后重试。")
        }
        _ = try await admin("PUT", "config", JSONEncoder().encode(config))
    }

    package func reindex() async throws {
        _ = try await admin("POST", "reindex", Data("{}".utf8))
    }

    package func invite() async throws -> Invitation {
        try await Self.decode(Invitation.self, admin("POST", "invites", Data("{}".utf8)))
    }

    package func pending() async throws -> [Pending] {
        try await Self.decode(Requests.self, admin("GET", "pending")).pending ?? []
    }

    package func folderRequest(wait: Bool) async throws -> FolderRequest? {
        let path = wait ? "folder-request?wait=1" : "folder-request"
        return try await Self.decode(FolderQueue.self, admin("GET", path)).pending
    }

    package func confirmFolder(_ request: FolderRequest, allow: Bool, directory: URL? = nil) async throws {
        let decision = FolderDecision(id: request.id, allow: allow,
                                      path: directory.map { Root(directory: $0).path })
        _ = try await admin("POST", "folder-request", JSONEncoder().encode(decision))
    }

    package func devices() async throws -> [Device] {
        try await Self.decode(Grants.self, admin("GET", "devices")).devices ?? []
    }

    package func confirm(_ request: Pending, allow: Bool, permissions: Set<String>) async throws {
        let decision = Decision(id: request.id, allow: allow,
                                permissions: allow ? permissions.union(["chat"]).sorted() : [])
        _ = try await admin("POST", "confirm", JSONEncoder().encode(decision))
    }

    package func revoke(_ device: Device) async throws {
        _ = try await admin("POST", "revoke", JSONEncoder().encode(["id": device.id]))
    }

    package func remote(_ enabled: Bool) async throws {
        _ = try await admin("POST", "remote", JSONEncoder().encode(["enabled": enabled]))
    }
}
