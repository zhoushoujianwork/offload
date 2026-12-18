import SwiftUI

/// Peer of Profiles in Settings: Chinese `账号管理` center for Codex, native Claude, and AGY accounts.
struct AccountsView: View {
    @ObservedObject var accounts: AccountsModel
    @ObservedObject var profiles: ProfilesModel
    let openProfiles: () -> Void

    @Binding var selectedID: String
    @State private var showingAddSheet = false
    @State private var modelTarget: AccountModelTarget?
    @State private var deleteTarget: ManagedAccount?
    @State private var confirmLoginTarget: ManagedAccount?

    private var entries: [ManagedAccount] { accounts.snapshot?.accounts ?? [] }
    private var groups: [AccountsProviderGroup] { accounts.snapshot?.groupedByProvider ?? [] }
    private var selected: ManagedAccount? {
        entries.first { $0.id == selectedID }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            header
            if let login = accounts.activeLogin {
                activeLoginBanner(login)
            }
            content
            if let error = accounts.actionError ?? (accounts.snapshot != nil ? accounts.loadError : nil) {
                Label(error, systemImage: "exclamationmark.triangle.fill")
                    .foregroundStyle(.orange)
                    .font(.system(size: 11))
                    .lineLimit(2)
                    .fixedSize(horizontal: false, vertical: true)
            } else if let notice = accounts.notice {
                Label(notice, systemImage: "checkmark.circle.fill")
                    .foregroundStyle(.green)
                    .font(.system(size: 11))
                    .lineLimit(2)
            }
        }
        .padding(14)
        .onAppear {
            accounts.refreshIfStale()
            profiles.refreshIfStale()
            if !profiles.checksPaused { profiles.modelCatalog.loadIfNeeded() }
            syncSelection()
        }
        .task {
            while !Task.isCancelled {
                do { try await Task.sleep(nanoseconds: 30_000_000_000) } catch { return }
                if !accounts.busy { _ = await accounts.reload() }
            }
        }
        .onChange(of: accounts.snapshot) { _ in syncSelection() }
        .sheet(isPresented: $showingAddSheet) {
            AddAccountSheet(existing: entries) { backend, name in
                showingAddSheet = false
                accounts.startLogin(backend: backend.rawValue, name: name, isNew: true)
            } onCancel: {
                showingAddSheet = false
            }
        }
        .sheet(item: $modelTarget) { target in
            AccountModelEditor(profiles: profiles, providerID: target.id)
        }
        .alert("删除托管账号及关联 Profile？", isPresented: Binding(
            get: { deleteTarget != nil }, set: { if !$0 { deleteTarget = nil } }
        ), presenting: deleteTarget) { target in
            Button("删除账号及关联配置", role: .destructive) {
                Task { await accounts.perform(.delete, backend: target.backend, name: target.name,
                                              expectedProfiles: target.profiles) }
            }
            Button("取消", role: .cancel) {}
        } message: { target in
            Text("将移除本机托管目录 \(target.id) 及 \(target.profiles.count) 个 Profile。外部链接目标不受影响。此操作无法撤销。\n" + target.profiles.joined(separator: "、"))
        }
        .alert(confirmTitle, isPresented: Binding(
            get: { confirmLoginTarget != nil },
            set: { if !$0 { confirmLoginTarget = nil } }
        ), presenting: confirmLoginTarget) { target in
            Button(target.parsedStatus == .linked ? "确认迁移并登录" : "确认重新登录") {
                confirmLoginTarget = nil
                accounts.startLogin(backend: target.backend, name: target.name, isNew: false)
            }
            Button("取消", role: .cancel) { confirmLoginTarget = nil }
        } message: { target in
            Text(confirmMessage(for: target))
        }
    }

    private var header: some View {
        HStack(spacing: 8) {
            Text("账号与额度").font(.headline)
            if let snap = accounts.snapshot {
                Text("\(snap.readyCount) / \(snap.accounts.count) 可用")
                    .font(.caption).foregroundStyle(.secondary)
            }
            Spacer()
            if accounts.loading {
                ProgressView().controlSize(.small)
            }
            Button { accounts.refresh(); profiles.refresh() } label: { Image(systemName: "arrow.clockwise") }
                .buttonStyle(.borderless)
                .disabled(accounts.loading || !accounts.isAvailable)
                .help("刷新账号列表")
            Button { showingAddSheet = true } label: { Label("添加账号", systemImage: "plus") }
                .buttonStyle(.borderedProminent)
                .disabled(!accounts.isAvailable || accounts.activeLogin != nil)
        }
    }

    private func subscriptionNote(_ entry: ProfileEntry) -> String {
        if entry.isClaudeGateway || entry.isDisabled { return entry.statusNote }
        if let quota = entry.quota, quota.status == "exhausted" {
            return (quota.group ?? entry.model) + (quota.retryAt.map { " · " + ProfileQuota.localTime($0) + " 恢复" } ?? "")
        }
        return entry.model + " · " + entry.statusNote
    }

    private func profileSection(_ title: String, entries: [ProfileEntry]) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(title).font(.caption.weight(.semibold)).foregroundStyle(.secondary)
            VStack(spacing: 0) {
                ForEach(entries) { entry in
                    if entry.id != entries.first?.id { Divider().padding(.leading, 52) }
                    Button(action: openProfiles) {
                        HStack(spacing: 10) {
                            Image(systemName: entry.isClaudeGateway ? "cloud" : "sparkles")
                                .frame(width: 30, height: 30)
                                .foregroundStyle(Color.monitorAccent)
                                .background(Color.monitorAccent.opacity(0.10), in: RoundedRectangle(cornerRadius: 8))
                            VStack(alignment: .leading, spacing: 3) {
                                Text(entry.name).fontWeight(.medium)
                                Text(subscriptionNote(entry)).font(.caption).foregroundStyle(.secondary)
                            }
                            Spacer()
                            let state = profiles.testing.contains(entry.name) ? ProfileHealth.checking : entry.health
                            if !entry.isClaudeGateway, entry.quota?.status == "exhausted", !entry.isDisabled {
                                Text("额度耗尽").foregroundStyle(.orange)
                            } else {
                                Text(state.rawValue).foregroundStyle(state.tint)
                            }
                            Image(systemName: "chevron.right").foregroundStyle(.tertiary)
                        }
                        .lineLimit(1).padding(.horizontal, 12).frame(height: 53).contentShape(Rectangle())
                    }.buttonStyle(.plain).help("在 Profiles 中管理 · " + entry.statusNote)
                }
            }.overlay(RoundedRectangle(cornerRadius: 11).strokeBorder(.quaternary))
        }
    }

    private func activeLoginBanner(_ login: AccountsModel.ActiveLogin) -> some View {
        let providerTitle = AccountBackend(rawValue: login.backend)?.title ?? login.backend
        return HStack(spacing: 8) {
            ProgressView().controlSize(.small)
            Text("正在等待浏览器完成 \(providerTitle) / \(login.name) 登录（最长 10 分钟）…")
                .font(.system(size: 11))
                .lineLimit(1)
                .truncationMode(.middle)
            Spacer(minLength: 4)
            Button("取消登录") { accounts.cancelLogin() }
                .controlSize(.small)
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 7)
        .background(Color.accentColor.opacity(0.12), in: RoundedRectangle(cornerRadius: 8))
        .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.accentColor.opacity(0.3)))
    }

    @ViewBuilder
    private var content: some View {
        if accounts.snapshot == nil {
            VStack(spacing: 8) {
                Text(accounts.loadError ?? "正在读取账号列表…")
                    .foregroundStyle(accounts.loadError == nil ? Color.secondary : Color.orange)
                    .multilineTextAlignment(.center)
                if accounts.isAvailable, accounts.loadError != nil {
                    Button("重试") { accounts.refresh() }.controlSize(.small)
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
        } else {
            ScrollViewReader { reader in
                ScrollView {
                    VStack(alignment: .leading, spacing: 14) {
                        if entries.isEmpty {
                            Text("暂无托管账号，可添加 Codex、Claude 或 Antigravity 账号。")
                                .foregroundStyle(.secondary)
                        }
                        ForEach(groups) { group in providerSection(group) }
                        let list = profiles.snapshot?.profiles ?? []
                        let other = AccountOverview.unmanaged(list, accounts: entries)
                        ForEach(AccountBackend.allCases) { backend in
                            let system = AccountOverview.systemProfiles(other, backend: backend)
                            if !system.isEmpty { systemSection(backend, entries: system) }
                        }
                        let missing = other.filter { !($0.account ?? "").isEmpty || !($0.codexAccount ?? "").isEmpty }
                        if !missing.isEmpty { profileSection("待核对的账号绑定", entries: missing) }
                        GatewayAccountsView(profiles: profiles, catalog: profiles.modelCatalog, entries: list.filter(\.isClaudeGateway))
                        if let error = profiles.loadError {
                            Text(error).foregroundStyle(.orange).lineLimit(2)
                        }
                    }.padding(1)
                }
                .onAppear { reader.scrollTo(selectedID, anchor: .center) }
                .onChange(of: selectedID) { id in reader.scrollTo(id, anchor: .center) }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
    }

    private func systemSection(_ backend: AccountBackend, entries: [ProfileEntry]) -> some View {
        let title = backend == .agy ? "Antigravity" : backend.title
        let enabled = entries.filter { !$0.isDisabled }
        return VStack(alignment: .leading, spacing: 6) {
            HStack {
                let providerID = backend.rawValue + ":local"
                AccountDisplayName(catalog: profiles.modelCatalog, providerID: providerID,
                                   fallback: title + " · 系统账号").fontWeight(.semibold)
                Spacer()
                Button("编辑账号") { modelTarget = AccountModelTarget(id: providerID) }
                    .disabled(!profiles.isAvailable)
                Button("\(entries.count) 个 Profile", action: openProfiles).buttonStyle(.link)
                    .help(entries.map(\.name).joined(separator: "、"))
            }.font(.caption).foregroundStyle(.secondary)
            Group {
                if backend == .agy, let summary = AccountQuotaSummary.pools(enabled) {
                    poolRows(summary)
                } else {
                    HStack {
                        Image(systemName: backend.symbol).foregroundStyle(Color.monitorAccent)
                        Text(backend.unboundLabel)
                        Spacer()
                        if enabled.isEmpty { Text("已停用").foregroundStyle(.secondary) }
                        else if enabled.allSatisfy(\.isUnavailable) { Text("不可用").foregroundStyle(.orange) }
                        else if enabled.contains(where: \.isUnavailable) { Text("部分不可用").foregroundStyle(.orange) }
                        else { Text("可用").foregroundStyle(Color.monitorAccent) }
                    }
                }
            }.padding(12).overlay(RoundedRectangle(cornerRadius: 11).strokeBorder(.quaternary))
        }
    }

    private func providerSection(_ group: AccountsProviderGroup) -> some View {
        VStack(alignment: .leading, spacing: 5) {
            Text("\(group.title) · \(group.accounts.count)")
                .font(.caption.weight(.semibold))
                .foregroundStyle(.secondary)
            VStack(spacing: 0) {
                ForEach(group.accounts) { account in
                    if account.id != group.accounts.first?.id { Divider() }
                    Button { selectedID = selectedID == account.id ? "" : account.id } label: {
                        accountRow(account).contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                    .background(selected?.id == account.id ? Color.accentColor.opacity(0.14) : Color.clear)
                    .accessibilityAddTraits(selected?.id == account.id ? .isSelected : [])
                    .id(account.id)
                    if account.backend == "agy", !account.parsedStatus.isDisabled,
                       let summary = AccountQuotaSummary.forAccount(account, profiles: profiles.snapshot?.profiles ?? []) {
                        poolRows(summary).padding(.leading, 48).padding(.trailing, 12).padding(.bottom, 10)
                    }
                    if selectedID == account.id { detailCard(account).padding(6) }
                }
            }
            .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 9))
            .clipShape(RoundedRectangle(cornerRadius: 9))
            .overlay(RoundedRectangle(cornerRadius: 9).stroke(.quaternary))
        }
    }

    private func providerID(_ account: ManagedAccount) -> String {
        "\(account.backend):account:\(account.name)"
    }

    private func accountRow(_ account: ManagedAccount) -> some View {
        let status = account.parsedStatus
        let isBusy = accounts.isBusy(accountID: account.id)
        let quota = AccountQuotaSummary.forAccount(account, profiles: profiles.snapshot?.profiles ?? [])
        let profileSummary = account.profiles.isEmpty ? "未关联 Profile" : "已关联 \(account.profiles.count) 个 Profile"
        let subtitle = account.checkedSummary.map { "\(profileSummary) · 检测于 \($0)" } ?? profileSummary

        return HStack(spacing: 9) {
            Image(systemName: account.parsedBackend?.symbol ?? "person.circle")
                .foregroundStyle(status.hasLoginIssue ? status.tint : Color.accentColor)
                .frame(width: 30, height: 30)
                .background(Color.monitorAccent.opacity(0.10), in: RoundedRectangle(cornerRadius: 8))

            VStack(alignment: .leading, spacing: 2) {
                AccountDisplayName(catalog: profiles.modelCatalog, providerID: providerID(account),
                                   fallback: account.name).fontWeight(.medium)
                Text(subtitle).font(.caption).foregroundStyle(.secondary)
            }
            .frame(width: 195, alignment: .leading)
            .truncationMode(.middle)

            HStack(spacing: 5) {
                Circle().fill(status.tint).frame(width: 7, height: 7)
                Text(status.label).foregroundStyle(status.tint)
            }
            .frame(width: 78, alignment: .leading)

            Spacer(minLength: 4)

            if isBusy {
                ProgressView().controlSize(.small)
            } else if account.backend == "agy", !status.isDisabled, let quota {
                Text("\(quota.items.count) 个额度池").foregroundStyle(.secondary)
            } else if let quota, !status.isDisabled {
                HStack(spacing: 6) {
                    if let frac = quota.lowestRemainingFraction, !quota.allExhausted {
                        ProgressView(value: min(1, max(0, frac)))
                            .frame(width: 44)
                            .tint(quota.tint)
                    }
                    VStack(alignment: .trailing, spacing: 1) {
                        Text(quota.headline).foregroundStyle(quota.tint)
                        if let updated = quota.updatedText() { Text(updated + " 更新").foregroundStyle(.secondary) }
                    }.font(.caption)
                }
            }
            Image(systemName: selectedID == account.id ? "chevron.down" : "chevron.right")
                .foregroundStyle(.tertiary)
        }
        .lineLimit(1)
        .padding(.horizontal, 10)
        .frame(height: 54)
        .help("\(account.name) · \(status.label) · \(profileSummary)")
    }

    private func poolRows(_ summary: AccountQuotaSummary) -> some View {
        VStack(spacing: 9) {
            ForEach(summary.items) { item in
                HStack(spacing: 8) {
                    VStack(alignment: .leading, spacing: 3) {
                        Text(item.title).fontWeight(.medium).lineLimit(1)
                        let detail = [item.quota.retryAt.map { ProfileQuota.localTime($0) + " 恢复" },
                                      item.quota.updatedText().map { $0 + " 更新" }].compactMap { $0 }
                        if !detail.isEmpty {
                            Text(detail.joined(separator: " · ")).font(.caption).foregroundStyle(.secondary)
                        }
                    }
                    Spacer()
                    if case .remaining(let remaining) = item.quota.display {
                        ProgressView(value: min(1, max(0, remaining))).frame(width: 72).tint(.monitorAccent)
                    }
                    Text(item.shortLabel).foregroundStyle(item.shortTint)
                }.contentShape(Rectangle()).help("关联 Profile · " + item.profileName)
            }
        }
    }

    private func detailCard(_ account: ManagedAccount) -> some View {
        let status = account.parsedStatus
        let rowBusy = accounts.isBusy(accountID: account.id)
        let anyLoginRunning = accounts.activeLogin != nil
        let quota = AccountQuotaSummary.forAccount(account, profiles: profiles.snapshot?.profiles ?? [])
        let providerTitle = account.parsedBackend?.title ?? account.backend

        return VStack(alignment: .leading, spacing: 6) {
            HStack(spacing: 6) {
                Text(providerTitle)
                    .font(.system(size: 10, weight: .semibold))
                    .padding(.horizontal, 6)
                    .padding(.vertical, 1)
                    .background(.quaternary, in: Capsule())
                AccountDisplayName(catalog: profiles.modelCatalog, providerID: providerID(account),
                                   fallback: account.name)
                    .bold()
                    .lineLimit(1)
                    .truncationMode(.middle)
                Text(status.label)
                    .foregroundStyle(status.tint)
                    .fixedSize()
                Spacer(minLength: 4)

                Button("编辑账号") { modelTarget = AccountModelTarget(id: providerID(account)) }
                    .controlSize(.small)
                    .disabled(!profiles.isAvailable || rowBusy)

                Button("检测") {
                    Task { await accounts.perform(.check, backend: account.backend, name: account.name) }
                }
                .controlSize(.small)
                .disabled(!accounts.isAvailable || rowBusy || status.isDisabled || status == .linked || status == .broken)

                Button(status.isDisabled ? "启用" : "停用") {
                    Task {
                        await accounts.perform(status.isDisabled ? .enable : .disable,
                                               backend: account.backend, name: account.name)
                    }
                }
                .controlSize(.small)
                .disabled(!accounts.isAvailable || rowBusy)

                loginButton(for: account, status: status, disabled: !accounts.isAvailable || rowBusy || anyLoginRunning)
            }

            if let issue = status.issueMessage {
                Label(issue, systemImage: "exclamationmark.triangle.fill")
                    .font(.caption)
                    .foregroundStyle(status.tint)
                    .lineLimit(2)
                    .fixedSize(horizontal: false, vertical: true)
            }

            Text(account.profiles.isEmpty
                 ? "未关联 Profile（可在「Profiles」中绑定该账号）"
                 : "已关联 \(account.profiles.count) 个 Profile：\(account.profiles.joined(separator: "、"))")
                .font(.caption)
                .foregroundStyle(.secondary)
                .lineLimit(1)
                .truncationMode(.tail)
                .help(account.profiles.joined(separator: ", "))

            if account.backend != "agy", let quota { poolRows(quota) }
            Button("删除账号及关联 Profile…", role: .destructive) { deleteTarget = account }
                .controlSize(.small)
                .disabled(!accounts.isAvailable || accounts.busy || profiles.busy || profiles.hasUnsavedEdits)
                .help("请先保存 Profile 修改，并将关联配置移出默认和候选列表")
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(10)
        .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 9))
        .overlay(RoundedRectangle(cornerRadius: 9).stroke(.quaternary))
    }

    @ViewBuilder
    private func loginButton(for account: ManagedAccount, status: AccountStatus, disabled: Bool) -> some View {
        let action: () -> Void = {
            if status.needsConfirmationForLogin {
                confirmLoginTarget = account
            } else {
                accounts.startLogin(backend: account.backend, name: account.name, isNew: false)
            }
        }
        if status.hasLoginIssue {
            Button(status.loginButtonTitle, action: action)
                .controlSize(.small)
                .buttonStyle(.borderedProminent)
                .disabled(disabled)
        } else {
            Button(status.loginButtonTitle, action: action)
                .controlSize(.small)
                .disabled(disabled)
        }
    }

    private var confirmTitle: String {
        guard let target = confirmLoginTarget else { return "" }
        if target.parsedStatus == .linked {
            return "确认迁移外部链接账号「\(target.name)」？"
        }
        return "确认重新登录并修复「\(target.name)」？"
    }

    private func confirmMessage(for target: ManagedAccount) -> String {
        if target.parsedStatus == .linked {
            return "将调用官方 CLI 打开浏览器完成登录，并把「\(target.name)」从外部共享链接迁移为 Offload 独立托管账号。"
        }
        return "原凭据不可用时无法核对身份。请在官方授权页选回原账号，以免关联的 Profile 使用其他身份。"
    }

    private func syncSelection() {
        if entries.contains(where: { $0.id == selectedID }) { return }
        if accounts.snapshot != nil { selectedID = "" }
    }
}

private struct AddAccountSheet: View {
    let existing: [ManagedAccount]
    let onSubmit: (AccountBackend, String) -> Void
    let onCancel: () -> Void

    @State private var backend: AccountBackend = .codex
    @State private var name = ""

    private var validationError: String? {
        AccountValidation.validateNew(backend: backend.rawValue, name: name, existing: existing)
    }

    private var trimmedName: String {
        name.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("添加托管账号").font(.headline)
            Grid(alignment: .leadingFirstTextBaseline, horizontalSpacing: 10, verticalSpacing: 10) {
                GridRow {
                    Text("服务商").foregroundStyle(.secondary).frame(width: 56, alignment: .trailing)
                    Picker("服务商", selection: $backend) {
                        ForEach(AccountBackend.allCases) { item in
                            Text(item.title).tag(item)
                        }
                    }
                    .pickerStyle(.segmented)
                    .labelsHidden()
                }
                GridRow {
                    Text("名称").foregroundStyle(.secondary).frame(width: 56, alignment: .trailing)
                    TextField("例如 work 或 personal", text: $name)
                        .textFieldStyle(.roundedBorder)
                }
            }
            if !trimmedName.isEmpty, let error = validationError {
                Label(error, systemImage: "exclamationmark.triangle.fill")
                    .font(.caption)
                    .foregroundStyle(.orange)
                    .fixedSize(horizontal: false, vertical: true)
            }
            Text("确认后将调用官方 CLI 打开浏览器完成登录（最长等待 10 分钟），不会记录或展示原始令牌日志。")
                .font(.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            HStack {
                Spacer()
                Button("取消") { onCancel() }.keyboardShortcut(.cancelAction)
                Button("开始浏览器登录") { onSubmit(backend, trimmedName) }
                    .keyboardShortcut(.defaultAction)
                    .buttonStyle(.borderedProminent)
                    .disabled(validationError != nil)
            }
        }
        .padding(16)
        .frame(width: 380)
        .font(.system(size: 12))
    }
}
