import Foundation
import XCTest
@testable import OffloadMonitor

final class ModelUpdateTests: XCTestCase {
    func testScheduleAndHistory() throws {
        let json = #"{"mode":"family","checked":"2026-12-16T00:00:00.123456789Z","history":[{"from":"a-1","to":"a-2","at":"2026-12-16T00:00:00Z"}]}"#
        var policy = try JSONDecoder().decode(ModelUpdatePolicy.self, from: Data(json.utf8))
        let start = try XCTUnwrap(ModelUpdatePolicy.date(try XCTUnwrap(policy.checked)))
        XCTAssertFalse(policy.due(at: start.addingTimeInterval(21599)))
        XCTAssertTrue(policy.due(at: start.addingTimeInterval(21600)))
        XCTAssertEqual(policy.history?.last?.summary, "已升级  a-1 → a-2")
        policy.mode = "fixed"
        XCTAssertFalse(policy.due(at: .distantFuture))
    }
}
