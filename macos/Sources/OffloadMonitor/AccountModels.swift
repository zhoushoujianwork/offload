import Foundation
import SwiftUI

// MARK: - `offload accounts list --json`

enum AccountBackend: String, CaseIterable, Identifiable, Codable {
    case codex
    case claude
    case agy

    var id: String { rawValue }

    var title: String {
        switch self {
        case .codex: return "Codex"
        case .claude: return "Claude"
        case .agy: return "AGY"
        }
    }

    var sectionTitle: String {
        switch self {
        case .codex: return "Codex"
        case .claude: return "Claude 原生"
        case .agy: return "Antigravity (AGY)"
        }
    }

    var symbol: String {
        switch self {
        case .codex: return "terminal"
        case .claude: return "person.crop.circle"
        case .agy: return "sparkles"
        }
    }

    var unboundLabel: String {
        switch self {
        case .codex: return "System Codex account"
        case .claude: return "System Claude sign-in"
        case .agy: return "System AGY sign-in"
        }
    }
}

enum AccountStatus: String, Equatable {
    case ready = "ready"
    case unchecked = "unchecked"
    case loginRequired = "login_required"
    case linked = "linked"
    case broken = "broken"
    case disabled = "disabled"
    case unknown

    init(raw: String) {
        self = AccountStatus(rawValue: raw) ?? .unknown
    }

    var label: String {
        switch self {
        case .ready: return "可用"
        case .unchecked: return "未检测"
        case .loginRequired: return "需要登录"
        case .linked: return "外部链接"
        case .broken: return "凭据损坏"
        case .disabled: return "已停用"
        case .unknown: return "状态未知"
        }
    }

    var pickerTag: String? {
        switch self {
        case .ready: return nil
        case .unchecked: return "未检测"
        case .loginRequired: return "需要登录"
        case .linked: return "外部链接"
        case .broken: return "已损坏"
        case .disabled: return "已停用"
        case .unknown: return "未知"
        }
    }

    var tint: Color {
        switch self {
        case .ready: return .green
        case .broken: return .red
        case .loginRequired, .linked: return .orange
        case .unchecked, .disabled, .unknown: return .secondary
        }
    }

    var isBroken: Bool { self == .broken }
    var isDisabled: Bool { self == .disabled }
    var hasLoginIssue: Bool { self == .loginRequired || self == .broken || self == .linked }
    var needsConfirmationForLogin: Bool { self == .broken || self == .linked }

    var shortIssueTag: String? {
        switch self {
        case .loginRequired: return "需重新登录"
        case .broken: return "建议修复"
        case .linked: return "建议迁移"
        default: return nil
        }
    }

    var issueMessage: String? {
        switch self {
        case .loginRequired: return "尚未完成登录或登录已过期，请点击登录重新授权。"
        case .broken: return "本地账号凭据异常或已损坏，请确认后重新登录修复。"
        case .linked: return "当前为外部共享链接账号，可确认后迁移为独立托管登录。"
        default: return nil
        }
    }

    var loginButtonTitle: String {
        switch self {
        case .broken: return "修复并登录…"
        case .linked: return "迁移登录…"
        case .loginRequired, .unchecked: return "登录"
        case .ready, .disabled, .unknown: return "重新登录"
        }
    }
}

enum AccountAction: String, Equatable {
    case login
    case check
    case enable
    case disable
    case delete
}

struct ManagedAccount: Codable, Equatable, Identifiable {
    var backend: String
    var name: String
    var status: String
    var profiles: [String]
    var checkedAt: String?
    var quota: ProfileQuota? = nil

    var id: String { "\(backend)/\(name)" }
    var parsedBackend: AccountBackend? { AccountBackend(rawValue: backend) }
    var parsedStatus: AccountStatus { AccountStatus(raw: status) }

    init(backend: String, name: String, status: String, profiles: [String] = [], checkedAt: String? = nil) {
        self.backend = backend
        self.name = name
        self.status = status
        self.profiles = profiles
        self.checkedAt = checkedAt
    }

