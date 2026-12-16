import SwiftUI

/// Standard shortcuts are available while an Offload window or panel is active, never globally.
@MainActor
final class MonitorCommands: NSObject {
    func install() {
        let bar = NSMenu()
        func submenu(_ title: String) -> NSMenu {
            let item = NSMenuItem()
            bar.addItem(item)
            let menu = NSMenu(title: title)
            item.submenu = menu
            return menu
        }
        let app = submenu("Offload Monitor")
        func command(_ title: String, _ selector: Selector, _ key: String, shift: Bool = false) {
            let item = app.addItem(withTitle: title, action: selector, keyEquivalent: key)
            item.target = self
            item.keyEquivalentModifierMask = shift ? [.command, .shift] : [.command]
        }
        command("Settings", #selector(settings), ",")
        command("New Chat", #selector(chat), "n")
        command("Dashboard", #selector(dashboard), "d", shift: true)
        command("Conversation History", #selector(history), "h", shift: true)
        command("Refresh Data", #selector(refresh), "r")
        command("Check for Updates…", #selector(update), "u", shift: true)
        command("Close", #selector(close), "w")
        app.addItem(.separator())
        app.addItem(withTitle: "Quit Offload Monitor", action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q")
        let edit = submenu("Edit")
        for (title, action, key) in [("Undo","undo:","z"), ("Redo","redo:","Z"), ("Cut","cut:","x"),
                                     ("Copy","copy:","c"), ("Paste","paste:","v"), ("Select All","selectAll:","a")] {
            edit.addItem(withTitle: title, action: NSSelectorFromString(action), keyEquivalent: key)
        }
        NSApp.mainMenu = bar
    }

    @objc private func settings() { AppState.shared.showSettings() }
    @objc private func chat() { AppState.shared.newChat() }
    @objc private func dashboard() { AppState.shared.showDashboard() }
    @objc private func history() { AppState.shared.browseHistory() }
    @objc private func refresh() { AppState.shared.model.refreshNow() }
    @objc private func update() { AppState.shared.reviewUpdate() }
    @objc private func close() { NSApp.keyWindow?.performClose(nil) }
}

extension AppState {
    func reviewUpdate() {
        if updates.hasReleaseUpdate {
            confirmUpdate(updates)
        } else {
            updates.checkNow(manual: true)
            showNotices()
        }
    }

    func confirmUpdate(_ manager: UpdateManager) {
        guard let candidate = manager.releaseCandidate else { return }
        let alert = NSAlert()
        alert.messageText = "Update Offload Monitor to \(candidate.version)?"
        alert.informativeText = "Current version: \(manager.currentVersionText). The App and bundled CLI will be verified and updated together. Restart waits for active chats and unsaved edits.\n\nOnly the App and its bundled CLI change. Any separate offload command in your PATH (for example ~/go/bin/offload) stays as it is; Settings > App shows it and lets you update it yourself."
        alert.addButton(withTitle: "Update When Idle")
        alert.addButton(withTitle: "Cancel")
        alert.buttons.last?.keyEquivalent = "\u{1b}"
        if alert.runModal() == .alertFirstButtonReturn { manager.confirmReleaseUpdate() }
    }
}

extension AppState {
    /// The only way a standalone CLI is ever replaced: the user confirms this exact file and version.
    func confirmCLISync(_ plan: CLISyncPlan) {
        let alert = NSAlert()
        alert.messageText = "Replace \(plan.path) with the App's offload \(plan.toVersion)?"
        alert.informativeText = """
            This file now reports \(plan.fromVersion ?? "no version"). The App copies its bundled offload (\(plan.bundledPath)) over it and checks the result. \
            The old file is saved first in ~/Library/Application Support/OffloadMonitor/cli-backups and is put back if the new one does not verify.

            Nothing else is changed. Commands already running keep running. Afterwards, open a new Terminal window and run: \(CLIAdvisor.verifyCommand)
            """
        alert.addButton(withTitle: "Replace")
        alert.addButton(withTitle: "Cancel")
        alert.buttons.last?.keyEquivalent = "\u{1b}"
        guard alert.runModal() == .alertFirstButtonReturn else { return }
        Task { await updates.cliInstalls.sync(plan) }
    }
}
