import ServiceManagement
import SwiftUI
import XuanCore

@main
struct XuanApp: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) private var delegate

    var body: some Scene {
        MenuBarExtra("Xuan", systemImage: "bubble.left.and.text.bubble.right") {
            MenuItems(host: delegate.host)
        }
    }
}

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate {
    let host = Host()

    func applicationDidFinishLaunching(_ notification: Notification) {
        host.start()
        if !UserDefaults.standard.bool(forKey: "introduced") {
            host.show()
            UserDefaults.standard.set(true, forKey: "introduced")
        }
    }

    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        host.terminate()
    }
}

private struct MenuItems: View {
    @ObservedObject var host: Host

    var body: some View {
        Text("Xuan · \(host.phase.rawValue)")
        Button("打开工作台", action: host.openWorkspace).disabled(host.phase != .running)
        Button("配对与本机设置…", action: host.show)
        Divider()
        ServiceButton(host: host)
        Button("退出 Xuan") { NSApp.terminate(nil) }.keyboardShortcut("q")
    }
}

private struct ServiceButton: View {
    @ObservedObject var host: Host

    var body: some View {
        if host.phase == .stopped {
            Button("启动服务", action: host.start)
        } else {
            Button("停止服务", action: host.stop).disabled(host.phase == .stopping || host.busy)
        }
    }
}

struct ControlPanel: View {
    @EnvironmentObject private var host: Host
    @State private var tab = 0

    var body: some View {
        VStack(spacing: 12) {
            HStack {
                Circle().fill(host.phase == .running ? Color.green : Color.secondary)
                    .frame(width: 9, height: 9)
                Text("Xuan · \(host.phase.rawValue)").font(.headline)
                if host.busy { ProgressView().controlSize(.small) }
                Spacer()
                Button("刷新", action: host.refresh)
                    .disabled(host.phase != .running || host.busy || host.draft != host.saved)
                ServiceButton(host: host)
                Button("打开工作台 ↗", action: host.openWorkspace)
                    .buttonStyle(.borderedProminent).disabled(host.phase != .running)
            }
            if let message = host.message {
                HStack {
                    Text(message).font(.callout)
                    Spacer()
                    Button("关闭提示") { host.message = nil }.buttonStyle(.link)
                }
            }
            TabView(selection: $tab) {
                DevicesView().disabled(host.phase != .running)
                    .tabItem { Label("浏览器配对", systemImage: "iphone") }.tag(0)
                if let draft = Binding<Configuration>($host.draft) {
                    ModelsView(config: draft)
                        .tabItem { Label("模型与密钥", systemImage: "key") }.tag(1)
                    ToolsView(config: draft)
                        .tabItem { Label("目录与工具", systemImage: "folder") }.tag(2)
                }
                ServiceView().tabItem { Label("服务与远程", systemImage: "network") }.tag(3)
            }
            .disabled(host.busy)
            .formStyle(.grouped)
            .task(id: tab) { if tab == 0 { await host.pollDevices() } }
            .onChange(of: host.phase) { phase in
                if phase == .stopped && tab != 3 { tab = 0 }
            }
            if host.saved != host.draft {
                HStack {
                    Text("应用模型或工具更改会中断运行中的任务。")
                    Spacer()
                    Button("放弃更改") { host.draft = host.saved }
                    Button("应用更改", action: host.apply).buttonStyle(.borderedProminent)
                }.disabled(host.busy || host.phase != .running)
            }
        }
        .padding(18)
        .frame(minWidth: 620, idealWidth: 720, minHeight: 500, idealHeight: 600)
    }
}

private struct ServiceView: View {
    @EnvironmentObject private var host: Host
    @State private var settings = Listener()
    @State private var login = SMAppService.mainApp.status

    var body: some View {
        Form {
            Section("本机") {
                LabeledContent("工作台", value: Daemon.web.absoluteString)
                LabeledContent("数据目录") {
                    Button("在访达中查看") { NSWorkspace.shared.open(host.daemon.directory) }
                }
                Toggle("登录时自动启动", isOn: Binding(get: {
                    login == .enabled || login == .requiresApproval
                }, set: changeLogin))
                if login == .requiresApproval {
                    Button("在系统设置中批准登录项") { SMAppService.openSystemSettingsLoginItems() }
                }
            }
            Section("远程访问") {
                LabeledContent("当前状态", value: host.status?.remote == true ? "已开启" : "关闭")
                if let status = host.status, let origin = status.origin, !origin.isEmpty {
                    LabeledContent("当前公网地址", value: origin)
                    if status.remote {
                        Button("关闭远程并撤销所有远程设备", role: .destructive) { remote(false) }
                    } else {
                        Button("开启远程访问") { remote(true) }
                    }
                }
                Text("HTTPS 在本机 127.0.0.1:8443 终止。反向隧道须单独配置。访问开关与设备授权会在重启后保留。")
                    .foregroundStyle(.secondary)
            }
            Section("HTTPS 监听设置") {
                TextField("公网源站", text: $settings.origin, prompt: Text("https://xuan.example.com"))
                file("证书链", path: $settings.certificate)
                file("私钥", path: $settings.keyPath)
                HStack {
                    Button("清空") { settings = Listener() }
                    Spacer()
                    Button("保存并重启服务") { host.configureListener(settings) }
                        .disabled(host.phase == .starting || host.phase == .stopping ||
                                  host.saved != host.draft)
                }
                Text("重启会中断任务。清空并保存将只保留本机入口，移除远程授权。")
                    .foregroundStyle(.secondary)
            }
        }
        .onAppear {
            settings = host.listener
            login = SMAppService.mainApp.status
        }
    }

    private func file(_ label: String, path: Binding<String>) -> some View {
        LabeledContent(label) {
            Text(path.wrappedValue).lineLimit(1).truncationMode(.middle)
            Button("选择…") {
                let panel = NSOpenPanel()
                if panel.runModal() == .OK, let url = panel.url { path.wrappedValue = url.path }
            }
        }
    }

    @MainActor
    private func changeLogin(_ enabled: Bool) {
        do {
            if enabled { try SMAppService.mainApp.register() }
            else { try SMAppService.mainApp.unregister() }
        } catch { host.message = "无法更改登录项，请将应用放入“应用程序”并检查系统设置。" }
        login = SMAppService.mainApp.status
    }

    @MainActor
    private func remote(_ enabled: Bool) {
        host.perform {
            try await host.daemon.remote(enabled)
            if !enabled { host.invitation = nil }
            host.status = try await host.daemon.status()
            try await host.loadDevices()
        }
    }
}
