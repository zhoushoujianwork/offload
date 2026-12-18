import SwiftUI

private func statusTime(_ date: Date) -> String {
    let formatter = DateFormatter()
    formatter.locale = Locale(identifier: "zh_CN")
    formatter.dateFormat = Calendar.current.isDateInToday(date) ? "HH:mm" : "M月d日 HH:mm"
    return formatter.string(from: date)
}

private func statusTime(_ raw: String) -> String {
    let parser = ISO8601DateFormatter()
    let date = parser.date(from: raw)
    parser.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
    return (date ?? parser.date(from: raw)).map(statusTime) ?? "时间未知"
}

enum ProfileSection: String, CaseIterable {
    case gateway = "Claude 第三方代理"
    case subscription = "AGY 订阅"
    case other = "其他配置"
}

enum ProfileHealth: String {
    case available = "可用", unavailable = "不可用", unchecked = "未检测"
    case exhausted = "额度耗尽", disabled = "已停用", checking = "检测中"
    case zero = "额度 0%", unknown = "额度未知"

    var tint: Color {
        switch self {
        case .available: return .green
        case .unavailable: return .red
        case .exhausted: return .orange
        case .checking: return .accentColor
        default: return .secondary
        }
    }
}

enum ProfileFilter: String, CaseIterable {
    case all = "全部", attention = "需关注", unchecked = "未检测", disabled = "已停用"

    func includes(_ entry: ProfileEntry, search: String) -> Bool {
        let term = search.trimmingCharacters(in: .whitespacesAndNewlines)
        guard term.isEmpty || entry.name.localizedCaseInsensitiveContains(term)
            || entry.model.localizedCaseInsensitiveContains(term) else { return false }
        switch self {
        case .all: return true
        case .attention: return [.unavailable, .exhausted].contains(entry.health)
        case .unchecked: return [.unchecked, .unknown].contains(entry.health)
        case .disabled: return entry.isDisabled
        }
    }
}

extension ProfileEntry {
    var isClaudeGateway: Bool { backend == "claude" && authMode != "native" }

    var section: ProfileSection {
        if isClaudeGateway { return .gateway }
        return backend == "agy" ? .subscription : .other
    }

    var health: ProfileHealth {
        if isDisabled { return .disabled }
        if isUnavailable { return .unavailable }
        if backend == "agy" || (backend == "codex" && quota != nil) {
            // A cached value is shown like a fresh one. Only a confirmed exhausted status warns.
            // A cached zero stays visible as 0% without claiming the pool is confirmed exhausted.
            switch quota?.display {
            case .exhausted?: return .exhausted
            case .remaining(let fraction)?: return fraction > 0 ? .available : .zero
            default: return .unknown
            }
        }
        if isClaudeGateway && lastSuccessAt == nil { return .unchecked }
        return .available
    }

    /// Remaining value and update time on separate lines, so the row stays narrow when the date is shown.
    var quotaRowNote: (remaining: String, updated: String?)? {
        guard !isDisabled, !isUnavailable, backend == "agy" || (backend == "codex" && quota != nil) else { return nil }
        guard let quota else { return ("尚无额度数据", nil) }
        return (quota.remainingText, quota.updatedText().map { $0 + " 更新" })
    }

    var statusNote: String {
        switch health {
        case .disabled: return accountDisabled == true ? "关联账号已停用" : "已暂停检测"
        case .unavailable:
            let reason = unavailableReason ?? "检测失败"
            let summary = reason.components(separatedBy: " · ").first ?? reason
            return unavailableAt.map { summary + " · " + statusTime($0) } ?? summary
        case .unchecked: return "暂无成功记录"
        case .exhausted: return quota?.retryAt.map { statusTime($0) + " 恢复" } ?? "恢复时间未知"
        case .unknown: return quota?.noteText() ?? "尚无额度数据"
        case .zero: return quota?.noteText() ?? "0% 剩余"
        case .available:
            if backend == "agy" || (backend == "codex" && quota != nil) { return quota?.noteText() ?? "额度未知" }
            if let lastSuccessAt { return statusTime(lastSuccessAt) + " 成功" }
            return backend == "codex" ? "Codex" : "Claude 原生登录"
        case .checking: return ""
        }
    }
}

struct ProfileOverview: View {
    @ObservedObject var profiles: ProfilesModel
    @Binding var selection: String
    var allowsCreation = true
    let edit: (String?) -> Void
    @State private var search = ""
    @State private var filter = ProfileFilter.all

