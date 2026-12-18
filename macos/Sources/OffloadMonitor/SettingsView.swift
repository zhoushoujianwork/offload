import SwiftUI

enum SettingsTab: String, CaseIterable, Identifiable {
    case offload = "Offload", profiles = "模型", accounts = "账号管理", skills = "Agent skills", app = "App"
    var id: String { rawValue }

    /// Shorter segment label for the inline header, which shares its row with the back button.
    var compactTitle: String {
        switch self {
        case .skills: return "Skills"
        default: return rawValue
        }
    }
}

/// Decides whether the Profiles tab stays mounted (hidden) after the user leaves it, so unsaved edits survive.
struct ProfilesRetention: Equatable {
    private(set) var keep = false

    func mounted(on tab: SettingsTab) -> Bool { tab == .profiles || keep }

    /// Re-evaluated only when leaving Profiles; a hidden form is never unmounted, so no edit can be dropped.
    mutating func move(from old: SettingsTab, to new: SettingsTab, dirty: Bool, busy: Bool) {
        if old == .profiles && new != .profiles { keep = dirty || busy }
    }
}

/// Lets other windows open Settings on a given tab without rebuilding it (edits in progress stay).
@MainActor
final class SettingsNavigator: ObservableObject {
    @Published private(set) var tab: SettingsTab
    @Published var accountID = ""
    private(set) var retention = ProfilesRetention()

    init(_ initial: SettingsTab = .offload) { tab = initial }

    func select(_ target: SettingsTab, profiles: ProfilesModel) {
        guard target != tab else { return }
        retention.move(from: tab, to: target, dirty: profiles.hasUnsavedEdits, busy: profiles.busy)
        tab = target
    }
}

enum SettingsLayout {
    static let width: CGFloat = 580
    static let height: CGFloat = 640
}

/// The settings page shares the status panel with the overview.
struct SettingsView: View {
    @ObservedObject var profiles: ProfilesModel
    @ObservedObject var accounts: AccountsModel
    @ObservedObject var skills: AgentSkillsModel
    @ObservedObject var updates: UpdateManager
    @ObservedObject var motion: MotionController
    @ObservedObject var offloadSwitch: OffloadSwitchModel
    @ObservedObject var monitor: MonitorModel
    @ObservedObject var navigator: SettingsNavigator
    @State private var legacyProfiles = false
    private var tab: SettingsTab { navigator.tab }
    /// Set when Settings is shown inline (status item panel): adds a back button to the tab row.
    var onBack: (() -> Void)?
    @MainActor
    init(profiles: ProfilesModel, skills: AgentSkillsModel, updates: UpdateManager, motion: MotionController,
         accounts: AccountsModel? = nil, offloadSwitch: OffloadSwitchModel? = nil, monitor: MonitorModel? = nil,
         tab: SettingsTab = .offload, navigator: SettingsNavigator? = nil, onBack: (() -> Void)? = nil) {
        self.onBack = onBack
        self.navigator = navigator ?? SettingsNavigator(tab)
        self.profiles = profiles
        self.accounts = accounts ?? AccountsModel(testingSnapshot: nil)
        self.skills = skills
        self.updates = updates
        self.motion = motion
        // Headless callers pass neither; the App always passes all.
        self.offloadSwitch = offloadSwitch ?? OffloadSwitchModel(testing: nil)
        self.monitor = monitor ?? MonitorModel(testingSnapshot: nil)
    }

    var body: some View {
        VStack(spacing: 0) {
            SettingsTabBar(selection: Binding(get: { tab }, set: { select($0) }), onBack: onBack.map { back in
                { endTextEditing(); back() }
            })
            Divider()
            ZStack(alignment: .topLeading) {
                Group {
                    switch tab {
                    case .offload, .app:
                        VStack(spacing: 0) {
                            Picker("通用", selection: Binding(get: { tab }, set: { select($0) })) {
                                Text("任务执行").tag(SettingsTab.offload)
                                Text("应用与更新").tag(SettingsTab.app)
                            }.labelsHidden().pickerStyle(.segmented).frame(width: 224).padding(.top, 12)
                            ScrollView {
                                if tab == .app { AppSettingsView(updates: updates, motion: motion) }
                                else { OffloadSettingsView(model: offloadSwitch, monitor: monitor) }
                            }
                        }
                    case .profiles:
                        if legacyProfiles { Color.clear }
                        else { ModelDefaultsView(profiles: profiles, openLegacy: { legacyProfiles = true }) }
                    case .accounts:
                        AccountsView(accounts: accounts, profiles: profiles, openProfiles: {
                            legacyProfiles = true
                            select(.profiles)
                        }, selectedID: $navigator.accountID)
                    case .skills: SkillsSettingsView(skills: skills)
                    }
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                // Stable position: switching tabs hides the form instead of rebuilding it, so drafts survive.
                if legacyProfiles && navigator.retention.mounted(on: tab) {
                    let active = tab == .profiles
                    ProfilesSettingsView(profiles: profiles, accounts: accounts, openAccounts: { select(.accounts) },
                                         isActive: active, legacyMaintenance: true)
                        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                        .opacity(active ? 1 : 0)
                        .allowsHitTesting(active)
                        .disabled(!active) // also silences the hidden Save keyboard shortcut
                        .accessibilityHidden(!active)
                    if active && !profiles.hasUnsavedEdits {
                        Button("返回模型") { legacyProfiles = false }
                            .buttonStyle(.link)
                            .padding(14)
                            .frame(maxWidth: .infinity, alignment: .trailing)
                    }
                }
            }
        }
        .frame(width: SettingsLayout.width, height: SettingsLayout.height)
        .font(.system(size: 12))
    }

    /// Every tab change goes through here so retention is decided in the same update as the switch.
    private func select(_ new: SettingsTab) {
        guard new != tab else { return }
        if tab == .profiles { endTextEditing() }
        navigator.select(new, profiles: profiles)
    }

    /// A hidden text field must not keep the keyboard; ending editing keeps the typed value in the draft.
    private func endTextEditing() {
        guard let window = NSApp?.keyWindow, window.firstResponder is NSText else { return }
        window.makeFirstResponder(nil)
    }
}

/// Segmented tab row; inline mode puts a compact back button on the same row.
struct SettingsTabBar: View {
    @Binding var selection: SettingsTab
    var onBack: (() -> Void)?

