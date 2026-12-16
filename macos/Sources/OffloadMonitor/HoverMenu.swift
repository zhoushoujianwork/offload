import AppKit
import SwiftUI

/// The status item and the panel form a single hover target. Only an explicit
/// click or command turns a preview into an interactive panel.
enum MenuPresentation: Equatable {
    case closed, preview, overview, settings

    var clicked: Self {
        switch self {
        case .closed, .preview: return .overview
        case .overview, .settings: return .closed
        }
    }
    var escape: Self { self == .settings ? .overview : .closed }
    var pointerLeft: Self { self == .preview ? .closed : self }
    var size: NSSize {
        NSSize(width: SettingsLayout.width, height: SettingsLayout.height + 94)
    }

    func frame(anchor: NSRect, visible: NSRect) -> NSRect {
        let area = visible.insetBy(dx: 6, dy: 5)
        let top = min(area.maxY, anchor.minY - 4)
        let width = min(size.width, area.width)
        let height = min(size.height, max(1, top - area.minY))
        let x = min(max(area.minX, (anchor.midX - width / 2).rounded()), area.maxX - width)
        return NSRect(x: x, y: top - height, width: width, height: height)
    }
}

private final class MenuLabelHost: NSHostingView<MenuBarLabel> {
    override func hitTest(_ point: NSPoint) -> NSView? { nil }
}

private final class MenuPanel: NSPanel {
    var onDismiss: (() -> Void)?
    var onEscape: (() -> Void)?
    override var canBecomeKey: Bool { true }
    override var canBecomeMain: Bool { false }
    override func performClose(_ sender: Any?) { onDismiss?() }
    override func cancelOperation(_ sender: Any?) { onEscape?() }
}

/// Keep the two hosts alive across dismissal. Hidden forms stay out of the
/// responder chain while retaining SwiftUI draft, selection and login state.
@MainActor
final class HoverMenu: NSObject {
    private unowned let state: AppState
    private let commands = MonitorCommands()
    private let navigator = SettingsNavigator(.accounts)
    private var item: NSStatusItem?
    private var presentation = MenuPresentation.closed
    private var pending: Task<Void, Never>?
    private var outside: Any?
    private var local: Any?
    private var overviewView: NSScrollView?
    private var settingsView: NSScrollView?
    private let panel = MenuPanel(contentRect: .zero, styleMask: [.borderless], backing: .buffered, defer: true)
    var showingSettings: Bool { presentation == .settings }

    init(state: AppState) { self.state = state; super.init() }

    func install() {
        guard item == nil else { return }
        commands.install()
        let status = NSStatusBar.system.statusItem(withLength: MenuBarLabel.Metrics.totalWidth + 12)
        item = status
        guard let button = status.button else { return }
        let label = MenuLabelHost(rootView: MenuBarLabel(model: state.model, updates: state.updates, motion: state.motion.menuBar))
        label.frame = button.bounds
        label.autoresizingMask = [.width, .height]
        label.sizingOptions = []
        button.addSubview(label)
        button.setAccessibilityLabel("Offload Monitor")
        button.setAccessibilityHelp("悬停预览，点击保持展开")
        button.target = self
        button.action = #selector(toggle)
        track(button)
        panel.isReleasedWhenClosed = false
        panel.level = .floating
        panel.hidesOnDeactivate = false
        panel.acceptsMouseMovedEvents = true
        panel.collectionBehavior = [.moveToActiveSpace, .fullScreenAuxiliary, .transient]
        panel.isOpaque = false
        panel.hasShadow = true
        panel.backgroundColor = .clear
        panel.title = "Offload Monitor"
        panel.onDismiss = { [weak self] in self?.dismiss() }
        panel.onEscape = { [weak self] in
            guard let self else { return }
            self.present(self.presentation.escape)
        }
        let body = NSView()
        body.wantsLayer = true
        body.layer?.cornerRadius = 13
        body.layer?.masksToBounds = true
        panel.contentView = body
        track(body)
        NotificationCenter.default.addObserver(self, selector: #selector(reanchor),
            name: NSApplication.didChangeScreenParametersNotification, object: nil)
    }

    private func track(_ view: NSView) {
        view.addTrackingArea(NSTrackingArea(rect: .zero, options: [.activeAlways, .mouseEnteredAndExited, .inVisibleRect],
                                            owner: self, userInfo: nil))
    }

    @objc private func toggle() { present(presentation.clicked) }

    @objc(mouseEntered:) func mouseEntered(with event: NSEvent) {
        pending?.cancel()
        guard presentation == .closed, NSApp.modalWindow == nil else { return }
        pending = Task { [weak self] in
            do { try await Task.sleep(nanoseconds: 200_000_000) } catch { return }
            guard let self, self.presentation == .closed, self.anchor?.contains(NSEvent.mouseLocation) == true,
                  NSApp.modalWindow == nil else { return }
            self.present(.preview)
        }
    }

    @objc(mouseExited:) func mouseExited(with event: NSEvent) {
        pending?.cancel()
        guard presentation == .preview else { return }
        pending = Task { [weak self] in
            do { try await Task.sleep(nanoseconds: 350_000_000) } catch { return }
            guard let self, !self.panel.frame.contains(NSEvent.mouseLocation),
                  self.anchor?.contains(NSEvent.mouseLocation) != true else { return }
            self.present(self.presentation.pointerLeft)
        }
    }

