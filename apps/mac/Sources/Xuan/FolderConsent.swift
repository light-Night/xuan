import AppKit
import XuanCore

@MainActor
enum FolderConsent {
    static func respond(to request: FolderRequest, daemon: Daemon) async throws -> Bool {
        let source = request.remote ? "远程浏览器" : "本机浏览器"
        let notice = "\(source)「\(request.device)」发起。更改对所有已配对浏览器生效，会停止运行中的任务。"
        NSApp.activate(ignoringOtherApps: true)
        var directory: URL?
        let allow: Bool
        if request.action == .add {
            let panel = NSOpenPanel()
            panel.title = "Xuan · 添加项目目录"
            panel.message = "\(notice)\n有读取权限的设备将可读取此目录及其所有子目录。请仅选择可信的项目文件夹。"
            panel.prompt = "授权只读访问"
            panel.canChooseFiles = false
            panel.canChooseDirectories = true
            panel.canCreateDirectories = false
            panel.allowsMultipleSelection = false
            // Dismiss a waiting picker if the browser cancels, unpairs or expires.
            let monitor = Task {
                while !Task.isCancelled {
                    try await Task.sleep(nanoseconds: 2_000_000_000)
                    let current = try? await daemon.folderRequest(wait: false)
                    guard !Task.isCancelled else { return }
                    if current?.id != request.id {
                        panel.cancel(nil)
                        return
                    }
                }
            }
            defer { monitor.cancel() }
            if await panel.begin() == .OK { directory = panel.url }
            allow = directory != nil
        } else {
            allow = confirmChange(request, notice: notice)
        }
        guard request.expiresAt > Date(),
              try await daemon.folderRequest(wait: false)?.id == request.id else { return false }
        try await daemon.confirmFolder(request, allow: allow, directory: directory)
        return allow
    }

    private static func confirmChange(_ request: FolderRequest, notice: String) -> Bool {
        guard let root = request.target else { return false }
        let alert = NSAlert()
        alert.alertStyle = .warning
        switch request.action {
        case .add: return false
        case .read: alert.messageText = "将此目录设为只读？"
        case .write: alert.messageText = "允许有写入权限的设备申请写入此目录？每次写入仍需审批。"
        case .revoke: alert.messageText = "撤销此目录授权并清理索引？不会删除本机文件或历史会话。"
        }
        alert.informativeText = "\(notice)\n\n\(root.path)"
        alert.addButton(withTitle: "取消")
        alert.addButton(withTitle: "确认更改")
        return alert.runModal() == .alertSecondButtonReturn
    }
}
