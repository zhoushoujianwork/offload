import SwiftUI

struct GatewayAccountsView: View {
    @ObservedObject var profiles: ProfilesModel
    @ObservedObject var catalog: ModelCatalogModel
    let entries: [ProfileEntry]
    @State private var editing: GatewayEditorTarget?
    @State private var modelTarget: AccountModelTarget?

    var body: some View {
        VStack(alignment: .leading, spacing: 7) {
            HStack {
                Text("第三方 Claude 网关").font(.caption.weight(.semibold))
                    .foregroundStyle(.secondary)
                Spacer()
                Button { editing = GatewayEditorTarget(entry: nil) } label: {
                    Label("添加网关", systemImage: "plus")
                }
                .disabled(profiles.busy || !profiles.isAvailable)
            }
            ForEach(accounts) { entry in
                let providerID = "gateway:" + (entry.gatewayGroup ?? entry.name)
                HStack(spacing: 9) {
                    Image(systemName: "cloud").foregroundStyle(Color.monitorAccent)
                    VStack(alignment: .leading, spacing: 3) {
                        AccountDisplayName(catalog: catalog, providerID: providerID,
                                           fallback: entry.name).fontWeight(.medium)
                        if !entry.baseUrl.isEmpty {
                            Text(entry.baseUrl).font(.caption).foregroundStyle(.secondary).truncationMode(.middle)
                        }
                    }
                    Spacer()
                    Text(status(entry))
                        .font(.caption).foregroundStyle(.secondary)
                    Button("编辑账号") { modelTarget = AccountModelTarget(id: providerID) }
                    Button("连接设置") { editing = GatewayEditorTarget(entry: entry) }
                    Button(entry.isDisabled ? "启用" : "停用") {
                        Task { _ = await profiles.changeGateway([entry.isDisabled ? "enable" : "disable", entry.name]) }
                    }
                }
                .padding(9)
                .disabled(profiles.busy)
                .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(.quaternary))
            }
            if let error = profiles.actionError {
                Text(error).font(.caption).foregroundStyle(.orange).lineLimit(2)
            }
        }
        .sheet(item: $editing) { target in
            GatewayAccountEditor(profiles: profiles, entry: target.entry)
        }
        .sheet(item: $modelTarget) { target in
            AccountModelEditor(profiles: profiles, providerID: target.id)
        }
    }

    private func status(_ entry: ProfileEntry) -> String {
        if entry.isDisabled { return "已停用" }
        if entry.isUnavailable { return "不可用" }
        let id = "gateway:" + (entry.gatewayGroup ?? entry.name)
        switch catalog.providers.first(where: { $0.id == id })?.status {
        case "unavailable": return "模型目录不可用"
        case "stale": return "显示上次目录"
        default: return "已启用"
        }
    }

    private var accounts: [ProfileEntry] {
        Dictionary(grouping: entries, by: { $0.gatewayGroup ?? $0.name })
            .values.compactMap { group in
                group.first(where: { $0.gatewayAccount == true && !$0.isDisabled }) ??
                    group.first(where: { !$0.isDisabled }) ?? group.first
            }
            .sorted { $0.name < $1.name }
    }
}

private struct GatewayEditorTarget: Identifiable {
    var id = UUID()
    let entry: ProfileEntry?
}

private struct GatewayAccountEditor: View {
    private enum Auth: String {
        case preserve, token
        case command = "token_cmd"
    }

    private struct Patch: Encodable {
        let name: String
        let create: Bool
        let base_url: String?
        let auth_mode: String
        let secret: String?
    }

    @ObservedObject var profiles: ProfilesModel
    @Environment(\.dismiss) private var dismiss
    let entry: ProfileEntry?
    @State private var name: String
    @State private var url: String
    @State private var auth: Auth
    @State private var secret = ""
    @State private var replaceHiddenURL = false

    init(profiles: ProfilesModel, entry: ProfileEntry?) {
        self.profiles = profiles
        self.entry = entry
        _name = State(initialValue: entry?.name ?? "")
        _url = State(initialValue: entry?.baseUrl ?? "")
        _auth = State(initialValue: entry == nil ? .token : .preserve)
    }

    private var newURL: String? {
        if entry?.baseUrlRedacted == true && !replaceHiddenURL { return nil }
        let value = url.trimmingCharacters(in: .whitespacesAndNewlines)
        return value == entry?.baseUrl ? nil : value
    }

    private var valid: Bool {
        let account = name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard ProfileDraft.validName(account), !profiles.busy else { return false }
        if let newURL, !ProfileDraft.validURL(newURL) || auth == .preserve { return false }
        if auth != .preserve && secret.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { return false }
        return entry != nil || newURL != nil
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(entry == nil ? "添加 Claude 网关" : "编辑 Claude 网关").font(.headline)
            TextField("账号名称", text: $name).disabled(entry != nil)
            if entry?.baseUrlRedacted == true {
                Toggle("替换已保存的网关地址", isOn: $replaceHiddenURL)
            }
            if entry?.baseUrlRedacted != true || replaceHiddenURL {
                TextField("网关地址", text: $url)
            }
            Picker("凭据", selection: $auth) {
                if entry != nil { Text("保留当前凭据").tag(Auth.preserve) }
                Text("API Token").tag(Auth.token)
                Text("Token 命令").tag(Auth.command)
            }
            if auth != .preserve {
                SecureField(auth == .token ? "API Token" : "Token 命令", text: $secret)
            } else if newURL != nil {
                Text("更换地址时请同时提供新凭据。").foregroundStyle(.secondary).font(.caption)
            }
            if let error = profiles.actionError {
                Text(error).foregroundStyle(.orange).font(.caption)
            }
            HStack {
                Spacer()
                Button("取消") { dismiss() }.keyboardShortcut(.cancelAction).disabled(profiles.busy)
                Button("保存") { Task { await save() } }.keyboardShortcut(.defaultAction).disabled(!valid)
            }
        }
        .textFieldStyle(.roundedBorder)
        .padding(18)
        .frame(width: 430)
        .onAppear { profiles.clearActionError() }
    }

    private func save() async {
        let credential = auth == .preserve ? nil : secret.trimmingCharacters(in: .whitespacesAndNewlines)
        let patch = Patch(name: name.trimmingCharacters(in: .whitespacesAndNewlines), create: entry == nil,
                          base_url: newURL, auth_mode: auth.rawValue, secret: credential)
        guard let data = try? JSONEncoder().encode(patch) else { return }
        if await profiles.changeGateway(["save"], stdin: data, secrets: credential.map { [$0] } ?? []) { dismiss() }
    }
}
