import Foundation

/// Profile list and actions. Reads and writes are async with a timeout and never overlap; nothing here
/// writes configuration on load.
@MainActor
final class ProfilesModel: ObservableObject {
    static let staleAfter: TimeInterval = 30

    @Published private(set) var snapshot: ProfilesSnapshot?
    @Published private(set) var loadError: String?
    @Published private(set) var actionError: String?
    @Published private(set) var busy = false
    /// Profiles whose re-test is running. A second test of the same profile is refused.
    @Published private(set) var testing: Set<String> = []
    /// View-owned drafts report only their dirty bit, never credential contents.
    @Published var hasUnsavedEdits = false

    @Published private(set) var accountLoginOutput = ""
    @Published private(set) var accountLoginRunning = false
    private var accountLoginProcess: Process?
    private let cli: OffloadCLI?
    lazy var modelCatalog = ModelCatalogModel(cli: cli)
    @Published private(set) var refreshingQuota = false
    private var lastQuotaCheck: Date?
    private var accountPoller: Task<Void, Never>?
    private var lastLoad: Date?
    private var poller: Task<Void, Never>?
    private var batchTask: Task<Void, Never>?
    private var testControl: ProcessControl?
    private var batchCancelled = false
    private var lastAttempt: [String: Date] = [:]
    /// True while Offload is off. Profile checks make real model calls, so none start while it is true. The CLI
    /// refuses them as well; this keeps the App from even launching the command or showing a failure.
    var checksBlocked: () -> Bool = { false } {
        didSet { checksPaused = checksBlocked() }
    }
    /// Mirrors `checksBlocked` for views. `syncChecksPaused()` refreshes it when the switch changes.
    @Published private(set) var checksPaused = false
    func syncChecksPaused() { checksPaused = checksBlocked() }
    /// Shown when a check is refused because Offload is off.
    @Published private(set) var blockedNotice: String?
    private let now: () -> Date
    private let recoveryInterval: TimeInterval
    @Published private(set) var batchRunning = false
    @Published private(set) var batchCompleted = 0
    @Published private(set) var batchTotal = 0

    /// With `autoLoad`, reads once now and then every `refreshInterval`, so the header follows a default changed
    /// outside the app. Reads never overlap (a busy model skips the tick). Tests pass `autoLoad: false`.
    init(cli: OffloadCLI?, autoLoad: Bool = true, refreshInterval: TimeInterval = 15,
         recoveryInterval: TimeInterval = 30 * 60, now: @escaping () -> Date = Date.init) {
        self.cli = cli
        self.now = now
        self.recoveryInterval = max(0.05, recoveryInterval)
        if cli == nil { loadError = CLIError.unavailable.errorDescription }
        if autoLoad && cli != nil { startPolling(every: refreshInterval) }
    }

    deinit { poller?.cancel(); accountPoller?.cancel(); batchTask?.cancel(); testControl?.cancel() }

    /// Headless layout tests: shows the given state and never runs a command.
    init(testingSnapshot: ProfilesSnapshot?, error: String? = nil) {
        cli = nil
        now = Date.init
        recoveryInterval = 30 * 60
        snapshot = testingSnapshot
        loadError = error
    }

    /// Headless tests only.
    func setSnapshotForTesting(_ s: ProfilesSnapshot?) { snapshot = s }

    var isAvailable: Bool { cli != nil }

    /// A snapshot is on screen but the latest read failed, so it may no longer match the config.
    var isStale: Bool { snapshot != nil && loadError != nil }

    private func startPolling(every interval: TimeInterval) {
        poller = Task { [weak self] in
            while !Task.isCancelled {
                guard self != nil else { return }
                await self?.pollRecovery()
                try? await Task.sleep(nanoseconds: UInt64(max(0.05, interval) * 1_000_000_000))
            }
        }
    }

    /// Reload first, then test unchecked gateways and overdue unavailable profiles. Owned by AppState, not Settings.
    @Published private(set) var updatingModels = false
    private var modelControl: ProcessControl?
    private var nextModelPoll = Date.distantPast
    private var pendingLogins = Set<[String]>()

    func checkAfterLogin(_ backend: String, _ account: String) {
        pendingLogins.insert([backend, account])
        nextModelPoll = .distantPast
    }

