import AppKit
import SwiftUI
import XCTest
@testable import OffloadMonitor

/// Synthetic data only. No gateway, no desktop input; renders are offscreen.
enum CatalogFixtures {
    static let json = """
    {"schema_version":1,
     "models":[
       {"id":"claude:opus-4","name":"Opus 4","raw_model_id":"opus-4","backend":"claude","providers":3,"available":2,"extra":true},
       {"id":"codex:gpt-5","name":"GPT-5","raw_model_id":"gpt-5","backend":"codex","providers":1,"available":0},
       {"id":"agy:opus-4","name":"Opus 4","raw_model_id":"opus-4","backend":"agy","providers":2,"available":2}],
     "providers":[{"backend":"claude","name":"work","status":"ready"}]}
    """

    static func entry(_ id: String, name: String? = nil, providers: Int = 1, available: Int = 1) -> ModelCatalogEntry {
        let parts = id.split(separator: ":", maxSplits: 1).map(String.init)
        return ModelCatalogEntry(id: id, name: name ?? parts[1], rawModelID: parts[1], backend: parts[0],
                                 providers: providers, available: available)
    }
}

/// A loader whose calls stay open until the test answers them.
final class GatedLoader: @unchecked Sendable {
    private let lock = NSLock()
    private var pending: [(refresh: Bool, resume: (Result<[ModelCatalogEntry], Error>) -> Void)] = []
    var refreshFlags: [Bool] { lock.lock(); defer { lock.unlock() }; return pending.map(\.refresh) }

    var loader: ModelCatalogModel.Loader {
        { [self] refresh in
            try await withCheckedThrowingContinuation { cont in
                lock.lock(); defer { lock.unlock() }
                pending.append((refresh, { cont.resume(with: $0) }))
            }
        }
    }

    func answer(_ index: Int, _ result: Result<[ModelCatalogEntry], Error>) {
        lock.lock(); let call = pending[index]; lock.unlock()
        call.resume(result)
    }

    @MainActor func waitForCalls(_ count: Int, file: StaticString = #filePath, line: UInt = #line) async {
        for _ in 0..<2000 where refreshFlags.count < count { await Task.yield(); try? await Task.sleep(nanoseconds: 1_000_000) }
        XCTAssertEqual(refreshFlags.count, count, file: file, line: line)
    }
}

final class ModelCatalogDecodeTests: XCTestCase {
    func testDecodesModelsInBackendOrderAndIgnoresProviders() throws {
        let list = try ModelCatalog.decode(Data(CatalogFixtures.json.utf8))
        XCTAssertEqual(list.map(\.id), ["claude:opus-4", "codex:gpt-5", "agy:opus-4"])
        XCTAssertEqual(list[0], ModelCatalogEntry(id: "claude:opus-4", name: "Opus 4", rawModelID: "opus-4",
                                                  backend: "claude", providers: 3, available: 2))
        XCTAssertFalse(list[1].isAvailable)
    }

