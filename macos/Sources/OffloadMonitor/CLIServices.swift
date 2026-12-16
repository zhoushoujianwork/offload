import Foundation

enum CLIError: LocalizedError, Equatable {
    case unavailable
    case launch
    case timedOut
    case tooLarge
    /// A failure message that is already safe to show.
    case failed(String)
    case badOutput(String)
    case invalidArgument(String)

    var errorDescription: String? {
        switch self {
        case .unavailable: return StatsError.cliNotFound.errorDescription
        case .launch: return "Could not start the offload command."
        case .timedOut: return "The offload command did not answer in time."
        case .tooLarge: return "The offload command produced more output than expected."
        case .failed(let m): return m
        case .badOutput(let m): return "The offload command returned unreadable data (\(m)). The app and the bundled command may be out of sync."
        case .invalidArgument(let m): return m
        }
    }
}

/// Runs the bundled `offload` for profile and agent-skill management. Request bodies (which may hold a
/// secret) go through stdin only, never argv, and nothing from stdin or stdout is logged.
struct OffloadCLI {
    static let defaultAccountLoginTimeout: TimeInterval = 600
    static let accountCheckTimeout: TimeInterval = 60

    var executable: URL
    var timeout: TimeInterval = 15
    var accountLoginTimeout: TimeInterval = OffloadCLI.defaultAccountLoginTimeout

    func run(_ args: [String], stdin: Data? = nil, secrets: [String] = [], maxOutput: Int = 2_000_000,
             control: ProcessControl? = nil, commandTimeout: TimeInterval? = nil,
             acceptedStatuses: Set<Int32> = [0]) async throws -> Data {
        try await runOutput(args, stdin: stdin, secrets: secrets, maxOutput: maxOutput,
                            control: control, commandTimeout: commandTimeout,
                            acceptedStatuses: acceptedStatuses).stdout
    }

    private func runOutput(_ args: [String], stdin: Data? = nil, secrets: [String] = [],
                           maxOutput: Int = 2_000_000, control: ProcessControl? = nil,
                           commandTimeout: TimeInterval? = nil,
                           acceptedStatuses: Set<Int32> = [0]) async throws -> ProcessOutput {
        let control = control ?? ProcessControl(intGrace: 1, termGrace: 1)
        let out: ProcessOutput
        do {
            out = try await withTaskCancellationHandler {
                try Task.checkCancellation()
                return try await ProcessRunner.run(executable: executable, arguments: args,
                    environment: ChatCommand.environment(),
                    timeout: commandTimeout ?? timeout, maxOutput: maxOutput, stdin: stdin, control: control)
            } onCancel: { control.cancel() }
        } catch is CancellationError { throw CancellationError() }
        catch { throw CLIError.launch }
        if out.timedOut { throw CLIError.timedOut }
        if out.cancelled || Task.isCancelled { throw CancellationError() }
        if out.truncated { throw CLIError.tooLarge }
        guard !out.signalled else { throw CLIError.failed("The offload command was terminated by a signal.") }
        guard acceptedStatuses.contains(out.status) else {
            throw CLIError.failed(Self.sanitize(stderr: out.stderr, secrets: secrets, status: out.status))
        }
        return out
    }

    /// First line of stderr, trimmed and bounded, with any secret removed. Falls back to a generic message.
    static func sanitize(stderr: Data, secrets: [String], status: Int32) -> String {
        var line = String(decoding: stderr.prefix(2000), as: UTF8.self)
            .split(whereSeparator: \.isNewline).first.map(String.init)?
            .trimmingCharacters(in: .whitespaces) ?? ""
        if line.hasPrefix("offload:") { line = String(line.dropFirst("offload:".count)).trimmingCharacters(in: .whitespaces) }
        for s in secrets where s.count >= 3 && line.contains(s) { line = "" }
        if line.isEmpty || line.unicodeScalars.contains(where: { $0.value < 0x20 }) {
            return "The offload command failed (exit \(status))."
        }
        return line.count > 200 ? String(line.prefix(200)) + "…" : line
    }

    // MARK: Profiles