    func updateModels(_ arguments: [String], automatic: Bool = false) async {
        guard let cli, !updatingModels, !busy, !Task.isCancelled else { return }
        let checks = arguments.count == 1 || automatic
        if checks && checksBlocked() { return }
        let control = ProcessControl(intGrace: 1, termGrace: 1)
        updatingModels = true
        modelControl = control
        defer { updatingModels = false; modelControl = nil }
        do {
            _ = try await cli.run(["profile", "upgrade"] + arguments, control: control, commandTimeout: 900)
        } catch {
            if !automatic && !control.isCancelled { actionError = message(error) }
        }
        if !Task.isCancelled { _ = await reload() }
    }

    func pollRecovery() async {
        guard await reload(), !Task.isCancelled else { return }
        await refreshQuota(automatic: true)
        await testUnavailable(automatic: true)
        guard !checksBlocked(), !busy, !updatingModels, !Task.isCancelled, now() >= nextModelPoll else { return }
        if let login = pendingLogins.first {
            pendingLogins.remove(login)
            await updateModels(["--login"] + login, automatic: true)
        } else if snapshot?.profiles.contains(where: {
            !$0.isDisabled && !$0.isUnavailable && $0.modelPolicy?.due(at: now()) == true
        }) == true {
            nextModelPoll = now().addingTimeInterval(300)
            await updateModels(["--due"], automatic: true)
        }
    }

    // Login is strictly user initiated. This timer asks the CLI for silent checks only.
    // The CLI filters by the last successful read. Polling sooner lets busy accounts retry.
    static let quotaPollInterval: TimeInterval = 30
    weak var managedAccounts: AccountsModel?

    func startAccountPolling() {
        guard accountPoller == nil, cli != nil else { return }
        accountPoller = Task { [weak self] in
            while !Task.isCancelled {
                guard self != nil else { return }
                await self?.syncManagedAccounts()
                do { try await Task.sleep(nanoseconds: UInt64(Self.quotaPollInterval * 1_000_000_000)) } catch { return }
            }
        }
    }

    private func syncManagedAccounts() async {
        guard let cli, !checksBlocked(), !Task.isCancelled, !accountLoginRunning else { return }
        do {
            let started = Date()
            let data = try await cli.run(["accounts", "sync", "--json"], commandTimeout: 40)
            guard !Task.isCancelled, !checksBlocked() else { return }
            if let result = try? AccountsSnapshot.decode(data) {
                managedAccounts?.acceptSync(result, started: started)
            }
            _ = await reload()
        } catch {
            // Keep the previous snapshot. Never open a browser from the polling task.
        }
    }

    func checkCodexQuota(_ account: String) async {
        guard let cli, !checksBlocked(), !refreshingQuota else { return }
        refreshingQuota = true
        defer { refreshingQuota = false }
        do {
            try await cli.runAccountAction(.check, backend: "codex", name: account)
        } catch {
            actionError = "暂时无法更新 Codex 额度，请稍后重试。"
        }
        if !Task.isCancelled { _ = await reload() }
    }

    // Each AGY account shares its quota cache with caller selection.
    func refreshQuota(automatic: Bool = false) async {
        guard let cli, !checksBlocked(), !refreshingQuota, !Task.isCancelled else { return }
        let entries = snapshot?.profiles.filter { $0.backend == "agy" && !$0.isDisabled } ?? []
        guard !entries.isEmpty else { return }
        if automatic, let previous = lastQuotaCheck,
           (0..<Self.quotaPollInterval).contains(now().timeIntervalSince(previous)) { return }
        refreshingQuota = true
        defer { refreshingQuota = false }
        lastQuotaCheck = now()
        do {
            // Re-read after completion so concurrent profile edits are never replaced.
            // The CLI queries each distinct AGY account serially, with a 15s deadline per account.
            let timeout = 5 + 15 * TimeInterval(Set(entries.map { $0.account ?? "" }).count)
            _ = try await cli.run(["profiles", "--json", automatic ? "--sync-quota" : "--refresh-quota"], commandTimeout: timeout)
            if !Task.isCancelled { _ = await reload() }
        } catch is CancellationError {
            return
        } catch {
            if !automatic { actionError = message(error) }
        }
    }

    func stopPolling() {
        poller?.cancel(); poller = nil
        accountPoller?.cancel(); accountPoller = nil
        cancelTests()
    }

    func cancelTests() {
        modelControl?.cancel()
        batchCancelled = true
        batchTask?.cancel()
        testControl?.cancel()
    }

