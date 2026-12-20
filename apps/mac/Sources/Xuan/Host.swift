import AppKit
import SwiftUI
import XuanCore

@MainActor
final class Host: ObservableObject {
    enum Phase: String {
        case stopped = "已停止", starting = "启动中", running = "运行中", stopping = "正在停止"
    }

    @Published private(set) var phase = Phase.stopped
    @Published var status: Status?
    @Published private(set) var saved: Configuration?
    @Published private(set) var busy = false
    @Published var draft: Configuration?
    @Published var invitation: Invitation?
    @Published var pending = [Pending]()
    @Published var devices = [Device]()
    @Published var message: String?
    @Published var listener: Listener

    let daemon: Daemon
    private var child: Process?
    private var window: NSWindow?
    private var restart = false
    private var quitting = false

    init() {
        let dir = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask)[0]
            .appendingPathComponent("Xuan", isDirectory: true)
        let binary = Bundle.main.bundleURL.appendingPathComponent("Contents/MacOS/xuand")
        daemon = Daemon(binary: binary, directory: dir)
        let data = UserDefaults.standard.data(forKey: "listener") ?? Data()
        listener = (try? JSONDecoder().decode(Listener.self, from: data)) ?? Listener()
    }

    func show() {
        if window == nil {
            let panel = NSWindow(contentViewController: NSHostingController(
                rootView: ControlPanel().environmentObject(self)
            ))
            panel.title = "Xuan · 本机管理"
            panel.isReleasedWhenClosed = false
            panel.center()
            window = panel
        }
        NSApp.activate(ignoringOtherApps: true)
        window?.makeKeyAndOrderFront(nil)
    }

    func openWorkspace() {
        if phase == .running { NSWorkspace.shared.open(Daemon.web) }
    }

    func start() {
        guard child == nil, !quitting else { return }
        message = nil
        do {
            let process = try daemon.service(listener)
            process.terminationHandler = { [weak self] process in
                Task { @MainActor in self?.exited(process) }
            }
            try process.run()
            child = process
            phase = .starting
            Task {
                for _ in 0..<60 {
                    guard child === process, phase == .starting else { return }
                    if let reply = try? await daemon.status(), reply.url == Daemon.web.absoluteString,
                       process.isRunning, phase == .starting {
                        status = reply
                        phase = .running
                        refresh()
                        await watchFolders(process)
                        return
                    }
                    try? await Task.sleep(nanoseconds: 250_000_000)
                }
                guard child === process, phase == .starting else { return }
                message = "启动超时，请检查端口、证书和数据目录。"
                stop()
            }
        } catch {
            message = "无法启动内置 xuand，请检查应用包及 HTTPS 设置。"
        }
    }

    func stop() {
        guard let child, phase != .stopping else { return }
        phase = .stopping
        if child.isRunning { child.terminate() }
    }

    func terminate() -> NSApplication.TerminateReply {
        guard child != nil else { return .terminateNow }
        quitting = true
        stop()
        return .terminateLater
    }

    private func exited(_ process: Process) {
        guard child === process else { return }
        if phase != .stopping {
            message = "服务意外退出（\(process.terminationStatus)）。请检查端口、证书和目录访问权限。"
        }
        child = nil
        phase = .stopped
        status = nil
        saved = nil
        draft = nil
        invitation = nil
        pending = []
        devices = []
        if quitting {
            NSApp.reply(toApplicationShouldTerminate: true)
        } else if restart {
            restart = false
            start()
        }
    }

    func configureListener(_ settings: Listener) {
        do {
            _ = try settings.arguments()
            UserDefaults.standard.set(try JSONEncoder().encode(settings), forKey: "listener")
            listener = settings
            if child == nil {
                start()
            } else {
                restart = true
                stop()
            }
        } catch { message = error.localizedDescription }
    }

    func perform(_ operation: @escaping @MainActor () async throws -> Void) {
        guard !busy, phase == .running else { return }
        busy = true
        message = nil
        Task {
            defer { busy = false }
            do { try await operation() }
            catch { message = error.localizedDescription }
        }
    }

    func refresh() {
        perform {
            self.status = try await self.daemon.status()
            self.saved = try await self.daemon.configuration()
            self.draft = self.saved
            try await self.loadDevices()
        }
    }

    func loadDevices() async throws {
        let requests = try await daemon.pending()
        let paired = try await daemon.devices()
        guard phase == .running else { return }
        pending = requests.sorted { $0.expiresAt < $1.expiresAt }
        devices = paired.sorted { $0.expiresAt > $1.expiresAt }
        if let code = invitation,
           code.expiresAt <= Date() || requests.contains(where: { $0.expiresAt == code.expiresAt }) {
            invitation = nil
        }
    }

    func pollDevices() async {
        while !Task.isCancelled {
            if phase == .running, !busy, window?.isVisible == true {
                do { try await loadDevices() }
                catch { if !Task.isCancelled { message = error.localizedDescription } }
            }
            try? await Task.sleep(nanoseconds: 2_000_000_000)
        }
    }

    // Keep a single listener even when the settings window has never opened.
    private func watchFolders(_ process: Process) async {
        while child === process, phase == .running {
            do {
                guard let request = try await daemon.folderRequest(wait: true) else { continue }
                while busy, child === process, phase == .running {
                    try await Task.sleep(nanoseconds: 250_000_000)
                }
                guard child === process, phase == .running, request.expiresAt > Date() else { continue }
                busy = true
                defer { busy = false }
                let changed = try await FolderConsent.respond(to: request, daemon: daemon)
                guard changed, child === process, phase == .running else { continue }
                if draft == saved {
                    saved = try await daemon.configuration()
                    draft = saved
                } else {
                    message = "网页已更新目录。请先保留未保存的编辑，再放弃更改并刷新。"
                }
            } catch {
                guard child === process, phase == .running else { return }
                message = error.localizedDescription
                try? await Task.sleep(nanoseconds: 2_000_000_000)
            }
        }
    }

    func apply() {
        guard let draft, let saved else { return }
        perform {
            try await self.daemon.save(draft, replacing: saved)
            self.saved = try await self.daemon.configuration()
            self.draft = self.saved
            self.message = "设置已应用。新增或更改目录后，请重建索引。"
        }
    }
}
