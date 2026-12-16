import Foundation
import SwiftUI
import XCTest
@testable import OffloadMonitor

/// A cached quota is shown as the last successful value with its update time. Only a confirmed
/// exhausted status or a disabled profile warns.
final class QuotaDisplayTests: XCTestCase {
    private var calendar: Calendar {
        var c = Calendar(identifier: .gregorian)
        c.timeZone = TimeZone(secondsFromGMT: 8 * 3600)!
        return c
    }
    // 2026-12-16 13:00 in UTC+8.
    private let now = Date(timeIntervalSince1970: 1_797_397_200)

    private func quota(_ json: String) throws -> ProfileQuota {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        return try decoder.decode(ProfileQuota.self, from: Data(json.utf8))
    }

    private func agy(_ quota: ProfileQuota?, name: String = "agy-gemini") -> ProfileEntry {
        var entry = ProfileEntry(name: name, backend: "agy", baseUrl: "", baseUrlRedacted: false, model: "gemini",
                                 endpoint: "", reasoningEffort: "", serviceTier: "", authMode: "native")
        entry.quota = quota
        return entry
    }

    private let forbidden = ["待刷新", "过期", "stale", "Stale"]

    private func assertNeutral(_ text: String, file: StaticString = #filePath, line: UInt = #line) {
        for word in forbidden { XCTAssertFalse(text.contains(word), "\(text) contains \(word)", file: file, line: line) }
    }

