import SwiftUI

struct ObservationView: View {
    @ObservedObject var model: MonitorModel
    @ObservedObject var updates: UpdateManager
    @ObservedObject var profiles: ProfilesModel
    @ObservedObject var accounts: AccountsModel
    @ObservedObject var offloadSwitch: OffloadSwitchModel
    @ObservedObject var motion: MotionModel
    let openAccounts: (String) -> Void
    private enum Section: String, CaseIterable { case live = "当前", history = "历史", groups = "分布" }
    private enum Grouping: String, CaseIterable { case projects = "项目", models = "模型", callers = "调用方" }
    @State private var section = Section.live
    @State private var grouping = Grouping.projects

    var body: some View {
        VStack(spacing: 11) {
            hero
            OffNoticeRow(model: offloadSwitch)
            NoticeRow(model: model, updates: updates)
            if let issue = AccountOverview.issue(accounts.snapshot?.accounts ?? [], profiles: profiles.snapshot?.profiles ?? []) {
                Button { openAccounts(issue.id) } label: {
                    HStack {
                        Image(systemName: "exclamationmark.triangle")
                        Text(issue.message).fontWeight(.medium).lineLimit(1)
                        Spacer()
                        Text("查看").fixedSize()
                        Image(systemName: "chevron.right")
                    }
                    .padding(.horizontal, 12).frame(height: 35)
                    .background(.orange.opacity(0.12), in: RoundedRectangle(cornerRadius: 9))
                    .contentShape(Rectangle())
                }.buttonStyle(.plain).foregroundStyle(.orange)
            }
            HStack {
                MonitorSegments(values: Section.allCases, selection: $section) { item in
                    if item == .live, let n = model.snapshot?.active.count { return "当前 \(n)" }
                    return item.rawValue
                }.frame(width: 204)
                callerMenu
                Spacer()
                Button { openAccounts("") } label: {
                    HStack { Text("账号额度"); Image(systemName: "chevron.right") }
                }.buttonStyle(.plain).foregroundStyle(Color.monitorAccent)
            }
            if let snapshot = model.snapshot {
                list(snapshot).frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
                Divider()
                UsageTrend(snapshot: snapshot, period: $model.period)
            } else {
                Spacer()
                if model.lastError != nil {
                    Button("重新加载统计") { model.refreshNow() }.disabled(!model.hasCLI || model.isLoading)
                } else { ProgressView().controlSize(.small) }
                Spacer()
            }
        }
        .padding(.horizontal, 20).padding(.vertical, 14)
        .font(.system(size: 12))
        .onAppear { motion.viewAppeared() }
        .onDisappear { motion.viewDisappeared() }
    }

    private var callerMenu: some View {
        Menu {
            Button("全部调用方") { model.callerFilter = nil }
            ForEach(model.callerGroups) { group in
                Button("\(group.name) · \(group.totals.runs)") { model.callerFilter = group.key }
            }
        } label: {
            Label(model.callerFilter ?? "全部调用方", systemImage: "line.3.horizontal.decrease.circle")
        }.menuStyle(.borderlessButton).frame(maxWidth: 132)
    }

    private var hero: some View {
        TimelineView(.periodic(from: .now, by: 5)) { context in
            let status = model.status(at: context.date)
            let snapshot = model.snapshot
            let workload = snapshot?.workload
            let today = snapshot?.daily?.today
            VStack(alignment: .leading, spacing: 12) {
                HStack {
                    if let symbol = status.symbol { StatusSymbolView(name: symbol, motion: motion) }
                    Text(Self.title(status, workload: workload)).font(.system(size: 15, weight: .semibold))
                    Spacer()
                    if let time = model.lastSuccess {
                        Circle().fill(status.freshness == .fresh ? Color.mint : .orange).frame(width: 7, height: 7)
                        Text(status.freshness == .fresh ? "更新于" : "上次成功")
                        Text(time, style: .time).monospacedDigit()
                    }
                }
                HStack(spacing: 16) {
                    count("执行中", snapshot?.processingCount)
                    rule
                    count("排队", workload == nil ? status.counts?.queued : workload?.queued)
                    rule
                    count("停滞", workload == nil ? status.counts?.stalled : workload?.stalled)
                    rule
                    count(today?.peakCoverage == "partial" ? "今日峰值 · 部分" : "今日峰值", today?.peakProcessing)
                }.frame(height: 56)
            }
            .padding(17).foregroundStyle(.white)
            .background(LinearGradient(colors: [Color(red: 0.06, green: 0.19, blue: 0.22),
                                                Color(red: 0.06, green: 0.34, blue: 0.32)],
                                       startPoint: .topLeading, endPoint: .bottomTrailing),
                        in: RoundedRectangle(cornerRadius: 15))
            .help(status.accessibilityValue)
        }
    }

    private var rule: some View { Color.white.opacity(0.17).frame(width: 1) }