    private enum CodingKeys: String, CodingKey {
        case backend, name, status, profiles, checkedAt, quota
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        backend = try c.decode(String.self, forKey: .backend)
        name = try c.decode(String.self, forKey: .name)
        status = try c.decode(String.self, forKey: .status)
        profiles = try c.decodeIfPresent([String].self, forKey: .profiles) ?? []
        checkedAt = try c.decodeIfPresent(String.self, forKey: .checkedAt)
        quota = try c.decodeIfPresent(ProfileQuota.self, forKey: .quota)
    }

    var checkedDate: Date? {
        guard let checkedAt, !checkedAt.isEmpty else { return nil }
        let parser = ISO8601DateFormatter()
        if let d = parser.date(from: checkedAt) { return d }
        parser.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return parser.date(from: checkedAt)
    }

    var checkedSummary: String? {
        guard let date = checkedDate else { return nil }
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "zh_CN")
        formatter.dateFormat = Calendar.current.isDateInToday(date) ? "HH:mm" : "M月d日 HH:mm"
        return formatter.string(from: date)
    }
}

struct AccountsProviderGroup: Equatable, Identifiable {
    var provider: String
    var title: String
    var accounts: [ManagedAccount]
    var id: String { provider }
}

struct AccountsSnapshot: Codable, Equatable {
    var accounts: [ManagedAccount]

    init(accounts: [ManagedAccount] = []) {
        self.accounts = accounts
    }

    private enum CodingKeys: String, CodingKey {
        case accounts
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        accounts = try c.decode([ManagedAccount]?.self, forKey: .accounts) ?? []
    }

    static func decode(_ data: Data) throws -> AccountsSnapshot {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        do {
            return try decoder.decode(AccountsSnapshot.self, from: data)
        } catch {
            throw CLIError.badOutput("accounts")
        }
    }

    func account(backend: String, name: String) -> ManagedAccount? {
        accounts.first { $0.backend == backend && $0.name == name }
    }

    func accounts(for backend: String) -> [ManagedAccount] {
        accounts.filter { $0.backend == backend }
    }

    var readyCount: Int {
        accounts.filter { $0.parsedStatus == .ready }.count
    }

    var groupedByProvider: [AccountsProviderGroup] {
        var groups: [AccountsProviderGroup] = []
        let knownOrder = AccountBackend.allCases
        for backend in knownOrder {
            let matching = accounts.filter { $0.backend == backend.rawValue }
            if !matching.isEmpty {
                groups.append(AccountsProviderGroup(provider: backend.rawValue, title: backend.sectionTitle, accounts: matching))
            }
        }
        let knownRaw = Set(knownOrder.map(\.rawValue))
        let extras = Set(accounts.map(\.backend).filter { !knownRaw.contains($0) }).sorted()
        for raw in extras {
            let matching = accounts.filter { $0.backend == raw }
            groups.append(AccountsProviderGroup(provider: raw, title: raw, accounts: matching))
        }
        return groups
    }
}

// MARK: - Validation

enum AccountValidation {
    static func validBackend(_ backend: String) -> Bool {
        AccountBackend(rawValue: backend) != nil
    }

    static func validName(_ name: String) -> Bool {
        name.range(of: #"^[a-z0-9][a-z0-9-]{0,31}\z"#, options: .regularExpression) != nil
    }

    static func validateNew(backend: String, name: String, existing: [ManagedAccount]) -> String? {
        guard validBackend(backend) else { return "请选择有效的服务商。" }
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return "请输入账号名称。" }
        guard validName(trimmed) else { return "账号名须为 1–32 个小写字母、数字或短横线，首位不能是短横线。" }
        if existing.contains(where: { $0.backend == backend && $0.name == trimmed }) {
            return "该服务商下已存在同名账号，请直接在列表中重新登录。"
        }
        return nil
    }
}

// MARK: - AGY quota summary derived from associated profiles

struct AccountQuotaSummary: Equatable {
    struct Item: Equatable, Identifiable {
        var profileNames: [String]
        var quota: ProfileQuota
        var id: [String] { profileNames }
        var profileName: String { profileNames.joined(separator: "、") }
        var title: String {
            if let group = quota.group, !group.isEmpty { return group }
            let ids = quota.buckets?.map(\.id).filter { !$0.isEmpty } ?? []
            return ids.isEmpty ? profileName : ids.joined(separator: " / ")
        }