    var body: some View {
        HStack(spacing: 8) {
            if let onBack {
                Button(action: onBack) { Label("返回概览", systemImage: "chevron.left") }
                    .controlSize(.small)
                    .fixedSize()
                    .help("返回概览")
            }
            MonitorSegments(values: [SettingsTab.accounts, .profiles, .skills, .offload],
                            selection: Binding(get: { selection == .app ? .offload : selection },
                                               set: { selection = $0 })) { tab in
                switch tab {
                case .accounts: return "账号"
                case .offload, .app: return "通用"
                default: return tab.compactTitle
                }
            }
        }
        .padding(12)
    }
}

// MARK: - Offload on/off

/// The one switch that turns every Offload execution on or off. The state is the persisted one the CLI uses.
struct OffloadSettingsView: View {
    @ObservedObject var model: OffloadSwitchModel
    @ObservedObject var monitor: MonitorModel
    @State private var confirmStop = false

    private var isOn: Binding<Bool> {
        Binding(get: { model.current?.enabled ?? true },
                set: { value in Task { await model.setEnabled(value) } })
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            Card(tint: model.isOff ? .orange : .omTeal) {
                VStack(alignment: .leading, spacing: 6) {
                    HStack {
                        Toggle("Enable Offload", isOn: isOn)
                            .toggleStyle(.switch)
                            .font(.system(size: 13, weight: .semibold))
                            .disabled(model.busy || model.current == nil)
                        Spacer()
                        if model.busy { ProgressView().controlSize(.small) }
                        Text(SwitchPresentation.title(model.current)).font(.system(size: 10, weight: .semibold))
                            .padding(.horizontal, 6).padding(.vertical, 1)
                            .background((model.isOff ? Color.orange : Color.omTeal).opacity(0.2), in: Capsule())
                            .foregroundStyle(model.isOff ? Color.orange : Color.omTeal)
                    }
                    if let s = model.current {
                        Label(SwitchPresentation.newExecutionsLine(s),
                              systemImage: s.blocksNewExecutions ? "hand.raised.fill" : "checkmark.circle")
                            .font(.system(size: 11)).foregroundStyle(s.blocksNewExecutions ? .orange : .secondary)
                            .fixedSize(horizontal: false, vertical: true)
                        if s.blocksNewExecutions, let reason = s.reason {
                            Text("Refusal reason shown to callers: \(reason) (error_kind \(s.errorKind ?? OffloadSwitch.disabledKind))")
                                .font(.system(size: 10)).foregroundStyle(.secondary).lineLimit(3).fixedSize(horizontal: false, vertical: true)
                        }
                    } else {
                        Text(model.loadError ?? "Loading…").font(.system(size: 11)).foregroundStyle(.secondary)
                    }
                }
            }
            if let s = model.current { runningCard(s) }
            if let e = model.actionError ?? (model.current == nil ? nil : model.loadError) {
                Label(e, systemImage: "exclamationmark.triangle.fill").foregroundStyle(.orange)
                    .font(.system(size: 11)).lineLimit(3).fixedSize(horizontal: false, vertical: true)
            }
            if let note = model.instructionsNote {
                Label("Offload is switched, but the agent instructions were not fully updated: \(note)", systemImage: "exclamationmark.triangle.fill")
                    .foregroundStyle(.orange).font(.system(size: 11)).lineLimit(3).fixedSize(horizontal: false, vertical: true)
            }
            Spacer(minLength: 0)
            Text("Turning Offload off keeps your profiles, accounts, history, default profile and delegation mode. Status, history and settings stay available.")
                .font(.system(size: 10)).foregroundStyle(.secondary).lineLimit(3).fixedSize(horizontal: false, vertical: true)
            Text(SwitchPresentation.newSessionNote)
                .font(.system(size: 10)).foregroundStyle(.secondary).lineLimit(3).fixedSize(horizontal: false, vertical: true)
            Text("Closing this window, quitting the App, or disabling only the agent skill does not turn Offload off.")
                .font(.system(size: 10)).foregroundStyle(.secondary).lineLimit(2).fixedSize(horizontal: false, vertical: true)
        }
        .padding(14)
        .onAppear { model.refresh() }
        .confirmationDialog("Stop running tasks?", isPresented: $confirmStop) {
            Button("Stop \(stoppableIDs.count) running task\(stoppableIDs.count == 1 ? "" : "s")", role: .destructive) {
                Task { await model.stopRunning(runIDs: stoppableIDs) }
            }
            Button("Keep them running", role: .cancel) {}
        } message: {
            Text("Each task is asked to stop, the same as the Stop button in its window. This cannot be undone.")
        }
    }

    /// Running work this computer's state shows, by run id. Tasks without a run id cannot be stopped from here.
    private var stoppableIDs: [String] {
        (monitor.snapshot?.active ?? []).filter { $0.isRunning }.compactMap(\.runId)
    }

