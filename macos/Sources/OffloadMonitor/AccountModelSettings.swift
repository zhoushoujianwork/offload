import SwiftUI

struct AccountModelCatalog: Decodable {
    struct Model: Identifiable, Decodable, Equatable {
        let id: String
        let name: String
        /// Unix seconds. Present only when an Anthropic-compatible catalog stated a release date.
        let releasedAt: Int64?
        /// True only when the account's own catalog names this model as its default.
        let isDefault: Bool

        enum CodingKeys: String, CodingKey {
            case id, name
            case releasedAt = "released_at"
            case isDefault = "is_default"
        }

        init(id: String, name: String, releasedAt: Int64? = nil, isDefault: Bool = false) {
            self.id = id
            self.name = name
            self.releasedAt = releasedAt.flatMap { $0 > 0 ? $0 : nil }
            self.isDefault = isDefault
        }

        /// Optional metadata never makes a catalog unreadable: an older CLI omits it and a bad value is ignored.
        init(from decoder: Decoder) throws {
            let values = try decoder.container(keyedBy: CodingKeys.self)
            self.init(
                id: try values.decode(String.self, forKey: .id),
                name: try values.decode(String.self, forKey: .name),
                releasedAt: (try? values.decodeIfPresent(Int64.self, forKey: .releasedAt)) ?? nil,
                isDefault: (try? values.decodeIfPresent(Bool.self, forKey: .isDefault)) ?? false)
        }
    }

    let id: String
    let name: String
    let displayName: String?
    let status: String
    let models: [Model]
    let allowedModelIDs: [String]
    let maxAllowedModels: Int?

    enum CodingKeys: String, CodingKey {
        case id, name, status, models
        case displayName = "display_name"
        case allowedModelIDs = "allowed_model_ids"
        case maxAllowedModels = "max_allowed_models"
    }
}

struct AccountModelSelection: Encodable {
    let id: String
    let displayName: String
    let allowedModelIDs: [String]

    enum CodingKeys: String, CodingKey {
        case id
        case displayName = "display_name"
        case allowedModelIDs = "allowed_model_ids"
    }
}

struct AccountModelTarget: Identifiable {
    let id: String
}

enum AccountModelSort: String, CaseIterable, Identifiable {
    case name, newest

    var id: String { rawValue }
    var title: String { self == .name ? "名称" : "发布时间" }
}

/// Search, ordering and bulk selection for the account model list. Pure functions so the
/// editor draft (`allowed`) stays the only state and tests need no view.
enum AccountModelList {
    /// Catalog models plus selected IDs the catalog no longer lists.
    static func rows(_ models: [AccountModelCatalog.Model], allowed: Set<String>) -> [AccountModelCatalog.Model] {
        let missing = allowed.subtracting(models.map(\.id)).sorted()
        return models + missing.map { .init(id: $0, name: "\($0) · 目录暂未列出") }
    }

    static func tokens(_ filter: String) -> [String] {
        filter.split(whereSeparator: \.isWhitespace).map(String.init)
    }

    /// Every whitespace-separated word must appear in the name or the ID.
    static func matches(_ model: AccountModelCatalog.Model, tokens: [String]) -> Bool {
        tokens.allSatisfy { model.name.localizedCaseInsensitiveContains($0) || model.id.localizedCaseInsensitiveContains($0) }
    }

    static func visible(_ rows: [AccountModelCatalog.Model], filter: String, sort: AccountModelSort) -> [AccountModelCatalog.Model] {
        let words = tokens(filter)
        return rows.filter { matches($0, tokens: words) }.sorted { precedes($0, $1, sort: sort) }
    }

    /// A total order: ties on the primary key fall back to name, then ID.
    static func precedes(_ a: AccountModelCatalog.Model, _ b: AccountModelCatalog.Model, sort: AccountModelSort) -> Bool {
        if sort == .newest {
            switch (a.releasedAt, b.releasedAt) {
            case let (x?, y?) where x != y: return x > y
            case (nil, .some): return false
            case (.some, nil): return true
            default: break
            }
        }
        switch a.name.localizedStandardCompare(b.name) {
        case .orderedAscending: return true
        case .orderedDescending: return false
        case .orderedSame: return a.id < b.id
        }
    }

    static func selectingAll(_ allowed: Set<String>, visible: [AccountModelCatalog.Model]) -> Set<String> {
        allowed.union(visible.map(\.id))
    }

    /// Selections hidden by the search stay checked.
    static func deselecting(_ allowed: Set<String>, visible: [AccountModelCatalog.Model]) -> Set<String> {
        allowed.subtracting(visible.map(\.id))
    }

    static func selectAllTitle(filtering: Bool) -> String { filtering ? "全选结果" : "全选" }
    static func deselectTitle(filtering: Bool) -> String { filtering ? "取消勾选结果" : "取消全选" }

    /// The catalog default, only when the catalog names exactly one.
    static func catalogDefault(_ models: [AccountModelCatalog.Model]) -> String? {
        let ids = Set(models.filter(\.isDefault).map(\.id))
        return ids.count == 1 ? ids.first : nil
    }
}

struct AccountModelEditor: View {
    @Environment(\.dismiss) private var dismiss
    let profiles: ProfilesModel
    let providerID: String
    @State private var catalog: AccountModelCatalog?
    @State private var displayName = ""
    @State private var allowed: Set<String> = []
    @State private var filter = ""
    @State private var sort = AccountModelSort.name
    @State private var busy = false
    @State private var notice: String?

