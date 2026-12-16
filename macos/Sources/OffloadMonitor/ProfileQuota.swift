import SwiftUI

struct ProfileQuota: Codable, Equatable {
    struct Bucket: Codable, Equatable {
        var id: String
        var window: String
        var remainingFraction: Double?
        var resetTime: String?
    }

    var status: String
    var group: String?
    var updatedAt: String?
    var retryAt: String?
    var remainingFraction: Double?
    var buckets: [Bucket]?

    static func percent(_ value: Double?) -> String {
        guard let value, (0...1).contains(value) else { return "Unknown" }
        if value > 0 && value < 0.01 { return "<1%" }
        return value.formatted(.percent.precision(.fractionLength(0...1)))
    }

    /// Last successful value. A cached entry keeps its fraction or windows, so zero stays zero and only a
    /// missing or out-of-range value is unknown. The summary fraction wins, otherwise the lowest valid window.
    var knownFraction: Double? {
        if let value = remainingFraction, (0...1).contains(value) { return value }
        return buckets?.compactMap(\.remainingFraction).filter { (0...1).contains($0) }.min()
    }

    enum Display: Equatable {
        case exhausted
        case remaining(Double)
        case unknown
    }

    /// Only a confirmed exhausted status is a warning. A stale entry is shown like a fresh one.
    var display: Display {
        switch status {
        case "exhausted": return .exhausted
        case "available", "stale": return knownFraction.map(Display.remaining) ?? .unknown
        default: return .unknown
        }
    }

    var summary: String {
        switch display {
        case .exhausted: return "Quota exhausted"
        case .remaining(let fraction): return Self.percent(fraction) + " remaining"
        case .unknown: return "Quota unknown"
        }
    }

    /// "68% 剩余", or "额度未知" when no valid value was ever stored.
    var remainingText: String {
        knownFraction.map { Self.percent($0) + " 剩余" } ?? "额度未知"
    }

    var updatedDate: Date? { Self.parse(updatedAt) }

    /// Local clock time of the last successful update. The date is added once it is not today,
    /// and the year once it is not this year.
    func updatedText(now: Date = Date(), calendar: Calendar = .current) -> String? {
        updatedDate.map { Self.timeText($0, now: now, calendar: calendar) }
    }

    static func timeText(_ date: Date, now: Date = Date(), calendar: Calendar = .current) -> String {
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "zh_CN")
        formatter.calendar = calendar
        formatter.timeZone = calendar.timeZone
        if calendar.isDate(date, inSameDayAs: now) { formatter.dateFormat = "HH:mm" }
        else if calendar.isDate(date, equalTo: now, toGranularity: .year) { formatter.dateFormat = "M月d日 HH:mm" }
        else { formatter.dateFormat = "yyyy年M月d日 HH:mm" }
        return formatter.string(from: date)
    }

    /// Row text for profile lists: "68% 剩余 · 10:12 更新".
    func noteText(now: Date = Date(), calendar: Calendar = .current) -> String {
        remainingText + (updatedText(now: now, calendar: calendar).map { " · " + $0 + " 更新" } ?? "")
    }

    static func parse(_ raw: String?) -> Date? {
        guard let raw, !raw.hasPrefix("0001-") else { return nil }
        let parser = ISO8601DateFormatter()
        if let date = parser.date(from: raw) { return date }
        parser.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return parser.date(from: raw)
    }

    static func localTime(_ raw: String?) -> String {
        parse(raw)?.formatted(date: .abbreviated, time: .shortened) ?? "Unknown"
    }
}

/// Keep the settings page independent of the number of windows.
struct QuotaButton: View {
    let entry: ProfileEntry
    @ObservedObject var profiles: ProfilesModel
    @State private var showing = false
    private var quota: ProfileQuota? { entry.quota }

    var body: some View {
        Button { showing.toggle() } label: {
            Label(quota?.summary ?? "Quota unknown", systemImage: "gauge.with.dots.needle.50percent")
                .foregroundStyle(quota?.display == .exhausted ? Color.orange : Color.accentColor)
        }
        .controlSize(.small)
        .popover(isPresented: $showing) {
            VStack(alignment: .leading, spacing: 12) {
                Text(quota?.group ?? "Subscription quota").font(.headline)
                if let buckets = quota?.buckets, !buckets.isEmpty {
                    ScrollView {
                        VStack(spacing: 12) {
                            ForEach(buckets.indices, id: \.self) { i in
                                let bucket = buckets[i]
                                VStack(alignment: .leading, spacing: 4) {
                                    HStack {
                                        Text(bucket.window.isEmpty ? bucket.id : bucket.window)
                                        Spacer()
                                        Text(ProfileQuota.percent(bucket.remainingFraction) + " remaining").bold()
                                    }
                                    if let fraction = bucket.remainingFraction {
                                        ProgressView(value: min(1, max(0, fraction)))
                                    }
                                    Text("Resets " + ProfileQuota.localTime(bucket.resetTime)).foregroundStyle(.secondary)
                                }
                            }
                        }
                    }.frame(height: min(CGFloat(buckets.count) * 72, 260))
                } else {
                    Text("No verified quota data for this model.").foregroundStyle(.secondary)
                }
                HStack {
                    Text(quota?.updatedDate == nil ? "Update time unknown" : "Updated " + ProfileQuota.localTime(quota?.updatedAt))
                        .foregroundStyle(.secondary)
                    Spacer()
                    Button(profiles.refreshingQuota ? "Refreshing…" : "Refresh") {
                        Task {
                            if entry.backend == "codex", let account = entry.codexAccount {
                                await profiles.checkCodexQuota(account)
                            } else {
                                await profiles.refreshQuota()
                            }
                        }
                    }
                    .disabled(profiles.refreshingQuota || profiles.checksPaused)
                }
            }
            .font(.caption)
            .frame(width: 310, alignment: .leading)
            .padding()
        }
    }
}