    private var anchor: NSRect? {
        guard let button = item?.button, let window = button.window else { return nil }
        return window.convertToScreen(button.convert(button.bounds, to: nil))
    }

    func settings(_ tab: SettingsTab?) {
        if let tab {
            panel.makeFirstResponder(nil)
            navigator.select(tab, profiles: state.profiles)
        }
        present(.settings)
    }

    private func host<V: View>(_ root: V, size: NSSize) -> NSScrollView {
        let scroll = NSScrollView(frame: NSRect(origin: .zero, size: size))
        scroll.scrollerStyle = .overlay
        scroll.autohidesScrollers = true
        scroll.backgroundColor = .windowBackgroundColor
        let content = NSHostingView(rootView: root)
        content.sizingOptions = []
        content.frame = NSRect(origin: .zero, size: size)
        scroll.documentView = content
        scroll.isHidden = true
        panel.contentView?.addSubview(scroll)
        return scroll
    }

    private func page() -> NSScrollView {
        if showingSettings {
            if let settingsView { return settingsView }
            let settings = SettingsView(profiles: state.profiles, skills: state.skills, updates: state.updates,
                                        motion: state.motion, accounts: state.accounts, offloadSwitch: state.offloadSwitch,
                                        monitor: state.model, navigator: navigator)
            let root = MonitorPanel(model: state.model, profiles: state.profiles, updates: state.updates, offloadSwitch: state.offloadSwitch,
                                    settings: true, changePage: { [weak self] in self?.present(.overview) }) { settings }
            let view = host(root, size: presentation.size)
            settingsView = view
            return view
        }
        if let overviewView { return overviewView }
        let state = self.state
        let overview = MonitorPanel(model: state.model, profiles: state.profiles, updates: state.updates, offloadSwitch: state.offloadSwitch,
                                    settings: false, changePage: { AppState.shared.showSettings() }) {
            ObservationView(model: state.model, updates: state.updates, profiles: state.profiles,
                            accounts: state.accounts, offloadSwitch: state.offloadSwitch, motion: state.motion.header) { [weak self] id in
                self?.navigator.accountID = id
                AppState.shared.showSettings(tab: .accounts)
            }
        }
        let view = host(overview, size: presentation.size)
        overviewView = view
        return view
    }

    @objc private func reanchor() {
        guard presentation != .closed else { return }
        guard let buttonFrame = anchor, let screen = NSScreen.screens.first(where: { $0.frame.contains(NSPoint(x: buttonFrame.midX, y: buttonFrame.midY)) }) ?? item?.button?.window?.screen ?? NSScreen.main else {
            dismiss()
            return
        }
        let frame = presentation.frame(anchor: buttonFrame, visible: screen.visibleFrame)
        let view = page()
        panel.setFrame(frame, display: false)
        view.frame = NSRect(origin: .zero, size: frame.size)
        view.hasVerticalScroller = frame.height < presentation.size.height
        view.hasHorizontalScroller = frame.width < presentation.size.width
        view.isHidden = false
        panel.invalidateShadow()
    }

    private func present(_ next: MenuPresentation) {
        pending?.cancel()
        if next == .closed { dismiss(); return }
        guard panel.attachedSheet == nil, NSApp.modalWindow == nil else { return }
        if (next == .settings) != showingSettings {
            panel.makeFirstResponder(nil)
            overviewView?.isHidden = true
            settingsView?.isHidden = true
        }
        if presentation == .closed {
            state.accounts.refreshIfStale()
            state.profiles.refreshIfStale()
        }
        presentation = next
        reanchor()
        guard presentation != .closed else { return }
        if next == .preview {
            panel.orderFrontRegardless()
        } else {
            NSApp.activate(ignoringOtherApps: true)
            panel.makeKeyAndOrderFront(nil)
        }
        watchClicks()
    }

    private func watchClicks() {
        guard local == nil else { return }
        let clicks: NSEvent.EventTypeMask = [.leftMouseDown, .rightMouseDown, .otherMouseDown]
        local = NSEvent.addLocalMonitorForEvents(matching: clicks) { [weak self] event in
            guard let self, self.panel.attachedSheet == nil, NSApp.modalWindow == nil else { return event }
            if event.window === self.panel {
                if self.presentation == .preview { self.present(.overview) }
            } else if event.window !== self.item?.button?.window, event.window?.parent !== self.panel,
                      let window = event.window, window.level < self.panel.level {
                self.dismiss()
            }
            return event
        }
        outside = NSEvent.addGlobalMonitorForEvents(matching: clicks) { [weak self] _ in
            self?.dismiss()
        }
    }

    func dismiss() {
        pending?.cancel()
        guard panel.attachedSheet == nil, NSApp.modalWindow == nil else { return }
        presentation = .closed
        panel.makeFirstResponder(nil)
        panel.orderOut(nil)
        overviewView?.isHidden = true
        settingsView?.isHidden = true
        if let local { NSEvent.removeMonitor(local); self.local = nil }
        if let outside { NSEvent.removeMonitor(outside); self.outside = nil }
    }

    func stop() {
        dismiss()
        NotificationCenter.default.removeObserver(self)
        if let item { NSStatusBar.system.removeStatusItem(item); self.item = nil }
    }
}
