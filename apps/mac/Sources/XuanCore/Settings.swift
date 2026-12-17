import Foundation

package struct HostError: LocalizedError {
    package let errorDescription: String?
    package init(_ description: String) { errorDescription = description }
}

package enum Provider: String, Codable, CaseIterable {
    case ollama, openai, anthropic, gemini

    package var name: String {
        switch self {
        case .ollama: return "Ollama"
        case .openai: return "OpenAI 兼容"
        case .anthropic: return "Claude"
        case .gemini: return "Gemini"
        }
    }

    package var defaultURL: String {
        switch self {
        case .ollama: return "http://127.0.0.1:11434"
        case .openai: return "https://api.openai.com/v1"
        case .anthropic: return "https://api.anthropic.com/v1"
        case .gemini: return "https://generativelanguage.googleapis.com/v1beta"
        }
    }
}

package struct Model: Identifiable, Codable, Equatable {
    package var id = "model-" + UUID().uuidString.prefix(12).lowercased()
    package var name = ""
    package var provider: Provider = .ollama
    package var model = ""
    package var url = Provider.ollama.defaultURL
    // Preserve non-default routing constraints when editing unrelated settings.
    var capabilities: Capabilities?

    struct Capabilities: Codable, Equatable {
        let streaming, tools, cancellation: Bool
        let contextTokens: Int
    }

    package init() {}
}

package enum Credential {
    package static let service = "app.xuan.providers"

    // Match xuand byte-for-byte. Do not reconstruct or lowercase the URL.
    package static func account(for url: String) throws -> String {
        var base = url
        while base.last == "/" { base.removeLast() }
        guard !base.contains(where: \.isWhitespace),
              let parts = URLComponents(string: base), parts.scheme == "https",
              let host = parts.host, !host.isEmpty, parts.user == nil, parts.password == nil,
              parts.query == nil, parts.fragment == nil else {
            throw HostError("请输入 HTTPS 端点，不含凭据、查询参数或片段。")
        }
        return base
    }

    package static func data(for value: String) throws -> Data {
        guard !value.isEmpty, value.utf8.allSatisfy({ (33...126).contains($0) }) else {
            throw HostError("请仅填写密钥，不含空格、换行或 Bearer 前缀。")
        }
        return Data(value.utf8)
    }
}

package struct Root: Identifiable, Codable, Equatable {
    package let id: String
    package var name: String
    package let path: String
    package var writable: Bool

    package init(directory: URL) {
        let resolved = directory.resolvingSymlinksInPath().standardizedFileURL
        id = "dir-" + UUID().uuidString.prefix(12).lowercased()
        name = resolved.lastPathComponent
        path = resolved.path
        writable = false
    }
}

package struct Command: Codable, Equatable {
    package var name = ""
    package var path = ""
    package var args: [String]? = []
    package init() {}
}

package struct Server: Codable, Equatable {
    package var name = ""
    package var url = ""
    package var tools: [String]? = []
    package init() {}
}

package struct Configuration: Codable, Equatable {
    package var models: [Model]
    package var roots: [Root]
    package var commands: [Command]
    package var mcp: [Server]
    package var searchURL: String

    private enum CodingKeys: CodingKey { case models, roots, commands, mcp, searchURL }

    package init(from decoder: Decoder) throws {
        let fields = try decoder.container(keyedBy: CodingKeys.self)
        models = try fields.decode([Model].self, forKey: .models)
        roots = try fields.decodeIfPresent([Root].self, forKey: .roots) ?? []
        commands = try fields.decodeIfPresent([Command].self, forKey: .commands) ?? []
        mcp = try fields.decodeIfPresent([Server].self, forKey: .mcp) ?? []
        searchURL = try fields.decodeIfPresent(String.self, forKey: .searchURL) ?? ""
    }

    // Catch accidental credentials before passing settings to the admin client.
    // xuand remains responsible for enforcing the full endpoint and tool policy.
    func validate() throws {
        for model in models {
            guard !model.model.isEmpty, !model.name.isEmpty else {
                throw HostError("请填写模型的显示名称和模型名。")
            }
            if model.provider != .ollama { _ = try Credential.account(for: model.url) }
        }
        let urls = models.map(\.url) + mcp.map(\.url) + (searchURL.isEmpty ? [] : [searchURL])
        for url in urls {
            guard let parts = URLComponents(string: url), parts.host != nil,
                  parts.user == nil, parts.password == nil, parts.query == nil, parts.fragment == nil else {
                throw HostError("模型、MCP 和搜索地址不能包含凭据、查询参数或片段。")
            }
        }
    }
}

package struct Listener: Codable, Equatable {
    package var origin = ""
    package var certificate = ""
    package var keyPath = ""

    package init() {}

    package func arguments() throws -> [String] {
        if self == Listener() { return [] }
        guard let url = URLComponents(string: origin), url.path.isEmpty,
              try Credential.account(for: origin) == origin,
              certificate.hasPrefix("/"), keyPath.hasPrefix("/") else {
            throw HostError("请输入 HTTPS 公网源站地址（不含路径），并选择证书和私钥文件。")
        }
        return ["-tls-listen", "127.0.0.1:8443", "-origin", origin,
                "-cert", certificate, "-key", keyPath]
    }
}
