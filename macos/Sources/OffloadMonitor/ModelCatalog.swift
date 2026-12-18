import Foundation
import SwiftUI

// MARK: - Catalog data

/// One model of `offload models --json`. `id` is `backend:raw` and is the only value a picker stores.
/// The decoder is fail-safe: a missing count becomes 0, so a model with unknown availability is never selectable.
struct ModelCatalogEntry: Equatable, Identifiable, Decodable {
    let id: String
    let name: String
    let rawModelID: String
    let backend: String
    let legacyAlias: String?
    /// Accounts that publish this model.
    let providers: Int
    /// Accounts that can run it now.
    let available: Int

    var isAvailable: Bool { available > 0 }

    init(id: String, name: String, rawModelID: String, backend: String, providers: Int, available: Int, legacyAlias: String? = nil) {
        self.id = id
        self.name = name
        self.rawModelID = rawModelID
        self.backend = backend
        self.legacyAlias = legacyAlias
        self.providers = max(0, providers)
        self.available = max(0, available)
    }

    private enum CodingKeys: String, CodingKey {
        case id, name, backend, providers, available
        case legacyAlias = "legacy_alias"
        case rawModelID = "raw_model_id"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let id = try c.decode(String.self, forKey: .id)
        let split = id.firstIndex(of: ":")
        let idBackend = split.map { String(id[..<$0]) } ?? ""
        let idRaw = split.map { String(id[id.index(after: $0)...]) } ?? id
        let raw = try c.decodeIfPresent(String.self, forKey: .rawModelID) ?? idRaw
        let name = try c.decodeIfPresent(String.self, forKey: .name)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        self.init(id: id,
                  name: name.isEmpty ? (raw.isEmpty ? id : raw) : name,
                  rawModelID: raw,
                  backend: try c.decodeIfPresent(String.self, forKey: .backend) ?? idBackend,
                  providers: try c.decodeIfPresent(Int.self, forKey: .providers) ?? 0,
                  available: try c.decodeIfPresent(Int.self, forKey: .available) ?? 0,
                  legacyAlias: try c.decodeIfPresent(String.self, forKey: .legacyAlias))
    }

    /// Menu text. `showsBackend` is set when another entry has the same name.
    func title(showsBackend: Bool) -> String {
        var head = name
        if showsBackend, !backend.isEmpty { head += " · \(backend)" }
        if available > 0 { return "\(head) · \(available)/\(providers) 账号可用" }
        if providers == 0 { return "\(head) · 无账号" }
        return "\(head) · 暂无可用账号（共 \(providers)）"
    }
}

enum ModelCatalogError: Error, Equatable {
    case unsupportedSchema
    case malformed
}

struct ModelProviderCatalogState: Decodable {
    let id: String?
    let status: String
    let displayName: String?

    enum CodingKeys: String, CodingKey {
        case id, status
        case displayName = "display_name"
    }
}

private struct ModelCatalogContent {
    var entries: [ModelCatalogEntry]
    var providers: [ModelProviderCatalogState] = []
}

enum ModelCatalog {
    static let schemaVersion = 1

    private struct Document: Decodable {
        let schemaVersion: Int?
        let models: [ModelCatalogEntry]?
        let providers: [ModelProviderCatalogState]
        let hasModels: Bool

        private enum CodingKeys: String, CodingKey {
            case schemaVersion = "schema_version"
            case models, providers
        }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            schemaVersion = try c.decodeIfPresent(Int.self, forKey: .schemaVersion)
            hasModels = c.contains(.models)
            models = try c.decodeIfPresent([ModelCatalogEntry].self, forKey: .models) // Go encodes an empty slice as null
            providers = try c.decodeIfPresent([ModelProviderCatalogState].self, forKey: .providers) ?? []
        }
    }

    /// Decodes the `models` array in the order the back end returned it. Entries without an id and repeated ids are dropped
    /// (a picker tag must be unique).
    static func decode(_ data: Data) throws -> [ModelCatalogEntry] {
        try content(data).entries
    }

    fileprivate static func content(_ data: Data) throws -> ModelCatalogContent {
        let document: Document
        do { document = try JSONDecoder().decode(Document.self, from: data) } catch { throw ModelCatalogError.malformed }
        guard document.schemaVersion == schemaVersion else { throw ModelCatalogError.unsupportedSchema }
        guard document.hasModels else { throw ModelCatalogError.malformed }
        var seen = Set<String>()
        let entries = (document.models ?? []).filter { !$0.id.isEmpty && seen.insert($0.id).inserted }
        return ModelCatalogContent(entries: entries, providers: document.providers)
    }
}

