package history

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func validAgyNeonRecord() Record {
	return Record{
		TS:            "2026-12-11 10:00:00",
		Status:        "ok",
		Session:       "agy-session-1",
		Dir:           "/repo/project",
		Backend:       "agy",
		Model:         "gemini-4-neon",
		ObservedModel: "gemini-4-neon",
		ModelSource:   "native_acp",
		UsageSource:   "agy_acp_prompt",
		UsageScope:    "run",
		Usage: &TokenUsage{
			Input:      1000000,
			Cached:     250000,
			CacheWrite: 0,
			Output:     120000,
		},
	}
}

func TestEstimateAgyCostFormulaAndSnapshot(t *testing.T) {
	r := validAgyNeonRecord()
	r.RequestedModel = "auto"
	r.CostUnavailable = "stale"
	EstimateAgyCost(&r)

	// Uncached input: 750,000 * $3 / 1M = $2.25
	// Implicit cached input: 250,000 * $0.15 / 1M = $0.0375
	// Output (including thought): 120,000 * $15 / 1M = $1.80
	want := (750000*3.0 + 250000*0.15 + 120000*15.0) / 1e6
	if r.CostUSD == nil || math.Abs(*r.CostUSD-want) > 1e-12 {
		t.Fatalf("CostUSD = %v, want %v", r.CostUSD, want)
	}
	if !r.CostIsEstimate || r.CostBasis != "api_baseline" || r.CostUnavailable != "" || r.CostNote != "" {
		t.Fatalf("unexpected cost metadata: %+v", r)
	}
	if r.Pricing == nil {
		t.Fatal("Pricing snapshot is nil")
	}
	p := r.Pricing
	if p.Model != "gemini-4-neon" || p.Tier != "standard" || p.Currency != "USD" || p.PerTokens != 1000000 ||
		p.Input != 3 || p.Cached != 0.15 || p.CacheWrite != 0 || p.Output != 15 ||
		p.Source != "https://aistudio.google.com/docs/pricing#gemini-4-neon" || p.Date != "2026-12-11" {
		t.Fatalf("unexpected pricing snapshot: %+v", p)
	}
	lowerAssump := strings.ToLower(p.Assumptions)
	for _, wantText := range []string{"aggregate turn tokens", "underlying model mix", "tool", "subscription"} {
		if !strings.Contains(lowerAssump, wantText) {
			t.Errorf("Assumptions missing %q: %q", wantText, p.Assumptions)
		}
	}

	// Explicit standard tier is accepted.
	std := validAgyNeonRecord()
	std.ServiceTier = "standard"
	EstimateAgyCost(&std)
	if std.CostUSD == nil || math.Abs(*std.CostUSD-want) > 1e-12 {
		t.Fatalf("standard tier CostUSD = %v, want %v", std.CostUSD, want)
	}

	// Measured zero usage produces a real $0 estimate that survives Read/ReadStats.
	zero := validAgyNeonRecord()
	zero.Usage = &TokenUsage{}
	EstimateAgyCost(&zero)
	if zero.CostUSD == nil || *zero.CostUSD != 0 || !zero.CostIsEstimate || zero.CostBasis != "api_baseline" {
		t.Fatalf("measured zero estimate failed: %+v", zero)
	}

	path := filepath.Join(t.TempDir(), "runs.jsonl")
	b1, _ := json.Marshal(r)
	b2, _ := json.Marshal(zero)
	content := append(append(b1, '\n'), append(b2, '\n')...)
	if err := os.WriteFile(path, content, 0600); err != nil {
		t.Fatal(err)
	}
	readBack, err := Read(path)
	if err != nil || len(readBack) != 2 {
		t.Fatalf("Read failed: %v len=%d", err, len(readBack))
	}
	if readBack[0].CostUSD == nil || math.Abs(*readBack[0].CostUSD-want) > 1e-12 || readBack[0].CostBasis != "api_baseline" {
		t.Fatalf("readBack[0]: %+v", readBack[0])
	}
	if readBack[1].CostUSD == nil || *readBack[1].CostUSD != 0 || !readBack[1].CostIsEstimate {
		t.Fatalf("readBack[1] zero cost lost: %+v", readBack[1])
	}
	streamed, err := ReadStats(path, time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC))
	if err != nil || len(streamed.Records) != 2 || streamed.Records[0].CostUSD == nil || streamed.Records[1].CostUSD == nil {
		t.Fatalf("ReadStats failed: %+v %v", streamed, err)
	}
}