    @ViewBuilder private func runningCard(_ s: OffloadSwitch) -> some View {
        let active = s.running.active ?? 0
        Card(tint: active > 0 ? .omBlue : nil) {
            VStack(alignment: .leading, spacing: 6) {
                Label(SwitchPresentation.runningLine(s), systemImage: active > 0 ? "circle.dotted" : "circle")
                    .font(.system(size: 11)).foregroundStyle(active > 0 ? Color.omBlue : .secondary)
                    .fixedSize(horizontal: false, vertical: true)
                if s.blocksNewExecutions && active > 0 {
                    HStack {
                        Text("Turning Offload off does not stop them.").font(.system(size: 10)).foregroundStyle(.secondary)
                        Spacer()
                        Button("Stop running tasks…") { confirmStop = true }
                            .disabled(model.stopping || stoppableIDs.isEmpty)
                            .help(stoppableIDs.isEmpty ? "No running task with a stoppable run id" : "Ask each running task to stop")
                    }
                }
                if let r = model.stopResult {
                    Text(r).font(.system(size: 10)).foregroundStyle(.secondary)
                }
            }
        }
    }
}

// MARK: - Profiles

struct ProfilesSettingsView: View {
    @ObservedObject var profiles: ProfilesModel
    @ObservedObject var accounts: AccountsModel
    var openAccounts: (() -> Void)?
    /// False while Settings keeps this form mounted but hidden behind another tab.
    var isActive: Bool
    var legacyMaintenance: Bool
    @State private var showingOverview = true
    @State private var confirmBack = false
    @State private var creating = false
    @State private var accountName = ""
    @State private var selection: String = ""
    @State private var draft = ProfileDraft.new()
    @State private var formError: String?
    @State private var notice: String?
    /// A background refresh found the stored profile different while the form has unsaved edits.
    @State private var changedOnDisk = false
    @State private var confirmingDelete = false
    @State private var deleteTarget: ProfileEntry?

    init(profiles: ProfilesModel, accounts: AccountsModel? = nil, initialDraft: ProfileDraft = .new(), openAccounts: (() -> Void)? = nil,
         isActive: Bool = true, legacyMaintenance: Bool = false) {
        self.profiles = profiles
        self.accounts = accounts ?? AccountsModel(testingSnapshot: nil)
        self.openAccounts = openAccounts
        self.isActive = isActive
        self.legacyMaintenance = legacyMaintenance
        _showingOverview = State(initialValue: initialDraft.isNew)
        _draft = State(initialValue: initialDraft)
        _selection = State(initialValue: initialDraft.isNew ? "" : initialDraft.name)
    }

    private var snap: ProfilesSnapshot? { profiles.snapshot }
    private var names: [String] { snap?.profiles.map(\.name) ?? [] }

    var body: some View {
        Group {
            if showingOverview {
                ProfileOverview(profiles: profiles, selection: $selection, allowsCreation: !legacyMaintenance) { name in
                    if let name { choose(name) } else { newProfile() }
                    showingOverview = false
                }
            } else {
                ScrollView { editor }
            }
        }
        .onAppear { profiles.refreshIfStale(); accounts.refreshIfStale(); syncSelection() }
        .onChange(of: profiles.snapshot) { _ in
            if !showingOverview { syncSelection() }
        }
        // Coming back to a retained form refreshes like a fresh appearance would; sync never drops dirty input.
        .onChange(of: isActive) { active in
            if active { profiles.refreshIfStale(); accounts.refreshIfStale(); syncSelection() }
        }
        .onChange(of: draft) { _ in
            profiles.hasUnsavedEdits = draft.isDirty
        }
        .alert("放弃未保存的修改？", isPresented: $confirmBack) {
            Button("放弃修改", role: .destructive) { backToOverview() }
            Button("继续编辑", role: .cancel) {}
        }
    }

    private func newProfile() {
        creating = true
        draft = .new()
        selection = ""
        formError = nil
        changedOnDisk = false
        notice = nil
        profiles.clearActionError()
    }

    private func backToOverview() {
        draft = .new()
        creating = false
        profiles.hasUnsavedEdits = false
        showingOverview = true
    }

