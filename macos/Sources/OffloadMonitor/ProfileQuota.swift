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

    var summary: String {
        switch status {
        case "exhausted": return "Quota exhausted"
        case "available": return Self.percent(remainingFraction) + " remaining"
        case "stale": return "Quota stale"
        default: return "Quota unknown"
        }
    }

    static func localTime(_ raw: String?) -> String {
        guard let raw, !raw.hasPrefix("0001-") else { return "Unknown" }
        let parser = ISO8601DateFormatter()
        let date = parser.date(from: raw)
        parser.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return (date ?? parser.date(from: raw))?.formatted(date: .abbreviated, time: .shortened) ?? "Unknown"
    }
}

/// Keep the fixed-size settings window independent of the number of windows.
struct QuotaButton: View {
    let entry: ProfileEntry
    @ObservedObject var profiles: ProfilesModel
    @State private var showing = false
    private var quota: ProfileQuota? { entry.quota }

    var body: some View {
        Button { showing.toggle() } label: {
            Label(quota?.summary ?? "Quota unknown", systemImage: "gauge.with.dots.needle.50percent")
                .foregroundStyle(quota?.status == "exhausted" ? Color.orange : Color.accentColor)
        }
        .controlSize(.small)
        .popover(isPresented: $showing) {
            VStack(alignment: .leading, spacing: 12) {
                Text(quota?.group ?? "Subscription quota").font(.headline)
                if quota?.status == "stale" {
                    Text("Last known values only. Refresh to check availability.").foregroundStyle(.orange)
                }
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
                    Text("Updated " + ProfileQuota.localTime(quota?.updatedAt)).foregroundStyle(.secondary)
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
