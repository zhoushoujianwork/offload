import SwiftUI

extension Color {
    static let monitorAccent = Color(nsColor: NSColor(name: nil) { appearance in
        appearance.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua
            ? NSColor(red: 0.32, green: 0.84, blue: 0.77, alpha: 1)
            : NSColor(red: 0, green: 0.46, blue: 0.42, alpha: 1)
    })
}

struct MonitorSegments<Value: Hashable>: View {
    let values: [Value]
    @Binding var selection: Value
    var symbol: (Value) -> String? = { _ in nil }
    let title: (Value) -> String

    var body: some View {
        HStack(spacing: 2) {
            ForEach(values, id: \.self) { value in
                let selected = value == selection
                Button { selection = value } label: {
                    HStack(spacing: 6) {
                        if let name = symbol(value) { Image(systemName: name) }
                        Text(title(value))
                    }
                    .font(.system(size: 12, weight: selected ? .semibold : .regular))
                    .foregroundStyle(selected ? Color.primary : .secondary)
                    .frame(maxWidth: .infinity, minHeight: 27)
                    .background {
                        if selected {
                            RoundedRectangle(cornerRadius: 7).fill(Color(nsColor: .controlBackgroundColor))
                                .shadow(color: .black.opacity(0.12), radius: 2, y: 1)
                        }
                    }
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .accessibilityAddTraits(selected ? .isSelected : [])
            }
        }
        .padding(3)
        .background(.primary.opacity(0.055), in: RoundedRectangle(cornerRadius: 10))
    }
}

struct MonitorPanel<Content: View>: View {
    @ObservedObject var model: MonitorModel
    @ObservedObject var profiles: ProfilesModel
    @ObservedObject var updates: UpdateManager
    @ObservedObject var offloadSwitch: OffloadSwitchModel
    let settings: Bool
    let changePage: () -> Void
    @ViewBuilder let content: () -> Content

    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: 9) {
                Image(systemName: "arrow.up.right.circle")
                    .font(.system(size: 19, weight: .medium)).foregroundStyle(.white)
                    .frame(width: 31, height: 31)
                    .background(Color(red: 0, green: 0.49, blue: 0.45), in: RoundedRectangle(cornerRadius: 9))
                Text("Offload").font(.system(size: 18, weight: .bold, design: .rounded))
                NewTaskPulseBadge(pulse: model.pulse)
                Spacer()
                MonitorSegments(values: [false, true], selection: Binding(get: { settings }, set: {
                    if $0 != settings { changePage() }
                }), symbol: { $0 ? "slider.horizontal.3" : "waveform.path.ecg" },
                                title: { $0 ? "设置" : "观察" }).frame(width: 162)
                actions
            }.padding(.horizontal, 19).frame(height: 55)
            Divider()
            content().frame(width: SettingsLayout.width, height: SettingsLayout.height)
            Divider()
            HStack {
                Button { AppState.shared.showSettings(tab: .offload) } label: {
                    HStack(spacing: 6) {
                        let enabled = offloadSwitch.loadError == nil ? offloadSwitch.current?.enabled : nil
                        Circle().fill(enabled == true ? Color.monitorAccent : .orange).frame(width: 7, height: 7)
                        Text(enabled.map { $0 ? "Offload 已启用" : "Offload 已停用" } ?? "Offload 状态未知")
                    }
                }
                if !settings { ModelSettingsButton(profiles: profiles) }
                Spacer()
                if settings {
                    Label("凭证保存在本机", systemImage: "lock")
                } else if let s = model.snapshot {
                    Button { AppState.shared.showDetails() } label: {
                        Text(Self.coverage(s.totals))
                    }
                    if !s.warnings.isEmpty {
                        Button { AppState.shared.showNotes() } label: {
                            Label("\(s.warnings.count) 条说明", systemImage: "info.circle")
                        }
                    }
                }
            }
            .buttonStyle(.plain).font(.system(size: 11)).foregroundStyle(.secondary)
            .padding(.horizontal, 20).frame(height: 37)
        }
        .frame(width: MenuPresentation.overview.size.width, height: MenuPresentation.overview.size.height)
        .background(Color(nsColor: .textBackgroundColor))
        .tint(.monitorAccent)
    }

    static func coverage(_ totals: StatsTotals) -> String {
        if totals.runs == 0 { return "暂无调用" }
        if totals.usageRuns == 0 && totals.costRuns == 0 { return "未记录用量和费用" }
        return totals.usageRuns < totals.runs || totals.costRuns < totals.runs ? "用量或费用仅部分统计" : "用量与费用明细"
    }

    private var actions: some View {
        Menu {
            Button("新建对话") { AppState.shared.newChat() }
            Button("完整仪表盘") { AppState.shared.showDashboard() }
            Button("刷新统计") { model.refreshNow() }.disabled(!model.hasCLI || model.isLoading)
            Button("用量与费用明细") { AppState.shared.showDetails() }
            Button("数据说明") { AppState.shared.showNotes() }
            Divider()
            Button("状态与通知") { AppState.shared.showNotices() }
            Button("检查更新 · v\(updates.currentVersionText)") { AppState.shared.reviewUpdate() }.disabled(updates.isBusy)
            Button("退出 Offload Monitor") { NSApp.terminate(nil) }
        } label: { Image(systemName: "ellipsis.circle").font(.system(size: 16)) }
        .menuStyle(.borderlessButton).menuIndicator(.hidden).fixedSize()
        .accessibilityLabel("更多操作")
        .overlay(alignment: .topTrailing) {
            if updates.hasReleaseUpdate { Circle().fill(.red).frame(width: 6, height: 6) }
        }
    }
}