// MARK: - Picker choices

/// One row of the picker menu. Only `.inherit` and `.available` rows may be chosen.
struct ModelCatalogChoice: Identifiable, Equatable {
    enum Kind: Equatable {
        /// Empty value that means "follow the default"; shown only when the caller supports inheritance.
        case inherit
        /// Empty value without inheritance: a label for "nothing chosen yet".
        case prompt
        case available
        /// In the catalog but no account can run it now. Kept so a stored value can still be displayed.
        case unavailable
        /// A stored value that the catalog does not list (legacy profile or model name).
        case current
    }

    let value: String
    let title: String
    let kind: Kind

    var id: String { value }
    var isSelectable: Bool { kind == .inherit || kind == .available }

    /// Rows in the back end's order. At most one leading row is added: the placeholder for an empty selection,
    /// or the stored value when it is not in the catalog. The selection is never replaced with a guessed default.
    static func make(entries: [ModelCatalogEntry], selection: String, placeholder: String,
                     allowsEmpty: Bool, catalogLoaded: Bool) -> [ModelCatalogChoice] {
        var names: [String: Int] = [:]
        for entry in entries { names[entry.name, default: 0] += 1 }
        let selectedID = selectedEntryID(in: entries, selection: selection)
        var rows: [ModelCatalogChoice] = []
        if selection.isEmpty {
            rows.append(ModelCatalogChoice(value: "", title: placeholder, kind: allowsEmpty ? .inherit : .prompt))
        } else if selectedID == nil {
            let suffix = catalogLoaded ? "当前配置（目录中没有）" : "当前配置"
            rows.append(ModelCatalogChoice(value: selection, title: "\(selection) · \(suffix)", kind: .current))
        }
        for entry in entries {
            let value = entry.id == selectedID ? selection : entry.id
            rows.append(ModelCatalogChoice(value: value, title: entry.title(showsBackend: names[entry.name, default: 0] > 1),
                                           kind: entry.isAvailable ? .available : .unavailable))
        }
        if allowsEmpty, !selection.isEmpty {
            rows.insert(ModelCatalogChoice(value: "", title: placeholder, kind: .inherit), at: 0)
        }
        return rows
    }

    private static func selectedEntryID(in entries: [ModelCatalogEntry], selection: String) -> String? {
        if entries.contains(where: { $0.id == selection }) { return selection }
        guard let aliasMatch = entries.first(where: { entry in
            guard let alias = entry.legacyAlias else { return false }
            return selection == alias || selection == "\(entry.backend):\(alias)"
        }) else { return nil }
        let rawMatches = entries.filter { $0.rawModelID == selection }
        if rawMatches.isEmpty { return aliasMatch.id }
        return rawMatches.count == 1 ? rawMatches[0].id : nil
    }

    /// A write is allowed when it keeps the current value or picks a selectable row.
    static func accepts(_ value: String, current: String, in choices: [ModelCatalogChoice]) -> Bool {
        value == current || choices.contains { $0.value == value && $0.isSelectable }
    }
}

// MARK: - Status

enum ModelCatalogStatus: Equatable {
    case idle
    case loading
    /// A list is shown while a newer one loads.
    case refreshing
    case ready
    case empty
    /// Models exist but no account can run any of them.
    case noneAvailable
    case failed(String)
    /// The last refresh failed; the previous list is still shown.
    case refreshFailed(String)

    var message: String? {
        switch self {
        case .idle, .ready: return nil
        case .loading: return "正在读取模型列表…"
        case .refreshing: return "正在刷新…"
        case .empty: return "模型目录为空，请先在「账号」中添加账号"
        case .noneAvailable: return "暂无可用账号的模型，请检查「账号」"
        case .failed(let m): return m
        case .refreshFailed(let m): return "刷新失败，仍显示上次列表。\(m)"
        }
    }

    var isFailure: Bool {
        switch self {
        case .failed, .refreshFailed: return true
        default: return false
        }
    }
}

