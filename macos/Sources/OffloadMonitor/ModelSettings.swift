import SwiftUI

struct ModelDefaults: Decodable {
    let global: String

    enum CodingKeys: String, CodingKey {
        case global = "default_model"
    }
}

struct ModelDefaultsView: View {
    @ObservedObject var profiles: ProfilesModel
    let openLegacy: () -> Void

    var body: some View {
        ModelDefaultsForm(profiles: profiles, catalog: profiles.modelCatalog, openLegacy: openLegacy)
    }
}

private struct ModelDefaultsForm: View {
    @ObservedObject var profiles: ProfilesModel
    @ObservedObject var catalog: ModelCatalogModel
    let openLegacy: () -> Void
    @State private var defaults: ModelDefaults?
    @State private var saving = false
    @State private var error: String?

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 12) {
                HStack {
                    Text("默认模型").font(.headline)
                    Spacer()
                    Button {
                        catalog.start(refresh: true)
                        if defaults == nil { Task { await load() } }
                    } label: {
                        Label("刷新模型", systemImage: "arrow.clockwise")
                    }
                    .disabled(catalog.isLoading || profiles.checksPaused)
                }
                if let message = catalog.status.message {
                    Text(message).font(.caption).foregroundStyle(.secondary)
                }
                if catalog.failedProviderCount > 0 {
                    Text("\(catalog.failedProviderCount) 个账号的模型目录未能刷新，请在「账号」中查看。")
                        .font(.caption).foregroundStyle(.orange)
                }
                if defaults == nil && !saving && error == nil {
                    ProgressView().controlSize(.small)
                }
                picker
                if let error { Text(error).foregroundStyle(.orange).font(.caption) }
                if profiles.snapshot?.overriddenByEnvironment == true {
                    Text("当前环境中的 OFFLOAD_PROFILE 会优先应用。").font(.caption).foregroundStyle(.secondary)
                }
                Divider()
                Button("管理旧 Profile", action: openLegacy).buttonStyle(.link)
            }
            .padding(14)
        }
        .task { await load() }
    }

    private var picker: some View {
        ModelCatalogPicker(model: catalog, selection: Binding(get: {
            defaults?.global ?? ""
        }, set: { model in
            Task { await save(model) }
        }), label: "全局默认模型", placeholder: "选择默认模型",
                           allowsEmpty: true, showsLabel: false, showsCatalogActions: false)
            .disabled(defaults == nil || saving || profiles.checksPaused)
    }

    private func load() async {
        do {
            defaults = try await profiles.modelDefaults()
            error = nil
        } catch is CancellationError {
            return
        } catch {
            self.error = "无法读取默认模型，请重试。"
        }
    }

    private func save(_ model: String) async {
        guard !saving else { return }
        saving = true
        defer { saving = false }
        error = nil
        let args = [model.isEmpty ? "--clear" : model]
        do {
            defaults = try await profiles.modelDefaults(args)
            profiles.refresh()
        } catch {
            self.error = "无法保存默认模型，请刷新目录后重试。"
        }
    }
}
