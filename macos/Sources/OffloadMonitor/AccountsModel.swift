import Foundation

/// Managed multi-provider accounts (`offload accounts list|login|check|enable|disable`).
/// All operations are async and non-blocking. Browser login runs only on explicit user action,
/// allows up to 10 minutes, and never exposes raw CLI stdout/stderr or tokens.
@MainActor
final class AccountsModel: ObservableObject {
    static let staleAfter: TimeInterval = 30

    struct ActiveLogin: Equatable {
        var backend: String
        var name: String
        var isNew: Bool
        var id: String { "\(backend)/\(name)" }
    }

    @Published private(set) var snapshot: AccountsSnapshot?
    @Published private(set) var loadError: String?
    @Published private(set) var actionError: String?
    @Published private(set) var notice: String?
    @Published private(set) var loading = false
    @Published private(set) var busyAccounts: Set<String> = []
    @Published private(set) var activeLogin: ActiveLogin?

    /// Notifies peer models (such as `ProfilesModel`) after any account mutation without blocking.
    var onLogin: ((String, String) -> Void)?
    var onDidChangeAccounts: (() -> Void)?

    private let cli: OffloadCLI?
    private let now: () -> Date
    private var lastLoad: Date?
    private var loginTask: Task<Void, Never>?
    private var loginControl: ProcessControl?
    private var loginCancelledByUser = false

    init(cli: OffloadCLI?, now: @escaping () -> Date = Date.init) {
        self.cli = cli
        self.now = now
        if cli == nil { loadError = "未找到 offload 命令，无法读取账号列表。" }
    }

    /// Headless layout and render tests: displays the provided snapshot without running any CLI command.
    init(testingSnapshot: AccountsSnapshot?, error: String? = nil, activeLogin: ActiveLogin? = nil) {
        cli = nil
        now = Date.init
        snapshot = testingSnapshot
        loadError = error
        self.activeLogin = activeLogin
    }

    deinit {
        loginControl?.cancel()
        loginTask?.cancel()
    }

    var isAvailable: Bool { cli != nil }
    var busy: Bool { loading || !busyAccounts.isEmpty || activeLogin != nil }

    func isBusy(accountID: String) -> Bool {
        busyAccounts.contains(accountID) || activeLogin?.id == accountID
    }

    func refresh() {
        Task { _ = await reload() }
    }

    /// Publish background quota updates even when the account page stays open.
    func acceptSync(_ result: AccountsSnapshot, started: Date) {
        guard !busy, lastLoad.map({ $0 <= started }) ?? true else { return }
        if snapshot != result { snapshot = result }
        lastLoad = now()
        loadError = nil
    }

    func refreshIfStale() {
        if let lastLoad, now().timeIntervalSince(lastLoad) < Self.staleAfter, loadError == nil { return }
        refresh()
    }

    @discardableResult
    func reload() async -> Bool {
        guard let cli, !loading else { return false }
        loading = true
        defer { loading = false }
        do {
            snapshot = try await cli.accountsList()
            loadError = nil
            lastLoad = now()
            return true
        } catch is CancellationError {
            return false
        } catch {
            loadError = Self.safeLoadError(error)
            return false
        }
    }

    /// Runs `check`, `enable`, or `disable` for one account and refreshes both accounts and profiles afterwards.
    @discardableResult
    func perform(_ action: AccountAction, backend: String, name: String, expectedProfiles: [String]? = nil) async -> Bool {
        guard action != .login else {
            return await loginAndWait(backend: backend, name: name, isNew: false)
        }
        guard let cli else { return false }
        guard AccountValidation.validBackend(backend), AccountValidation.validName(name) else {
            actionError = "无效的账号参数。"
            return false
        }
        let id = "\(backend)/\(name)"
        guard !isBusy(accountID: id) else { return false }
        busyAccounts.insert(id)
        actionError = nil
        notice = nil
        defer { busyAccounts.remove(id) }

        var succeeded = false
        do {
            try await cli.runAccountAction(action, backend: backend, name: name, expectedProfiles: expectedProfiles)
            succeeded = true
            notice = Self.successNotice(action, backend: backend, name: name)
        } catch is CancellationError {
            return false
        } catch {
            actionError = Self.safeActionError(action, error: error)
        }

        _ = await reload()
        onDidChangeAccounts?()
        return succeeded
    }