    static let offNotice = "Offload is off, so profile checks are paused. Turn Offload on in Settings > Offload to check profiles."

    func nextRecovery(for entry: ProfileEntry) -> Date? {
        guard entry.isUnavailable, !checksBlocked(), entry.quota?.status != "exhausted" else { return nil }
        return (lastAttempt[entry.name] ?? entry.unavailableDate)?.addingTimeInterval(recoveryInterval)
    }

    func startUnavailableTests() {
        if checksBlocked() { blockedNotice = Self.offNotice; return }
        guard !busy, !batchRunning, batchTask == nil else { return }
        batchTask = Task { [weak self] in
            await self?.testUnavailable()
            self?.batchTask = nil
        }
    }

    private func shouldTest(_ entry: ProfileEntry, automatic: Bool) -> Bool {
        guard entry.gatewayAccount != true, !entry.isDisabled, entry.unavailableReason != "Account disabled or sign-in required",
              entry.quota?.status != "exhausted" else { return false }
        guard automatic else { return entry.isUnavailable }
        guard entry.isUnavailable || (entry.isClaudeGateway && entry.lastSuccessAt == nil) else { return false }
        // Even failures that never reach disk must not retry on every poll.
        let previous = lastAttempt[entry.name] ?? (entry.isUnavailable ? entry.unavailableDate : nil)
        guard let previous else { return true }
        return now().timeIntervalSince(previous) >= recoveryInterval
    }

    /// Shared serial lane for automatic and manual batches, single tests, reads and writes.
    func testUnavailable(automatic: Bool = false) async {
        if checksBlocked() {
            if !automatic { blockedNotice = Self.offNotice }
            return
        }
        guard cli != nil, !busy, !batchRunning, !Task.isCancelled else { return }
        let names = (snapshot?.profiles ?? []).filter { shouldTest($0, automatic: automatic) }.map(\.name)
        guard !names.isEmpty else { return }
        busy = true
        batchRunning = true
        batchCancelled = false
        batchCompleted = 0
        batchTotal = names.count
        actionError = nil
        defer { busy = false; batchRunning = false }
        for name in names {
            guard !Task.isCancelled, !batchCancelled else { break }
            // Each check re-reads config; honor removals, disabled accounts and newly recorded successes.
            guard let entry = snapshot?.entry(name), !entry.isDisabled else { continue }
            if automatic && !shouldTest(entry, automatic: true) { continue }
            _ = await performTest(name)
            guard !Task.isCancelled, !batchCancelled else { break }
            batchCompleted += 1
        }
    }

    func refresh() { Task { _ = await reload() } }

    func modelDefaults(_ args: [String] = []) async throws -> ModelDefaults {
        guard let cli else { throw CLIError.unavailable }
        let data = try await cli.run(["models", "default"] + args + ["--json"], commandTimeout: 25)
        return try JSONDecoder().decode(ModelDefaults.self, from: data)
    }

    func accountModelCatalog(_ id: String, refresh: Bool) async throws -> AccountModelCatalog {
        guard let cli else { throw CLIError.unavailable }
        var args = ["models", "account", "catalog", id, "--json"]
        if refresh { args.append("--refresh") }
        let data = try await cli.run(args, commandTimeout: 25)
        return try JSONDecoder().decode(AccountModelCatalog.self, from: data)
    }

    func saveAccountModelSelection(_ selection: AccountModelSelection) async throws {
        guard let cli else { throw CLIError.unavailable }
        let payload = try JSONEncoder().encode(selection)
        _ = try await cli.run(["models", "account", "save", "--json"], stdin: payload, commandTimeout: 25)
        if !checksPaused {
            modelCatalog.cancel()
            modelCatalog.start()
        }
    }

    func changeGateway(_ args: [String], stdin: Data? = nil, secrets: [String] = []) async -> Bool {
        guard let cli, !busy else { return false }
        busy = true
        defer { busy = false }
        actionError = nil
        do {
            _ = try await cli.run(["models", "gateway"] + args + ["--json"], stdin: stdin, secrets: secrets)
            let refreshed = await fetch(cli)
            if !refreshed { actionError = "已保存，账号列表暂未刷新。" }
            if !checksPaused {
                modelCatalog.cancel()
                modelCatalog.start(refresh: true)
            }
            return true
        } catch {
            actionError = message(error)
            return false
        }
    }

    func refreshIfStale() {
        if let t = lastLoad, now().timeIntervalSince(t) < Self.staleAfter, loadError == nil { return }
        refresh()
    }

