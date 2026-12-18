import SwiftUI

struct AccountModelCatalog: Decodable {
    struct Model: Identifiable, Decodable {
        let id: String
        let name: String
    }

    let id: String
    let name: String
    let displayName: String?
    let status: String
    let models: [Model]
    let allowedModelIDs: [String]

    enum CodingKeys: String, CodingKey {
        case id, name, status, models
        case displayName = "display_name"
        case allowedModelIDs = "allowed_model_ids"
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

struct AccountModelEditor: View {
    @Environment(\.dismiss) private var dismiss
    let profiles: ProfilesModel
    let providerID: String
    @State private var catalog: AccountModelCatalog?
    @State private var displayName = ""
    @State private var allowed: Set<String> = []
    @State private var filter = ""
    @State private var busy = false
    @State private var notice: String?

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
            HStack {
                Button("刷新目录") { Task { await reload(refresh: true) } }
                    .disabled(busy || catalog?.status == "disabled")
                if busy { ProgressView().controlSize(.small) }
                Spacer()
                Button("取消") { dismiss() }.keyboardShortcut(.cancelAction)
                Button("保存") { Task { await save() } }
                    .keyboardShortcut(.defaultAction)
                    .disabled(catalog == nil || busy)
            }
        }
        .padding(18)
        .frame(width: 480)
        .task { await reload(refresh: false) }
    }

    private func models(_ catalog: AccountModelCatalog) -> some View {
        let missing = allowed.subtracting(catalog.models.map(\.id)).sorted()
        let rows = catalog.models + missing.map { .init(id: $0, name: "\($0) · 目录暂未列出") }
        let query = filter.trimmingCharacters(in: .whitespacesAndNewlines)
        let visible = rows.filter {
            query.isEmpty || $0.name.localizedCaseInsensitiveContains(query) || $0.id.localizedCaseInsensitiveContains(query)
        }
        return VStack(alignment: .leading, spacing: 6) {
            HStack {
                Text("允许提供的模型").fontWeight(.medium)
                Spacer()
                Text("已选 \(allowed.count) 项").foregroundStyle(.secondary)
            }.font(.caption)
            TextField("搜索模型", text: $filter)
            if visible.isEmpty {
                Text(query.isEmpty ? "当前账号目录没有模型" : "没有匹配的模型")
                    .foregroundStyle(.secondary).frame(height: 120)
            } else {
                ScrollView {
                    LazyVStack(alignment: .leading, spacing: 5) {
                        ForEach(visible) { model in
                            Toggle(model.name, isOn: Binding(
                                get: { allowed.contains(model.id) },
                                set: { selected in
                                    if selected { allowed.insert(model.id) } else { allowed.remove(model.id) }
                                }
                            ))
                            .toggleStyle(.checkbox).help(model.id)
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
        guard !busy, catalog != nil else { return }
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