// MARK: - Shared owner

/// Shared owner of the live model list. Create one in the entry point and pass it to every `ModelCatalogPicker`.
/// Only the newest request may publish: a newer request cancels an older one, so a late answer is discarded.
/// A plain load joins any load in flight; a refresh joins a refresh in flight and replaces a plain load.
/// The last successful list stays visible while a refresh runs and after one fails.
@MainActor
final class ModelCatalogModel: ObservableObject {
    typealias Loader = @Sendable (_ refresh: Bool) async throws -> [ModelCatalogEntry]

    static let loadTimeout: TimeInterval = 60

    @Published private(set) var entries: [ModelCatalogEntry] = []
    /// True after the first successful load, even when it returned no models.
    @Published private(set) var hasLoaded = false
    @Published private(set) var isLoading = false
    @Published private(set) var lastError: String?
    @Published private(set) var providers: [ModelProviderCatalogState] = []

    private let loader: @Sendable (Bool) async throws -> ModelCatalogContent
    private let canRun: Bool
    private var task: Task<Void, Never>?
    private var inFlightRefresh = false
    private var generation = 0

    init(cli: OffloadCLI?) {
        canRun = cli != nil
        if let cli {
            loader = { refresh in
                let data = try await cli.run(ModelCatalogModel.arguments(refresh: refresh), commandTimeout: ModelCatalogModel.loadTimeout)
                return try ModelCatalog.content(data)
            }
        } else {
            loader = { _ in throw CLIError.unavailable }
            lastError = Self.safeMessage(CLIError.unavailable)
        }
    }

    /// Runs a custom loader instead of the CLI (headless tests).
    init(loader: @escaping Loader) {
        canRun = true
        self.loader = { refresh in ModelCatalogContent(entries: try await loader(refresh)) }
    }

    /// Shows the given state without running anything (headless layout and render tests).
    init(testingEntries: [ModelCatalogEntry]?, error: String? = nil, loading: Bool = false) {
        canRun = false
        loader = { _ in throw CLIError.unavailable }
        entries = testingEntries ?? []
        hasLoaded = testingEntries != nil
        lastError = error
        isLoading = loading
    }

    deinit { task?.cancel() }

    static func arguments(refresh: Bool) -> [String] {
        refresh ? ["models", "--json", "--refresh"] : ["models", "--json"]
    }

    var canLoad: Bool { canRun }
    var failedProviderCount: Int { providers.filter { $0.status == "unavailable" || $0.status == "stale" }.count }

    var status: ModelCatalogStatus {
        if isLoading { return hasLoaded ? .refreshing : .loading }
        if let lastError { return hasLoaded ? .refreshFailed(lastError) : .failed(lastError) }
        guard hasLoaded else { return .idle }
        if entries.isEmpty { return .empty }
        return entries.contains(where: \.isAvailable) ? .ready : .noneAvailable
    }

    func choices(selection: String, placeholder: String, allowsEmpty: Bool) -> [ModelCatalogChoice] {
        ModelCatalogChoice.make(entries: entries, selection: selection, placeholder: placeholder,
                                allowsEmpty: allowsEmpty, catalogLoaded: hasLoaded)
    }

    /// Loads once. Does nothing when a list was already loaded or a load is running.
    func loadIfNeeded() {
        guard canRun, !hasLoaded, task == nil else { return }
        start()
    }

    /// Starts a load, or joins the one that already covers the request. See the type comment.
    @discardableResult
    func start(refresh: Bool = false) -> Task<Void, Never> {
        if let task, inFlightRefresh || !refresh { return task }
        task?.cancel()
        generation += 1
        let mine = generation
        inFlightRefresh = refresh
        isLoading = true
        let loader = self.loader
        let created = Task { [weak self] in
            let result: Result<ModelCatalogContent, Error>
            do { result = .success(try await loader(refresh)) } catch { result = .failure(error) }
            self?.finish(result, generation: mine)
        }
        task = created
        return created
    }

    /// Starts (or joins) a load and waits for it.
    func load(refresh: Bool = false) async {
        await start(refresh: refresh).value
    }

    /// Stops the running load without changing the list.
    func cancel() {
        task?.cancel()
        task = nil
        generation += 1
        inFlightRefresh = false
        isLoading = false
    }

