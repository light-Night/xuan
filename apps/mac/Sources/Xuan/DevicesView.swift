import SwiftUI
import XuanCore

private let permissions = [
    ("read", "读取与检索"), ("write", "申请写入"), ("network", "搜索与网页"),
    ("command", "白名单命令"), ("mcp", "MCP 工具"), ("cloud", "云端模型"),
    ("memory", "长期记忆"),
]

struct DevicesView: View {
    @EnvironmentObject private var host: Host
    @State private var revoking: Device?

    var body: some View {
        Form {
            Section("添加浏览器") {
                Text("在本机打开工作台，或在其他设备上访问已启用的公网地址。输入一次性配对码，并在这里核对短语。")
                if let status = host.status, status.remote, let origin = status.origin {
                    LabeledContent("公网地址", value: origin).textSelection(.enabled)
                }
                HStack {
                    if let code = host.invitation, code.expiresAt > Date() {
                        Text(code.code).font(.title.monospaced()).textSelection(.enabled)
                        Text("有效至 \(code.expiresAt, style: .time)").foregroundStyle(.secondary)
                    }
                    Spacer()
                    Button(host.invitation == nil ? "生成配对码" : "重新生成") {
                        host.perform { host.invitation = try await host.daemon.invite() }
                    }
                }
            }
            ForEach(host.pending) { request in
                PairingRequest(request: request)
            }
            Section("已配对浏览器 · \(host.devices.count)") {
                if host.devices.isEmpty { Text("尚无设备").foregroundStyle(.secondary) }
                ForEach(host.devices) { device in
                    HStack {
                        VStack(alignment: .leading, spacing: 5) {
                            Text(device.name).font(.headline)
                            Text((["会话"] + permissions.filter { device.permissions.contains($0.0) }
                                .map { $0.1 }).joined(separator: " · "))
                            Text("到期：\(device.expiresAt.formatted()) · \(String(device.id.prefix(8)))")
                                .font(.caption).foregroundStyle(.secondary)
                        }
                        Spacer()
                        Button("撤销", role: .destructive) { revoking = device }
                    }
                }
                Text("浏览器可查看共享会话历史。要更改权限，请先撤销，再重新配对。")
                    .foregroundStyle(.secondary)
            }
        }
        .alert("撤销此浏览器并停止其任务？", isPresented: Binding(
            get: { revoking != nil }, set: { if !$0 { revoking = nil } }
        ), presenting: revoking) { device in
            Button("撤销", role: .destructive) {
                host.perform {
                    try await host.daemon.revoke(device)
                    try await host.loadDevices()
                }
            }
            Button("取消", role: .cancel) {}
        } message: { device in Text(device.name) }
    }
}

private struct PairingRequest: View {
    @EnvironmentObject private var host: Host
    let request: Pending
    @State private var grants: Set<String> = []
    @State private var verified = false

    var body: some View {
        Section("等待确认 · \(request.name)") {
            LabeledContent("校验短语") {
                Text(request.phrase).font(.title2.monospaced().bold())
            }
            Text("默认仅开放会话和共享历史。需要更多能力时才勾选，仍受任务范围和逐次审批限制。")
            LazyVGrid(columns: [GridItem(.adaptive(minimum: 125), alignment: .leading)]) {
                ForEach(permissions, id: \.0) { item in
                    Toggle(item.1, isOn: Binding(get: { grants.contains(item.0) }, set: { enabled in
                        if enabled { grants.insert(item.0) } else { grants.remove(item.0) }
                    })).toggleStyle(.checkbox)
                }
            }
            HStack {
                Toggle("已核对名称和短语", isOn: $verified).toggleStyle(.checkbox)
                Spacer()
                Button("拒绝", role: .destructive) { decide(false) }
                Button("确认配对") { decide(true) }.disabled(!verified || request.expiresAt <= Date())
            }
        }
    }

    @MainActor
    private func decide(_ allow: Bool) {
        host.perform {
            try await host.daemon.confirm(request, allow: allow, permissions: grants)
            try await host.loadDevices()
        }
    }
}
