import AppKit
import SwiftUI
import XCTest
@testable import OffloadMonitor

final class AccountCenterTests: XCTestCase {
    // MARK: - Decode, grouping & validation

    func testAccountsListDecodeAndProviderGrouping() throws {
        let json = """
        {
          "accounts": [
            {"backend":"codex","name":"work","status":"ready","profiles":["cx-work","cx-fast"],"checked_at":"2026-12-15T10:15:00Z"},
            {"backend":"codex","name":"legacy-link","status":"linked","profiles":["cx-old"]},
            {"backend":"codex","name":"bad-cred","status":"broken","profiles":[],"checked_at":"2026-12-15T09:00:00.250Z"},
            {"backend":"claude","name":"personal","status":"login_required","profiles":["claude-native"]},
            {"backend":"claude","name":"paused","status":"disabled","profiles":null},
            {"backend":"agy","name":"pro","status":"unchecked","profiles":["agy-gemini","agy-claude"]}
          ]
        }
        """
        let snap = try AccountsSnapshot.decode(Data(json.utf8))
        XCTAssertEqual(snap.accounts.count, 6)
        XCTAssertEqual(snap.readyCount, 1)
        XCTAssertEqual(snap.accounts[4].profiles, [])
        XCTAssertNotNil(snap.accounts[0].checkedDate)
        XCTAssertNotNil(snap.accounts[2].checkedDate)
        XCTAssertNil(snap.accounts[1].checkedDate)

        let groups = snap.groupedByProvider
        XCTAssertEqual(groups.map(\.provider), ["codex", "claude", "agy"])
        XCTAssertEqual(groups.map { $0.accounts.count }, [3, 2, 1])

        // Confirmation policy: broken and linked require explicit confirmation; others do not.
        XCTAssertTrue(AccountStatus(raw: "broken").needsConfirmationForLogin)
        XCTAssertTrue(AccountStatus(raw: "linked").needsConfirmationForLogin)
        XCTAssertFalse(AccountStatus(raw: "ready").needsConfirmationForLogin)
        XCTAssertFalse(AccountStatus(raw: "unchecked").needsConfirmationForLogin)
        XCTAssertFalse(AccountStatus(raw: "login_required").needsConfirmationForLogin)
        XCTAssertFalse(AccountStatus(raw: "disabled").needsConfirmationForLogin)

        XCTAssertNotNil(AccountStatus(raw: "login_required").issueMessage)
        XCTAssertNotNil(AccountStatus(raw: "broken").issueMessage)
        XCTAssertNotNil(AccountStatus(raw: "linked").issueMessage)
        XCTAssertNil(AccountStatus(raw: "ready").issueMessage)

        // Empty / null arrays decode safely; missing key or garbage fails.
        XCTAssertEqual(try AccountsSnapshot.decode(Data(#"{"accounts":[]}"#.utf8)).accounts, [])
        XCTAssertEqual(try AccountsSnapshot.decode(Data(#"{"accounts":null}"#.utf8)).accounts, [])
        XCTAssertThrowsError(try AccountsSnapshot.decode(Data("{}".utf8)))
        XCTAssertThrowsError(try AccountsSnapshot.decode(Data("not-json".utf8)))

        // Validation for new accounts.
        XCTAssertFalse(AccountValidation.validName("work_1"))
        XCTAssertFalse(AccountValidation.validName("Work"))
        XCTAssertNil(AccountValidation.validateNew(backend: "claude", name: "work-1", existing: snap.accounts))
        XCTAssertNotNil(AccountValidation.validateNew(backend: "codex", name: "work", existing: snap.accounts))
        XCTAssertNotNil(AccountValidation.validateNew(backend: "codex", name: "-bad", existing: snap.accounts))
        XCTAssertNotNil(AccountValidation.validateNew(backend: "other", name: "ok", existing: snap.accounts))
    }

    func testAgyQuotaSummaryFromAssociatedProfiles() throws {
        var gemini = ProfileEntry(account: "pro", name: "agy-gemini", backend: "agy", baseUrl: "", baseUrlRedacted: false,
                                  model: "gemini", endpoint: "", reasoningEffort: "", serviceTier: "", authMode: "native")
        gemini.quota = ProfileQuota(status: "available", remainingFraction: 0.68)
        var claude = ProfileEntry(account: "pro", name: "agy-claude", backend: "agy", baseUrl: "", baseUrlRedacted: false,
                                  model: "claude", endpoint: "", reasoningEffort: "", serviceTier: "", authMode: "native")
        claude.quota = ProfileQuota(status: "exhausted", remainingFraction: 0)
        var other = ProfileEntry(account: "other", name: "agy-other", backend: "agy", baseUrl: "", baseUrlRedacted: false,
                                 model: "gemini", endpoint: "", reasoningEffort: "", serviceTier: "", authMode: "native")
        other.quota = ProfileQuota(status: "available", remainingFraction: 0.95)

        let agyAcc = ManagedAccount(backend: "agy", name: "pro", status: "ready", profiles: ["agy-gemini", "agy-claude"])
        let summary = try XCTUnwrap(AccountQuotaSummary.forAccount(agyAcc, profiles: [gemini, claude, other]))
        XCTAssertEqual(summary.items.count, 2)
        XCTAssertTrue(summary.hasExhausted)
        XCTAssertFalse(summary.allExhausted)
        XCTAssertEqual(summary.lowestRemainingFraction, 0.68)
        XCTAssertTrue(summary.headline.contains("68%"))
        XCTAssertTrue(summary.detailLine.contains("agy-gemini"))
        XCTAssertTrue(summary.detailLine.contains("agy-claude"))

        // Non-AGY account never displays AGY quota.
        let codexAcc = ManagedAccount(backend: "codex", name: "pro", status: "ready", profiles: ["agy-gemini"])
        XCTAssertNil(AccountQuotaSummary.forAccount(codexAcc, profiles: [gemini]))
    }

    func testAccountPoolIdentityAndEffectiveDisable() throws {
        let snap = try ProfilesSnapshot.decode(Data(Fixtures.profiles(["agy", "agy-gemini", "agy-claude", "remote"].map {
            Fixtures.profile(name: $0, backend: "agy", auth: "native")
        }).utf8))
        var list = snap.profiles
        for i in list.indices {
            list[i].quota = ProfileQuota(status: "exhausted", group: i == 2 ? "group B" : "group A")
        }
        list[3].account = "remote"
        let account = ManagedAccount(backend: "agy", name: "remote", status: "ready", profiles: ["remote"])
        let system = AccountOverview.unmanaged(list, accounts: [account])
        let pools = try XCTUnwrap(AccountQuotaSummary.pools(system))
        XCTAssertEqual(pools.items.map(\.title), ["group A", "group B"])
        XCTAssertEqual(pools.items[0].profileNames, ["agy", "agy-gemini"])
        XCTAssertEqual(AccountQuotaSummary.forAccount(account, profiles: list)?.items.first?.profileNames, ["remote"])
        XCTAssertEqual(AccountOverview.issue([], profiles: system)?.message, "Antigravity 系统账号 · 2 个额度池耗尽")
        list[3].accountDisabled = true
        XCTAssertEqual(list[3].health, .disabled)
        XCTAssertTrue(list[3].isDisabled)
        XCTAssertFalse(list[3].disabled == true)
    }

    // MARK: - Profile editor account binding

    func testProfileEditorAccountBindingAndLegacyPreservation() throws {
        func encodeDict(_ r: ProfileSaveRequest) throws -> [String: Any] {
            try XCTUnwrap(JSONSerialization.jsonObject(with: JSONEncoder().encode(r)) as? [String: Any])
        }

        // 1. Native Claude: bind optional account.
        var claudeNew = ProfileDraft.new()
        claudeNew.name = "claude-pro"
        claudeNew.backend = "claude"
        claudeNew.model = "sonnet"
        claudeNew.credential = .native
        claudeNew.account = "work"
        let claudeReq = try encodeDict(claudeNew.request(existingNames: []))
        XCTAssertEqual(claudeReq["account"] as? String, "work")
        XCTAssertEqual(claudeReq["auth_mode"] as? String, "native")
        XCTAssertNil(claudeReq["codex_account"])
        XCTAssertNil(claudeReq["secret"])

        // 2. Native Claude: unbound legacy stays omitted when editing another field.
        let legacyClaudeEntry = ProfileEntry(account: nil, name: "claude-legacy", backend: "claude", baseUrl: "",
                                             baseUrlRedacted: false, model: "sonnet", endpoint: "", reasoningEffort: "",
                                             serviceTier: "", authMode: "native")
        var legacyClaudeDraft = ProfileDraft(editing: legacyClaudeEntry)
        legacyClaudeDraft.model = "opus"
        let legacyClaudeReq = try encodeDict(legacyClaudeDraft.request(existingNames: []))
        XCTAssertNil(legacyClaudeReq["account"], "unbound legacy profile must not emit account")

        // 3. Native Claude: clearing bound account sends empty string.
        let boundClaudeEntry = ProfileEntry(account: "work", name: "claude-bound", backend: "claude", baseUrl: "",
                                            baseUrlRedacted: false, model: "sonnet", endpoint: "", reasoningEffort: "",
                                            serviceTier: "", authMode: "native")
        var clearClaudeDraft = ProfileDraft(editing: boundClaudeEntry)
        XCTAssertFalse(clearClaudeDraft.isDirty)
        clearClaudeDraft.account = ""
        XCTAssertTrue(clearClaudeDraft.isDirty)
        XCTAssertTrue(clearClaudeDraft.hasChanges(existingNames: []))
        let clearClaudeReq = try encodeDict(clearClaudeDraft.request(existingNames: []))
        XCTAssertEqual(clearClaudeReq["account"] as? String, "")

        // 4. Switching bound native Claude to gateway clears account.
        var switchGatewayDraft = ProfileDraft(editing: boundClaudeEntry)
        switchGatewayDraft.credential = .token
        switchGatewayDraft.baseURL = "https://gw.example/v1"
        switchGatewayDraft.secret = "sk-test-token"
        let switchGatewayReq = try encodeDict(switchGatewayDraft.request(existingNames: []))
        XCTAssertEqual(switchGatewayReq["account"] as? String, "")

        // 5. AGY: bind, preserve unbound legacy, and clear with empty string.
        var agyNew = ProfileDraft.new()
        agyNew.name = "agy-pro"
        agyNew.backend = "agy"
        agyNew.account = "agy-work"
        let agyNewReq = try encodeDict(agyNew.request(existingNames: []))
        XCTAssertEqual(agyNewReq["account"] as? String, "agy-work")
        XCTAssertNil(agyNewReq["codex_account"])

        let legacyAgyEntry = ProfileEntry(account: nil, name: "agy-legacy", backend: "agy", baseUrl: "",
                                          baseUrlRedacted: false, model: "gemini", endpoint: "", reasoningEffort: "",
                                          serviceTier: "", authMode: "native")
        var legacyAgyDraft = ProfileDraft(editing: legacyAgyEntry)
        legacyAgyDraft.model = "gemini-pro"
        XCTAssertNil(try encodeDict(legacyAgyDraft.request(existingNames: []))["account"])

        let boundAgyEntry = ProfileEntry(account: "agy-work", name: "agy-bound", backend: "agy", baseUrl: "",
                                         baseUrlRedacted: false, model: "gemini", endpoint: "", reasoningEffort: "",
                                         serviceTier: "", authMode: "native")
        var clearAgyDraft = ProfileDraft(editing: boundAgyEntry)
        clearAgyDraft.account = ""
        XCTAssertEqual(try encodeDict(clearAgyDraft.request(existingNames: []))["account"] as? String, "")

        // 6. Codex: keeps codex_account, lists managed accounts, warns about broken ones.
        let accountsSnap = AccountsSnapshot(accounts: [
            ManagedAccount(backend: "codex", name: "good", status: "ready"),
            ManagedAccount(backend: "codex", name: "bad", status: "broken"),
            ManagedAccount(backend: "claude", name: "cl", status: "ready"),
        ])
        let codexCatalog = ProfileAccountCatalog.build(backend: "codex", boundName: "bad", accounts: accountsSnap, legacyCodexAccounts: ["legacy-only"])
        XCTAssertEqual(codexCatalog.options.map(\.name), ["", "good", "bad", "legacy-only"])
        XCTAssertTrue(codexCatalog.options.first { $0.name == "bad" }?.title.contains("已损坏") == true)
        XCTAssertNotNil(codexCatalog.selectedWarning)
        XCTAssertEqual(codexCatalog.brokenNames, ["bad"])

        let codexUnboundCatalog = ProfileAccountCatalog.build(backend: "codex", boundName: "", accounts: accountsSnap)
        XCTAssertNil(codexUnboundCatalog.selectedWarning)
        XCTAssertNotNil(codexUnboundCatalog.summaryWarning, "broken codex accounts should still surface a warning")
    }

    // MARK: - CLI contract & AccountsModel (isolated fake script, no live CLI)

    private func makeFakeAccountsCLI(listJSON: String, loginBehavior: String = "exit 0", actionBehavior: String = "exit 0") throws -> (dir: URL, cli: OffloadCLI, argvLog: URL) {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("fake-accounts-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let exe = dir.appendingPathComponent("offload")
        let listFile = dir.appendingPathComponent("accounts.json")
        let argvLog = dir.appendingPathComponent("argv.log")
        try listJSON.write(to: listFile, atomically: true, encoding: .utf8)
        let script = """
        #!/bin/sh
        D='\(dir.path)'
        echo "$*" >> "$D/argv.log"
        if [ "$1" = "accounts" ] && { [ "$2" = "list" ] || [ "$2" = "sync" ]; } && [ "$3" = "--json" ]; then
          cat "$D/accounts.json"
          exit 0
        fi
        if [ "$1" = "accounts" ] && [ "$2" = "login" ]; then
          \(loginBehavior)
        fi
        if [ "$1" = "accounts" ] && { [ "$2" = "check" ] || [ "$2" = "enable" ] || [ "$2" = "disable" ] || [ "$2" = "delete" ]; }; then
          \(actionBehavior)
        fi
        echo "unexpected: $*" >&2
        exit 64
        """
        try script.write(to: exe, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: exe.path)
        return (dir, OffloadCLI(executable: exe, timeout: 5), argvLog)
    }

    @MainActor func testDeleteRequiresConfirmedProfileList() async throws {
        let (dir, cli, log) = try makeFakeAccountsCLI(listJSON: #"{"accounts":[]}"#)
        defer { try? FileManager.default.removeItem(at: dir) }
        let model = AccountsModel(cli: cli)
        let refused = await model.perform(.delete, backend: "agy", name: "work")
        XCTAssertFalse(refused)
        let deleted = await model.perform(.delete, backend: "agy", name: "work", expectedProfiles: ["a", "b"])
        XCTAssertTrue(deleted)
        let lines = try String(contentsOf: log, encoding: .utf8).split(separator: "\n")
        XCTAssertEqual(lines.filter { $0.contains("accounts delete") }.map(String.init),
                       [#"accounts delete agy work --profiles-json ["a","b"]"#])
    }

    @MainActor func testAccountActionsRefreshAndNeverLeakRawErrors() async throws {
        XCTAssertEqual(OffloadCLI.defaultAccountLoginTimeout, 600, "login must allow 10 minutes")

        let listJSON = #"{"accounts":[{"backend":"claude","name":"work","status":"ready","profiles":["c1"]}]}"#
        let (dir, cli, argvLog) = try makeFakeAccountsCLI(listJSON: listJSON)
        defer { try? FileManager.default.removeItem(at: dir) }

        let model = AccountsModel(cli: cli)
        var notifyCount = 0
        model.onDidChangeAccounts = { notifyCount += 1 }

        let loaded = await model.reload()
        XCTAssertTrue(loaded)
        XCTAssertEqual(model.snapshot?.accounts.count, 1)

        let checked = await model.perform(.check, backend: "claude", name: "work")
        XCTAssertTrue(checked)
        let disabled = await model.perform(.disable, backend: "claude", name: "work")
        XCTAssertTrue(disabled)
        let enabled = await model.perform(.enable, backend: "claude", name: "work")
        XCTAssertTrue(enabled)
        let loggedIn = await model.loginAndWait(backend: "agy", name: "new-acc", isNew: true)
        XCTAssertTrue(loggedIn)
        XCTAssertEqual(notifyCount, 4)

        let calls = try String(contentsOf: argvLog, encoding: .utf8).split(separator: "\n").map(String.init)
        XCTAssertEqual(calls, [
            "accounts list --json",
            "accounts check claude work",
            "accounts list --json",
            "accounts disable claude work",
            "accounts list --json",
            "accounts enable claude work",
            "accounts list --json",
            "accounts login agy new-acc",
            "accounts list --json",
        ])

        // Invalid input is rejected before invoking CLI.
        let invalidBackend = await model.perform(.check, backend: "unknown", name: "work")
        XCTAssertFalse(invalidBackend)
        let invalidName = await model.loginAndWait(backend: "codex", name: "-bad")
        XCTAssertFalse(invalidName)
        let callsAfterInvalid = try String(contentsOf: argvLog, encoding: .utf8).split(separator: "\n").map(String.init)
        XCTAssertEqual(callsAfterInvalid.count, calls.count)
    }

    @MainActor func testLoginFailureAndTimeoutHideRawOutput() async throws {
        let listJSON = #"{"accounts":[]}"#
        let secretLeak = "RAW_TOKEN=sk-secret-xyz /Users/private/auth.json stacktrace"
        let (dirFail, cliFail, _) = try makeFakeAccountsCLI(
            listJSON: listJSON,
            loginBehavior: "echo 'stdout_secret_abc'; echo '\(secretLeak)' >&2; exit 1"
        )
        defer { try? FileManager.default.removeItem(at: dirFail) }

        let modelFail = AccountsModel(cli: cliFail)
        let failedLogin = await modelFail.loginAndWait(backend: "claude", name: "work")
        XCTAssertFalse(failedLogin)
        let errMsg = try XCTUnwrap(modelFail.actionError)
        XCTAssertFalse(errMsg.contains("sk-secret"), "raw stderr must never leak")
        XCTAssertFalse(errMsg.contains("stdout_secret"), "raw stdout must never leak")
        XCTAssertFalse(errMsg.contains("/Users/private"), "raw paths must never leak")

        // Timeout check (short override in test, production default is 600s).
        let (dirTimeout, baseCliTimeout, _) = try makeFakeAccountsCLI(
            listJSON: listJSON,
            loginBehavior: "sleep 5"
        )
        defer { try? FileManager.default.removeItem(at: dirTimeout) }
        var shortCli = baseCliTimeout
        shortCli.accountLoginTimeout = 0.25

        let modelTimeout = AccountsModel(cli: shortCli)
        let slowLogin = await modelTimeout.loginAndWait(backend: "codex", name: "slow")
        XCTAssertFalse(slowLogin)
        XCTAssertTrue(modelTimeout.actionError?.contains("超时") == true)
        XCTAssertNil(modelTimeout.activeLogin)
    }

    @MainActor func testCancelRunningLoginIsNonBlockingAndClean() async throws {
        let listJSON = #"{"accounts":[]}"#
        let (dir, cli, _) = try makeFakeAccountsCLI(listJSON: listJSON, loginBehavior: "sleep 10")
        defer { try? FileManager.default.removeItem(at: dir) }

        let model = AccountsModel(cli: cli)
        model.startLogin(backend: "agy", name: "wait-acc", isNew: true)
        // Wait briefly for the task to mark activeLogin.
        for _ in 0..<40 where model.activeLogin == nil {
            try? await Task.sleep(nanoseconds: 25_000_000)
        }
        XCTAssertEqual(model.activeLogin, AccountsModel.ActiveLogin(backend: "agy", name: "wait-acc", isNew: true))
        model.cancelLogin()
        for _ in 0..<80 where model.activeLogin != nil {
            try? await Task.sleep(nanoseconds: 25_000_000)
        }
        XCTAssertNil(model.activeLogin)
        XCTAssertNil(model.actionError)
        XCTAssertEqual(model.notice, "已取消登录。")
    }

    @MainActor func testBackgroundSyncDoesNotOverwriteMoreRecentAccountRead() throws {
        let model = AccountsModel(testingSnapshot: nil)
        let earlier = Date(timeIntervalSince1970: 1)
        let latest = try AccountsSnapshot.decode(Data(#"{"accounts":[{"name":"work","backend":"codex","status":"ready","profiles":["work"]}]}"#.utf8))
        model.acceptSync(latest, started: Date())
        model.acceptSync(AccountsSnapshot(), started: earlier)
        XCTAssertEqual(model.snapshot, latest)
        XCTAssertEqual(ProfilesModel.quotaPollInterval, 30)
        XCTAssertFalse(OffloadCLI.safeAccountActionFailure(.check).contains("登录"))
    }

    @MainActor func testIndependentAccountPolling() async throws {
        let (dir, cli, log) = try makeFakeAccountsCLI(listJSON: #"{"accounts":[]}"#)
        defer { try? FileManager.default.removeItem(at: dir) }
        let model = ProfilesModel(cli: cli, autoLoad: false)
        defer { model.stopPolling() }
        let accounts = AccountsModel(cli: cli)
        model.managedAccounts = accounts
        model.startAccountPolling()
        model.startAccountPolling()
        for _ in 0..<100 {
            if accounts.snapshot != nil { break }
            try await Task.sleep(nanoseconds: 50_000_000)
        }
        let calls = try String(contentsOf: log, encoding: .utf8)
        XCTAssertEqual(accounts.snapshot, AccountsSnapshot())
        XCTAssertEqual(calls.split(separator: "\n").filter { $0.hasPrefix("accounts ") }, ["accounts sync --json"])
    }

    // MARK: - Offscreen layout & light/dark rendering

    @MainActor func testAccountCenterAndSettingsOffscreenLightDarkLayout() throws {
        var profilesSnap = try ProfilesSnapshot.decode(Data(Fixtures.profiles([
            Fixtures.profile(name: "claude-native", backend: "claude", model: "sonnet", auth: "native"),
            Fixtures.profile(name: "agy-gemini", backend: "agy", model: "gemini", auth: "native"),
            Fixtures.profile(name: "codex-work", backend: "codex", auth: "none"),
        ], active: "claude-native").utf8))
        profilesSnap.profiles[0].account = "personal"
        profilesSnap.profiles[1].account = "pro"
        profilesSnap.profiles[1].quota = ProfileQuota(status: "available", updatedAt: "2026-12-15T10:12:00Z", remainingFraction: 0.72)
        profilesSnap.profiles[2].codexAccount = "bad-cred"

        var accountsSnap = AccountsSnapshot(accounts: [
            ManagedAccount(backend: "codex", name: "work", status: "ready", profiles: ["codex-a"], checkedAt: "2026-12-15T10:15:00Z"),
            ManagedAccount(backend: "codex", name: "legacy-link", status: "linked", profiles: ["codex-b"]),
            ManagedAccount(backend: "codex", name: "bad-cred", status: "broken", profiles: ["codex-work"]),
            ManagedAccount(backend: "claude", name: "personal", status: "login_required", profiles: ["claude-native"]),
            ManagedAccount(backend: "agy", name: "pro", status: "ready", profiles: ["agy-gemini"], checkedAt: "2026-12-15T10:10:00Z"),
            ManagedAccount(backend: "agy", name: "paused", status: "disabled", profiles: []),
        ])

        accountsSnap.accounts[0].quota = ProfileQuota(status: "stale", updatedAt: "2025-06-01T00:00:00Z", remainingFraction: 0.64)
        let profilesModel = ProfilesModel(testingSnapshot: profilesSnap)
        let accountsModel = AccountsModel(testingSnapshot: accountsSnap, activeLogin: .init(backend: "claude", name: "personal", isNew: false))
        let skillsModel = AgentSkillsModel(testingSnapshot: try SkillsSnapshot.decode(Data(Fixtures.skills([]).utf8)))
        let defaults = UserDefaults(suiteName: "om-accounts-test-\(UUID().uuidString)")!
        let updates = UpdateManager(prefs: Preferences(defaults: defaults), consumeReport: false)
        let motion = MotionController(monitor: MonitorModel(testingSnapshot: nil), prefs: Preferences(defaults: defaults),
                                      scheduler: ManualScheduler(), observeSystem: false)

        for scheme in [ColorScheme.light, .dark] {
            // 1. SettingsView on .accounts tab (full 5-tab segmented control + AccountsView)
            let settingsHost = NSHostingView(rootView: SettingsView(
                profiles: profilesModel, skills: skillsModel, updates: updates, motion: motion,
                accounts: accountsModel, tab: .accounts
            )
            .environment(\.colorScheme, scheme)
            .background(Color(nsColor: .windowBackgroundColor)))
            settingsHost.appearance = NSAppearance(named: scheme == .light ? .aqua : .darkAqua)
            settingsHost.frame = NSRect(x: 0, y: 0, width: SettingsLayout.width, height: SettingsLayout.height)
            settingsHost.layoutSubtreeIfNeeded()
            XCTAssertLessThanOrEqual(settingsHost.fittingSize.width, SettingsLayout.width + 1)
            XCTAssertLessThanOrEqual(settingsHost.fittingSize.height, SettingsLayout.height + 1)
            let settingsBitmap = try XCTUnwrap(settingsHost.bitmapImageRepForCachingDisplay(in: settingsHost.bounds))
            settingsHost.cacheDisplay(in: settingsHost.bounds, to: settingsBitmap)
            XCTAssertGreaterThan(try XCTUnwrap(settingsBitmap.representation(using: .png, properties: [:])).count, 1000)

            // 2. Profile editor for native Claude, AGY, and Codex (with broken account warning)
            for entry in profilesSnap.profiles {
                let draft = ProfileDraft(editing: entry)
                let size = NSSize(width: SettingsLayout.width, height: SettingsLayout.height - 56)
                let host = NSHostingView(rootView: ProfilesSettingsView(profiles: profilesModel, accounts: accountsModel, initialDraft: draft, openAccounts: {})
                    .font(.system(size: 12))
                    .environment(\.colorScheme, scheme)
                    .background(Color(nsColor: .windowBackgroundColor))
                    .frame(width: size.width, height: size.height))
                host.appearance = NSAppearance(named: scheme == .light ? .aqua : .darkAqua)
                host.frame = NSRect(origin: .zero, size: size)
                host.layoutSubtreeIfNeeded()
                XCTAssertLessThanOrEqual(host.fittingSize.width, size.width + 1, "overflow width for \(entry.name)")
                XCTAssertLessThanOrEqual(host.fittingSize.height, size.height + 1, "overflow height for \(entry.name)")
            }
        }
    }
}
