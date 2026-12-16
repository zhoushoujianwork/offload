import AppKit
import XCTest
@testable import OffloadMonitor

final class HoverMenuTests: XCTestCase {
    func testPreviewAndInteractiveLifetime() {
        XCTAssertEqual(MenuPresentation.preview.pointerLeft, .closed)
        XCTAssertEqual(MenuPresentation.preview.clicked, .overview)
        XCTAssertEqual(MenuPresentation.closed.clicked, .overview)
        XCTAssertEqual(MenuPresentation.overview.pointerLeft, .overview)
        XCTAssertEqual(MenuPresentation.settings.pointerLeft, .settings)
        XCTAssertEqual(MenuPresentation.settings.escape, .overview)
        XCTAssertEqual(MenuPresentation.overview.escape, .closed)
        XCTAssertEqual(MenuPresentation.settings.clicked, .closed)
        XCTAssertEqual(MenuPresentation.overview.clicked, .closed)
    }

    func testTopEdgeStaysAnchoredAcrossPages() {
        let screen = NSRect(x: -1440, y: 120, width: 1440, height: 860)
        for x in [-1438, -780, -75] {
            let button = NSRect(x: CGFloat(x), y: screen.maxY, width: 74, height: 24)
            let before = MenuPresentation.overview.frame(anchor: button, visible: screen)
            let after = MenuPresentation.settings.frame(anchor: button, visible: screen)
            XCTAssertEqual(before.maxY, after.maxY)
            XCTAssertLessThan(after.maxY, button.minY)
            XCTAssertTrue(screen.contains(before))
            XCTAssertTrue(screen.contains(after))
            XCTAssertEqual(before.size, MenuPresentation.overview.size)
            XCTAssertEqual(after.size, MenuPresentation.settings.size)
        }
    }

    func testCompactScreenClipsViewportOnly() {
        let screen = NSRect(x: 240, y: -720, width: 540, height: 580)
        let button = NSRect(x: 656, y: screen.maxY, width: 74, height: 24)
        let frame = MenuPresentation.settings.frame(anchor: button, visible: screen)
        XCTAssertTrue(screen.contains(frame))
        XCTAssertLessThan(frame.height, SettingsLayout.height)
        XCTAssertLessThan(frame.width, SettingsLayout.width)
    }
}