    private var editor: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                Button {
                    if draft.isDirty { confirmBack = true } else { backToOverview() }
                } label: { Label("状态总览", systemImage: "chevron.left") }
                .controlSize(.small).disabled(profiles.busy)
                Text(snap?.activeDescription ?? "").font(.system(size: 11)).foregroundStyle(.secondary)
                    .lineLimit(1).help(snap?.activeDescription ?? "")
                Spacer(minLength: 0)
            }
            if let s = snap {
                Text("Choosing a profile affects new runs only. Workers that are already running keep the profile they started with.")
                    .font(.system(size: 10)).foregroundStyle(.secondary).lineLimit(2).fixedSize(horizontal: false, vertical: true)
                if !legacyMaintenance { callerDefaults(s) }
            }
            picker
            availability
            if !draft.isNew, let entry = snap?.entry(draft.name) {
                Toggle("Disabled", isOn: Binding(get: { entry.disabled == true }, set: { value in
                    Task { await profiles.save(ProfileSaveRequest(name: entry.name, create: false, disabled: value)) }
                }))
                .disabled(profiles.busy || entry.name == snap?.configuredDefault)
                if entry.name == snap?.configuredDefault {
                    Text("Set another default before disabling this profile.")
                        .font(.caption).foregroundStyle(.secondary)
                }
            }
            Divider()
            form
            Spacer(minLength: 0)
            messages
            actions
        }
        .padding(14)
        .alert("Delete profile \(deleteTarget?.name ?? "")?", isPresented: $confirmingDelete) {
            Button("Delete Profile", role: .destructive) { deleteProfile(account: false) }
            if canDeleteAccount {
                Button("Delete Profile and Account", role: .destructive) { deleteProfile(account: true) }
            }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text(canDeleteAccount
                 ? "Deleting the account also removes its sign-in and session data permanently."
                 : "The profile and its aliases will be removed.")
        }
    }

    // MARK: pieces

    /// Per-caller default profiles (`offload default --caller <id>`). Each pick runs the CLI at once; the list
    /// is refreshed from the CLI afterwards, so a failed change leaves the previous choice on screen.
    private func callerDefaults(_ s: ProfilesSnapshot) -> some View {
        VStack(alignment: .leading, spacing: 3) {
            Text("Caller defaults").font(.system(size: 11, weight: .semibold))
            HStack(spacing: 12) {
                ForEach(CallerDefaultCaller.allCases) { caller in
                    let primary = s.callerDefault(for: caller)
                    let extras = s.callerFallbacks[caller.rawValue] ?? []
                    HStack(spacing: 6) {
                        Text(caller.label).foregroundStyle(.secondary)
                        Picker("\(caller.label) default profile", selection: Binding(
                            get: { s.callerDefault(for: caller) },
                            set: { setCallerDefault(caller, to: $0, previous: primary, extras: extras) })) {
                            ForEach(s.callerDefaultOptions(for: caller)) { option in
                                Text(option.title).lineLimit(1).truncationMode(.middle).tag(option.value)
                            }
                        }
                        .labelsHidden()
                        .frame(maxWidth: .infinity)
                        .disabled(profiles.busy)
                        .help("Profile for new runs that pass --caller \(caller.rawValue)")
                        .accessibilityLabel("\(caller.label) default profile")
                        Menu {
                            Toggle("候选不可用时按剩余额度使用托管 Codex", isOn: Binding(
                                get: { s.callerCodexFallback[caller.rawValue] == true },
                                set: { enabled in Task { await profiles.setCodexFallback(caller, enabled: enabled) } }))
                            Divider()
                            Text("On quota exhaustion, try in order")
                            ForEach(extras.indices, id: \.self) { index in
                                Button("Remove \(index + 1). \(extras[index])") {
                                    setCallerDefault(caller, to: primary, previous: primary, extras: extras.filter { $0 != extras[index] })
                                }
                            }
                            Divider()
                            ForEach(s.profiles.filter { !$0.isDisabled && $0.name != primary && !extras.contains($0.name) }, id: \.name) { entry in
                                Button("Add \(entry.name)") {
                                    setCallerDefault(caller, to: primary, previous: primary, extras: extras + [entry.name])
                                }
                            }
                        } label: {
                            Text("Pool \(primary.isEmpty ? 0 : extras.count + 1)")
                        }
                        .fixedSize()
                        .disabled(primary.isEmpty || profiles.busy)
                        .help(primary.isEmpty ? "Choose a primary profile first" : ([primary] + extras).joined(separator: " → "))
                    }
                    .frame(maxWidth: .infinity)
                }
            }
            Text(CallerDefaultPresentation.explanation)
                .font(.system(size: 10)).foregroundStyle(.secondary).lineLimit(1).truncationMode(.tail)
        }
    }

    private func setCallerDefault(_ caller: CallerDefaultCaller, to value: String, previous: String, extras: [String]) {
        guard !profiles.busy else { return }
        let fallbacks = value.isEmpty ? [] : extras.map { $0 == value ? previous : $0 }
        formError = nil
        notice = nil
        let profile = value.isEmpty ? nil : value
        Task {
            if await profiles.setCallerDefault(caller, profile: profile, fallbacks: fallbacks) {
                notice = fallbacks.isEmpty ? CallerDefaultPresentation.notice(caller, profile: profile) : caller.label + " · " + ([value] + fallbacks).joined(separator: " → ")
            }
        }
    }

    private var picker: some View {
        HStack(spacing: 8) {
            Picker("Profile", selection: Binding(get: { draft.isNew ? "" : selection }, set: { choose($0) })) {
                if draft.isNew { Text("New profile").tag("") }
                ForEach((snap?.profiles ?? []).filter { !legacyMaintenance || $0.gatewayAccount != true }) { p in
                    Text(ProfilePresentation.pickerTitle(p)).lineLimit(1).truncationMode(.middle).tag(p.name)
                        .help(p.isUnavailable ? p.unavailableDetail : "")
                }
            }
            .frame(maxWidth: 360)
            .disabled(profiles.busy || snap == nil)
            if !legacyMaintenance {
                Button("New") { newProfile() }
                    .disabled(profiles.busy || snap == nil)
            }
            Spacer()
            if profiles.busy { ProgressView().controlSize(.small) }
        }
    }

    @ViewBuilder private var form: some View {
        if snap == nil {
            Text(profiles.loadError ?? "Loading profiles…").foregroundStyle(.secondary)
                .frame(maxWidth: .infinity, minHeight: 120)
        } else {
            Grid(alignment: .leadingFirstTextBaseline, horizontalSpacing: 10, verticalSpacing: 8) {
                GridRow {
                    label("Name")
                    if draft.isNew {
                        TextField("e.g. work", text: $draft.name).textFieldStyle(.roundedBorder)
                    } else {
                        Text(draft.name).lineLimit(1).truncationMode(.middle)
                            .help("The name of an existing profile cannot be changed.")
                    }
                }
                GridRow {
                    label("Backend")
                    Picker("Backend", selection: $draft.backend) {
                        Text("Claude").tag("claude")
                        Text("Codex").tag("codex")
                        Text("Antigravity").tag("agy")
                    }
                    .pickerStyle(.segmented).labelsHidden().frame(width: 200)
                }
                if let entry = draft.original, let policy = entry.modelPolicy {
                    GridRow {
                        label("模型策略")
                        ModelUpdateControls(profiles: profiles, entry: entry, policy: policy)
                            .disabled(draft.isDirty)
                    }
                }
                GridRow {
                    label("Use for")
                    TextField("optional: tasks this profile suits", text: $draft.useFor).textFieldStyle(.roundedBorder).lineLimit(1)
                }
                if draft.isCodex {
                    codexRows
                } else if draft.isAgy {
                    agyRows
                } else {
                    claudeRows
                }
            }
            Text(draft.isAgy ? "Antigravity uses the sign-in from the local agy CLI."
                               : draft.isCodex ? "Codex uses its native sign-in."
                               : (draft.credential == .native ? "Claude uses the official Claude Code sign-in on this Mac."
                                  : "Tokens are saved in your local offload config file, readable only by you. They are never shown again."))
                .font(.system(size: 10)).foregroundStyle(.secondary).lineLimit(2).fixedSize(horizontal: false, vertical: true)
        }
    }

    @ViewBuilder private var agyRows: some View {
        let catalog = ProfileAccountCatalog.build(backend: "agy", boundName: draft.account, accounts: accounts.snapshot)
        GridRow {
            label("Account")
            accountBindingField(selection: $draft.account, catalog: catalog)
        }
        GridRow {
            label("Model")
            legacyModelField("optional: inherit Antigravity default")
        }
        GridRow {
            label("Reasoning")
            Picker("Reasoning", selection: $draft.reasoning) {
                Text("inherit").tag("")
                ForEach(ProfileDraft.agyEfforts.dropFirst(), id: \.self) { Text($0).tag($0) }
            }
            .labelsHidden().frame(width: 200)
        }
    }

    @ViewBuilder private var claudeRows: some View {
        GridRow {
            label("Model")
            legacyModelField("required")
        }
        if draft.credential == .native {
            let catalog = ProfileAccountCatalog.build(backend: "claude", boundName: draft.account, accounts: accounts.snapshot)
            GridRow {
                label("Account")
                accountBindingField(selection: $draft.account, catalog: catalog)
            }
        }
        if draft.credential != .native {
            GridRow {
                label("Gateway URL")
                VStack(alignment: .leading, spacing: 4) {
                    if draft.baseURLHidden && !draft.replaceBaseURL {
                        Text("Saved (hidden: it contains private parts)").foregroundStyle(.secondary)
                        Toggle("Replace gateway URL", isOn: $draft.replaceBaseURL).controlSize(.small)
                    } else {
                        TextField("https://…", text: $draft.baseURL).textFieldStyle(.roundedBorder)
                        if draft.baseURLHidden { Toggle("Replace gateway URL", isOn: $draft.replaceBaseURL).controlSize(.small) }
                    }
                }
            }
            GridRow {
                label("Endpoint")
                Picker("Endpoint", selection: $draft.endpoint) {
                    Text("none").tag(""); Text("cc").tag("cc"); Text("llm").tag("llm")
                }
                .pickerStyle(.segmented).labelsHidden().frame(width: 200)
            }
        }
        GridRow {
            label("Credential")
            VStack(alignment: .leading, spacing: 4) {
                Picker("Credential", selection: $draft.credential) {
                    ForEach(draft.credentialChoices) { Text($0.label).tag($0) }
                }
                .pickerStyle(.segmented).labelsHidden()
                if let a = draft.original, draft.credential == .keep {
                    Text("Currently: " + authText(a.authMode)).font(.system(size: 10)).foregroundStyle(.secondary)
                }
                if draft.credential == .token || draft.credential == .tokenCmd {
                    SecureField(draft.credential == .token ? "New API token" : "New token command", text: $draft.secret)
                        .textFieldStyle(.roundedBorder)
                }
            }
        }
    }

    @ViewBuilder private var codexRows: some View {
        let catalog = ProfileAccountCatalog.build(backend: "codex", boundName: draft.codexAccount,
                                                  accounts: accounts.snapshot, legacyCodexAccounts: snap?.managedAccounts)
        GridRow {
            label("Account")
            VStack(alignment: .leading, spacing: 3) {
                HStack {
                    Picker("Account", selection: $draft.codexAccount) {
                        ForEach(catalog.options) { option in
                            Text(option.title).tag(option.name)
                        }
                    }.labelsHidden()
                    Button("Link…") { linkAccount() }
                        .disabled(profiles.busy || profiles.accountLoginRunning || (accountName.isEmpty && draft.codexAccount.isEmpty))
                        .help("Link the named account, or the selected account when the name is empty, to a shared auth.json.")
                }
                if let warning = catalog.summaryWarning {
                    accountWarningRow(warning)
                }
            }
        }
        GridRow {
            label("Add account")
            HStack {
                TextField("account-name", text: $accountName).textFieldStyle(.roundedBorder)
                Button("Sign in…") { profiles.addAccount(name: accountName) }
                    .disabled(profiles.accountLoginRunning || profiles.busy || accountName.isEmpty)
                Button("Import…") { importAccount() }
                    .disabled(profiles.busy || accountName.isEmpty)
            }
        }

        GridRow {
            label("Model")
            legacyModelField("optional: inherit Codex default")
        }
        GridRow {
            label("Reasoning")
            Picker("Reasoning", selection: $draft.reasoning) {
                Text("inherit").tag("")
                ForEach(ProfileDraft.efforts.dropFirst(), id: \.self) { Text($0).tag($0) }
            }
            .labelsHidden().frame(width: 200)
        }
        GridRow {
            label("Fast")
            VStack(alignment: .leading, spacing: 3) {
                Picker("Fast", selection: $draft.fast) {
                    ForEach(draft.fastChoices) { Text($0.title).tag($0) }
                }
                .pickerStyle(.segmented).labelsHidden().frame(width: 200)
                .accessibilityLabel("Fast")
                .accessibilityValue(draft.fast.title)
                Text(draft.fast == .notSet
                     ? "Not set: follows your native Codex configuration. Choose Off or On to set it for this profile."
                     : "Fast changes the execution service tier. It does not guarantee a shorter task time.")
                    .font(.system(size: 10)).foregroundStyle(.secondary).lineLimit(2).fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    @ViewBuilder private var messages: some View {
        if profiles.accountLoginRunning {
            Button("Cancel sign-in") { profiles.cancelAccountLogin() }
        }
        if !profiles.accountLoginOutput.isEmpty {
            ScrollView {
                Text(profiles.accountLoginOutput).font(.system(size: 11, design: .monospaced))
                    .textSelection(.enabled).frame(maxWidth: .infinity, alignment: .leading)
            }.frame(maxHeight: 90)
        }

        if changedOnDisk && !draft.isNew {
            HStack(spacing: 6) {
                Image(systemName: "info.circle.fill").foregroundStyle(Color.omBlue)
                Text("Profile changed on disk; your edits are kept.").font(.system(size: 11)).lineLimit(2)
                Spacer(minLength: 4)
                Button("Reload saved values") { choose(selection) }.controlSize(.small)
            }
        }
        if let blocked = profiles.blockedNotice {
            Label(blocked, systemImage: "hand.raised.fill").foregroundStyle(.orange)
                .font(.system(size: 11)).lineLimit(3).fixedSize(horizontal: false, vertical: true)
        } else if let e = formError ?? profiles.actionError {
            Label(e, systemImage: "exclamationmark.triangle.fill").foregroundStyle(.orange)
                .font(.system(size: 11)).lineLimit(3).fixedSize(horizontal: false, vertical: true)
        } else if let n = notice {
            Label(n, systemImage: "checkmark.circle.fill").foregroundStyle(.green).font(.system(size: 11)).lineLimit(2)
        }
    }

    @ViewBuilder
    private var availability: some View {
        if let e = snap?.entry(selection) {
            HStack(spacing: 6) {
                if e.backend == "agy", !e.isDisabled {
                    QuotaButton(entry: e, profiles: profiles)
                }
                if e.backend != "agy" || e.isDisabled || e.isUnavailable {
                    Label(ProfilePresentation.testing(profiles.testing.contains(e.name)) ?? (e.isDisabled ? "Disabled" : (e.isUnavailable ? "Unavailable" : (e.isClaudeGateway && e.lastSuccessAt == nil ? "Unchecked" : "Available"))),
                          systemImage: e.isDisabled ? "pause.circle" : (e.isUnavailable ? "exclamationmark.triangle.fill" : "checkmark.circle"))
                        .foregroundStyle(e.isUnavailable ? .orange : .secondary).font(.system(size: 11)).lineLimit(1)
                        .help(e.isUnavailable ? e.unavailableDetail : "")
                }
                Spacer()
                if profiles.testing.contains(e.name) { ProgressView().controlSize(.small) }
                Button(profiles.testing.contains(e.name) ? "Testing…" : "Check profile") { retest(e.name) }
                    .disabled(profiles.busy || profiles.checksPaused || e.accountDisabled == true)
                    .help(profiles.checksPaused ? ProfilesModel.offNotice : "Make one minimal real model call. Disabled profiles stay disabled.")
            }
        }
        if snap != nil {
            HStack(spacing: 6) {
                if profiles.batchRunning {
                    Text("Checking unavailable: \(profiles.batchCompleted)/\(profiles.batchTotal)")
                        .font(.system(size: 11)).foregroundStyle(.secondary)
                    Spacer()
                    Button("Cancel checks") { profiles.cancelTests() }
                } else {
                    Text(profiles.checksPaused
                         ? "Offload is off: automatic and manual profile checks are paused. They resume when Offload is turned on."
                         : "Unavailable profiles are checked automatically every 30 minutes while the app runs.")
                        .font(.system(size: 10)).foregroundStyle(profiles.checksPaused ? .orange : .secondary).lineLimit(2)
                    Spacer()
                    Button("Check all unavailable") { profiles.startUnavailableTests() }
                        .disabled(profiles.busy || profiles.checksPaused || !(snap?.profiles.contains(where: \.isUnavailable) ?? false))
                }
            }
        }
    }

    private func retest(_ name: String) {
        formError = nil
        notice = nil
        Task {
            if await profiles.test(name) {
                notice = profiles.snapshot?.entry(name)?.isDisabled == true
                    ? "Check succeeded; \(name) remains disabled."
                    : "\"\(name)\" is available."
            }
        }
    }

    @ViewBuilder private func legacyModelField(_ placeholder: String) -> some View {
        if legacyMaintenance {
            Text(draft.model.isEmpty ? "继承账号默认模型" : draft.model).foregroundStyle(.secondary)
        } else {
            TextField(placeholder, text: $draft.model).textFieldStyle(.roundedBorder)
        }
    }

    private var actions: some View {
        HStack {
            if !draft.isNew && !legacyMaintenance {
                Button("Use profile") { use(draft.name) }
                    .disabled(profiles.busy || draft.name == snap?.configuredDefault || snap?.entry(draft.name)?.isDisabled == true)
                    .help("Make this the default for new runs")
            }
            if !draft.isNew {
                Button("Delete Profile…") {
                    deleteTarget = snap?.entry(draft.name)
                    formError = nil
                    notice = nil
                    confirmingDelete = true
                }
                    .disabled(profiles.busy || draft.name == snap?.configuredDefault)
            }
            Spacer()
            Button(draft.isNew ? "Create and use" : "Save") { save() }
                .keyboardShortcut(.defaultAction)
                .disabled(profiles.busy || snap == nil || missingSecret)
                .help(missingSecret ? "Enter the new credential first" : "")
        }
    }

    private var canDeleteAccount: Bool {
        guard let entry = deleteTarget, let account = entry.codexAccount, !account.isEmpty else { return false }
        return !(snap?.profiles.contains { $0.name != entry.name && $0.codexAccount == account } ?? true)
    }

    private func deleteProfile(account: Bool) {
        guard let target = deleteTarget else { return }
        let request = ProfileDeleteRequest(name: target.name, account: account)
        Task {
            if await profiles.delete(request) {
                draft = ProfileDraft.new()
                selection = ""
                changedOnDisk = false
                notice = "Deleted \(request.name)."
                syncSelection()
            }
        }
    }

    private var missingSecret: Bool {
        !draft.isCodex && !draft.isAgy && (draft.credential == .token || draft.credential == .tokenCmd)
            && draft.secret.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    @ViewBuilder private func accountBindingField(selection: Binding<String>, catalog: ProfileAccountCatalog) -> some View {
        VStack(alignment: .leading, spacing: 3) {
            HStack(spacing: 6) {
                Picker("Account", selection: selection) {
                    ForEach(catalog.options) { option in
                        Text(option.title).tag(option.name)
                    }
                }
                .labelsHidden()
                if let openAccounts {
                    Button("账号管理") { openAccounts() }.controlSize(.small)
                }
            }
            if let warning = catalog.summaryWarning {
                accountWarningRow(warning)
            }
        }
    }

    private func accountWarningRow(_ warning: String) -> some View {
        HStack(spacing: 4) {
            Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(.orange)
            Text(warning).font(.system(size: 10)).foregroundStyle(.orange).lineLimit(1).truncationMode(.tail)
                .help(warning)
            if let openAccounts {
                Spacer(minLength: 2)
                Button("去修复") { openAccounts() }.controlSize(.mini)
            }
        }
    }

    private func label(_ s: String) -> some View {
        Text(s).foregroundStyle(.secondary).frame(width: 84, alignment: .trailing)
    }

    private func authText(_ mode: String) -> String {
        switch mode {
        case "token": return "API token saved"
        case "token_cmd": return "token command saved"
        case "native": return "Claude sign-in"
        default: return "no credential"
        }
    }

    // MARK: actions

    private func choose(_ name: String) {
        guard let e = snap?.entry(name) else { return }
        creating = false
        selection = name
        draft = ProfileDraft(editing: e)
        changedOnDisk = false
        formError = nil
        notice = nil
        profiles.clearActionError()
    }

    private func syncSelection() {
        guard let s = snap else { return }
        if draft.isNew {
            // First load: select the active profile. A form the user is filling in is never replaced.
            if !creating && selection.isEmpty && !s.profiles.isEmpty && !draft.isDirty {
                choose(s.entry(s.active)?.name ?? s.profiles[0].name)
            }
            return
        }
        switch ProfileDraft.sync(draft: draft, stored: s.entry(selection)) {
        case .none: break
        case .reload(let e): draft = ProfileDraft(editing: e); changedOnDisk = false
        case .keepEdits: changedOnDisk = true
        case .removed: draft = ProfileDraft.new(); selection = ""; changedOnDisk = false
        }
    }

    private func linkAccount() {
        let name = accountName.isEmpty ? draft.codexAccount : accountName
        let panel = NSOpenPanel()
        panel.title = "Link Codex auth.json"
        panel.message = "Link \(name) to a private OAuth auth.json. Refreshes share this file; configuration and sessions stay separate. Existing authentication is backed up."
        panel.canChooseDirectories = false
        panel.allowsMultipleSelection = false
        panel.begin { response in
            guard response == .OK, let url = panel.url else { return }
            Task { @MainActor in
                formError = nil
                notice = nil
                if await profiles.linkAccount(name: name, authURL: url) {
                    accountName = ""
                    notice = "Account \(name) linked. Select it and save to change the profile account."
                }
            }
        }
    }

    private func importAccount() {
        let panel = NSOpenPanel()
        panel.title = "Import Codex auth.json"
        panel.message = "Choose an existing Codex OAuth auth.json. A private managed copy will be created."
        panel.canChooseDirectories = false
        panel.allowsMultipleSelection = false
        panel.begin { response in
            guard response == .OK, let url = panel.url else { return }
            Task { @MainActor in
                do {
                    let values = try url.resourceValues(forKeys: [.fileSizeKey])
                    guard (values.fileSize ?? 0) <= 1_048_576 else { formError = "Authentication file is too large."; return }
                    let data = try Data(contentsOf: url)
                    let name = accountName
                    if await profiles.importAccount(name: name, data: data) {
                        draft.codexAccount = name
                        accountName = ""
                        notice = "Managed account added. Save the profile to use it."
                    }
                } catch { formError = "Could not read the selected authentication file." }
            }
        }
    }

    private func save() {
        formError = nil
        notice = nil
        profiles.clearActionError()
        let request: ProfileSaveRequest
        do { request = try draft.request(existingNames: names) } catch {
            formError = (error as? LocalizedError)?.errorDescription ?? "Check the profile fields."
            return
        }
        let wasNew = draft.isNew
        Task {
            if await profiles.save(request) {
                draft.secret = ""
                if wasNew { creating = false; selection = request.name }
                changedOnDisk = false
                if let e = profiles.snapshot?.entry(request.name) { draft = ProfileDraft(editing: e) }
                notice = wasNew ? "Created \"\(request.name)\" and set it as the default for new runs." : "Saved \"\(request.name)\"."
            }
        }
    }

    private func use(_ name: String) {
        formError = nil
        notice = nil
        Task {
            if await profiles.use(name) { notice = "\"\(name)\" is now the default for new runs." }
        }
    }
}

// MARK: - Agent skills

struct SkillsSettingsView: View {
    @ObservedObject var skills: AgentSkillsModel

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                Text("Offload skill and delegation policy for your coding agents (user scope).").font(.system(size: 11)).foregroundStyle(.secondary)
                Spacer()
                if skills.busy { ProgressView().controlSize(.small) }
                Button { skills.refresh() } label: { Image(systemName: "arrow.clockwise") }
                    .buttonStyle(.borderless).disabled(skills.busy || !skills.isAvailable).help("Re-read the state on disk")
            }
            if let s = skills.snapshot {
                ForEach(s.agents) { AgentCard(agent: $0, skills: skills) }
                if !s.warnings.isEmpty {
                    Text(s.warnings.joined(separator: " ")).font(.system(size: 10)).foregroundStyle(.secondary)
                        .lineLimit(3).fixedSize(horizontal: false, vertical: true)
                }
            } else {
                Text(skills.loadError ?? "Loading…").foregroundStyle(.secondary).frame(maxWidth: .infinity, minHeight: 120)
            }
            if let e = skills.actionError ?? (skills.snapshot == nil ? nil : skills.loadError) {
                Label(e, systemImage: "exclamationmark.triangle.fill").foregroundStyle(.orange)
                    .font(.system(size: 11)).lineLimit(3).fixedSize(horizontal: false, vertical: true)
            }
            Spacer(minLength: 0)
            Label("Restart running agent sessions to apply changes.", systemImage: "arrow.triangle.2.circlepath")
                .font(.system(size: 11)).foregroundStyle(.secondary)
            Text("This shows what is installed on disk for new sessions, not what an already-running session has loaded.")
                .font(.system(size: 10)).foregroundStyle(.secondary).lineLimit(2).fixedSize(horizontal: false, vertical: true)
        }
        .padding(14)
        .onAppear { if skills.snapshot == nil { skills.refresh() } }
    }
}

