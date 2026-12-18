import Foundation
import XCTest
@testable import OffloadMonitor

/// Synthetic catalogs only. These tests never open a window.
final class AccountModelSettingsTests: XCTestCase {
    private typealias Model = AccountModelCatalog.Model
    private typealias List = AccountModelList

    private func decode(_ json: String) throws -> AccountModelCatalog {
        try JSONDecoder().decode(AccountModelCatalog.self, from: Data(json.utf8))
    }

    private func ids(_ models: [Model]) -> [String] { models.map(\.id) }

    func testCatalogFromOlderCLIDecodesWithoutMetadata() throws {
        let catalog = try decode("""
        {"id":"gateway:a","name":"a","status":"ok","allowed_model_ids":[],
         "models":[{"id":"claude:a","name":"A","raw_model_id":"a"}]}
        """)
        XCTAssertEqual(catalog.allowedModelIDs, [])
        XCTAssertNil(catalog.maxAllowedModels)
        XCTAssertNil(catalog.models[0].releasedAt)
        XCTAssertFalse(catalog.models[0].isDefault)
    }

    func testCatalogMetadataDecodesAndBadValuesAreIgnored() throws {
        let catalog = try decode("""
        {"id":"x","name":"x","status":"ok","allowed_model_ids":["claude:a"],"max_allowed_models":2000,
         "models":[
          {"id":"claude:a","name":"A","released_at":1747180800,"is_default":true},
          {"id":"claude:b","name":"B","released_at":"2025-05-14","is_default":"yes"},
          {"id":"claude:c","name":"C","released_at":0},
          {"id":"claude:d","name":"D","released_at":-5,"is_default":null},
          {"id":"claude:e","name":"E","released_at":1.5e9}]}
        """)
        let byID = Dictionary(uniqueKeysWithValues: catalog.models.map { ($0.id, $0) })
        XCTAssertEqual(catalog.maxAllowedModels, 2_000)
        XCTAssertEqual(byID["claude:a"]?.releasedAt, 1_747_180_800)
        XCTAssertEqual(byID["claude:a"]?.isDefault, true)
        for id in ["claude:b", "claude:c", "claude:d"] {
            XCTAssertNil(byID[id]?.releasedAt, id)
            XCTAssertEqual(byID[id]?.isDefault, false, id)
        }
        XCTAssertEqual(catalog.models.count, 5)
    }

    func testSearchRequiresEveryWordInNameOrID() {
        let rows = [
            Model(id: "claude:opus-5-5", name: "Claude Opus 5.5"),
            Model(id: "claude:sonnet-5-5", name: "Claude Sonnet 5.5"),
            Model(id: "codex:gpt-5", name: "GPT-5"),
        ]
        func found(_ filter: String) -> [String] { ids(List.visible(rows, filter: filter, sort: .name)) }
        XCTAssertEqual(found("").count, 3)
        XCTAssertEqual(found("  \t\n ").count, 3)
        XCTAssertEqual(found("OPUS"), ["claude:opus-5-5"])
        // One word matches the name and the other only the ID.
        XCTAssertEqual(found("sonnet  claude:"), ["claude:sonnet-5-5"])
        XCTAssertEqual(found("claude 5.5").count, 2)
        XCTAssertEqual(found("opus sonnet"), [])
        XCTAssertEqual(found("gpt\n5"), ["codex:gpt-5"])
    }

    func testBulkSelectionActsOnVisibleResultsAndKeepsHiddenChoices() {
        let rows = [Model(id: "a", name: "Alpha"), Model(id: "b", name: "Beta"), Model(id: "c", name: "Alpine")]
        let visible = List.visible(rows, filter: "alp", sort: .name)
        XCTAssertEqual(ids(visible), ["a", "c"])
        XCTAssertEqual(List.selectingAll(["b"], visible: visible), ["a", "b", "c"])
        XCTAssertEqual(List.deselecting(["a", "b", "c"], visible: visible), ["b"])
        XCTAssertEqual(List.deselecting(["b"], visible: []), ["b"])
        XCTAssertEqual(List.selectingAll([], visible: []), [])
        XCTAssertEqual(List.selectAllTitle(filtering: false), "全选")
        XCTAssertEqual(List.deselectTitle(filtering: false), "取消全选")
        XCTAssertEqual(List.selectAllTitle(filtering: true), "全选结果")
        XCTAssertEqual(List.deselectTitle(filtering: true), "取消勾选结果")
    }

    func testSelectedIDsMissingFromTheCatalogStayListed() {
        let rows = List.rows([Model(id: "a", name: "A")], allowed: ["a", "gone"])
        XCTAssertEqual(ids(rows), ["a", "gone"])
        XCTAssertEqual(rows[1].name, "gone · 目录暂未列出")
        XCTAssertEqual(List.selectingAll([], visible: List.visible(rows, filter: "gone", sort: .name)), ["gone"])
    }

    func testNameSortIsStableForEqualNames() {
        let rows = [Model(id: "z", name: "Same"), Model(id: "b", name: "Same"), Model(id: "m", name: "Alpha"),
                    Model(id: "a", name: "same")]
        let expected = ["m", "a", "b", "z"]
        XCTAssertEqual(ids(List.visible(rows, filter: "", sort: .name)), expected)
        XCTAssertEqual(ids(List.visible(rows.reversed(), filter: "", sort: .name)), expected)
    }

    func testNewestSortPutsUnknownLastAndBreaksSameDateTies() {
        let day: Int64 = 1_747_180_800  // 2025-05-14T00:00:00Z
        let rows = [
            Model(id: "unknown-b", name: "Unknown B"),
            Model(id: "old", name: "Old", releasedAt: day - 90 * 86_400),
            Model(id: "same-2", name: "Same", releasedAt: day + 3_600),
            Model(id: "new", name: "New", releasedAt: day + 2 * 86_400),
            Model(id: "same-1", name: "Same", releasedAt: day + 80_000),
            Model(id: "zeta", name: "Zeta", releasedAt: day),
            Model(id: "unknown-a", name: "Unknown A", releasedAt: 0),
            Model(id: "alpha", name: "Alpha", releasedAt: day),
        ]
        let expected = ["new", "same-1", "same-2", "alpha", "zeta", "old", "unknown-a", "unknown-b"]
        XCTAssertEqual(ids(List.visible(rows, filter: "", sort: .newest)), expected)
        XCTAssertEqual(ids(List.visible(rows.reversed(), filter: "", sort: .newest)), expected)
        XCTAssertEqual(ids(List.visible(rows, filter: "same", sort: .newest)), ["same-1", "same-2"])
    }

    func testDefaultShortcutNeedsExactlyOneCatalogDefault() {
        XCTAssertNil(List.catalogDefault([]))
        XCTAssertNil(List.catalogDefault([Model(id: "a", name: "A"), Model(id: "b", name: "B")]))
        XCTAssertNil(List.catalogDefault([Model(id: "a", name: "A", isDefault: true), Model(id: "b", name: "B", isDefault: true)]))
        XCTAssertEqual(List.catalogDefault([Model(id: "a", name: "A"), Model(id: "b", name: "B", isDefault: true)]), "b")
    }
}