    /// Starts an official-CLI browser login in the background without blocking UI navigation.
    /// Must only be invoked from an explicit user click (and after explicit confirmation for broken/linked accounts).
    func startLogin(backend: String, name: String, isNew: Bool = false) {
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard cli != nil, activeLogin == nil else { return }
        guard AccountValidation.validBackend(backend), AccountValidation.validName(trimmed) else {
            actionError = "账号名称或服务商无效。"
            return
        }
        let id = "\(backend)/\(trimmed)"
        guard !busyAccounts.contains(id) else { return }

        loginTask = Task { [weak self] in
            guard let self else { return }
            _ = await self.executeLogin(backend: backend, name: trimmed, isNew: isNew)
            self.loginTask = nil
        }
    }

    /// Async entry point for deterministic testing of the full login lifecycle.
    @discardableResult
    func loginAndWait(backend: String, name: String, isNew: Bool = false) async -> Bool {
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard cli != nil, activeLogin == nil else { return false }
        guard AccountValidation.validBackend(backend), AccountValidation.validName(trimmed) else {
            actionError = "账号名称或服务商无效。"
            return false
        }
        let id = "\(backend)/\(trimmed)"
        guard !busyAccounts.contains(id) else { return false }
        return await executeLogin(backend: backend, name: trimmed, isNew: isNew)
    }

    func cancelLogin() {
        loginCancelledByUser = true
        loginControl?.cancel()
        loginTask?.cancel()
    }

    func clearFeedback() {
        actionError = nil
        notice = nil
    }

    private func executeLogin(backend: String, name: String, isNew: Bool) async -> Bool {
        guard let cli else { return false }
        let id = "\(backend)/\(name)"
        let control = ProcessControl(intGrace: 1, termGrace: 1)
        loginCancelledByUser = false
        loginControl = control
        activeLogin = ActiveLogin(backend: backend, name: name, isNew: isNew)
        busyAccounts.insert(id)
        actionError = nil
        notice = nil

        var succeeded = false
        var wasCancelled = false
        do {
            try await cli.runAccountAction(.login, backend: backend, name: name, control: control)
            succeeded = true
            notice = isNew ? "已添加并登录账号「\(name)」。" : "账号「\(name)」已完成登录。"
        } catch is CancellationError {
            wasCancelled = true
            notice = "已取消登录。"
        } catch {
            if let cliError = error as? CLIError, cliError == .timedOut {
                actionError = Self.safeActionError(.login, error: cliError)
            } else if loginCancelledByUser {
                wasCancelled = true
                notice = "已取消登录。"
            } else {
                actionError = Self.safeActionError(.login, error: error)
            }
        }

        busyAccounts.remove(id)
        activeLogin = nil
        loginControl = nil
        loginCancelledByUser = false

        _ = await reload()
        onDidChangeAccounts?()
        if succeeded && !wasCancelled { onLogin?(backend, name) }
        return succeeded && !wasCancelled
    }

    private static func successNotice(_ action: AccountAction, backend: String, name: String) -> String {
        switch action {
        case .check: return "已完成账号检测：\(name)"
        case .enable: return "已启用账号：\(name)"
        case .delete: return "已删除账号及关联 Profile · \(name)"
        case .disable: return "已停用账号：\(name)"
        case .login: return "账号「\(name)」已完成登录。"
        }
    }

    private static func safeLoadError(_ error: Error) -> String {
        guard let cliError = error as? CLIError else { return "无法读取账号列表，请稍后重试。" }
        switch cliError {
        case .unavailable: return "未找到 offload 命令，无法读取账号列表。"
        case .launch: return "无法启动 offload 命令。"
        case .timedOut: return "读取账号列表超时，请稍后重试。"
        case .tooLarge, .badOutput: return "账号列表返回格式异常，请确认 App 与 CLI 版本一致。"
        case .failed, .invalidArgument: return "无法读取账号列表，请稍后重试。"
        }
    }

    private static func safeActionError(_ action: AccountAction, error: Error) -> String {
        guard let cliError = error as? CLIError else {
            return OffloadCLI.safeAccountActionFailure(action)
        }
        switch cliError {
        case .unavailable: return "未找到 offload 命令。"
        case .launch: return "无法启动 offload 命令。"
        case .timedOut:
            return action == .login ? "账号登录超时（已超过 10 分钟），请重试。" : "操作超时，请稍后重试。"
        case .invalidArgument: return "无效的账号参数。"
        case .tooLarge, .badOutput, .failed:
            return OffloadCLI.safeAccountActionFailure(action)
        }
    }
}