        var shortLabel: String {
            switch quota.display {
            case .exhausted: return "额度耗尽"
            case .remaining(let fraction): return ProfileQuota.percent(fraction) + " 剩余"
            case .unknown: return "额度未知"
            }
        }

        var shortTint: Color {
            switch quota.display {
            case .exhausted: return .orange
            case .remaining: return .monitorAccent
            case .unknown: return .secondary
            }
        }
    }

    var items: [Item]

    static func forAccount(_ account: ManagedAccount, profiles: [ProfileEntry]) -> AccountQuotaSummary? {
        if account.backend == "codex", let quota = account.quota {
            return AccountQuotaSummary(items: [Item(profileNames: ["Codex"], quota: quota)])
        }
        guard account.backend == AccountBackend.agy.rawValue else { return nil }
        let listed = Set(account.profiles)
        let matching = profiles.filter { entry in
            entry.backend == AccountBackend.agy.rawValue && (entry.account.map { $0 == account.name } ?? listed.contains(entry.name))
        }
        return pools(matching)
    }

    // Group only within one login. An unknown group without bucket IDs
    // carries no evidence that two profiles share the same balance.
    static func pools(_ entries: [ProfileEntry]) -> AccountQuotaSummary? {
        var items: [Item] = []
        var indices: [[String]: Int] = [:]
        for entry in entries {
            let quota = entry.quota ?? ProfileQuota(status: "unknown")
            let buckets = quota.buckets?.map(\.id).filter { !$0.isEmpty }.sorted() ?? []
            let key: [String]
            if let group = quota.group, !group.isEmpty { key = ["group", group] + buckets }
            else if !buckets.isEmpty { key = ["buckets"] + buckets }
            else { key = ["profile", entry.name] }
            if let index = indices[key] {
                items[index].profileNames.append(entry.name)
            } else {
                indices[key] = items.count
                items.append(Item(profileNames: [entry.name], quota: quota))
            }
        }
        return items.isEmpty ? nil : AccountQuotaSummary(items: items)
    }

    /// The last known value of every pool that is not exhausted, cached or fresh. Zero is kept.
    var lowestRemainingFraction: Double? {
        items.compactMap { item -> Double? in
            if case .remaining(let fraction) = item.quota.display { return fraction }
            return nil
        }.min()
    }

    var hasExhausted: Bool { items.contains { $0.quota.display == .exhausted } }
    var allExhausted: Bool { !items.isEmpty && items.allSatisfy { $0.quota.display == .exhausted } }

    var headline: String {
        if allExhausted { return "额度耗尽" }
        if let lowest = lowestRemainingFraction {
            let pct = ProfileQuota.percent(lowest) + " 剩余"
            return hasExhausted ? "部分耗尽 · \(pct)" : pct
        }
        if hasExhausted { return "部分额度耗尽" }
        return "额度未知"
    }

    /// Most recent successful update among the pools, as local time with the date once it is not today.
    func updatedText(now: Date = Date(), calendar: Calendar = .current) -> String? {
        items.compactMap(\.quota.updatedDate).max().map { ProfileQuota.timeText($0, now: now, calendar: calendar) }
    }

    var detailLine: String {
        items.map { "\($0.profileName)：\($0.shortLabel)" }.joined(separator: " · ")
    }

    var tint: Color {
        if hasExhausted { return .orange }
        if let lowest = lowestRemainingFraction, lowest > 0 { return .green }
        return .secondary
    }
}

// MARK: - Profile editor account binding catalog

struct ProfileAccountOption: Equatable, Identifiable {
    var name: String
    var title: String
    var status: AccountStatus?
    var isMissing: Bool
    var id: String { name }
}

struct ProfileAccountCatalog: Equatable {
    var backend: String
    var options: [ProfileAccountOption]
    var selectedWarning: String?
    var brokenNames: [String]