    func testStaleKeepsLastSuccessfulValueFromOldAndNewCaches() throws {
        // Old cache: a summary fraction and no windows or update time.
        let old = try quota(#"{"status":"stale","remaining_fraction":0.42}"#)
        XCTAssertEqual(old.display, .remaining(0.42))
        XCTAssertEqual(old.summary, "42% remaining")
        XCTAssertEqual(old.remainingText, "42% 剩余")
        XCTAssertNil(old.updatedText(now: now, calendar: calendar))
        XCTAssertEqual(old.noteText(now: now, calendar: calendar), "42% 剩余")

        // New cache: windows plus an update time. The lowest valid window wins when the summary is missing.
        let new = try quota("""
        {"status":"stale","group":"g","updated_at":"2026-12-16T02:12:00Z","buckets":[
          {"id":"a","window":"5h","remaining_fraction":0.6,"reset_time":"2026-12-16T05:00:00Z"},
          {"id":"b","window":"7d","remaining_fraction":0.25,"reset_time":"2026-12-20T05:00:00Z"},
          {"id":"c","window":"?","remaining_fraction":1.4,"reset_time":"2026-12-20T05:00:00Z"}]}
        """)
        XCTAssertEqual(new.knownFraction, 0.25)
        XCTAssertEqual(new.noteText(now: now, calendar: calendar), "25% 剩余 · 10:12 更新")

        // The same data under a fresh status reads identically.
        var fresh = new
        fresh.status = "available"
        XCTAssertEqual(fresh.display, new.display)
        XCTAssertEqual(fresh.noteText(now: now, calendar: calendar), new.noteText(now: now, calendar: calendar))
    }

    func testCachedZeroIsKeptAndMissingValueIsUnknown() throws {
        let zero = try quota(#"{"status":"stale","remaining_fraction":0,"updated_at":"2026-12-16T02:12:00Z"}"#)
        XCTAssertEqual(zero.display, .remaining(0))
        XCTAssertEqual(zero.remainingText, "0% 剩余")
        XCTAssertEqual(agy(zero).health, .zero)
        XCTAssertFalse(ProfileFilter.attention.includes(agy(zero), search: ""))
        XCTAssertEqual(agy(zero).statusNote, zero.noteText())
        XCTAssertTrue(agy(zero).statusNote.hasPrefix("0% 剩余 · ") && agy(zero).statusNote.hasSuffix(" 更新"))

        let none = try quota(#"{"status":"stale"}"#)
        XCTAssertEqual(none.display, .unknown)
        XCTAssertEqual(none.remainingText, "额度未知")
        XCTAssertEqual(agy(none).health, .unknown)
        XCTAssertEqual(agy(none).statusNote, "额度未知")
        let invalid = try quota(#"{"status":"stale","remaining_fraction":1.5,"buckets":[{"id":"a","window":"w"}]}"#)
        XCTAssertEqual(invalid.display, .unknown)
        XCTAssertEqual(agy(nil).statusNote, "尚无额度数据")
    }

    func testStaleWordingAndWarningsAreGone() throws {
        let cached = try quota(#"{"status":"stale","remaining_fraction":0.42,"updated_at":"2026-12-15T02:12:00Z"}"#)
        let unknown = try quota(#"{"status":"stale"}"#)
        for q in [cached, unknown] {
            let entry = agy(q)
            for text in [q.summary, q.remainingText, q.noteText(now: now, calendar: calendar), entry.health.rawValue,
                         entry.statusNote, ProfilePresentation.pickerTitle(entry), ProfilePresentation.menuTitle(entry, now: now, calendar: calendar)] {
                assertNeutral(text)
            }
            XCTAssertNotEqual(entry.health.tint, .orange)
            XCTAssertFalse(ProfileFilter.attention.includes(entry, search: ""))

            let account = ManagedAccount(backend: "agy", name: "pro", status: "ready", profiles: [entry.name])
            var bound = entry
            bound.account = "pro"
            let summary = try XCTUnwrap(AccountQuotaSummary.forAccount(account, profiles: [bound]))
            assertNeutral(summary.headline)
            assertNeutral(summary.detailLine)
            assertNeutral(summary.items[0].shortLabel)
            XCTAssertNotEqual(summary.tint, .orange)
            XCTAssertNil(AccountOverview.issue([account], profiles: [bound]))
            XCTAssertNil(AccountOverview.issue([], profiles: [entry]))
        }

        var codex = ManagedAccount(backend: "codex", name: "work", status: "ready")
        codex.quota = cached
        let summary = try XCTUnwrap(AccountQuotaSummary.forAccount(codex, profiles: []))
        XCTAssertEqual(summary.headline, "42% 剩余")
        XCTAssertNil(AccountOverview.issue([codex], profiles: []))
    }

    func testPoolSummaryUsesLastKnownValuesAndLatestUpdate() throws {
        let a = try quota(#"{"status":"stale","group":"A","remaining_fraction":0.5,"updated_at":"2026-12-15T02:00:00Z"}"#)
        let b = try quota(#"{"status":"available","group":"B","remaining_fraction":0.3,"updated_at":"2026-12-16T02:12:00Z"}"#)
        let summary = try XCTUnwrap(AccountQuotaSummary.pools([agy(a, name: "one"), agy(b, name: "two")]))
        XCTAssertEqual(summary.lowestRemainingFraction, 0.3)
        XCTAssertEqual(summary.headline, "30% 剩余")
        XCTAssertEqual(summary.items.map(\.shortLabel), ["50% 剩余", "30% 剩余"])
        XCTAssertEqual(summary.updatedText(now: now, calendar: calendar), "10:12")

        let zero = try quota(#"{"status":"stale","group":"Z","remaining_fraction":0}"#)
        let zeroSummary = try XCTUnwrap(AccountQuotaSummary.pools([agy(zero, name: "z")]))
        XCTAssertEqual(zeroSummary.headline, "0% 剩余")
        XCTAssertFalse(zeroSummary.hasExhausted)
        XCTAssertNotEqual(zeroSummary.tint, .orange)

        let unknown = try XCTUnwrap(AccountQuotaSummary.pools([agy(try quota(#"{"status":"stale","group":"U"}"#), name: "u")]))
        XCTAssertEqual(unknown.headline, "额度未知")
        XCTAssertNil(unknown.lowestRemainingFraction)
    }

    func testUpdateTimeIsLocalAndAddsDateAcrossDays() throws {
        let sameDay = try quota(#"{"status":"available","remaining_fraction":0.7,"updated_at":"2026-12-16T02:12:00Z"}"#)
        let fractional = try quota(#"{"status":"available","remaining_fraction":0.7,"updated_at":"2026-12-16T02:12:00.250Z"}"#)
        let yesterday = try quota(#"{"status":"available","remaining_fraction":0.7,"updated_at":"2026-12-15T10:12:00Z"}"#)
        let lastYear = try quota(#"{"status":"stale","remaining_fraction":0.7,"updated_at":"2025-06-01T00:00:00Z"}"#)
        let zeroDate = try quota(#"{"status":"available","remaining_fraction":0.7,"updated_at":"0001-01-01T00:00:00Z"}"#)
        XCTAssertEqual(sameDay.updatedText(now: now, calendar: calendar), "10:12")
        XCTAssertEqual(fractional.updatedText(now: now, calendar: calendar), "10:12")
        XCTAssertEqual(yesterday.updatedText(now: now, calendar: calendar), "12月15日 18:12")
        XCTAssertEqual(lastYear.updatedText(now: now, calendar: calendar), "2025年6月1日 08:00")
        XCTAssertNil(zeroDate.updatedText(now: now, calendar: calendar))
        XCTAssertEqual(yesterday.noteText(now: now, calendar: calendar), "70% 剩余 · 12月15日 18:12 更新")
        // A healthy quota shows its update time too.
        XCTAssertEqual(sameDay.noteText(now: now, calendar: calendar), "70% 剩余 · 10:12 更新")
        XCTAssertEqual(ProfilePresentation.menuTitle(agy(sameDay), now: now, calendar: calendar),
                       "agy-gemini — gemini · 70% remaining · 10:12 更新")
    }

    func testExhaustedAndDisabledStillWarn() throws {
        let exhausted = try quota(#"{"status":"exhausted","remaining_fraction":0,"retry_at":"2026-12-16T09:00:00Z","updated_at":"2026-12-16T02:12:00Z"}"#)
        var entry = agy(exhausted)
        XCTAssertEqual(entry.health, .exhausted)
        XCTAssertEqual(entry.health.tint, .orange)
        XCTAssertTrue(ProfileFilter.attention.includes(entry, search: ""))
        XCTAssertTrue(entry.statusNote.hasSuffix("恢复"))
        XCTAssertEqual(exhausted.display, .exhausted)
        XCTAssertEqual(exhausted.summary, "Quota exhausted")
        XCTAssertEqual(AccountOverview.issue([], profiles: [entry])?.message, "Antigravity 系统账号 · 1 个额度池耗尽")

        let cached = try quota(#"{"status":"stale","remaining_fraction":0.4}"#)
        entry = agy(cached)
        entry.disabled = true
        XCTAssertEqual(entry.health, .disabled)
        XCTAssertNil(AccountOverview.issue([], profiles: [entry]))
        XCTAssertEqual(ProfilePresentation.menuTitle(entry), ProfilePresentation.pickerTitle(entry))
        entry.disabled = false
        entry.available = false
        XCTAssertEqual(entry.health, .unavailable)
        XCTAssertNil(entry.quotaRowNote)
    }
}