func TestEstimateAgyCostUnsupportedInputs(t *testing.T) {
	// Nil record must not panic.
	EstimateAgyCost(nil)

	// Non-agy records must not be priced or have CostUnavailable modified.
	for _, backend := range []string{"", "codex", "claude"} {
		r := validAgyNeonRecord()
		r.Backend = backend
		EstimateAgyCost(&r)
		if r.CostUSD != nil || r.Pricing != nil || r.CostUnavailable != "" {
			t.Fatalf("non-agy backend %q mutated: %+v", backend, r)
		}
	}

	cases := []struct {
		name   string
		mutate func(*Record)
	}{
		{"status error", func(r *Record) { r.Status = "error" }},
		{"status timeout", func(r *Record) { r.Status = "timeout" }},
		{"status empty", func(r *Record) { r.Status = "" }},
		{"salvaged", func(r *Record) { r.Salvaged = true }},
		{"wrong usage source", func(r *Record) { r.UsageSource = "terminal" }},
		{"empty usage source", func(r *Record) { r.UsageSource = "" }},
		{"partial scope", func(r *Record) { r.UsageScope = "partial_run" }},
		{"session scope", func(r *Record) { r.UsageScope = "session" }},
		{"empty scope", func(r *Record) { r.UsageScope = "" }},
		{"nil usage", func(r *Record) { r.Usage = nil }},
		{"invalid usage", func(r *Record) { r.Usage = &TokenUsage{Input: 10, Cached: 11} }},
		{"negative output", func(r *Record) { r.Usage = &TokenUsage{Input: 10, Output: -1} }},
		{"nonzero cache write", func(r *Record) { r.Usage = &TokenUsage{Input: 1000, Cached: 100, CacheWrite: 50, Output: 10} }},
		{"fallback model source", func(r *Record) { r.ModelSource = "requested_fallback" }},
		{"empty model source", func(r *Record) { r.ModelSource = "" }},
		{"unknown model source", func(r *Record) { r.ModelSource = "unknown" }},
		{"missing observed model", func(r *Record) { r.ObservedModel = "" }},
		{"model mismatch", func(r *Record) { r.Model = "gemini-4-neon-high" }},
		{"observed variant", func(r *Record) { r.ObservedModel = "gemini-4-neon-high" }},
		{"orchestration variant", func(r *Record) {
			r.Model = "gemini-4-neon-orchestrated"
			r.ObservedModel = "gemini-4-neon-orchestrated"
		}},
		{"case mismatch", func(r *Record) {
			r.Model = "GEMINI-4-NEON"
			r.ObservedModel = "GEMINI-4-NEON"
		}},
		{"other model", func(r *Record) {
			r.Model = "gemini-3-pro"
			r.ObservedModel = "gemini-3-pro"
		}},
		{"model unavailable set", func(r *Record) { r.ModelUnavailable = "ambiguous" }},
		{"priority tier", func(r *Record) { r.ServiceTier = "priority" }},
		{"batch tier", func(r *Record) { r.ServiceTier = "batch" }},
		{"flex tier", func(r *Record) { r.ServiceTier = "flex" }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := validAgyNeonRecord()
			tc.mutate(&r)
			EstimateAgyCost(&r)
			if r.CostUSD != nil || r.Pricing != nil || r.CostIsEstimate || r.CostBasis != "" {
				t.Fatalf("unsupported record priced: %+v", r)
			}
			if r.CostUnavailable == "" {
				t.Fatalf("expected CostUnavailable reason for %s", tc.name)
			}
		})
	}

	// Preserves an existing CostUnavailable reason when refusing to price.
	r := validAgyNeonRecord()
	r.Usage = nil
	r.CostUnavailable = "usage unavailable from ACP"
	EstimateAgyCost(&r)
	if r.CostUSD != nil || r.CostUnavailable != "usage unavailable from ACP" {
		t.Fatalf("existing CostUnavailable not preserved: %+v", r)
	}
}

