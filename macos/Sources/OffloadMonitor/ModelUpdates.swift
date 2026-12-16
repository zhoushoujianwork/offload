import Foundation
import SwiftUI

struct ModelUpdatePolicy: Codable, Equatable {
    struct Change: Codable, Equatable {
        var from: String
        var to: String
        var at: String
        var rollback: Bool?
        var summary: String { "\(rollback == true ? "已回退" : "已升级")  \(from) → \(to)" }
    }
    var mode: String
    var checked: String?
    var status: String?
    var blocked: String?
    var history: [Change]?

    static func date(_ value: String) -> Date? {
        let parser = ISO8601DateFormatter()
        parser.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return parser.date(from: value) ?? ISO8601DateFormatter().date(from: value)
    }

    func due(at now: Date) -> Bool {
        guard mode == "family" || mode == "recommended" else { return false }
        guard let checked, let date = Self.date(checked) else { return true }
        return now.timeIntervalSince(date) >= 6 * 3600
    }

    var label: String {
        switch status {
        case "current": return "已是最新"
        case "upgraded": return "已升级"
        case "blocked", "rolled_back": return "已暂停该版本"
        case "catalog_unavailable": return "暂时无法获取列表"
        case "review": return "请手动确认模型"
        case "probe_failed": return "验证未通过，已保留原模型"
        default: return "待检查"
        }
    }
}

struct ModelUpdateControls: View {
    @ObservedObject var profiles: ProfilesModel
    let entry: ProfileEntry
    let policy: ModelUpdatePolicy

    private func perform(_ action: String? = nil) {
        Task { await profiles.updateModels([entry.name] + (action.map { [$0] } ?? [])) }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            HStack {
                Picker("模型策略", selection: Binding(get: { policy.mode }, set: { perform($0) })) {
                    Text("固定版本").tag("fixed")
                    Text("同系列最新版").tag("family")
                    Text("官方推荐").tag("recommended")
                }.labelsHidden().frame(maxWidth: 160)
                if policy.mode != "fixed" {
                    Button("检查更新") { perform() }
                        .disabled(entry.isDisabled || entry.isUnavailable || profiles.checksPaused)
                }
                if let history = policy.history, let last = history.last {
                    Menu("历史") {
                        if last.rollback != true, last.to == entry.model, !last.from.isEmpty {
                            Button("回退到 \(last.from)") { perform("rollback") }
                            Divider()
                        }
                        ForEach(history.indices.reversed(), id: \.self) { i in
                            Text("\(history[i].at.prefix(10))  \(history[i].summary)")
                        }
                    }.fixedSize()
                }
            }
            if policy.mode != "fixed" {
                HStack {
                    Text(policy.label)
                    if let checked = policy.checked, let date = ModelUpdatePolicy.date(checked) {
                        Text(date, style: .relative)
                    }
                }.font(.caption).foregroundStyle(.secondary)
                Text("每 6 小时检查，新版本验证可能计费。").font(.caption2).foregroundStyle(.secondary)
            }
        }.disabled(profiles.busy || profiles.updatingModels)
    }
}