    static func validArgumentName(_ name: String) -> Bool {
        !name.isEmpty && name.count <= 128 && !name.hasPrefix("-") && !name.unicodeScalars.contains { $0.value < 0x20 }
    }

    func profiles() async throws -> ProfilesSnapshot {
        try ProfilesSnapshot.decode(try await run(["profiles", "--json"]))
    }

    /// Existing text-mode command: `offload default <name>`.
    func useProfile(_ name: String) async throws {
        guard Self.validArgumentName(name) else { throw CLIError.invalidArgument("That profile name cannot be selected from here.") }
        _ = try await run(["default", name])
    }

    /// Arguments for `offload default --caller <id> <profile>` (set) or `... --clear` (follow the global default).
    static func callerDefaultArguments(_ caller: CallerDefaultCaller, profile: String?, fallbacks: [String] = []) -> [String]? {
        guard let profile else { return ["default", "--caller", caller.rawValue, "--clear"] }
        guard validArgumentName(profile) else { return nil }
        if !fallbacks.isEmpty {
            guard fallbacks.allSatisfy(validArgumentName), Set(fallbacks + [profile]).count == fallbacks.count + 1 else { return nil }
            return ["default", "--caller", caller.rawValue, "--pool", profile] + fallbacks
        }
        return ["default", "--caller", caller.rawValue, profile]
    }

    /// Sets (or, with a nil profile, clears) the default profile of one caller. The global default is untouched.
    func setCallerDefault(_ caller: CallerDefaultCaller, profile: String?, fallbacks: [String] = []) async throws {
        guard let args = Self.callerDefaultArguments(caller, profile: profile, fallbacks: fallbacks) else {
            throw CLIError.invalidArgument("That profile name cannot be selected from here.")
        }
        _ = try await run(args)
    }

    struct ProfileTestResult {
        var snapshot: ProfilesSnapshot
        var succeeded: Bool
    }

    /// Exit 1 is a completed failed probe; availability may remain unchanged for transient failures.
    /// Launch failures, timeouts, cancellation and unexpected exits remain visible errors.
    static let profileTestTimeout: TimeInterval = 130

    func testProfile(_ name: String, control: ProcessControl = ProcessControl(intGrace: 1, termGrace: 1)) async throws -> ProfileTestResult {
        guard Self.validArgumentName(name) else { throw CLIError.invalidArgument("That profile name cannot be tested from here.") }
        let probe = try await runOutput(["profile", "test", name], control: control,
                          commandTimeout: max(timeout, Self.profileTestTimeout), acceptedStatuses: [0, 1])
        try Task.checkCancellation()
        let snapshot = try ProfilesSnapshot.decode(try await run(["profiles", "--json"], control: control))
        return ProfileTestResult(snapshot: snapshot, succeeded: probe.status == 0)
    }

    func deleteProfile(_ request: ProfileDeleteRequest) async throws -> ProfilesSnapshot {
        guard Self.validArgumentName(request.name) else { throw CLIError.invalidArgument("That profile name cannot be deleted from here.") }
        return try ProfilesSnapshot.decode(try await run(request.arguments))
    }

    func saveProfile(_ request: ProfileSaveRequest) async throws -> ProfilesSnapshot {
        let body: Data
        do { body = try JSONEncoder().encode(request) } catch { throw CLIError.invalidArgument("The profile could not be encoded.") }
        let secrets = request.secret.map { [$0] } ?? []
        return try ProfilesSnapshot.decode(try await run(["profile", "save", "--json"], stdin: body, secrets: secrets))
    }

    // MARK: Global switch

    func switchStatus() async throws -> OffloadSwitch {
        try OffloadSwitch.decode(try await run(["status", "--json"]))
    }

    /// `offload enable|disable --json`. Exit 2 with a document means the switch was saved but the agent
    /// instructions were not fully updated; that document is still the truth, so it is returned, not thrown.
    func setOffloadEnabled(_ enabled: Bool) async throws -> OffloadSwitch {
        let out = try await runOutput([enabled ? "enable" : "disable", "--json"], acceptedStatuses: [0, 2])
        if out.status == 2 {
            guard let doc = try? OffloadSwitch.decode(out.stdout) else {
                throw CLIError.failed(Self.sanitize(stderr: out.stderr, secrets: [], status: out.status))
            }
            return doc
        }
        return try OffloadSwitch.decode(out.stdout)
    }