    private var exceededModelLimit: Int? {
        guard let limit = catalog?.maxAllowedModels, allowed.count > limit else { return nil }
        return limit
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("编辑账号").font(.headline)
            if let catalog {
                Text(catalog.name).font(.caption).foregroundStyle(.secondary)
                TextField("显示名称", text: $displayName, prompt: Text(catalog.name))
                models(catalog)
            }
            if let notice {
                Text(notice).font(.caption).foregroundStyle(.orange)
            }
            if let limit = exceededModelLimit {
                Text("最多可勾选 \(limit) 个模型，请取消部分勾选。")
                    .font(.caption).foregroundStyle(.orange)
            }
            HStack {
                Button("刷新目录") { Task { await reload(refresh: true) } }
                    .disabled(busy || catalog?.status == "disabled")
                if busy { ProgressView().controlSize(.small) }
                Spacer()
                Button("取消") { dismiss() }.keyboardShortcut(.cancelAction)
                Button("保存") { Task { await save() } }
                    .keyboardShortcut(.defaultAction)
                    .disabled(catalog == nil || busy || exceededModelLimit != nil)
            }
        }
        .padding(18)
        .frame(width: 480)
        .task { await reload(refresh: false) }
    }

    private func models(_ catalog: AccountModelCatalog) -> some View {
        let rows = AccountModelList.rows(catalog.models, allowed: allowed)
        let filtering = !AccountModelList.tokens(filter).isEmpty
        let visible = AccountModelList.visible(rows, filter: filter, sort: sort)
        let defaultID = AccountModelList.catalogDefault(catalog.models)
        return VStack(alignment: .leading, spacing: 6) {
            HStack {
                Text("允许提供的模型").fontWeight(.medium)
                Spacer()
                Text(filtering
                    ? "已选 \(allowed.count) 项，结果中 \(visible.filter { allowed.contains($0.id) }.count) 项"
                    : "已选 \(allowed.count) 项").foregroundStyle(.secondary)
            }.font(.caption)
            TextField("搜索模型", text: $filter)
            HStack {
                Picker("排序", selection: $sort) {
                    ForEach(AccountModelSort.allCases) { Text($0.title).tag($0) }
                }.pickerStyle(.menu).fixedSize()
                Spacer()
                Button(AccountModelList.selectAllTitle(filtering: filtering)) {
                    allowed = AccountModelList.selectingAll(allowed, visible: visible)
                }.disabled(visible.isEmpty)
                Button(AccountModelList.deselectTitle(filtering: filtering)) {
                    allowed = AccountModelList.deselecting(allowed, visible: visible)
                }.disabled(visible.isEmpty)
                if let defaultID {
                    Button("仅选目录默认") { allowed = [defaultID] }
                        .help("替换当前勾选，保存后生效")
                }
            }.controlSize(.small)
            if sort == .newest && !visible.isEmpty && visible.allSatisfy({ $0.releasedAt == nil }) {
                Text("目录暂未提供这些模型的发布时间。")
                    .font(.caption).foregroundStyle(.secondary)
            }
            if visible.isEmpty {
                Text(filtering ? "没有匹配的模型" : "当前账号目录没有模型")
                    .foregroundStyle(.secondary).frame(height: 120)
            } else {
                ScrollView {
                    LazyVStack(alignment: .leading, spacing: 5) {
                        ForEach(visible) { model in
                            HStack(spacing: 6) {
                                Toggle(model.name, isOn: Binding(
                                    get: { allowed.contains(model.id) },
                                    set: { selected in
                                        if selected { allowed.insert(model.id) } else { allowed.remove(model.id) }
                                    }
                                ))
                                .toggleStyle(.checkbox)
                                if model.isDefault {
                                    Text("目录默认").font(.caption2).foregroundStyle(.secondary)
                                }
                                if let releasedAt = model.releasedAt {
                                    Spacer()
                                    Text(Date(timeIntervalSince1970: TimeInterval(releasedAt))
                                        .formatted(.iso8601.year().month().day()))
                                        .font(.caption2.monospacedDigit()).foregroundStyle(.secondary)
                                }
                            }
                            .help(model.id)
                        }
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                }.frame(height: 235)
            }
        }.disabled(busy)
    }

    private func reload(refresh: Bool) async {
        guard !busy else { return }
        busy = true
        defer { busy = false }
        do {
            let next = try await profiles.accountModelCatalog(providerID, refresh: refresh)
            if catalog == nil {
                displayName = next.displayName ?? ""
                allowed = Set(next.allowedModelIDs)
            }
            catalog = next
            switch next.status {
            case "disabled": notice = "账号已停用，启用后可以刷新模型目录。"
            case "stale": notice = "刷新失败，正在显示上次的模型目录。"
            case "unavailable": notice = "当前无法获取账号的模型目录。"
            default: notice = nil
            }
        } catch is CancellationError {
            return
        } catch {
            notice = "无法读取账号的模型目录，请重试。"
        }
    }

    private func save() async {
        guard !busy, catalog != nil, exceededModelLimit == nil else { return }
        busy = true
        defer { busy = false }
        do {
            try await profiles.saveAccountModelSelection(AccountModelSelection(
                id: providerID, displayName: displayName, allowedModelIDs: allowed.sorted()))
            dismiss()
        } catch {
            notice = "无法保存账号设置，请检查显示名称及所选模型后重试。"
        }
    }
}

struct AccountDisplayName: View {
    @ObservedObject var catalog: ModelCatalogModel
    let providerID: String
    let fallback: String

    var body: some View {
        let name = catalog.providers.first { $0.id == providerID }?.displayName
        Text(name.flatMap { $0.isEmpty ? nil : $0 } ?? fallback)
    }
}
