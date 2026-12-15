import AppKit
import SwiftUI
import XCTest
@testable import OffloadMonitor

@MainActor
final class ProfileOverviewTests: XCTestCase {
    private func fixture() throws -> ProfilesSnapshot {
        let rows = [
            Fixtures.profile(name: "claude-primary", model: "Claude Sonnet 5.5"),
            Fixtures.profile(name: "claude-backup", model: "Claude Opus 5.5"),
            Fixtures.profile(name: "claude-lab", model: "Claude Sonnet 5.5"),
            Fixtures.profile(name: "claude-legacy", model: "Claude Opus 5.5"),
            Fixtures.profile(name: "agy-gemini", backend: "agy", model: "Gemini 4 Neon", auth: "native"),
            Fixtures.profile(name: "agy-claude", backend: "agy", model: "Claude Opus 5.5", auth: "native"),
            Fixtures.profile(name: String(repeating: "long-name-", count: 10), backend: "codex", auth: "none")
        ]
        var result = try ProfilesSnapshot.decode(Data(Fixtures.profiles(rows).utf8))
        result.profiles[0].lastSuccessAt = "2026-12-15T10:12:00Z"
        result.profiles[1].available = false
        result.profiles[1].unavailableAt = "2026-12-15T10:06:00Z"
        result.profiles[1].unavailableReason = "HTTP 401 · 认证失败，请检查 API Key。"
        result.profiles[3].disabled = true
        result.profiles[4].quota = ProfileQuota(status: "available", remainingFraction: 0.68)
        result.profiles[5].quota = ProfileQuota(status: "exhausted", retryAt: "2026-12-15T15:39:06Z", remainingFraction: 0)
        return result
    }

    func testHealthFiltersAndEvidence() throws {
        let entries = try fixture().profiles
        XCTAssertEqual(entries.map(\.health), [.available, .unavailable, .unchecked, .disabled, .available, .exhausted, .available])
        XCTAssertEqual(entries.map(\.section), [.gateway, .gateway, .gateway, .gateway, .subscription, .subscription, .other])
        XCTAssertEqual(entries.filter { ProfileFilter.attention.includes($0, search: "OPUS") }.count, 2)
        XCTAssertEqual(entries.filter { ProfileFilter.unchecked.includes($0, search: " lab ") }.count, 1)
        XCTAssertEqual(entries.filter { ProfileFilter.disabled.includes($0, search: "") }.count, 1)
        var entry = entries[2]
        var draft = ProfileDraft(editing: entry)
        draft.model = "unsaved"
        entry.lastSuccessAt = "2026-12-15T10:12:00Z"
        XCTAssertEqual(ProfileDraft.sync(draft: draft, stored: entry), .none)
        XCTAssertEqual(entry.health, .available)
        entry.authMode = "native"
        XCTAssertEqual(entry.section, .other)
        entry.disabled = true
        entry.available = false
        XCTAssertEqual(entry.health, .disabled)
    }

    func testStatusOverviewOffscreen() throws {
        let model = ProfilesModel(testingSnapshot: try fixture())
        let size = NSSize(width: SettingsLayout.width, height: SettingsLayout.height - 56)
        for scheme in [ColorScheme.light, .dark] {
            let host = NSHostingView(rootView: ProfileOverview(profiles: model, selection: .constant("claude-backup")) { _ in }
                .font(.system(size: 12)).environment(\.colorScheme, scheme)
                .background(Color(nsColor: .windowBackgroundColor))
                .frame(width: size.width, height: size.height))
            host.appearance = NSAppearance(named: scheme == .light ? .aqua : .darkAqua)
            host.frame = NSRect(origin: .zero, size: size)
            host.layoutSubtreeIfNeeded()
            XCTAssertLessThanOrEqual(host.fittingSize.width, size.width + 1)
            XCTAssertLessThanOrEqual(host.fittingSize.height, size.height + 1)
            let bitmap = try XCTUnwrap(host.bitmapImageRepForCachingDisplay(in: host.bounds))
            host.cacheDisplay(in: host.bounds, to: bitmap)
            let data = try XCTUnwrap(bitmap.representation(using: .png, properties: [:]))
            XCTAssertGreaterThan(data.count, 1000)
            if let dir = ProcessInfo.processInfo.environment["OFFLOAD_PANEL_RENDER_DIR"] {
                let url = URL(fileURLWithPath: dir)
                try FileManager.default.createDirectory(at: url, withIntermediateDirectories: true)
                try data.write(to: url.appendingPathComponent("profile-overview-\(scheme == .light ? "light" : "dark").png"))
            }
        }
    }
}