    static func build(backend: String, boundName: String, accounts: AccountsSnapshot?, legacyCodexAccounts: [String]? = nil) -> ProfileAccountCatalog {
        let unboundTitle = AccountBackend(rawValue: backend)?.unboundLabel ?? "System sign-in"
        var options = [ProfileAccountOption(name: "", title: unboundTitle, status: nil, isMissing: false)]

        let managed = accounts?.accounts(for: backend) ?? []
        var seen = Set<String>()
        var broken: [String] = []

        for acc in managed {
            seen.insert(acc.name)
            let st = acc.parsedStatus
            if st.isBroken { broken.append(acc.name) }
            let title = st.pickerTag.map { "\(acc.name) (\($0))" } ?? acc.name
            options.append(ProfileAccountOption(name: acc.name, title: title, status: st, isMissing: false))
        }

        if backend == AccountBackend.codex.rawValue, let legacy = legacyCodexAccounts {
            for name in legacy where !name.isEmpty && !seen.contains(name) {
                seen.insert(name)
                options.append(ProfileAccountOption(name: name, title: name, status: nil, isMissing: false))
            }
        }

        var selectedWarning: String?
        if !boundName.isEmpty {
            if let matched = options.first(where: { $0.name == boundName }) {
                switch matched.status {
                case .broken:
                    selectedWarning = "账号「\(boundName)」凭据已损坏，请前往「账号管理」重新登录修复。"
                case .loginRequired:
                    selectedWarning = "账号「\(boundName)」需要重新登录，请前往「账号管理」完成授权。"
                case .disabled:
                    selectedWarning = "账号「\(boundName)」已停用，新任务将无法使用该账号。"
                default:
                    break
                }
            } else {
                options.append(ProfileAccountOption(name: boundName, title: "\(boundName) (unavailable)", status: nil, isMissing: true))
                selectedWarning = "账号「\(boundName)」当前不可用或未在账号列表中找到。"
            }
        }

        return ProfileAccountCatalog(backend: backend, options: options, selectedWarning: selectedWarning, brokenNames: broken)
    }

    var summaryWarning: String? {
        if let selectedWarning { return selectedWarning }
        if !brokenNames.isEmpty {
            return "检测到已损坏的 \(AccountBackend(rawValue: backend)?.title ?? backend) 账号：\(brokenNames.joined(separator: "、"))，请前往「账号管理」修复。"
        }
        return nil
    }
}

enum AccountOverview {
    static func unmanaged(_ profiles: [ProfileEntry], accounts: [ManagedAccount]) -> [ProfileEntry] {
        profiles.filter { entry in
            !entry.isClaudeGateway && !accounts.contains { account in
                account.backend == entry.backend &&
                ((entry.account ?? entry.codexAccount) == account.name || account.profiles.contains(entry.name))
            }
        }
    }

    static func systemProfiles(_ entries: [ProfileEntry], backend: AccountBackend) -> [ProfileEntry] {
        entries.filter { entry in
            entry.backend == backend.rawValue && !entry.isClaudeGateway &&
                (entry.account ?? "").isEmpty && (entry.codexAccount ?? "").isEmpty
        }
    }

    static func issue(_ accounts: [ManagedAccount], profiles: [ProfileEntry]) -> (id: String, message: String)? {
        if let account = accounts.first(where: { $0.parsedStatus.hasLoginIssue }) {
            return (account.id, "\(account.name) · \(account.parsedStatus.label)")
        }
        let enabled = profiles.filter { !$0.isDisabled }
        for account in accounts where !account.parsedStatus.isDisabled {
            if let quota = AccountQuotaSummary.forAccount(account, profiles: enabled), quota.hasExhausted {
                return (account.id, "\(account.name) · \(quota.headline)")
            }
        }
        let other = unmanaged(enabled, accounts: accounts)
        if let summary = AccountQuotaSummary.pools(systemProfiles(other, backend: .agy)), summary.hasExhausted {
            let count = summary.items.filter { $0.quota.status == "exhausted" }.count
            return ("", "Antigravity 系统账号 · \(count) 个额度池耗尽")
        }
        if let first = other.first(where: { $0.quota?.status == "exhausted" }) {
            return ("", "\(first.name) · 额度耗尽")
        }
        return nil
    }
}