struct AgentCard: View {
    let agent: AgentSkill
    @ObservedObject var skills: AgentSkillsModel

    var body: some View {
        Card(tint: tint) {
            VStack(alignment: .leading, spacing: 5) {
                HStack {
                    Text(agent.title).font(.system(size: 13, weight: .semibold))
                    Text(agent.statusLabel).font(.system(size: 10, weight: .semibold))
                        .padding(.horizontal, 6).padding(.vertical, 1)
                        .background(tint.opacity(0.2), in: Capsule()).foregroundStyle(tint)
                    Spacer()
                    if skills.busyAgent == agent.agent { ProgressView().controlSize(.small) }
                    ForEach(agent.actions, id: \.self) { action in
                        Button(title(action)) { Task { await skills.setEnabled(agent.agent, action != .disable) } }
                            .disabled(skills.busy)
                    }
                }
                if !agent.message.isEmpty {
                    Text(agent.message).font(.system(size: 11)).foregroundStyle(.secondary)
                        .lineLimit(3).fixedSize(horizontal: false, vertical: true)
                }
                if agent.overrideShadowed {
                    Text("A more specific local override shadows this installation.").font(.system(size: 10)).foregroundStyle(.orange)
                }
                Text("Skill: \(agent.skillState) · Policy: \(agent.policyState)").font(.system(size: 10)).foregroundStyle(.secondary)
                Text(agent.skillPath).font(.system(size: 9, design: .monospaced)).foregroundStyle(.secondary)
                    .lineLimit(1).truncationMode(.middle).help(agent.skillPath)
                Text(agent.policyPath).font(.system(size: 9, design: .monospaced)).foregroundStyle(.secondary)
                    .lineLimit(1).truncationMode(.middle).help(agent.policyPath)
            }
        }
    }

