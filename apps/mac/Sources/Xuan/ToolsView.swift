import SwiftUI
import XuanCore

@MainActor
struct ToolsView: View {
    @EnvironmentObject private var host: Host
    @Binding var config: Configuration
    @State private var command = Command()
    @State private var arguments = "[]"
    @State private var server = Server()
    @State private var toolNames = ""

    var body: some View {
        Form {
            Section("授权目录") {
                HStack {
                    Button("选择目录…", action: chooseDirectory)
                    Spacer()
                    Button("重建索引") {
                        host.perform {
                            try await host.daemon.reindex()
                            host.message = "已重建授权目录索引。"
                        }
                    }.disabled(config.roots.isEmpty || host.saved != config)
                }
                Text("默认只读。写入仍须逐次批准。撤销并应用会清理索引，不会删除历史回答中的引用。")
                    .foregroundStyle(.secondary)
                ForEach($config.roots) { $root in
                    HStack {
                        VStack(alignment: .leading) {
                            TextField("目录名称", text: $root.name)
                            Text(root.path).font(.caption).textSelection(.enabled)
                        }
                        Spacer()
                        Toggle("可申请写入", isOn: $root.writable).toggleStyle(.checkbox)
                        Button("撤销", role: .destructive) {
                            let id = root.id
                            config.roots.removeAll { $0.id == id }
                        }
                    }
                }
            }
            Section("联网工具") {
                TextField("搜索服务", text: $config.searchURL, prompt: Text("留空禁用搜索"))
                Text("搜索与 MCP 服务仅用 HTTPS 或本机回环地址；不能预设查询参数或密钥。")
                    .foregroundStyle(.secondary)
            }
            servers
            commands
        }
    }

    private var servers: some View {
        Section("MCP 白名单") {
            ForEach(config.mcp, id: \.name) { item in
                HStack {
                    VStack(alignment: .leading) {
                        Text("\(item.name) · \((item.tools ?? []).joined(separator: ", "))")
                        Text(item.url).foregroundStyle(.secondary)
                    }
                    Spacer()
                    Button("移除", role: .destructive) { config.mcp.removeAll { $0.name == item.name } }
                }
            }
            TextField("服务名", text: $server.name)
            TextField("服务地址", text: $server.url, prompt: Text("https://example.com/mcp"))
            TextField("工具名", text: $toolNames, prompt: Text("用英文逗号分隔"))
            Button("添加 MCP 服务") {
                let names = toolNames.split(separator: ",")
                    .map { $0.trimmingCharacters(in: .whitespaces) }.filter { !$0.isEmpty }
                guard !names.isEmpty else { return }
                server.tools = names
                config.mcp.append(server)
                server = Server()
                toolNames = ""
            }.disabled(server.name.isEmpty || server.url.isEmpty || toolNames.isEmpty ||
                       config.mcp.contains { $0.name == server.name })
        }
    }

    private var commands: some View {
        Section("命令白名单") {
            ForEach(config.commands, id: \.name) { item in
                HStack {
                    Text("\(item.name) · \(item.path) \((item.args ?? []).joined(separator: " "))")
                    Spacer()
                    Button("移除", role: .destructive) { config.commands.removeAll { $0.name == item.name } }
                }
            }
            TextField("命令名", text: $command.name)
            Picker("程序", selection: $command.path) {
                Text("选择内置程序").tag("")
                ForEach(["/usr/bin/uname", "/bin/echo", "/bin/date", "/usr/bin/sw_vers",
                         "/usr/bin/uptime", "/usr/bin/whoami"], id: \.self) { path in
                    Text(path).tag(path)
                }
            }
            TextField("参数数组", text: $arguments)
            Text("仅内置组合可用。例如 uname 配 [\"-a\"]，echo 配 [\"fixed\",\"{text}\"]。")
                .foregroundStyle(.secondary)
            Button("添加命令") {
                guard let args = try? JSONDecoder().decode([String].self, from: Data(arguments.utf8)) else {
                    host.message = "参数必须是 JSON 字符串数组。"
                    return
                }
                command.args = args
                config.commands.append(command)
                command = Command()
                arguments = "[]"
            }.disabled(command.name.isEmpty || command.path.isEmpty ||
                       config.commands.contains { $0.name == command.name })
        }
    }

    private func chooseDirectory() {
        let panel = NSOpenPanel()
        panel.canChooseFiles = false
        panel.canChooseDirectories = true
        panel.allowsMultipleSelection = true
        guard panel.runModal() == .OK else { return }
        for url in panel.urls {
            let root = Root(directory: url)
            if !config.roots.contains(where: { $0.path == root.path }) { config.roots.append(root) }
        }
    }
}