    func testEmptyAndNullModelsAreAnEmptyCatalog() throws {
        XCTAssertEqual(try ModelCatalog.decode(Data(#"{"schema_version":1,"models":[]}"#.utf8)), [])
        XCTAssertEqual(try ModelCatalog.decode(Data(#"{"schema_version":1,"models":null,"providers":null}"#.utf8)), [])
    }

    func testRejectsOtherSchemaAndMalformedDocuments() {
        XCTAssertThrowsError(try ModelCatalog.decode(Data(#"{"schema_version":2,"models":[]}"#.utf8))) {
            XCTAssertEqual($0 as? ModelCatalogError, .unsupportedSchema)
        }
        XCTAssertThrowsError(try ModelCatalog.decode(Data(#"{"models":[]}"#.utf8))) {
            XCTAssertEqual($0 as? ModelCatalogError, .unsupportedSchema)
        }
        XCTAssertThrowsError(try ModelCatalog.decode(Data(#"{"schema_version":1}"#.utf8))) {
            XCTAssertEqual($0 as? ModelCatalogError, .malformed)
        }
        XCTAssertThrowsError(try ModelCatalog.decode(Data("not json".utf8))) {
            XCTAssertEqual($0 as? ModelCatalogError, .malformed)
        }
        XCTAssertThrowsError(try ModelCatalog.decode(Data(#"{"schema_version":1,"models":[{"name":"x"}]}"#.utf8))) {
            XCTAssertEqual($0 as? ModelCatalogError, .malformed)
        }
    }

    func testMissingFieldsFailSafeAndDuplicatesAreDropped() throws {
        let data = Data(#"{"schema_version":1,"models":[{"id":"claude:a"},{"id":"claude:a","available":5},{"id":"","name":"x"},{"id":"codex:b","name":" ","providers":-2,"available":-1}]}"#.utf8)
        let list = try ModelCatalog.decode(data)
        XCTAssertEqual(list.map(\.id), ["claude:a", "codex:b"])
        XCTAssertEqual(list[0].name, "a", "missing name falls back to the raw id")
        XCTAssertEqual(list[0].backend, "claude")
        XCTAssertEqual(list[0].available, 0, "unknown availability is never selectable")
        XCTAssertEqual(list[1].name, "b")
        XCTAssertEqual(list[1].providers, 0)
        XCTAssertEqual(list[1].available, 0)
    }
}

final class ModelCatalogChoiceTests: XCTestCase {
    private let entries = [CatalogFixtures.entry("claude:opus-4", name: "Opus 4", providers: 3, available: 2),
                           CatalogFixtures.entry("codex:gpt-5", providers: 1, available: 0),
                           CatalogFixtures.entry("agy:opus-4", name: "Opus 4", providers: 2, available: 2)]

    private func make(_ selection: String, allowsEmpty: Bool = false, loaded: Bool = true,
                      entries: [ModelCatalogEntry]? = nil) -> [ModelCatalogChoice] {
        ModelCatalogChoice.make(entries: entries ?? self.entries, selection: selection, placeholder: "跟随默认",
                                allowsEmpty: allowsEmpty, catalogLoaded: loaded)
    }

    func testTitlesShowAccountCountsAndDisambiguateSameNames() {
        let rows = make("claude:opus-4")
        XCTAssertEqual(rows.map(\.title), ["Opus 4 · claude · 2/3 账号可用", "gpt-5 · 暂无可用账号（共 1）", "Opus 4 · agy · 2/2 账号可用"])
        XCTAssertEqual(CatalogFixtures.entry("codex:x", providers: 0, available: 0).title(showsBackend: false), "x · 无账号")
    }

    func testOnlyAvailableModelsAreSelectableAndOrderIsTheBackendOrder() {
        let rows = make("claude:opus-4")
        XCTAssertEqual(rows.map(\.value), ["claude:opus-4", "codex:gpt-5", "agy:opus-4"])
        XCTAssertEqual(rows.map(\.isSelectable), [true, false, true])
        XCTAssertTrue(ModelCatalogChoice.accepts("agy:opus-4", current: "claude:opus-4", in: rows))
        XCTAssertFalse(ModelCatalogChoice.accepts("codex:gpt-5", current: "claude:opus-4", in: rows))
        XCTAssertFalse(ModelCatalogChoice.accepts("typed:free-text", current: "claude:opus-4", in: rows))
        XCTAssertFalse(ModelCatalogChoice.accepts("", current: "claude:opus-4", in: rows), "no inheritance row")
    }

    func testStoredUnavailableSelectionStaysDisplayedButIsNotANewChoice() {
        let rows = make("codex:gpt-5")
        XCTAssertEqual(rows.first { $0.value == "codex:gpt-5" }?.kind, .unavailable)
        XCTAssertEqual(rows.count, 3, "no extra row for a listed model")
        XCTAssertTrue(ModelCatalogChoice.accepts("codex:gpt-5", current: "codex:gpt-5", in: rows), "keeping the value is allowed")
        XCTAssertFalse(ModelCatalogChoice.accepts("codex:gpt-5", current: "claude:opus-4", in: rows))
    }

    func testSavedDottedModelUsesTheSameCountedRowAsTheCanonicalID() throws {
        let catalog = Data("""
        {"schema_version":1,"models":[
          {"id":"claude:claude-opus-5-5","name":"Claude Opus 5.5","providers":2,"available":1,
           "legacy_alias":"claude-opus-5.5"}
        ]}
        """.utf8)
        let entries = try ModelCatalog.decode(catalog)
        for id in ["claude:claude-opus-5-5", "claude:claude-opus-5.5", "claude-opus-5.5"] {
            let rows = make(id, entries: entries)
            XCTAssertEqual(rows, [ModelCatalogChoice(value: id, title: "Claude Opus 5.5 · 1/2 账号可用", kind: .available)])
        }
    }

    func testLegacyUnknownSelectionIsPreservedAsCurrentRow() {
        let rows = make("legacy-profile")
        XCTAssertEqual(rows.first, ModelCatalogChoice(value: "legacy-profile", title: "legacy-profile · 当前配置（目录中没有）", kind: .current))
        XCTAssertFalse(rows[0].isSelectable)
        XCTAssertEqual(rows.count, 4)
        XCTAssertEqual(make("legacy-profile", loaded: false).first?.title, "legacy-profile · 当前配置", "no claim before a list exists")
        XCTAssertEqual(make("legacy-profile", entries: []).map(\.value), ["legacy-profile"])
    }

    func testEmptySelectionIsSelectableOnlyWhenInheritanceIsSupported() {
        let inherit = make("", allowsEmpty: true)
        XCTAssertEqual(inherit.first, ModelCatalogChoice(value: "", title: "跟随默认", kind: .inherit))
        XCTAssertTrue(inherit[0].isSelectable)
        XCTAssertTrue(ModelCatalogChoice.accepts("", current: "claude:opus-4", in: make("claude:opus-4", allowsEmpty: true)))

        let prompt = make("", allowsEmpty: false)
        XCTAssertEqual(prompt.first, ModelCatalogChoice(value: "", title: "跟随默认", kind: .prompt))
        XCTAssertFalse(prompt[0].isSelectable)
        XCTAssertEqual(prompt.count, 4)
        XCTAssertEqual(make("", allowsEmpty: true, entries: []).map(\.value), [""], "empty catalog still shows the current value")
    }

    func testEveryChoiceHasAUniqueTagSoTheMenuAlwaysMatchesTheSelection() {
        for selection in ["", "claude:opus-4", "codex:gpt-5", "legacy"] {
            for allowsEmpty in [false, true] {
                let values = make(selection, allowsEmpty: allowsEmpty).map(\.value)
                XCTAssertEqual(Set(values).count, values.count)
                XCTAssertTrue(values.contains(selection), "selection \(selection) needs a tag")
            }
        }
    }
}

@MainActor
final class ModelCatalogModelTests: XCTestCase {
    private func a() -> [ModelCatalogEntry] { [CatalogFixtures.entry("claude:a")] }
    private func b() -> [ModelCatalogEntry] { [CatalogFixtures.entry("claude:b"), CatalogFixtures.entry("codex:c", available: 0)] }

    func testLoadingEmptyAndNoneAvailableAreDistinct() async {
        let gate = GatedLoader()
        let model = ModelCatalogModel(loader: gate.loader)
        XCTAssertEqual(model.status, .idle)
        model.loadIfNeeded()
        XCTAssertEqual(model.status, .loading)
        await gate.waitForCalls(1)
        gate.answer(0, .success([]))
        await model.load()
        XCTAssertEqual(model.status, .empty)
        XCTAssertTrue(model.hasLoaded)

        let next = model.start(refresh: true)
        await gate.waitForCalls(2)
        XCTAssertEqual(model.status, .refreshing)
        gate.answer(1, .success([CatalogFixtures.entry("codex:x", available: 0)]))
        await next.value
        XCTAssertEqual(model.status, .noneAvailable)
    }

    func testFirstFailureIsAnErrorNotEmptyAndNeverShowsRawDetails() async {
        let model = ModelCatalogModel(loader: { _ in throw CLIError.failed("secret-token stderr") })
        await model.load()
        XCTAssertEqual(model.status, .failed("无法读取模型列表，请稍后重试。"))
        XCTAssertFalse(model.hasLoaded)
        XCTAssertTrue(model.entries.isEmpty)
        XCTAssertEqual(ModelCatalogModel.safeMessage(CLIError.timedOut), "读取模型列表超时，请稍后重试。")
        XCTAssertEqual(ModelCatalogModel.safeMessage(ModelCatalogError.unsupportedSchema), "模型列表格式异常，请确认 App 与 CLI 版本一致。")
        let missing = ModelCatalogModel(cli: nil)
        XCTAssertEqual(missing.status, .failed("未找到 offload 命令，无法读取模型列表。"))
        XCTAssertFalse(missing.canLoad)
    }

    func testLastSuccessfulListSurvivesARefreshAndAFailedRefresh() async {
        let gate = GatedLoader()
        let model = ModelCatalogModel(loader: gate.loader)
        let first = model.start()
        await gate.waitForCalls(1)
        gate.answer(0, .success(a()))
        await first.value
        XCTAssertEqual(model.entries, a())

        let refresh = model.start(refresh: true)
        await gate.waitForCalls(2)
        XCTAssertEqual(model.entries, a(), "list stays visible while refreshing")
        XCTAssertEqual(gate.refreshFlags, [false, true])
        gate.answer(1, .failure(CLIError.timedOut))
        await refresh.value
        XCTAssertEqual(model.entries, a())
        XCTAssertEqual(model.status, .refreshFailed("读取模型列表超时，请稍后重试。"))
        XCTAssertEqual(model.status.message, "刷新失败，仍显示上次列表。读取模型列表超时，请稍后重试。")

        let again = model.start(refresh: true)
        await gate.waitForCalls(3)
        gate.answer(2, .success(b()))
        await again.value
        XCTAssertEqual(model.entries, b())
        XCTAssertNil(model.lastError)
        XCTAssertEqual(model.status, .ready)
    }

    func testStaleAnswerFromACancelledLoadIsDiscarded() async {
        let gate = GatedLoader()
        let model = ModelCatalogModel(loader: gate.loader)
        let old = model.start()
        await gate.waitForCalls(1)
        let new = model.start(refresh: true)
        XCTAssertNotEqual(old, new, "a refresh replaces a plain load")
        await gate.waitForCalls(2)

        gate.answer(1, .success(b()))
        await new.value
        XCTAssertEqual(model.entries, b())
        gate.answer(0, .success(a())) // the obsolete load answers late
        await old.value
        XCTAssertEqual(model.entries, b(), "late answer must not overwrite the newer list")
        XCTAssertFalse(model.isLoading)

        let failing = GatedLoader()
        let other = ModelCatalogModel(loader: failing.loader)
        let first = other.start()
        await failing.waitForCalls(1)
        let second = other.start(refresh: true)
        await failing.waitForCalls(2)
        failing.answer(0, .failure(CLIError.timedOut)) // obsolete failure must not show
        await first.value
        XCTAssertNil(other.lastError)
        XCTAssertTrue(other.isLoading)
        failing.answer(1, .success(a()))
        await second.value
        XCTAssertEqual(other.entries, a())
    }

    func testRequestsJoinTheLoadThatAlreadyCoversThem() async {
        let gate = GatedLoader()
        let model = ModelCatalogModel(loader: gate.loader)
        let first = model.start()
        XCTAssertEqual(model.start(), first, "plain load joins a plain load")
        model.loadIfNeeded()
        await gate.waitForCalls(1)
        let refresh = model.start(refresh: true)
        await gate.waitForCalls(2)
        XCTAssertEqual(model.start(refresh: true), refresh, "refresh joins a refresh")
        XCTAssertEqual(model.start(), refresh, "plain load joins a refresh")
        XCTAssertEqual(gate.refreshFlags, [false, true])
        gate.answer(1, .success(a()))
        await refresh.value
        gate.answer(0, .success(b()))
        await first.value
        model.loadIfNeeded()
        XCTAssertFalse(model.isLoading, "an already loaded catalog is not reloaded implicitly")
        XCTAssertEqual(gate.refreshFlags.count, 2)
    }

    func testCancelStopsTheLoadAndKeepsTheList() async {
        let gate = GatedLoader()
        let model = ModelCatalogModel(loader: gate.loader)
        let first = model.start()
        await gate.waitForCalls(1)
        gate.answer(0, .success(a()))
        await first.value
        let refresh = model.start(refresh: true)
        await gate.waitForCalls(2)
        model.cancel()
        XCTAssertFalse(model.isLoading)
        gate.answer(1, .success(b()))
        await refresh.value
        XCTAssertEqual(model.entries, a())
        XCTAssertEqual(model.status, .ready)
    }

    func testCLIArgumentsAndTimeout() {
        XCTAssertEqual(ModelCatalogModel.arguments(refresh: false), ["models", "--json"])
        XCTAssertEqual(ModelCatalogModel.arguments(refresh: true), ["models", "--json", "--refresh"])
        XCTAssertEqual(ModelCatalogModel.loadTimeout, 60)
    }

    func testRealCLIProcessPassesRefreshAndDecodesWithoutLeakingStderr() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("model-catalog-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let exe = dir.appendingPathComponent("offload")
        let script = """
        #!/bin/sh
        echo "$*" >> '\(dir.path)/argv.log'
        if [ "$1 $2" = "models --json" ] && [ "$3" != "--bad" ]; then
          cat <<'JSON'
        \(CatalogFixtures.json)
        JSON
          exit 0
        fi
        echo "offload: secret-token" >&2
        exit 3
        """
        try script.write(to: exe, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: exe.path)
        let cli = OffloadCLI(executable: exe, timeout: 5)

        let model = ModelCatalogModel(cli: cli)
        model.loadIfNeeded()
        await model.load()
        XCTAssertEqual(model.entries.map(\.id), ["claude:opus-4", "codex:gpt-5", "agy:opus-4"])
        await model.load(refresh: true)
        let log = try String(contentsOf: dir.appendingPathComponent("argv.log"), encoding: .utf8)
        XCTAssertEqual(log.split(separator: "\n").map(String.init), ["models --json", "models --json --refresh"])

        try "#!/bin/sh\necho 'offload: secret-token' >&2\nexit 3\n".write(to: exe, atomically: true, encoding: .utf8)
        await model.load(refresh: true)
        XCTAssertEqual(model.status, .refreshFailed("无法读取模型列表，请稍后重试。"))
        XCTAssertEqual(model.entries.count, 3, "failed refresh keeps the last list")
        XCTAssertFalse(model.status.message?.contains("secret-token") ?? true)
    }

    func testPickerRendersOffscreenInEveryStateWithinTheSettingsWidth() throws {
        let long = String(repeating: "very-long-model-name-", count: 6)
        let list = [CatalogFixtures.entry("claude:opus-4", name: "Opus 4", providers: 3, available: 2),
                    CatalogFixtures.entry("codex:gpt-5", providers: 1, available: 0),
                    CatalogFixtures.entry("agy:\(long)", name: long, providers: 2, available: 2)]
        let states: [(String, ModelCatalogModel, String, Bool)] = [
            ("loaded", ModelCatalogModel(testingEntries: list), "claude:opus-4", false),
            ("unavailable-stored", ModelCatalogModel(testingEntries: list), "codex:gpt-5", false),
            ("legacy", ModelCatalogModel(testingEntries: list), "old-profile", false),
            ("inherit", ModelCatalogModel(testingEntries: list), "", true),
            ("loading", ModelCatalogModel(testingEntries: nil, loading: true), "", false),
            ("refreshing", ModelCatalogModel(testingEntries: list, loading: true), "claude:opus-4", false),
            ("empty", ModelCatalogModel(testingEntries: []), "", false),
            ("failed", ModelCatalogModel(testingEntries: nil, error: ModelCatalogModel.safeMessage(CLIError.timedOut)), "old-profile", false),
        ]
        for (name, model, selection, inherit) in states {
            for scheme in [ColorScheme.light, .dark] {
                var value = selection
                let binding = Binding(get: { value }, set: { value = $0 })
                let host = NSHostingView(rootView: ModelCatalogPicker(model: model, selection: binding, label: "默认模型",
                                                                      placeholder: "跟随默认", allowsEmpty: inherit)
                    .font(.system(size: 12)).padding(8).frame(width: 360)
                    .background(Color(nsColor: .windowBackgroundColor)).environment(\.colorScheme, scheme))
                host.appearance = NSAppearance(named: scheme == .light ? .aqua : .darkAqua)
                host.frame = NSRect(x: 0, y: 0, width: 360, height: 80)
                host.layoutSubtreeIfNeeded()
                XCTAssertLessThanOrEqual(host.fittingSize.width, 361, name)
                XCTAssertLessThanOrEqual(host.fittingSize.height, 80, name)
                host.displayIfNeeded()
                let bitmap = try XCTUnwrap(host.bitmapImageRepForCachingDisplay(in: host.bounds))
                host.cacheDisplay(in: host.bounds, to: bitmap)
                XCTAssertGreaterThan(try XCTUnwrap(bitmap.representation(using: .png, properties: [:])).count, 500, name)
                XCTAssertEqual(value, selection, "rendering never writes the selection")
            }
        }
    }
}