    private func title(_ a: AgentSkill.Action) -> String {
        switch a {
        case .enable: return "Enable"
        case .update: return "Update"
        case .disable: return "Disable"
        }
    }

    private var tint: Color {
        switch agent.status {
        case "enabled": return agent.updateAvailable ? .omBlue : .omTeal
        case "blocked", "shadowed": return .orange
        case "partial": return .omPurple
        default: return .secondary
        }
    }
}

// MARK: - App

struct AppSettingsView: View {
    @ObservedObject var updates: UpdateManager
    @ObservedObject var motion: MotionController

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("Updates").font(.system(size: 13, weight: .semibold))
            Toggle("Check for updates automatically", isOn: $updates.autoCheck)
            Toggle("Restart when the installed App changes", isOn: $updates.restartOnAppChange)
            Text("New releases show a red dot and need your confirmation. A release replaces the whole App and its bundled CLI; restart waits for chats, drafts and profile edits.")
                .font(.system(size: 10)).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            if let reason = updates.restartWaitReason {
                Text(reason).font(.system(size: 10)).foregroundStyle(.orange).lineLimit(2)
            } else if let problem = updates.localChanges.problem {
                Text(problem).font(.system(size: 10)).foregroundStyle(.orange).lineLimit(2)
            }
            if let changed = updates.localChanges.cliChangedAt {
                Text("CLI changed on disk · data refreshed \(changed.formatted(date: .omitted, time: .shortened))")
                    .font(.system(size: 10)).foregroundStyle(.secondary).lineLimit(1)
            }
            Divider()
            CLIInstallsSection(installs: updates.cliInstalls, selected: updates.localChanges.cliURL)
            Divider()
            Text("Appearance").font(.system(size: 13, weight: .semibold))
            Toggle("Animate status symbol", isOn: $motion.decorativeEnabled)
                .disabled(motion.systemReduceMotion)
            Text(motion.systemReduceMotion
                 ? "Off because Reduce Motion is on in System Settings. The status text and counts are unchanged."
                 : "A slow fade while work is running, and one short pulse when something needs attention. Status text and counts stay the same.")
                .font(.system(size: 10)).foregroundStyle(.secondary).lineLimit(2).fixedSize(horizontal: false, vertical: true)
            Divider()
            HStack {
                Button("Check for Updates Now") { updates.checkNow(manual: true) }.disabled(updates.isBusy)
                Text(status).font(.system(size: 11)).foregroundStyle(.secondary).lineLimit(2)
            }
            Spacer(minLength: 0)
            Text("Offload Monitor \(updates.currentVersionText)").font(.system(size: 10)).foregroundStyle(.secondary)
        }
        .padding(12)
    }

    private var status: String {
        switch updates.phase {
        case .idle: return ""
        case .checking: return "Checking…"
        case .upToDate(let at): return "Up to date · checked \(at.formatted(date: .omitted, time: .shortened))"
        case .available(let c): return "Version \(c.version) is available."
        case .downloading(let c): return "Downloading \(c.version)…"
        case .ready(let c): return "Version \(c.version) is ready. Use Update and Restart in the main panel."
        case .installing(let c): return "Installing \(c.version)…"
        case .failed(let m): return m
        }
    }
}