    @discardableResult
    func reload() async -> Bool {
        guard let cli, !busy else { return false }
        busy = true
        defer { busy = false }
        return await fetch(cli)
    }

    private func fetch(_ cli: OffloadCLI) async -> Bool {
        do {
            snapshot = try await cli.profiles()
            loadError = nil
            lastLoad = now()
            return true
        } catch is CancellationError {
            return false
        } catch {
            loadError = message(error)
            return false
        }
    }

    /// Makes `name` the saved default for new runs, then re-reads. A failed switch changes nothing and re-reads nothing.
    @discardableResult
    func use(_ name: String) async -> Bool {
        guard let cli, !busy else { return false }
        busy = true
        defer { busy = false }
        actionError = nil
        do { try await cli.useProfile(name) } catch {
            actionError = message(error)
            return false
        }
        if !(await fetch(cli)) { actionError = "Switched, but the profile list could not be refreshed." }
        return true
    }

    func setCodexFallback(_ caller: CallerDefaultCaller, enabled: Bool) async {
        guard let cli, !busy else { return }
        busy = true
        defer { busy = false }
        actionError = nil
        do {
            _ = try await cli.run(["default", "--caller", caller.rawValue, "--managed-codex-fallback", enabled ? "on" : "off"])
            if !(await fetch(cli)) { actionError = "已保存，请刷新 Profile 列表。" }
        } catch { actionError = message(error) }
    }

    /// Sets (nil profile: clears) the default profile of one caller, then re-reads. Serialized with every other
    /// action through `busy`. A failed command changes nothing, shows its message and re-reads nothing.
    @discardableResult
    func setCallerDefault(_ caller: CallerDefaultCaller, profile: String?, fallbacks: [String] = []) async -> Bool {
        guard let cli, !busy else { return false }
        busy = true
        defer { busy = false }
        actionError = nil
        do { try await cli.setCallerDefault(caller, profile: profile, fallbacks: fallbacks) } catch {
            actionError = message(error)
            return false
        }
        if !(await fetch(cli)) { actionError = "Saved, but the profile list could not be refreshed." }
        return true
    }

    /// Creates or patches a profile. The reply is the refreshed redacted list.
    @discardableResult
    func save(_ request: ProfileSaveRequest) async -> Bool {
        guard let cli, !busy else { return false }
        busy = true
        defer { busy = false }
        actionError = nil
        do {
            snapshot = try await cli.saveProfile(request)
            loadError = nil
            lastLoad = now()
            return true
        } catch {
            actionError = message(error)
            return false
        }
    }

    @discardableResult
    func delete(_ request: ProfileDeleteRequest) async -> Bool {
        guard let cli, !busy else { return false }
        busy = true
        defer { busy = false }
        actionError = nil
        do {
            snapshot = try await cli.deleteProfile(request)
            loadError = nil
            lastLoad = now()
            return true
        } catch {
            actionError = message(error)
            return false
        }
    }

    /// Manual checks can test healthy profiles and bypass the automatic retry interval.
    @discardableResult
    func test(_ name: String) async -> Bool {
        if checksBlocked() { blockedNotice = Self.offNotice; return false }
        guard cli != nil, !busy, !batchRunning, !Task.isCancelled else { return false }
        busy = true
        defer { busy = false }
        actionError = nil
        return await performTest(name)
    }

    private func performTest(_ name: String) async -> Bool {
        // Re-check per profile: the switch can turn off in the middle of a batch.
        if checksBlocked() { return false }
        guard let cli, !testing.contains(name), !Task.isCancelled else { return false }
        let control = ProcessControl(intGrace: 1, termGrace: 1)
        testControl = control
        testing.insert(name)
        lastAttempt[name] = now()
        defer { testing.remove(name); testControl = nil }
        do {
            let result = try await cli.testProfile(name, control: control)
            try Task.checkCancellation()
            guard !control.isCancelled else { return false }
            snapshot = result.snapshot
            loadError = nil
            lastLoad = now()
            guard result.succeeded else {
                actionError = "The profile check failed (exit 1)."
                return false
            }
            return result.snapshot.entry(name)?.isUnavailable == false
        } catch is CancellationError {
            return false
        } catch {
            actionError = message(error)
            return false
        }
    }

    /// Headless tests only.
    func setTestingForTesting(_ names: Set<String>) { testing = names }