    // MARK: Managed accounts

    func accountsList() async throws -> AccountsSnapshot {
        try AccountsSnapshot.decode(try await run(["accounts", "list", "--json"]))
    }

    static func accountActionArguments(_ action: AccountAction, backend: String, name: String) -> [String]? {
        guard AccountValidation.validBackend(backend), AccountValidation.validName(name) else { return nil }
        return ["accounts", action.rawValue, backend, name]
    }

    static func safeAccountActionFailure(_ action: AccountAction) -> String {
        switch action {
        case .login: return "账号登录未完成，请检查浏览器授权后重试。"
        case .check: return "账号检测失败，请稍后重试或重新登录。"
        case .enable: return "启用账号失败，请稍后重试。"
        case .delete: return "删除失败。请刷新账号，检查默认配置、候选列表、运行中任务及定时任务的引用。"
        case .disable: return "停用账号失败，请稍后重试。"
        }
    }

    /// Runs `offload accounts login|check|enable|disable <backend> <name>`.
    /// Exit 0 is success (no JSON expected). Never surfaces raw stdout/stderr or secrets.
    func runAccountAction(_ action: AccountAction, backend: String, name: String, expectedProfiles: [String]? = nil,
                          control: ProcessControl? = nil) async throws {
        guard var args = Self.accountActionArguments(action, backend: backend, name: name) else {
            throw CLIError.invalidArgument("无效的账号参数。")
        }
        if action == .delete {
            guard let expectedProfiles else { throw CLIError.invalidArgument("请先确认关联 Profile。") }
            args += ["--profiles-json", String(decoding: try JSONEncoder().encode(expectedProfiles), as: UTF8.self)]
        }
        let actionTimeout: TimeInterval
        switch action {
        case .login: actionTimeout = accountLoginTimeout
        case .check: actionTimeout = max(timeout, Self.accountCheckTimeout)
        case .enable, .disable, .delete: actionTimeout = timeout
        }
        do {
            _ = try await run(args, control: control, commandTimeout: actionTimeout)
        } catch CLIError.failed, CLIError.tooLarge {
            throw CLIError.failed(Self.safeAccountActionFailure(action))
        }
    }

    // MARK: Agent skills

    func agentStatus() async throws -> SkillsSnapshot {
        try SkillsSnapshot.decode(try await run(["agent", "status", "--json"]))
    }

    func setAgent(_ agent: String, enabled: Bool) async throws {
        guard AgentSkill.knownAgents.contains(agent) else { throw CLIError.invalidArgument("Unknown agent.") }
        _ = try await run(["agent", enabled ? "enable" : "disable", "--agent", agent, "--json"])
    }
}

// MARK: - History (read-only)

extension OffloadCLI {
    static let maxSearchBytes = 4096

    /// A page of conversations, latest first. The query goes through stdin as raw UTF-8 (never argv), capped at 4096 bytes.
    func historyList(search: String, offset: Int, limit: Int = 50) async throws -> HistoryList {
        var q = Data(search.utf8)
        if q.count > Self.maxSearchBytes {
            // Cut on a character boundary so the query stays valid UTF-8.
            var cut = Self.maxSearchBytes
            while cut > 0, (q[cut] & 0xC0) == 0x80 { cut -= 1 }
            q = q.prefix(cut)
        }
        let args = ["history", "list", "--json", "--limit", String(max(1, min(limit, 200))), "--offset", String(max(0, offset)), "--search-stdin"]
        return try HistoryList.decode(try await run(args, stdin: q, maxOutput: 16 << 20))
    }

    func historyShow(id: String) async throws -> HistoryDetail {
        guard Self.validArgumentName(id) else { throw CLIError.invalidArgument("That conversation cannot be opened.") }
        return try HistoryDetail.decode(try await run(["history", "show", "--json", "--id", id], maxOutput: 16 << 20))
    }
}
