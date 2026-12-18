import SwiftUI

struct ModelDefaults: Decodable {
    let global: String
    let callers: [String: String]

    enum CodingKeys: String, CodingKey {
        case global = "default_model"
        case callers = "caller_models"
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
                picker("全局", caller: nil)
                ForEach(callerChoices, id: \.self) { caller in
                    picker(caller, caller: caller)
                }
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

    private var callerChoices: [String] {
        let common = ["codex", "claude", "agh", "clawflow"]
        return common + (defaults?.callers.keys.filter { !common.contains($0) }.sorted() ?? [])
    }

    private func picker(_ label: String, caller: String?) -> some View {
        HStack {
            Text(label).frame(width: 109, alignment: .leading).lineLimit(1)
            ModelCatalogPicker(model: catalog, selection: Binding(get: {
                if let caller { return defaults?.callers[caller] ?? "" }
                return defaults?.global ?? ""
            }, set: { model in
                Task { await save(model, caller: caller) }
            }), label: label, placeholder: caller == nil ? "沿用旧默认配置" : "继承全局模型", allowsEmpty: true,
            showsLabel: false, showsCatalogActions: false)
        }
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

    private func save(_ model: String, caller: String?) async {
        guard !saving else { return }
        saving = true
        defer { saving = false }
        error = nil
        let args = (caller.map { ["--caller", $0] } ?? []) + [model.isEmpty ? "--clear" : model]
        do {
            defaults = try await profiles.modelDefaults(args)
            profiles.refresh()
        } catch {
            self.error = "无法保存默认模型，请刷新目录后重试。"
        }
    }
}