    func cancelAccountLogin() { accountLoginProcess?.terminate() }

    func addAccount(name: String) {
        guard let cli, !busy, !accountLoginRunning else { return }
        let process = Process()
        let pipe = Pipe()
        process.executableURL = cli.executable
        process.arguments = ["accounts", "add", name]
        process.environment = ChatCommand.environment()
        process.standardInput = FileHandle.nullDevice
        process.standardOutput = pipe
        process.standardError = pipe
        accountLoginOutput = "Starting Codex device sign-in…"
        accountLoginRunning = true
        accountLoginProcess = process
        pipe.fileHandleForReading.readabilityHandler = { [weak self] handle in
            let data = handle.availableData
            guard !data.isEmpty else { handle.readabilityHandler = nil; return }
            let text = String(decoding: data, as: UTF8.self)
            Task { @MainActor [weak self] in
                guard let self else { return }
                self.accountLoginOutput = String((self.accountLoginOutput + "\n" + text).suffix(8000))
            }
        }
        process.terminationHandler = { [weak self] finished in
            pipe.fileHandleForReading.readabilityHandler = nil
            Task { @MainActor [weak self] in
                guard let self else { return }
                self.accountLoginRunning = false
                self.accountLoginProcess = nil
                if finished.terminationStatus == 0 { self.checkAfterLogin("codex", name) }
                if finished.terminationStatus != 0 { self.actionError = "Account sign-in did not complete. Try again or import an existing sign-in." }
                _ = await self.reload()
            }
        }
        do { try process.run() } catch {
            pipe.fileHandleForReading.readabilityHandler = nil
            accountLoginRunning = false
            accountLoginProcess = nil
            actionError = "Could not start account sign-in."
        }
    }

    func importAccount(name: String, data: Data) async -> Bool {
        guard let cli, !busy else { return false }
        busy = true
        defer { busy = false }
        actionError = nil
        do {
            _ = try await cli.run(["accounts", "import", name], stdin: data)
            return await fetch(cli)
        } catch {
            actionError = message(error)
            return false
        }
    }

    func linkAccount(name: String, authURL: URL) async -> Bool {
        guard let cli, !busy, !accountLoginRunning else { return false }
        busy = true
        defer { busy = false }
        actionError = nil
        do {
            _ = try await cli.run(["accounts", "link", name, authURL.path])
            return await fetch(cli)
        } catch {
            actionError = message(error)
            return false
        }
    }

    func clearActionError() { actionError = nil; blockedNotice = nil }

    private func message(_ e: Error) -> String { (e as? LocalizedError)?.errorDescription ?? "The offload command failed." }
}

/// Agent skill status and one-click enable/disable. Operations are serialized, and state is re-read after
/// every operation, successful or not, so the display matches the files on disk.
@MainActor
final class AgentSkillsModel: ObservableObject {
    @Published private(set) var snapshot: SkillsSnapshot?
    @Published private(set) var loadError: String?
    @Published private(set) var actionError: String?
    @Published private(set) var busy = false
    @Published private(set) var busyAgent: String?

    private let cli: OffloadCLI?

    init(cli: OffloadCLI?) {
        self.cli = cli
        if cli == nil { loadError = CLIError.unavailable.errorDescription }
    }

    init(testingSnapshot: SkillsSnapshot?, error: String? = nil) {
        cli = nil
        snapshot = testingSnapshot
        loadError = error
    }

    var isAvailable: Bool { cli != nil }

    func refresh() { Task { _ = await reload() } }

    @discardableResult
    func reload() async -> Bool {
        guard let cli, !busy else { return false }
        busy = true
        defer { busy = false }
        return await fetch(cli)
    }

    private func fetch(_ cli: OffloadCLI) async -> Bool {
        do {
            snapshot = try await cli.agentStatus()
            loadError = nil
            return true
        } catch {
            loadError = message(error)
            return false
        }
    }

    @discardableResult
    func setEnabled(_ agent: String, _ enabled: Bool) async -> Bool {
        guard let cli, !busy else { return false }
        busy = true
        busyAgent = agent
        defer { busy = false; busyAgent = nil }
        actionError = nil
        var ok = true
        do { try await cli.setAgent(agent, enabled: enabled) } catch {
            ok = false
            actionError = message(error)
        }
        _ = await fetch(cli) // show the real state either way
        return ok
    }

    private func message(_ e: Error) -> String { (e as? LocalizedError)?.errorDescription ?? "The offload command failed." }
}

