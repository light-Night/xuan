import Security
import SwiftUI
import XuanCore

struct ModelsView: View {
    @EnvironmentObject private var host: Host
    @Binding var config: Configuration
    @State private var editingKey: Model?

    var body: some View {
        Form {
            Section {
                Text("自动路由优先选择排在前面的可用模型。请仅连接可信端点。先应用设置，再为云端端点保存密钥。")
                Button("添加模型") { config.models.append(Model()) }
            }
            ForEach($config.models) { $model in
                Section(model.name.isEmpty ? "新模型" : model.name) {
                    Picker("提供商", selection: $model.provider) {
                        ForEach(Provider.allCases, id: \.self) { provider in
                            Text(provider.name).tag(provider)
                        }
                    }.onChange(of: model.provider) { provider in model.url = provider.defaultURL }
                    TextField("显示名称", text: $model.name)
                    TextField("模型名", text: $model.model, prompt: Text("例如 qwen3.5:9b-mlx"))
                    TextField("端点", text: $model.url)
                    if model.provider == .ollama {
                        Text("仅限本机回环 IP。请为 Ollama 启用 OLLAMA_NO_CLOUD=1。")
                            .foregroundStyle(.secondary)
                    }
                    HStack {
                        if model.provider != .ollama {
                            Button("管理钥匙串密钥…") { editingKey = model }
                                .disabled(host.saved?.models.contains(model) != true)
                        }
                        Spacer()
                        Button("设为首选") {
                            let selected = model
                            config.models.removeAll { $0.id == selected.id }
                            config.models.insert(selected, at: 0)
                        }.disabled(config.models.first?.id == model.id)
                        Button("移除", role: .destructive) {
                            let id = model.id
                            config.models.removeAll { $0.id == id }
                        }.disabled(config.models.count < 2)
                    }
                }
            }
        }
        .sheet(item: $editingKey) { model in KeyEditor(endpoint: model.url) }
    }
}

private struct KeyEditor: View {
    let endpoint: String
    @Environment(\.dismiss) private var dismiss
    @State private var value = ""
    @State private var errorText = ""
    @State private var deleting = false
    @State private var busy = false

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            Text("登录钥匙串 · 确认目标端点").font(.headline)
            Text((try? Credential.account(for: endpoint)) ?? endpoint)
                .font(.body.monospaced()).textSelection(.enabled)
            Text("同一端点下的模型共用密钥。更改或移除模型不会自动移动或删除旧密钥。")
            SecureField("粘贴 API 密钥，不含 Bearer 前缀", text: $value)
            if !errorText.isEmpty { Text(errorText).foregroundStyle(.red) }
            HStack {
                Button("删除密钥…", role: .destructive) { deleting = true }
                Spacer()
                Button("取消") { dismiss() }.keyboardShortcut(.cancelAction)
                Button("保存或替换") { update(delete: false) }.disabled(value.isEmpty)
            }
        }
        .padding(24).frame(width: 460).disabled(busy)
        .interactiveDismissDisabled(busy)
        .alert("删除此端点的共用密钥？", isPresented: $deleting) {
            Button("删除", role: .destructive) { update(delete: true) }
            Button("取消", role: .cancel) {}
        }
        .onDisappear { value = "" }
    }

    @MainActor
    private func update(delete: Bool) {
        busy = true
        Task {
            defer { busy = false; value = "" }
            do {
                let account = try Credential.account(for: endpoint)
                let data = delete ? nil : try Credential.data(for: value)
                try await Task.detached { try writeKeychain(account: account, data: data) }.value
                dismiss()
            } catch { errorText = error.localizedDescription }
        }
    }
}

// Use the login Keychain, like xuand's reader. Never read a password into the UI.
private func writeKeychain(account: String, data: Data?) throws {
    var item: [String: Any] = [
        kSecClass as String: kSecClassGenericPassword,
        kSecAttrService as String: Credential.service,
        kSecAttrAccount as String: account,
    ]
    let result: OSStatus
    if let data {
        let changes = [kSecValueData as String: data]
        let status = SecItemUpdate(item as CFDictionary, changes as CFDictionary)
        if status == errSecItemNotFound {
            item[kSecValueData as String] = data
            result = SecItemAdd(item as CFDictionary, nil)
        } else { result = status }
    } else {
        result = SecItemDelete(item as CFDictionary)
    }
    guard result == errSecSuccess else {
        throw HostError("钥匙串操作未完成（\(result)），请检查是否已解锁及授权。")
    }
}