func TestAggregateAgyTrustedAndUntrustedCosts(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

	trustedAgy := validAgyNeonRecord()
	trustedAgy.TS = "2026-12-11 09:00:00"
	trustedAgy.Usage = &TokenUsage{Input: 200000, Cached: 100000, Output: 10000}
	EstimateAgyCost(&trustedAgy)
	if trustedAgy.CostUSD == nil {
		t.Fatal("trusted agy run was not estimated")
	}
	wantAgy := (100000*3.0 + 100000*0.15 + 10000*15.0) / 1e6

	// Untrusted agy records with CostUSD set must be rejected by runCost and never
	// misreported as legacy Claude runs.
	untrustedCases := []struct {
		name   string
		mutate func(*Record)
	}{
		{"missing pricing", func(r *Record) { r.Pricing = nil }},
		{"missing source", func(r *Record) { p := *r.Pricing; p.Source = ""; r.Pricing = &p }},
		{"missing date", func(r *Record) { p := *r.Pricing; p.Date = ""; r.Pricing = &p }},
		{"missing assumptions", func(r *Record) { p := *r.Pricing; p.Assumptions = ""; r.Pricing = &p }},
		{"missing tier", func(r *Record) { p := *r.Pricing; p.Tier = ""; r.Pricing = &p }},
		{"wrong currency", func(r *Record) { p := *r.Pricing; p.Currency = "EUR"; r.Pricing = &p }},
		{"zero per tokens", func(r *Record) { p := *r.Pricing; p.PerTokens = 0; r.Pricing = &p }},
		{"pricing model mismatch", func(r *Record) { p := *r.Pricing; p.Model = "other"; r.Pricing = &p }},
		{"empty record model", func(r *Record) { r.Model = "" }},
		{"negative pricing rate", func(r *Record) { p := *r.Pricing; p.Output = -1; r.Pricing = &p }},
		{"wrong usage source", func(r *Record) { r.UsageSource = "other" }},
		{"session usage scope", func(r *Record) { r.UsageScope = "session" }},
		{"partial usage scope", func(r *Record) { r.UsageScope = "partial_run" }},
		{"wrong cost basis", func(r *Record) { r.CostBasis = "subscription" }},
		{"cumulative cost does not bypass agy trust", func(r *Record) {
			r.Pricing = nil
			r.CumulativeCostUSD = fp(0.5)
		}},
	}
	for _, tc := range untrustedCases {
		t.Run("runCost/"+tc.name, func(t *testing.T) {
			cand := trustedAgy
			tc.mutate(&cand)
			if got := runCost(cand); got != nil {
				t.Fatalf("runCost accepted untrusted agy record (%s): %v", tc.name, *got)
			}
			if legacyCost(cand) {
				t.Fatalf("untrusted agy record (%s) counted as legacy Claude cost", tc.name)
			}
		})
	}

	untrustedAgy := trustedAgy
	untrustedAgy.TS = "2026-12-11 09:30:00"
	untrustedAgy.Session = "agy-untrusted"
	untrustedAgy.Pricing = nil

	salvagedAgy := trustedAgy
	salvagedAgy.TS = "2026-12-11 09:45:00"
	salvagedAgy.Session = "agy-salvaged"
	salvagedAgy.Status = "error"
	salvagedAgy.Salvaged = true

	codexRun := Record{
		TS: "2026-12-11 10:00:00", Status: "ok", Session: "codex-1", Dir: "/repo/project",
		Backend: "codex", Model: "gpt-6.1-sol", UsageScope: "run",
		Usage: &TokenUsage{Input: 1000, Output: 100}, CostUSD: fp(0.25),
	}
	claudeSnapshot := Record{
		TS: "2026-12-11 10:30:00", Status: "ok", Session: "claude-1", Dir: "/repo/project",
		Backend: "claude", Model: "claude-opus",
		CostUSD: fp(0.15), CumulativeCostUSD: fp(0.40),
	}
	claudeLegacy := Record{
		TS: "2026-12-11 11:00:00", Status: "ok", Session: "claude-legacy", Dir: "/repo/project",
		Backend: "claude", Model: "claude-opus",
		CostUSD: fp(0.99),
	}

	st, err := Aggregate([]Record{trustedAgy, untrustedAgy, salvagedAgy, codexRun, claudeSnapshot, claudeLegacy}, PeriodToday, now)
	if err != nil {
		t.Fatal(err)
	}

	wantTotalCost := wantAgy + 0.25 + 0.15
	if st.Totals.CostUSD == nil || math.Abs(*st.Totals.CostUSD-wantTotalCost) > 1e-12 {
		t.Fatalf("Totals.CostUSD = %v, want %v", st.Totals.CostUSD, wantTotalCost)
	}
	if st.Totals.CostRuns != 3 || st.Totals.Runs != 6 || st.Totals.ExcludedSalvageCostRuns != 1 {
		t.Fatalf("unexpected totals: %+v", st.Totals)
	}
	if st.LegacyCostRuns != 1 {
		t.Fatalf("LegacyCostRuns = %d, want 1 (only legacy Claude)", st.LegacyCostRuns)
	}

	// Verify model group for agy/gemini-4-neon includes only the trusted agy cost.
	var agyGroup *StatsGroup
	for i := range st.Models {
		if st.Models[i].Key == "agy/gemini-4-neon" {
			agyGroup = &st.Models[i]
			break
		}
	}
	if agyGroup == nil {
		t.Fatalf("missing agy/gemini-4-neon model group: %+v", st.Models)
	}
	if agyGroup.Totals.CostUSD == nil || math.Abs(*agyGroup.Totals.CostUSD-wantAgy) > 1e-12 || agyGroup.Totals.CostRuns != 1 {
		t.Fatalf("agy model group totals = %+v, want cost=%v cost_runs=1", agyGroup.Totals, wantAgy)
	}

	// Recent list exposes trusted agy cost and hides untrusted/salvaged agy and legacy Claude costs.
	recentBySession := map[string]RecentRun{}
	for _, rr := range st.Recent {
		recentBySession[rr.Session] = rr
	}
	if c := recentBySession["agy-session-1"].CostUSD; c == nil || math.Abs(*c-wantAgy) > 1e-12 {
		t.Fatalf("recent trusted agy cost = %v, want %v", c, wantAgy)
	}
	if recentBySession["agy-untrusted"].CostUSD != nil {
		t.Fatalf("recent untrusted agy leaked cost: %+v", recentBySession["agy-untrusted"])
	}
	if recentBySession["agy-salvaged"].CostUSD != nil {
		t.Fatalf("recent salvaged agy leaked cost: %+v", recentBySession["agy-salvaged"])
	}
	if recentBySession["claude-legacy"].CostUSD != nil {
		t.Fatalf("recent legacy claude leaked cost: %+v", recentBySession["claude-legacy"])
	}

	joined := strings.Join(st.Warnings, "\n")
	for _, wantWarn := range []string{
		"1 Claude run(s) recorded before cumulative cost snapshots",
		"cost is recorded for 3 of 6 runs",
		"1 salvaged run(s)",
	} {
		if !strings.Contains(joined, wantWarn) {
			t.Errorf("warnings missing %q:\n%s", wantWarn, joined)
		}
	}
}