    private func finish(_ result: Result<ModelCatalogContent, Error>, generation mine: Int) {
        guard mine == generation else { return } // a newer request owns the state
        task = nil
        inFlightRefresh = false
        isLoading = false
        switch result {
        case .success(let content):
            if entries != content.entries { entries = content.entries }
            providers = content.providers
            hasLoaded = true
            lastError = nil
        case .failure(let error):
            if error is CancellationError { return }
            lastError = Self.safeMessage(error)
        }
    }

    /// Never shows CLI stderr.
    static func safeMessage(_ error: Error) -> String {
        if let error = error as? ModelCatalogError {
            switch error {
            case .unsupportedSchema, .malformed: return "模型列表格式异常，请确认 App 与 CLI 版本一致。"
            }
        }
        guard let error = error as? CLIError else { return "无法读取模型列表，请稍后重试。" }
        switch error {
        case .unavailable: return "未找到 offload 命令，无法读取模型列表。"
        case .launch: return "无法启动 offload 命令。"
        case .timedOut: return "读取模型列表超时，请稍后重试。"
        case .tooLarge, .badOutput: return "模型列表格式异常，请确认 App 与 CLI 版本一致。"
        case .failed, .invalidArgument: return "无法读取模型列表，请稍后重试。"
        }
    }
}

// MARK: - View

/// Compact model menu with a refresh button. The value is always a catalog id; there is no free text.
/// - Unavailable models stay listed but cannot be chosen, so a stored one can still be displayed.
/// - A stored value that the catalog does not list is kept as the current row until another model is chosen.
/// - An empty selection can be chosen only when `allowsEmpty` is true (the caller inherits a default, and
///   `placeholder` names it). Otherwise `placeholder` is only a label for "nothing chosen".
struct ModelCatalogPicker: View {
    @ObservedObject var model: ModelCatalogModel
    @Binding var selection: String
    let label: String
    let placeholder: String
    let allowsEmpty: Bool
    let showsLabel: Bool
    let showsCatalogActions: Bool

    init(model: ModelCatalogModel, selection: Binding<String>, label: String, placeholder: String,
         allowsEmpty: Bool = false, showsLabel: Bool = true, showsCatalogActions: Bool = true) {
        self.model = model
        self._selection = selection
        self.label = label
        self.placeholder = placeholder
        self.allowsEmpty = allowsEmpty
        self.showsLabel = showsLabel
        self.showsCatalogActions = showsCatalogActions
    }

    var body: some View {
        let choices = model.choices(selection: selection, placeholder: placeholder, allowsEmpty: allowsEmpty)
        let status = model.status
        VStack(alignment: .leading, spacing: 3) {
            HStack(spacing: 6) {
                if showsLabel { Text(label).foregroundStyle(.secondary).lineLimit(1).fixedSize() }
                Picker(label, selection: Binding(
                    get: { selection },
                    set: { value in
                        if ModelCatalogChoice.accepts(value, current: selection, in: choices) { selection = value }
                    })) {
                    ForEach(choices) { choice in
                        Text(choice.title).lineLimit(1).truncationMode(.middle)
                            .tag(choice.value).disabled(!choice.isSelectable)
                    }
                }
                .labelsHidden()
                .pickerStyle(.menu)
                .frame(maxWidth: .infinity, alignment: .leading)
                .accessibilityLabel(label)
                .accessibilityValue(choices.first { $0.value == selection }?.title ?? placeholder)
                if showsCatalogActions { Button { model.start(refresh: true) } label: {
                    if model.isLoading {
                        ProgressView().controlSize(.small)
                    } else {
                        Image(systemName: "arrow.clockwise")
                    }
                }
                .buttonStyle(.borderless)
                .frame(width: 18)
                .disabled(model.isLoading || !model.canLoad)
                .help("刷新模型列表")
                .accessibilityLabel("刷新模型列表（\(label)）")
                }
            }
            if showsCatalogActions, let message = status.message {
                Text(message)
                    .font(.caption)
                    .foregroundStyle(status.isFailure ? Color.red : Color.secondary)
                    .lineLimit(2)
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityLabel("\(label)：\(message)")
            }
        }
        .onAppear { model.loadIfNeeded() }
    }
}
