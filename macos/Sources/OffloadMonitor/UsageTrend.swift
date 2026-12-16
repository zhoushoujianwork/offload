import SwiftUI

struct UsageTrend: View {
    let snapshot: StatsSnapshot
    @Binding var period: StatsPeriod
    @State private var metric = TrendMetric.runs
    @State private var hovered: String?

    var body: some View {
        VStack(spacing: 10) {
            HStack {
                Text("用量趋势").font(.system(size: 15, weight: .semibold))
                Spacer()
                Picker("时段", selection: $period) {
                    Text("今天").tag(StatsPeriod.today)
                    Text("近 7 天").tag(StatsPeriod.last7)
                    Text("近 30 天").tag(StatsPeriod.last30)
                    Text("全部").tag(StatsPeriod.all)
                }.labelsHidden().pickerStyle(.menu).fixedSize()
            }
            HStack {
                ForEach(TrendMetric.allCases) { choice in
                    Button { metric = choice } label: {
                        VStack(alignment: .leading, spacing: 4) {
                            Text(choice == .runs ? "调用次数" : choice == .tokens ? "Tokens" : "估算费用")
                                .foregroundStyle(.secondary)
                            Text(choice.value(snapshot.totals).map(choice.formatted) ?? "—")
                                .font(.system(size: 21, weight: .semibold).monospacedDigit())
                                .foregroundStyle(metric == choice ? Color.monitorAccent : .primary)
                        }
                        .frame(maxWidth: .infinity, alignment: .leading).contentShape(Rectangle())
                    }.buttonStyle(.plain).help(choice.coverage(snapshot.totals))
                        .accessibilityAddTraits(metric == choice ? .isSelected : [])
                }
            }
            chart.frame(height: 82)
        }
    }

    @ViewBuilder private var chart: some View {
        let bars = TrendData.bars(snapshot.trend, metric: metric)
        if let peak = bars.filter({ $0.value != nil }).max(by: { ($0.value ?? 0) < ($1.value ?? 0) }),
           let maximum = peak.value, maximum > 0 {
            let active = bars.first { $0.id == hovered } ?? peak
            VStack(spacing: 6) {
                GeometryReader { proxy in
                    let step = proxy.size.width / CGFloat(bars.count)
                    HStack(alignment: .bottom, spacing: 0) {
                        ForEach(bars) { bar in
                            RoundedRectangle(cornerRadius: min(3, step / 6))
                                .fill(Color.monitorAccent.opacity(bar.id == active.id ? 1 : 0.34))
                                .frame(width: step * 0.84, height: height(bar.value, maxValue: maximum, size: proxy.size.height))
                                .frame(width: step, height: proxy.size.height, alignment: .bottom)
                                .contentShape(Rectangle())
                                .onHover { inside in
                                    if inside { hovered = bar.id }
                                    else if hovered == bar.id { hovered = nil }
                                }
                                .help(metric.coverage(bar.point.totals))
                        }
                    }
                }
                HStack {
                    Text(bars.first?.point.label ?? "")
                    Spacer()
                    Text((hovered == nil ? "峰值 " : "") + active.point.label + " · " + (metric.exact(active.point.totals) ?? "未记录"))
                    Spacer()
                    Text(bars.last?.point.label ?? "")
                }.font(.system(size: 11).monospacedDigit()).foregroundStyle(.secondary)
            }
        } else {
            Text(bars.isEmpty ? "暂无趋势数据" : metric == .runs ? "暂无调用" :
                    bars.contains(where: { $0.value != nil }) ? "当前时段记录值为 0" : "当前时段未记录该指标")
                .foregroundStyle(.secondary)
        }
    }

    private func height(_ value: Double?, maxValue: Double, size: CGFloat) -> CGFloat {
        guard let value else { return 0 }
        return max(value == 0 ? 1 : 3, size * CGFloat(value / maxValue))
    }
}
