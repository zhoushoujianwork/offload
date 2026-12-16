import AppKit
import SwiftUI
import XCTest
@testable import OffloadMonitor

@MainActor
final class InlineSettingsTests: XCTestCase {
    private func models() throws -> (ProfilesModel, AccountsModel, AgentSkillsModel, UpdateManager, MotionController) {
        let profiles = ProfilesModel(testingSnapshot: try ProfilesSnapshot.decode(Data(Fixtures.profiles([
            Fixtures.profile(name: "claude-native", backend: "claude", model: "sonnet", auth: "native"),
            Fixtures.profile(name: "w", redacted: true),
        ], active: "w").utf8)))
        let accounts = AccountsModel(testingSnapshot: AccountsSnapshot(accounts: [
            ManagedAccount(backend: "codex", name: "work", status: "ready", profiles: ["codex-a"], checkedAt: "2026-12-15T10:15:00Z"),
            ManagedAccount(backend: "claude", name: "personal", status: "login_required", profiles: ["claude-native"]),
        ]))
        let skills = AgentSkillsModel(testingSnapshot: try SkillsSnapshot.decode(Data(Fixtures.skills([
            Fixtures.agent("codex", status: "blocked", enabled: false, canEnable: false, canDisable: false, message: String(repeating: "Modified by hand. ", count: 12)),
            Fixtures.agent("claude", status: "enabled", enabled: true, current: false)]).utf8)))
        let d = UserDefaults(suiteName: "om-inline-test-\(UUID().uuidString)")!
        let updates = UpdateManager(prefs: Preferences(defaults: d), consumeReport: false)
        let motion = MotionController(monitor: MonitorModel(testingSnapshot: nil), prefs: Preferences(defaults: d),
                                      scheduler: ManualScheduler(), observeSystem: false)
        return (profiles, accounts, skills, updates, motion)
    }

    private func render(_ host: NSView) throws -> Int {
        let bitmap = try XCTUnwrap(host.bitmapImageRepForCachingDisplay(in: host.bounds))
        host.cacheDisplay(in: host.bounds, to: bitmap)
        return try XCTUnwrap(bitmap.representation(using: .png, properties: [:])).count
    }

    func testInlineSettingsRendersEveryTabAtFixedSize() throws {
        let (profiles, accounts, skills, updates, motion) = try models()
        for scheme in [ColorScheme.light, .dark] {
            for tab in SettingsTab.allCases {
                let host = NSHostingView(rootView: SettingsView(profiles: profiles, skills: skills, updates: updates, motion: motion,
                                                                accounts: accounts, tab: tab, onBack: {})
                    .environment(\.colorScheme, scheme)
                    .background(Color(nsColor: .windowBackgroundColor)))
                host.appearance = NSAppearance(named: scheme == .light ? .aqua : .darkAqua)
                host.frame = NSRect(x: 0, y: 0, width: SettingsLayout.width, height: SettingsLayout.height)
                host.layoutSubtreeIfNeeded()
                XCTAssertEqual(host.fittingSize.width, SettingsLayout.width, accuracy: 1, "\(tab) width")
                XCTAssertEqual(host.fittingSize.height, SettingsLayout.height, accuracy: 1, "\(tab) height")
                XCTAssertGreaterThan(try render(host), 1000, "\(tab) \(scheme) rendered blank")
            }
        }
        XCTAssertEqual(SettingsLayout.width, 580)
        XCTAssertEqual(SettingsLayout.height, 640)
    }

    func testInlineTabRowFitsBackButtonAndAllTabsInOneRow() {
        let inline = NSHostingView(rootView: SettingsTabBar(selection: .constant(.offload), onBack: {}).font(.system(size: 12)))
        let window = NSHostingView(rootView: SettingsTabBar(selection: .constant(.offload)).font(.system(size: 12)))
        for host in [inline, window] {
            host.layoutSubtreeIfNeeded()
            XCTAssertLessThanOrEqual(host.fittingSize.width, SettingsLayout.width, "tab row must fit the fixed width")
        }
        // Same single row: the back button does not add height.
        XCTAssertEqual(inline.fittingSize.height, window.fittingSize.height, accuracy: 4)
        XCTAssertEqual(SettingsTab.allCases.count, 5)
        XCTAssertEqual(SettingsTab.skills.compactTitle, "Skills")
        XCTAssertEqual(SettingsTab.accounts.compactTitle, SettingsTab.accounts.rawValue)
    }

    func testProfilesFormIsRetainedOnlyWhenLeavingWithEdits() {
        var r = ProfilesRetention()
        XCTAssertTrue(r.mounted(on: .profiles))
        XCTAssertFalse(r.mounted(on: .accounts), "never visited")

        r.move(from: .profiles, to: .accounts, dirty: true, busy: false)
        XCTAssertTrue(r.mounted(on: .accounts), "dirty form survives navigating to account management")
        r.move(from: .accounts, to: .skills, dirty: false, busy: false)
        XCTAssertTrue(r.mounted(on: .skills), "a hidden form is never dropped while away")
        r.move(from: .skills, to: .profiles, dirty: false, busy: false)
        XCTAssertTrue(r.mounted(on: .profiles))

        r.move(from: .profiles, to: .app, dirty: false, busy: false)
        XCTAssertFalse(r.mounted(on: .app), "a clean form is rebuilt as before")
        r.move(from: .app, to: .profiles, dirty: false, busy: false)
        r.move(from: .profiles, to: .offload, dirty: false, busy: true)
        XCTAssertTrue(r.mounted(on: .offload), "an in-flight save keeps its form")
    }

    func testNavigatorRequestsSwitchInlineTabsWithoutRebuilding() throws {
        let (profiles, accounts, skills, updates, motion) = try models()
        let navigator = SettingsNavigator(.profiles)
        var backs = 0
        let host = NSHostingView(rootView: SettingsView(profiles: profiles, skills: skills, updates: updates, motion: motion,
                                                        accounts: accounts, tab: .profiles, navigator: navigator, onBack: { backs += 1 }))
        host.frame = NSRect(x: 0, y: 0, width: SettingsLayout.width, height: SettingsLayout.height)
        host.layoutSubtreeIfNeeded()
        for tab in [SettingsTab.accounts, .profiles, .skills, .app, .offload, .profiles] {
            navigator.select(tab, profiles: profiles)
            host.layoutSubtreeIfNeeded()
            XCTAssertEqual(navigator.tab, tab)
            XCTAssertEqual(host.fittingSize.height, SettingsLayout.height, accuracy: 1)
            XCTAssertGreaterThan(try render(host), 1000)
        }
        XCTAssertFalse(profiles.hasUnsavedEdits, "switching tabs never fakes a dirty form")
        XCTAssertEqual(backs, 0)
    }
}