    static func title(_ status: OffloadStatus, workload: Workload?) -> String {
        if status.kind == .stale { return "数据已过期" }
        if workload?.status == "unavailable" { return "任务状态不可用" }
        if workload?.status == "partial" { return "任务状态不完整" }
        switch status.kind {
        case .attention: return "任务需要关注"
        case .working: return "任务运行中"
        case .queued: return "任务排队中"
        case .idle: return "当前空闲"
        case .unavailable: return "统计不可用"
        case .unknown: return "正在读取任务"
        case .stale: return "数据已过期"
        }
    }

    private func count(_ label: String, _ value: Int?) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(value.map(String.init) ?? "—").font(.system(size: 28, weight: .medium).monospacedDigit())
            Text(label).opacity(0.82)
        }.frame(maxWidth: .infinity, alignment: .leading)
    }

    @ViewBuilder private func list(_ s: StatsSnapshot) -> some View {
        switch section {
        case .live:
            if s.active.isEmpty {
                VStack(spacing: 8) {
                    Image(systemName: "tray").font(.title2)
                    Text(s.workload?.status == "unavailable" ? "无法读取当前任务" : "暂无进行中的任务")
                    Button("查看历史") { section = .history }.buttonStyle(.link)
                }.foregroundStyle(.secondary).frame(maxHeight: .infinity)
            } else {
                ScrollView {
                    LazyVStack(spacing: 0) {
                        ForEach(s.active) { task in
                            Button { if let id = task.runId { AppState.shared.openTask(id) } } label: {
                                let warning = task.isLost || task.stalled || task.phase == "unresolved"
                                taskRow(icon: warning ? "exclamationmark.triangle" : task.isRunning ? "play" : "clock",
                                        tint: warning ? .orange : task.isRunning ? .monitorAccent : .secondary,
                                        title: task.task, subtitle: [task.model, task.profile, task.callerName, task.projectName]
                                            .filter { !$0.isEmpty }.joined(separator: " · "), link: task.runId != nil) {
                                    if !task.isRunning || task.stalled || task.phase == "salvaging" {
                                        Text(task.stalled ? "停滞" : task.phase == "queued" ? "排队" : task.phase)
                                    }
                                    if let date = Format.parseTimestamp(task.startedAt), task.isRunning || task.phase == "queued" {
                                        Text(date, style: .timer).fixedSize()
                                    }
                                }
                            }.buttonStyle(.plain).disabled(task.runId == nil).help(task.lastTool ?? task.callerExplanation)
                        }
                    }
                }
            }
        case .history:
            if s.recent.isEmpty { Text("所选时段暂无历史").foregroundStyle(.secondary) }
            ScrollView {
                LazyVStack(spacing: 0) {
                    ForEach(s.recent.indices, id: \.self) { index in
                        let run = s.recent[index]
                        Button {
                            if let id = run.runId { AppState.shared.openTask(id) }
                            else { AppState.shared.openChat(for: run) }
                        } label: {
                            taskRow(icon: run.status == "ok" ? "checkmark" : "exclamationmark.circle",
                                    tint: run.status == "ok" ? .monitorAccent : .orange,
                                    title: run.task.isEmpty ? "未启动任务" : run.task,
                                    subtitle: (run.routingNotice ?? [run.model, run.projectName].filter { !$0.isEmpty }.joined(separator: " · ")) + " · " + run.ts,
                                    link: true) {
                                Text(run.salvaged ? "已抢救 · " + run.status : run.status)
                            }
                        }.buttonStyle(.plain).help(run.routingNotice ?? run.ts)
                    }
                }
            }
        case .groups:
            VStack {
                Picker("分布", selection: $grouping) {
                    ForEach(Grouping.allCases, id: \.self) { Text($0.rawValue).tag($0) }
                }.pickerStyle(.segmented).labelsHidden().frame(width: 240)
                let groups = grouping == .projects ? s.projects : grouping == .models ? s.models : model.callerGroups
                ScrollView {
                    LazyVStack {
                        if groups.isEmpty { Text("暂无分布数据").foregroundStyle(.secondary) }
                        ForEach(groups) { GroupRow(group: $0) }
                    }
                }
            }
        }
    }

    private func taskRow<T: View>(icon: String, tint: Color, title: String, subtitle: String, link: Bool,
                                  @ViewBuilder trailing: () -> T) -> some View {
        VStack(spacing: 0) {
            HStack(spacing: 10) {
                Image(systemName: icon).foregroundStyle(tint).frame(width: 32, height: 32)
                    .background(tint.opacity(0.10), in: RoundedRectangle(cornerRadius: 9))
                VStack(alignment: .leading, spacing: 4) {
                    Text(title).font(.system(size: 13, weight: .medium))
                    Text(subtitle).font(.system(size: 11)).foregroundStyle(.secondary)
                }.frame(maxWidth: .infinity, alignment: .leading)
                HStack(spacing: 5, content: trailing).monospacedDigit().foregroundStyle(.secondary).fixedSize()
                if link { Image(systemName: "chevron.right").foregroundStyle(.tertiary) }
            }.padding(.horizontal, 3).lineLimit(1).frame(height: 55).contentShape(Rectangle())
            Divider().padding(.leading, 45)
        }
    }
}