/// The persisted Offload on/off switch, shared with the CLI and every other front end. The state lives in the
/// CLI's configuration file, never here, so a change made anywhere shows up on the next read.
///
/// Turning the switch off never stops a running task. Stopping running tasks is a separate, explicit action.
@MainActor
final class OffloadSwitchModel: ObservableObject {
    @Published private(set) var current: OffloadSwitch?
    @Published private(set) var loadError: String?
    @Published private(set) var actionError: String?
    @Published private(set) var busy = false
    /// Set after a change whose agent instructions could not be updated; the switch itself was saved.
    @Published private(set) var instructionsNote: String?
    @Published private(set) var stopping = false
    @Published private(set) var stopResult: String?

    private let cli: OffloadCLI?
    private var poller: Task<Void, Never>?
    /// Callbacks run when the switch turns off, so background work can stop at once.
    var onDisabled: () -> Void = {}
    /// Runs after every applied state, so dependent models can refresh what they show.
    var onChanged: () -> Void = {}

    init(cli: OffloadCLI?, autoLoad: Bool = true, refreshInterval: TimeInterval = 3) {
        self.cli = cli
        if cli == nil { loadError = CLIError.unavailable.errorDescription }
        if autoLoad && cli != nil { startPolling(every: refreshInterval) }
    }

    /// Headless layout tests: shows the given state and never runs a command.
    init(testing: OffloadSwitch?, error: String? = nil) {
        cli = nil
        current = testing
        loadError = error
    }

    deinit { poller?.cancel() }

    var isAvailable: Bool { cli != nil }

    /// Nil until the first successful read. Callers that start model work must treat nil as "not known to be on"
    /// only for display; the CLI refuses the execution on its own either way.
    var isOff: Bool { current?.enabled == false }

    private func startPolling(every interval: TimeInterval) {
        poller = Task { [weak self] in
            while !Task.isCancelled {
                guard self != nil else { return }
                _ = await self?.reload()
                try? await Task.sleep(nanoseconds: UInt64(max(0.05, interval) * 1_000_000_000))
            }
        }
    }

    func stopPolling() { poller?.cancel(); poller = nil }

    func refresh() { Task { _ = await reload() } }

    @discardableResult
    func reload() async -> Bool {
        guard let cli, !busy else { return false }
        do {
            apply(try await cli.switchStatus())
            loadError = nil
            return true
        } catch is CancellationError {
            return false
        } catch {
            loadError = message(error)
            return false
        }
    }

    private func apply(_ next: OffloadSwitch) {
        let wasOn = current?.enabled != false
        current = next
        onChanged()
        if !next.enabled && wasOn { onDisabled() }
        if next.enabled { instructionsNote = nil }
    }

    @discardableResult
    func setEnabled(_ enabled: Bool) async -> Bool {
        guard let cli, !busy else { return false }
        busy = true
        defer { busy = false }
        actionError = nil
        stopResult = nil
        do {
            let next = try await cli.setOffloadEnabled(enabled)
            apply(next)
            loadError = nil
            instructionsNote = next.instructions.flatMap { $0.updated ? nil : $0.error }
            return next.enabled == enabled
        } catch {
            actionError = message(error)
            _ = await fetchQuietly(cli) // show the real state either way
            return false
        }
    }

    private func fetchQuietly(_ cli: OffloadCLI) async -> Bool {
        do { apply(try await cli.switchStatus()); loadError = nil; return true } catch { return false }
    }

    /// Explicit, separate from turning the switch off: asks each running task to stop, the same request as the
    /// task window's Stop button. Queued tasks are not started in any case while the switch is off.
    func stopRunning(runIDs: [String]) async {
        guard let cli, !stopping else { return }
        stopping = true
        defer { stopping = false }
        stopResult = nil
        var stopped = 0, failed = 0
        for id in runIDs {
            do { _ = try await cli.task("stop", id: id); stopped += 1 } catch { failed += 1 }
        }
        stopResult = failed == 0 ? "Asked \(stopped) task\(stopped == 1 ? "" : "s") to stop."
                                 : "Asked \(stopped) to stop; \(failed) could not be stopped."
        _ = await fetchQuietly(cli)
    }

    func clearActionError() { actionError = nil }

    private func message(_ e: Error) -> String { (e as? LocalizedError)?.errorDescription ?? "The offload command failed." }
}