    private var entries: [ProfileEntry] { (profiles.snapshot?.profiles ?? []).filter { $0.gatewayAccount != true } }
    private var visible: [ProfileEntry] { entries.filter { filter.includes($0, search: search) } }
    private var current: ProfileEntry? { visible.first { $0.name == selection } ?? visible.first }

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                Text("Profile 状态").font(.headline)
                Text("\(entries.filter { $0.health == .available }.count) / \(entries.count) 可用")
                    .font(.caption).foregroundStyle(.secondary)
                Spacer()
                TextField("搜索名称或模型", text: $search).textFieldStyle(.roundedBorder).frame(width: 155)
                if allowsCreation {
                    Button { edit(nil) } label: { Label("新建", systemImage: "plus") }
                        .disabled(profiles.busy || profiles.snapshot == nil)
                }
            }
            Picker("筛选", selection: $filter) {
                ForEach(ProfileFilter.allCases, id: \.self) { option in
                    Text(option == .attention ? "需关注 \(entries.filter { option.includes($0, search: search) }.count)" : option.rawValue).tag(option)
                }
            }.labelsHidden().pickerStyle(.segmented)
            if let error = profiles.loadError {
                Text(error).lineLimit(2).foregroundStyle(.orange)
            }
            if visible.isEmpty {
                Text(profiles.snapshot == nil ? "正在读取配置…" : entries.isEmpty ? "尚无 Profile，请先新建。" : "没有符合条件的 Profile")
                    .foregroundStyle(.secondary).frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                ScrollView {
                    VStack(spacing: 12) {
                        ForEach(ProfileSection.allCases, id: \.self) { section in
                            group(section, rows: visible.filter { $0.section == section })
                        }
                    }
                }
                if let current { detail(current) }
            }
            if let error = profiles.actionError {
                Text(error).foregroundStyle(.orange).lineLimit(2)
            }
            Text(profiles.checksPaused ? "Offload 已关闭，检测和额度刷新已暂停。" :
                 "代理在调用或检测后更新，不可用时每 30 分钟复检。AGY 额度每 5 分钟刷新。")
                .font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
        }
        .padding(14)
    }

    @ViewBuilder private func group(_ section: ProfileSection, rows: [ProfileEntry]) -> some View {
        if !rows.isEmpty {
            VStack(alignment: .leading, spacing: 5) {
                Text("\(section.rawValue) · \(rows.count)").font(.caption.weight(.semibold)).foregroundStyle(.secondary)
                VStack(spacing: 0) {
                    ForEach(rows) { entry in
                        if entry.id != rows.first?.id { Divider() }
                        Button { selection = entry.name } label: {
                            row(entry).contentShape(Rectangle())
                        }
                        .buttonStyle(.plain)
                        .background(current?.name == entry.name ? Color.accentColor.opacity(0.14) : Color.clear)
                        .accessibilityAddTraits(current?.name == entry.name ? .isSelected : [])
                    }
                }
                .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 9))
                .clipShape(RoundedRectangle(cornerRadius: 9))
                .overlay(RoundedRectangle(cornerRadius: 9).stroke(.quaternary))
            }
        }
    }

    private func row(_ entry: ProfileEntry) -> some View {
        let state: ProfileHealth = profiles.testing.contains(entry.name) ? .checking : entry.health
        return HStack(spacing: 9) {
            Image(systemName: entry.isClaudeGateway ? "asterisk" : entry.backend == "agy" ? "sparkles" : "terminal")
                .foregroundStyle(entry.isClaudeGateway ? Color.orange : Color.accentColor)
                .frame(width: 24, height: 24).background(.quaternary, in: RoundedRectangle(cornerRadius: 6))
            VStack(alignment: .leading, spacing: 2) {
                Text(entry.name).fontWeight(.medium)
                Text(entry.model.isEmpty ? "默认模型" : entry.model).font(.caption).foregroundStyle(.secondary)
            }
            .frame(width: 168, alignment: .leading).truncationMode(.middle)
            HStack(spacing: 5) {
                Circle().fill(state.tint).frame(width: 7, height: 7)
                Text(state.rawValue).foregroundStyle(state.tint)
            }.frame(width: 78, alignment: .leading)
            Spacer(minLength: 0)
            if state == .available, case .remaining(let fraction)? = entry.quota?.display {
                ProgressView(value: min(1, max(0, fraction))).frame(width: 54).tint(.green)
            }
            if let note = entry.quotaRowNote, [.available, .zero, .unknown].contains(state) {
                VStack(alignment: .trailing, spacing: 1) {
                    Text(note.remaining)
                    if let updated = note.updated { Text(updated) }
                }.font(.caption).foregroundStyle(.secondary)
            } else {
                Text(entry.statusNote).font(.caption).foregroundStyle(.secondary)
            }
            Image(systemName: "chevron.right").font(.caption).foregroundStyle(.secondary)
        }
        .lineLimit(1).padding(.horizontal, 10).frame(height: 44)
        .help(entry.name + " · " + entry.statusNote)
    }

    private func detail(_ entry: ProfileEntry) -> some View {
        VStack(alignment: .leading, spacing: 7) {
            HStack {
                Text(entry.name).bold().lineLimit(1).truncationMode(.middle)
                Text(entry.health.rawValue).foregroundStyle(entry.health.tint).fixedSize()
                Spacer()
                Button("编辑配置") { edit(entry.name) }.disabled(profiles.busy)
                if !entry.isDisabled {
                    if entry.backend == "agy" || (entry.backend == "codex" && entry.quota != nil) {
                        QuotaButton(entry: entry, profiles: profiles)
                    } else {
                        Button(entry.isUnavailable ? "重新检测" : "检测可用性") {
                            Task { await profiles.test(entry.name) }
                        }
                        .buttonStyle(.borderedProminent)
                        .disabled(profiles.busy || profiles.checksPaused)
                    }
                }
            }
            Text(entry.isUnavailable ? (entry.unavailableReason ?? "检测失败") : entry.statusNote)
                .lineLimit(2).help(entry.isUnavailable ? entry.unavailableDetail : entry.statusNote)
            if !entry.isDisabled {
                Text(footnote(entry)).lineLimit(2).font(.caption).foregroundStyle(.secondary)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(11).background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 9))
        .overlay(RoundedRectangle(cornerRadius: 9).stroke(.quaternary))
    }

    private func footnote(_ entry: ProfileEntry) -> String {
        if entry.backend == "agy" || (entry.backend == "codex" && entry.quota != nil) { return entry.quota?.group ?? "点击额度标签查看详情或刷新" }
        let hint = "手动检测会发起一次最小模型请求，可能产生费用。"
        if let next = profiles.nextRecovery(for: entry) {
            return (next > Date() ? "预计 " + statusTime(next) + " 复检" : "等待自动复检") + " · " + hint
        }
        return hint
    }
}
