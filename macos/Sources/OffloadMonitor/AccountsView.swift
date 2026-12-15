import SwiftUI

/// Peer of Profiles in Settings: Chinese `账号管理` center for Codex, native Claude, and AGY accounts.
struct AccountsView: View {
    @ObservedObject var accounts: AccountsModel
    @ObservedObject var profiles: ProfilesModel
    let openProfiles: () -> Void

    @State private var selectedID: String = ""
    @State private var showingAddSheet = false
    @State private var confirmLoginTarget: ManagedAccount?

    private var entries: [ManagedAccount] { accounts.snapshot?.accounts ?? [] }
    private var groups: [AccountsProviderGroup] { accounts.snapshot?.groupedByProvider ?? [] }
    private var selected: ManagedAccount? {
        entries.first { $0.id == selectedID } ?? entries.first
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            header
            gatewayReferral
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
            Text("账号管理").font(.headline)
            if let snap = accounts.snapshot {
                Text("\(snap.readyCount) / \(snap.accounts.count) 可用")
                    .font(.caption).foregroundStyle(.secondary)
            }
            Spacer()
            if accounts.loading {
                ProgressView().controlSize(.small)
            }
            Button { accounts.refresh() } label: { Image(systemName: "arrow.clockwise") }
                .buttonStyle(.borderless)
                .disabled(accounts.loading || !accounts.isAvailable)
                .help("刷新账号列表")
            Button { showingAddSheet = true } label: { Label("添加账号", systemImage: "plus") }
                .disabled(!accounts.isAvailable || accounts.activeLogin != nil)
        }
    }

    private var gatewayReferral: some View {
        HStack(spacing: 8) {
            Image(systemName: "info.circle").foregroundStyle(.secondary)
            Text("第三方 API 代理或 Token 网关配置请在「Profiles」中管理。")
                .font(.caption)
                .foregroundStyle(.secondary)
                .lineLimit(1)
                .truncationMode(.tail)
            Spacer(minLength: 4)
            Button("前往 Profiles") { openProfiles() }
                .controlSize(.small)
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 6)
        .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 8))
        .overlay(RoundedRectangle(cornerRadius: 8).stroke(.quaternary))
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
        } else if entries.isEmpty {
            VStack(spacing: 8) {
                Text("尚无托管账号")
                    .font(.subheadline.weight(.medium))
                Text("点击右上角「添加账号」通过官方 CLI 打开浏览器登录，支持 Codex、Claude 原生与 AGY。")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.center)
                    .frame(maxWidth: 360)
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
        } else {
            ScrollView {
                VStack(spacing: 12) {
                    ForEach(groups) { group in
                        providerSection(group)
                    }
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            if let current = selected {
                detailCard(current)
            }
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
                    Button { selectedID = account.id } label: {
                        accountRow(account).contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                    .background(selected?.id == account.id ? Color.accentColor.opacity(0.14) : Color.clear)
                    .accessibilityAddTraits(selected?.id == account.id ? .isSelected : [])
                }
            }
            .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 9))
            .clipShape(RoundedRectangle(cornerRadius: 9))
            .overlay(RoundedRectangle(cornerRadius: 9).stroke(.quaternary))
        }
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
                .frame(width: 24, height: 24)
                .background(.quaternary, in: RoundedRectangle(cornerRadius: 6))

            VStack(alignment: .leading, spacing: 2) {
                Text(account.name).fontWeight(.medium)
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
            } else if let quota {
                HStack(spacing: 6) {
                    if let frac = quota.lowestRemainingFraction, !quota.allExhausted {
                        ProgressView(value: min(1, max(0, frac)))
                            .frame(width: 44)
                            .tint(quota.tint)
                    }
                    Text(quota.headline)
                        .font(.caption)
                        .foregroundStyle(quota.tint)
                }
            } else if let tag = status.shortIssueTag {
                Text(tag)
                    .font(.caption)
                    .foregroundStyle(status.tint)
            }
        }
        .lineLimit(1)
        .padding(.horizontal, 10)
        .frame(height: 44)
        .help("\(account.name) · \(status.label) · \(profileSummary)")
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
                Text(account.name)
                    .bold()
                    .lineLimit(1)
                    .truncationMode(.middle)
                Text(status.label)
                    .foregroundStyle(status.tint)
                    .fixedSize()
                Spacer(minLength: 4)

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

            if let quota {
                Text(quota.detailLine)
                    .font(.caption)
                    .foregroundStyle(quota.tint == .green ? .secondary : quota.tint)
                    .lineLimit(1)
                    .truncationMode(.tail)
                    .help(quota.detailLine)
            }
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
        selectedID = entries.first?.id ?? ""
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
